package main

import (
	"strings"
	"testing"

	"review-lens/internal/analysis"
)

// Each pair is an independent edit. An empty kind requires complete silence.
// Keep near misses next to the refactors so suppressing an entire rule fails.
var noiseCorpus = []struct {
	path, before, after, kind, confidence string
}{
	{"comment/code.go",
		"func ok(x int) bool {\n return x > 0\n}",
		"func ok(x int) bool {\n // Only positive numbers.\n return x > 0\n}",
		"", ""},
	{"spacing/code.go",
		"func ok(x int) bool {\n return x>0\n}",
		"func ok(x int) bool {\n return x > 0\n}",
		"", ""},
	{"local-rename/code.go",
		"func ok(x int) bool {\n return x > 0\n}",
		"func ok(y int) bool {\n return y > 0\n}",
		"", ""},
	{"swift-layout/code.swift",
		"func ok(_ x: Int) -> Bool { return x >= 5 }",
		"func ok(_ x: Int) -> Bool {\n    return x >= 5\n}",
		"", ""},
	{"kotlin-layout/code.kt",
		"fun read(): String { return readln() }",
		"fun read(): String {\n    return readln()\n}",
		"", ""},
	{"manifest-reorder/manifest.json",
		"{\"manifest_version\":3,\"name\":\"Demo\",\"version\":\"1.0\",\"permissions\":[\"storage\",\"tabs\"]}",
		"{\"manifest_version\":3,\"name\":\"Demo\",\"version\":\"1.0\",\"permissions\":[\"tabs\",\"storage\"]}",
		"", ""},
	{"invert-null/code.go",
		"func label(p *int) int {\n if p == nil { return 0 }\n return *p\n}",
		"func label(p *int) int {\n if p != nil { return *p }\n return 0\n}",
		"", ""},
	{"invert-auth/code.go",
		"func show(isAdmin bool) {\n if !isAdmin { return }\n println(\"ok\")\n}",
		"func show(isAdmin bool) {\n if isAdmin { println(\"ok\") }\n}",
		"", ""},
	{"extract-check/code.go",
		"func save(err error) error {\n if err != nil { return err }\n println(\"ok\")\n return nil\n}",
		"func save(err error) error {\n return saveInner(err)\n}\nfunc saveInner(err error) error {\n if err != nil { return err }\n println(\"ok\")\n return nil\n}",
		"", ""},
	{"nonerror/code.go",
		"func value() (int,string) {return 1,\"ok\"}\nfunc run() int {\n x, err := value()\n _ = err\n return x\n}",
		"func value() (int,string) {return 1,\"ok\"}\nfunc run() int {\n x, _ := value()\n return x\n}",
		"", ""},
	{"local-readln/code.kt",
		"fun readln() = \"fixed\"\nfun get(): String {\n val text = \"fixed\"\n return text\n}",
		"fun readln() = \"fixed\"\nfun get(): String {\n val text = readln()\n return text\n}",
		"", ""},
	{"kotlin-alternative/code.kt",
		"fun size(x: String?): Int {\n if (x == null) return 0\n return x.length\n}",
		"fun size(x: String?): Int {\n return x?.length ?: 0\n}",
		"", ""},
	{"ui-permission/code.go",
		"func showPermissionTooltip() bool {\n return false\n}",
		"func showPermissionTooltip() bool {\n return true\n}",
		"", ""},
	{"boundary/code.go",
		"func ok(x int) bool {\n return x >= 5\n}",
		"func ok(x int) bool {\n return x > 5\n}",
		"Boundary", analysis.Direct},
	{"dropped-null/code.go",
		"func label(p *int) int {\n if p == nil { return 0 }\n return *p\n}",
		"func label(p *int) int {\n return *p\n}",
		"Null check removed", analysis.Likely},
	{"dropped-auth/code.go",
		"func show(isAdmin bool) {\n if !isAdmin { return }\n println(\"ok\")\n}",
		"func show(isAdmin bool) {\n println(\"ok\")\n}",
		"Authorization check removed", analysis.Likely},
	{"error-ignored/code.go",
		"func load() (int,error) {return 1,nil}\nfunc run() int {\n x, err := load()\n if err != nil { return 0 }\n return x\n}",
		"func load() (int,error) {return 1,nil}\nfunc run() int {\n x, _ := load()\n return x\n}",
		"Error result discarded", analysis.Direct},
	{"read-input/code.kt",
		"fun get(): String {\n val text = \"fixed\"\n return text\n}",
		"fun get(): String {\n val text = readln()\n return text\n}",
		"External input", analysis.Likely},
	{"forced/code.kt",
		"fun size(x: String?): Int? {\n return x?.length\n}",
		"fun size(x: String?): Int? {\n return x!!.length\n}",
		"Forced access", analysis.Direct},
	{"swift-try/code.swift",
		"func read() throws {}\nfunc run() {\n try? read()\n}",
		"func read() throws {}\nfunc run() {\n try! read()\n}",
		"Error handling", analysis.Direct},
	{"manifest-gain/manifest.json",
		"{\"manifest_version\":3,\"name\":\"Demo\",\"version\":\"1.0\",\"permissions\":[\"storage\"]}",
		"{\"manifest_version\":3,\"name\":\"Demo\",\"version\":\"1.0\",\"permissions\":[\"storage\",\"tabs\"]}",
		"Permissions", analysis.Direct},
	{"move-helper/code.go",
		"func save() error {\n data, err := source()\n if err != nil { return err }\n for range data {\n  _, err := other()\n  if err != nil { continue }\n }\n return nil\n}",
		"func save() error {\n _, err := fetch()\n return err\n}\nfunc fetch() ([]int,error) {\n data, err := source()\n if err != nil { return nil,err }\n return data,nil\n}",
		"Error check removed", analysis.Speculative},
	{"different-helper/code.go",
		"func save() error {\n data, err := source()\n if err != nil { return err }\n for range data {\n  _, err := other()\n  if err != nil { continue }\n }\n return nil\n}",
		"func save() error {\n _, err := fetch()\n return err\n}\nfunc fetch() ([]int,error) {\n data, err := unrelated()\n if err != nil { return nil,err }\n return data,nil\n}",
		"Error check removed", analysis.Likely},
	{"unknown-result/code.go",
		"func label() int {\n n, err := value()\n _ = err\n return n\n}",
		"func label() int {\n n, _ := value()\n return n\n}",
		"Error result discarded", analysis.Speculative},
	{"unguarded-tail/code.go",
		"func show(isAdmin bool) {\n if !isAdmin { return }\n println(\"ok\")\n}",
		"func show(isAdmin bool) {\n if isAdmin { println(\"ok\") }\n println(\"ok\")\n}",
		"Authorization check removed", analysis.Likely},
	{"different-fallback/code.kt",
		"fun size(x: String?): Int {\n if (x == null) return 0\n return x.length\n}",
		"fun size(x: String?): Int {\n return x?.length ?: 1\n}",
		"Null check removed", analysis.Likely},
	{"different-member/code.kt",
		"fun size(x: String?): Int {\n if (x == null) return 0\n return x.length\n}",
		"fun size(x: String?): Int {\n return x?.count() ?: 0\n}",
		"Null check removed", analysis.Likely},
}

