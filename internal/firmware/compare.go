package firmware

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type Budget struct {
	Target
	Metric        string
	Maximum       *int64
	GrowthPercent *float64
}
type Delta struct {
	Kind, Name, Before, After, Path string
	Line                            int
	Removed, Regression             bool
}
type SymbolChange struct {
	Name, Path, Scope, Section string
	Line                       int
	Before, After              *int64
	Change                     int64
}
type Comparison struct {
	Findings             []Finding `json:",omitempty"`
	Increases, Decreases []SymbolChange
	Baseline, Label      string
	Changes              []Delta
	DigestChanges        []Delta `json:",omitempty"`
	Limits               []string
}

func (r Record) Compatible(b Record) bool {
	if r.Graph != nil && b.Graph != nil && (r.Graph.ISA != b.Graph.ISA || r.ELFVersion != b.ELFVersion) {
		return false
	}
	return r.Build.Target == b.Build.Target && r.Build.Adapter == b.Build.Adapter && r.Build.Analyzer == b.Build.Analyzer && r.Schema == b.Schema
}
func (r Record) Metrics() map[string]int64 { return r.MetricsFor(nil) }

// MetricsFor translates only paths known from this exact Git comparison.
// Do this while constructing the map so path swaps remain simultaneous.
func (r Record) MetricsFor(renames map[string]string) map[string]int64 {
	out := map[string]int64{}
	// A native size report can contain regions we cannot classify. A
	// subtotal would look like a real reduction in trends and budgets.
	totals := r.Build.Origin != "build-folder" || r.Has("regions")
	for _, region := range r.Regions {
		if totals {
			out[region.Space] += region.Used
		}
		out["region/"+region.Name] = region.Used
	}
	for k, n := range r.Sections {
		out["section/"+k] = n
	}
	for _, st := range r.Stacks {
		n, _ := st.Estimate()
		if st.Depth != nil || slices.ContainsFunc(st.Frames, func(f Frame) bool { return f.Bytes != nil }) {
			out["stack/"+stackKey(st)] = n
		}
	}
	duplicates := map[string]bool{}
	for _, x := range r.Symbols {
		p := x.Path
		if name := renames[p]; name != "" {
			p = name
		}
		if p != "" {
			out["file/"+p] += x.Bytes
		}
		if !x.comparable() {
			continue
		}
		key := "symbol/" + p + "/" + x.Scope + "/" + x.Name
		if _, ok := out[key]; ok {
			duplicates[key] = true
		}
		out[key] = x.Bytes
	}
	for key := range duplicates {
		delete(out, key)
	}
	return out
}

type item struct {
	kind, name, value, path string
	line                    int
	symbol                  *Symbol
}

var clone = regexp.MustCompile(`\.(?:isra|constprop|part|llvm|cold|clone)(?:\.|$)`)

