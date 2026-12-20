package firmware

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// CatalogPackage intentionally omits remote URLs and build recipes.
type CatalogPackage struct {
	ID, Target, Variant, Version, Kind, Ref, Commit string
	Date                                            int64
}
type Catalog struct {
	Repo     string
	Packages []CatalogPackage
}
type binaryInsight struct {
	Analyzer int
	ELF      struct {
		SHA256 string
		Size   int
	}
	Toolchains []string
	FloatABI   string
	Summary    struct{ FlashUsed, FlashFree, RAMUsed, RAMFree, CodeBytes, KeptUsed *int64 }
	Units      []string
	Symbols    []struct {
		Name, Section, FrameFrom     string
		Size, Frame                  *int64
		Unit, Next                   *int
		NextTail, Recursive, Partial bool
		Indirect                     int
		NextVia                      string
	}
	Stack struct {
		Tasks []struct {
			Name               string
			Size, Depth        *int64
			Entry              *int
			Partial, Recursive bool
		}
		MainStack *struct {
			Size, Depth *int64
			Deepest     *int
			Partial     bool
		}
	}
	Registries []struct {
		Section string
		Entries []struct {
			Symbol, Label, Detail string
			Refs                  []string
			Unit                  *int
		}
	}
	Checks []struct {
		ID, Status, Title, Detail string
		Items                     []string
	}
	Hardware struct {
		Vectors []struct {
			Slot          int
			Name, Handler string
		}
		Peripherals []struct {
			Name, Description string
			Functions         []int
		}
		SoftDeviceCalls []struct {
			Number  int
			Name    string
			Callers []int
		}
	}
	Protocol *struct {
		Maps []struct {
			ID      int
			Name    string
			Entries []struct {
				ID   int
				Name string
			}
		}
		Capabilities []struct {
			ID             int
			Name, Evidence string
		}
		Problems []string
	}
	Init *struct {
		HWVersion *int
		IsDebug   *bool
		Hash      *struct{ Matches *bool }
	}
}

func ReadInsight(ctx context.Context, catalog Catalog, raw, image, metadata, pkg []byte, o Options) (Record, error) {
	var envelope struct {
		CatalogPackage
		ELFSize int
		Insight binaryInsight
	}
	var r Record
	bad := errors.New("invalid or unmatched catalog report")
	if len(raw) > MaxSummary || len(image) > MaxArchive || len(metadata) > MaxSummary || len(pkg) > MaxArchive || !strings.EqualFold(catalog.Repo, o.Repository) || json.Unmarshal(raw, &envelope) != nil {
		return r, bad
	}
	var p CatalogPackage
	for _, item := range catalog.Packages {
		if item.ID != envelope.ID {
			continue
		}
		if p.ID != "" || item.ID == "" || item.Target != envelope.Target || item.Variant != envelope.Variant || item.Date != envelope.Date || item.Version != envelope.Version {
			return r, bad
		}
		p = item
	}
	x := &envelope.Insight
	if p.ID == "" || p.Date <= 0 || p.Date > 253402300799999 || x.Analyzer < 2 || x.Analyzer > 3 || len(image) == 0 || len(image) != envelope.ELFSize || len(image) != x.ELF.Size || Digest(image) != x.ELF.SHA256 {
		return r, errors.New("unmatched catalog entry, analyzer version or ELF digest")
	}
	b := Build{Target: Target{o.Repository, p.Target, "app", p.Variant, "catalog/" + x.FloatABI}, Origin: "catalog", Workflow: "Local catalog", Artifact: p.ID, Time: time.UnixMilli(p.Date).UTC(),
		Analyzer: fmt.Sprintf("binary-insight/%d", x.Analyzer), Adapter: "catalog/2", Toolchain: strings.Join(x.Toolchains, ", "), Optimization: "unknown", Digest: x.ELF.SHA256, Kind: "commit", RevisionHint: p.Commit}
	if len(b.Toolchain) > 256 {
		b.Toolchain = "multiple · " + Identity(x.Toolchains)
	}
	if b.Toolchain == "" {
		b.Toolchain = "unknown"
	}
	switch p.Kind {
	case "release":
		b.Kind = "release"
		b.Release = p.Ref
	case "main":
		b.Kind = "main"
		b.Branch = p.Ref
	default:
		b.Branch = p.Ref
	}
	// A catalog entry does not carry the run or checkout attestation.
	r.Summary = Summary{Schema: Schema, Build: b, Sections: map[string]int64{}}
	r.Limits = []string{"Catalog evidence only. Exact checkout and workflow attempt unavailable."}
	if err := x.populate(ctx, &r); err != nil {
		return r, err
	}
	// Keep the verified producer report usable for images outside our ELF
	// subset. Populate only missing paths and platform entries.
	if len(image) >= 4 && string(image[:4]) == "\x7fELF" {
		extra := r
		if err := extra.inspectImage(ctx, image, true); err == nil && extra.Graph != nil {
			r = extra
		} else {
			r.Limits = append(r.Limits, "Native call graph unavailable for this image")
		}
	}
	if len(metadata) > 0 {
		var m struct {
			CatalogPackage
			FileSHA256 string
			Analysis   *struct{ PackageSHA256, Integrity, Signature string }
		}
		if json.Unmarshal(metadata, &m) != nil || m.ID != p.ID || m.Target != p.Target || m.Variant != p.Variant || m.Version != p.Version || m.Date != p.Date {
			return r, bad
		}
		if a := m.Analysis; a != nil {
			if a.PackageSHA256 != m.FileSHA256 || !sha.MatchString(m.FileSHA256) || len(pkg) > 0 && Digest(pkg) != m.FileSHA256 {
				return r, errors.New("catalog package digest mismatch")
			}
			r.Package = &Package{Digest: m.FileSHA256}
			if x.Init != nil {
				r.Package.Debug = x.Init.IsDebug
				if x.Init.HWVersion != nil {
					r.Package.Hardware = []string{strconv.Itoa(*x.Init.HWVersion)}
				}
			}
			r.Integrity = "Reported integrity · " + a.Integrity
			if len(pkg) > 0 {
				r.Integrity += " · package digest matched"
			} else {
				r.Integrity += " · package bytes unavailable"
			}
			r.Signature = "Reported signature · " + a.Signature + " · not independently verified"
		}
	}
	if ctx.Err() != nil {
		return r, ctx.Err()
	}
	return finishNative(r, Identity([]any{p, Digest(raw), b.Digest, Digest(metadata), Digest(pkg)}), o)
}

