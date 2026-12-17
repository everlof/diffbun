package main

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"review-lens/internal/analysis"
)

func TestIndexScopeMatchesLookup(t *testing.T) {
	symbols := analysis.Symbols{Calls: []analysis.Symbol{
		{Name: "setup", Scope: "AppSettings", Qualified: true},
		{Name: "refresh", Scope: "Cart"},
		{Name: "start"},
	}}
	keys := distinctCallNames(symbols)
	if !slices.Equal(keys, []string{"appsettings.setup", "cart.refresh", "refresh", "start"}) {
		t.Fatal(keys)
	}
}

func TestCommittedFactsAndIncrementalCalls(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	sourceWrite(t, root, "Network.swift", "func connect(timeout: Int = 30) {\n guard ready else { return }\n send()\n}\n")
	sourceWrite(t, root, "A.swift", "func start() {\n connect()\n connect(timeout: 20)\n}\n")
	sourceWrite(t, root, "B.swift", "func other() { connect() }\n")
	sourceWrite(t, root, "NetworkTests.swift", "func testTimeout() {\n XCTAssertTrue(isReady)\n connect()\n}\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Before")
	sourceWrite(t, root, "Network.swift", "func connect(timeout: Int = 5) {\n send()\n}\n")
	sourceWrite(t, root, "NetworkTests.swift", "func testTimeout() {\n connect()\n}\n")
	sourceGit(t, root, "commit", "-qam", "After")
	a := sourceArgs(root)
	a.Sources = []string{"HEAD^..HEAD"}
	src, byPath := sourceLoad(t, a)
	f := byPath["Network.swift"]
	files := []*FileDiff{f, byPath["NetworkTests.swift"]}
	ScoreHeuristics(files)
	first := analyzeFiles(src, files, "", "test", nil, true)
	if first.Checked != 2 || len(first.Findings) != 3 || first.Findings[0].Parameter != "timeout" || first.Findings[1].Kind != "Guard removed" || first.Findings[2].Kind != "Assertion removed" {
		t.Fatalf("%+v", first)
	}
	store := newFactStore(src)
	for _, oid := range []string{f.OldOID, f.NewOID} {
		info, err := os.Stat(store.path("swift", oid))
		if err != nil || info.Mode().Perm()&0077 != 0 || store.load("kotlin", oid) != nil {
			t.Fatalf("wrong cache permissions or cross-language hit: %v", err)
		}
	}
	// A fresh review can compare both sides without running Git or relying on
	// embedded content. A corrupted entry falls back to the original blob.
	copySource := *src
	copySource.Repo = &Repo{Home: src.Repo.Home, Root: filepath.Join(root, "does-not-exist")}
	f.Content = nil
	files[1].Content = nil
	if warm := analyzeFiles(&copySource, files, "", "test", nil, true); !reflect.DeepEqual(first, warm) {
		t.Fatalf("warm: %+v", warm)
	}
	if err := os.WriteFile(store.path("swift", f.OldOID), []byte("truncated"), 0600); err != nil {
		t.Fatal(err)
	}
	if again := analyzeFiles(src, files, "", "test", nil, true); !reflect.DeepEqual(first, again) {
		t.Fatalf("corrupted: %+v", again)
	}
	idx := buildCallIndex(src, nil)
	if idx == nil || buildCallIndex(&copySource, nil) == nil {
		t.Fatal("missing persistent index")
	}
	impact := indexedImpact(src, files, first.Findings, nil, idx)
	if again := indexedImpact(src, files, first.Findings, nil, idx); !reflect.DeepEqual(impact, again) {
		t.Fatal("cached argument labels changed")
	}
	if impact[0].Partial || len(impact[0].Calls) != 3 || len(impact[0].Tests) != 1 || impact[0].Calls[0].Omits != "timeout" || impact[0].Calls[1].Omits != "" || impact[1].Calls[0].Omits != "" {
		t.Fatalf("%+v", impact)
	}
	if fallback := findImpact(src, files, first.Findings, nil); !reflect.DeepEqual(impact, fallback) {
		t.Fatalf("index and fallback disagree: %+v", fallback)
	}
	sourceGit(t, root, "mv", "A.swift", "Moved file.swift")
	sourceGit(t, root, "rm", "-q", "B.swift")
	sourceWrite(t, root, "C.swift", "func later() { different() }\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Next push")
	next, _ := sourceLoad(t, a)
	newIndex := buildCallIndex(next, nil)
	if newIndex == nil || newIndex.head == idx.head {
		t.Fatal("stale index")
	}
	calls := newIndex.paths["connect"]
	slices.Sort(calls)
	if !slices.Equal(calls, []string{"Moved file.swift", "NetworkTests.swift"}) || !slices.Equal(newIndex.paths["different"], []string{"C.swift"}) || len(idx.paths["connect"]) != 3 {
		t.Fatal(calls)
	}
	if got := indexedImpact(src, files, first.Findings, nil, newIndex); !reflect.DeepEqual(impact, got) {
		t.Fatal("wrong head reused")
	}
}

func TestMutableHeadsStayOutOfAnalysisCache(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	path := "Limit.kt"
	sourceWrite(t, root, path, "fun start(timeout: Int = 30) = timeout\n")
	sourceGit(t, root, "add", path)
	sourceGit(t, root, "commit", "-qm", "Committed")
	sourceWrite(t, root, path, "fun start(timeout: Int = 5) = timeout\n")
	sourceGit(t, root, "add", path)
	a := sourceArgs(root)
	a.Staged = true
	src, byPath := sourceLoad(t, a)
	f := byPath[path]
	files := []*FileDiff{f}
	ScoreHeuristics(files)
	sourceWrite(t, root, path, "fun start(timeout: Int = 6) = timeout\n")
	sourceGit(t, root, "add", path)
	got := analyzeFiles(src, files, "", "test", nil, true)
	if len(got.Findings) != 1 || got.Findings[0].After != "timeout = 5" || newFactStore(src).load(f.Lang, f.NewOID) != nil || buildCallIndex(src, nil) != nil {
		t.Fatal(got)
	}
}

func BenchmarkWarmAnalysis120(b *testing.B) {
	b.Setenv("REVIEW_LENS_CACHE", b.TempDir())
	src := &Source{Repo: &Repo{Home: "benchmark"}, HeadMode: "commit", Base: strings.Repeat("a", 40), Head: strings.Repeat("b", 40)}
	store := newFactStore(src)
	var files []*FileDiff
	for i := range 120 {
		f := &FileDiff{Lang: "swift", Path: fmt.Sprintf("Limit%d.swift", i), OldOID: fmt.Sprintf("%040x", 2*i+1), NewOID: fmt.Sprintf("%040x", 2*i+2)}
		for j, id := range []string{f.OldOID, f.NewOID} {
			data := fmt.Sprintf("func enabled%d(_ x: Int) -> Bool { return x > %d }\n", i, i+j)
			store.parse(f.Lang, id, []byte(data))
		}
		f.Hunks = []*Hunk{{Lines: []*Line{{T: 2, O: 1, Text: "x > 1"}, {T: 1, N: 1, Text: "x > 2"}}}}
		files = append(files, f)
	}
	b.ResetTimer()
	for b.Loop() {
		if got := analyzeFiles(src, files, "", "benchmark", nil, true); len(got.Findings) != 120 || got.Skipped != 0 {
			b.Fatal(got.Checked)
		}
	}
}
