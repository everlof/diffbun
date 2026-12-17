package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"review-lens/internal/permissions"
)

// Checks follow the local repository through future reviews. Saving a
// request is explicit. Plain simulations never write request parameters.
type protectedRequest struct {
	Scope    string              `json:"scope"`
	Platform string              `json:"platform"`
	Query    permissions.Request `json:"query"`
	Expected string              `json:"expected"`
}
type protectionResult struct {
	ID       string                 `json:"id"`
	Scope    string                 `json:"scope"`
	Platform string                 `json:"platform"`
	Identity string                 `json:"identity"`
	Action   string                 `json:"action"`
	Resource string                 `json:"resource"`
	Context  map[string]string      `json:"context,omitempty"`
	Expected string                 `json:"expected"`
	Actual   string                 `json:"actual"`
	Status   string                 `json:"status"`
	Evidence []permissions.Evidence `json:"evidence,omitempty"`
}

const maxChecks = 64

var protectionWrites sync.Mutex

func protectionsHome(src *Source) string {
	if src == nil || src.Repo == nil || src.Repo.Home == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(src.Repo.Home))
	return "protected-" + hex.EncodeToString(sum[:16])
}
func hasProtections(src *Source) bool {
	home := protectionsHome(src)
	if home == "" {
		return false
	}
	// Read at most one directory entry. Removing the last check must
	// also hide Analysis on subsequent reviews with no other candidates.
	dir, err := os.Open(reviewHome(home))
	if err != nil {
		return !os.IsNotExist(err)
	}
	defer dir.Close()
	names, _ := dir.Readdirnames(1)
	return len(names) != 0
}
func (p protectedRequest) id() string {
	// Protecting the opposite outcome deliberately replaces this same request.
	p.Expected = ""
	data, _ := json.Marshal(p)
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:16])
}
func validProtectionID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 32 && err == nil
}

func loadProtections(home string) ([]protectedRequest, error) {
	if home == "" {
		return nil, errors.New("no local repository")
	}
	folder := reviewHome(home)
	entries, err := os.ReadDir(folder)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var checks []protectedRequest
	for _, entry := range entries {
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !validProtectionID(id) {
			continue
		}
		var p protectedRequest
		if len(checks) >= maxChecks || !entry.Type().IsRegular() || !readAnalysisJSON(filepath.Join(folder, entry.Name()), 128<<10, &p) ||
			p.id() != id || !p.Query.Valid() || !slices.Contains([]string{"Allowed", "Assigned", "Denied", "No grant"}, p.Expected) {
			return nil, errors.New("invalid saved access check")
		}
		checks = append(checks, p)
	}
	return checks, nil
}

func updateProtections(home, remove string, add *protectedRequest) ([]protectedRequest, error) {
	protectionWrites.Lock()
	defer protectionWrites.Unlock()
	checks, err := loadProtections(home)
	if err != nil {
		return nil, err
	}
	if remove != "" {
		if !validProtectionID(remove) {
			return nil, errors.New("invalid check")
		}
		if err := os.Remove(filepath.Join(reviewHome(home), remove+".json")); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	} else if add != nil {
		if len(checks) >= maxChecks && !slices.ContainsFunc(checks, func(p protectedRequest) bool { return p.id() == add.id() }) {
			return nil, errors.New("limit reached")
		}
		if err := saveReviewFile(home, add.id()+".json", add); err != nil {
			return nil, err
		}
	} else {
		return checks, nil
	}
	return loadProtections(home)
}

