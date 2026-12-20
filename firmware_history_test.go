package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"review-lens/internal/analysis"
	fw "review-lens/internal/firmware"
)

func demoFirmware(commit string) fw.Summary {
	return fw.Summary{Schema: fw.Schema, Build: fw.Build{Target: fw.Target{Repository: "acme/device", Board: "demo", Component: "radio", Variant: "release", Config: "cfg"}, Kind: "commit", Commit: commit, Workflow: "build", Artifact: "review-firmware-demo", Run: 42, Attempt: 1, Time: time.Unix(100, 0).UTC(), Toolchain: "cc", Optimization: "-Os", Analyzer: "demo/1", Adapter: "portable/1", Digest: strings.Repeat("f", 64)}, Regions: []fw.Region{{Name: "flash", Space: "flash", Used: 21}}}
}
func saveEvidence(t *testing.T, name string, v any) []byte {
	t.Helper()
	buf, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(name, buf, 0600); err != nil {
		t.Fatal(err)
	}
	return buf
}
func TestFirmwareHistorySurvivesExpiry(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REVIEW_LENS_FIRMWARE", dir)
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	src := &Source{Github: []string{"acme", "device"}, Head: strings.Repeat("1", 40), Base: strings.Repeat("2", 40), HeadMode: "commit"}
	load := func() *firmwareHistory { return newFirmwareHistory(context.Background(), src, nil, true) }
	file := filepath.Join(dir, "one.firmware.json")
	head := demoFirmware(src.Head)
	saveEvidence(t, file, head)
	first := load().report("")
	if first.Selected == "" || first.Defaults["Exact base"] != "" {
		t.Fatal(first)
	}
	head.Regions[0].Used = 29
	saveEvidence(t, file, head)
	second := load().report("")
	if second.Selected == first.Selected || len(second.History) != 1 || second.History[0].Metrics["flash"] != 29 {
		t.Fatal(second)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	base := demoFirmware(src.Base)
	base.Build.Run = 12
	base.Build.Kind = "merge"
	base.Build.PR = 5
	saveEvidence(t, file, base)
	after := load().report("")
	if after.Selected != second.Selected || after.Defaults["Exact base"] != "" {
		t.Fatal(after)
	}
	base.Build.Kind = "main"
	base.Build.Branch = "main"
	base.Build.PR = 0
	saveEvidence(t, file, base)
	after = load().report("")
	if after.Defaults["Exact base"] == "" || after.Defaults["Main"] != after.Defaults["Exact base"] {
		t.Fatal(after)
	}
}
func TestFirmwareGitHub(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("REVIEW_LENS_FIRMWARE", "")
	src := &Source{HeadMode: "commit", Head: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), PR: map[string]any{"number": float64(3)}, Github: []string{"acme", "device"}}
	t.Setenv("FW_TEST", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	const script = `#!/bin/sh
case "$2" in
 repos/acme/device/actions/artifacts\?per_page=100) cat "$FW_TEST/list" ;;
 repos/acme/device/actions/artifacts/123/zip) cat "$FW_TEST/archive" ;;
 repos/acme/device/actions/runs/42/attempts/1) cat "$FW_TEST/attempt" ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	b := demoFirmware(src.Head)
	b.Build.Kind = "head"
	b.Build.PR = 3
	buf := saveEvidence(t, filepath.Join(dir, "archive"), b)
	meta := map[string]any{"head_sha": src.Head, "name": "build", "run_attempt": 1, "conclusion": "success", "pull_requests": []any{map[string]any{"number": 3, "head": map[string]string{"sha": src.Head}}}}
	saveEvidence(t, filepath.Join(dir, "attempt"), meta)
	artifact := map[string]any{"name": b.Build.Artifact, "id": 123, "size_in_bytes": len(buf), "digest": "sha256:" + fw.Digest(buf), "workflow_run": map[string]any{"head_sha": src.Head, "id": 42}}
	saveEvidence(t, filepath.Join(dir, "list"), map[string]any{"artifacts": []any{artifact}})
	load := func(noGH bool) firmwareReport {
		return newFirmwareHistory(context.Background(), src, nil, noGH).report("")
	}
	if x := load(true); len(x.Choices) != 0 || x.Selected != "" {
		t.Fatal("ignored --no-gh", x)
	}
	meta["conclusion"] = "failure"
	saveEvidence(t, filepath.Join(dir, "attempt"), meta)
	if x := load(false); x.Selected != "" || !strings.Contains(fmt.Sprint(x.Limits), "attempt") {
		t.Fatal("failed run", x)
	}
	meta["conclusion"] = "success"
	saveEvidence(t, filepath.Join(dir, "attempt"), meta)
	if x := load(false); x.Selected == "" {
		t.Fatal("successful run", x)
	}
}

func TestFirmwareAutomaticTargetAndPinnedBaselines(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FW_TEST", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	const script = `#!/bin/sh
case "$2" in
 repos/acme/device/actions/artifacts/*/zip) name=$(basename "$(dirname "$2")"); cat "$FW_TEST/$name.archive" ;;
 repos/acme/device/actions/runs/*/attempts/1) name=$(basename "$(dirname "$(dirname "$2")")"); cat "$FW_TEST/$name.run" ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	h := &firmwareHistory{dir: t.TempDir(), repo: "acme/device", head: strings.Repeat("a", 40), base: strings.Repeat("b", 40), builds: map[string]fw.Record{}}
	h.options.Repository = h.repo
	head := demoFirmware(h.head)
	h.primary = &head.Build.Target
	offer := func(run int64, rev, variant, analyzer string) {
		b := demoFirmware(rev)
		b.Build.Run, b.Build.Variant, b.Build.Analyzer = run, variant, analyzer
		saveEvidence(t, filepath.Join(dir, fmt.Sprint(run)+".run"), map[string]any{"head_sha": rev, "name": "build", "run_attempt": 1, "conclusion": "success"})
		data := saveEvidence(t, filepath.Join(dir, fmt.Sprint(run)+".archive"), b)
		h.choices = append(h.choices, artifactChoice{ID: run, Run: run, Commit: rev, Name: b.Build.Artifact, Bytes: int64(len(data)), Digest: fw.Digest(data)})
	}
	offer(1, h.base, "release", "old")
	offer(2, h.head, "debug", "demo/1")
	offer(3, h.head, "release", "demo/1")
	offer(4, h.base, "release", "demo/1")
	h.autoCI(context.Background(), fw.AutoLimit)
	got := h.report("")
	if h.builds[got.Selected].Build.Run != 3 || h.builds[got.Defaults["Exact base"]].Build.Run != 4 {
		t.Fatal(got)
	}
	for _, id := range []string{"v1", "v2"} {
		r := fw.Record{ID: id, Summary: demoFirmware(strings.Repeat("c", 40))}
		r.Build.Kind, r.Build.Release, r.Build.Time = "release", id, time.Unix(int64(100+len(h.builds)), 0)
		h.builds[id] = r
		if chosen := h.report(got.Selected).Defaults["Release"]; chosen != "v1" {
			t.Fatal("moved pinned release", chosen)
		}
	}
	h.pinned = nil
	if h.report("").Defaults["Release"] != "v2" {
		t.Fatal("refresh missed latest release")
	}
}

