package firmware

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Build folders use a run and attempt in the artifact name. Each image
// and size report must match the one version manifest at the archive root.
var folderName = regexp.MustCompile("^firmware--?([0-9]+)-([0-9]+)-build-folder-([a-zA-Z0-9_.-]+)$")
var revisionHint = regexp.MustCompile("^[a-f0-9]{7,64}$")

func FolderAttempt(name string, run int64) int64 {
	m := folderName.FindStringSubmatch(name)
	if m == nil || m[1] != strconv.FormatInt(run, 10) {
		return 0
	}
	n, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// FolderRevision records a commit independently identified by the repository.
// Merge parents are ordered as in Git. Sharing a tree does not change the SHA.
type FolderRevision struct {
	SHA        string
	Committed  int64
	Base, Head string
	SameTree   bool
	PR         int64
}

// Some application reports contain a bootloader's memory map. If all
// classified regions name the bootloader, none can establish application
// usage. Keep the separately read ELF sections and symbols.
func (r *Record) checkFolderRegions() {
	if r.Build.Component != "app" || len(r.Regions) == 0 {
		return
	}
	for _, region := range r.Regions {
		if !slices.Contains(strings.Split(strings.ToLower(region.Name), "_"), "bootloader") {
			return
		}
	}
	r.Regions = nil
	r.Coverage = slices.DeleteFunc(r.Coverage, func(k string) bool { return k == "regions" })
	r.Limits = append(r.Limits, "Application size report lists only bootloader memory regions. Application memory usage is unknown.")
}

// MigrateFolder applies the same component check to cached measurements
// even when the Actions archive is no longer available.
func (r *Record) MigrateFolder(o Options) {
	if r.Build.Origin != "build-folder" || r.Build.Adapter != "build-folder/1" {
		return
	}
	r.checkFolderRegions()
	r.Build.Adapter = "build-folder/2"
	r.ID = r.Identity(o)
}

// ReadFolder receives provenance from a confirmed successful workflow attempt.
// A shortened manifest ID needs both an independent commit and a matching
// committer timestamp. Otherwise the image remains historical.
func ReadFolder(ctx context.Context, data []byte, b Build, o Options) ([]Record, error) {
	bad := errors.New("invalid or ambiguous build folder")
	if b.Attempt <= 0 || FolderAttempt(b.Artifact, b.Run) != b.Attempt || len(data) > MaxArchive || b.Repository != o.Repository || o.ArtifactID <= 0 {
		return nil, bad
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) > 128 {
		return nil, bad
	}
	files := map[string]*zip.File{}
	version := ""
	for _, f := range z.File {
		if strings.ContainsAny(f.Name, "/\\") {
			continue
		}
		if files[f.Name] != nil {
			return nil, bad
		}
		files[f.Name] = f
		if strings.HasPrefix(f.Name, "version_") && strings.HasSuffix(f.Name, ".json") {
			if version != "" {
				return nil, bad
			}
			version = f.Name
		}
	}
	left := MaxArchive
	read := func(name string, maxBytes int) ([]byte, error) {
		limit := min(left, maxBytes)
		f := files[name]
		if f == nil || !f.Mode().IsRegular() || f.UncompressedSize64 == 0 || f.UncompressedSize64 > uint64(limit) {
			return nil, bad
		}
		in, err := f.Open()
		if err != nil {
			return nil, bad
		}
		defer in.Close()
		buf, err := io.ReadAll(io.LimitReader(in, int64(limit)+1))
		if err != nil || len(buf) > limit {
			return nil, bad
		}
		left -= len(buf)
		return buf, nil
	}
	raw, err := read(version, 64<<10)
	if err != nil {
		return nil, bad
	}
	var meta struct {
		Target, Version, Commit string
		Variant                 string          `json:"fw_type"`
		Compiler                string          `json:"gcc_version"`
		CommitDate              json.RawMessage `json:"commit_date"`
	}
	if json.Unmarshal(raw, &meta) != nil || meta.Variant == "" || meta.Target == "" || meta.Version == "" || !revisionHint.MatchString(meta.Commit) {
		return nil, bad
	}
	suffix := meta.Target + "_" + meta.Variant + "_" + meta.Version
	if version != "version_"+suffix+".json" || !strings.HasSuffix(b.Artifact, "-build-folder-"+meta.Target+"-"+meta.Variant) {
		return nil, bad
	}
	b.Origin = "build-folder"
	b.Board = meta.Target
	b.Variant = meta.Variant
	b.Config = "build-folder"
	b.Adapter = "build-folder/2"
	b.Toolchain = "GCC " + meta.Compiler
	b.Optimization = "unknown"
	b.Analyzer = ELFAnalyzer
	b.RevisionHint = meta.Commit
	b.Revision = &FolderRevision{}
	if !commit.MatchString(meta.Commit) || meta.Commit != b.Commit {
		expected := b.Commit
		b.Commit = ""
		stamp, err := strconv.ParseInt(strings.Trim(string(meta.CommitDate), "\""), 10, 64)
		if err == nil && stamp > 0 {
			b.Revision.Committed = stamp
		}
		if o.ResolveFolder != nil && b.Revision.Committed > 0 && len(meta.Commit) < 40 {
			v := o.ResolveFolder(meta.Commit)
			if v.Committed == stamp && commit.MatchString(v.SHA) && strings.HasPrefix(v.SHA, meta.Commit) {
				switch {
				case v.SHA == expected && v.Head == "" && v.Base == "":
					b.Commit, b.Revision = v.SHA, &v
				case v.PR > 0 && v.Head != "" && v.Base != "" && v.SHA != v.Head:
					b.Commit, b.Kind, b.PR, b.Revision = v.SHA, "merge", v.PR, &v
				}
			}
		}
		if b.Commit == "" && b.Kind == "head" {
			b.Kind = "commit"
		}
	}
	var records []Record
	digest := Digest(data)
	bootSizes := files["size_bootloader_"+suffix+".json"]
	for _, component := range []string{"app", "bootloader"} {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		key := component + "_" + suffix
		if component == "bootloader" && bootSizes == nil {
			continue
		}
		image, err := read(key+".elf", MaxArchive)
		if err != nil {
			return nil, errors.New("matching component image missing or too large")
		}
		size, err := read("size_"+key+".json", MaxSummary)
		var sizes map[string]map[string]struct{ Used, Total, Free *int64 }
		if err != nil || json.Unmarshal(size, &sizes) != nil || len(sizes[component]) == 0 || len(sizes[component]) > 128 {
			return nil, errors.New("missing or invalid component sizes")
		}
		b.Digest = Digest(image)
		b.Component = component
		r := Record{Summary: Summary{Build: b, Schema: Schema}}
		if component == "app" && bootSizes == nil && files["bootloader_"+suffix+".elf"] != nil {
			r.Limits = append(r.Limits, "Bootloader size report missing. Only the application was imported.")
		}
		if b.Commit == "" {
			r.Limits = append(r.Limits, "Image revision unconfirmed. Excluded from exact source comparisons.")
		} else if b.Kind == "merge" {
			r.Limits = append(r.Limits, "This image was built from the PR merge commit. Excluded from head annotations and exact PR comparisons.")
		}
		r.Limits = append(r.Limits, "Compiler settings incomplete. No separate platform or package report supplied.")
		for name, m := range sizes[component] {
			if m.Used == nil || m.Total == nil || !bytesOK(*m.Used) || !bytesOK(*m.Total) || m.Free != nil && *m.Total-*m.Used != *m.Free {
				return nil, bad
			}
			space := strings.ToLower(name[strings.LastIndex(name, "_")+1:])
			if space != "ram" && space != "flash" {
				r.Limits = append(r.Limits, "Unclassified memory region · "+name)
				continue
			}
			r.Regions = append(r.Regions, Region{Name: name, Space: space, Used: *m.Used, Capacity: m.Total})
		}
		slices.SortFunc(r.Regions, func(a, b Region) int { return strings.Compare(a.Name, b.Name) })
		if len(r.Regions) == len(sizes[component]) {
			r.Coverage = append(r.Coverage, "regions")
		}
		r.checkFolderRegions()
		if err := r.inspectELF(ctx, image); err != nil {
			return nil, err
		}
		if len(r.Symbols) == 0 {
			r.Limits = append(r.Limits, "No symbol table")
		} else {
			r.Limits = append(r.Limits, "Symbol source coverage is partial")
		}
		r, err = finishNative(r, digest, o)
		if err != nil {
			return nil, err
		}
		records = append(records, r)
	}
	return records, nil
}
