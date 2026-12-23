package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestRenderSavedDataClearsLiveHost(t *testing.T) {
	dir := t.TempDir()
	input, output := filepath.Join(dir, "report.json"), filepath.Join(dir, "nested", "report.html")
	raw := `{"meta":{"title":"A < B","host":{"url":"http://obsolete-session.test","token":"obsolete-token"}},"files":[]}`
	if err := os.WriteFile(input, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runRender([]string{input, "-o", output}); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(page), "obsolete-") || !strings.Contains(string(page), "A &lt; B") {
		t.Fatal("saved rendering retained live session or lost escaped title")
	}
	for _, data := range []string{`null`, `{}`, `{"meta":{},"files":{}}`, `not json`} {
		if err := os.WriteFile(input, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if err := runRender([]string{input, "-o", output}); err == nil {
			t.Fatalf("accepted invalid report: %s", data)
		}
	}
}

func TestBuildWritesStageTimingsAndProfile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REVIEW_LENS_CACHE", filepath.Join(dir, "cache"))
	patch := filepath.Join(dir, "change.patch")
	if err := os.WriteFile(patch, []byte("diff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n"), 0600); err != nil {
		t.Fatal(err)
	}
	timings := filepath.Join(dir, "timings.json")
	profile := filepath.Join(dir, "cpu.pprof")
	_, err := Build([]string{patch, "--repo", dir, "--no-gh", "--no-open", "-o", filepath.Join(dir, "report.html"), "--timings", timings, "--cpu-profile", profile})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(timings)
	if err != nil {
		t.Fatal(err)
	}
	var measured map[string]float64
	if err := json.Unmarshal(raw, &measured); err != nil {
		t.Fatal(err)
	}
	var sum float64
	for _, stage := range []string{"source", "load", "heuristics", "ai", "data", "render", "write"} {
		ms, ok := measured[stage]
		if !ok || ms < 0 {
			t.Fatalf("invalid timing for %s", stage)
		}
		sum += ms
	}
	if measured["total"] < sum {
		t.Fatal("total timing excludes part of build")
	}
	if info, err := os.Stat(profile); err != nil || info.Size() == 0 {
		t.Fatal("missing CPU profile")
	}
}

func TestRenderTakesItsOutputInEveryForm(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "report.json")
	if err := os.WriteFile(input, []byte(`{"meta":{"title":"A change"},"files":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	for i, form := range [][]string{{"-o", "%"}, {"-o=%"}, {"--output", "%"}, {"--output=%"}} {
		output := filepath.Join(dir, strconv.Itoa(i)+".html")
		argv := []string{input}
		for _, word := range form {
			argv = append(argv, strings.Replace(word, "%", output, 1))
		}
		if err := runRender(argv); err != nil {
			t.Fatal(form, err)
		}
		if _, err := os.Stat(output); err != nil {
			t.Fatal(form, err)
		}
	}
}
