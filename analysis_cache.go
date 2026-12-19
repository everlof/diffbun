package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"review-lens/internal/analysis"
)

// Background reads must neither fetch missing objects nor outlive the review.
func analysisBlobs(src *Source, done <-chan struct{}) *Blobs {
	b := NewBlobs(src)
	b.localOnly, b.cancel = context.WithCancel(context.Background())
	if done != nil {
		go func() {
			select {
			case <-done:
				b.cancel()
			case <-b.localOnly.Done():
			}
		}()
	}
	return b
}

// LoadFiles avoids a second copy of added files. Only a complete addition
// can stand in for a missing buffer. Never fill gaps from the live checkout.
func capturedSource(f *FileDiff, limit int) (text *string, issue string) {
	if f.Content != nil {
		if len(*f.Content) > limit {
			return nil, "size"
		}
		return f.Content, ""
	}
	if f.Status != "A" || len(f.Hunks) != 1 {
		return nil, "unavailable"
	}
	h := f.Hunks[0]
	if h.OL != 0 || h.NS != 1 || h.NL != len(h.Lines) {
		return nil, "unavailable"
	}
	var b strings.Builder
	for i, line := range h.Lines {
		if line.T != 1 || line.N != i+1 {
			return nil, "unavailable"
		}
		ending := "\n"
		if line.Detail.NoNewline {
			ending = ""
		}
		if b.Len()+len(line.Text)+len(ending) > limit {
			return nil, "size"
		}
		b.WriteString(line.Text)
		b.WriteString(ending)
	}
	return stringPtr(b.String()), ""
}

// Cache only committed facts. The schema directory changes whenever an
// adapter's interpretation changes. Never persist an editor or index buffer.
type factStore string

func newFactStore(src *Source) factStore {
	if src.Repo == nil || src.Repo.Home == "" {
		return ""
	}
	return factStore(filepath.Join(CacheDir(), "analysis", "v13", shortHash(src.Repo.Home)))
}

type blobFacts struct {
	OID, Lang string
	Size      int
	Probe     string
	analysis.Snapshot
}

type factRequest struct {
	lang, oid string
	content   *string
	slot      int
	hit       *blobFacts
}

func (s factStore) path(lang, oid string) string {
	if s == "" || !isObjectID(oid) || strings.Trim(oid, "0") == "" {
		return ""
	}
	return filepath.Join(string(s), lang, oid[:2], oid+".json")
}

func readAnalysisJSON(path string, limit int64, dst any) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	return err == nil && int64(len(data)) <= limit && json.Unmarshal(data, dst) == nil
}

func writeAnalysisJSON(path string, limit int, value any) bool {
	if path == "" {
		return false
	}
	data, err := json.Marshal(value)
	if err != nil || len(data) > limit {
		return false
	}
	dir := filepath.Dir(path)
	if os.MkdirAll(dir, 0700) != nil {
		return false
	}
	f, err := os.CreateTemp(dir, ".analysis-*")
	if err != nil {
		return false
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	return f.Close() == nil && err == nil && os.Rename(f.Name(), path) == nil
}

const maxFactBytes = 2 << 20

func (s factStore) load(lang, oid string) *blobFacts {
	var facts blobFacts
	if !readAnalysisJSON(s.path(lang, oid), maxFactBytes, &facts) || facts.OID != oid || facts.Lang != lang ||
		facts.Size < 0 || facts.Size > 2000000 || facts.Facts == nil {
		return nil
	}
	return &facts
}

// Queue only misses. Two cached sides require no Git process.
func (s factStore) request(lang, oid string, blob blobRequest, content *string, pending *[]blobRequest) factRequest {
	r := factRequest{lang: lang, oid: oid, content: content, hit: s.load(lang, oid)}
	if r.hit == nil && content == nil {
		r.slot = len(*pending)
		*pending = append(*pending, blob)
	}
	return r
}
func (r factRequest) size(data [][]byte) int {
	if r.hit != nil {
		return r.hit.Size
	}
	if r.content != nil {
		return len(*r.content)
	}
	return len(data[r.slot])
}
func (r factRequest) source(data [][]byte) []byte {
	if r.content != nil {
		return []byte(*r.content)
	}
	return data[r.slot]
}
func (r factRequest) resolve(s factStore, data [][]byte) *blobFacts {
	if r.hit != nil {
		return r.hit
	}
	return s.parse(r.lang, r.oid, r.source(data))
}

// Keep ordinary files and cache hits on the calling goroutine. For a cold,
// large pair overlap independent parses, at most two at a time per review.
func (s factStore) resolvePair(old, current factRequest, data [][]byte) (*blobFacts, *blobFacts) {
	if old.hit != nil || current.hit != nil || min(old.size(data), current.size(data)) < 16<<10 {
		return old.resolve(s, data), current.resolve(s, data)
	}
	before := make(chan *blobFacts, 1)
	go func() { before <- old.resolve(s, data) }()
	after := current.resolve(s, data)
	return <-before, after
}

func (s factStore) parse(lang, oid string, data []byte) *blobFacts {
	adapter := analyzers.Adapters[lang]
	if data == nil || adapter.Index == nil {
		return nil
	}
	snapshot, ok := adapter.Index(data)
	if !ok {
		return nil
	}
	f := &blobFacts{OID: oid, Lang: lang, Size: len(data), Snapshot: snapshot}
	if adapter.Probe != nil {
		if p, ok := adapter.Probe(data, nil); ok {
			f.Probe = p.Name
		}
	}
	writeAnalysisJSON(s.path(lang, oid), maxFactBytes, f)
	return f
}
