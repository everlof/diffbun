package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type attributionCache map[string]map[int]int

func attributionCachePath(s *Source) string {
	var key strings.Builder
	key.WriteString("v1\x00")
	key.WriteString(s.Repo.Home)
	key.WriteByte(0)
	key.WriteString(s.Base)
	key.WriteByte(0)
	key.WriteString(s.Head)
	for _, commit := range s.Commits {
		key.WriteByte(0)
		key.WriteString(commit.SHA)
	}
	sum := sha256.Sum256([]byte(key.String()))
	return filepath.Join(CacheDir(), "attribution", hex.EncodeToString(sum[:])+".json")
}

func readAttributionCache(s *Source) attributionCache {
	cache := attributionCache{}
	path := attributionCachePath(s)
	f, err := os.Open(path)
	if err != nil {
		return cache
	}
	defer f.Close()
	// Ignore an oversized or damaged cache and compute attribution from Git.
	raw, err := io.ReadAll(io.LimitReader(f, (32<<20)+1))
	if err != nil || len(raw) > 32<<20 || json.Unmarshal(raw, &cache) != nil || cache == nil {
		return attributionCache{}
	}
	return cache
}

func writeAttributionCache(s *Source, cache attributionCache) {
	path := attributionCachePath(s)
	if os.MkdirAll(filepath.Dir(path), 0700) != nil {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".attribution-*")
	if err != nil {
		return
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	err = json.NewEncoder(f).Encode(cache)
	closeErr := f.Close()
	if err == nil && closeErr == nil {
		_ = os.Rename(tmp, path)
	}
}
