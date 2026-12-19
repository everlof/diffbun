package main

import (
	"errors"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"

	"review-lens/internal/analysis"
	"review-lens/internal/permissions"
)

// Each LensServer serves one immutable diff. The first painted tab starts the
// job. Concurrent tabs and reloads share its result, never the active editor.
var analyzers = analysis.New()

func (h *Hub) pageHost() map[string]any {
	host := map[string]any{"token": h.PageToken, "jev": h.Jev.Ready(), "port": h.Port, "build": h.Build,
		"analysis": hasAnalysis(h.Jev, h.ShareURL == ""), "local": h.ShareURL == ""}
	if h.ShareURL == "" && h.Jev != nil && hasSymbols(h.Jev.Source, h.Jev.Files) {
		host["symbols"] = symbolInspectors()
	}
	if h.ShareURL == "" && h.Jev != nil && hasFirmware(h.Jev.Source, h.Jev.Files) {
		host["firmware"] = true
	}
	return host
}

func hasAnalysis(j *JevChat, local bool) bool {
	if j == nil || j.Source == nil || j.Source.Repo == nil || j.Source.HeadMode == "patch" || j.Source.Base == "" {
		return false
	}
	for _, f := range j.Files {
		if local && permissionCandidate(f) {
			return true
		}
		if analyzers.Adapters[f.Lang].Supported() && !f.Binary && f.Kind != "gen" && f.Status != "A" && f.Status != "D" {
			return true
		}
	}
	return local && hasProtections(j.Source)
}

type analysisCache struct {
	firmware                firmwareCache
	once                    sync.Once
	accessOnce              sync.Once
	access                  accessReport
	report                  analysisReport
	impactOnce, historyOnce sync.Once
	impact                  []impactResult
	history                 *historyWindow
	indexOnce               sync.Once
	index                   atomic.Pointer[callIndex]
	checks                  sync.Map
	paths                   sync.Map
	flowPrograms            sync.Map
	flows                   sync.Map
	protected               sync.Map
	behaviorOnce            sync.Once
	behavior                behaviorHistory
	compiler                sync.Mutex
	folders                 map[folderKey]*checkedFolder
}

// A checkpoint comparison uses its own line numbers, source and results.
type reviewComparison struct {
	source *Source
	files  []*FileDiff
	cache  analysisCache
}

type locatedFinding struct {
	Path string `json:"path"`
	analysis.Finding
	Probe      string              `json:"probe,omitempty"`
	NullFlow   string              `json:"nullFlow,omitempty"`
	FlowKind   string              `json:"flowKind,omitempty"`
	Permission *permissions.Change `json:"permission,omitempty"`
	file       int
}

type analysisReport struct {
	Build                 string            `json:"build"`
	Checked               int               `json:"checked"`
	Skipped               int               `json:"skipped"`
	PermissionFiles       int               `json:"permissionFiles,omitempty"`
	SkippedPermissions    int               `json:"skippedPermissions,omitempty"`
	IncompletePermissions []permissionIssue `json:"incompletePermissions,omitempty"`
	Truncated             bool              `json:"truncated"`
	Findings              []locatedFinding  `json:"findings"`
	Context               bool              `json:"context"`
	Since                 string            `json:"since,omitempty"`
	Access                bool              `json:"access,omitempty"`
	HasProtections        bool              `json:"hasProtections,omitempty"`
	documents             []permissions.Document
}

