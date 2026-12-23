package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestLiveMeasurementsAppearBeforeServerExit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "timings.json")
	m := newBuildMeasurement(path)
	m.live = true
	m.record("shell_ready")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var stages map[string]float64
	if err := json.Unmarshal(raw, &stages); err != nil {
		t.Fatal(err)
	}
	if _, ok := stages["shell_ready"]; !ok || stages["total"] <= 0 {
		t.Fatalf("missing live milestone: %v", stages)
	}
}

// A browser may be loading the page, or another run saving the same change, while a report is written.
func TestReportIsReplacedWhole(t *testing.T) {
	folder := t.TempDir()
	path := filepath.Join(folder, "page.html")
	if err := writeArtifact(path, []byte("the first page")); err != nil {
		t.Fatal(err)
	}
	reading, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reading.Close()
	if err := writeArtifact(path, []byte("the second")); err != nil {
		t.Fatal(err)
	}
	if was, err := io.ReadAll(reading); err != nil || string(was) != "the first page" {
		t.Fatalf("whoever reads the page gets %q (%v)", was, err)
	}
	link := filepath.Join(folder, "link.html")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := writeArtifact(link, []byte("through the link")); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("the link was replaced", err)
	}
	if now, _ := os.ReadFile(path); string(now) != "through the link" {
		t.Fatalf("%q", now)
	}
	if left, _ := os.ReadDir(folder); len(left) != 2 {
		t.Fatalf("something stays beside the page: %v", left)
	}
	if err := os.Chmod(path, 0444); err != nil {
		t.Fatal(err)
	}
	if err := writeArtifact(path, []byte("over it")); err == nil && os.Geteuid() != 0 {
		t.Fatal("a file that is read-only was replaced")
	}
}

func TestNobodySeesWhatGoesToDevNull(t *testing.T) {
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	out := os.Stdout
	defer func() { os.Stdout = out }()
	os.Stdout = null
	if isTerminal() {
		t.Fatal("a script that drops the output would have the page opened in the browser")
	}
}