func noiseReview(t testing.TB) func() analysisReport {
	t.Helper()
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	for _, before := range []bool{true, false} {
		for _, c := range noiseCorpus {
			text := c.after
			if before {
				text = c.before
			}
			if strings.HasSuffix(c.path, ".go") {
				text = "package demo\n" + text
			}
			sourceWrite(t, root, c.path, text+"\n")
		}
		sourceGit(t, root, "add", "-A")
		sourceGit(t, root, "commit", "-qm", "Synthetic review")
	}
	args := sourceArgs(root)
	args.Sources = []string{"HEAD^..HEAD"}
	src, paths := sourceLoad(t, args)
	var files []*FileDiff
	for _, c := range noiseCorpus {
		if paths[c.path] == nil {
			t.Fatalf("missing edit %s", c.path)
		}
		files = append(files, paths[c.path])
	}
	ScoreHeuristics(files)
	return func() analysisReport { return analyzeFiles(src, files, "", "corpus", nil, true) }
}

func checkNoise(t testing.TB, report analysisReport) {
	t.Helper()
	if report.Truncated || report.Skipped != 0 || len(report.IncompletePermissions) > 0 || report.PermissionFiles != 2 {
		t.Fatalf("incomplete review: %d checked, %d skipped, %d permissions", report.Checked, report.Skipped, report.PermissionFiles)
	}
	byPath := map[string][]locatedFinding{}
	for _, f := range report.Findings {
		byPath[f.Path] = append(byPath[f.Path], f)
	}
	var quiet, detected, hints int
	for _, c := range noiseCorpus {
		got := byPath[c.path]
		if c.kind == "" {
			if len(got) > 0 {
				t.Errorf("%s: unexpected %s", c.path, got[0].Kind)
			}
			quiet++
			continue
		}
		if len(got) != 1 || got[0].Kind != c.kind || got[0].Confidence != c.confidence {
			t.Errorf("%s: want one %s (%s), got %+v", c.path, c.kind, c.confidence, got)
			continue
		}
		f := got[0]
		if c.confidence != analysis.Direct && f.Evidence == "" {
			t.Errorf("%s: missing evidence", c.path)
		}
		if c.path == "error-ignored/code.go" && (f.FlowKind != "error" || !strings.Contains(f.Evidence, "adjacent") || f.Removed) {
			t.Error("the combined finding lost its explanation or its trace anchor")
		}
		if c.confidence == analysis.Speculative {
			hints++
		} else {
			detected++
		}
	}
	t.Logf("%d quiet edits, %d detected changes, %d speculative matches", quiet, detected, hints)
}

func TestAnalysisNoiseCorpus(t *testing.T) {
	review := noiseReview(t)
	checkNoise(t, review())
	checkNoise(t, review()) // committed fact cache
}

func BenchmarkAnalysisNoiseCorpus(b *testing.B) {
	review := noiseReview(b)
	checkNoise(b, review())
	b.ReportAllocs()
	for b.Loop() {
		if review().Skipped != 0 {
			b.Fatal("skipped input")
		}
	}
}

func TestAnalysisRankingReservesSpaceForEvidence(t *testing.T) {
	var ranked rankedFindings
	var r analysisReport
	add := func(kind, confidence string, cases ...analysis.Case) {
		ranked.add(&r, locatedFinding{Finding: analysis.Finding{Kind: kind, Confidence: confidence, Cases: cases}})
	}
	for range maxFindings + 1 {
		add("name", analysis.Speculative)
	}
	add("guard", analysis.Likely)
	add("declaration", analysis.Direct)
	add("example", analysis.Direct, analysis.Case{Input: 4, Before: true, After: false})
	add("second example", analysis.Direct, analysis.Case{Input: 5, Before: false, After: true})
	r = ranked.finish(r)
	if !r.Truncated || len(r.Findings) != maxFindings {
		t.Fatal("incorrect limit")
	}
	for i, want := range []string{"example", "second example", "declaration", "guard", "name"} {
		if r.Findings[i].Kind != want {
			t.Errorf("position %d: want %s, got %s", i, want, r.Findings[i].Kind)
		}
	}
}