func (s *LensServer) protectedResults(w http.ResponseWriter, src *Source, cache *analysisCache, remove string, add *protectedRequest) {
	checks, err := updateProtections(protectionsHome(src), remove, add)
	if err != nil {
		serverError(w, 409, errors.New("could not update the local checks. Check the saved files and the 64-check limit"))
		return
	}
	results := make([]protectionResult, 0, len(checks))
	// One immutable head per server. Reuse models for every request in a
	// scope, including across tabs. Never read an editor after the capture.
	missing := map[string]bool{}
	for _, p := range checks {
		if _, ok := cache.protected.Load(p.Scope); !ok {
			missing[p.Scope] = true
		}
	}
	if len(missing) > 0 {
		docs := protectionDocuments(src, cache.report.documents, missing, s.Hub.done)
		for _, scope := range permissions.CurrentScopes(docs) {
			cache.protected.LoadOrStore(scope.Label, &scope)
		}
	}
	for _, p := range checks {
		decision := permissions.Decision{Result: "Unknown"}
		if value, ok := cache.protected.Load(p.Scope); ok {
			scope := value.(*permissions.Scope)
			if p.Platform == scope.Platform {
				decision = scope.Evaluate(p.Query).After
			}
		}
		status := "Changed"
		if decision.Result == "Unknown" {
			status = "Needs review"
		} else if decision.Result == p.Expected {
			status = "Passed"
		}
		results = append(results, protectionResult{
			ID: p.id(), Scope: p.Scope, Platform: p.Platform,
			Identity: p.Query.Identity, Action: p.Query.Action, Resource: p.Query.Resource, Context: p.Query.Context,
			Expected: p.Expected, Actual: decision.Result, Status: status, Evidence: decision.Evidence,
		})
	}
	writeJSON(w, 200, results)
}

// Find only protected documents, including policies absent from this diff.
// Missing, oversized, malformed or unpinned sources yield Unknown. A single
// bounded tree walk also covers unchanged Kubernetes role/binding siblings.
func protectionDocuments(src *Source, captured []permissions.Document, wanted map[string]bool, done <-chan struct{}) []permissions.Document {
	var docs []permissions.Document
	for _, d := range captured {
		if !d.RBAC() && wanted[d.Path] {
			delete(wanted, d.Path)
			if d.After.Platform != "" {
				docs = append(docs, permissions.Document{Path: d.Path, After: d.After})
			}
		}
	}
	if len(wanted) == 0 || src.HeadMode != "commit" || !isObjectID(src.Head) {
		return docs
	}
	raw, ok := analysisGit(src.Repo, done, 12<<20, "ls-tree", "-rlz", src.Head)
	if !ok {
		return docs
	}
	store := newFactStore(src)
	blobs := analysisBlobs(src, done)
	defer blobs.Close()
	var requests []blobRequest
	var inputs []permissionInput
	var paths, keys []string
	incomplete := map[string]bool{}
	sizeLeft := 8 << 20
	for row := range bytes.SplitSeq(raw, []byte{0}) {
		header, file, ok := strings.Cut(string(row), "\t")
		if !ok {
			continue
		}
		key := file
		if !wanted[file] {
			key = path.Dir(file) + "/"
			if !wanted[key] || permissions.Detect(file) != "json" && permissions.Detect(file) != "template" {
				continue
			}
		}
		fields := strings.Fields(header)
		if len(fields) != 4 || !strings.HasPrefix(fields[0], "100") || !isObjectID(fields[2]) {
			incomplete[key] = true
			continue
		}
		size, err := strconv.Atoi(fields[3])
		if err != nil || size < 0 || size > permissions.MaxBytes || size > sizeLeft || len(paths) >= 128 {
			incomplete[key] = true
			continue
		}
		sizeLeft -= size
		inputs = append(inputs, store.permissionInput(blobRequest{nil, file}, fields[2], nil, &requests))
		paths = append(paths, file)
		keys = append(keys, key)
	}
	data := blobs.readMany(requests)
	budget := 8 << 20
	for i := range inputs {
		if inputs[i].read(data, &budget) != "" {
			incomplete[keys[i]] = true
		}
	}
	for i, in := range inputs {
		if incomplete[keys[i]] {
			continue
		}
		d := permissions.Document{Path: paths[i], After: in.Snapshot}
		if d.RBAC() == strings.HasSuffix(keys[i], "/") {
			docs = append(docs, d)
		}
	}
	return docs
}