func TestFirmwareConfiguredBuildAndRelease(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REVIEW_LENS_FIRMWARE", dir)
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	src := &Source{Github: []string{"acme", "device"}, Head: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), HeadMode: "commit"}
	for i, spec := range []struct{ commit, name, release string }{
		{src.Base, "preferred", ""},
		{src.Head, "preferred", ""},
		{src.Head, "alternate", ""},
		{strings.Repeat("c", 40), "preferred", "v1"},
		{strings.Repeat("d", 40), "preferred", "v2"},
	} {
		s := demoFirmware(spec.commit)
		s.Build.Run, s.Build.Artifact, s.Build.Time = int64(i+1), spec.name, time.Unix(int64(100+i), 0)
		if spec.release != "" {
			s.Build.Kind, s.Build.Release = "release", spec.release
		}
		saveEvidence(t, filepath.Join(dir, fmt.Sprint(i)+".firmware.json"), s)
	}
	load := func(release string) *firmwareHistory {
		saveEvidence(t, filepath.Join(dir, "settings.json"), map[string]string{"Artifact": "preferred", "Release": release})
		return newFirmwareHistory(context.Background(), src, nil, true)
	}
	h := load("v1")
	r := h.report("")
	if h.builds[r.Selected].Build.Artifact != "preferred" || h.builds[r.Defaults["Release"]].Build.Release != "v1" || r.Defaults["Exact base"] == "" {
		t.Fatal(r)
	}
	if h.report(r.Defaults["Release"]).Defaults["Exact base"] != "" {
		t.Fatal("historical comparison attributed to reviewed PR")
	}
	if missing := load("v3").report(""); missing.Defaults["Release"] != "" || !strings.Contains(fmt.Sprint(missing.Limits), "v3") {
		t.Fatal(missing)
	}
}

