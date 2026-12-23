package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strings"
)

type SummaryRow struct {
	Path   string  `json:"path"`
	Before *string `json:"before,omitempty"`
	After  *string `json:"after,omitempty"`
}
type FormattedPreview struct {
	Kind  string  `json:"kind"`
	Title string  `json:"title"`
	Old   *string `json:"old,omitempty"`
	New   *string `json:"new,omitempty"`
	// A binary file's versions, in base64, for the page to show as hex.
	Bytes map[string]string `json:"bytes,omitempty"`
	Rows  []SummaryRow      `json:"rows,omitempty"`
	Note  string            `json:"note,omitempty"`
	// Why a version isn't what its name says, as MessagePack that doesn't decode: only its bytes show.
	Invalid   string `json:"invalid,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// The largest version the page shows as hex.
const hexLimit = 512000

var formattedTitles = map[string]string{"markdown": "Markdown", "json": "JSON changes", "lock": "Dependency changes", "msgpack": "MessagePack changes", "bytes": "Bytes"}

func formattedKind(f *FileDiff) string {
	switch f.Ext {
	case "msgpack", "mpk":
		return "msgpack"
	}
	// A binary file has no text to format, as a JSON file in UTF-16: one without a picture to show is shown as its
	// bytes.
	if f.Binary {
		if previewMIME(f.Ext) == "" {
			return "bytes"
		}
		return ""
	}
	switch filepath.Base(f.Path) {
	case "package-lock.json", "npm-shrinkwrap.json", "yarn.lock", "pnpm-lock.yaml", "Cargo.lock", "poetry.lock", "uv.lock", "Package.resolved", "composer.lock":
		return "lock"
	}
	switch f.Ext {
	case "md", "markdown":
		return "markdown"
	case "json":
		return "json"
	}
	return ""
}
func previewIssue(f *FileDiff, side, why string) {
	if f.PreviewIssues == nil {
		f.PreviewIssues = map[string]string{}
	}
	f.PreviewIssues[side] = why
}
func loadFormattedPreview(f *FileDiff, old, current []byte, budget *int) {
	kind := formattedKind(f)
	if kind == "" {
		return
	}
	p := &FormattedPreview{Kind: kind, Title: formattedTitles[kind]}
	f.Formatted = p
	binary := kind == "msgpack" || kind == "bytes"
	limit, limitText := 300000, "the 300 KB formatting limit"
	if binary {
		limit, limitText = hexLimit, "the 512 KB limit for showing bytes"
	}
	if *budget <= 0 {
		p.Note = "Preview unavailable: the report's preview budget is exhausted."
		return
	}
	for side, data := range map[string][]byte{"old": old, "new": current} {
		if side == "old" && f.Status == "A" || side == "new" && f.Status == "D" {
			continue
		}
		if data == nil {
			p.Note = "Preview unavailable: " + f.PreviewIssues[side]
			if f.PreviewIssues[side] == "" {
				p.Note = "Preview unavailable: a source version could not be loaded."
			}
			return
		}
		if len(data) > limit {
			p.Note = "Preview unavailable: source exceeds " + limitText + "."
			return
		}
	}
	size := len(old) + len(current)
	if binary {
		size = base64.StdEncoding.EncodedLen(len(old)) + base64.StdEncoding.EncodedLen(len(current))
	}
	if size > *budget {
		p.Note = "Preview unavailable: the report's preview budget is exhausted."
		return
	}
	*budget -= size
	if binary {
		p.Bytes = map[string]string{}
		for side, data := range map[string][]byte{"old": old, "new": current} {
			if data != nil {
				p.Bytes[side] = base64.StdEncoding.EncodeToString(data)
			}
		}
		if kind == "msgpack" {
			msgpackChanges(p, old, current)
		}
		return
	}
	if kind == "markdown" {
		if old != nil {
			p.Old = stringPtr(string(old))
		}
		if current != nil {
			p.New = stringPtr(string(current))
		}
		return
	}
	if kind == "lock" {
		a, err := lockPackages(f.Path, old)
		if err != nil {
			p.Note = "Before: " + err.Error()
			return
		}
		b, err := lockPackages(f.Path, current)
		if err != nil {
			p.Note = "After: " + err.Error()
			return
		}
		for _, name := range unionKeys(a, b) {
			av, aok := a[name]
			bv, bok := b[name]
			if av == bv && aok == bok {
				continue
			}
			row := SummaryRow{Path: name}
			if aok {
				row.Before = &av
			}
			if bok {
				row.After = &bv
			}
			p.Rows = append(p.Rows, row)
		}
		if len(p.Rows) > 1000 {
			p.Rows = p.Rows[:1000]
			p.Truncated = true
		}
		return
	}
	a, err := parseJSON(old)
	if err != nil {
		p.Note = "Before: invalid JSON; inspect the source diff."
		return
	}
	b, err := parseJSON(current)
	if err != nil {
		p.Note = "After: invalid JSON; inspect the source diff."
		return
	}
	valueChanges(p, "", a, old != nil, b, current != nil, 0, jsonValue, func(v, _ any) string { return jsonValue(v) })
}

func msgpackChanges(p *FormattedPreview, old, current []byte) {
	a, err := decodeMsgpack(old)
	if err != nil {
		p.Invalid = "Before: not MessagePack: " + err.Error() + "."
		return
	}
	b, err := decodeMsgpack(current)
	if err != nil {
		p.Invalid = "After: not MessagePack: " + err.Error() + "."
		return
	}
	valueChanges(p, "", a, old != nil, b, current != nil, 0, func(v any) string { return mpText(v, false) }, mpShow)
}
func parseJSON(data []byte) (any, error) {
	if data == nil {
		return nil, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")))) // a byte order mark isn't JSON
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("expected one JSON value")
	}
	return value, nil
}
func unionKeys[A, B any](a map[string]A, b map[string]B) []string {
	keys := map[string]bool{}
	for k := range a {
		keys[k] = true
	}
	for k := range b {
		keys[k] = true
	}
	result := make([]string, 0, len(keys))
	for k := range keys {
		result = append(result, k)
	}
	sort.Strings(result)
	return result
}
func jsonValue(value any) string { data, _ := compactJSON(value); return string(data) }

// The rows for what changed between two values, by the path to each: text says whether two values are the same, and
// show what a row says of one, beside the other version's.
func valueChanges(p *FormattedPreview, path string, a any, aok bool, b any, bok bool, depth int, text func(any) string, show func(v, other any) string) {
	if len(p.Rows) >= 1000 {
		p.Truncated = true
		return
	}
	if aok == bok && text(a) == text(b) {
		return
	}
	am, amok := a.(map[string]any)
	bm, bmok := b.(map[string]any)
	if depth < 64 && (amok || !aok) && (bmok || !bok) && (len(am) > 0 || len(bm) > 0) {
		for _, key := range unionKeys(am, bm) {
			av, ao := am[key]
			bv, bo := bm[key]
			part := strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
			valueChanges(p, path+"/"+part, av, ao, bv, bo, depth+1, text, show)
		}
		return
	}
	aa, aaok := a.([]any)
	ba, baok := b.([]any)
	if depth < 64 && (aaok || !aok) && (baok || !bok) && (len(aa) > 0 || len(ba) > 0) {
		for i := 0; i < max(len(aa), len(ba)); i++ {
			var av, bv any
			ao, bo := i < len(aa), i < len(ba)
			if ao {
				av = aa[i]
			}
			if bo {
				bv = ba[i]
			}
			valueChanges(p, fmt.Sprintf("%s/%d", path, i), av, ao, bv, bo, depth+1, text, show)
		}
		return
	}
	row := SummaryRow{Path: path}
	if path == "" {
		row.Path = "$"
	}
	if aok {
		row.Before = stringPtr(show(a, b))
	}
	if bok {
		row.After = stringPtr(show(b, a))
	}
	p.Rows = append(p.Rows, row)
}
