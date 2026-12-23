package main

import (
	"bytes"
	"context"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"review-lens/internal/analysis"
)

type callTarget struct {
	lang, name, scope string
	decl              analysis.Location
}

// A package-local compiler runs once per directory. Resolvers with module
// support share one check across the candidate packages for this review.
func (t callTarget) group(r *analysis.Resolver) string {
	if r.Manifest != "" {
		return t.lang
	}
	return t.lang + "\x00" + path.Dir(t.decl.Path)
}

// How long the compiler may take to check a folder and name its types, before the page does without.
var typeCheckWait = 8 * time.Second

func (s *LensServer) typeCheckContext() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), typeCheckWait)
	go func() {
		select {
		case <-s.Hub.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func (s *LensServer) checkImpact(src *Source, files []*FileDiff, cache *analysisCache, index int) impactResult {
	first := cache.impact[index]
	adapter := analyzers.Adapters[first.target.lang]
	r := adapter.Resolver
	if r == nil {
		return first
	}
	key := first.target.group(r)
	job, _ := cache.checks.LoadOrStore(key, sync.OnceValue(func() map[int]impactResult {
		if r.Compiler != "" {
			s.analysis.compiler.Lock()
			defer s.analysis.compiler.Unlock()
		}
		ctx, cancel := s.typeCheckContext()
		defer cancel()
		group := map[int]impactResult{}
		for i, v := range cache.impact {
			if v.target.lang == first.target.lang && v.target.group(r) == key {
				group[i] = v
			}
		}
		if r.Compiler != "" && r.Manifest == "" {
			folder := s.compileFolder(ctx, src, first.target.decl.Path, r)
			if folder == nil {
				return nil
			}
			return applyBindings(group, folder.bindings, folder.files)
		}
		sources, ok := checkSources(ctx, src, files, s.analysis.index.Load(), first.target.lang, r, group)
		if !ok || ctx.Err() != nil {
			return nil
		}
		if r.Compiler != "" {
			sources.Compile = typeCompilers[r.Compiler].compile
		}
		evidence := r.Resolve(ctx, sources)
		evidence.Partial = evidence.Partial || sources.Partial
		if ctx.Err() != nil || len(evidence.Functions) == 0 {
			return nil
		}
		return applyBindings(group, evidence, sources.Files)
	}))
	if result, ok := job.(func() map[int]impactResult)()[index]; ok {
		if param := cache.report.Findings[index].Parameter; param != "" {
			result.Calls = markOmitted(result.Calls, param)
			result.Tests = markOmitted(result.Tests, param)
		}
		result.Calls = explainCalls(result.Calls, cache.report.Findings[index].Finding, first.params)
		result.Tests = explainCalls(result.Tests, cache.report.Findings[index].Finding, first.params)
		return result
	}
	return first
}

// Package membership comes from the same immutable head as the syntax
// search. For mutable reviews only captured, changed source is available.
func checkSources(ctx context.Context, src *Source, files []*FileDiff, idx *callIndex, lang string, r *analysis.Resolver, group map[int]impactResult) (analysis.Sources, bool) {
	dirs := map[string]bool{}
	owners := map[string]bool{}
	for _, impact := range group {
		dirs[path.Dir(impact.target.decl.Path)] = true
		owners[path.Dir(impact.target.decl.Path)] = true
		if r.Manifest != "" {
			for _, p := range impact.candidates {
				dirs[path.Dir(p)] = true
			}
		}
	}
	return loadCheckSources(ctx, src, files, idx, lang, r, dirs, owners)
}

func loadCheckSources(ctx context.Context, src *Source, files []*FileDiff, idx *callIndex, lang string, r *analysis.Resolver, dirs, owners map[string]bool) (analysis.Sources, bool) {
	var empty analysis.Sources
	committed := src.HeadMode == "commit" && isObjectID(src.Head)
	blobs := analysisBlobs(src, ctx.Done())
	defer blobs.Close()
	captured := map[string]*string{}
	packages := map[string][]string{}
	manifests := map[string]bool{}
	add := func(p string) {
		if r.Manifest != "" && path.Base(p) == r.Manifest {
			manifests[p] = true
			return
		}
		if !dirs[path.Dir(p)] {
			return
		}
		if language, ext := LangOf(p); language == lang && KindOf(p, language, ext) != "gen" {
			dir := path.Dir(p)
			packages[dir] = append(packages[dir], p)
		}
	}
	for _, f := range files {
		if f.Status == "D" || f.Binary || f.Lang != lang {
			continue
		}
		captured[f.Path] = f.Content
		if !committed {
			add(f.Path)
		}
	}
	if committed && idx != nil && idx.head == src.Head {
		blobs.headBlobs = idx.blobs
		for _, p := range idx.manifests {
			manifests[p] = true
		}
		for p := range idx.blobs {
			add(p)
		}
	} else if committed {
		list, ok := analysisGit(src.Repo, ctx.Done(), 12<<20, "ls-tree", "-r", "-z", "--name-only", src.Head)
		if !ok {
			return empty, false
		}
		for p := range strings.SplitSeq(string(list), "\x00") {
			add(p)
		}
	}
	out := analysis.Sources{Files: map[string][]byte{}}
	// A common method name can span hundreds of packages. Prioritize edited
	// packages, then include whole candidate packages within the file limit.
	var order []string
	for dir := range packages {
		order = append(order, dir)
	}
	slices.SortFunc(order, func(a, b string) int {
		if owners[a] != owners[b] {
			if owners[a] {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	})
	var paths []string
	for _, dir := range order {
		if len(paths)+len(packages[dir]) > r.MaxFiles {
			out.Partial = true
			continue
		}
		slices.Sort(packages[dir])
		paths = append(paths, packages[dir]...)
	}
	if len(paths) == 0 {
		return empty, false
	}
	budget := r.MaxBytes
	var pending []blobRequest
	for _, p := range paths {
		if text := captured[p]; text != nil {
			budget -= len(*text)
			if budget < 0 {
				return empty, false
			}
			out.Files[p] = []byte(*text)
		} else if committed {
			pending = append(pending, blobRequest{nil, p})
		} else {
			return empty, false
		}
	}
	if committed && r.Manifest != "" {
		seen := map[string]bool{}
		for _, source := range paths {
			dir := path.Dir(source)
			for !seen[dir] {
				seen[dir] = true
				if p := path.Join(dir, r.Manifest); manifests[p] {
					pending = append(pending, blobRequest{nil, p})
					break
				}
				dir = path.Dir(dir)
			}
		}
	}
	for len(pending) > 0 {
		if ctx.Err() != nil {
			return empty, false
		}
		batch := pending[:min(len(pending), 8)]
		pending = pending[len(batch):]
		for i, data := range blobs.readMany(batch) {
			p := batch[i].path
			budget -= len(data)
			if data == nil || budget < 0 {
				return empty, false
			}
			out.Files[p] = data
		}
	}
	return out, true
}

type callEvidence struct {
	confirmed, unknown bool
	dynamic            bool
	defaults           []string
}

// Multiple calls can share a physical line. A confirmed call wins. Otherwise
// retain the row if even one call is unresolved, including interface dispatch.
func applyBindings(group map[int]impactResult, b analysis.Bindings, files map[string][]byte) map[int]impactResult {
	byName := map[string][]analysis.Binding{}
	for _, call := range b.Calls {
		byName[call.Name] = append(byName[call.Name], call)
	}
	lines := map[string][][]byte{}
	resolved := map[callTarget]impactResult{}
	out := map[int]impactResult{}
	for i, original := range group {
		t := original.target
		if !b.Functions[t.decl] {
			continue
		}
		result, ok := resolved[t]
		if !ok {
			sites := map[analysis.Location]callEvidence{}
			for _, call := range byName[t.name] {
				state := sites[call.Site]
				state.confirmed = state.confirmed || call.Target == t.decl
				state.unknown = state.unknown || !b.Functions[call.Target]
				state.dynamic = state.dynamic || call.Dynamic
				if call.Target == t.decl {
					state.defaults = append(state.defaults, call.Defaults...)
				}
				sites[call.Site] = state
			}
			result = original
			result.Calls, result.Tests = nil, nil
			result.Checked = true
			result.Partial = result.Partial || b.Partial
			for _, list := range [][]possibleCall{original.Calls, original.Tests} {
				for _, site := range list {
					loc := analysis.Location{Path: site.Path, Line: site.Line}
					v, found := sites[loc]
					if found && !v.confirmed && !v.unknown {
						continue
					}
					site.Confirmed = v.confirmed
					site.Dynamic, site.defaults = v.dynamic && !v.confirmed, v.defaults
					site.Omits = ""
					result.addSite(site)
					delete(sites, loc)
				}
			}
			for loc, v := range sites {
				if !v.confirmed && !(v.unknown && slices.Contains(original.candidates, loc.Path)) {
					continue
				}
				if lines[loc.Path] == nil {
					lines[loc.Path] = bytes.Split(files[loc.Path], []byte{'\n'})
				}
				if loc.Line <= 0 || loc.Line > len(lines[loc.Path]) {
					continue
				}
				text := chatTruncate(strings.TrimSpace(string(lines[loc.Path][loc.Line-1])), 180)
				result.addSite(possibleCall{Path: loc.Path, Line: loc.Line, Code: text, Confirmed: v.confirmed, Dynamic: v.dynamic && !v.confirmed, defaults: v.defaults})
			}
			result.Calls = result.ranked(result.Calls)
			result.Tests = result.ranked(result.Tests)
			resolved[t] = result
		}
		out[i] = result
	}
	return out
}

func (r *impactResult) addSite(site possibleCall) {
	lang, ext := LangOf(site.Path)
	if KindOf(site.Path, lang, ext) == "test" {
		r.Tests = append(r.Tests, site)
	} else {
		r.Calls = append(r.Calls, site)
	}
}

func (r *impactResult) ranked(sites []possibleCall) []possibleCall {
	slices.SortFunc(sites, func(a, b possibleCall) int {
		if a.Confirmed != b.Confirmed {
			if a.Confirmed {
				return -1
			}
			return 1
		}
		if a.Path != b.Path {
			return strings.Compare(a.Path, b.Path)
		}
		return a.Line - b.Line
	})
	if len(sites) > 12 {
		r.Partial = true
		return sites[:12:12]
	}
	return sites
}
