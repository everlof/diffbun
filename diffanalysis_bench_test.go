package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkAnalyzeReview(b *testing.B) {
	for _, tc := range []struct {
		name           string
		deleted, added int
		split          bool
	}{
		{"AddFile", 0, 1000, false},
		{"ReplaceBlock", 200, 200, false},
		{"LargeBlock", 400, 400, false},
		{"EditedMoves", 300, 300, true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			old := &Hunk{}
			current := old
			hunks := []*Hunk{old}
			if tc.split {
				current = &Hunk{}
				hunks = append(hunks, current)
			}
			for i := range tc.deleted {
				old.Lines = append(old.Lines, &Line{T: 2, O: i + 1, Text: fmt.Sprintf("    val item%d = repository.load(key%d, timeout = 100)", i, i)})
			}
			for i := range tc.added {
				current.Lines = append(current.Lines, &Line{T: 1, N: i + 1, Text: fmt.Sprintf("    val item%d = repository.load(key%d, timeout = 200)", i, i)})
			}
			files := []*FileDiff{{Path: "Items.kt", Hunks: hunks}}
			b.ReportAllocs()
			for b.Loop() {
				analyzeReview(files)
			}
		})
	}
}

// A mechanical edit across many adjacent lines exercises the full alignment
// matrix, unlike scattered edits in the standard synthetic repositories.
func BenchmarkDenseReport(b *testing.B) {
	var patch strings.Builder
	for file := range 24 {
		path := fmt.Sprintf("mod%d/Settings.kt", file)
		fmt.Fprintf(&patch, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1,200 +1,200 @@\n", path, path, path, path)
		for side, tag := range []string{"-", "+"} {
			for i := range 200 {
				fmt.Fprintf(&patch, "%s    val item%d = repository.load(key%d, timeout = %d)\n", tag, i, i, (side+1)*100)
			}
		}
	}
	dir := b.TempDir()
	input := filepath.Join(dir, "dense.patch")
	if err := os.WriteFile(input, []byte(patch.String()), 0600); err != nil {
		b.Fatal(err)
	}
	args := []string{"--no-gh", "--no-open", "--top", "0", input, "-o", filepath.Join(dir, "report.html"), "--json", filepath.Join(dir, "report.json")}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := BuildWithOutput(args, io.Discard); err != nil {
			b.Fatal(err)
		}
	}
}
