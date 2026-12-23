package firmware

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestMissingSizesAreNotZero(t *testing.T) {
	s := fixture()
	s.Symbols = []Symbol{{Name: "timer", Scope: "global", Section: "code"}}
	data := raw(t, s)
	read := func(b []byte) (Record, error) {
		return Read(context.Background(), b, Options{Repository: s.Build.Repository})
	}
	if r, err := read(data); err != nil || len(r.Symbols) != 1 || r.Symbols[0].Name != "timer" || r.Symbols[0].Bytes != 0 {
		t.Fatal("explicit zero should survive", r, err)
	}
	for _, pair := range [][2]string{{`"Bytes":0`, `"Bytes":null`}, {`,"Bytes":0`, ""}, {`"bss":10`, `"bss":null`}} {
		if _, err := read(bytes.Replace(data, []byte(pair[0]), []byte(pair[1]), 1)); err == nil {
			t.Fatal("accepted missing measurement", pair)
		}
	}
}

func TestNumbersReadAsOnThePage(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1024: "1,024", 1234567: "1,234,567", -512: "−512", -2048: "−2,048"} {
		if got := Digits(n); got != want {
			t.Errorf("%d reads %q, not %q", n, got, want)
		}
	}
}

func TestStackAndPackageEvidenceChanges(t *testing.T) {
	frame, depth, limit := int64(16), int64(24), int64(12)
	record := func(fn string) Record {
		r := Record{Summary: fixture()}
		r.Stacks = []Stack{{Name: "idle", Context: "task", Complete: true, Depth: &depth, Frames: []Frame{{Name: fn, Origin: "compiler", Bytes: &frame}}}}
		r.Package = &Package{Digest: Digest([]byte(fn)), Hardware: []string{"demo", "other"}}
		return r
	}
	a, b := record("first"), record("second")
	slices.Reverse(b.Package.Hardware)
	c := Compare(a, b, nil, nil)
	if len(c.Changes) != 2 || !slices.ContainsFunc(c.Changes, func(d Delta) bool {
		return d.Kind == "Stack" && strings.Contains(d.Before, "first") && strings.Contains(d.After, "second")
	}) || !slices.ContainsFunc(c.Changes, func(d Delta) bool { return d.Name == "Package SHA-256" }) {
		t.Fatal(c)
	}
	b.Stacks[0].Frames[0].Origin = ""
	if n, complete := b.Stacks[0].Estimate(); complete || n != depth {
		t.Fatal("unattributed frame reported complete")
	}
	rules := []Budget{{Target: b.Build.Target, Metric: "stack/task · idle", Maximum: &limit}}
	if d := CheckBudgets(&a, b, rules); len(d) != 1 || d[0].Regression || !strings.Contains(d[0].After, "Partial") {
		t.Fatal(d)
	}
	if d := CheckBudgets(nil, a, rules); len(d) != 1 || d[0].Regression || !strings.Contains(d[0].After, "over budget") {
		t.Fatal(d)
	}
}

func TestOverviewPreservesBudgetAndDefersInstructionDetails(t *testing.T) {
	a, b := Record{Summary: fixture()}, Record{Summary: fixture()}
	a.Symbols = []Symbol{{Name: "timer", Path: "src/a.c", Scope: "static", Section: "code", Bytes: 8}}
	b.Symbols = []Symbol{{Name: "timer", Path: "src/b.c", Scope: "static", Section: "code", Bytes: 12}}
	a.Entries = []Entry{{Kind: "instruction", Group: "timer", Name: "step", Value: "add"}}
	b.Entries = []Entry{{Kind: "instruction", Group: "timer", Name: "step", Value: "sub"}}
	renames := map[string]string{"src/a.c": "src/b.c"}
	growth := 20.0
	rules := []Budget{{Target: b.Build.Target, Metric: "symbol/src/b.c/static/timer", GrowthPercent: &growth}}
	c := Overview(a, b, renames, rules)
	if len(c.Changes) != 1 || !c.Changes[0].Regression || c.Changes[0].Kind != "Budget" || len(c.Increases) != 0 {
		t.Fatal(c)
	}
	d := Compare(a, b, renames, rules)
	if len(d.Increases) != 1 || !slices.ContainsFunc(d.Changes, func(x Delta) bool { return x.Kind == "instruction" && strings.Contains(x.After, "sub") }) {
		t.Fatal(d)
	}
}

