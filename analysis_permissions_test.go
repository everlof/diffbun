package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"review-lens/internal/permissions"
)

func TestPermissionsAddedDeletedAndCached(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	sourceWrite(t, root, "before.json", `{"Statement":[
 {"Effect":"Deny","Action":"s3:DeleteObject","Resource":"*"}
]}`)
	sourceGit(t, root, "add", "before.json")
	sourceGit(t, root, "commit", "-qm", "Before")
	if err := os.Remove(filepath.Join(root, "before.json")); err != nil {
		t.Fatal(err)
	}
	sourceWrite(t, root, "app/AndroidManifest.xml", `<manifest xmlns:android="http://schemas.android.com/apk/res/android">
 <uses-permission android:name="android.permission.CAMERA"/>
</manifest>`)
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "After")
	args := sourceArgs(root)
	args.Sources = []string{"HEAD^..HEAD"}
	src, byPath := sourceLoad(t, args)
	files := []*FileDiff{byPath["app/AndroidManifest.xml"], byPath["before.json"]}
	ScoreHeuristics(files)
	j := NewJevChat(src, files, args)
	if !hasAnalysis(j, true) || hasAnalysis(j, false) {
		t.Fatal("permission-only local review expected")
	}
	report := analyzeFiles(src, files, "", "test", nil, true)
	if report.Checked != 2 || report.PermissionFiles != 2 || len(report.Findings) != 2 || report.Skipped != 0 {
		t.Fatal(report)
	}
	first, second := report.Findings[0], report.Findings[1]
	if first.Permission == nil || !first.Permission.High || !first.Removed || first.OldLine != 2 || second.Removed || second.Line != 2 || second.Permission.Platform != "Android" {
		t.Fatal(report.Findings)
	}
	if shared := analyzeFiles(src, files, "", "test", nil, false); len(shared.Findings) != 0 {
		t.Fatal("policy context appeared on shared link")
	}
	// No source remains accessible to a second process. Both committed blobs
	// must still resolve through the per-format cache.
	files[0].Content = nil
	copySource := *src
	copySource.Base, copySource.Head = strings.Repeat("a", 40), strings.Repeat("b", 40)
	if warm := analyzeFiles(&copySource, files, "", "test", nil, true); !reflect.DeepEqual(warm, report) {
		t.Fatalf("warm: %+v", warm)
	}
}

func TestPermissionsSinceReviewIncludesRevertedPolicy(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	sourceWrite(t, root, "temporary.json", `{"Statement":{"Effect":"Allow","Action":"*","Resource":"*"}}`)
	sourceGit(t, root, "add", "temporary.json")
	sourceGit(t, root, "commit", "-qm", "Grant")
	saved := sourceGit(t, root, "rev-parse", "HEAD")
	if err := os.Remove(filepath.Join(root, "temporary.json")); err != nil {
		t.Fatal(err)
	}
	sourceGit(t, root, "commit", "-qam", "Revert")
	args := sourceArgs(root)
	args.Sources = []string{"main...feature"}
	src, byPath := sourceLoad(t, args)
	if byPath["temporary.json"] != nil {
		t.Fatal("reverted policy in full diff")
	}
	s := testServer(t, "")
	s.Hub.Jev = NewJevChat(src, nil, args)
	if _, err := s.comparisonPage(src, args, saved); err != nil {
		t.Fatal(err)
	}
	query := "/api/analysis?build=" + s.Hub.Build + "&since=" + saved
	response := serverRequest(t, s, "GET", query, "", map[string]string{"X-Lens-Token": s.Hub.PageToken})
	if response.Code != 200 || !strings.Contains(response.Body.String(), "Allow removed") || len(s.analysis.report.Findings) > 0 {
		t.Fatal("expected a deletion only in the checkpoint report", response.Code)
	}
}

func TestPermissionsFrozenWorktreeAndIncomplete(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	path := ".github/workflows/test.yml"
	sourceWrite(t, root, path, "permissions:\n  contents: read\njobs: {}\n")
	sourceWrite(t, root, "policy.json", `{"Statement":{"Effect":"Deny","Action":"s3:*","Resource":"*"}}`)
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Before")
	sourceWrite(t, root, path, "permissions:\n  contents: write\njobs: {}\n")
	sourceWrite(t, root, "policy.json", `{"Statement":[`)
	args := sourceArgs(root)
	args.Worktree = true
	src, byPath := sourceLoad(t, args)
	files := []*FileDiff{byPath[path], byPath["policy.json"]}
	ScoreHeuristics(files)
	sourceWrite(t, root, path, "permissions: read-all\n")
	r := analyzeFiles(src, files, "", "test", nil, true)
	if r.PermissionFiles != 1 || len(r.Findings) != 1 || r.Findings[0].Line != 2 || r.Findings[0].After != "contents: write" {
		t.Fatalf("%+v", r)
	}
	if r.Skipped != 1 || r.SkippedPermissions != 1 || !reflect.DeepEqual(r.IncompletePermissions, []permissionIssue{{"policy.json", "syntax"}}) {
		t.Fatalf("%+v", r)
	}
}

