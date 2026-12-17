package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"review-lens/internal/permissions"
)

type accessReport struct {
	Scopes  []permissions.Scope      `json:"scopes"`
	Updates []permissions.RiskUpdate `json:"updates,omitempty"`
	Partial bool                     `json:"partial,omitempty"`
}

// Only reached through the local, token-checked analysis route. Keep the
// request in the body. Only an explicit protection persists the chosen input.
func (s *LensServer) serveAccess(w http.ResponseWriter, r *http.Request, src *Source, cache *analysisCache) {
	var request struct {
		Scope   *int                `json:"scope"`
		Protect string              `json:"protect"`
		Forget  string              `json:"forget"`
		Checks  bool                `json:"checks"`
		Query   permissions.Request `json:"query"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16384))
	dec.DisallowUnknownFields()
	if dec.Decode(&request) != nil || dec.Decode(new(any)) != io.EOF || request.Scope != nil && !request.Query.Valid() {
		serverError(w, 400, errors.New("expected a literal identity, operation, resource and optional context"))
		return
	}
	if request.Checks || request.Forget != "" {
		if request.Scope != nil || request.Protect != "" || request.Forget != "" && !validProtectionID(request.Forget) {
			serverError(w, 400, errors.New("invalid check request"))
			return
		}
		s.protectedResults(w, src, cache, request.Forget, nil)
		return
	}
	if request.Protect != "" && (request.Scope == nil || request.Protect != "before" && request.Protect != "after") {
		serverError(w, 400, errors.New("choose which result to protect"))
		return
	}
	cache.accessOnce.Do(func() {
		docs := cache.report.documents
		result := accessReport{Partial: len(cache.report.IncompletePermissions) > 0}
		if cache.report.Since != "" {
			// Use one baseline for both revisions, including completely reverted
			// files and risks that have not been edited since the saved point.
			main := s.Hub.Jev
			base := analysisReport{}
			order := make([]int, len(main.Files))
			for i := range order {
				order[i] = i
			}
			blobs := analysisBlobs(main.Source, s.Hub.done)
			defer blobs.Close()
			analyzePermissions(main.Source, main.Files, order, newFactStore(main.Source), blobs, &base)
			if len(base.IncompletePermissions) > 0 || result.Partial {
				result.Partial = true
			} else {
				result.Updates = permissions.RiskUpdates(base.documents, docs)
			}
		}
		if slices.ContainsFunc(docs, func(d permissions.Document) bool { return d.RBAC() }) {
			docs = relatedRBAC(src, docs, s.Hub.done)
		}
		result.Scopes = permissions.BuildScopes(docs)
		cache.access = result
	})
	if request.Scope == nil {
		writeJSON(w, 200, cache.access)
		return
	}
	i := *request.Scope
	if i < 0 || i >= len(cache.access.Scopes) {
		serverError(w, 400, errors.New("unknown permission scope"))
		return
	}
	scope := &cache.access.Scopes[i]
	if !slices.Contains(scope.Identities, request.Query.Identity) {
		serverError(w, 400, errors.New("unknown identity"))
		return
	}
	answer := scope.Evaluate(request.Query)
	if request.Protect != "" {
		expected := answer.After.Result
		if request.Protect == "before" {
			expected = answer.Before.Result
		}
		if expected == "Unknown" {
			serverError(w, 400, errors.New("unknown outcomes cannot be protected"))
			return
		}
		s.protectedResults(w, src, cache, "", &protectedRequest{scope.Label, scope.Platform, request.Query, expected})
		return
	}
	writeJSON(w, 200, answer)
}

// Resolve unchanged bindings and roles only within the changed manifest's
// directory. Join by immutable blob ID, never by reading a checkout. Any
// uninspected sibling makes the scope incomplete rather than implying denial.
func relatedRBAC(src *Source, docs []permissions.Document, done <-chan struct{}) []permissions.Document {
	docs = slices.Clone(docs)
	dirs, changed := map[string]bool{}, map[string]bool{}
	for _, d := range docs {
		if d.RBAC() {
			dirs[path.Dir(d.Path)] = true
		}
		changed[d.Path] = true
	}
	partial := func(dir string) {
		for i, d := range docs {
			if d.RBAC() && (dir == "" || path.Dir(d.Path) == dir) {
				docs[i].Incomplete = true
			}
		}
	}
	if src.HeadMode != "commit" || !isObjectID(src.Base) || !isObjectID(src.Head) {
		partial("")
		return docs
	}
	type blob struct {
		oid  string
		size int
	}
	tree := func(rev string) map[string]blob {
		out, ok := analysisGit(src.Repo, done, 12<<20, "ls-tree", "-rlz", rev)
		if !ok {
			return nil
		}
		files := map[string]blob{}
		for row := range bytes.SplitSeq(out, []byte{0}) {
			if len(row) == 0 {
				continue
			}
			header, name, ok := strings.Cut(string(row), "\t")
			if !ok {
				return nil
			}
			if !dirs[path.Dir(name)] || changed[name] {
				continue
			}
			ext := path.Ext(name)
			if ext != ".yaml" && ext != ".yml" && ext != ".json" {
				continue
			}
			parts := strings.Fields(header)
			if len(parts) != 4 || !strings.HasPrefix(parts[0], "100") || !isObjectID(parts[2]) {
				partial(path.Dir(name))
				continue
			}
			size, err := strconv.Atoi(parts[3])
			if err != nil || size < 0 {
				return nil
			}
			files[name] = blob{parts[2], size}
		}
		return files
	}
	before, after := tree(src.Base), tree(src.Head)
	if before == nil || after == nil {
		partial("")
		return docs
	}
	for name, old := range before {
		if old != after[name] {
			partial(path.Dir(name))
		}
	}
	blobs := analysisBlobs(src, done)
	defer blobs.Close()
	store := newFactStore(src)
	var requests []blobRequest
	var inputs []permissionInput
	var paths []string
	remaining := 4 << 20
	for _, name := range slices.Sorted(maps.Keys(after)) {
		file := after[name]
		if file != before[name] || file.size > permissions.MaxBytes || file.size > remaining || len(paths) >= 96 {
			partial(path.Dir(name))
			continue
		}
		remaining -= file.size
		paths = append(paths, name)
		inputs = append(inputs, store.permissionInput(blobRequest{nil, name}, file.oid, nil, &requests))
	}
	data := blobs.readMany(requests)
	budget := 4 << 20
	for i, in := range inputs {
		if in.read(data, &budget) != "" {
			partial(path.Dir(paths[i]))
			continue
		}
		d := permissions.Document{Path: paths[i], Before: in.Snapshot, After: in.Snapshot, Related: true}
		if d.RBAC() {
			docs = append(docs, d)
		}
	}
	return docs
}