// Digits writes a number as the page does: 1,024.
func Digits(n int64) string {
	if n < 0 {
		return "−" + Digits(-n)
	}
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func (s Symbol) comparable() bool {
	return s.Scope != "" && (s.Path != "" || s.Scope == "global") && !clone.MatchString(s.Name)
}

// Preserve the path as well as the depth. The same total can hide a new
// callback, a recursive edge, or a switch from measured to unknown frames.
func stackDescription(s Stack) string {
	n, complete := s.Estimate()
	total := "unknown"
	if s.Depth != nil || slices.ContainsFunc(s.Frames, func(f Frame) bool { return f.Bytes != nil }) {
		total = Digits(n) + " B"
	}
	if s.Allocation != nil {
		total += " / " + Digits(*s.Allocation) + " B allocated"
	}
	if complete && s.Native {
		total += " · static estimate"
	} else if complete {
		total += " · reported complete"
	} else {
		total += " · partial"
	}
	if s.Recursive {
		total += " · recursive"
	}
	if len(s.Unresolved) > 0 {
		total += " · unresolved " + strings.Join(s.Unresolved, ", ")
	}
	var frames []string
	for _, f := range s.Frames {
		size := "unknown"
		if f.Bytes != nil {
			size = Digits(*f.Bytes) + " B"
		}
		frames = append(frames, f.Name+" ("+size+" · "+cmp.Or(f.Origin, "unknown origin")+")")
	}
	if len(frames) > 0 {
		total += " · " + strings.Join(frames, " → ")
	}
	return total
}

func inventory(r Record, renames map[string]string) (map[string]item, map[string]bool) {
	m := map[string]item{}
	ambiguous := map[string]bool{}
	add := func(key string, x item) {
		if _, ok := m[key]; ok {
			ambiguous[key] = true
		}
		m[key] = x
	}
	for i := range r.Symbols {
		s := &r.Symbols[i]
		p := s.Path
		if renames[p] != "" {
			p = renames[p]
		}
		key := "sym" + Identity([]string{p, s.Scope, s.Name})
		if !s.comparable() {
			ambiguous[key] = true
			continue
		}
		text := Digits(s.Bytes) + " B · " + s.Section
		if s.Hash != "" {
			text += " · " + s.Hash
		}
		add(key, item{"Symbol", s.Name, text, s.Path, s.Line, s})
	}
	for _, e := range r.Entries {
		add("e"+entryKey(e), item{e.Kind, e.Group + " / " + e.Name, e.Value + " · " + e.Handler, e.Path, e.Line, nil})
	}
	for _, s := range r.Stacks {
		add("stack"+stackKey(s), item{"Stack", stackKey(s), stackDescription(s), "", 0, nil})
	}
	for _, region := range r.Regions {
		if region.Capacity != nil {
			add("limit"+region.Name, item{"regions", region.Name + " capacity", fmt.Sprint(*region.Capacity) + " B", "", 0, nil})
		}
	}
	if p := r.Package; p != nil {
		debug := "unknown"
		if p.Debug != nil {
			debug = strconv.FormatBool(*p.Debug)
		}
		hardware := slices.Clone(p.Hardware)
		slices.Sort(hardware)
		add("package", item{"Package", "Hardware / debug", cmp.Or(strings.Join(hardware, ", "), "unknown") + " · " + debug + " · " + r.Integrity + " · " + r.Signature, "", 0, nil})
		add("package-digest", item{"Package", "Package SHA-256", p.Digest, "", 0, nil})
	}
	return m, ambiguous
}

func Compare(before, after Record, renames map[string]string, budgets []Budget) Comparison {
	return compare(before, after, renames, budgets, false)
}

// The opening report needs findings, budget decisions and a handful of
// metrics. Build the full symbol, platform and instruction diffs on demand.
func Overview(before, after Record, renames map[string]string, budgets []Budget) Comparison {
	if !slices.ContainsFunc(budgets, func(b Budget) bool {
		return b.Target == after.Build.Target && (strings.HasPrefix(b.Metric, "symbol/") || strings.HasPrefix(b.Metric, "file/"))
	}) {
		before.Symbols, after.Symbols = nil, nil
	}
	return compare(before, after, renames, budgets, true)
}

func compare(before, after Record, renames map[string]string, budgets []Budget, overview bool) Comparison {
	c := Comparison{Baseline: before.ID}
	if !before.Compatible(after) {
		c.Limits = []string{"Incompatible target, configuration or analysis version"}
		return c
	}
	if before.Build.Toolchain != after.Build.Toolchain || before.Build.Optimization != after.Build.Optimization {
		c.Limits = append(c.Limits, "Toolchain or optimization changed. Size differences may come from the build.")
	}
	c.findings(before, after, renames)
	a, b := before.MetricsFor(renames), after.Metrics()
	if overview {
		before.Symbols, after.Symbols = nil, nil
		before.Entries, after.Entries = nil, nil
		before.Package, after.Package = nil, nil
	}
	// Symbols have their own inventory. Avoid sorting thousands of keys
	// here only to skip them before comparing totals.
	var metricKeys []string
	for _, metrics := range []map[string]int64{a, b} {
		for k := range metrics {
			if strings.HasPrefix(k, "symbol/") || strings.HasPrefix(k, "stack/") || overview && strings.HasPrefix(k, "file/") {
				continue
			}
			metricKeys = append(metricKeys, k)
		}
	}
	slices.Sort(metricKeys)
	for _, k := range slices.Compact(metricKeys) {
		v, old := a[k]
		n, now := b[k]
		if old != now {
			coverage := "regions"
			if strings.HasPrefix(k, "section/") {
				coverage = "sections"
			}
			if strings.HasPrefix(k, "file/") {
				coverage = "symbols"
			}
			if !old && !before.Has(coverage) || !now && !after.Has(coverage) {
				c.Limits = append(c.Limits, "Missing measurement · "+k)
				continue
			}
			d := Delta{Kind: "Bytes", Name: k, Removed: !now}
			if old {
				d.Before = Digits(v) + " B"
			} else {
				d.After = Digits(n) + " B"
			}
			c.Changes = append(c.Changes, d)
		} else if n != v {
			change := Digits(n-v) + " B"
			if n > v {
				change = "+" + change
			}
			c.Changes = append(c.Changes, Delta{Kind: "Bytes", Name: k, Before: Digits(v) + " B", After: Digits(n) + " B (" + change + ")"})
		}
	}
	aFacts, bFacts := before, after
	if overview {
		aFacts.Stacks, bFacts.Stacks = nil, nil
	}
	left, dupA := inventory(aFacts, renames)
	right, dupB := inventory(bFacts, nil)
	keys := slices.AppendSeq(slices.Collect(maps.Keys(left)), maps.Keys(right))
	slices.Sort(keys)
	if len(dupA)+len(dupB) > 0 {
		c.Limits = append(c.Limits, "Ambiguous symbol identities excluded from individual comparisons")
	}
	limited := map[string]bool{}
	for _, k := range slices.Compact(keys) {
		x, old := left[k]
		y, now := right[k]
		if dupA[k] || dupB[k] || old && now && x.value == y.value {
			continue
		}
		z := y
		if !now {
			z = x
		}
		coverage := map[string]string{"Stack": "stacks", "Symbol": "symbols", "Package": "package"}[z.kind]
		if coverage == "" {
			coverage = z.kind
		}
		if !old && !before.Has(coverage) || !now && !after.Has(coverage) {
			if !limited[coverage] {
				c.Limits = append(c.Limits, "Incomplete "+coverage+" coverage. Unmatched records excluded.")
				limited[coverage] = true
			}
			continue
		}
		delta := Delta{z.kind, z.name, x.value, y.value, z.path, z.line, !now, false}
		if z.symbol != nil {
			// Relinking can change thousands of byte sequences without
			// affecting sizes. Preserve both digests for a separate list.
			if old && now && x.symbol.Bytes == y.symbol.Bytes && x.symbol.Section == y.symbol.Section {
				if x.symbol.Hash != "" && y.symbol.Hash != "" {
					c.DigestChanges = append(c.DigestChanges, delta)
				} else if !limited["digests"] {
					c.Limits = append(c.Limits, "Missing symbol digests. Some equal-size symbols cannot be compared.")
					limited["digests"] = true
				}
				continue
			}
			d := SymbolChange{Name: z.name, Path: z.path, Line: z.line, Scope: z.symbol.Scope, Section: z.symbol.Section}
			if old {
				d.Before = &x.symbol.Bytes
				d.Change -= x.symbol.Bytes
			}
			if now {
				d.After = &y.symbol.Bytes
				d.Change += y.symbol.Bytes
			}
			if d.Change > 0 {
				c.Increases = append(c.Increases, d)
			}
			if d.Change < 0 {
				c.Decreases = append(c.Decreases, d)
			}
		}
		c.Changes = append(c.Changes, delta)
	}
	slices.SortFunc(c.DigestChanges, func(a, b Delta) int {
		return cmp.Or(strings.Compare(a.Path, b.Path), strings.Compare(a.Name, b.Name))
	})
	c.Increases = largestChanges(c.Increases, 1)
	c.Decreases = largestChanges(c.Decreases, -1)
	c.allocations(before, after)
	c.budgetFindings(a, b, &before, after, budgets)
	c.Changes = append(c.Changes, checkBudgets(a, b, &before, after, budgets)...)
	slices.SortStableFunc(c.Changes, func(x, y Delta) int {
		if x.Regression == y.Regression {
			return 0
		}
		if x.Regression {
			return -1
		}
		return 1
	})
	return c
}

// Compare the excess, not just the size. An allocation can shrink while
// the measured depth stays constant. A partial path cannot settle this.
type usage struct{ used, capacity int64 }

func (r Record) allocations() map[string]usage {
	result := map[string]usage{}
	for _, region := range r.Regions {
		if region.Capacity != nil {
			result[region.Space+" / "+region.Name] = usage{region.Used, *region.Capacity}
		}
	}
	for _, s := range r.Stacks {
		if s.Allocation == nil {
			continue
		}
		if depth, complete := s.Estimate(); complete {
			result["Stack estimate / "+stackKey(s)] = usage{depth, *s.Allocation}
		}
	}
	return result
}

func (c *Comparison) allocations(before, after Record) {
	a, b := before.allocations(), after.allocations()
	if len(a)+len(b) == 0 {
		return
	}
	keys := slices.AppendSeq(slices.Collect(maps.Keys(a)), maps.Keys(b))
	slices.Sort(keys)
	for _, k := range slices.Compact(keys) {
		x, old := a[k]
		y, now := b[k]
		f, over := excess("Allocation", k, x, old, y, now)
		if !over {
			continue
		}
		// Changes lists the overruns that grew.
		f.InChanges = f.Status == "New" || f.Status == "Worsened"
		c.Findings = append(c.Findings, f)
		if f.InChanges {
			c.Changes = append(c.Changes, Delta{Kind: "Allocation", Name: k, Regression: true,
				Before: fmt.Sprintf("%s / %s B", Digits(x.used), Digits(x.capacity)),
				After:  fmt.Sprintf("%s / %s B · %s B over", Digits(y.used), Digits(y.capacity), Digits(y.used-y.capacity))})
		}
	}
}

func largestChanges(changes []SymbolChange, direction int64) []SymbolChange {
	slices.SortStableFunc(changes, func(x, y SymbolChange) int {
		if x.Change != y.Change {
			return cmp.Compare(direction*y.Change, direction*x.Change)
		}
		if x.Name != y.Name {
			return strings.Compare(x.Name, y.Name)
		}
		return strings.Compare(x.Path, y.Path)
	})
	return slices.Clone(changes[:min(8, len(changes))])
}

func CheckBudgets(before *Record, after Record, budgets []Budget) []Delta {
	a := map[string]int64{}
	if before != nil && before.Compatible(after) {
		a = before.Metrics()
	} else {
		before = nil
	}
	return checkBudgets(a, after.Metrics(), before, after, budgets)
}
func checkBudgets(a, b map[string]int64, before *Record, after Record, budgets []Budget) []Delta {
	var out []Delta
	for _, rule := range budgets {
		if rule.Target != after.Build.Target {
			continue
		}
		n, ok := b[rule.Metric]
		if !ok {
			out = append(out, Delta{Kind: "Budget", Name: rule.Metric, After: "Metric unavailable"})
			continue
		}
		if after.partialStack(rule.Metric) || before != nil && before.partialStack(rule.Metric) {
			out = append(out, Delta{Kind: "Budget", Name: rule.Metric, After: "Partial stack estimate. Budget comparison unavailable."})
			continue
		}
		add := func(label string) {
			out = append(out, Delta{Kind: "Budget", Name: rule.Metric, Before: label, After: Digits(n) + " B", Regression: true})
		}
		if rule.Maximum != nil && n > *rule.Maximum {
			if baseline, known := a[rule.Metric]; !known {
				out = append(out, Delta{Kind: "Budget", Name: rule.Metric, Before: "Limit " + Digits(*rule.Maximum) + " B", After: Digits(n) + " B · over budget, baseline unavailable"})
			} else if n <= baseline {
				out = append(out, Delta{Kind: "Budget", Name: rule.Metric, Before: fmt.Sprintf("%s B · limit %s B", Digits(baseline), Digits(*rule.Maximum)), After: Digits(n) + " B · already over budget"})
			} else {
				add("Limit " + Digits(*rule.Maximum) + " B")
			}
		}
		if rule.GrowthPercent != nil {
			v := a[rule.Metric]
			if v <= 0 {
				out = append(out, Delta{Kind: "Budget", Name: rule.Metric, After: "Growth unavailable without a positive baseline"})
			} else if 100*float64(n-v)/float64(v) > *rule.GrowthPercent {
				add(fmt.Sprintf("Growth limit %g%% from %s B", *rule.GrowthPercent, Digits(v)))
			}
		}
	}
	return out
}

func (r Record) partialStack(metric string) bool {
	if !strings.HasPrefix(metric, "stack/") {
		return false
	}
	for _, s := range r.Stacks {
		if "stack/"+stackKey(s) == metric {
			_, complete := s.Estimate()
			return !complete
		}
	}
	return false
}

type Point struct {
	ID, Commit, Kind, Branch, Release, URL, Toolchain, Optimization string
	Time                                                            int64
	Metrics                                                         map[string]int64
	Partial                                                         []string
	PR                                                              int64
}

func (r Record) Point() Point {
	b := r.Build
	p := Point{ID: r.ID, Commit: b.Commit, Kind: b.Kind, Branch: b.Branch, Release: b.Release, URL: r.RunURL(), Toolchain: b.Toolchain, Optimization: b.Optimization, Time: b.Time.Unix(), PR: b.PR, Metrics: r.Metrics()}
	for _, s := range r.Stacks {
		if _, ok := s.Estimate(); !ok {
			p.Partial = append(p.Partial, "stack/"+stackKey(s))
		}
	}
	return p
}
func Baselines(base string, head Record, history []Point) map[string]string {
	result := map[string]string{}
	// History is newest first. Selection is by immutable record, never by
	// nearest commit. A synthetic merge is a separately selectable build.
	for _, p := range history {
		if p.ID == head.ID || p.Kind == "merge" {
			continue
		}
		pick := func(k string) {
			if result[k] == "" {
				result[k] = p.ID
			}
		}
		if base != "" && p.Commit == base {
			pick("Exact base")
		}
		if p.Kind == "main" {
			pick("Main")
		}
		if p.Kind == "release" {
			pick("Release")
		}
		if head.Build.PR != 0 && p.PR == head.Build.PR && p.Kind == "head" && p.Time < head.Build.Time.Unix() {
			pick("Previous PR build")
		}
	}
	return result
}
