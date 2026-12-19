package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"review-lens/internal/analysis"
	fw "review-lens/internal/firmware"
)

type cInput struct {
	fw.Unit
	Headers []string
	Missing []string
	Key     string
	sources map[string]string
}
type cLocation struct {
	Path string
	Line int
	Text string
}
type cNote struct {
	cLocation
	Kind, Explanation string
	Related           []cLocation
}
type cSide struct {
	Revision string
	Units    []cInput
	Notes    []cNote
	Limits   []string
	sources  map[string]string
}

// Excerpts use only text already captured for this revision. A path from
// the viewer never triggers a filesystem read or a request for a Git blob.
func (s cSide) excerpt(name string, line int) []cLocation {
	text, ok := s.sources[name]
	if !ok || line < 1 || line > len(text)+1 {
		return nil
	}
	var result []cLocation
	n := 0
	for row := range strings.SplitSeq(strings.TrimSuffix(text, "\n"), "\n") {
		n++
		if n > line+4 {
			break
		}
		if n >= line-4 {
			row = strings.TrimSuffix(row, "\r")
			if len(row) > 512 {
				row = fmt.Sprintf("%.500s…", row)
			}
			result = append(result, cLocation{name, n, row})
		}
	}
	if n < line {
		return nil
	}
	return result
}

type cSources struct {
	texts map[string]string
	docs  map[string]*analysis.CDocument
	sizes map[string]int
	oids  map[string]string
	store factStore
	blobs *Blobs
	left  int
	rev   string
}

func (p *cSources) read(name string) string {
	if text, ok := p.texts[name]; ok {
		return text
	}
	size, ok := p.sizes[name]
	if !ok || size > p.left || size > symbolFileLimit || len(p.texts) >= symbolCountLimit {
		return ""
	}
	p.left -= size
	buf := p.blobs.Read(&p.rev, name)
	if len(buf) != size || !utf8.Valid(buf) || bytes.IndexByte(buf, 0) >= 0 {
		return ""
	}
	text := string(buf)
	p.texts[name] = text
	return text
}
func (p *cSources) doc(name string) *analysis.CDocument {
	if d, ok := p.docs[name]; ok {
		return d
	}
	text := p.read(name)
	if text == "" {
		return nil
	}
	d := cDocument(p.store, p.oids[name], []byte(text))
	p.docs[name] = d
	return d
}

