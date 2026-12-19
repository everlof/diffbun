package main

import (
	"slices"
	"strings"
	"unicode/utf8"

	"review-lens/internal/analysis"
)

type cOverview struct {
	Names    []string            `json:"names"`
	Uses     []string            `json:"uses"`
	Includes []analysis.CInclude `json:"includes"`
}
type cFunction struct {
	Start int    `json:"start"`
	Name  string `json:"name"`
	Line  int    `json:"line"`
	Local bool   `json:"local,omitempty"`
	New   bool   `json:"new,omitempty"`
}

type cReviewData struct {
	Functions []cFunction        `json:"functions,omitempty"`
	Before    *cOverview         `json:"old,omitempty"`
	After     *cOverview         `json:"new,omitempty"`
	Changes   []analysis.CChange `json:"changes"`
	Partial   bool               `json:"partial,omitempty"`
}

func cReviewFile(f *FileDiff) bool { return f.Lang == "c" && !f.Binary && f.Kind != "gen" }

func cDocument(store factStore, oid string, data []byte) *analysis.CDocument {
	if data == nil || len(data) > symbolFileLimit || !utf8.Valid(data) || slices.Contains(data, byte(0)) {
		return nil
	}
	facts := store.load("c", oid)
	if facts == nil {
		facts = store.parse("c", oid, data)
	}
	if facts == nil {
		return nil
	}
	return facts.Symbols.C
}

func cSummary(doc *analysis.CDocument) *cOverview {
	if doc == nil {
		return nil
	}
	summary := &cOverview{Includes: doc.Includes}
	local := map[string][]analysis.CDefinition{}
	for _, d := range doc.Definitions {
		if d.Kind == "field" || d.Kind == "parameter" || d.ScopeStart != 0 || d.Owner != "" && d.Kind != "enumerator" || d.Local {
			if d.Kind != "field" {
				local[d.Name] = append(local[d.Name], d)
			}
			continue
		}
		summary.Names = append(summary.Names, d.Name)
	}
	for _, u := range doc.Uses {
		shadowed := slices.ContainsFunc(local[u.Name], func(d analysis.CDefinition) bool {
			return d.ScopeStart <= u.Offset && u.Offset < d.ScopeEnd && (d.Local || d.Offset <= u.Offset)
		})
		if !u.Member && !shadowed {
			summary.Uses = append(summary.Uses, u.Name)
		}
	}
	slices.Sort(summary.Names)
	summary.Names = slices.Compact(summary.Names)
	slices.Sort(summary.Uses)
	summary.Uses = slices.Compact(summary.Uses)
	return summary
}

func loadCReview(f *FileDiff, src *Source, old, current []byte, budget *int) {
	if !cReviewFile(f) {
		return
	}
	f.CReview = &cReviewData{Partial: true}
	if *budget < len(old)+len(current) || len(old) > symbolFileLimit || len(current) > symbolFileLimit {
		return
	}
	*budget -= len(old) + len(current)
	store := newFactStore(src)
	newOID := ""
	if src.HeadMode == "commit" {
		newOID = f.NewOID
	}
	a, b := cDocument(store, f.OldOID, old), cDocument(store, newOID, current)
	if f.Status == "A" {
		a = &analysis.CDocument{}
	}
	if f.Status == "D" {
		b = &analysis.CDocument{}
	}
	header := strings.EqualFold(f.Ext, "h") || strings.HasSuffix(strings.ToLower(f.Path), ".h")
	f.CReview = &cReviewData{Before: cSummary(a), After: cSummary(b), Changes: analysis.CChanges(a, b, header),
		Partial: a == nil || b == nil || a.Partial || b.Partial}
	if !f.CReview.Partial {
		// Track definitions independently of the public API. A prototype
		// does not count as a body, and a move within a file is not new.
		seen := map[string]bool{}
		for _, d := range a.Definitions {
			if d.Body {
				seen[d.Name] = true
			}
		}
		for _, d := range b.Definitions {
			if d.Body {
				f.CReview.Functions = append(f.CReview.Functions, cFunction{Name: d.Name, Start: d.Start, Line: d.Line, Local: d.Local, New: !seen[d.Name]})
			}
		}
	}
}