func (s *LensServer) serveAnalysis(w http.ResponseWriter, r *http.Request) {
	h := s.Hub
	if r.URL.Query().Get("build") != h.Build || h.Jev == nil {
		serverError(w, 409, errors.New("the review has changed"))
		return
	}
	query := r.URL.Query()
	src, files, cache := h.Jev.Source, h.Jev.Files, &s.analysis
	since := query.Get("since")
	if since != "" {
		comparison := s.comparison.Load()
		if comparison == nil || comparison.source.Base != since {
			serverError(w, 409, errors.New("reopen the checkpoint comparison"))
			return
		}
		src, files, cache = comparison.source, comparison.files, &comparison.cache
	}
	if r.URL.Path == "/api/analysis/firmware" {
		s.serveFirmware(w, r, src, files, &cache.firmware)
		return
	}
	if r.URL.Path == "/api/analysis/symbols" {
		s.serveSymbols(w, r, src, files)
		return
	}
	cache.once.Do(func() {
		cache.report = analyzeFiles(src, files, query.Get("focus"), h.Build, h.done, h.ShareURL == "")
		cache.report.Since = since
		if since != "" && h.ShareURL == "" && slices.ContainsFunc(h.Jev.Files, permissionCandidate) {
			cache.report.Access = true
		}
		// Context can contain code outside the diff. Keep it off shared links.
		cache.report.Context = h.ShareURL == ""
		if cache.report.Context && src != nil && src.HeadMode == "commit" && isObjectID(src.Head) && slices.ContainsFunc(cache.report.Findings, func(f locatedFinding) bool { return f.Permission == nil }) {
			// Both views use the same head, even if only the checkpoint
			// comparison has findings. Neither waits for a cold index.
			s.analysis.indexOnce.Do(func() {
				go func() { s.analysis.index.Store(buildCallIndex(src, h.done)) }()
			})
		}
		for i := range cache.report.Findings {
			f := &cache.report.Findings[i]
			if f.Probe != "" && (!cache.report.Context || since != "" || !probeAvailable(src)) {
				f.Probe = ""
			}
		}
	})
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/api/analysis" {
		report := cache.report
		if report.Context && h.LocalHosts[r.Host] && r.Header.Get("Tailscale-User-Login") == "" {
			report.HasProtections = hasProtections(src)
		}
		writeJSON(w, 200, report)
		return
	}
	if !cache.report.Context || !h.LocalHosts[r.Host] || r.Header.Get("Tailscale-User-Login") != "" {
		serverError(w, 403, errors.New("repository context is only available in a local review"))
		return
	}
	if r.Method == http.MethodGet && since != "" && query.Get("part") == "changes" {
		cache.behaviorOnce.Do(func() { cache.behavior = behaviorSince(h.Jev, src, files, h.done) })
		writeJSON(w, 200, cache.behavior)
		return
	}
	if r.URL.Path == "/api/analysis/access" {
		s.serveAccess(w, r, src, cache)
		return
	}
	index, err := strconv.Atoi(query.Get("finding"))
	if err != nil || index < 0 || index >= len(cache.report.Findings) {
		serverError(w, 400, errors.New("unknown finding"))
		return
	}
	if r.Method == http.MethodPost {
		s.runFinding(w, r, cache.report.Findings[index])
		return
	}
	switch query.Get("part") {
	case "impact", "bindings", "paths", "flow":
		if cache.report.Findings[index].Permission != nil {
			serverError(w, 400, errors.New("permission changes have no call sites"))
			return
		}
		if query.Get("part") == "flow" && !cache.report.Findings[index].hasTrace() {
			serverError(w, 400, errors.New("finding has no value trace"))
			return
		}
		cache.impactOnce.Do(func() {
			cache.impact = indexedImpact(src, files, cache.report.Findings, h.done, s.analysis.index.Load())
		})
		result := cache.impact[index]
		if query.Get("part") == "flow" {
			job, _ := cache.flows.LoadOrStore(index, sync.OnceValue(func() analysis.FlowResult {
				return s.traceValue(src, files, cache, index)
			}))
			writeJSON(w, 200, job.(func() analysis.FlowResult)())
			return
		}
		if query.Get("part") == "paths" {
			// Only reuse type evidence already requested by the reviewer.
			// In particular, tracing never launches an optional compiler.
			if resolver := analyzers.Adapters[result.target.lang].Resolver; resolver != nil {
				if check, ok := cache.checks.Load(result.target.group(resolver)); ok {
					if checked, ok := check.(func() map[int]impactResult)()[index]; ok {
						result = checked
					}
				}
			}
			key := struct {
				target  callTarget
				checked bool
			}{result.target, result.Checked}
			job, _ := cache.paths.LoadOrStore(key, sync.OnceValue(func() callerPaths {
				return traceCallers(src, files, result, h.done, s.analysis.index.Load())
			}))
			writeJSON(w, 200, job.(func() callerPaths)())
			return
		}
		if query.Get("part") == "bindings" && result.Checker != "" {
			result = s.checkImpact(src, files, cache, index)
		}
		writeJSON(w, 200, result)
	case "history":
		cache.historyOnce.Do(func() {
			cache.history = loadHistoryWindow(src, files, h.done)
		})
		if cache.history == nil {
			serverError(w, 503, errors.New("base history unavailable"))
			return
		}
		f := files[cache.report.Findings[index].file]
		path := f.OldPath
		if path == "" {
			path = f.Path
		}
		writeJSON(w, 200, cache.history.forPath(path))
	default:
		serverError(w, 400, errors.New("unknown context"))
	}
}