func TestPermissionsSkipUnrelatedJSONBeforeGitReads(t *testing.T) {
	src := &Source{Repo: &Repo{}, HeadMode: "commit", Base: strings.Repeat("a", 40)}
	var files []*FileDiff
	other := `{"name":"example"}`
	for range 200 {
		files = append(files, &FileDiff{Path: "other.json", Content: &other})
	}
	policy := `{"Statement":{"Effect":"Allow","Action":"*","Resource":"*"}}`
	files = append(files, &FileDiff{Path: "role.json", Status: "A", Content: &policy})
	if r := analyzeFiles(src, files, "", "test", nil, true); len(r.Findings) != 1 || r.Skipped != 0 {
		t.Fatal(r)
	}
	deletion := &FileDiff{Path: "role.json", Content: &other, Hunks: []*Hunk{{Lines: []*Line{{T: 2, Text: policy}}}}}
	if unrelatedConfig(deletion, deletion.Content) {
		t.Fatal("removed policy was ignored")
	}
}

func TestPermissionsIgnoreAssetCatalogMetadata(t *testing.T) {
	src := &Source{Repo: &Repo{}, HeadMode: "worktree", Base: strings.Repeat("a", 40)}
	var files []*FileDiff
	for i := range 150 {
		path := fmt.Sprintf("iOS/Media.xcassets/pusher apps/icon_%d.imageset/Contents.json", i)
		files = append(files, &FileDiff{Path: path, Status: "A", Kind: "asset"})
	}
	if hasAnalysis(&JevChat{Source: src, Files: files}, true) {
		t.Fatal("asset metadata alone offered static analysis")
	}
	// A similarly named policy outside the catalog must still get a turn.
	policy := `{"Statement":{"Effect":"Allow","Action":"*","Resource":"*"}}`
	files = append(files, &FileDiff{Path: "policies/Contents.json", Status: "A", Content: &policy})
	report := analyzeFiles(src, files, "", "test", nil, true)
	if report.Skipped != 0 || len(report.IncompletePermissions) != 0 || len(report.Findings) != 1 {
		t.Fatalf("assets affected policy coverage: %+v", report)
	}
}

func TestPermissionsCapturedAdditions(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	sourceWrite(t, root, "settings.json", `{"theme":"blue"}`)
	sourceWrite(t, root, "policy.json", "{\n  \"Statement\": {\"Effect\":\"Allow\",\"Action\":\"*\",\"Resource\":\"*\"}\n}")
	args := sourceArgs(root)
	args.Worktree = true
	worktree, untracked := sourceLoad(t, args)
	sourceGit(t, root, "add", "-A")
	args.Worktree, args.Staged = false, true
	index, staged := sourceLoad(t, args)
	sourceWrite(t, root, "policy.json", "{}")
	sourceGit(t, root, "add", "-A")
	for src, paths := range map[*Source]map[string]*FileDiff{worktree: untracked, index: staged} {
		files := []*FileDiff{paths["settings.json"], paths["policy.json"]}
		r := analyzeFiles(src, files, "", "test", nil, true)
		if r.Skipped != 0 || r.Checked != 1 || len(r.Findings) != 1 || r.Findings[0].Path != "policy.json" || r.Findings[0].Line != 2 {
			t.Errorf("%s lost the captured policy: %+v", src.HeadMode, r)
		}
	}
}

func TestPermissionsIncompleteAdditionsAndLimits(t *testing.T) {
	src := &Source{Repo: &Repo{}, HeadMode: "index", Base: strings.Repeat("a", 40)}
	added := func(path, text string, lines int) *FileDiff {
		h := &Hunk{NS: 1, NL: lines, Lines: []*Line{{T: 1, N: 1, Text: text}}}
		return &FileDiff{Path: path, Status: "A", Hunks: []*Hunk{h}}
	}
	// A partial hunk cannot prove that the file has no declarations.
	files := []*FileDiff{added("cut.json", "{}", 2), added("large.json", strings.Repeat("x", permissions.MaxBytes), 1)}
	for i := range permissionFileLimit + 1 {
		files = append(files, added(fmt.Sprintf("broken-%d.json", i), `{"Statement":[`, 1))
	}
	r := analyzeFiles(src, files, "", "test", nil, true)
	if r.Skipped != len(files) || r.SkippedPermissions != len(files) || len(r.IncompletePermissions) != permissionFileLimit {
		t.Fatalf("skipped %d, listed %d", r.Skipped, len(r.IncompletePermissions))
	}
	want := []permissionIssue{{"cut.json", "unavailable"}, {"large.json", "size"}, {"broken-0.json", "syntax"}}
	if got := r.IncompletePermissions[:len(want)]; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func BenchmarkPermissions120(b *testing.B) {
	b.Setenv("REVIEW_LENS_CACHE", b.TempDir())
	src := &Source{Repo: &Repo{Home: "benchmark"}, HeadMode: "commit", Base: strings.Repeat("a", 40), Head: strings.Repeat("b", 40)}
	var files []*FileDiff
	for i := range 120 {
		data := fmt.Sprintf(`{"Statement":[{"Sid":"Service%d","Action":"s3:*","Effect":"Allow","Resource":"*"}]}`, i)
		files = append(files, &FileDiff{Path: fmt.Sprintf("policies/%d.json", i), Status: "A", Content: &data, Hunks: []*Hunk{{Lines: []*Line{{T: 1, N: 1}}}}})
	}
	b.ReportAllocs()
	for b.Loop() {
		if r := analyzeFiles(src, files, "", "test", nil, true); len(r.Findings) != len(files) {
			b.Fatal(r)
		}
	}
}
