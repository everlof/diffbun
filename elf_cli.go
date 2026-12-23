package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	fw "review-lens/internal/firmware"
)

type elfOutput struct {
	firmwareDetail
	Cached         bool
	BaselineAction string
	BaselineBranch string `json:",omitempty"`
	BaselineCommit string `json:",omitempty"`
}

func elfCLI(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("review-lens elf", flag.ContinueOnError)
	flags.SetOutput(out)
	flags.Usage = func() {
		fmt.Fprintln(out, "Usage: review-lens elf [options] FILE")
		flags.PrintDefaults()
	}
	board := flags.String("target", "", "target name within this working directory (defaults to file name)")
	base := flags.String("base", "", "compare with a second ELF instead of the saved or default branch baseline")
	save := flags.Bool("save-baseline", false, "save or replace the local baseline with this image's summary")
	clear := flags.Bool("clear-baseline", false, "forget the baseline for this target and task set")
	full := flags.Bool("json", false, "include symbols and the complete current graph as JSON")
	var roots []fw.StackRoot
	flags.Func("task", "task entry symbol with optional allocation in bytes, ENTRY[:BYTES] (repeatable)", func(arg string) error {
		name, size, allocated := strings.Cut(arg, ":")
		if name == "" || slices.ContainsFunc(roots, func(t fw.StackRoot) bool { return t.Entry == name }) {
			return errors.New("expected a unique task entry")
		}
		root := fw.StackRoot{Context: "task", Entry: name}
		if allocated {
			n, err := strconv.ParseInt(size, 10, 64)
			if err != nil || n < 0 || n > 1<<40 {
				return errors.New("invalid stack allocation")
			}
			root.Allocation = &n
		}
		roots = append(roots, root)
		return nil
	})
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 1 || *save && *clear || *base != "" && (*save || *clear) {
		return errors.New("expected one ELF file and at most one baseline action. See review-lens elf --help")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	name := cmp.Or(*board, filepath.Base(flags.Arg(0)))
	slices.SortFunc(roots, func(a, b fw.StackRoot) int { return strings.Compare(a.Entry, b.Entry) })
	var tasks []string
	for _, r := range roots {
		tasks = append(tasks, r.Entry)
	}
	dir := filepath.Join(CacheDir(), "firmware", fw.Identity([]any{fw.Reader, "elf", cwd}))
	h := firmwareHistory{dir: dir, repo: "local/elf"}
	h.options.Repository = h.repo
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	current, hit, err := h.localImage(ctx, flags.Arg(0), name, tasks, roots, *full)
	if err != nil {
		return err
	}
	result := elfOutput{firmwareDetail: firmwareDetail{Current: current}, Cached: hit}
	var baseline *fw.Record
	if *base != "" {
		// Keep both images hot when comparing the same pair repeatedly.
		previous := firmwareHistory{dir: filepath.Join(h.dir, "comparison"), repo: h.repo, options: h.options}
		b, _, err := previous.localImage(ctx, *base, name, tasks, roots, false)
		if err != nil {
			return err
		}
		if !current.Compatible(b) {
			return errors.New("incompatible ELF architecture or target")
		}
		baseline = &b
		result.BaselineAction = "Explicit baseline"
	} else {
		baseline, err = h.savedBaseline(current)
		if err != nil {
			return err
		}
		if *save || *clear {
			expected := ""
			if baseline != nil {
				expected = baseline.ID
			}
			snapshot := current
			snapshot.Symbols = nil
			snapshot.Coverage = slices.DeleteFunc(slices.Clone(current.Coverage), func(k string) bool { return k == "symbols" || k == "debug" })
			if err := h.changeBaseline(snapshot, expected, *clear); err != nil {
				return err
			}
			if *clear {
				baseline = nil
				result.BaselineAction = "Baseline cleared"
			} else {
				baseline, err = h.savedBaseline(current)
				if err != nil {
					return err
				}
				result.BaselineAction = "Baseline saved"
			}
		} else if baseline != nil {
			result.BaselineAction = "Saved baseline"
		}
	}
	if baseline == nil {
		if b, branch, sha := h.branchImage(ctx, cwd, flags.Arg(0), current, tasks, roots); b != nil {
			baseline = b
			result.BaselineBranch, result.BaselineCommit = branch, sha
			result.BaselineAction = "Default branch · " + branch + " · " + shortSHA(sha)
			if *clear {
				result.BaselineAction = "Baseline cleared · " + result.BaselineAction
			}
		}
	}
	result.Baseline = baseline
	// The persisted CLI snapshot contains findings, stacks, platform
	// entries and section totals. Do not compare omitted symbol details.
	summary := current
	summary.Symbols = nil
	result.Comparison = h.compare(summary, baseline)
	if *full {
		return json.NewEncoder(out).Encode(result)
	}
	result.print(out, time.Since(start))
	return nil
}

// One bounded working slot per target. Even same-size replacements are
// checked against the image digest, independently of filesystem times.
func (h *firmwareHistory) localImage(ctx context.Context, path, name string, tasks []string, roots []fw.StackRoot, full bool) (fw.Record, bool, error) {
	data, err := artifactFile(path, fw.MaxArchive)
	if err != nil {
		return fw.Record{}, false, err
	}
	target, err := localELFTarget(h.repo, name, data, tasks)
	if err != nil {
		return fw.Record{}, false, err
	}
	if full {
		r, err := fw.ReadELF(ctx, data, target, roots)
		return r, false, err
	}
	slot := filepath.Join(h.dir, "recent", fw.Identity([]any{target, fw.ELFAnalyzer})+".json")
	var cached fw.Record
	if readAnalysisJSON(slot, 6<<20, &cached) && cached.Validate() == nil && cached.Build.Origin == "elf" && cached.Build.Target == target &&
		cached.ELFVersion == fw.ELFAnalyzer && cached.ID == cached.Identity(h.options) && fw.Identity(cached.Roots) == fw.Identity(roots) &&
		cached.Build.Digest == cached.ArchiveDigest && cached.ArchiveDigest == fw.Digest(data) {
		return cached, true, nil
	}
	r, err := fw.ReadELFOverview(ctx, data, target, roots)
	if err == nil && !writeAnalysisJSON(slot, 6<<20, r) {
		r.Limits = append(r.Limits, "Local analysis cache unavailable")
	}
	return r, false, err
}

func (r elfOutput) print(out io.Writer, elapsed time.Duration) {
	b := r.Current.Build
	mode := "scanned"
	if r.Cached {
		mode = "cached"
	}
	fmt.Fprintf(out, "%s · %s · %s in %s\n", b.Board, b.RevisionHint, mode, elapsed.Round(time.Microsecond))
	if g := r.Current.Graph; g != nil {
		count := func(n int, s string) string { return fmt.Sprintf("%d %s", n, plural(n, s)) }
		// Counts that are zero are left out. Tail calls are among the direct calls.
		line := []string{g.ISA, count(g.Functions, "function")}
		if g.Direct > 0 {
			calls := count(g.Direct, "direct call")
			if g.Tail > 0 {
				calls += fmt.Sprintf(" (%d tail)", g.Tail)
			}
			line = append(line, calls)
		}
		if g.Indirect > 0 {
			line = append(line, count(g.Indirect, "indirect transfer"))
		}
		fmt.Fprintln(out, strings.Join(line, " · "))
	}
	if r.Baseline != nil {
		fmt.Fprintln(out, r.BaselineAction, "·", r.Baseline.Build.RevisionHint)
	} else if r.BaselineAction != "" {
		fmt.Fprintln(out, r.BaselineAction)
	}
	for _, s := range r.Current.Stacks {
		n, complete := s.Estimate()
		value := "unknown"
		if s.Depth != nil {
			value = fw.Digits(n) + " B"
		}
		if s.Allocation != nil {
			value += " / " + fw.Digits(*s.Allocation) + " B allocated"
			if complete && n > *s.Allocation {
				value += " · " + fw.Digits(n-*s.Allocation) + " B over"
			}
		}
		if !complete {
			value += " · partial"
		}
		var names []string
		for _, f := range s.Frames {
			names = append(names, f.Name)
		}
		fmt.Fprintf(out, "%s · %s · %s · %s\n", s.Context, s.Name, value, strings.Join(names, " → "))
	}
	for _, finding := range r.Comparison.Findings {
		origin := ""
		if finding.BaselineOnly {
			origin = " · baseline only"
		}
		fmt.Fprintf(out, "%s%s · %s\n", finding.Status, origin, finding.Text)
	}
	for _, d := range r.Comparison.Changes {
		// These changes come from findings, which the lines above report with their status.
		if d.Kind == "Finding" || d.Kind == "Runtime report" || d.Kind == "Allocation" {
			continue
		}
		fmt.Fprintf(out, "%s · %s · %s → %s\n", d.Kind, d.Name, d.Before, d.After)
	}
	for _, limits := range [][]string{r.Current.Limits, r.Comparison.Limits} {
		for _, s := range limits {
			fmt.Fprintln(out, s)
		}
	}
}

func localELFTarget(repo, name string, data []byte, tasks []string) (fw.Target, error) {
	if len(data) < 64 {
		return fw.Target{}, errors.New("truncated ELF header")
	}
	flags := 36
	if data[4] == 2 {
		flags = 48
	}
	config := fw.Identity([]any{data[4:6], data[18:20], data[flags : flags+4], tasks})
	return fw.Target{Repository: repo, Board: name, Component: "firmware", Variant: "local", Config: config}, nil
}

// A filename such as main.elf is not proof of origin. Only use the
// identical tracked path from a local commit. Never fetch, build or check
// out another branch. Cache one snapshot per path and target by commit.
func (h *firmwareHistory) branchImage(ctx context.Context, cwd, path string, current fw.Record, tasks []string, roots []fw.StackRoot) (*fw.Record, string, string) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, "", ""
	}
	rel, err := filepath.Rel(cwd, abs)
	if err != nil || !filepath.IsLocal(rel) || !fw.Path(rel) {
		return nil, "", ""
	}
	repo := &Repo{Root: cwd}
	branch, sha, _ := localFirmwareBranch(ctx, repo)
	if sha == "" {
		return nil, "", ""
	}
	target := current.Build.Target
	slot := filepath.Join(h.dir, "branch", fw.Identity([]any{rel, target, fw.ELFAnalyzer})+".json")
	var cached struct {
		Commit string
		Record fw.Record
	}
	if readAnalysisJSON(slot, 6<<20, &cached) && cached.Commit == sha {
		r := &cached.Record
		if r.Validate() == nil && r.Build.Origin == "elf" && r.ID == r.Identity(h.options) && current.Compatible(*r) && fw.Identity(r.Roots) == fw.Identity(roots) {
			return r, branch, sha
		}
	}
	data, ok := analysisGit(repo, ctx.Done(), fw.MaxArchive, "cat-file", "blob", sha+":./"+rel)
	if !ok {
		return nil, "", ""
	}
	found, err := localELFTarget(h.repo, target.Board, data, tasks)
	if err != nil || found != target {
		return nil, "", ""
	}
	r, err := fw.ReadELFOverview(ctx, data, found, roots)
	if err != nil || !current.Compatible(r) {
		return nil, "", ""
	}
	cached.Commit, cached.Record = sha, r
	writeAnalysisJSON(slot, 6<<20, cached)
	return &r, branch, sha
}