func TestAllocationRegressionsRequireComparableEvidence(t *testing.T) {
	record := func(capacity int64) Record {
		r := Record{Summary: fixture()}
		r.Regions[0].Capacity = &capacity
		n := r.Regions[0].Used
		r.Stacks = []Stack{{Name: "timer", Context: "interrupt", Allocation: &capacity, Complete: true, Frames: []Frame{{Name: "run", Bytes: &n, Origin: "compiler"}}}}
		return r
	}
	for _, tc := range []struct {
		before, after int64
		want          int
	}{{12, 8, 2}, {8, 7, 2}, {8, 8, 0}, {7, 8, 0}, {12, 10, 0}} {
		for _, compare := range []func(Record, Record, map[string]string, []Budget) Comparison{Compare, Overview} {
			got := compare(record(tc.before), record(tc.after), nil, nil)
			regressions := slices.DeleteFunc(got.Changes, func(d Delta) bool { return !d.Regression })
			// An overrun that did not grow stays a finding without a change.
			listed := slices.DeleteFunc(slices.Clone(got.Findings), func(f Finding) bool { return !f.InChanges })
			if len(regressions) != tc.want || len(listed) != tc.want {
				t.Fatal(tc, regressions, got.Findings)
			}
		}
	}
	a, b := record(12), record(8)
	a.Stacks[0].Recursive = true
	a.Regions[0].Capacity = nil
	var c Comparison
	c.allocations(a, b)
	if len(c.Changes) != 0 || len(c.Findings) != 2 || c.Findings[0].Status != "Uncompared" || c.Findings[1].Status != "Uncompared" {
		t.Fatal(c)
	}
}

func TestRankedSymbolChanges(t *testing.T) {
	a, b := Record{Summary: fixture(), ID: "a"}, Record{Summary: fixture(), ID: "b"}
	symbol := func(name, path string, size int64) Symbol {
		return Symbol{Name: name, Path: path, Scope: "static", Line: 21, Section: "code", Bytes: size}
	}
	a.Symbols = []Symbol{symbol("moved", "a.c", 10), symbol("gone", "b.c", 20), symbol("ambiguous", "a.c", 1), symbol("ambiguous", "a.c", 2), symbol("shrank", "c.c", 56)}
	b.Symbols = []Symbol{symbol("moved", "b.c", 34), symbol("shrank", "c.c", 30), symbol("added", "d.c", 13), symbol("ambiguous", "b.c", 100), symbol("generated.isra.5", "b.c", 500)}
	swap := map[string]string{"a.c": "b.c", "b.c": "a.c"}
	c := Compare(a, b, swap, nil)
	if len(c.Increases) != 2 || len(c.Decreases) != 2 || c.Increases[0].Change != 24 || c.Increases[0].Path != "b.c" || *c.Increases[0].Before != 10 || c.Increases[1].Before != nil || c.Decreases[0].Change != -26 || c.Decreases[1].After != nil || c.Decreases[1].Path != "b.c" {
		t.Fatal(c)
	}
	m := a.MetricsFor(swap)
	if m["file/b.c"] != 13 || m["file/a.c"] != 20 || m["symbol/b.c/static/moved"] != 10 {
		t.Fatal("renamed measurements", m)
	}
	if _, ok := m["symbol/b.c/static/ambiguous"]; ok {
		t.Fatal("ambiguous trend")
	}
	a.Coverage = nil
	c = Compare(a, b, swap, nil)
	if len(c.Increases) != 1 || c.Increases[0].Name != "moved" {
		t.Fatal("fabricated growth without coverage")
	}
	a, b = Record{Summary: fixture()}, Record{Summary: fixture()}
	for i := range 16 {
		b.Symbols = append(b.Symbols, symbol(fmt.Sprint(i), "src/a.c", int64(i)))
	}
	c = Compare(a, b, nil, nil)
	if len(c.Increases) != 8 || c.Increases[0].Change != 15 || c.Increases[7].Change != 8 {
		t.Fatal("incorrect ranking", c.Increases)
	}
}

