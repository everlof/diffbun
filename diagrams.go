package main

import "strings"

type DiagramPreview struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Old   string `json:"old,omitempty"`
	New   string `json:"new,omitempty"`
}

func diagramKind(ext string) string {
	switch strings.ToLower(ext) {
	case "dot", "gv", "graphviz":
		return "dot"
	case "mmd", "mermaid":
		return "mermaid"
	case "md", "markdown":
		return "markdown"
	}
	return ""
}

type diagramBlock struct{ kind, source string }

// Fence extraction only: prose stays in the diff, and nested/indented Markdown
// is not interpreted as executable HTML. Bound both input and block count.
func diagramBlocks(kind string, data []byte) []diagramBlock {
	if len(data) == 0 || len(data) > 2000000 {
		return nil
	}
	const maxSource = 100000
	if kind != "markdown" {
		if len(data) > maxSource {
			return nil
		}
		return []diagramBlock{{kind, string(data)}}
	}
	var result []diagramBlock
	var fence, language string
	var body strings.Builder
	for line := range strings.SplitSeq(string(data), "\n") {
		trimmed := strings.TrimLeft(line, " ")
		if len(line)-len(trimmed) > 3 {
			trimmed = line
		}
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, string(fence[0])+" \t\r") == "" {
				if language != "" && body.Len() > 0 && body.Len() <= maxSource {
					result = append(result, diagramBlock{language, body.String()})
					if len(result) == 12 {
						break
					}
				}
				fence, language = "", ""
				body.Reset()
			} else if language != "" && body.Len() <= maxSource {
				body.WriteString(line)
				body.WriteByte('\n')
			}
			continue
		}
		if !strings.HasPrefix(trimmed, "```") && !strings.HasPrefix(trimmed, "~~~") {
			continue
		}
		count := 0
		for count < len(trimmed) && trimmed[count] == trimmed[0] {
			count++
		}
		fence = trimmed[:count]
		info := strings.Fields(trimmed[count:])
		if len(info) > 0 {
			language = diagramKind(info[0])
			if language == "markdown" {
				language = ""
			}
		}
	}
	return result
}

func loadDiagramPreviews(f *FileDiff, old, current []byte, budget *int) {
	kind := diagramKind(f.Ext)
	if kind == "" {
		return
	}
	if *budget <= 0 {
		previewIssue(f, "diagrams", "The report's preview budget is exhausted.")
		return
	}
	if kind != "markdown" {
		for side, data := range map[string][]byte{"old": old, "new": current} {
			if len(data) > 100000 {
				previewIssue(f, side, "Diagram source exceeds the 100 KB preview limit.")
			}
		}
	}
	before, after := diagramBlocks(kind, old), diagramBlocks(kind, current)
	// Pair by fence position within each language; adding a different diagram
	// language does not shift the before/after pairing of existing blocks.
	for _, language := range []string{"dot", "mermaid"} {
		var sides [2][]string
		for i, blocks := range [][]diagramBlock{before, after} {
			for _, block := range blocks {
				if block.kind == language {
					sides[i] = append(sides[i], block.source)
				}
			}
		}
		for i := 0; i < max(len(sides[0]), len(sides[1])); i++ {
			preview := DiagramPreview{Kind: language, Title: "DOT"}
			if language == "mermaid" {
				preview.Title = "Mermaid"
			}
			if i < len(sides[0]) {
				preview.Old = sides[0][i]
			}
			if i < len(sides[1]) {
				preview.New = sides[1][i]
			}
			size := len(preview.Old) + len(preview.New)
			if size > *budget {
				return
			}
			*budget -= size
			f.Diagrams = append(f.Diagrams, preview)
		}
	}
}