func (p *cSources) collect(ctx context.Context, u fw.Unit) cInput {
	in := cInput{Unit: u, sources: map[string]string{}}
	queue := append([]string{u.File}, u.Forced...)
	seen := map[string]bool{}
	for len(queue) > 0 && ctx.Err() == nil {
		name := queue[0]
		queue = queue[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		if len(seen) > 128 {
			in.Limits = append(in.Limits, "Header limit reached")
			break
		}
		doc := p.doc(name)
		if doc == nil {
			if text, ok := p.texts[name]; ok && text == "" {
				in.sources[name] = ""
				continue
			}
			in.Missing = append(in.Missing, name)
			continue
		}
		in.sources[name] = p.texts[name]
		if name != u.File {
			in.Headers = append(in.Headers, name)
		}
		space := max(0, 256-len(queue)-len(in.Missing))
		if len(doc.IncludeMacros) > space {
			in.Limits = append(in.Limits, "Include limit reached")
		}
		in.Missing = append(in.Missing, doc.IncludeMacros[:min(space, len(doc.IncludeMacros))]...)
		for _, inc := range doc.Includes {
			if len(queue)+len(in.Missing) >= 256 {
				in.Limits = append(in.Limits, "Include limit reached")
				break
			}
			if h := u.Resolve(name, inc.Path, inc.Angle, p.sizes); h != "" {
				queue = append(queue, h)
			} else {
				in.Missing = append(in.Missing, inc.Path)
			}
		}
	}
	// Include the complete transitive input set without repeatedly hashing
	// a shared header for each translation unit.
	ids := map[string]string{}
	for name := range in.sources {
		ids[name] = p.oids[name]
	}
	in.Key = fw.Identity([]any{u, ids})
	return in
}

// A portable capture fills the gap when the compilation database and
// generated headers are build outputs. Never overlay a tracked file.
func (p *cSources) capture(src *Source, side *cSide) []byte {
	dir := os.Getenv("REVIEW_LENS_FIRMWARE")
	if dir == "" {
		return nil
	}
	file := filepath.Join(dir, p.rev+".context.json")
	if _, err := os.Lstat(file); os.IsNotExist(err) {
		return nil
	}
	var capture struct {
		Repository, Revision string
		Commands             json.RawMessage
		Headers              map[string]string
	}
	data, err := artifactFile(file, 2<<20)
	repo := strings.Join(src.Github, "/")
	if repo == "" {
		repo = "local/" + src.Repo.Name
	}
	if err != nil || !utf8.Valid(data) || json.Unmarshal(data, &capture) != nil || capture.Revision != p.rev || capture.Repository != repo || len(capture.Headers) > 64 {
		side.Limits = append(side.Limits, "Build capture unavailable or mismatched")
		return nil
	}
	size := 0
	for name, text := range capture.Headers {
		_, tracked := p.sizes[name]
		size += len(text)
		if !fw.Path(name) || tracked || len(text) > symbolFileLimit || strings.ContainsRune(text, 0) || size > p.left {
			side.Limits = append(side.Limits, "Generated inputs conflict with the snapshot or exceed its limits")
			return nil
		}
	}
	for name, text := range capture.Headers {
		p.texts[name] = text
		p.sizes[name] = len(text)
		p.oids[name] = "capture-" + fw.Digest([]byte(text))
	}
	p.left -= size
	return capture.Commands
}

func inspectC(ctx context.Context, src *Source, files []*FileDiff, old bool) cSide {
	rev := src.Head
	if old {
		rev = src.Base
	}
	side := cSide{Revision: rev}
	p := cSources{rev: rev, texts: map[string]string{}, docs: map[string]*analysis.CDocument{}, sizes: map[string]int{}, oids: map[string]string{}, left: symbolByteLimit, store: newFactStore(src)}
	p.blobs = analysisBlobs(src, ctx.Done())
	defer p.blobs.Close()
	changed := map[string]*FileDiff{}
	var edited, all, databases []string
	for _, f := range files {
		if old && f.Status == "A" || !old && f.Status == "D" || f.Binary {
			continue
		}
		name := f.Path
		if old && f.OldPath != "" {
			name = f.OldPath
		}
		if cReviewFile(f) || firmwareScoring(f.Lang) || strings.HasSuffix(f.Path, ".conf") {
			edited = append(edited, name)
		}
		changed[name] = f
	}
	if !old && src.HeadMode != "commit" {
		side.Revision = "captured"
		side.Limits = append(side.Limits, "Captured buffers only. No build or artifact is assumed for local edits.")
		for _, name := range edited {
			if t, why := capturedSource(changed[name], symbolFileLimit); why == "" && len(*t) <= p.left && len(p.texts) < symbolCountLimit {
				p.texts[name] = *t
				p.left -= len(*t)
			}
		}
	} else {
		if !isObjectID(rev) {
			side.Limits = []string{"No pinned revision"}
			return side
		}
		raw, ok := analysisGit(src.Repo, ctx.Done(), 16<<20, "ls-tree", "-rlz", rev)
		if !ok {
			side.Limits = []string{"Revision tree unavailable"}
			return side
		}
		for row := range bytes.SplitSeq(raw, []byte{0}) {
			header, name, ok := strings.Cut(string(row), "\t")
			fields := strings.Fields(header)
			if !ok || len(fields) != 4 || !strings.HasPrefix(fields[0], "100") || !fw.Path(name) {
				continue
			}
			size, err := strconv.Atoi(fields[3])
			if err != nil || size < 0 {
				continue
			}
			p.sizes[name] = size
			p.oids[name] = fields[2]
			if path.Base(name) == "compile_commands.json" {
				databases = append(databases, name)
			}
			if symbolFamily(name) == "c" {
				all = append(all, name)
			}
		}
		capture := p.capture(src, &side)
		if len(capture) > 0 {
			databases = append([]string{"Captured commands"}, databases...)
		}
		if len(databases) == 0 {
			side.Limits = append(side.Limits, "No compile_commands.json in this revision. Syntax only.")
		}
		if len(databases) > 4 {
			side.Limits = append(side.Limits, "Only the first four compilation databases were read")
		}
		for _, name := range edited {
			p.read(name)
		}
		for _, db := range databases[:min(4, len(databases))] {
			if ctx.Err() != nil {
				break
			}
			if p.sizes[db] > 2000000 {
				side.Limits = append(side.Limits, db+" exceeds the size limit")
				continue
			}
			data := capture
			if db != "Captured commands" {
				data = p.blobs.Read(&rev, db)
			}
			units, issues := fw.Commands(ctx, data, rev, db, p.sizes)
			for _, issue := range issues {
				side.Limits = append(side.Limits, db+" · "+issue)
			}
			slices.SortStableFunc(units, func(a, b fw.Unit) int { return boolInt(changed[b.File] != nil) - boolInt(changed[a.File] != nil) })
			for _, u := range units {
				if ctx.Err() != nil || len(side.Units) >= 64 {
					side.Limits = append(side.Limits, "Translation unit limit reached")
					break
				}
				side.Units = append(side.Units, p.collect(ctx, u))
			}
		}
	}
	// Include unchanged consumers of configuration and header changes.
	for _, name := range append(edited, all...) {
		if f := changed[name]; f != nil && !cReviewFile(f) {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		if len(p.docs) >= symbolCountLimit || p.left <= 0 {
			side.Limits = append(side.Limits, "Partial source snapshot")
			break
		}
		if p.doc(name) == nil && changed[name] != nil {
			side.Limits = append(side.Limits, "Unavailable source · "+name)
		}
	}
	if ctx.Err() != nil {
		side.Limits = append(side.Limits, "Source analysis stopped at the work limit")
	}
	side.Notes = p.explain(ctx, files, old)
	side.sources = p.texts
	// A header can be interpreted by several different translation units.
	// Prefer a unit that actually consumes a changed file, retaining variants.
	priority := func(u cInput) int {
		if changed[u.File] != nil {
			return 0
		}
		if slices.ContainsFunc(u.Headers, func(name string) bool { return changed[name] != nil }) {
			return 1
		}
		return 2
	}
	slices.SortStableFunc(side.Units, func(a, b cInput) int { return priority(a) - priority(b) })
	if len(side.Notes) >= 200 {
		side.Limits = append(side.Limits, "Showing the first 200 source notes")
	}
	return side
}
func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

var cSignals = []struct {
	kind, detail string
	pattern      interface{ MatchString(string) bool }
}{
	{"Synchronization", "Review which reads and writes are inside the critical section.", cRules[0].pattern},
	{"Buffer length", "Compare the length with both buffers. sizeof(pointer) measures the pointer.", regexp.MustCompile(`\b(?:memcpy|memset|memmove|strncpy|snprintf|sizeof)\b|\[\s*\w+\s*\]`)},
	{"Lifetime", "Check the matching release and every early return.", regexp.MustCompile(`\b(?:malloc|free|calloc|realloc|k_malloc|k_free)\s*\(`)},
	{"Pointer check", "Check which path can still reach a dereference.", regexp.MustCompile(`\bNULL\b|\bif\s*\(\s*!\w+\s*\)`)},
	{"Error handling", "A helper may also check this result. Follow the return and its handler.", regexp.MustCompile(`\b(?:return\s+-|goto\s+|if\s*\(\s*(?:err|rc|ret)\b|assert\s*\(|_Static_assert\s*\()`)},
	{"Error handling", "Follow the check or assertion definition. The selected build can change how it handles a failure.", cRules[2].pattern},
	{"Integer expression", "Check operand conversions and integer division for the selected target.", regexp.MustCompile(`<<|>>|[/%]|\b(?:u?int(?:8|16|32|64)_t|unsigned)\b`)},
}
var configName = regexp.MustCompile(`\bCONFIG_[A-Za-z0-9_]+\b|\b(?:config|menuconfig)\s+([A-Z][A-Z0-9_]*)`)

func (p *cSources) explain(ctx context.Context, files []*FileDiff, old bool) []cNote {
	var notes []cNote
	defs := map[string][]cLocation{}
	objects := map[string]string{}
	refs := map[string][]cLocation{}
	lines := map[string][]string{}
	var names []string
	for name := range p.docs {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		d := p.docs[name]
		if d == nil {
			continue
		}
		lines[name] = strings.Split(p.texts[name], "\n")
		for _, x := range d.Definitions {
			if x.Kind == "macro" && len(defs[x.Name]) < 4 {
				defs[x.Name] = append(defs[x.Name], cLocation{name, x.Line, shortC(x.Text)})
				if len(defs[x.Name]) == 1 && !d.Partial {
					objects[x.Name] = x.Text
				} else {
					delete(objects, x.Name)
				}
			}
		}
	}
	// This is a spelling index. It deliberately keeps alternative definitions.
	word := regexp.MustCompile(`\b[A-Za-z_]\w*\b`)
	for _, name := range names {
		mask := cMask{}
		for i, s := range lines[name] {
			code := mask.code(s)
			for _, id := range word.FindAllString(code, 100) {
				if (defs[id] != nil || strings.HasPrefix(id, "CONFIG_")) && len(refs[id]) < 8 {
					refs[id] = append(refs[id], cLocation{name, i + 1, shortC(s)})
				}
			}
		}
	}
	edits := map[string]map[int]bool{}
	for _, f := range files {
		if !cReviewFile(f) && !firmwareScoring(f.Lang) && !strings.HasSuffix(f.Path, ".conf") {
			continue
		}
		name := f.Path
		if old && f.OldPath != "" {
			name = f.OldPath
		}
		mask := cMask{}
		changed := map[int]bool{}
		edits[name] = changed
		for _, l := range f.Changed() {
			if l.Detail.Whitespace {
				continue
			}
			if old && l.T == 2 {
				changed[l.O] = true
			} else if !old && l.T == 1 {
				changed[l.N] = true
			}
		}
		list := lines[name]
		if !cReviewFile(f) {
			list = strings.Split(p.read(name), "\n")
		}
		for i, line := range list {
			code := mask.code(line)
			if !changed[i+1] {
				continue
			}
			if ctx.Err() != nil || len(notes) >= 200 {
				return notes
			}
			n := cNote{cLocation: cLocation{name, i + 1, shortC(line)}}
			if m := configName.FindStringSubmatch(code); m != nil {
				id := m[0]
				if m[1] != "" {
					id = "CONFIG_" + m[1]
				}
				n.Kind, n.Explanation, n.Related = "Build configuration", id+" · possible consumers", refs[id]
			} else if cReviewFile(f) {
				if id, value, ok := fw.ConstantWith(line, objects); ok && strings.HasPrefix(strings.TrimSpace(code), "#") {
					n.Kind, n.Explanation, n.Related = "Constant", value, slices.Clone(refs[id])
					for _, token := range word.FindAllString(code, 80) {
						if token != id && objects[token] != "" && len(n.Related) < 12 {
							n.Related = append(n.Related, defs[token][0])
						}
					}
				} else {
					for _, r := range cSignals {
						if r.pattern.MatchString(code) {
							n.Kind, n.Explanation = r.kind, r.detail
							break
						}
					}
					seen := map[string]bool{}
					for _, id := range word.FindAllString(code, 80) {
						if defs[id] != nil && !seen[id] && len(n.Related) < 8 {
							seen[id] = true
							if n.Kind == "" {
								n.Kind, n.Explanation = "Macro", id+" · possible definitions"
							}
							n.Related = append(n.Related, defs[id]...)
							if _, value, ok := fw.ConstantWith(objects[id], objects); ok {
								n.Explanation += " " + id + " · " + value
							}
						}
					}
				}
			}
			if n.Kind != "" {
				notes = append(notes, n)
			}
		}
	}
	notes = append(p.platform(ctx, names, lines, edits), notes...)
	return notes[:min(200, len(notes))]
}
func shortC(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 320 {
		return fmt.Sprintf("%.300s…", s)
	}
	return s
}