func TestBudgetRegression(t *testing.T) {
	a, b := Record{Summary: fixture()}, Record{Summary: fixture()}
	limit := int64(8)
	budgets := []Budget{{Target: b.Build.Target, Metric: "flash", Maximum: &limit}}
	for _, n := range []int64{9, 10, 11} {
		b.Regions[0].Used = n
		delta := CheckBudgets(&a, b, budgets)
		if len(delta) != 1 || delta[0].Regression != (n > 10) {
			t.Fatalf("wrong budget status for %d", n)
		}
	}
	a.Symbols = []Symbol{{Name: "timer", Path: "a.c", Scope: "static", Section: "code", Bytes: 20}}
	b.Symbols = []Symbol{{Name: "timer", Path: "b.c", Scope: "static", Section: "code", Bytes: 20}}
	budgets[0].Metric = "symbol/b.c/static/timer"
	if slices.ContainsFunc(Compare(a, b, map[string]string{"a.c": "b.c"}, budgets).Changes, func(d Delta) bool { return d.Regression }) {
		t.Fatal("rename caused spurious budget regression")
	}
}

func TestBudgetFindingsInChanges(t *testing.T) {
	a, b := Record{Summary: fixture()}, Record{Summary: fixture()}
	limit := int64(8)
	budgets := []Budget{{Target: b.Build.Target, Metric: "flash", Maximum: &limit}}
	// The baseline is 2 B over. Changes lists every current overrun, so only a fixed one is a finding alone.
	for _, tc := range []struct {
		used   int64
		status string
	}{{7, "Resolved"}, {9, "Improved"}, {10, "Existing"}, {11, "Worsened"}} {
		b.Regions[0].Used = tc.used
		c := Compare(a, b, nil, budgets)
		listed := slices.ContainsFunc(c.Changes, func(d Delta) bool { return d.Kind == "Budget" })
		if len(c.Findings) != 1 || c.Findings[0].Status != tc.status || c.Findings[0].InChanges != listed || listed != (tc.used > limit) {
			t.Fatal(tc, c.Findings, c.Changes)
		}
	}
	if f := Uncompared(b, budgets).Findings; len(f) != 1 || f[0].Status != "Uncompared" || !f[0].InChanges {
		t.Fatal(f)
	}
}

func TestSeparateSameSizeSymbolDigests(t *testing.T) {
	a, b := Record{Summary: fixture()}, Record{Summary: fixture()}
	a.Symbols, b.Symbols = nil, nil
	for _, name := range []string{"equal", "relinked", "larger", "moved", "unknown", "missing"} {
		x := Symbol{Name: name, Path: "old.c", Scope: "static", Section: "code", Bytes: 8, Hash: Digest([]byte("old"))}
		y := x
		y.Path = "new.c"
		y.Hash = Digest([]byte("new"))
		switch name {
		case "equal":
			y.Hash = x.Hash
		case "larger":
			y.Bytes++
		case "moved":
			y.Section = "data"
		case "unknown":
			y.Hash = ""
		case "missing":
			x.Hash = ""
		}
		a.Symbols = append(a.Symbols, x)
		b.Symbols = append(b.Symbols, y)
	}
	c := Compare(a, b, map[string]string{"old.c": "new.c"}, nil)
	if len(c.DigestChanges) != 1 || c.DigestChanges[0].Name != "relinked" || !strings.Contains(c.DigestChanges[0].Before, a.Symbols[1].Hash) || !strings.Contains(c.DigestChanges[0].After, b.Symbols[1].Hash) {
		t.Fatalf("missing digest evidence: %+v", c)
	}
	if len(c.Changes) != 3 || len(c.Increases) != 1 || c.Increases[0].Name != "larger" || !slices.ContainsFunc(c.Changes, func(d Delta) bool { return d.Name == "moved" }) || strings.Count(strings.Join(c.Limits, " "), "Missing symbol digests") != 1 {
		t.Fatalf("unexpected size, section or coverage changes: %+v", c)
	}
}
