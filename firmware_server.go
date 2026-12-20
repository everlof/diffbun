package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	fw "review-lens/internal/firmware"
)

type firmwareCache struct {
	once     sync.Once
	sides    [2]cSide
	checks   sync.Map
	compiler sync.Mutex
	mu       sync.Mutex
	history  *firmwareHistory
}

func hasFirmware(src *Source, files []*FileDiff) bool {
	if src == nil || src.Repo == nil && src.PR == nil {
		return false
	}
	return os.Getenv("REVIEW_LENS_FIRMWARE") != "" || slices.ContainsFunc(files, func(f *FileDiff) bool {
		return cReviewFile(f) || firmwareScoring(f.Lang) || strings.HasSuffix(f.Path, ".conf") || strings.HasSuffix(f.Path, "compile_commands.json")
	})
}

func (s *LensServer) serveFirmware(w http.ResponseWriter, r *http.Request, src *Source, files []*FileDiff, c *firmwareCache) {
	h := s.Hub
	w.Header().Set("Cache-Control", "no-store")
	if h.ShareURL != "" || !h.LocalHosts[r.Host] || r.Header.Get("Tailscale-User-Login") != "" || !hasFirmware(src, files) {
		serverError(w, 403, errors.New("firmware inspection requires a local review"))
		return
	}
	q := r.URL.Query()
	part := q.Get("part")
	if post := part == "save-baseline" || part == "clear-baseline" || part == "check" || part == "refresh" || part == "import" || part == "catalog" || part == "older" || part == "earlier"; post != (r.Method == "POST") {
		serverError(w, 405, errors.New("wrong method"))
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	go func() {
		select {
		case <-h.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	if part == "source" || part == "check" || part == "excerpt" {
		c.once.Do(func() {
			if src.Repo == nil || src.HeadMode == "patch" {
				return
			}
			for i := range c.sides {
				c.sides[i] = inspectC(ctx, src, files, i == 0)
			}
		})
		if part == "source" {
			writeJSON(w, 200, c.sides)
			return
		}
		if part == "excerpt" {
			side, err := strconv.Atoi(q.Get("side"))
			line, lineErr := strconv.Atoi(q.Get("line"))
			if err == nil && lineErr == nil && side >= 0 && side < len(c.sides) {
				if rows := c.sides[side].excerpt(q.Get("path"), line); len(rows) > 0 {
					writeJSON(w, 200, rows)
					return
				}
			}
			serverError(w, 404, errors.New("source outside the captured snapshot"))
			return
		}
		for _, side := range c.sides {
			for _, in := range side.Units {
				if in.Key != q.Get("key") {
					continue
				}
				job, _ := c.checks.LoadOrStore(in.Key, sync.OnceValue(func() cCheck {
					c.compiler.Lock()
					defer c.compiler.Unlock()
					return checkUnit(ctx, in)
				}))
				writeJSON(w, 200, job.(func() cCheck)())
				return
			}
		}
		serverError(w, 404, errors.New("unknown translation unit"))
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.history == nil || part == "refresh" {
		c.history = newFirmwareHistory(ctx, src, files, h.Jev.Args != nil && h.Jev.Args.NoGH)
	}
	history := c.history
	selected := q.Get("selected")
	switch part {
	case "save-baseline", "clear-baseline":
		current, ok := history.builds[selected]
		if !ok {
			serverError(w, 404, errors.New("unknown build"))
			return
		}
		if err := history.changeBaseline(current, q.Get("expected"), part == "clear-baseline"); err != nil {
			serverError(w, 409, err)
			return
		}
		writeJSON(w, 200, history.report(selected))
	case "older":
		history.discoverPage(ctx)
		writeJSON(w, 200, history.report(selected))
	case "earlier":
		if err := history.earlier(ctx, selected); err != nil {
			serverError(w, 422, err)
			return
		}
		writeJSON(w, 200, history.report(selected))
	case "series":
		result, err := history.series(selected, q.Get("metric"))
		if err != nil {
			serverError(w, 400, err)
			return
		}
		writeJSON(w, 200, result)
	case "catalog":
		if err := history.loadCatalog(ctx); err != nil {
			serverError(w, 422, err)
			return
		}
		writeJSON(w, 200, history.report(selected))
	case "import":
		id, err := strconv.ParseInt(q.Get("id"), 10, 64)
		i := slices.IndexFunc(history.choices, func(x artifactChoice) bool { return x.ID == id })
		if err != nil || i < 0 {
			serverError(w, 404, errors.New("unknown artifact"))
			return
		}
		choice := history.choices[i]
		if record, ok := history.cached(choice); ok {
			writeJSON(w, 200, history.report(record.ID))
			return
		}
		loaded, err := history.importOne(ctx, choice, fw.MaxArchive)
		if err != nil {
			serverError(w, 422, err)
			return
		}
		writeJSON(w, 200, history.report(loaded))
	case "refresh", "history":
		writeJSON(w, 200, history.report(selected))
	case "details":
		current, ok := history.builds[selected]
		if !ok {
			serverError(w, 404, errors.New("unknown build"))
			return
		}
		base, err := history.baseline(current, q.Get("base"))
		if err != nil {
			serverError(w, 400, err)
			return
		}
		d := firmwareDetail{Current: current, Baseline: base}
		d.Comparison = history.compare(current, base)
		writeJSON(w, 200, d)
	default:
		serverError(w, 400, errors.New("unknown firmware request"))
	}
}
