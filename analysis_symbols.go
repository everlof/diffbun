package main

import (
	"bytes"
	_ "embed"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"review-lens/internal/analysis"
)

//go:embed assets/symbol-worker.js
var symbolWorker []byte

// The worker receives only one side of one language family. No filesystem
// APIs, build scripts, package downloads or uncommitted reads at query time.
const (
	symbolFileLimit  = 512 << 10
	symbolByteLimit  = 4 << 20
	symbolCountLimit = 200
)

type symbolProject struct {
	C        map[string]*analysis.CDocument `json:"c,omitempty"`
	Entry    string                         `json:"entry"`
	Files    map[string]string              `json:"files"`
	Partial  bool                           `json:"partial"`
	Captured bool                           `json:"captured"`
	Checker  string                         `json:"checker,omitempty"`
}

func symbolInspectors() map[string]string {
	inspectors := map[string]string{}
	for lang, adapter := range analyzers.Adapters {
		if adapter.Inspector != "" {
			inspectors[lang] = adapter.Inspector
		}
	}
	return inspectors
}

func symbolFamily(file string) string {
	if !fs.ValidPath(file) || strings.ContainsAny(file, "\r\n\\") {
		return ""
	}
	lang, ext := LangOf(file)
	family := analyzers.Adapters[lang].Inspector
	if family == "" || KindOf(file, lang, ext) == "gen" {
		return ""
	}
	for dir := range strings.SplitSeq(file, "/") {
		switch dir {
		case "vendor", "node_modules", ".git", ".build", "Pods", ".gradle":
			return ""
		}
	}
	return family
}

func hasSymbols(src *Source, files []*FileDiff) bool {
	return src != nil && src.Repo != nil && src.HeadMode != "patch" && slices.ContainsFunc(files, func(f *FileDiff) bool {
		return !f.Binary && f.Kind != "gen" && symbolFamily(f.Path) != ""
	})
}

func (s *LensServer) serveSymbols(w http.ResponseWriter, r *http.Request, src *Source, files []*FileDiff) {
	h := s.Hub
	w.Header().Set("Cache-Control", "no-store")
	if h.ShareURL != "" || !h.LocalHosts[r.Host] || r.Header.Get("Tailscale-User-Login") != "" || !hasSymbols(src, files) {
		serverError(w, 403, errors.New("symbol lookup requires a local source review"))
		return
	}
	q := r.URL.Query()
	switch q.Get("part") {
	case "worker", "typescript":
		data := symbolWorker
		if q.Get("part") == "typescript" {
			var err error
			data, err = pageAssets.ReadFile("assets/vendor/typescript.js.gz")
			if err != nil {
				serverError(w, 500, errors.New("compiler unavailable"))
				return
			}
			w.Header().Set("Content-Encoding", "gzip")
		}
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write(data)
	case "project":
		project := loadSymbolProject(src, files, q.Get("path"), q.Get("side"), h.done)
		if project == nil {
			serverError(w, 404, errors.New("source unavailable on this side of the review"))
			return
		}
		if r := symbolResolver(src, project.Entry); r != nil {
			project.Checker = r.Name
		}
		writeJSON(w, 200, project)
	case "types":
		entry, _ := symbolEntry(files, q.Get("path"), q.Get("side"))
		resolver := symbolResolver(src, entry)
		if resolver == nil {
			serverError(w, 404, errors.New("no type checker for this review"))
			return
		}
		writeJSON(w, 200, s.checkSymbols(src, entry, q.Get("side"), resolver))
	default:
		serverError(w, 400, errors.New("unknown symbol request"))
	}
}

// An entry must be a reviewed file. Follow renames backwards for the old
// side. For an editor or staging-area snapshot use only captured buffers.
func symbolEntry(files []*FileDiff, file, side string) (string, map[string]*FileDiff) {
	if side != "new" && side != "old" {
		return "", nil
	}
	var entry string
	changed := map[string]*FileDiff{}
	for _, f := range files {
		if f.Binary || f.Kind == "gen" || side == "old" && f.Status == "A" || side == "new" && f.Status == "D" {
			continue
		}
		name := f.Path
		if side == "old" && f.OldPath != "" {
			name = f.OldPath
		}
		changed[name] = f
		if file == f.Path {
			entry = name
		}
	}
	if symbolFamily(entry) != symbolFamily(file) {
		return "", nil
	}
	return entry, changed
}

