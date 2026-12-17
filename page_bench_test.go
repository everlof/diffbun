package main

import (
	"fmt"
	"strings"
	"testing"
)

func benchmarkPageData() (*Source, []*FileDiff, *Args) {
	source := &Source{Title: "Large review", Key: "benchmark", Label: "main...feature", HeadMode: "patch"}
	files := make([]*FileDiff, 120)
	for i := range files {
		lines := make([]*Line, 240)
		var content strings.Builder
		for j := range lines {
			text := fmt.Sprintf("    val item%d = repository.load(\"Åtgärd 🎉 %d\") // __DATA__ </script><!--", j, i)
			line := &Line{T: j % 3, O: j + 1, N: j + 1, Text: text}
			if line.T != 0 {
				line.H, line.Commit, line.Reasons = intPtr(40), intPtr(0), []int{1, 2}
			}
			lines[j] = line
			content.WriteString(text)
			content.WriteByte('\n')
		}
		files[i] = &FileDiff{Path: fmt.Sprintf("src/module%d/File.kt", i), Status: "M", Lang: "kotlin", Ext: "kt", Kind: "code", HRisk: 40, Content: stringPtr(content.String()), Hunks: []*Hunk{{OS: 1, OL: 240, NS: 1, NL: 240, Lines: lines}}}
	}
	return source, files, &Args{Context: 3}
}

func BenchmarkBuildPageData(b *testing.B) {
	s, files, args := benchmarkPageData()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		BuildPageData(s, files, args, nil)
	}
}

func BenchmarkRenderPage(b *testing.B) {
	s, files, args := benchmarkPageData()
	data := BuildPageData(s, files, args, nil)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := RenderPage(data); err != nil {
			b.Fatal(err)
		}
	}
}
