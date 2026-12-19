package main

import (
	"bytes"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"review-lens/internal/analysis"
)

// Persist a single projection of the last reviewed tree. The blob map is
// independent of paths, so renames, rebases and branch switches reuse work.
// Build the inverse map in memory only, then publish the whole view at once.
type callManifest struct {
	Head      string
	Manifests []string
	Files     map[string]string   // path -> lang:oid
	Names     map[string][]string // lang:oid -> distinct scoped calls, nil on parse failure
}

type callIndex struct {
	head      string
	manifests []string
	paths     map[string][]string
	blobs     map[string]string
	partial   map[string]bool
}

func (m callManifest) invert() *callIndex {
	idx := &callIndex{head: m.Head, manifests: m.Manifests, paths: map[string][]string{}, blobs: map[string]string{}, partial: map[string]bool{}}
	for path, key := range m.Files {
		lang, oid, _ := strings.Cut(key, ":")
		if !isObjectID(oid) || analyzers.Adapters[lang].Index == nil {
			return nil
		}
		idx.blobs[path] = oid
		if m.Names[key] == nil {
			idx.partial[analyzers.CallFamily(lang)] = true
		}
		for _, name := range m.Names[key] {
			idx.paths[name] = append(idx.paths[name], path)
		}
	}
	return idx
}

func (idx *callIndex) candidates(targets map[impactKey]*impactResult, langs map[string]bool) ([]string, bool) {
	seen := map[string]bool{}
	var paths []string
	for target := range targets {
		scope := target.scope
		if target.lang == "c" {
			scope = ""
		}
		for _, path := range idx.paths[callName(target.name, scope)] {
			lang, _ := LangOf(path)
			if analyzers.CallFamily(lang) == target.lang && !seen[path] {
				paths = append(paths, path)
				seen[path] = true
			}
		}
	}
	for lang := range langs {
		if idx.partial[lang] {
			return paths, true
		}
	}
	return paths, false
}

const maxManifest = 24 << 20

func buildCallIndex(src *Source, done <-chan struct{}) *callIndex {
	store := newFactStore(src)
	if store == "" || src.HeadMode != "commit" || !isObjectID(src.Head) {
		return nil
	}
	cachePath := filepath.Join(string(store), "calls.json")
	var prev callManifest
	if !readAnalysisJSON(cachePath, maxManifest, &prev) || prev.Files == nil || prev.Names == nil {
		prev = callManifest{}
	}
	if prev.Head == src.Head {
		return prev.invert()
	}
	// Refresh path membership from the pinned tree, never the checkout.
	// -l provides sizes before we request any contents from cat-file.
	raw, ok := analysisGit(src.Repo, done, 16<<20, "ls-tree", "-rlz", src.Head)
	if !ok {
		return nil
	}
	m := callManifest{Head: src.Head, Files: map[string]string{}, Names: map[string][]string{}}
	manifests := map[string]bool{}
	for _, adapter := range analyzers.Adapters {
		if r := adapter.Resolver; r != nil && r.Manifest != "" {
			manifests[r.Manifest] = true
		}
	}
	blobs := analysisBlobs(src, done)
	defer blobs.Close()
	blobs.headBlobs = map[string]string{}
	var pending []blobRequest
	queued := map[string]bool{}
	budget := 64 << 20
	deadline := time.Now().Add(12 * time.Second)
	complete := true
	flush := func() bool {
		data := blobs.readMany(pending)
		for i, req := range pending {
			select {
			case <-done:
				return false
			default:
			}
			if data[i] == nil {
				return false
			}
			key := m.Files[req.path]
			lang, _, _ := strings.Cut(key, ":")
			snapshot, ok := analyzers.Adapters[lang].Index(data[i])
			if !ok {
				m.Names[key] = nil
				continue
			}
			m.Names[key] = distinctCallNames(snapshot.Symbols)
		}
		pending = pending[:0]
		return true
	}
	for entry := range bytes.SplitSeq(raw, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		header, file, ok := strings.Cut(string(entry), "\t")
		fields := strings.Fields(header)
		if !ok || len(fields) != 4 {
			return nil
		}
		if fields[1] != "blob" || !strings.HasPrefix(fields[0], "100") {
			continue
		}
		if manifests[path.Base(file)] {
			m.Manifests = append(m.Manifests, file)
		}
		lang, ext := LangOf(file)
		if analyzers.Adapters[lang].Index == nil || KindOf(file, lang, ext) == "gen" {
			continue
		}
		if !utf8.ValidString(file) || !isObjectID(fields[2]) || len(m.Files) >= 30000 {
			return nil
		}
		size, err := strconv.Atoi(fields[3])
		if err != nil || size < 0 {
			return nil
		}
		key := lang + ":" + fields[2]
		m.Files[file] = key
		if queued[key] {
			continue
		}
		queued[key] = true
		if names, ok := prev.Names[key]; ok {
			m.Names[key] = names
			continue
		}
		if size > 2000000 {
			m.Names[key] = nil
			continue
		}
		if size > budget || time.Now().After(deadline) {
			complete = false
			continue
		}
		if f := store.load(lang, fields[2]); f != nil {
			m.Names[key] = distinctCallNames(f.Symbols)
			continue
		}
		budget -= size
		blobs.headBlobs[file] = fields[2]
		pending = append(pending, blobRequest{nil, file})
		if len(pending) == 12 && !flush() {
			return nil
		}
	}
	if !flush() {
		return nil
	}
	select {
	case <-done:
		return nil
	default:
	}
	// Resume bounded builds on a later review. An incomplete manifest is
	// never eligible for a lookup, so the existing Git search stays available.
	if !complete {
		m.Head = ""
	}
	writeAnalysisJSON(cachePath, maxManifest, m)
	if !complete {
		return nil
	}
	return m.invert()
}

func callName(name, scope string) string {
	if scope == "" {
		return name
	}
	return scope + "." + name
}

// Keep exactly the same lookup keys as recordCalls. A bare call inside a
// type can refer to a method on that type or to a free function.
func distinctCallNames(symbols analysis.Symbols) []string {
	names := make([]string, 0, len(symbols.Calls))
	for _, call := range symbols.Calls {
		if len(call.Name) > 128 {
			continue
		}
		if call.Scope == "" || !call.Qualified {
			names = append(names, strings.Clone(call.Name))
		}
		if call.Scope != "" && len(call.Scope) <= 128 && !strings.HasPrefix(call.Scope, "\"") {
			names = append(names, callName(call.Name, strings.ToLower(call.Scope)))
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}
