package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	fw "review-lens/internal/firmware"
)

func TestSavedFirmwareBaseline(t *testing.T) {
	dir := t.TempDir()
	setup := func() *firmwareHistory {
		return &firmwareHistory{dir: dir, repo: "acme/device", options: fw.Options{Repository: "acme/device"}, builds: map[string]fw.Record{}}
	}
	h := setup()
	create := func(rev string) fw.Record {
		s := demoFirmware(strings.Repeat(rev, 40))
		s.Coverage = []string{"issues"}
		s.Issues = []fw.Issue{{ID: "stable", Severity: 2, Text: "already known"}}
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		r, err := fw.Read(t.Context(), data, h.options)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	base, head := create("a"), create("b")
	if err := h.changeBaseline(base, "", false); err != nil {
		t.Fatal(err)
	}
	file := h.baselinePath(base)
	if info, err := os.Stat(file); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("baseline file permissions", err)
	}
	// Restart with no copies of the old build in rolling history.
	h = setup()
	h.load(t.Context())
	if len(h.builds) != 0 {
		t.Fatal("baseline appeared in rolling history")
	}
	h.builds[head.ID] = head
	report := h.report(head.ID)
	token := report.Defaults[savedLabel]
	if report.Saved == nil || token != "saved/"+base.ID {
		t.Fatal(report)
	}
	saved, err := h.baseline(head, token)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.compare(head, saved); len(got.Changes) != 0 || got.Findings[0].Status != "Existing" {
		t.Fatal(got)
	}
	other := head
	other.Build.Variant = "debug"
	if r, err := h.savedBaseline(other); err != nil || r != nil {
		t.Fatal(r, err)
	}
	if _, err := h.baseline(other, token); err == nil {
		t.Fatal("foreign target")
	}
	if err := h.changeBaseline(head, "", false); err == nil {
		t.Fatal("overwrote a baseline that changed")
	}
	merge := head
	merge.Build.Kind = "merge"
	merge.Build.PR = 2
	if err := h.changeBaseline(merge, base.ID, false); err == nil {
		t.Fatal("pinned a synthetic merge")
	}
	if err := setup().changeBaseline(head, base.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := h.baseline(head, token); err == nil {
		t.Fatal("stale edit")
	}
	if err := h.changeBaseline(head, base.ID, true); err == nil {
		t.Fatal("stale clear")
	}
	if err := h.changeBaseline(head, head.ID, true); err != nil {
		t.Fatal(err)
	}
	if h.report(head.ID).Saved != nil || h.pinned[head.ID][savedLabel] != "" {
		t.Fatal("pin survived explicit clear")
	}
	if err := os.WriteFile(file, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.savedBaseline(head); err == nil {
		t.Fatal("accepted corrupt baseline")
	}
}

func testThumbELF() []byte {
	// ELF32 with one Thumb function at address zero.
	data := make([]byte, 360)
	copy(data, "\x7fELF\x01\x01\x01")
	for _, w := range [][2]int{{16, 2}, {18, 40}, {32, 64}, {46, 40}, {48, 4}, {50, 1},
		{104, 1}, {108, 3}, {120, 240}, {124, 40}, {144, 7}, {148, 1}, {152, 6}, {160, 280}, {164, 8},
		{184, 13}, {188, 2}, {200, 300}, {204, 32}, {208, 1}, {316, 21}, {320, 1}, {324, 8}, {328, 0x20012},
		{280, 0xb510}, {282, 0x4780}, {284, 0xbd10}} {
		binary.LittleEndian.PutUint32(data[w[0]:], uint32(w[1]))
	}
	copy(data[240:], "\x00.strs\x00.text\x00.symtab\x00main\x00")
	return data
}

func TestELFCommand(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REVIEW_LENS_CACHE", filepath.Join(dir, "cache"))
	data := testThumbELF()
	write := func(name string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	file := write("current.elf")
	run := func(args ...string) string {
		t.Helper()
		var b bytes.Buffer
		if err := elfCLI(append(args, file), &b); err != nil {
			t.Fatal(err)
		}
		return b.String()
	}
	if got := run(); !strings.Contains(got, "Uncompared") || strings.Contains(got, "New ·") || !strings.Contains(got, "\nThumb · 1 function · 1 indirect transfer\n") {
		t.Fatal(got)
	}
	if got := run("--save-baseline"); !strings.Contains(got, "Existing") || !strings.Contains(got, "cached in") {
		t.Fatal(got)
	}
	if got := run("--target", "other"); !strings.Contains(got, "Uncompared") {
		t.Fatal(got)
	}
	if got := run("--task", "main:64"); !strings.Contains(got, "64 B allocated") || !strings.Contains(got, "Uncompared") {
		t.Fatal(got)
	}
	var result elfOutput
	if err := json.Unmarshal([]byte(run("--json")), &result); err != nil || result.Current.Graph == nil || len(result.Current.Graph.Nodes) != 1 || result.Baseline == nil || result.Comparison.Findings[0].Status != "Existing" {
		t.Fatal(err, result)
	}
	prior := write("base.elf")
	binary.LittleEndian.PutUint16(data[282:], 0xbf00)
	write("current.elf")
	if got := run(); !strings.Contains(got, "scanned in") || !strings.Contains(got, "Resolved") {
		t.Fatal(got)
	}
	if got := run("--clear-baseline"); !strings.Contains(got, "Baseline cleared") {
		t.Fatal(got)
	}
	if got := run("--base", prior); !strings.Contains(got, "Explicit baseline") || !strings.Contains(got, "Resolved") {
		t.Fatal(got)
	}
	if got := run(); !strings.Contains(got, "No comparison baseline selected") {
		t.Fatal(got)
	}
	// A new overrun is said once: as a finding with its status, not again as a change.
	run("--task", "main:64", "--save-baseline")
	if got := run("--task", "main:4"); !strings.Contains(got, "New · Stack estimate / task · main · 8 / 4 B · 4 B over") || strings.Contains(got, "Allocation ·") || !strings.Contains(got, "\nThumb · 1 function\n") {
		t.Fatal(got)
	}
	for _, args := range [][]string{{"--clear-baseline", "--save-baseline", file}, {"--task", "main:-2", file}, {"--task", "main", "--task", "main", file}, {"--base", file, "--save-baseline", file}} {
		var b bytes.Buffer
		if elfCLI(args, &b) == nil {
			t.Fatal("accepted", args)
		}
	}
}

func TestELFGraphCounts(t *testing.T) {
	var r elfOutput
	r.Current.Graph = &fw.CallGraph{ISA: "Thumb", Functions: 3, Direct: 2, Tail: 1}
	var b bytes.Buffer
	r.print(&b, 0)
	if got := b.String(); !strings.Contains(got, "\nThumb · 3 functions · 2 direct calls (1 tail)\n") {
		t.Fatal(got)
	}
}

func TestELFDefaultBranch(t *testing.T) {
	root := sourceFixture(t)
	t.Chdir(root)
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	file := "images/radio.elf"
	sourceWrite(t, root, file, string(testThumbELF()))
	sourceGit(t, root, "add", "-f", file)
	sourceGit(t, root, "commit", "-qm", "Build image")
	tip := sourceGit(t, root, "rev-parse", "HEAD")
	ref := "refs/remotes/origin/stable/device"
	sourceGit(t, root, "update-ref", ref, tip)
	sourceGit(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", ref)
	data := testThumbELF()
	binary.LittleEndian.PutUint16(data[282:], 0xbf00)
	sourceWrite(t, root, file, string(data))
	run := func(args ...string) elfOutput {
		t.Helper()
		var buf bytes.Buffer
		if err := elfCLI(append(append([]string{"--json"}, args...), file), &buf); err != nil {
			t.Fatal(err)
		}
		var result elfOutput
		if err := json.Unmarshal(buf.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	for range 2 {
		got := run()
		if got.BaselineBranch != "stable/device" || got.BaselineCommit != tip || len(got.Comparison.Findings) != 1 || got.Comparison.Findings[0].Status != "Resolved" {
			t.Fatal(got)
		}
	}
	run("--save-baseline")
	if got := run(); got.BaselineAction != "Saved baseline" || len(got.Comparison.Findings) != 0 {
		t.Fatal(got)
	}
	if got := run("--base", file); got.BaselineAction != "Explicit baseline" {
		t.Fatal(got)
	}
	if got := run("--clear-baseline"); got.BaselineCommit != tip {
		t.Fatal(got)
	}
	sourceGit(t, root, "update-ref", ref, "refs/heads/main")
	if got := run(); got.Baseline != nil {
		t.Fatal("reused a baseline from a previous branch tip")
	}
	if sourceGit(t, root, "rev-parse", "HEAD") != tip {
		t.Fatal("moved checkout")
	}
}
