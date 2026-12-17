package main

import (
	"context"
	"sync"
	"time"

	"review-lens/internal/analysis"
)

func (f locatedFinding) hasTrace() bool { return f.NullFlow != "" || f.FlowKind != "" }

// A removed guard points to the surviving declaration in the main report.
// Use the actual hunk position to distinguish work before and after the edit.
func afterRemovedLine(f *FileDiff, line int) int {
	for _, h := range f.Hunks {
		if line < h.OS || line >= h.OS+h.OL {
			continue
		}
		next := h.NS
		for _, row := range h.Lines {
			if row.O == line {
				return next
			}
			if row.N > 0 {
				next = row.N + 1
			}
		}
	}
	return 0
}

// Each review compiles the small value model once per requested language.
// Only immutable source is used, with the same package and byte limits as
// the caller checks. This route never invokes an external compiler.
func (s *LensServer) traceValue(src *Source, files []*FileDiff, cache *analysisCache, index int) analysis.FlowResult {
	first := cache.impact[index]
	finding := cache.report.Findings[index]
	lang := first.target.lang
	adapter := analyzers.Adapters[lang]
	if adapter.Flow == nil || first.target.decl.Line == 0 {
		return analysis.FlowResult{Partial: true, Unavailable: true}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	go func() {
		select {
		case <-s.Hub.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	job, _ := cache.flowPrograms.LoadOrStore(lang, sync.OnceValue(func() *analysis.FlowProgram {
		group := map[int]impactResult{}
		for i, v := range cache.impact {
			if v.target.lang == lang && cache.report.Findings[i].hasTrace() {
				group[i] = v
			}
		}
		limits := adapter.Resolver
		if limits == nil || limits.Compiler != "" {
			limits = &analysis.Resolver{MaxFiles: 96, MaxBytes: 2 << 20}
		}
		sources, ok := checkSources(ctx, src, files, s.analysis.index.Load(), lang, limits, group)
		if !ok || ctx.Err() != nil {
			return nil
		}
		return adapter.Flow.Build(ctx, sources)
	}))
	program := job.(func() *analysis.FlowProgram)()
	var result analysis.FlowResult
	if finding.FlowKind != "" {
		anchor := 0
		if finding.Removed {
			anchor = afterRemovedLine(files[finding.file], finding.OldLine)
		}
		result = program.TraceReview(ctx, first.target.decl, finding.Finding, anchor)
	} else {
		line := 0
		if finding.Kind == "Forced access" {
			line = finding.Line
		}
		result = program.Trace(ctx, first.target.decl, finding.Input, line)
	}
	result.ChangedOnly = first.ChangedOnly
	result.Partial = result.Partial || first.Partial || ctx.Err() != nil
	return result
}
