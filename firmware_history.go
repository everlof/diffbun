package main

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	fw "review-lens/internal/firmware"
)

type artifactChoice struct {
	ID                           int64
	Name, Commit, Digest, Branch string
	Bytes                        int64
	Expired                      bool
	Run                          int64
	file                         string
}
type firmwareHistory struct {
	saved                     *savedFirmware
	localCoverage             *fw.LCOV
	nextPage                  int
	repo, dir, head, base     string
	defaultBranch, defaultTip string
	catalog                   string
	pr                        int64
	options                   fw.Options
	budgets                   []fw.Budget
	primary                   *fw.Target
	artifact, release         string
	builds                    map[string]fw.Record
	pinned                    map[string]map[string]string
	choices                   []artifactChoice
	limits                    []string
	renames                   map[string]string
}
type firmwareInline struct {
	Tests   []fw.TestResult
	Issues  []fw.Issue
	Symbols []fw.Symbol
}

type firmwareReport struct {
	Saved                *fw.Build `json:",omitempty"`
	Execution            *fw.LCOV  `json:",omitempty"`
	LocalCoverage        bool
	Older                bool
	Loaded               []int64
	Inline               *firmwareInline
	Head, Base, Selected string
	DefaultBaseline      string
	Catalog              bool
	Builds               []fw.Build
	IDs                  []string
	Choices              []artifactChoice
	Limits               []string
	History              []fw.Point
	Defaults             map[string]string
	Deltas               map[string][]fw.Delta
}
type firmwareDetail struct {
	Current    fw.Record
	Baseline   *fw.Record
	Comparison fw.Comparison
}

func artifactFile(name string, limit int) ([]byte, error) {
	fi, err := os.Lstat(name)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > int64(limit) {
		return nil, errors.New("artifact missing or exceeds the size limit")
	}
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// Read once into the exact allocation. Detect growth and truncation
	// between the size check and the read.
	data := make([]byte, fi.Size()+1)
	n, err := io.ReadFull(f, data)
	if int64(n) != fi.Size() || err != io.ErrUnexpectedEOF && err != io.EOF {
		return nil, errors.New("could not read bounded artifact")
	}
	return data[:n], nil
}

// The API request is fixed by the server. No endpoint supplied by an
// artifact, PR comment or browser is ever followed.
func firmwareGitHub(ctx context.Context, repo, endpoint string, limit int) ([]byte, error) {
	return firmwareRepoAPI(ctx, repo, "actions/"+endpoint, limit)
}

