package main

import (
	"cmp"
	"slices"

	"review-lens/internal/analysis"
	"review-lens/internal/permissions"
)

func permissionCandidate(f *FileDiff) bool {
	return !f.Binary && f.Kind != "gen" && (permissions.Detect(f.Path) != "" || permissions.Detect(f.OldPath) != "")
}

// Most JSON and YAML files are unrelated. If the head is already captured, a key
// absent there could only have disappeared on a removed line. Never scan
// contents until the post-paint analysis request.
func unrelatedConfig(f *FileDiff, content *string) bool {
	format := permissions.Detect(f.Path)
	if content == nil || f.OldPath != "" && permissions.Detect(f.OldPath) != format {
		return false
	}
	var possible func(string) bool
	switch format {
	case "json":
		possible = permissions.MayContainJSON
	case "template":
		possible = permissions.MayContainTemplate
	case "sql":
		possible = permissions.MayContainSQL
	case "terraform":
		possible = permissions.MayContainTerraform
	default:
		return false
	}
	if possible(*content) {
		return false
	}
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			if l.T == 2 && possible(l.Text) {
				return false
			}
		}
	}
	return true
}

type permissionSnapshot struct {
	Format permissions.Format
	OID    string
	Size   int
	permissions.Snapshot
}

type permissionIssue struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

const permissionFileLimit = 128

func (r *analysisReport) markPermissionIssue(path, reason string) {
	if reason != "partial" {
		r.Skipped++
		r.SkippedPermissions++
	}
	if len(r.IncompletePermissions) < permissionFileLimit {
		r.IncompletePermissions = append(r.IncompletePermissions, permissionIssue{path, reason})
	}
}

type permissionInput struct {
	permissionSnapshot
	cachePath string
	content   *string
	index     int
	cached    bool
}

// A missing side of an addition or deletion is different from a failed read.
// Policy facts may include unchanged context, so they stay in local reviews.
func (s factStore) permissionInput(blob blobRequest, oid string, content *string, requests *[]blobRequest) permissionInput {
	format := permissions.Detect(blob.path)
	if format == "" {
		return permissionInput{cached: true}
	}
	path := s.path("permissions-v6-"+string(format), oid)
	var hit permissionSnapshot
	if readAnalysisJSON(path, maxFactBytes, &hit) && hit.Format == format && hit.OID == oid && hit.Size >= 0 && hit.Size <= permissions.MaxBytes && hit.Rules != nil {
		return permissionInput{permissionSnapshot: hit, cached: true}
	}
	r := permissionInput{permissionSnapshot: permissionSnapshot{Format: format, OID: oid}, cachePath: path, content: content}
	if content == nil {
		r.index = len(*requests)
		*requests = append(*requests, blob)
	}
	return r
}

// Return the reason a snapshot could not be compared, or "" on success.
func (r *permissionInput) read(data [][]byte, remaining *int) string {
	if r.cached {
		*remaining -= r.Size
		if *remaining < 0 {
			return "limit"
		}
		return ""
	}
	var raw []byte
	if r.content != nil {
		if len(*r.content) > permissions.MaxBytes {
			return "size"
		}
		raw = []byte(*r.content)
	} else {
		raw = data[r.index]
		if raw == nil {
			return "unavailable"
		}
	}
	r.Size = len(raw)
	*remaining -= r.Size
	if r.Size > permissions.MaxBytes {
		return "size"
	}
	if *remaining < 0 {
		return "limit"
	}
	snapshot, ok := r.Format.Read(raw)
	if !ok {
		return "syntax"
	}
	r.Snapshot = snapshot
	if snapshot.Platform != "" {
		writeAnalysisJSON(r.cachePath, maxFactBytes, r.permissionSnapshot)
	}
	return ""
}

func analyzePermissions(src *Source, files []*FileDiff, order []int, store factStore, blobs *Blobs, report *analysisReport) {
	remaining, budget := 8<<20, permissionFileLimit
	var high, other []locatedFinding
	for _, i := range order {
		f := files[i]
		if !permissionCandidate(f) {
			continue
		}
		if blobs.localOnly.Err() != nil {
			return
		}
		content, issue := capturedSource(f, permissions.MaxBytes)
		if unrelatedConfig(f, content) {
			continue
		}
		if budget <= 0 || remaining <= 0 {
			report.markPermissionIssue(f.Path, "limit")
			continue
		}
		budget--
		var requests []blobRequest
		a, b := permissionInput{cached: true}, permissionInput{cached: true}
		if f.Status != "A" {
			a = store.permissionInput(blobRequest{&src.Base, cmp.Or(f.OldPath, f.Path)}, f.OldOID, nil, &requests)
		}
		if f.Status != "D" && permissions.Detect(f.Path) != "" {
			var oid string
			if src.HeadMode == "commit" {
				// Cache committed facts only from the original blob, not diff text.
				oid = f.NewOID
				content = f.Content
			} else if issue != "" {
				report.markPermissionIssue(f.Path, issue)
				continue
			}
			b = store.permissionInput(blobRequest{nil, f.Path}, oid, content, &requests)
		}
		data := blobs.readMany(requests)
		if reason := a.read(data, &remaining); reason != "" {
			report.markPermissionIssue(f.Path, reason)
			continue
		}
		if reason := b.read(data, &remaining); reason != "" {
			report.markPermissionIssue(f.Path, reason)
			continue
		}
		if a.Platform == "" && b.Platform == "" {
			continue
		}
		report.Checked++
		report.PermissionFiles++
		if len(a.Unknown)+len(b.Unknown) > 0 {
			report.markPermissionIssue(f.Path, "partial")
		}
		doc := permissions.Document{Path: f.Path, Before: a.Snapshot, After: b.Snapshot}
		report.documents = append(report.documents, doc)
		if doc.Simulatable() {
			report.Access = true
		}
		changes := permissions.Compare(a.Snapshot, b.Snapshot)
		if len(changes) == 0 {
			continue
		}
		// Index changed lines once, even for a manifest with many declarations.
		var old, newLines []int
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				switch l.T {
				case 1:
					newLines = append(newLines, l.N)
				case 2:
					old = append(old, l.O)
				}
			}
		}
		for _, change := range changes {
			target := &other
			if change.High {
				target = &high
			}
			if len(*target) >= maxFindings {
				report.Truncated = true
				continue
			}
			before, after := change.Before, change.After
			finding := analysis.Finding{Kind: "Permissions", Confidence: analysis.Direct, Before: cmp.Or(before.Value, "No declaration"), After: cmp.Or(after.Value, "No declaration"),
				OldLine: permissionAnchor(old, before.Line), Line: permissionAnchor(newLines, after.Line), Removed: after.Line == 0 || len(newLines) == 0 && len(old) > 0}
			*target = append(*target, locatedFinding{Path: f.Path, Finding: finding, Permission: &change, file: i})
		}
	}
	if len(high)+len(other) > maxFindings {
		report.Truncated = true
		other = other[:maxFindings-len(high)]
	}
	report.Findings = append(report.Findings, high...)
	report.Findings = append(report.Findings, other...)
}

// A multiline declaration may start outside the hunk (e.g. deleting a
// condition). Link to the closest edit on the appropriate side.
func permissionAnchor(lines []int, line int) int {
	if len(lines) == 0 {
		return line
	}
	i, _ := slices.BinarySearch(lines, line)
	if i == len(lines) || i > 0 && line-lines[i-1] < lines[i]-line {
		return lines[i-1]
	}
	return lines[i]
}