func changedPairs(file *FileDiff, mayMatch func(string) bool) ([]analysis.Pair, bool) {
	var pairs []analysis.Pair
	candidate := mayMatch == nil
	for _, h := range file.Hunks {
		for _, l := range h.Lines {
			if l.T == 0 || l.Detail.Whitespace {
				continue
			}
			if !candidate && mayMatch(l.Text) {
				candidate = true
			}
			if l.T == 2 {
				if l.Detail.Pair == nil {
					pairs = append(pairs, analysis.Pair{Old: l.O})
				}
				continue
			}
			p := analysis.Pair{New: l.N}
			if l.Detail.Pair != nil {
				p.Old = h.Lines[*l.Detail.Pair].O
			}
			pairs = append(pairs, p)
		}
	}
	if !candidate {
		return nil, len(pairs) > 0
	}
	return pairs, len(pairs) > 0
}

const maxFindings = 500

// Permissions already lead the report, with high-risk changes first.
// Follow them with concrete examples, other direct edits, inferred changes
// and finally speculative matches. Each tier retains file and line order.
// A noisy file cannot exhaust the space for stronger evidence later on.
type rankedFindings [3][]locatedFinding

func (r *rankedFindings) add(report *analysisReport, f locatedFinding) {
	var tier *[]locatedFinding
	switch {
	case f.Confidence == analysis.Speculative:
		tier = &r[2]
	case f.Confidence == analysis.Likely:
		tier = &r[1]
	case f.Logic != nil || f.WhatIf != nil || slices.ContainsFunc(f.Cases, func(c analysis.Case) bool { return c.Before != c.After }):
		tier = &report.Findings
	default:
		tier = &r[0]
	}
	if len(*tier) < maxFindings {
		*tier = append(*tier, f)
	} else {
		report.Truncated = true
	}
}

func (r *rankedFindings) finish(report analysisReport) analysisReport {
	for _, tier := range r {
		n := min(len(tier), maxFindings-len(report.Findings))
		report.Findings = append(report.Findings, tier[:n]...)
		report.Truncated = report.Truncated || n < len(tier)
	}
	return report
}

