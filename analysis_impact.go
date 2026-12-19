package main

import (
	"bytes"
	"slices"
	"sort"
	"strings"

	"review-lens/internal/analysis"
)

type possibleCall struct {
	Path        string `json:"path"`
	Line        int    `json:"line"`
	Code        string `json:"code"`
	Omits       string `json:"omits,omitempty"`
	Confirmed   bool   `json:"confirmed,omitempty"`
	Dynamic     bool   `json:"dynamic,omitempty"`
	UsesDefault string `json:"usesDefault,omitempty"`
	Effect      string `json:"effect,omitempty"`
	Caller      string `json:"caller,omitempty"`
	call        analysis.Symbol
	caller      analysis.Symbol
	labels      []string
	defaults    []string
}
type impactResult struct {
	Symbol      string         `json:"symbol"`
	Web         bool           `json:"web,omitempty"`
	Calls       []possibleCall `json:"calls"`
	Tests       []possibleCall `json:"tests"`
	Partial     bool           `json:"partial"`
	ChangedOnly bool           `json:"changedOnly"`
	Checker     string         `json:"checker,omitempty"`
	Explicit    bool           `json:"explicit,omitempty"`
	Checked     bool           `json:"checked,omitempty"`
	target      callTarget
	params      []analysis.Parameter
	candidates  []string
}

type impactKey struct{ lang, name, scope string }

// Resolve owners first, then search the union of their names in one Git pass.
// Parse only candidate files and share call sites between findings. Staged and
// worktree reviews never fall back to a later, mutable checkout.
func findImpact(src *Source, files []*FileDiff, findings []locatedFinding, done <-chan struct{}) []impactResult {
	return indexedImpact(src, files, findings, done, nil)
}

func indexedImpact(src *Source, files []*FileDiff, findings []locatedFinding, done <-chan struct{}, idx *callIndex) []impactResult {
	blobs := analysisBlobs(src, done)
	defer blobs.Close()
	store := newFactStore(src)
	committed := src.HeadMode == "commit" && isObjectID(src.Head)
	keys := make([]impactKey, len(findings))
	owners := make([]callTarget, len(findings))
	targets := map[impactKey]*impactResult{}
	aliases := map[impactKey]impactKey{}
	params := make([][]analysis.Parameter, len(findings))
	ownerFiles := map[int][]int{}
	for i, f := range findings {
		if f.Permission != nil {
			continue
		}
		ownerFiles[f.file] = append(ownerFiles[f.file], i)
	}
	for index, ids := range ownerFiles {
		f := files[index]
		if analyzers.Adapters[f.Lang].Index == nil {
			continue
		}
		oid := ""
		if committed {
			oid = f.NewOID
		}
		if !committed && f.Content == nil {
			continue
		}
		var requests []blobRequest
		r := store.request(f.Lang, oid, blobRequest{nil, f.Path}, f.Content, &requests)
		facts := r.resolve(store, blobs.readMany(requests))
		if facts == nil {
			continue
		}
		info := facts.Symbols
		for _, i := range ids {
			owner := info.Owner(findings[i].Line)
			if owner.Name == "" || len(owner.Name) > 128 || len(owner.Scope) > 128 {
				continue
			}
			name := strings.Clone(owner.Name)
			owners[i] = callTarget{lang: f.Lang, name: name, scope: strings.Clone(owner.Scope), decl: analysis.Location{Path: f.Path, Line: owner.Line}}
			key := impactKey{analyzers.CallFamily(f.Lang), name, strings.ToLower(strings.Clone(owner.Scope))}
			if f.Lang == "c" && owner.FileLocal {
				key.scope = f.Path
			}
			// A Go selector needs type resolution to identify its receiver.
			if f.Lang == "go" {
				key.scope = ""
			}
			keys[i] = key
			label := name
			if key.scope != "" && f.Lang != "c" {
				label = owner.Scope + "." + name
				for alias, typ := range info.Aliases {
					if typ == owner.Scope && len(alias) <= 128 {
						aliases[impactKey{key.lang, name, strings.ToLower(strings.Clone(alias))}] = key
					}
				}
			}
			targets[key] = &impactResult{Symbol: label, ChangedOnly: !committed, Web: key.lang == "js"}
			params[i] = owner.Params
		}
	}
	out := make([]impactResult, len(keys))
	if len(targets) == 0 {
		return out
	}
	for alias, key := range aliases {
		if targets[alias] == nil {
			targets[alias] = targets[key]
		}
	}
	partial := scanCallTargets(src, files, targets, done, idx, blobs)
	props := webPropConsumers(src, files, findings, owners, keys, targets, done, idx, blobs)
	for i, key := range keys {
		if result := targets[key]; result != nil {
			out[i] = *result
			target := owners[i]
			out[i].target = target
			if result.Web {
				out[i].Calls = webSites(result.Calls, target.decl.Path)
				out[i].Tests = webSites(result.Tests, target.decl.Path)
			}
			if target.scope != "" {
				out[i].Symbol = target.scope + "." + target.name
			}
			if resolver := analyzers.Adapters[target.lang].Resolver; resolver != nil && checkerAvailable(src, resolver) {
				out[i].Checker = resolver.Name
				out[i].Explicit = resolver.Compiler != ""
			}
			if more, ok := props[target]; ok {
				out[i].Calls = out[i].ranked(append(out[i].Calls, more.Calls...))
				out[i].Tests = out[i].ranked(append(out[i].Tests, more.Tests...))
				out[i].Partial = out[i].Partial || more.Partial
			}
			if parameter := findings[i].Parameter; parameter != "" && key.lang != "js" {
				out[i].Calls = markOmitted(result.Calls, parameter)
				out[i].Tests = markOmitted(result.Tests, parameter)
			}
			out[i].params = params[i]
			out[i].Calls = explainCalls(out[i].Calls, findings[i].Finding, params[i])
			out[i].Tests = explainCalls(out[i].Tests, findings[i].Finding, params[i])
			out[i].Partial = partial || out[i].Partial
		}
	}
	return out
}

