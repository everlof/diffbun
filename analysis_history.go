package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// A user opening a finding can request two independent, bounded reads of
// committed objects. Don't let a partial clone start fetching missing blobs.
func analysisGit(repo *Repo, done <-chan struct{}, limit int64, args ...string) ([]byte, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	go func() {
		select {
		case <-done:
			cancel()
		case <-ctx.Done():
		}
	}()
	argv := repo.command(args)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(out, limit+1))
	if int64(len(data)) > limit || err != nil {
		cancel()
	}
	if cmd.Wait() != nil || ctx.Err() != nil {
		return nil, false
	}
	return data, true
}

type recentChange struct {
	SHA     string `json:"sha"`
	Date    string `json:"date"`
	Subject string `json:"subject"`
}
type historyEdit struct {
	recentChange
	paths []string
}
type historyWindow struct {
	edits     []historyEdit
	frequency map[string]int
	eligible  int
	touched   map[string]bool
}

type companion struct {
	Path     string `json:"path"`
	Together int    `json:"together"`
}
type fileHistory struct {
	Window     int            `json:"window"`
	Edits      int            `json:"edits"`
	Eligible   int            `json:"eligible"`
	Recent     []recentChange `json:"recent"`
	Companions []companion    `json:"companions"`
}

// One first-parent walk from the base, never the branch under review. -z keeps
// paths containing spaces, tabs or newlines intact. An empty field marks each
// header, followed by three fixed fields and then its changed paths.
func loadHistoryWindow(src *Source, files []*FileDiff, done <-chan struct{}) *historyWindow {
	if !isObjectID(src.Base) {
		return nil
	}
	raw, ok := analysisGit(src.Repo, done, 12<<20, "log", "--first-parent", "--diff-merges=first-parent", "--no-renames", "--no-ext-diff", "--no-textconv", "-n300", "--format=%x00%H%x00%cs%x00%s", "-z", "--name-only", src.Base, "--")
	if !ok {
		return nil
	}
	w := &historyWindow{frequency: map[string]int{}, touched: map[string]bool{}}
	for _, f := range files {
		w.touched[f.Path], w.touched[f.OldPath] = true, true
	}
	fields := bytes.Split(bytes.TrimSuffix(raw, []byte{0}), []byte{0})
	for len(fields) >= 4 {
		if len(fields[0]) != 0 || !isObjectID(string(fields[1])) {
			return nil
		}
		change := historyEdit{recentChange: recentChange{string(fields[1]), string(fields[2]), chatTruncate(decodeBytes(fields[3]), 160)}}
		fields = fields[4:]
		for len(fields) > 0 && len(fields[0]) != 0 {
			path := string(fields[0])
			if len(change.paths) == 0 {
				path = strings.TrimPrefix(path, "\n")
			}
			change.paths = append(change.paths, path)
			fields = fields[1:]
		}
		if len(change.paths) > 0 && len(change.paths) <= 60 {
			w.eligible++
			for _, p := range change.paths {
				w.frequency[p]++
			}
		}
		w.edits = append(w.edits, change)
	}
	return w
}

func (w *historyWindow) forPath(path string) fileHistory {
	out := fileHistory{Window: len(w.edits)}
	counts := map[string]int{}
	for _, edit := range w.edits {
		found := false
		for _, p := range edit.paths {
			if p == path {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		out.Edits++
		if len(out.Recent) < 3 {
			out.Recent = append(out.Recent, edit.recentChange)
		}
		if len(edit.paths) > 60 {
			continue
		}
		out.Eligible++
		for _, p := range edit.paths {
			if !w.touched[p] && p != path {
				counts[p]++
			}
		}
	}
	// Require at least 5 edits, 80% co-occurrence and twice the usual rate.
	// A ubiquitous lockfile should not earn a hint on every review.
	if out.Eligible >= 5 {
		for p, n := range counts {
			if n*5 >= out.Eligible*4 && n*w.eligible >= 2*w.frequency[p]*out.Eligible {
				out.Companions = append(out.Companions, companion{p, n})
			}
		}
	}
	sort.Slice(out.Companions, func(i, j int) bool {
		a, b := out.Companions[i], out.Companions[j]
		if a.Together != b.Together {
			return a.Together > b.Together
		}
		return a.Path < b.Path
	})
	out.Companions = out.Companions[:min(3, len(out.Companions))]
	return out
}
