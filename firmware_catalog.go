package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	fw "review-lens/internal/firmware"
)

// The catalog controls identity only. Scan immediate physical directories,
// never paths from the catalog, and never fetch a listed artifact URL.
func (h *firmwareHistory) loadCatalog(ctx context.Context) error {
	if h.catalog == "" {
		return errors.New("no local catalog")
	}
	raw, err := artifactFile(filepath.Join(h.catalog, "catalog.json"), fw.MaxSummary)
	var catalog fw.Catalog
	if err != nil || json.Unmarshal(raw, &catalog) != nil || !strings.EqualFold(catalog.Repo, h.repo) || len(catalog.Packages) > 4096 {
		return errors.New("invalid or unrelated firmware catalog")
	}
	dir, err := os.Open(h.catalog)
	if err != nil {
		return errors.New("catalog unavailable")
	}
	defer dir.Close()
	entries, err := dir.ReadDir(1025)
	if err != nil || len(entries) > 1024 {
		return errors.New("catalog directory unavailable or too large")
	}
	left := 128 << 20
	imported, failed := 0, 0
	for _, d := range entries {
		if !d.IsDir() || d.Type()&os.ModeSymlink != 0 {
			continue
		}
		if ctx.Err() != nil || left <= 0 || imported+failed >= 32 {
			h.limits = append(h.limits, "Catalog import stopped at the work limit")
			break
		}
		folder := filepath.Join(h.catalog, d.Name())
		read := func(name string, limit int) ([]byte, error) {
			b, err := artifactFile(filepath.Join(folder, name), min(left, limit))
			left -= len(b)
			return b, err
		}
		if _, err := os.Lstat(filepath.Join(folder, "insight.json")); os.IsNotExist(err) {
			continue
		}
		load := func() error {
			insight, err := read("insight.json", fw.MaxSummary)
			if err != nil {
				return err
			}
			image, err := read("app.elf", fw.MaxArchive)
			if err != nil {
				return err
			}
			var pkg, metadata []byte
			if _, err := os.Lstat(filepath.Join(folder, "package.json")); !os.IsNotExist(err) {
				metadata, err = read("package.json", fw.MaxSummary)
				if err != nil {
					return err
				}
				var m struct{ File string }
				if json.Unmarshal(metadata, &m) != nil || !fw.Path(m.File) || filepath.Base(m.File) != m.File || !strings.HasSuffix(m.File, ".zip") {
					return errors.New("invalid package name")
				}
				if _, err := os.Lstat(filepath.Join(folder, m.File)); !os.IsNotExist(err) {
					pkg, err = read(m.File, fw.MaxArchive)
					if err != nil {
						return err
					}
				}
			}
			r, err := fw.ReadInsight(ctx, catalog, insight, image, metadata, pkg, h.options)
			if err != nil {
				return err
			}
			_, err = h.retain(r)
			return err
		}
		if err := load(); err != nil {
			if failed < 4 {
				h.limits = append(h.limits, "Catalog report skipped · "+err.Error())
			}
			failed++
		} else {
			imported++
		}
	}
	h.limits = append(h.limits, fmt.Sprintf("Catalog · %d verified reports · %d skipped", imported, failed))
	return nil
}