func TestCatalogSummaryMigration(t *testing.T) {
	dir := t.TempDir()
	h := &firmwareHistory{dir: dir, repo: "acme/device", builds: map[string]fw.Record{}}
	r := fw.Record{Summary: demoFirmware(""), ArchiveDigest: strings.Repeat("c", 64)}
	r.Build.Origin, r.Build.Adapter, r.Build.Attempt, r.Build.Run = "catalog", "catalog/1", 0, 0
	r.Coverage = []string{"regions", "protocol", "capability"}
	r.ID = r.Identity(h.options)
	saveEvidence(t, filepath.Join(dir, summarySlot(r)), r)
	h.load(context.Background())
	oldID := r.ID
	r.Build.Adapter = "catalog/2"
	r.ID = r.Identity(h.options)
	converted, ok := h.builds[r.ID]
	if !ok || converted.ID == oldID || converted.Has("capability") || converted.Has("protocol") || converted.Metrics()["flash"] != 21 {
		t.Fatal(h.builds)
	}
	if _, err := h.retain(r); err != nil {
		t.Fatal(err)
	}
	h.builds = map[string]fw.Record{}
	h.load(context.Background())
	if len(h.builds) != 1 || !h.builds[r.ID].Has("capability") {
		t.Fatal(h.builds)
	}
}

func TestFirmwareFolderSummaryMigration(t *testing.T) {
	h := &firmwareHistory{dir: t.TempDir(), repo: "acme/device", builds: map[string]fw.Record{}}
	r := fw.Record{Summary: demoFirmware(""), ArchiveDigest: strings.Repeat("c", 64)}
	r.Build.Origin, r.Build.Adapter, r.Build.Component = "build-folder", "build-folder/1", "app"
	r.Build.RevisionHint = "aaaaaaa"
	r.Regions[0].Name = "BOOTLOADER_FLASH"
	r.Coverage = []string{"regions", "sections"}
	r.ID = r.Identity(h.options)
	slot := summarySlot(r)
	saveEvidence(t, filepath.Join(h.dir, slot), r)
	h.load(context.Background())
	oldID := r.ID
	r.Build.Adapter = "build-folder/2"
	r.ID = r.Identity(h.options)
	converted, ok := h.builds[r.ID]
	if !ok || converted.ID == oldID || converted.Has("regions") || !converted.Has("sections") ||
		len(converted.Regions) != 0 || summarySlot(converted) != slot {
		t.Fatal("cached application inherited bootloader sizes", h.builds)
	}
}

