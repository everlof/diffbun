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

// Diagrams of one side of a file.
const maxDiagrams = 12

// The renderer draws only the first graph of a DOT source, so each graph is a
// diagram of its own. What is left over is one too, for its error to show.
func dotGraphs(source string) []string {
	var graphs []string
	start, depth, pending := 0, 0, false
	for i := 0; i < len(source); i++ {
		skip := func(from int, end string) {
			if n := strings.Index(source[from:], end); n >= 0 {
				i = from + n + len(end) - 1
			} else {
				i = len(source)
			}
		}
		c := source[i]
		switch {
		case strings.HasPrefix(source[i:], "/*"):
			skip(i+2, "*/")
			continue
		case strings.HasPrefix(source[i:], "//"), c == '#' && (i == 0 || source[i-1] == '\n'):
			skip(i, "\n")
			continue
		case strings.IndexByte(" \t\r\n;", c) >= 0:
			continue
		case c == '"':
			for i++; i < len(source) && source[i] != '"'; i++ {
				if source[i] == '\\' {
					i++
				}
			}
		case c == '<': // an HTML-like label; an arrow has only the closing one
			for open := 1; open > 0 && i+1 < len(source); {
				i++
				switch source[i] {
				case '<':
					open++
				case '>':
					open--
				}
			}
		case c == '{':
			depth++
		case c == '}':
			if depth--; depth == 0 {
				graphs = append(graphs, source[start:i+1])
				start, pending = i+1, false
				continue
			}
		}
		pending = true
	}
	if pending {
		graphs = append(graphs, source[start:])
	} else if len(graphs) > 0 {
		graphs[len(graphs)-1] += source[start:]
	}
	if len(graphs) < 2 {
		return []string{source}
	}
	return graphs[:min(maxDiagrams, len(graphs))]
}

// Fence extraction only: prose stays in the diff, and nested/indented Markdown
// is not interpreted as executable HTML. Bound both input and block count.
func diagramBlocks(kind string, data []byte) []diagramBlock {
	if len(data) == 0 || len(data) > 2000000 {
		return nil
	}
	const maxSource = 100000
	var result []diagramBlock
	add := func(kind, source string) {
		sources := []string{source}
		if kind == "dot" {
			sources = dotGraphs(source)
		}
		for _, one := range sources[:min(len(sources), maxDiagrams-len(result))] {
			result = append(result, diagramBlock{kind, one})
		}
	}
	if kind != "markdown" {
		if len(data) <= maxSource {
			add(kind, string(data))
		}
		return result
	}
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
					add(language, body.String())
					if len(result) == maxDiagrams {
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
		if trimmed[0] == '`' && strings.Contains(trimmed[count:], "`") {
			continue // code within one line, which opens nothing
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