func analyzeFiles(src *Source, files []*FileDiff, first string, build string, done <-chan struct{}, local bool) analysisReport {
	report := analysisReport{Build: build, Findings: []locatedFinding{}}
	if src == nil || src.Repo == nil || src.Base == "" || src.HeadMode == "patch" {
		return report
	}
	blobs := analysisBlobs(src, done)
	defer blobs.Close()
	store := newFactStore(src)
	// Traverse only stable diff fields. Commit attribution may still be filling
	// in Line.Commit and FileDiff.Commits on the staged delivery path.
	order := make([]int, 0, len(files))
	for i, f := range files {
		if f.Path == first {
			order = append(order, i)
		}
	}
	for i, f := range files {
		if f.Path != first {
			order = append(order, i)
		}
	}
	if local {
		analyzePermissions(src, files, order, store, blobs, &report)
	}
	type candidate struct {
		index    int
		pairs    []analysis.Pair
		old, new factRequest
	}
	const maxBytes = 64 << 20
	var ranked rankedFindings
	total := 0
	for len(order) > 0 {
		select {
		case <-done:
			return ranked.finish(report)
		default:
		}
		var requests []blobRequest
		var pending []candidate
		for len(pending) < 8 && len(order) > 0 {
			i := order[0]
			order = order[1:]
			f := files[i]
			adapter := analyzers.Adapters[f.Lang]
			if f.Binary || !adapter.Supported() || f.Kind == "gen" || f.Status == "A" || f.Status == "D" {
				continue
			}
			pairs, changed := changedPairs(f, adapter.MayMatch)
			if len(pairs) == 0 {
				if changed {
					report.Checked++
				}
				continue
			}
			if total >= maxBytes || f.Content == nil && src.HeadMode != "commit" {
				report.Skipped++
				continue
			}
			path := f.OldPath
			if path == "" {
				path = f.Path
			}
			c := candidate{index: i, pairs: pairs}
			c.old = store.request(f.Lang, f.OldOID, blobRequest{&src.Base, path}, nil, &requests)
			// A worktree or index may have changed since the page was made.
			// Only a pinned commit is safe to load again.
			oid := ""
			if src.HeadMode == "commit" {
				oid = f.NewOID
			}
			c.new = store.request(f.Lang, oid, blobRequest{nil, f.Path}, f.Content, &requests)
			pending = append(pending, c)
		}
		data := blobs.readMany(requests)
		for _, c := range pending {
			f := files[c.index]
			total += c.old.size(data) + c.new.size(data)
			if total > maxBytes {
				report.Skipped++
				continue
			}
			adapter := analyzers.Adapters[f.Lang]
			var findings []analysis.Finding
			var probe string
			var symbols analysis.Symbols
			ok := false
			if adapter.Index != nil {
				before, after := store.resolvePair(c.old, c.new, data)
				if before != nil && after != nil {
					ok = true
					symbols = after.Symbols
					findings = analyzers.CompareSnapshots(before.Snapshot, after.Snapshot, c.pairs, f.Kind == "test")
					if before.Probe == after.Probe {
						probe = after.Probe
					}
				}
			} else {
				findings, ok = analyzers.Compare(f.Lang, c.old.source(data), c.new.source(data), c.pairs)
			}
			if !ok {
				report.Skipped++
				continue
			}
			report.Checked++
			for _, finding := range findings {
				if len(report.Findings) >= maxFindings {
					report.Truncated = true
					return ranked.finish(report)
				}
				// Member use can come from an unchanged line outside the shared diff.
				if local && finding.Member != "" && finding.WhatIf != nil {
					finding.WhatIf.After = "The function still accesses " + finding.Member + ". Check whether the missing value can reach that line."
				}
				located := locatedFinding{Path: f.Path, Finding: finding, file: c.index}
				if local && adapter.Flow != nil && finding.Owner != "" {
					located.FlowKind = finding.ReviewFlow()
				}
				if local && adapter.Flow != nil && (finding.Kind == "Null check removed" || finding.Kind == "Forced access") && finding.Input != "" {
					owner := symbols.Owner(finding.Line)
					if owner.Name != "" && (finding.Kind == "Forced access" || slices.ContainsFunc(owner.Params, func(p analysis.Parameter) bool { return p.Name == finding.Input })) {
						located.NullFlow = adapter.Flow.Null
					}
				}
				if len(finding.Cases) > 0 && (f.OldPath == "" || f.Path == f.OldPath) {
					located.Probe = probe
				}
				ranked.add(&report, located)
			}
		}
	}
	return ranked.finish(report)
}
