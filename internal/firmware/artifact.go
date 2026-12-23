package firmware

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const Schema = 1
const Reader = "firmware/1.1"
const AutoLimit = 8 << 20
const MaxArchive = 32 << 20
const MaxSummary = 2 << 20

type Target struct{ Repository, Board, Component, Variant, Config string }
type Build struct {
	// A hint alone never establishes a checkout. Keep any independent
	// repository verification separate from the original manifest value.
	Origin, RevisionHint string
	Revision             *FolderRevision `json:",omitempty"`
	Target
	Commit, Kind, Branch, Release, Workflow, Artifact, Digest, Toolchain, Optimization, Analyzer, Adapter string
	Run, Attempt, PR                                                                                      int64
	Time                                                                                                  time.Time
}

// Omitted measured values must never decode as zero usage.
func (r *Region) UnmarshalJSON(data []byte) error {
	var fields struct {
		Name, Space    string
		Used, Capacity *int64
	}
	if json.Unmarshal(data, &fields) != nil || fields.Used == nil {
		return errors.New("missing region usage")
	}
	*r = Region{fields.Name, fields.Space, *fields.Used, fields.Capacity}
	return nil
}

type Region struct {
	Name, Space string
	Used        int64
	Capacity    *int64
}
type Symbol struct {
	Name, Path, Scope, Section, Hash string
	Line                             int
	Bytes                            int64
}

