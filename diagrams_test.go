package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestDiagramFenceExtraction(t *testing.T) {
	text := "# Design\n```mermaid\nflowchart LR\n A --> B\n```\n" +
		"~~~dot\ndigraph { A -> B }\n~~~\n" +
		"````text\n```mermaid\nnot a diagram\n```\n````\n" +
		"    ```mermaid\nnot a top-level fence\n    ```\n"
	blocks := diagramBlocks("markdown", []byte(text))
	if len(blocks) != 2 || blocks[0].kind != "mermaid" || blocks[1].source != "digraph { A -> B }\n" {
		t.Fatalf("unexpected fenced diagrams: %+v", blocks)
	}
	if got := diagramBlocks("mermaid", []byte(strings.Repeat("x", 100001))); len(got) != 0 {
		t.Fatal("oversized diagram was admitted")
	}
	many := strings.Repeat("```dot\ndigraph { A -> B }\n```\n", 100)
	if got := diagramBlocks("markdown", []byte(many)); len(got) != 12 {
		t.Fatalf("fence count cap: %d", len(got))
	}
	inline := "```npm install```\n\n```mermaid\nflowchart LR\n A --> B\n```\n"
	if got := diagramBlocks("markdown", []byte(inline)); len(got) != 1 || got[0].source != "flowchart LR\n A --> B\n" {
		t.Fatalf("code within a line opens no block: %+v", got)
	}
}

// Only the first graph of a DOT source is drawn, so a change to the second one rendered identically.
func TestDOTGraphsAreDiagramsOfTheirOwn(t *testing.T) {
	first := "// { not a graph }\n# 1 \"{\"\ndigraph a { x [label=\"}\\\"}\"]; /* } */ y [label=<<b>}</b>>]; x -> y; subgraph s { z } }"
	second := "\n\nstrict graph \"b {\" { p -- q }\n// the end }\n"
	if got := dotGraphs(first + second); len(got) != 2 || got[0] != first || got[1] != second {
		t.Fatalf("%q", got)
	}
	for _, one := range []string{first, second, "digraph { a -> ", "digraph { a } }", "// nothing\n", ""} {
		if got := dotGraphs(one); strings.Join(got, "") != one || (len(got) != 1) != (one == "digraph { a } }") {
			t.Errorf("%q became %q", one, got)
		}
	}
	if got := dotGraphs(first + "\ndigraph { a -> "); len(got) != 2 {
		t.Errorf("an unfinished graph has no error to show: %q", got)
	}
	if got := diagramBlocks("dot", []byte(strings.Repeat("digraph { A -> B }\n", 100))); len(got) != 12 {
		t.Errorf("graph count cap: %d", len(got))
	}
	f, budget := &FileDiff{Ext: "gv"}, 10000
	loadDiagramPreviews(f, []byte(first+second), []byte(first+strings.Replace(second, "q", "r", 1)), &budget)
	if len(f.Diagrams) != 2 || f.Diagrams[0].Old != f.Diagrams[0].New || f.Diagrams[1].Old == f.Diagrams[1].New {
		t.Fatalf("%+v", f.Diagrams)
	}
}

func TestDiagramPreviewsUseGitSidesAndKeepSource(t *testing.T) {
	root := sourceFixture(t)
	sourceWrite(t, root, "flow.mmd", "flowchart LR\n A --> B\n")
	sourceWrite(t, root, "graph.gv", "digraph { A -> B }\n")
	sourceWrite(t, root, "design.md", "```mermaid\nflowchart LR\n A --> B\n```\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Base diagrams")
	sourceWrite(t, root, "flow.mmd", "flowchart LR\n A --> B --> C\n")
	sourceWrite(t, root, "graph.gv", "digraph { A -> B -> C }\n")
	sourceWrite(t, root, "design.md", "```dot\ndigraph { X -> Y }\n```\n```mermaid\nflowchart LR\n A --> C\n```\n")
	a := sourceArgs(root)
	a.Worktree = true
	_, files := sourceLoad(t, a)
	for _, path := range []string{"flow.mmd", "graph.gv", "design.md"} {
		f := files[path]
		if f == nil || len(f.Diagrams) == 0 || f.Content == nil || len(f.Hunks) == 0 {
			t.Fatalf("%s lost preview or source diff", path)
		}
	}
	flow := files["flow.mmd"].Diagrams[0]
	if flow.Old != "flowchart LR\n A --> B\n" || flow.New != "flowchart LR\n A --> B --> C\n" {
		t.Fatalf("incorrect Git sides: %+v", flow)
	}
	doc := files["design.md"].Diagrams
	if len(doc) != 2 || doc[0].Old != "" || doc[0].Kind != "dot" || doc[1].Old == "" || doc[1].New == "" {
		t.Fatalf("new DOT block should not shift the Mermaid pair: %+v", doc)
	}
}

func TestDiagramPreviewBudgetAndMissingSides(t *testing.T) {
	for _, side := range []string{"old", "new"} {
		f := &FileDiff{Ext: "dot"}
		budget := 30
		var old, current []byte
		if side == "old" {
			old = []byte("digraph { A -> B }")
		} else {
			current = []byte("digraph { A -> B }")
		}
		loadDiagramPreviews(f, old, current, &budget)
		if len(f.Diagrams) != 1 || budget >= 30 {
			t.Fatal("single-sided diagram was not loaded")
		}
		loadDiagramPreviews(&FileDiff{Ext: "dot"}, old, current, &budget)
		if budget < 0 {
			t.Fatal("diagram exceeded the remaining budget")
		}
	}
}

func TestPreviewRuntimesOnlyIncludeNeededFormats(t *testing.T) {
	for _, tc := range []struct {
		name string
		file map[string]any
		want []string
	}{
		{"plain", map[string]any{}, nil},
		{"image", map[string]any{"img": map[string]string{"new": "data:image/png;base64,eA=="}}, nil},
		{"markdown", map[string]any{"formatted": &FormattedPreview{Kind: "markdown"}}, []string{"markdown"}},
		{"pdf", map[string]any{"pdf": map[string]string{}}, []string{"pdf", "pdf-worker"}},
		{"struct diagrams", map[string]any{"diagrams": []DiagramPreview{{Kind: "dot"}}}, []string{"dot"}},
		{"JSON diagrams", map[string]any{"diagrams": []any{map[string]any{"kind": "mermaid"}}}, []string{"mermaid"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			if err := writePreviewRuntimes(&out, map[string]any{"files": []any{tc.file}}); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"pdf", "pdf-worker", "dot", "mermaid", "markdown"} {
				if strings.Contains(out.String(), `id="preview-runtime-`+name+`"`) != stringIn(name, tc.want) {
					t.Errorf("unexpected runtime inclusion: %s", name)
				}
			}
		})
	}
}
