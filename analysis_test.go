package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestAnalysisReviewSnapshot(t *testing.T) {
	root := sourceFixture(t)
	path := "Limit.kt"
	sourceWrite(t, root, path, "fun check(balance: Int) = balance >= 50\n")
	sourceGit(t, root, "add", path)
	sourceGit(t, root, "commit", "-qm", "Before")
	sourceWrite(t, root, path, "fun check(balance: Int) = balance > 50\n")
	a := sourceArgs(root)
	a.Worktree = true
	src, byPath := sourceLoad(t, a)
	files := []*FileDiff{byPath[path]}
	ScoreHeuristics(files)
	s := testServer(t, "")
	h := s.Hub
	h.Jev = NewJevChat(src, files, a)
	h.Build = "current"
	url := "/api/analysis?build=current"
	headers := map[string]string{"X-Lens-Token": h.PageToken}
	for _, req := range []struct {
		path string
		auth map[string]string
		code int
	}{{url, nil, 403}, {"/api/analysis?build=prior", headers, 409}} {
		if res := serverRequest(t, s, "GET", req.path, "", req.auth); res.Code != req.code {
			t.Fatal(res.Code)
		}
	}
	sourceWrite(t, root, path, "fun check(balance: Int) = balance < 1\n")
	res := serverRequest(t, s, "GET", url, "", headers)
	var report analysisReport
	if err := json.Unmarshal(res.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	if report.Build != "current" || report.Checked != 1 || len(report.Findings) != 1 || report.Findings[0].After != "balance > 50" {
		t.Fatalf("%+v", report)
	}
	// Another tab gets the completed report without reopening the sources.
	h.Jev.Files = nil
	if again := serverRequest(t, s, "GET", url, "", headers); again.Body.String() != res.Body.String() {
		t.Fatal("second tab did not receive the cached result")
	}
}

func TestAnalysisEliminatesUnrelatedEditsBeforeSourceReads(t *testing.T) {
	root := sourceFixture(t)
	path := "Price.go"
	sourceWrite(t, root, path, "package price\nvar currency = \"EUR\"\n")
	sourceGit(t, root, "add", path)
	sourceGit(t, root, "commit", "-qm", "Before")
	sourceWrite(t, root, path, "package price\nvar currency = \"SEK\"\n")
	a := sourceArgs(root)
	a.Worktree = true
	src, byPath := sourceLoad(t, a)
	files := []*FileDiff{byPath[path]}
	ScoreHeuristics(files)
	// Discard both source references. An unrelated edit still completes.
	files[0].Content = nil
	src.Base = strings.Repeat("0", 40)
	report := analyzeFiles(src, files, "", "test", nil, true)
	if report.Checked != 1 || report.Skipped != 0 || len(report.Findings) != 0 {
		t.Fatal(report)
	}
}