// An explicit zero-sized symbol is meaningful. A missing measurement is not.
func (s *Symbol) UnmarshalJSON(data []byte) error {
	type symbol Symbol
	var fields struct {
		symbol
		Bytes *int64
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(&fields) != nil || fields.Bytes == nil {
		return errors.New("missing or invalid symbol size")
	}
	*s = Symbol(fields.symbol)
	s.Bytes = *fields.Bytes
	return nil
}

type Entry struct {
	Kind, Group, Name, Value, Handler, Path string
	Line                                    int
}
type Frame struct {
	Name, Origin string
	Bytes        *int64
}
type Stack struct {
	Native              bool `json:",omitempty"`
	Depth, Allocation   *int64
	Name, Context       string
	Frames              []Frame
	Unresolved          []string
	Recursive, Complete bool
}

func (s Stack) Estimate() (int64, bool) {
	ok := s.Complete && !s.Recursive && len(s.Unresolved) == 0 && len(s.Frames) > 0
	var total int64
	for _, f := range s.Frames {
		if f.Bytes == nil || f.Origin == "" {
			ok = false
		}
		if f.Bytes != nil {
			total += *f.Bytes
		}
	}
	if s.Depth != nil {
		return *s.Depth, ok
	}
	return total, ok
}

type Issue struct {
	Root           string `json:",omitempty"`
	Tool           string
	ID, Text, Path string
	Line, Severity int
}
type Package struct {
	Digest, Signature string
	Hardware          []string
	Debug             *bool
}
type TestResult struct {
	Path, Function, Name, Result string
	Line                         int
}

type sectionSizes map[string]int64

func (s *sectionSizes) UnmarshalJSON(data []byte) error {
	var values map[string]*int64
	if err := json.Unmarshal(data, &values); err != nil {
		return err
	}
	*s = nil
	if values != nil {
		*s = make(sectionSizes, len(values))
	}
	for k, n := range values {
		if n == nil {
			return errors.New("missing section size")
		}
		(*s)[k] = *n
	}
	return nil
}

type Summary struct {
	Roots        []StackRoot `json:",omitempty"`
	CoverageRoot string      `json:",omitempty"`
	Tests        []TestResult
	Schema       int
	Build        Build
	Regions      []Region
	Sections     sectionSizes
	Symbols      []Symbol
	Entries      []Entry
	Stacks       []Stack
	Issues       []Issue
	Package      *Package
	Coverage     []string
}
type Record struct {
	ELFVersion string `json:",omitempty"`
	Summary
	Graph                                   *CallGraph `json:",omitempty"`
	Execution                               *LCOV      `json:",omitempty"`
	ID, ArchiveDigest, Integrity, Signature string
	ArtifactID                              int64
	Limits                                  []string
}
type Options struct {
	Repository    string
	PublicKey     ed25519.PublicKey
	ArtifactID    int64
	ResolveFolder func(string) FolderRevision `json:"-"`
}

var sha = regexp.MustCompile("^[0-9a-f]{64}$")
var commit = regexp.MustCompile("^([0-9a-f]{40}|[0-9a-f]{64})$")
var slug = regexp.MustCompile("^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$")

func Repo(s string) bool               { return slug.MatchString(s) && Path(s) }
func bytesOK(n int64) bool             { return n >= 0 && n <= 1<<40 }
func (s Summary) Has(name string) bool { return slices.Contains(s.Coverage, name) }
func (s Summary) Validate() error {
	b := s.Build
	if s.Schema != Schema {
		return errors.New("unsupported firmware schema")
	}
	pinned := commit.MatchString(b.Commit)
	if b.Origin == "build-folder" && pinned && b.Commit != b.RevisionHint && (b.Revision == nil || b.Revision.SHA != b.Commit) {
		return errors.New("unconfirmed folder revision")
	}
	if v := b.Revision; v != nil {
		if b.Origin != "build-folder" || v.SHA != "" && (v.SHA != b.Commit || !revisionHint.MatchString(b.RevisionHint) || !strings.HasPrefix(v.SHA, b.RevisionHint) || v.Committed <= 0) {
			return errors.New("invalid folder revision")
		}
		if v.Head != "" || v.Base != "" || v.SameTree {
			if b.Kind != "merge" || v.PR != b.PR || v.SHA == "" || !commit.MatchString(v.Base) || !commit.MatchString(v.Head) || v.Head == v.SHA || v.Base == v.SHA || v.Base == v.Head {
				return errors.New("invalid folder merge parents")
			}
		}
	}
	switch b.Origin {
	case "elf":
		if b.Commit != "" || b.Kind != "commit" || b.Run != 0 || b.Attempt != 0 || b.Analyzer != ELFAnalyzer || b.Adapter != "elf/1" || !sha.MatchString(b.Digest) || b.RevisionHint != b.Digest[:12] {
			return errors.New("invalid local image identity")
		}
	case "":
		if !pinned || b.Run <= 0 || b.Attempt <= 0 || b.RevisionHint != "" {
			return errors.New("invalid build provenance")
		}
	case "catalog", "build-folder":
		if (b.Commit != "" && !pinned) || (b.Origin == "catalog" && (b.Commit != "" || b.Run != 0 || b.Attempt != 0)) || (b.Origin == "build-folder" && (b.Run <= 0 || b.Attempt <= 0)) || !clean(b.RevisionHint) || len(b.RevisionHint) > 64 {
			return errors.New("invalid native provenance")
		}
	default:
		return errors.New("unknown artifact origin")
	}
	if len(b.Branch) > 256 || len(b.Release) > 256 || !Repo(b.Repository) || !sha.MatchString(b.Digest) || b.Time.IsZero() || b.PR < 0 || !slices.Contains([]string{"head", "merge", "main", "release", "commit"}, b.Kind) {
		return errors.New("invalid build provenance")
	}
	if (b.Kind == "head" || b.Kind == "merge") && b.PR == 0 || b.Kind == "release" && b.Release == "" || b.Kind == "main" && b.Branch == "" {
		return errors.New("incomplete build identity")
	}
	for _, v := range []string{b.Board, b.Component, b.Variant, b.Config, b.Toolchain, b.Optimization, b.Workflow, b.Artifact, b.Analyzer, b.Adapter} {
		if !clean(v) || strings.TrimSpace(v) == "" || len(v) > 256 {
			return errors.New("missing or invalid target, workflow or analyzer identity")
		}
	}
	if len(s.Coverage) > 64 || len(s.Regions) > 128 || len(s.Symbols) > 16000 || len(s.Entries) > 4096 || len(s.Stacks) > 256 || len(s.Tests) > 4096 || len(s.Issues) > 2048 {
		return errors.New("firmware evidence exceeds limits")
	}
	names := map[string]bool{}
	unique := func(key string) bool {
		if names[key] {
			return false
		}
		names[key] = true
		return true
	}
	validLoc := func(p string, line int) bool {
		return (p == "" && line == 0 || Path(p) && line >= 0) && line <= 100000000
	}
	for _, r := range s.Regions {
		if !slices.Contains([]string{"flash", "ram"}, r.Space) || r.Name == "" || !unique("r"+r.Name) || !bytesOK(r.Used) || r.Capacity != nil && !bytesOK(*r.Capacity) {
			return errors.New("invalid memory region")
		}
	}
	for k, n := range s.Sections {
		if !bytesOK(n) || !slices.Contains([]string{"code", "rodata", "data", "bss", "retained", "assets", "other"}, k) {
			return errors.New("invalid section total")
		}
	}
	for _, x := range s.Symbols {
		if len(x.Name) > 512 || len(x.Path) > 1024 || len(x.Scope) > 128 || len(x.Section) > 128 || x.Name == "" || !clean(x.Name) || !clean(x.Scope) || !bytesOK(x.Bytes) || !validLoc(x.Path, x.Line) || x.Section == "" || x.Hash != "" && !sha.MatchString(x.Hash) {
			return errors.New("invalid symbol attribution")
		}
	}
	for _, e := range s.Entries {
		if !slices.Contains([]string{"registry", "peripheral", "callback", "interrupt", "command", "protocol", "capability", "thread", "layout", "instruction"}, e.Kind) || e.Group == "" || e.Name == "" || !validLoc(e.Path, e.Line) || !unique("e"+entryKey(e)) {
			return errors.New("invalid or duplicate platform entry")
		}
	}
	if len(s.Roots) > 256 {
		return errors.New("too many firmware roots")
	}
	for _, root := range s.Roots {
		if !slices.Contains([]string{"task", "system", "interrupt"}, root.Context) || !clean(root.Entry) ||
			root.Entry == "" || len(root.Entry) > 512 || !clean(root.Name) || len(root.Name) > 512 ||
			root.Allocation != nil && !bytesOK(*root.Allocation) {
			return errors.New("invalid firmware root")
		}
	}
	for _, st := range s.Stacks {
		if st.Depth != nil && !bytesOK(*st.Depth) || st.Allocation != nil && !bytesOK(*st.Allocation) || st.Name == "" || st.Context == "" || len(st.Frames) > 512 || !unique("s"+stackKey(st)) {
			return errors.New("invalid stack path")
		}
		for _, f := range st.Frames {
			if f.Name == "" || f.Bytes != nil && !bytesOK(*f.Bytes) {
				return errors.New("invalid frame")
			}
		}
	}
	for _, t := range s.Tests {
		if !validLoc(t.Path, t.Line) || t.Line == 0 || !clean(t.Function) || t.Function == "" || len(t.Function) > 512 || !clean(t.Name) || t.Name == "" || !slices.Contains([]string{"passed", "failed", "skipped", "covered", "uncovered"}, t.Result) {
			return errors.New("invalid function test result")
		}
	}
	for _, x := range s.Issues {
		if !validLoc(x.Path, x.Line) || x.ID == "" || !unique("i"+x.ID) || x.Severity < 1 || x.Severity > 5 || x.Text == "" {
			return errors.New("invalid finding")
		}
	}
	if s.Package != nil && (len(s.Package.Hardware) > 256 || !sha.MatchString(s.Package.Digest)) {
		return errors.New("invalid package digest")
	}
	return nil
}

// Decode the supported members directly. Never extract paths or run tools
// found in an archive. The wire digest and the firmware image digest differ.
func Read(ctx context.Context, data []byte, o Options) (Record, error) {
	var r Record
	if len(data) > MaxArchive || len(data) == 0 {
		return r, errors.New("empty or oversized artifact")
	}
	r.ArchiveDigest = Digest(data)
	r.ArtifactID = o.ArtifactID
	raw := data
	var image, pkg, log, coverage []byte
	if bytes.HasPrefix(data, []byte("PK")) {
		z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil || len(z.File) > 32 {
			return r, errors.New("malformed or oversized firmware archive")
		}
		raw = nil
		left := MaxArchive
		for _, f := range z.File {
			if ctx.Err() != nil {
				return r, ctx.Err()
			}
			var dst *[]byte
			limit := left
			switch f.Name {
			case "firmware.json":
				dst = &raw
				limit = min(limit, MaxSummary)
			case "firmware.elf":
				dst = &image
			case "coverage.info":
				dst = &coverage
				limit = min(limit, MaxSummary)
			case "ubsan.log":
				dst = &log
				limit = min(limit, 512<<10)
			case "package.bin":
				dst = &pkg
			default:
				continue
			}
			if *dst != nil || !f.Mode().IsRegular() || f.UncompressedSize64 == 0 || f.UncompressedSize64 > uint64(limit) {
				return r, errors.New("invalid firmware archive member")
			}
			in, err := f.Open()
			if err != nil {
				return r, err
			}
			buf, err := io.ReadAll(io.LimitReader(in, int64(limit)+1))
			in.Close()
			if err != nil || len(buf) > limit {
				return r, errors.New("corrupt firmware archive member")
			}
			left -= len(buf)
			*dst = buf
		}
	}
	if len(raw) == 0 || len(raw) > MaxSummary || !utf8.Valid(raw) {
		return r, errors.New("missing or oversized firmware.json")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&r.Summary) != nil || dec.Decode(new(any)) != io.EOF {
		return r, errors.New("malformed firmware summary")
	}
	if r.Has("elf-stack") || slices.ContainsFunc(r.Issues, func(i Issue) bool { return i.Tool == "ELF stack" || i.Root != "" }) || slices.ContainsFunc(r.Stacks, func(s Stack) bool { return s.Native }) {
		return r, errors.New("reserved ELF evidence")
	}
	if r.Build.Origin != "" {
		return r, errors.New("reserved build origin")
	}
	if err := r.Validate(); err != nil {
		return r, err
	}
	if !strings.EqualFold(o.Repository, r.Build.Repository) {
		return r, errors.New("artifact repository mismatch")
	}
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	if coverage != nil {
		result, err := ReadLCOV(coverage, r.CoverageRoot)
		if err != nil {
			r.Limits = append(r.Limits, err.Error())
		} else {
			r.Execution = result
		}
	}
	r.CoverageRoot = ""
	if log != nil {
		if err := r.importRuntimeLog(log); err != nil {
			return r, err
		}
	}
	if image != nil {
		if Digest(image) != r.Build.Digest {
			return r, errors.New("firmware digest mismatch")
		}
		if err := r.inspectELF(ctx, image); err != nil {
			return r, err
		}
	} else {
		r.Limits = append(r.Limits, "Analyzer evidence only. Image digest declared, image unavailable.")
	}
	if len(r.Regions) == 0 {
		r.Limits = append(r.Limits, "Memory region usage unavailable")
	}
	if len(r.Symbols) == 0 {
		r.Limits = append(r.Limits, "Symbol attribution unavailable")
	} else if !r.Has("debug") {
		r.Limits = append(r.Limits, "Debug source coverage unavailable or partial")
	}
	if !r.Has("stacks") && (!r.Has("elf-stack") || len(r.Stacks) == 0) {
		r.Limits = append(r.Limits, "Stack coverage incomplete")
	}
	if !r.Has("capability") {
		r.Limits = append(r.Limits, "Hardware capabilities unknown")
	}
	if !r.Has("issues") {
		r.Limits = append(r.Limits, "Finding coverage unknown")
	}
	if p := r.Package; p != nil {
		r.Integrity = "Package bytes unavailable"
		r.Signature = "No signature reported"
		if p.Signature != "" {
			r.Signature = "Signature present · unverified"
		}
		if pkg != nil {
			if Digest(pkg) != p.Digest {
				return r, errors.New("package digest mismatch")
			}
			r.Integrity = "Package digest matched"
			if p.Signature != "" && len(o.PublicKey) == ed25519.PublicKeySize {
				sig, err := base64.StdEncoding.DecodeString(p.Signature)
				if err != nil || !ed25519.Verify(o.PublicKey, pkg, sig) {
					return r, errors.New("package signature did not verify")
				}
				r.Signature = "Ed25519 verified with configured public key"
			}
		}
	} else if pkg != nil {
		return r, errors.New("package metadata missing")
	}
	if err := r.Validate(); err != nil {
		return r, err
	}
	r.ID = r.Identity(o)
	return r, nil
}
func entryKey(e Entry) string { return Identity([]string{e.Kind, e.Group, e.Name}) }
func stackKey(s Stack) string { return s.Context + " · " + s.Name }
func (r Record) RunURL() string {
	if r.Build.Run == 0 {
		return ""
	}
	return fmt.Sprintf("https://github.com/%s/actions/runs/%d/attempts/%d", r.Build.Repository, r.Build.Run, r.Build.Attempt)
}

func (r Record) Identity(o Options) string {
	keys := []any{Reader, r.ArchiveDigest, r.Build.Analyzer, r.Build.Adapter, r.Schema, r.ArtifactID, o.PublicKey}
	if r.ELFVersion != "" {
		keys = append(keys, r.ELFVersion)
	}
	if r.Build.Origin == "elf" {
		keys = append(keys, r.Build.Target, r.Build.Artifact, r.Roots)
	}
	if r.Build.Origin == "build-folder" {
		keys = append(keys, r.Build.Component)
		if v := r.Build.Revision; v != nil && v.SHA != "" {
			keys = append(keys, v, r.Build.PR)
		}
	}
	return Identity(keys)
}

// Old image-backed summaries can still be displayed offline. Reanalyze
// them when their source archive becomes available.
func (r Record) NeedsELF() bool {
	return r.ELFVersion != ELFAnalyzer && (r.Build.Origin == "build-folder" && strings.HasPrefix(r.Build.Analyzer, "elf/") || r.Build.Origin == "" && len(r.Sections) > 0 && !slices.Contains(r.Limits, "Analyzer evidence only. Image digest declared, image unavailable."))
}