func TestFirmwarePlatformEvidence(t *testing.T) {
	source := `static int pending;
static void handle(void){pending=1;}
static void task(void){int n=pending;}
void setup(void){
 IRQ_CONNECT(1, 0, handle, 0, 0);
 xTaskCreate(task, "worker", 128, 0, 0, 0);
}
`
	name := "src/clock.c"
	p := cSources{texts: map[string]string{name: source}, docs: map[string]*analysis.CDocument{name: analysis.ParseC([]byte(source))}}
	ns := p.platform(context.Background(), []string{name}, map[string][]string{name: strings.Split(source, "\n")}, map[string]map[int]bool{name: {2: true, 5: true}})
	if len(ns) != 2 || !strings.Contains(ns[1].Explanation, "write") || !strings.Contains(ns[1].Explanation, "FreeRTOS task") || !strings.Contains(ns[1].Explanation, "interrupt") {
		t.Fatal(ns)
	}
}

func TestDocumentedFirmwareExamples(t *testing.T) {
	text, err := os.ReadFile("docs/c-firmware-roadmap.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := regexp.MustCompile("(?s)```json\\n(.*?)\\n```").FindAllSubmatch(text, -1)
	if len(blocks) != 3 {
		t.Fatal("expected context, evidence, and settings examples")
	}
	dir := t.TempDir()
	t.Setenv("REVIEW_LENS_FIRMWARE", dir)
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	src := &Source{HeadMode: "commit", Head: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), Github: []string{"acme", "device"}, PR: map[string]any{"number": float64(17)}}
	for i, name := range []string{src.Head + ".context.json", "demo.firmware.json", "settings.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), blocks[i][1], 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	h := newFirmwareHistory(ctx, src, nil, true)
	if r := h.report(""); r.Selected == "" || len(h.budgets) != 1 || !h.builds[r.Selected].Has("protocol") {
		t.Fatal(r)
	}
	p := cSources{rev: src.Head, sizes: map[string]int{"src/timer.c": 16}, texts: map[string]string{}, oids: map[string]string{}, left: symbolByteLimit}
	var side cSide
	units, limits := fw.Commands(ctx, p.capture(src, &side), src.Head, "capture", p.sizes)
	if len(units) != 1 || len(limits) > 0 || len(units[0].Limits) > 0 || units[0].Resolve("src/timer.c", "clock.h", true, p.sizes) != "build/generated/clock.h" {
		t.Fatal(units, limits, side)
	}
}

func TestFirmwareInlineOnlyForReviewedHead(t *testing.T) {
	head := demoFirmware(strings.Repeat("a", 40))
	h := &firmwareHistory{head: head.Build.Commit, base: strings.Repeat("b", 40), pr: 7, builds: map[string]fw.Record{}}
	head.Tests = []fw.TestResult{{Name: "timer", Path: "src/clock.c", Function: "wait", Line: 2, Result: "passed"}}
	head.Issues = []fw.Issue{{ID: "demo", Text: "test output", Severity: 1, Path: "src/clock.c", Line: 3}}
	head.Symbols = []fw.Symbol{{Name: "wait", Scope: "static", Path: "src/clock.c", Line: 2, Bytes: 47, Section: "code"}}
	h.builds["head"] = fw.Record{ID: "head", Summary: head}
	if inline := h.report("").Inline; inline == nil || len(inline.Tests) != 1 || len(inline.Symbols) != 1 || len(inline.Issues) != 1 {
		t.Fatal("missing inline evidence")
	}
	for _, b := range []struct {
		kind, commit string
		pr           int64
	}{{"merge", h.head, 7}, {"head", h.head, 8}, {"main", h.base, 0}, {"commit", "", 0}} {
		other := head
		other.Build.Kind, other.Build.Commit, other.Build.PR = b.kind, b.commit, b.pr
		h.builds["other"] = fw.Record{ID: "other", Summary: other}
		if h.report("other").Inline != nil {
			t.Fatalf("incorrect source attribution for %s", b.kind)
		}
	}
	if v, err := h.series("head", "symbol/src/clock.c/static/wait"); err != nil || v["head"] != 47 {
		t.Fatal("missing symbol time series", err)
	}
}

func TestFirmwarePrimaryBuildFolder(t *testing.T) {
	h := &firmwareHistory{repo: "acme/device", primary: &fw.Target{Repository: "acme/device", Board: "demo", Component: "app", Variant: "release", Config: "build-folder"}}
	for _, prefix := range []string{"firmware--41-1-", "firmware-42-2-"} {
		if !h.primaryFolder(artifactChoice{Name: prefix + "build-folder-demo-release"}) || h.primaryFolder(artifactChoice{Name: prefix + "build-folder-demo-debug"}) {
			t.Fatal("wrong native target selection")
		}
	}
	h.primary.Repository = "acme/unrelated"
	if h.primaryFolder(artifactChoice{Name: "firmware-43-1-build-folder-demo-release"}) {
		t.Fatal("cross-repository selection")
	}
}

func TestFirmwareLocalCoveragePinning(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REVIEW_LENS_FIRMWARE", dir)
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	src := &Source{Github: []string{"acme", "device"}, Head: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), HeadMode: "commit"}
	load := func() *firmwareHistory { return newFirmwareHistory(context.Background(), src, nil, true) }
	data := []byte("SF:timer.c\nDA:3,1\nend_of_record\n")
	if err := os.WriteFile(filepath.Join(dir, src.Base+".lcov"), data, 0600); err != nil {
		t.Fatal(err)
	}
	if load().report("").Execution != nil {
		t.Fatal("coverage from different revision")
	}
	if err := os.WriteFile(filepath.Join(dir, src.Head+".lcov"), data, 0600); err != nil {
		t.Fatal(err)
	}
	h := load()
	if r := h.report(""); r.Execution == nil || !r.LocalCoverage || r.Selected != "" {
		t.Fatal("missing standalone LCOV")
	}
	h.builds["main"] = fw.Record{Summary: demoFirmware(src.Base), ID: "main"}
	if h.report("main").Execution != nil {
		t.Fatal("local coverage attached to historical build")
	}
	merge := demoFirmware(src.Head)
	merge.Build.Kind = "merge"
	h.builds["merge"] = fw.Record{Summary: merge, ID: "merge", Execution: h.localCoverage}
	if h.report("merge").Execution != nil {
		t.Fatal("merge evidence attached to head")
	}
	h.builds["head"] = fw.Record{Summary: demoFirmware(src.Head), ID: "head", Execution: &fw.LCOV{Skipped: 3}}
	if r := h.report("head"); r.LocalCoverage || r.Execution.Skipped != 3 {
		t.Fatal("local coverage overrode build-specific evidence")
	}
	src.HeadMode = "worktree"
	if load().report("").Execution != nil {
		t.Fatal("claimed coverage of uncommitted changes")
	}
}