func finishNative(r Record, digest string, o Options) (Record, error) {
	if err := r.Validate(); err != nil {
		return Record{}, err
	}
	r.ArchiveDigest = digest
	r.ArtifactID = o.ArtifactID
	r.ID = r.Identity(o)
	if b, err := json.Marshal(r); err != nil || len(b) > 6<<20 {
		return Record{}, errors.New("normalized firmware record too large")
	}
	return r, nil
}

// Earlier catalog summaries could claim complete capability coverage from
// a protocol map alone. They cannot distinguish omitted and empty arrays.
// Keep their measurements but require fresh evidence for unmatched entries.
func (r *Record) MigrateCatalog(o Options) {
	if r.Build.Origin != "catalog" || r.Build.Adapter != "catalog/1" {
		return
	}
	r.Coverage = slices.DeleteFunc(r.Coverage, func(k string) bool {
		return k == "protocol" || k == "capability" || k == "registry"
	})
	r.Limits = append(r.Limits, "Older catalog summary. Reimport to compare unmatched registry, protocol and capability entries.")
	r.Build.Adapter = "catalog/2"
	r.ID = r.Identity(o)
}

func (x *binaryInsight) populate(ctx context.Context, r *Record) error {
	bad := errors.New("invalid binary analysis evidence")
	s := x.Summary
	if s.FlashUsed == nil || s.RAMUsed == nil || len(x.Symbols) > 16000 || len(x.Stack.Tasks) > 255 || len(x.Registries) > 4096 {
		return bad
	}
	region := func(space string, used, free *int64) Region {
		m := Region{Name: space, Space: space, Used: *used}
		if free != nil {
			total := *used + *free
			m.Capacity = &total
		}
		return m
	}
	r.Regions = []Region{region("flash", s.FlashUsed, s.FlashFree), region("ram", s.RAMUsed, s.RAMFree)}
	if s.CodeBytes != nil {
		r.Sections["code"] = *s.CodeBytes
	}
	if s.KeptUsed != nil {
		r.Sections["retained"] = *s.KeptUsed
	}
	r.Coverage = []string{"regions"}
	unit := func(i *int) string {
		if i != nil && *i >= 0 && *i < len(x.Units) {
			p := x.Units[*i]
			if len(p) <= 1024 && Path(p) && !strings.HasPrefix(p, "No debug info") {
				return p
			}
		}
		return ""
	}
	for _, v := range x.Symbols {
		if v.Size == nil || len(v.Name) > 512 {
			return bad
		}
		r.Symbols = append(r.Symbols, Symbol{Name: v.Name, Path: unit(v.Unit), Scope: "unit", Section: v.Section, Bytes: *v.Size})
	}
	if len(x.Symbols) > 0 {
		r.Coverage = append(r.Coverage, "symbols")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	// Use the producer's depth. Tail calls and interrupt overhead make simple
	// frame addition misleading. Preserve the reported path independently.
	steps := 8192
	path := func(st Stack, i *int, partial bool) {
		seen := map[int]bool{}
		for i != nil {
			if *i < 0 || *i >= len(x.Symbols) || len(st.Frames) >= 512 || steps == 0 {
				st.Unresolved = append(st.Unresolved, "incomplete path")
				break
			}
			if seen[*i] {
				st.Recursive = true
				break
			}
			steps--
			seen[*i] = true
			v := x.Symbols[*i]
			st.Recursive = st.Recursive || v.Recursive
			partial = partial || v.Partial || v.Indirect > 0
			origin := v.FrameFrom
			if origin != "" && v.NextTail {
				origin += " · tail call"
			}
			if origin != "" && v.NextVia != "" && len(v.NextVia) <= 128 {
				origin += " · " + v.NextVia
			}
			st.Frames = append(st.Frames, Frame{Name: v.Name, Bytes: v.Frame, Origin: origin})
			i = v.Next
		}
		st.Complete = st.Depth != nil && !partial && len(st.Frames) > 0 && !st.Recursive && len(st.Unresolved) == 0
		r.Stacks = append(r.Stacks, st)
	}
	for _, t := range x.Stack.Tasks {
		path(Stack{Context: "task", Name: t.Name, Allocation: t.Size, Depth: t.Depth, Recursive: t.Recursive}, t.Entry, t.Partial)
	}
	if m := x.Stack.MainStack; m != nil {
		path(Stack{Context: "system", Name: "main", Depth: m.Depth, Allocation: m.Size}, m.Deepest, m.Partial)
	}
	counts := map[string]int{}
	entry := func(kind, group, name, val, handler, p string) {
		if len(r.Entries) > 4096 {
			return
		}
		k := Identity([]string{kind, group, name})
		counts[k]++
		if counts[k] > 1 {
			name += fmt.Sprintf(" [%d]", counts[k])
		}
		r.Entries = append(r.Entries, Entry{Kind: kind, Group: group, Name: name, Value: val, Handler: handler, Path: p})
	}
	completeRegistries := x.Registries != nil
	for _, reg := range x.Registries {
		completeRegistries = completeRegistries && reg.Entries != nil
		for _, e := range reg.Entries {
			name := e.Symbol
			if name == "" {
				name = e.Label
			}
			entry("registry", reg.Section, name, strings.TrimSpace(e.Label+" "+e.Detail), strings.Join(e.Refs, ", "), unit(e.Unit))
		}
	}
	refsLeft := 8192
	refs := func(indices []int) string {
		names := []string{}
		for _, i := range indices {
			if refsLeft == 0 || len(names) >= 64 {
				names = append(names, "…")
				break
			}
			if i >= 0 && i < len(x.Symbols) {
				names = append(names, x.Symbols[i].Name)
				refsLeft--
			}
		}
		slices.Sort(names)
		return strings.Join(names, ", ")
	}
	for _, v := range x.Hardware.Vectors {
		entry("interrupt", "vectors", strconv.Itoa(v.Slot), v.Name, v.Handler, "")
	}
	for _, p := range x.Hardware.Peripherals {
		entry("peripheral", "references", p.Name, p.Description, refs(p.Functions), "")
	}
	for _, c := range x.Hardware.SoftDeviceCalls {
		entry("command", "system calls", strconv.Itoa(c.Number), c.Name, refs(c.Callers), "")
	}
	if x.Protocol != nil {
		completeMaps := x.Protocol.Maps != nil
		for _, m := range x.Protocol.Maps {
			completeMaps = completeMaps && m.Entries != nil
			group := strconv.Itoa(m.ID)
			entry("protocol", "maps", group, m.Name, "", "")
			for _, e := range m.Entries {
				entry("protocol", "map "+group, strconv.Itoa(e.ID), e.Name, "", "")
			}
		}
		for _, c := range x.Protocol.Capabilities {
			entry("capability", "declared", strconv.Itoa(c.ID), c.Name, c.Evidence, "")
		}
		if len(x.Protocol.Problems) == 0 {
			if completeMaps {
				r.Coverage = append(r.Coverage, "protocol")
			}
			if x.Protocol.Capabilities != nil {
				r.Coverage = append(r.Coverage, "capability")
			}
		} else {
			r.Limits = append(r.Limits, "Incomplete protocol analysis")
		}
	} else {
		r.Limits = append(r.Limits, "Protocol analysis unavailable")
	}
	for _, c := range x.Checks {
		severity := map[string]int{"warning": 2, "critical": 4}[c.Status]
		if severity != 0 {
			r.Issues = append(r.Issues, Issue{ID: c.ID, Text: strings.TrimSpace(c.Title + " · " + c.Detail + " " + strings.Join(c.Items, ", ")), Severity: severity})
		}
	}
	if !r.Has("capability") {
		r.Limits = append(r.Limits, "Hardware capabilities unknown")
	}
	if x.Checks != nil {
		r.Coverage = append(r.Coverage, "issues")
	}
	if x.Hardware.Vectors != nil {
		r.Coverage = append(r.Coverage, "interrupt")
	}
	if x.Hardware.Peripherals != nil {
		r.Coverage = append(r.Coverage, "peripheral")
	}
	if x.Hardware.SoftDeviceCalls != nil {
		r.Coverage = append(r.Coverage, "command")
	}
	if completeRegistries {
		r.Coverage = append(r.Coverage, "registry")
	}
	if len(r.Stacks) > 0 {
		r.Coverage = append(r.Coverage, "stacks")
	}
	return nil
}
