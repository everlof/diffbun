package main

import (
	"fmt"
	"strings"
	"testing"
)

func benchmarkCorePatch() string {
	var patch strings.Builder
	for file := 0; file < 100; file++ {
		path := fmt.Sprintf("src/module%d/Repository%d.kt", file%8, file)
		fmt.Fprintf(&patch, "diff --git a/%s b/%s\n--- a/%s\n+++ b/%s\n@@ -1,60 +1,60 @@\n", path, path, path, path)
		for group := 0; group < 20; group++ {
			fmt.Fprintln(&patch, "     // Validate the request before updating persistent state")
			fmt.Fprintf(&patch, "-    if (item%d != null) return cache.load(id%d, %d)\n", group, file, group)
			fmt.Fprintf(&patch, "+    if (item%d != null) return cache.load(id%d, %d)\n", group, file, group+10)
			fmt.Fprintln(&patch, "-    val label = \"gammal färg\"")
			fmt.Fprintln(&patch, "+    val label = \"ny färg\"")
		}
	}
	return patch.String()
}

func BenchmarkCoreParse(b *testing.B) {
	patch := benchmarkCorePatch()
	b.ReportAllocs()
	b.SetBytes(int64(len(patch)))
	b.ResetTimer()
	for b.Loop() {
		ParseDiff(patch, nil)
	}
}

func BenchmarkCoreScore(b *testing.B) {
	files := ParseDiff(benchmarkCorePatch(), nil)
	for _, f := range files {
		f.Lang, f.Ext = LangOf(f.Path)
		f.Kind = KindOf(f.Path, f.Lang, f.Ext)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		ScoreHeuristics(files)
	}
}

func BenchmarkCoreWordRanges(b *testing.B) {
	cases := [][2]string{
		{"if (item != null) return cache.load(id, 10)", "if (item != null) return cache.load(id, 20)"},
		{"val label = \"gammal färg\"", "val label = \"ny färg\""},
		{strings.Repeat("a b ", 40) + "x", strings.Repeat("b a ", 40) + "y"},
	}
	b.ReportAllocs()
	for b.Loop() {
		for _, pair := range cases {
			WordRanges(pair[0], pair[1])
		}
	}
}

func BenchmarkCoreRisk(b *testing.B) {
	scores := make([]int, 1000)
	for i := range scores {
		scores[i] = i * 31 % 101
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		RiskOf(scores, "source")
	}
}