func loadSymbolProject(src *Source, files []*FileDiff, file, side string, done <-chan struct{}) *symbolProject {
	entry, changed := symbolEntry(files, file, side)
	p := &symbolProject{Entry: entry, Files: make(map[string]string), Captured: side == "new" && src.HeadMode != "commit"}
	family := symbolFamily(p.Entry)
	if family == "" {
		return nil
	}
	sizes := map[string]int{}
	oids := map[string]string{}
	captured := map[string]string{}
	total := 0
	var names []string
	add := func(name string, size int) {
		if symbolFamily(name) != family {
			return
		}
		if size < 0 || size > symbolFileLimit {
			p.Partial = true
			return
		}
		sizes[name] = size
		total += size
		names = append(names, name)
	}
	rev := src.Head
	if side == "old" {
		rev = src.Base
	}
	if p.Captured {
		for name, f := range changed {
			if symbolFamily(name) != family {
				continue
			}
			text, issue := capturedSource(f, symbolFileLimit)
			if issue != "" {
				p.Partial = true
				continue
			}
			captured[name] = *text
			add(name, len(*text))
		}
	} else {
		if !isObjectID(rev) {
			return nil
		}
		raw, ok := analysisGit(src.Repo, done, 16<<20, "ls-tree", "-rlz", rev)
		if !ok {
			return nil
		}
		for row := range bytes.SplitSeq(raw, []byte{0}) {
			header, name, ok := strings.Cut(string(row), "\t")
			fields := strings.Fields(header)
			if !ok || len(fields) != 4 || !strings.HasPrefix(fields[0], "100") || fields[1] != "blob" {
				continue
			}
			if size, err := strconv.Atoi(fields[3]); err == nil {
				add(name, size)
				oids[name] = fields[2]
			}
		}
	}
	if _, ok := sizes[p.Entry]; !ok {
		return nil
	}

	// Start at the requested file. Prefer explicit imports over nearby
	// sources and unrelated edits when the whole project won't fit.
	dir := path.Dir(p.Entry)
	priority := func(name string) int {
		if changed[name] != nil {
			return 0
		}
		if path.Dir(name) == dir {
			return 1
		}
		return 2
	}
	slices.SortFunc(names, func(a, b string) int {
		if d := priority(a) - priority(b); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	prioritizeImports := (family == "js" || family == "c") && (len(names) > symbolCountLimit || total > symbolByteLimit)
	blobs := analysisBlobs(src, done)
	defer blobs.Close()
	store := newFactStore(src)
	if family == "c" {
		p.C = map[string]*analysis.CDocument{}
	}
	budget := symbolByteLimit
	next := []string{p.Entry}
	for len(sizes) > 0 && len(p.Files) < symbolCountLimit {
		select {
		case <-done:
			return nil
		default:
		}
		var batch []blobRequest
		for len(batch) < min(16, symbolCountLimit-len(p.Files)) {
			var name string
			switch {
			case len(next) > 0:
				name, next = next[0], next[1:]
			case len(names) > 0:
				name, names = names[0], names[1:]
			default:
				break
			}
			if name == "" {
				break
			}
			size, ok := sizes[name]
			if !ok {
				continue
			}
			delete(sizes, name)
			if size > budget {
				p.Partial = true
				continue
			}
			budget -= size
			batch = append(batch, blobRequest{&rev, name})
			if name == p.Entry && prioritizeImports {
				break
			}
		}
		if len(batch) == 0 {
			break
		}
		var contents [][]byte
		if !p.Captured {
			contents = blobs.readMany(batch)
		}
		for i, req := range batch {
			var text string
			if p.Captured {
				text = captured[req.path]
			} else if contents[i] != nil {
				text = string(contents[i])
			}
			if text == "" || !utf8.ValidString(text) || strings.IndexByte(text, 0) >= 0 {
				p.Partial = true
				continue
			}
			p.Files[req.path] = text
			if family == "c" {
				doc := cDocument(store, oids[req.path], []byte(text))
				if doc == nil {
					p.Partial = true
				} else {
					p.C[req.path] = doc
					p.Partial = p.Partial || doc.Partial || len(doc.IncludeMacros) != 0
					if prioritizeImports {
						for _, include := range doc.Includes {
							if name := cIncludePath(req.path, include, sizes); name != "" {
								next = append(next, name)
							}
						}
					}
				}
			} else if prioritizeImports {
				next = queueImports(next, sizes, req.path, text)
			}
		}
	}
	if _, ok := p.Files[p.Entry]; !ok {
		return nil
	}
	p.Partial = p.Partial || len(sizes) > 0
	return p
}

func queueImports(queue []string, sizes map[string]int, file, text string) []string {
	for _, match := range relativeModule.FindAllStringSubmatch(text, 256) {
		base := path.Join(path.Dir(file), match[1])
		for _, suffix := range []string{"", ".ts", ".tsx", ".js", ".jsx", ".mts", ".cts", ".mjs", ".cjs", "/index.ts", "/index.tsx", "/index.js", "/index.jsx"} {
			name := strings.TrimSuffix(base, ".js") + suffix
			if _, ok := sizes[name]; ok {
				queue = append(queue, name)
			}
		}
	}
	return queue
}

var relativeModule = regexp.MustCompile(`(?:from\s*|import\s*\(?\s*|require\s*\(\s*)["'](\.{1,2}/[^"'\r\n]+)["']`)

// Include search roots are unknown without build context. Prefer the quoted
// relative path, then an exact repository path, then a unique suffix.
func cIncludePath(file string, include analysis.CInclude, names map[string]int) string {
	if !include.Angle {
		name := path.Join(path.Dir(file), include.Path)
		if _, ok := names[name]; ok {
			return name
		}
	}
	if _, ok := names[include.Path]; ok {
		return include.Path
	}
	var found string
	for name := range names {
		if strings.HasSuffix(name, "/"+include.Path) {
			if found != "" {
				return ""
			}
			found = name
		}
	}
	return found
}
