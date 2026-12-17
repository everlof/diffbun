package main

import (
	"maps"
	"slices"

	"review-lens/internal/analysis"
)

type behaviorUpdate struct {
	Path string `json:"path"`
	analysis.Evolution
}
type behaviorHistory struct {
	Updates []behaviorUpdate `json:"updates"`
	Checked int              `json:"checked"`
	Skipped int              `json:"skipped"`
	Quiet   int              `json:"quiet"`
	Partial bool             `json:"partial"`
}

// Missing from the full diff means reverted. Missing from the incremental
// diff means unchanged since the checkpoint. Resolve by immutable blob ID.
func behaviorSince(main *JevChat, src *Source, files []*FileDiff, done <-chan struct{}) behaviorHistory {
	type revisions struct{ full, since *FileDiff }
	paths := map[string]revisions{}
	for i, list := range [][]*FileDiff{main.Files, files} {
		for _, f := range list {
			if f.Binary || f.Kind == "gen" || analyzers.Adapters[f.Lang].Index == nil {
				continue
			}
			pair := paths[f.Path]
			if i == 0 {
				pair.full = f
			} else {
				pair.since = f
			}
			paths[f.Path] = pair
		}
	}
	var history behaviorHistory
	blobs := analysisBlobs(src, done)
	defer blobs.Close()
	store := newFactStore(src)
	budget := 24 << 20
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		if blobs.localOnly.Err() != nil || budget <= 0 || history.Checked+history.Skipped >= 200 || len(history.Updates) >= 256 {
			history.Partial = true
			break
		}
		pair := paths[p]
		file := pair.since
		if file == nil {
			file = pair.full
		}
		invalid := func(f *FileDiff) bool {
			return f != nil && (f.Status == "A" || f.Status == "D" || f.OldPath != "" && f.OldPath != f.Path || f.Lang != file.Lang)
		}
		if invalid(pair.full) || invalid(pair.since) {
			history.Skipped++
			continue
		}
		var requests []blobRequest
		head := store.request(file.Lang, file.NewOID, blobRequest{nil, p}, file.Content, &requests)
		base, saved := head, head
		if pair.full != nil {
			base = store.request(file.Lang, pair.full.OldOID, blobRequest{&main.Source.Base, p}, nil, &requests)
		}
		if pair.since != nil {
			saved = store.request(file.Lang, pair.since.OldOID, blobRequest{&src.Base, p}, nil, &requests)
		}
		data := blobs.readMany(requests)
		budget -= head.size(data) + base.size(data) + saved.size(data)
		if budget < 0 {
			history.Partial = true
			break
		}
		h := head.resolve(store, data)
		a, z := h, h
		if pair.full != nil {
			a = base.resolve(store, data)
		}
		if pair.since != nil {
			z = saved.resolve(store, data)
		}
		if a == nil || h == nil || z == nil {
			history.Skipped++
			continue
		}
		history.Checked++
		updates := analyzers.Evolution(a.Snapshot, z.Snapshot, h.Snapshot, file.Kind == "test")
		if pair.since != nil && !slices.ContainsFunc(updates, func(u analysis.Evolution) bool { return u.State != "Unchanged" }) {
			history.Quiet++
		}
		for _, u := range updates {
			if len(history.Updates) >= 256 {
				history.Partial = true
				break
			}
			history.Updates = append(history.Updates, behaviorUpdate{p, u})
		}
	}
	return history
}