func TestFirmwareShortRevisionReservesBase(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("REQUEST", filepath.Join(dir, "request"))
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte("#!/bin/sh\necho \"$2\" >> \"$REQUEST\"\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	target := fw.Target{Repository: "acme/device", Board: "demo", Component: "app", Variant: "release", Config: "build-folder"}
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	choice := func(run int64, rev string) artifactChoice {
		return artifactChoice{ID: run, Run: run, Commit: rev, Name: fmt.Sprintf("firmware-%d-1-build-folder-demo-release", run), Bytes: 100, Digest: "abc"}
	}
	one := choice(1, head)
	r := fw.Record{ID: "first", ArtifactID: 1, ArchiveDigest: one.Digest}
	r.Build = fw.Build{Target: target, Kind: "commit", Origin: "build-folder", RevisionHint: head[:8], Run: one.Run, Artifact: one.Name}
	h := firmwareHistory{repo: target.Repository, primary: &target, head: head, base: base, choices: []artifactChoice{one, choice(2, head), choice(3, base)}, builds: map[string]fw.Record{r.ID: r}}
	if _, ok := h.cached(one); ok {
		t.Fatal("legacy summary blocked rechecking its manifest")
	}
	r.Build.Revision = &fw.FolderRevision{Committed: 100}
	h.builds[r.ID] = r
	h.autoCI(context.Background(), 100)
	got, err := os.ReadFile(os.Getenv("REQUEST"))
	if err != nil || string(got) != "repos/acme/device/actions/artifacts/3/zip\n" || h.defaultHead().ID != "" {
		t.Fatal("expected only the base request and no exact head", string(got), err)
	}
}

func TestFirmwareRepositoryCommitEvidence(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FW_TEST", dir)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(`#!/bin/sh
case "$2" in
 repos/acme/device/commits/*) cat "$FW_TEST/${2##*/}" ;;
 *) exit 1 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	head, base, merge := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	h := firmwareHistory{repo: "acme/device", pr: 7, head: head, base: base, builds: map[string]fw.Record{}}
	save := func(key, sha, tree string, parents ...string) {
		var links []map[string]string
		for _, p := range parents {
			links = append(links, map[string]string{"sha": p})
		}
		saveEvidence(t, filepath.Join(dir, key), map[string]any{"sha": sha, "commit": map[string]any{"committer": map[string]any{"date": time.Unix(100, 0).UTC()}, "tree": map[string]string{"sha": tree}}, "parents": links})
	}
	save(head, head, base)
	save(head[:8], head, base)
	if v := h.folderRevision(context.Background(), head[:8], head, "push"); v.SHA != head || v.Committed != 100 {
		t.Fatal("missing repository commit", v)
	}
	resolve := func(event string) fw.FolderRevision {
		return h.folderRevision(context.Background(), merge[:8], head, event)
	}
	for _, parents := range [][]string{{head}, {head, base}, {merge, head}} {
		save(merge[:8], merge, base, parents...)
		if v := resolve("pull_request"); v.SHA != "" {
			t.Fatal("unrelated commit matched", v)
		}
	}
	save(merge[:8], merge, base, base, head)
	if v := resolve("push"); v.SHA != "" {
		t.Fatal("assigned a merge to a push")
	}
	v := resolve("pull_request")
	if v.SHA != merge || !v.SameTree || v.PR != 7 || v.Base != base || v.Head != head {
		t.Fatal("missing merge proof", v)
	}
	r := fw.Record{ID: "merged", Summary: demoFirmware(merge), Execution: &fw.LCOV{}}
	r.Build.Kind, r.Build.PR, r.Build.Revision = "merge", 7, &v
	h.builds[r.ID] = r
	h.builds["base"] = fw.Record{ID: "base", Summary: demoFirmware(base)}
	rep := h.report(r.ID)
	if rep.Defaults["Merge base"] != "base" || rep.Defaults["Exact base"] != "" || rep.Execution != nil || rep.Inline != nil || h.defaultHead().ID != "" {
		t.Fatal("merge attached to the PR head", rep)
	}
	save(head, head, head)
	if v := resolve("pull_request"); v.SameTree || v.SHA != merge {
		t.Fatal("unequal trees reported as equal", v)
	}
}