func firmwareRepoAPI(ctx context.Context, repo, endpoint string, limit int) ([]byte, error) {
	if !fw.Repo(repo) {
		return nil, errors.New("no GitHub repository")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "api", "repos/"+repo+strings.TrimSuffix("/"+endpoint, "/"))
	cmd.Env = append(ghEnv(), "GH_PROMPT_DISABLED=1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(out, int64(limit)+1))
	if err != nil || len(b) > limit {
		cancel()
	}
	if cmd.Wait() != nil || ctx.Err() != nil {
		return nil, errors.New("GitHub artifact request failed or exceeded its limit")
	}
	return b, err
}

func (h *firmwareHistory) discover(ctx context.Context) {
	h.nextPage = 1
	h.discoverPage(ctx)
}

func (h *firmwareHistory) discoverPage(ctx context.Context) {
	if h.nextPage == 0 {
		return
	}
	endpoint := "artifacts?per_page=100"
	if h.nextPage > 1 {
		endpoint += fmt.Sprintf("&page=%d", h.nextPage)
	}
	var list struct {
		Total     int `json:"total_count"`
		Artifacts []struct {
			ID           int64
			Name, Digest string
			Size         int64 `json:"size_in_bytes"`
			Expired      bool
			Run          struct {
				ID       int64
				SHA      string `json:"head_sha"`
				Branch   string `json:"head_branch"`
				Repo     int64  `json:"repository_id"`
				HeadRepo int64  `json:"head_repository_id"`
			} `json:"workflow_run"`
		}
	}
	data, err := firmwareGitHub(ctx, h.repo, endpoint, 2<<20)
	if err != nil || json.Unmarshal(data, &list) != nil {
		h.limits = append(h.limits, "CI discovery unavailable. Check GitHub access.")
		return
	}
	if list.Total > 100*(h.nextPage-1)+len(list.Artifacts) && len(list.Artifacts) > 0 && h.nextPage < 10 {
		h.nextPage++
	} else {
		if h.nextPage == 10 && list.Total > 1000 {
			h.limits = append(h.limits, "Only the latest 1,000 CI artifacts were searched")
		}
		h.nextPage = 0
	}
	for _, a := range list.Artifacts {
		if !strings.HasPrefix(a.Name, "review-firmware-") && fw.FolderAttempt(a.Name, a.Run.ID) == 0 || a.ID <= 0 || a.Run.ID <= 0 || !isObjectID(a.Run.SHA) {
			continue
		}
		if slices.ContainsFunc(h.choices, func(c artifactChoice) bool { return c.ID == a.ID }) {
			continue
		}
		c := artifactChoice{ID: a.ID, Name: a.Name, Commit: a.Run.SHA, Digest: strings.TrimPrefix(a.Digest, "sha256:"), Bytes: a.Size, Expired: a.Expired, Run: a.Run.ID}
		if a.Run.Repo == a.Run.HeadRepo {
			c.Branch = a.Run.Branch
		}
		h.choices = append(h.choices, c)
	}
}

// A producer may replace a local export of the same run in place. Keep
// its latest interpretation in a stable slot but identify each version by
// the content digest, including all companion inputs, in the viewer.
func summarySlot(r fw.Record) string {
	b := r.Build
	// A reimport replaces a migrated copy of the same package.
	// The record's content identity still uses its actual adapter version.
	if b.Origin == "catalog" && b.Adapter == "catalog/2" {
		b.Adapter = "catalog/1"
	}
	if b.Origin == "build-folder" && b.Adapter == "build-folder/2" {
		b.Adapter = "build-folder/1"
	}
	if b.Origin == "build-folder" && strings.HasPrefix(b.Analyzer, "elf/") {
		b.Analyzer = "elf/1"
	}
	return fw.Identity([]any{b.Target, b.Workflow, b.Run, b.Attempt, b.Artifact, b.Adapter, b.Analyzer, r.ArtifactID}) + ".json"
}

func (h *firmwareHistory) cached(c artifactChoice) (fw.Record, bool) {
	var best fw.Record
	if c.ID > 0 && c.Digest != "" {
		for _, r := range h.builds {
			if (!r.NeedsELF() || c.Expired) && c.ID == r.ArtifactID && c.Digest == r.ArchiveDigest && r.Build.Run == c.Run && r.Build.Artifact == c.Name {
				// Old summaries lack the manifest timestamp. Revisit the
				// archive under the normal download budget when available.
				if r.Build.Origin == "build-folder" && r.Build.Commit == "" && r.Build.Revision == nil && !c.Expired {
					continue
				}
				if h.primary != nil && r.Build.Target == *h.primary {
					return r, true
				}
				if best.ID == "" || r.Build.Component < best.Build.Component {
					best = r
				}
			}
		}
	}
	return best, best.ID != ""
}

func (h *firmwareHistory) importOne(ctx context.Context, c artifactChoice, limit int) (string, error) {
	if c.Expired {
		return "", errors.New("artifact expired")
	}
	if c.Bytes <= 0 || c.Bytes > int64(limit) {
		return "", errors.New("artifact exceeds the download limit")
	}
	var data []byte
	var err error
	if c.file != "" {
		data, err = artifactFile(c.file, limit)
	} else {
		data, err = firmwareGitHub(ctx, h.repo, fmt.Sprintf("artifacts/%d/zip", c.ID), limit)
	}
	if err != nil {
		return "", err
	}
	digest := fw.Digest(data)
	if c.Digest != "" && c.Digest != digest {
		return "", errors.New("archive digest mismatch")
	}
	options := h.options
	if c.file == "" {
		options.ArtifactID = c.ID
	}
	downloaded := c
	downloaded.Digest = digest
	if r, ok := h.cached(downloaded); ok {
		return r.ID, nil
	}
	if c.file != "" && strings.HasSuffix(c.Name, ".firmware.elf") {
		board, _, _ := strings.Cut(strings.TrimSuffix(c.Name, ".firmware.elf"), ".")
		target, err := localELFTarget(h.repo, board, data, nil)
		if err != nil {
			return "", err
		}
		for _, r := range h.builds {
			if r.Build.Origin == "elf" && r.Build.Artifact == c.Name && r.Build.Target == target && r.ArchiveDigest == digest && r.ELFVersion == fw.ELFAnalyzer {
				return r.ID, nil
			}
		}
		r, err := fw.ReadELF(ctx, data, target, nil)
		if err != nil {
			return "", err
		}
		r.Build.Artifact = c.Name
		r.ID = r.Identity(h.options)
		if err = r.Validate(); err != nil {
			return "", err
		}
		return h.retain(r)
	}
	if c.file != "" {
		for _, r := range h.builds {
			if r.ArchiveDigest == digest && r.ArtifactID == 0 && !r.NeedsELF() {
				return r.ID, nil
			}
		}
	}
	if attempt := fw.FolderAttempt(c.Name, c.Run); attempt != 0 && c.file == "" {
		return h.importFolder(ctx, c, attempt, data, options)
	}
	r, err := fw.Read(ctx, data, options)
	if err != nil {
		return "", err
	}
	b := r.Build
	if c.file == "" {
		if b.Artifact != c.Name || b.Run != c.Run || b.Kind != "merge" && b.Commit != c.Commit || b.Kind == "merge" && b.Commit == c.Commit {
			return "", errors.New("artifact and workflow provenance disagree")
		}
		var run struct {
			SHA                     string    `json:"head_sha"`
			Branch                  string    `json:"head_branch"`
			Started                 time.Time `json:"run_started_at"`
			Attempt                 int64     `json:"run_attempt"`
			Name, Conclusion, Event string
			Pulls                   []struct {
				Number int64
				Head   struct{ SHA string }
			} `json:"pull_requests"`
		}
		meta, err := firmwareGitHub(ctx, h.repo, fmt.Sprintf("runs/%d/attempts/%d", c.Run, b.Attempt), 1<<20)
		if err != nil || json.Unmarshal(meta, &run) != nil || run.SHA != c.Commit || run.Name != b.Workflow || run.Attempt != b.Attempt || run.Conclusion != "success" {
			return "", errors.New("successful build attempt not confirmed")
		}
		// Only a confirmed push can establish a CI branch baseline. Never
		// promote a PR whose source branch happens to have the same name.
		if b.Kind == "main" && (run.Event != "push" || run.Branch == "" || run.Branch != b.Branch) {
			return "", errors.New("default branch push not confirmed")
		}
		if b.Kind == "commit" || b.Kind == "main" {
			r.Build.Branch = ""
			if run.Event == "push" {
				r.Build.Branch = run.Branch
				if run.Branch != "" && run.Branch == h.defaultBranch && b.PR == 0 {
					r.Build.Kind = "main"
				}
				if !run.Started.IsZero() {
					r.Build.Time = run.Started
				}
			}
		}
		if run.Event == "pull_request" && b.Kind != "merge" && b.Kind != "head" {
			return "", errors.New("PR artifact lacks explicit head or merge identity")
		}
		if b.Kind == "merge" || b.Kind == "head" {
			if !slices.ContainsFunc(run.Pulls, func(p struct {
				Number int64
				Head   struct{ SHA string }
			}) bool {
				return p.Number == b.PR && p.Head.SHA == c.Commit
			}) {
				return "", errors.New("pull request identity unavailable")
			}
		}
		if b.Kind == "merge" {
			r.Limits = append(r.Limits, "Synthetic merge commit reported by the analyzer. Excluded from PR head and exact base.")
		}
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	return h.retain(r)
}

func (h *firmwareHistory) retain(r fw.Record) (string, error) {
	slot := summarySlot(r)
	for key, prev := range h.builds {
		if summarySlot(prev) == slot {
			delete(h.builds, key)
		}
	}
	if len(h.builds) >= 128 {
		return "", errors.New("history window full")
	}
	h.builds[r.ID] = r
	file := filepath.Join(h.dir, slot)
	if !writeAnalysisJSON(file, 6<<20, r) {
		h.limits = append(h.limits, "Summary could not be retained")
	}
	return r.ID, nil
}
func (h *firmwareHistory) load(ctx context.Context) {
	files, _ := os.ReadDir(h.dir)
	type saved struct {
		name string
		when time.Time
		size int64
	}
	var index []saved
	for _, f := range files {
		if ctx.Err() != nil {
			return
		}
		if !strings.HasSuffix(f.Name(), ".json") || !isObjectID(strings.TrimSuffix(f.Name(), ".json")) {
			continue
		}
		if info, err := f.Info(); err == nil && info.Mode().IsRegular() {
			index = append(index, saved{f.Name(), info.ModTime(), info.Size()})
		}
	}
	slices.SortFunc(index, func(a, b saved) int { return b.when.Compare(a.when) })
	left := int64(32 << 20)
	for _, f := range index {
		if len(h.builds) >= 96 || left < f.size {
			h.limits = append(h.limits, "Only recent history fits this review")
			break
		}
		if ctx.Err() != nil {
			return
		}
		left -= f.size
		var r fw.Record
		if readAnalysisJSON(filepath.Join(h.dir, f.name), 6<<20, &r) && r.Validate() == nil && summarySlot(r) == f.name && strings.EqualFold(r.Build.Repository, h.repo) && r.ID == r.Identity(h.options) {
			r.MigrateCatalog(h.options)
			r.MigrateFolder(h.options)
			h.builds[r.ID] = r
		} else {
			h.limits = append(h.limits, "Incompatible cached summary. Reimport the artifact.")
		}
	}
}

func newFirmwareHistory(ctx context.Context, src *Source, files []*FileDiff, noGH bool) *firmwareHistory {
	h := &firmwareHistory{repo: strings.Join(src.Github, "/"), head: src.Head, base: src.Base, pr: int64(asInt(src.PR["number"])), builds: map[string]fw.Record{}, renames: map[string]string{}}
	for _, f := range files {
		if f.Status == "R" {
			h.renames[f.OldPath] = f.Path
		}
	}
	if src.HeadMode == "patch" {
		h.head = asString(src.PR["headRefOid"])
		h.base = asString(src.PR["baseRefOid"])
	}
	if src.HeadMode != "commit" && src.HeadMode != "patch" {
		h.head = ""
		h.limits = append(h.limits, "Local edits have no pinned firmware build")
		return h
	}
	autoBytes := fw.AutoLimit
	dir := os.Getenv("REVIEW_LENS_FIRMWARE")
	if !fw.Repo(h.repo) && dir != "" && src.Repo != nil {
		h.repo = "local/" + src.Repo.Name
	}
	if !fw.Repo(h.repo) || !isObjectID(h.head) {
		h.limits = append(h.limits, "No pinned artifact repository")
		return h
	}
	h.options.Repository = h.repo
	if dir != "" {
		var settings struct {
			CoverageRoot string
			PublicKey    string
			AutoBytes    *int
			Primary      *fw.Target
			Artifact     string
			Release      string
			Budgets      []fw.Budget
		}
		if file, err := os.Lstat(filepath.Join(dir, "catalog.json")); err == nil && file.Mode().IsRegular() {
			h.catalog = dir
		}
		config := filepath.Join(dir, "settings.json")
		if _, err := os.Stat(config); err == nil {
			if !readAnalysisJSON(config, 65536, &settings) || len(settings.Budgets) > 128 {
				h.limits = append(h.limits, "Invalid firmware settings")
				return h
			}
			if settings.PublicKey != "" {
				key, err := base64.StdEncoding.DecodeString(settings.PublicKey)
				if err != nil || len(key) != 32 {
					h.limits = append(h.limits, "Invalid firmware public key")
					return h
				}
				h.options.PublicKey = key
			}
			if settings.AutoBytes != nil {
				if *settings.AutoBytes < 0 || *settings.AutoBytes > fw.MaxArchive {
					h.limits = append(h.limits, "Automatic byte budget outside the allowed range")
					return h
				}
				autoBytes = *settings.AutoBytes
			}
			for _, b := range settings.Budgets {
				if b.Metric == "" || b.Maximum == nil && b.GrowthPercent == nil || b.Maximum != nil && *b.Maximum < 0 || b.GrowthPercent != nil && *b.GrowthPercent < 0 {
					h.limits = append(h.limits, "Invalid firmware budget")
					return h
				}
			}
			h.primary = settings.Primary
			h.artifact = settings.Artifact
			h.release = settings.Release
			h.budgets = settings.Budgets
		}
		// Local coverage is keyed by the reviewed commit and does not
		// supply any board or workflow identity.
		trace := filepath.Join(dir, h.head+".lcov")
		if _, err := os.Lstat(trace); err == nil {
			buf, err := artifactFile(trace, min(autoBytes, fw.MaxSummary))
			if err == nil {
				autoBytes -= len(buf)
				root := settings.CoverageRoot
				if root == "" && src.Repo != nil && filepath.IsAbs(src.Repo.Root) {
					root = src.Repo.Root
				}
				h.localCoverage, err = fw.ReadLCOV(buf, root)
			}
			if err != nil {
				h.limits = append(h.limits, "Local coverage unavailable · "+err.Error())
			}
		}
		list, err := os.ReadDir(dir)
		if err != nil {
			h.limits = append(h.limits, "Local firmware archive unavailable")
		}
		for _, f := range list {
			if len(h.choices) >= 64 {
				h.limits = append(h.limits, "Only the first 64 local artifacts were listed")
				break
			}
			if !strings.HasSuffix(f.Name(), ".firmware.json") && !strings.HasSuffix(f.Name(), ".firmware.zip") && !strings.HasSuffix(f.Name(), ".firmware.elf") {
				continue
			}
			if info, err := f.Info(); err == nil && info.Mode().IsRegular() {
				h.choices = append(h.choices, artifactChoice{ID: -int64(len(h.choices) + 1), Name: f.Name(), Bytes: info.Size(), file: filepath.Join(dir, f.Name())})
			}
		}
	}
	scope := h.repo
	if src.Repo != nil && len(src.Github) != 2 {
		scope = src.Repo.Home
	}
	h.dir = filepath.Join(CacheDir(), "firmware", fw.Identity([]any{fw.Reader, scope, h.options.PublicKey}))
	h.load(ctx)
	if !noGH && h.pr > 0 && len(src.Github) == 2 {
		h.discover(ctx)
	}
	if len(h.builds) > 0 || len(h.choices) > 0 || h.catalog != "" {
		online := !noGH && h.pr > 0 && len(src.Github) == 2 && slices.ContainsFunc(h.choices, func(c artifactChoice) bool { return c.Branch != "" })
		h.defaultBranch, h.defaultTip = firmwareDefaultBranch(ctx, src.Repo, h.repo, online)
	}
	remaining := autoBytes
	for _, c := range h.choices {
		if c.file == "" || ctx.Err() != nil || c.Bytes <= 0 || c.Bytes > int64(remaining) {
			continue
		}
		_, err := h.importOne(ctx, c, int(c.Bytes))
		remaining -= int(c.Bytes)
		if err != nil {
			h.limits = append(h.limits, c.Name+" · "+err.Error())
		}
	}
	h.autoCI(ctx, remaining)
	if ctx.Err() != nil {
		h.limits = append(h.limits, "Artifact search stopped at the work limit")
	}
	return h
}

func (h *firmwareHistory) exactHead(b fw.Build) bool {
	return h.head != "" && b.Commit == h.head && b.Kind != "merge" && (b.PR == 0 || b.PR == h.pr)
}

func (h *firmwareHistory) preferred(b fw.Build) bool {
	return (h.artifact == "" || b.Artifact == h.artifact) && (h.primary == nil || b.Target == *h.primary)
}

// Use the very same record to select the automatic baseline and to open
// the viewer, even if a newer cached revision has dropped out of the CI list.
func (h *firmwareHistory) defaultHead() fw.Record {
	var best fw.Record
	for _, r := range h.builds {
		if !h.exactHead(r.Build) || !h.preferred(r.Build) {
			continue
		}
		if best.ID == "" || r.Build.Time.After(best.Build.Time) || r.Build.Time.Equal(best.Build.Time) && r.ID < best.ID {
			best = r
		}
	}
	return best
}

// A verified merge can be the only image produced for this PR. Keep
// its target selected even when a newer default branch build is imported.
func (h *firmwareHistory) reviewMerge() fw.Record {
	var best fw.Record
	for _, r := range h.builds {
		b := r.Build
		v := b.Revision
		if b.Kind != "merge" || v == nil || v.Head != h.head || v.Base != h.base || h.pr == 0 || b.PR != h.pr || !h.preferred(b) {
			continue
		}
		if best.ID == "" || b.Time.After(best.Build.Time) || b.Time.Equal(best.Build.Time) && r.ID < best.ID {
			best = r
		}
	}
	return best
}

// A native image may only carry a short revision. Once one such head is
// available, keep room for a base before trying another head download.
// This only schedules downloads. A hint never qualifies as an exact pin.
func (h *firmwareHistory) baseFolderBytes() int64 {
	if h.base == "" || h.base == h.head {
		return 0
	}
	for _, c := range h.choices {
		if c.Commit != h.base || c.file != "" || !h.primaryFolder(c) || fw.FolderAttempt(c.Name, c.Run) == 0 || h.artifact != "" && c.Name != h.artifact {
			continue
		}
		if _, ok := h.cached(c); ok {
			return 0
		}
		if !c.Expired && c.Bytes > 0 {
			return c.Bytes
		}
	}
	return 0
}

// CI can list a base before its head, and several targets can share a
// revision. Establish the reviewed target first. A different variant, PR,
// analyzer or synthetic merge must not end the search for that target.
func (h *firmwareHistory) autoCI(ctx context.Context, remaining int) {
	// Give the default branch first use of the remaining budget once
	// the reviewed target is known. A single artifact may also be the base.
	tried := map[int64]bool{}
	for _, phase := range []string{"head", "default", "base"} {
		rev := h.head
		if phase == "base" {
			rev = h.base
		}
		if rev == "" || phase == "base" && h.base == h.head {
			continue
		}
		head := h.defaultHead()
		choices := h.choices
		if phase == "default" {
			if head.ID == "" {
				head = h.reviewMerge()
			}
			if head.ID == "" {
				continue
			}
			if saved, _ := h.savedBaseline(head); saved != nil {
				continue
			}
			choices = slices.Clone(choices)
			slices.SortStableFunc(choices, func(a, b artifactChoice) int { return cmp.Compare(b.ID, a.ID) })
		}
		var reserve int64
		for _, c := range choices {
			if ctx.Err() != nil {
				return
			}
			if c.file != "" || h.artifact != "" && c.Name != h.artifact {
				continue
			}
			if phase == "default" {
				if (c.Branch != cmp.Or(h.defaultBranch, "main") && (c.Branch != "" || c.Commit != h.defaultTip)) || c.Commit == h.head {
					continue
				}
			} else if c.Commit != rev {
				continue
			}
			if fw.FolderAttempt(c.Name, c.Run) != 0 && h.artifact == "" && !h.primaryFolder(c) {
				continue
			}
			r, ok := h.cached(c)
			if !ok {
				if tried[c.ID] || c.Expired || c.Bytes <= 0 || c.Bytes > int64(remaining)-reserve {
					continue
				}
				tried[c.ID] = true
				remaining -= int(c.Bytes)
				id, err := h.importOne(ctx, c, int(c.Bytes))
				if err != nil {
					h.limits = append(h.limits, c.Name+" · "+err.Error())
					continue
				}
				r = h.builds[id]
			}
			b := r.Build
			if phase == "default" {
				if h.mainBuild(b) && h.preferred(b) && head.Compatible(r) {
					break
				}
				continue
			}
			if phase == "head" && b.Origin == "build-folder" && b.Kind != "merge" && b.Commit == "" && b.RevisionHint != "" && strings.HasPrefix(rev, b.RevisionHint) && h.preferred(b) {
				if size := h.baseFolderBytes(); size <= int64(remaining) {
					reserve = size
				}
			}
			if b.Commit != rev || b.Kind == "merge" || !h.preferred(b) {
				continue
			}
			if rev == h.head {
				if !h.exactHead(b) {
					continue
				}
			} else if head.ID != "" && !head.Compatible(r) {
				continue
			}
			break
		}
	}
}

// Resolve each available default once per selected record. New evidence
// can fill a missing slot. Refresh creates a new history and clears pins.
func (h *firmwareHistory) baselines(head fw.Record, history []fw.Point) map[string]string {
	if h.pinned == nil {
		h.pinned = map[string]map[string]string{}
	}
	base := ""
	if h.exactHead(head.Build) {
		base = h.base
	}
	defaults := fw.Baselines(base, head, history)
	if v := head.Build.Revision; v != nil && head.Build.Kind == "merge" && head.Build.PR == h.pr && v.Head == h.head && v.Base == h.base && h.base != "" {
		for _, p := range history {
			if p.Commit == h.base && p.Kind != "merge" {
				defaults["Merge base"] = p.ID
				break
			}
		}
	}
	if h.release != "" {
		delete(defaults, "Release")
		for _, p := range history {
			if p.Kind == "release" && p.Release == h.release && p.ID != head.ID {
				defaults["Release"] = p.ID
				break
			}
		}
	}
	for label, id := range h.pinned[head.ID] {
		if _, ok := h.builds[id]; ok {
			defaults[label] = id
		}
	}
	h.pinned[head.ID] = defaults
	return defaults
}

func (h *firmwareHistory) report(selected string) firmwareReport {
	r := firmwareReport{Catalog: h.catalog != "", Head: h.head, Base: h.base, Limits: slices.Clone(h.limits), Choices: h.choices, Deltas: map[string][]fw.Delta{}}
	r.Older = h.nextPage > 0
	for id, b := range h.builds {
		if b.ArtifactID > 0 {
			r.Loaded = append(r.Loaded, b.ArtifactID)
		}
		r.IDs = append(r.IDs, id)
	}
	slices.Sort(r.IDs)
	slices.SortStableFunc(r.IDs, func(a, b string) int { return h.builds[b].Build.Time.Compare(h.builds[a].Build.Time) })
	for _, id := range r.IDs {
		r.Builds = append(r.Builds, h.builds[id].Build)
	}
	if selected == "" {
		selected = h.defaultHead().ID
	}
	if selected == "" && h.localCoverage == nil {
		selected = h.reviewMerge().ID
		if selected == "" {
			for _, id := range r.IDs {
				if b := h.builds[id].Build; b.Origin != "" && h.preferred(b) {
					selected = id
					break
				}
			}
		}
		if selected != "" {
			if h.builds[selected].Build.Kind == "merge" {
				r.Limits = append(r.Limits, "No exact head build available. Showing the PR merge build.")
			} else {
				r.Limits = append(r.Limits, "No exact head build available. Showing historical evidence only.")
			}
		}
	}
	head, ok := h.builds[selected]
	if !ok {
		if selected == "" && h.localCoverage != nil {
			r.Execution = h.localCoverage
			r.LocalCoverage = true
		}
		r.Limits = append(r.Limits, "No exact head build available")
		return r
	}
	r.Selected = selected
	if h.exactHead(head.Build) {
		r.Execution = head.Execution
		if r.Execution == nil && h.localCoverage != nil {
			r.Execution = h.localCoverage
			r.LocalCoverage = true
		}
		inline := &firmwareInline{Tests: head.Tests}
		for _, x := range head.Issues {
			if x.Path != "" && x.Line > 0 {
				inline.Issues = append(inline.Issues, x)
			}
		}
		for _, x := range head.Symbols {
			if x.Path != "" && x.Line > 0 {
				inline.Symbols = append(inline.Symbols, x)
			}
		}
		if len(inline.Tests)+len(inline.Issues)+len(inline.Symbols) > 0 {
			r.Inline = inline
		}
	}
	for _, id := range r.IDs {
		b := h.builds[id]
		if b.Compatible(head) && b.Build.Kind != "merge" {
			// Large file and symbol series load individually on request.
			b.Symbols = nil
			if h.mainBuild(b.Build) {
				b.Build.Kind = "main"
			} else if b.Build.Kind == "main" {
				b.Build.Kind = "commit"
			}
			r.History = append(r.History, b.Point())
		}
	}
	r.Defaults = h.baselines(head, r.History)
	if h.exactHead(head.Build) && r.Defaults["Exact base"] == "" {
		r.Limits = append(r.Limits, "Exact compatible base unavailable")
	}
	if h.release != "" && r.Defaults["Release"] == "" && head.Build.Release != h.release {
		r.Limits = append(r.Limits, "Requested release unavailable for this target · "+h.release)
	}
	saved, err := h.savedBaseline(head)
	if err != nil {
		r.Limits = append(r.Limits, err.Error())
	}
	if saved != nil {
		r.Saved = &saved.Build
		// Keep the live pin set independent of the persistent selection.
		r.Defaults = maps.Clone(r.Defaults)
		r.Defaults[savedLabel] = "saved/" + saved.ID
	}
	for _, label := range []string{savedLabel, "Main", "Exact base", "Merge base"} {
		if r.Defaults[label] != "" {
			r.DefaultBaseline = label
			break
		}
	}
	for k, id := range r.Defaults {
		b := h.builds[id]
		if k == savedLabel {
			b = *saved
		}
		c := fw.Overview(b, head, h.comparisonRenames(b, head), h.budgets)
		for _, d := range c.Changes {
			if d.Regression || d.Kind == "Bytes" && (d.Name == "flash" || d.Name == "ram" || d.Name == "section/retained") {
				r.Deltas[k] = append(r.Deltas[k], d)
			}
		}
	}
	return r
}
func (h *firmwareHistory) compare(head fw.Record, base *fw.Record) fw.Comparison {
	if base == nil {
		return fw.Uncompared(head, h.budgets)
	}
	return fw.Compare(*base, head, h.comparisonRenames(*base, head), h.budgets)
}

func (h *firmwareHistory) comparisonRenames(b, head fw.Record) map[string]string {
	if h.base != "" && b.Build.Commit == h.base && h.exactHead(head.Build) {
		return h.renames
	}
	return nil
}

type firmwareCommit struct {
	SHA    string
	Commit struct {
		Committer struct{ Date time.Time }
		Tree      struct{ SHA string }
	}
	Parents []struct{ SHA string }
}

func (h *firmwareHistory) repositoryCommit(ctx context.Context, rev string) firmwareCommit {
	// rev is either a Git object ID from the review or a validated hex
	// abbreviation from the native version manifest.
	var result firmwareCommit
	data, err := firmwareRepoAPI(ctx, h.repo, "commits/"+rev, 2<<20)
	if err != nil || json.Unmarshal(data, &result) != nil || !isObjectID(result.SHA) || !strings.HasPrefix(result.SHA, rev) {
		return firmwareCommit{}
	}
	return result
}

func (h *firmwareHistory) folderRevision(ctx context.Context, hint, runSHA, event string) fw.FolderRevision {
	c := h.repositoryCommit(ctx, hint)
	if c.SHA == "" || c.Commit.Committer.Date.IsZero() {
		return fw.FolderRevision{}
	}
	v := fw.FolderRevision{SHA: c.SHA, Committed: c.Commit.Committer.Date.Unix()}
	if c.SHA == runSHA {
		return v
	}
	// A pull_request workflow can build a temporary merge instead. Require
	// both parents to match the pinned review, in order, even after the PR
	// was closed and GitHub's run no longer lists its pull request.
	if event != "pull_request" || h.pr <= 0 || runSHA != h.head || len(c.Parents) != 2 ||
		c.Parents[0].SHA != h.base || c.Parents[1].SHA != h.head || !isObjectID(h.base) || !isObjectID(h.head) {
		return fw.FolderRevision{}
	}
	v.Base, v.Head, v.PR = h.base, h.head, h.pr
	head := h.repositoryCommit(ctx, h.head)
	v.SameTree = head.SHA == h.head && isObjectID(c.Commit.Tree.SHA) && head.Commit.Tree.SHA == c.Commit.Tree.SHA
	return v
}

func (h *firmwareHistory) importFolder(ctx context.Context, c artifactChoice, attempt int64, data []byte, o fw.Options) (string, error) {
	var run struct {
		SHA                     string    `json:"head_sha"`
		Branch                  string    `json:"head_branch"`
		Time                    time.Time `json:"run_started_at"`
		Attempt                 int64     `json:"run_attempt"`
		Name, Conclusion, Event string
		Pulls                   []struct {
			Number int64
			Head   struct{ SHA string }
		} `json:"pull_requests"`
	}
	meta, err := firmwareGitHub(ctx, h.repo, fmt.Sprintf("runs/%d/attempts/%d", c.Run, attempt), 1<<20)
	if err != nil || json.Unmarshal(meta, &run) != nil || run.SHA != c.Commit || run.Name == "" || run.Attempt != attempt || run.Conclusion != "success" || run.Time.IsZero() {
		return "", errors.New("successful build attempt not confirmed")
	}
	b := fw.Build{Target: fw.Target{Repository: h.repo}, Workflow: run.Name, Run: c.Run, Attempt: attempt, Time: run.Time, Commit: c.Commit, Branch: run.Branch, Kind: "commit", Artifact: c.Name}
	if run.Event == "push" && run.Branch != "" && run.Branch == h.defaultBranch {
		b.Kind = "main"
	}
	if run.Event != "push" {
		b.Branch = ""
	}
	if run.Event == "pull_request" {
		b.Commit = ""
		for _, p := range run.Pulls {
			if p.Head.SHA == c.Commit && p.Number == h.pr && h.pr != 0 {
				b.Kind = "head"
				b.Branch = run.Branch
				b.PR = h.pr
				b.Commit = c.Commit
				break
			}
		}
	}
	if c.Digest != "" {
		o.ResolveFolder = func(hint string) fw.FolderRevision {
			return h.folderRevision(ctx, hint, c.Commit, run.Event)
		}
	}
	records, err := fw.ReadFolder(ctx, data, b, o)
	if err != nil {
		return "", err
	}
	if len(h.builds)+len(records) > 128 {
		return "", errors.New("history window full")
	}
	selected := records[0].ID
	for _, r := range records {
		if _, err = h.retain(r); err != nil {
			return "", err
		}
		if h.primary != nil && r.Build.Target == *h.primary {
			selected = r.ID
		}
	}
	return selected, nil
}

// A user-requested batch stays within the chosen target and variant. Actual
// compatibility is checked again on normalized records before comparison.
func (h *firmwareHistory) earlier(ctx context.Context, id string) error {
	head, ok := h.builds[id]
	if !ok || head.ArtifactID <= 0 {
		return errors.New("select an Actions build first")
	}
	left, count, attempts := 64<<20, 0, 0
	for _, c := range h.choices {
		if c.ID <= 0 || c.ID >= head.ArtifactID || c.Expired || c.Bytes <= 0 || c.Bytes > int64(min(left, fw.MaxArchive)) {
			continue
		}
		if head.Build.Origin == "build-folder" {
			if fw.FolderAttempt(c.Name, c.Run) == 0 || !strings.HasSuffix(c.Name, "-build-folder-"+head.Build.Board+"-"+head.Build.Variant) {
				continue
			}
		} else if c.Name != head.Build.Artifact {
			continue
		}
		if _, ok := h.cached(c); ok {
			continue
		}
		if attempts >= 5 || ctx.Err() != nil {
			break
		}
		attempts++
		left -= int(c.Bytes)
		if _, err := h.importOne(ctx, c, int(c.Bytes)); err != nil {
			h.limits = append(h.limits, c.Name+" · "+err.Error())
			continue
		}
		count++
	}
	h.limits = append(h.limits, fmt.Sprintf("Earlier artifacts · %d loaded from %d attempts", count, attempts))
	return nil
}

func (h *firmwareHistory) series(selected, key string) (map[string]int64, error) {
	head, ok := h.builds[selected]
	if !ok || len(key) > 2048 || !(strings.HasPrefix(key, "symbol/") || strings.HasPrefix(key, "file/")) {
		return nil, errors.New("invalid series")
	}
	series := map[string]int64{}
	for id, b := range h.builds {
		if b.Compatible(head) && b.Build.Kind != "merge" {
			if n, ok := b.MetricsFor(h.comparisonRenames(b, head))[key]; ok {
				series[id] = n
			}
		}
	}
	return series, nil
}

// A workflow run number changes the name on each build. Match a configured
// native target by its stable fields before spending the automatic budget.
func (h *firmwareHistory) primaryFolder(c artifactChoice) bool {
	p := h.primary
	if p == nil || p.Repository != h.repo || p.Config != "build-folder" || p.Board == "" || p.Variant == "" || p.Component != "app" && p.Component != "bootloader" {
		return false
	}
	return strings.HasSuffix(c.Name, "-build-folder-"+p.Board+"-"+p.Variant)
}