func markOmitted(sites []possibleCall, parameter string) []possibleCall {
	out := append([]possibleCall(nil), sites...)
	for i, site := range out {
		if site.Confirmed && slices.Contains(site.defaults, parameter) {
			out[i].UsesDefault = parameter
		} else if !site.Confirmed && site.labels != nil && !slices.Contains(site.labels, parameter) {
			out[i].Omits = parameter
		}
	}
	return out
}

func recordCalls(targets map[impactKey]*impactResult, path, lang string, test bool, symbols analysis.Symbols, data []byte) {
	lang = analyzers.CallFamily(lang)
	var lines [][]byte
	for _, call := range symbols.Calls {
		key := impactKey{lang, call.Name, strings.ToLower(call.Scope)}
		if lang == "c" && call.FileLocal {
			key.scope = path
		}
		result := targets[key]
		if result == nil && !call.Qualified && !(lang == "c" && call.FileLocal) {
			result = targets[impactKey{lang, call.Name, ""}]
		}
		if result == nil {
			continue
		}
		// Keep candidate paths before the display cap. A true caller can be
		// preceded by many unrelated methods with the same name.
		if n := len(result.candidates); n == 0 || result.candidates[n-1] != path {
			result.candidates = append(result.candidates, path)
		}
		list := &result.Calls
		if test {
			list = &result.Tests
		}
		if len(*list) >= 12 {
			result.Partial = true
			continue
		}
		if len(*list) > 0 {
			last := (*list)[len(*list)-1]
			if last.Path == path && last.Line == call.Line {
				// A line shared by two calls cannot safely attribute the
				// supplied labels to either one after type resolution.
				(*list)[len(*list)-1].labels = nil
				(*list)[len(*list)-1].call = analysis.Symbol{}
				continue
			}
		}
		if lines == nil {
			lines = bytes.Split(data, []byte{'\n'})
		}
		if call.Line < 1 || call.Line > len(lines) {
			continue
		}
		snippet := chatTruncate(strings.TrimSpace(string(lines[call.Line-1])), 180)
		owner := symbols.Owner(call.Line)
		caller := owner.Name
		if owner.Scope != "" {
			caller = owner.Scope + "." + caller
		}
		*list = append(*list, possibleCall{Path: path, Line: call.Line, Code: snippet, labels: call.Labels, Caller: caller, caller: owner, call: call})
	}
}

