package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	fw "review-lens/internal/firmware"
)

// Snapshots live outside the rolling build list. Replacing an artifact or
// opening another PR must never silently move a user's baseline.
const savedLabel = "Saved baseline"

type savedFirmware struct {
	path   string
	info   os.FileInfo
	record fw.Record
}

func (h *firmwareHistory) baselinePath(r fw.Record) string {
	b := r.Build
	isa := ""
	if r.Graph != nil {
		isa = r.Graph.ISA
	}
	key := fw.Identity([]any{b.Target, b.Adapter, b.Analyzer, r.Schema, r.ELFVersion, isa})
	return filepath.Join(h.dir, "baselines", key+".json")
}

func (h *firmwareHistory) savedBaseline(head fw.Record) (*fw.Record, error) {
	if h.dir == "" {
		return nil, nil
	}
	path := h.baselinePath(head)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	invalid := errors.New("saved baseline is unreadable or incompatible")
	if err != nil || !info.Mode().IsRegular() {
		return nil, invalid
	}
	if s := h.saved; s != nil && s.path == path && os.SameFile(info, s.info) && info.ModTime() == s.info.ModTime() && info.Size() == s.info.Size() {
		return &s.record, nil
	}
	var b fw.Record
	if !readAnalysisJSON(path, 6<<20, &b) || b.Validate() != nil || b.ID != b.Identity(h.options) || b.Build.Kind == "merge" || !head.Compatible(b) || h.baselinePath(b) != path {
		return nil, invalid
	}
	h.saved = &savedFirmware{path, info, b}
	return &b, nil
}

func (h *firmwareHistory) changeBaseline(head fw.Record, expected string, clear bool) error {
	if h.dir == "" || head.Validate() != nil || head.ID != head.Identity(h.options) || !strings.EqualFold(head.Build.Repository, h.repo) {
		return errors.New("invalid baseline target")
	}
	if !clear && head.Build.Kind == "merge" {
		return errors.New("cannot save a synthetic merge as a baseline")
	}
	old, err := h.savedBaseline(head)
	if err != nil {
		return err
	}
	if old == nil && (expected != "" || clear) || old != nil && expected != old.ID {
		return errors.New("saved baseline changed. Refresh builds before editing it")
	}
	h.saved = nil
	path := h.baselinePath(head)
	if clear {
		if os.Remove(path) != nil {
			return errors.New("could not clear the saved baseline")
		}
		return nil
	}
	head.Execution = nil
	if head.Graph != nil {
		g := *head.Graph
		g.Nodes = nil
		head.Graph = &g
	}
	if !writeAnalysisJSON(path, 6<<20, head) {
		return errors.New("could not save the baseline locally")
	}
	return nil
}

func (h *firmwareHistory) baseline(head fw.Record, key string) (*fw.Record, error) {
	if key == "" {
		return nil, nil
	}
	if strings.HasPrefix(key, "saved/") {
		b, err := h.savedBaseline(head)
		if err != nil {
			return nil, err
		}
		if b == nil || key != "saved/"+b.ID {
			return nil, errors.New("saved baseline changed. Refresh builds")
		}
		return b, nil
	}
	b, ok := h.builds[key]
	if !ok || key == head.ID || b.Build.Kind == "merge" || !head.Compatible(b) {
		return nil, errors.New("incompatible baseline")
	}
	return &b, nil
}

// Resolve the local default in one Git process. origin/HEAD can refer to
// any branch, including one whose name contains a slash. Keep its exact tip
// for local comparisons, even if the ref moves while reading the image.
func localFirmwareBranch(ctx context.Context, repo *Repo) (branch, tip string, remote bool) {
	if repo == nil || repo.Root == "" {
		return
	}
	refs := []string{"refs/remotes/origin/HEAD", "refs/remotes/origin/main", "refs/remotes/origin/master", "refs/heads/main", "refs/heads/master", "refs/remotes/origin/develop", "refs/heads/develop"}
	args := append([]string{"for-each-ref", "--format=%(refname)%09%(symref)%09%(objectname)"}, refs...)
	data, ok := analysisGit(repo, ctx.Done(), 32<<10, args...)
	if !ok {
		return
	}
	tips := map[string]string{}
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || !isObjectID(fields[2]) {
			continue
		}
		if fields[0] == refs[0] && strings.HasPrefix(fields[1], "refs/remotes/origin/") {
			return strings.TrimPrefix(fields[1], "refs/remotes/origin/"), fields[2], true
		}
		tips[fields[0]] = fields[2]
	}
	for _, ref := range refs[1:] {
		if sha := tips[ref]; sha != "" {
			return strings.TrimPrefix(strings.TrimPrefix(ref, "refs/remotes/origin/"), "refs/heads/"), sha, false
		}
	}
	return
}

func firmwareDefaultBranch(ctx context.Context, repo *Repo, slug string, online bool) (string, string) {
	branch, tip, remote := localFirmwareBranch(ctx, repo)
	if !remote && online {
		var meta struct {
			Branch string `json:"default_branch"`
		}
		if data, err := firmwareRepoAPI(ctx, slug, "", 1<<20); err == nil && json.Unmarshal(data, &meta) == nil && meta.Branch != "" && meta.Branch != branch {
			return meta.Branch, ""
		}
	}
	return branch, tip
}

func (h *firmwareHistory) mainBuild(b fw.Build) bool {
	if b.PR != 0 || b.Kind != "main" && b.Kind != "commit" {
		return false
	}
	if h.defaultBranch == "" {
		return b.Kind == "main" || b.Branch == "main"
	}
	return b.Branch == h.defaultBranch || b.Branch == "" && h.defaultTip != "" && b.Commit == h.defaultTip
}