func TestFirmwareDefaultBranchDiscovery(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FW_TEST", dir)
	t.Setenv("REVIEW_LENS_FIRMWARE", "")
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	const script = `#!/bin/sh
case "$2" in
 repos/acme/device) echo '{"default_branch":"trunk"}' ;;
 repos/acme/device/actions/artifacts\?per_page=100) cat "$FW_TEST/list" ;;
 repos/acme/device/actions/artifacts/*/zip) name=$(basename "$(dirname "$2")"); echo "$name" >> "$FW_TEST/requests"; cat "$FW_TEST/$name.archive" ;;
 repos/acme/device/actions/runs/*/attempts/1) name=$(basename "$(dirname "$(dirname "$2")")"); cat "$FW_TEST/$name.run" ;;
 *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	src := &Source{HeadMode: "commit", Head: strings.Repeat("a", 40), Base: strings.Repeat("b", 40), PR: map[string]any{"number": float64(3)}, Github: []string{"acme", "device"}}
	var artifacts []any
	offer := func(id int, rev, branch, variant string) {
		b := demoFirmware(rev)
		b.Build.Run = int64(id)
		b.Build.Variant = variant
		b.Build.Branch = "producer-claim"
		b.Build.Time = time.Unix(int64(id), 0)
		run := map[string]any{"head_sha": rev, "name": "build", "run_attempt": 1, "conclusion": "success", "head_branch": branch, "event": "push"}
		saveEvidence(t, filepath.Join(dir, fmt.Sprint(id)+".run"), run)
		data := saveEvidence(t, filepath.Join(dir, fmt.Sprint(id)+".archive"), b)
		artifacts = append(artifacts, map[string]any{"name": b.Build.Artifact, "id": id, "size_in_bytes": len(data), "digest": "sha256:" + fw.Digest(data), "workflow_run": map[string]any{"head_sha": rev, "head_branch": branch, "id": id}})
	}
	offer(1, src.Base, "release-branch", "release")
	offer(2, src.Head, "feature", "release")
	offer(3, strings.Repeat("c", 40), "trunk", "release")
	offer(4, strings.Repeat("d", 40), "trunk", "release")
	offer(5, strings.Repeat("e", 40), "trunk", "debug")
	offer(6, strings.Repeat("f", 40), "main", "release")
	saveEvidence(t, filepath.Join(dir, "list"), map[string]any{"artifacts": artifacts})
	h := newFirmwareHistory(t.Context(), src, nil, false)
	r := h.report("")
	if r.DefaultBaseline != "Main" || h.builds[r.Defaults["Main"]].Build.Run != 4 || h.builds[r.Defaults["Exact base"]].Build.Run != 1 {
		t.Fatal(r.Defaults, r.Limits)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "requests")); string(got) != "2\n5\n4\n1\n" {
		t.Fatalf("download order %q", got)
	}
	later := h.builds[r.Defaults["Main"]]
	later.ID = "later"
	later.Build.Time = time.Unix(100, 0)
	h.builds[later.ID] = later
	if h.report("").Defaults["Main"] != r.Defaults["Main"] {
		t.Fatal("baseline moved during review")
	}
	h.pinned = nil
	if h.report("").Defaults["Main"] != "later" {
		t.Fatal("missed newer compatible build")
	}
	h.defaultBranch = "other"
	h.pinned = nil
	if h.report("").DefaultBaseline != "Exact base" {
		t.Fatal("missing exact fallback")
	}
}

func TestFirmwareMergeUsesDefaultBranch(t *testing.T) {
	h := firmwareHistory{head: strings.Repeat("a", 40), base: strings.Repeat("b", 40), defaultBranch: "trunk", defaultTip: strings.Repeat("c", 40), pr: 7, builds: map[string]fw.Record{}}
	add := func(id, sha, kind string, stamp int64) fw.Record {
		r := fw.Record{ID: id, Summary: demoFirmware(sha)}
		r.Build.Kind, r.Build.Time, r.Build.Origin = kind, time.Unix(stamp, 0), "build-folder"
		h.builds[id] = r
		return r
	}
	merge := add("merge", strings.Repeat("d", 40), "merge", 101)
	merge.Build.PR = h.pr
	merge.Build.Revision = &fw.FolderRevision{Head: h.head, Base: h.base, PR: h.pr, SHA: merge.Build.Commit}
	h.builds["merge"] = merge
	add("base", h.base, "commit", 100)
	add("tip", h.defaultTip, "commit", 102)
	pr := add("other", strings.Repeat("f", 40), "head", 103)
	pr.Build.Branch, pr.Build.PR = "trunk", 99
	h.builds["other"] = pr
	if r := h.report(""); r.Selected != "merge" || r.DefaultBaseline != "Main" || r.Defaults["Main"] != "tip" || r.Defaults["Merge base"] != "base" {
		t.Fatal(r.Selected, r.Defaults)
	}
	delete(h.builds, "tip")
	if r := h.report(""); r.DefaultBaseline != "Merge base" {
		t.Fatal(r.Defaults)
	}
	delete(h.builds, "base")
	if r := h.report(""); r.DefaultBaseline != "" {
		t.Fatal(r.Defaults)
	}
}