// Search one layer of the reverse call graph, even for many callers.
// Pin every layer to the same revision and cap its source reads.
func scanCallTargets(src *Source, files []*FileDiff, targets map[impactKey]*impactResult, done <-chan struct{}, idx *callIndex, blobs *Blobs) bool {
	store := newFactStore(src)
	committed := src.HeadMode == "commit" && isObjectID(src.Head)
	names, langs := map[string]bool{}, map[string]bool{}
	for key := range targets {
		names[key.name] = true
		langs[key.lang] = true
	}
	var paths []string
	var partial bool
	changed := map[string]*FileDiff{}
	for _, f := range files {
		if f.Status != "D" && f.Kind != "gen" && langs[analyzers.CallFamily(f.Lang)] && !f.Binary {
			changed[f.Path] = f
			if !committed {
				paths = append(paths, f.Path)
			}
		}
	}
	if committed && idx != nil && idx.head == src.Head {
		paths, partial = idx.candidates(targets, langs)
		blobs.headBlobs = idx.blobs
	} else if committed {
		args := []string{"grep", "-l", "-z", "-I", "--no-textconv", "--threads=2", "-w", "-F"}
		for name := range names {
			args = append(args, "-e", name)
		}
		args = append(args, src.Head, "--")
		for ext, lang := range languages {
			if langs[analyzers.CallFamily(lang)] {
				args = append(args, "*."+ext)
			}
		}
		data, ok := analysisGit(src.Repo, done, 2<<20, args...)
		if !ok {
			partial = true
			for path := range changed {
				paths = append(paths, path)
			}
		}
		for raw := range bytes.SplitSeq(data, []byte{0}) {
			path, ok := strings.CutPrefix(string(raw), src.Head+":")
			if !ok {
				continue
			}
			lang, ext := LangOf(path)
			if langs[analyzers.CallFamily(lang)] && KindOf(path, lang, ext) != "gen" {
				paths = append(paths, path)
			}
		}
	}
	sort.Slice(paths, func(i, j int) bool {
		a, b := changed[paths[i]] != nil, changed[paths[j]] != nil
		if a != b {
			return a
		}
		return paths[i] < paths[j]
	})
	const maxPaths = 200
	if len(paths) > maxPaths {
		paths = paths[:maxPaths]
		partial = true
	}
	budget := 16 << 20
	for len(paths) > 0 && budget > 0 {
		select {
		case <-done:
			return true
		default:
		}
		batch := paths[:min(8, len(paths))]
		paths = paths[len(batch):]
		var requests []blobRequest
		for _, path := range batch {
			if f := changed[path]; f != nil && f.Content != nil {
				continue
			}
			if committed {
				requests = append(requests, blobRequest{nil, path})
			}
		}
		blobsData := blobs.readMany(requests)
		for _, path := range batch {
			var data []byte
			if f := changed[path]; f != nil && f.Content != nil {
				data = []byte(*f.Content)
			} else if committed {
				data, blobsData = blobsData[0], blobsData[1:]
			}
			budget -= len(data)
			if data == nil || budget < 0 {
				partial = true
				continue
			}
			lang, ext := LangOf(path)
			oid := blobs.headBlobs[path]
			if committed && changed[path] != nil {
				oid = changed[path].NewOID
			}
			facts := store.load(lang, oid)
			if facts == nil {
				facts = store.parse(lang, oid, data)
			}
			if facts == nil {
				partial = true
				continue
			}
			recordCalls(targets, path, lang, KindOf(path, lang, ext) == "test", facts.Symbols, data)
		}
	}

	return partial || len(paths) > 0
}

func explainCalls(sites []possibleCall, f analysis.Finding, params []analysis.Parameter) []possibleCall {
	if len(sites) == 0 {
		return sites
	}
	out := slices.Clone(sites)
	for i, site := range sites {
		out[i].Effect = f.ExplainCall(params, site.call)
	}
	return out
}
