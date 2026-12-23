package firmware

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"testing"
)

func halves(words ...uint16) []byte {
	data := make([]byte, len(words)*2)
	for i, w := range words {
		binary.LittleEndian.PutUint16(data[i*2:], w)
	}
	return data
}

func TestELFControlFlow(t *testing.T) {
	for _, tc := range []struct {
		name          string
		got           instruction
		op            transfer
		stack, offset int
	}{
		{"Thumb save", thumb(halves(0xb510)), nextInstruction, 8, 0},
		{"Thumb restore", thumb(halves(0xbd10)), returnToCaller, -8, 0},
		{"Thumb BL backwards", thumb(halves(0xf7ff, 0xfff0)), call, 0, -28},
		{"Thumb tail", thumb(halves(0xf7ff, 0xbfe0)), jump, 0, -60},
		{"Thumb jump table", thumb(halves(0xe8df, 0xf000)), indirectJump, 0, 0},
		{"Thumb wide save", thumb(halves(0xe92d, 0x4010)), nextInstruction, 8, 0},
		{"Thumb wide return", thumb(halves(0xe8bd, 0x8010)), returnToCaller, -8, 0},
		{"Thumb vector save", thumb(halves(0xed2d, 0x8b10)), nextInstruction, 64, 0},
		{"Thumb vector restore", thumb(halves(0xecbd, 0x8b10)), nextInstruction, -64, 0},
		{"Thumb odd vector save", thumb(halves(0xed6d, 0x8a03)), nextInstruction, 12, 0},
		{"Thumb odd vector restore", thumb(halves(0xecfd, 0x8a03)), nextInstruction, -12, 0},
		{"Thumb prefetch", thumb(halves(0xf890, 0xf040)), nextInstruction, 0, 0},
		{"Thumb jump from memory", thumb(halves(0xf8d0, 0xf000)), indirectJump, 0, 0},
		{"Thumb single save", thumb(halves(0xf84d, 0xed04)), nextInstruction, 4, 0},
		{"Thumb single return", thumb(halves(0xf85d, 0xfb04)), returnToCaller, -4, 0},
		{"Thumb large frame", thumb(halves(0xf5ad, 0x6d80)), nextInstruction, 1024, 0},
		{"Thumb CBZ", thumb(halves(0xb108)), conditional, 0, 6},
		{"Thumb truncated", thumb(halves(0xf000)), unsupported, 0, 0},
		{"RV JAL", riscv(halves(0xf0ef, 0xfd9f), true), call, 0, -40},
		{"RV compressed call", riscv(halves(0x3fe1), false), call, 0, -40},
		{"RV64 ADDIW", riscv(halves(0x3fe1), true), nextInstruction, 0, 0},
		{"RV AUIPC JALR", riscv(halves(0x0097, 0, 0x80e7, 0x0100), false), call, 0, 16},
		{"RV AUIPC tail", riscv(halves(0x0317, 0, 0x0067, 0x0103), true), jump, 0, 16},
		{"RV compressed reserve", riscv(halves(0x715d), true), nextInstruction, 80, 0},
		{"RV compressed release", riscv(halves(0x6161), false), nextInstruction, -80, 0},
		{"RV compressed return", riscv(halves(0x8082), false), returnToCaller, 0, 0},
		{"RV MRET", riscv(halves(0x0073, 0x3020), false), returnToCaller, 0, 0},
		{"RV callback", riscv(halves(0x9502), false), indirect, 0, 0},
		{"RV truncated", riscv(halves(0x006f), true), unsupported, 0, 0},
	} {
		if d := tc.got; d.op != tc.op || d.stack != tc.stack || d.offset != tc.offset || d.uncertain {
			t.Errorf("%s: %+v", tc.name, d)
		}
	}
	if !thumb(halves(0x4685)).uncertain || !riscv(halves(0x0133, 0x40a1), false).uncertain {
		t.Fatal("dynamic SP adjustment was treated as constant")
	}
}

func TestThumbGraph(t *testing.T) {
	r := Record{Summary: fixture()}
	allocation := int64(32)
	r.Roots = []StackRoot{{Context: "task", Entry: "runner", Name: "worker", Allocation: &allocation}}
	code := []elfFunction{
		{"main", 0x100, halves(0xb510, 0xf000, 0xf805, 0xbd10), false}, // BL to 0x110
		{"workerAlias", 0x110, halves(0x4770), true},
		{"runner", 0x110, halves(0xb084, 0xb004, 0xe004), false}, // release before tail call
		{"leaf", 0x120, halves(0xb086, 0xb006, 0x4770), false},
		{"tick", 0x130, halves(0x4780, 0x4770), false},
		{"cycle_task", 0x140, halves(0xf7ff, 0xfffe, 0x4770), false},
		{"bad_task", 0x150, halves(0xf000, 0xf800, 0x4770), false},
		{"join_task", 0x160, halves(0xd000, 0xb081, 0x4770), false},
	}
	tables := []tableRange{
		{".isr_vector", "interrupt", halves(0x101, 0, 0x131, 0, 0x170, 0)},
		{".registry.radio", "registry", halves(0x111, 0, 0x111, 0)},
	}
	if err := r.scanCalls(t.Context(), code, tables, true, false); err != nil {
		t.Fatal(err)
	}
	g := r.Graph
	if g.Functions != 7 || g.Direct != 3 || g.Indirect != 1 || g.Tail != 1 || g.Truncated || len(r.Entries) != 3 || !r.Has("elf-stack") {
		t.Fatalf("%+v %+v", g, r.Entries)
	}
	paths := map[string]Stack{}
	for _, s := range r.Stacks {
		paths[s.Name] = s
	}
	for name, want := range map[string]int64{"main": 32, "worker": 24} {
		if n, ok := paths[name].Estimate(); !ok || n != want {
			t.Errorf("%s got %d, %v", name, n, ok)
		}
	}
	if *paths["worker"].Allocation != 32 || len(paths["main"].Frames) != 3 || paths["tick"].Complete || !paths["cycle_task"].Recursive || paths["bad_task"].Complete || paths["join_task"].Complete || len(r.Issues) != 4 {
		t.Fatalf("%+v %+v", r.Stacks, r.Issues)
	}
	for _, x := range Compare(r, r, nil, nil).Findings {
		if x.Status != "Existing" {
			t.Fatal(x)
		}
	}
	if tableKind(".vectors") != "interrupt" || tableKind(".init_array") != "registry" || tableKind(".data") != "" {
		t.Fatal("table selection")
	}
}

// Two links of the same functions can differ in their addresses only.
func TestRecursionIgnoresAddresses(t *testing.T) {
	const enter, reserve, leave = 0xb510, 0xb090, 0xbd10
	estimate := func(addr map[string]int) Stack {
		call := func(from, to string) []uint16 {
			n := addr[to] - addr[from] - 6 // every call follows a PUSH
			return []uint16{0xf000 | uint16(n>>12)&0x7ff, 0xf800 | uint16(n>>1)&0x7ff}
		}
		var code []elfFunction
		add := func(name string, body ...uint16) {
			code = append(code, elfFunction{name, uint64(addr[name]), halves(body...), false})
		}
		a, b := call("main", "retry"), call("retry", "send")
		add("main", enter, a[0], a[1], leave)
		add("retry", enter, b[0], b[1], leave)
		a, b = call("send", "retry"), call("send", "copy")
		add("send", enter, a[0], a[1], b[0], b[1]-2, leave) // 4 bytes further on
		add("copy", reserve, 0xb010, 0x4770)
		r := Record{}
		if err := r.scanCalls(t.Context(), code, nil, true, false); err != nil || len(r.Stacks) != 1 || r.Graph.Direct != 4 {
			t.Fatal(err, r.Stacks, r.Graph)
		}
		return r.Stacks[0]
	}
	for _, addr := range []map[string]int{
		{"main": 0x100, "retry": 0x120, "send": 0x140, "copy": 0x160},
		{"send": 0x100, "retry": 0x120, "main": 0x140, "copy": 0x160},
	} {
		if s := estimate(addr); !s.Recursive || *s.Depth != 88 || len(s.Frames) != 4 || s.Frames[3].Name != "copy" {
			t.Errorf("%v: %d bytes in %+v", addr, *s.Depth, s.Frames)
		}
	}
}

func TestRISCVGraphLimits(t *testing.T) {
	r := Record{Summary: fixture()}
	r.Roots = []StackRoot{{Context: "task", Entry: "absent"}, {Context: "task", Entry: "duplicate"}}
	code := []elfFunction{
		{"main", 0x100, halves(0x0113, 0xff01, 0x00ef, 0x00c0, 0x0113, 0x0101, 0x8082), false},
		{"leaf", 0x110, halves(0x7139, 0x6121, 0x8082), false},
		{"duplicate", 0x120, halves(0x8082), false},
		{"duplicate", 0x130, halves(0x8082), false},
	}
	if err := r.scanCalls(t.Context(), code, nil, false, true); err != nil {
		t.Fatal(err)
	}
	if n, ok := r.Stacks[2].Estimate(); !ok || n != 80 || len(r.Issues) != 2 || r.Stacks[0].Depth != nil || r.Stacks[1].Complete {
		t.Fatal(r.Stacks)
	}
	r = Record{}
	if err := r.scanCalls(t.Context(), []elfFunction{{"main", 0x100, make([]byte, 514<<10), false}}, nil, false, false); err != nil || !r.Graph.Truncated || r.Has("elf-stack") || r.Stacks[0].Depth != nil {
		t.Fatal(err, r.Stacks)
	}
}

func TestRawAndPortableELF(t *testing.T) {
	data := sampleELF()
	binary.LittleEndian.PutUint16(data[18:], 40)
	binary.LittleEndian.PutUint32(data[320:], 1)
	copy(data[261:], "main")
	copy(data[280:], halves(0xb510, 0x4780, 0xbd10, 0x0000))
	s := fixture()
	s.Build.Digest = Digest(data)
	s.Symbols = []Symbol{{Name: "reported", Section: "code", Bytes: 8}}
	s.Roots = []StackRoot{{Context: "task", Name: "extra", Entry: "missing"}}
	r, err := Read(t.Context(), archive(t, s, data, nil), Options{Repository: s.Build.Repository})
	if err != nil || r.Graph == nil || r.Graph.Indirect != 1 || len(r.Symbols) != 1 || r.Symbols[0].Name != "reported" || len(r.Stacks) != 2 {
		t.Fatal(err, r)
	}
	a, err := ReadELF(t.Context(), data, s.Build.Target, nil)
	if err != nil || a.Graph == nil || len(a.Graph.Nodes) != 1 || len(a.Issues) != 1 || a.Build.Commit != "" || *a.Stacks[0].Depth != 8 {
		t.Fatal(err, a)
	}
	b, err := ReadELFOverview(t.Context(), data, s.Build.Target, nil)
	if err != nil || a.ID != b.ID || len(b.Symbols) != 0 || len(b.Graph.Nodes) != 0 || len(b.Issues) != 1 || b.Issues[0].ID != a.Issues[0].ID {
		t.Fatal(err, b)
	}
	copy(data[280:], halves(0xb510, 0xbf00, 0xbd10, 0x0000))
	fixed, err := ReadELFOverview(t.Context(), data, s.Build.Target, nil)
	if err != nil || fixed.ID == b.ID || len(fixed.Issues) != 0 {
		t.Fatal(err, fixed)
	}
	if got := Compare(fixed, b, nil, nil); got.Findings[0].Status != "New" || !got.Changes[0].Regression {
		t.Fatal(got)
	}
	if got := Compare(b, fixed, nil, nil); got.Findings[0].Status != "Resolved" {
		t.Fatal(got)
	}
	fixed.Stacks = nil
	if got := Compare(b, fixed, nil, nil); got.Findings[0].Status != "Uncompared" {
		t.Fatal(got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = ReadELF(ctx, data, s.Build.Target, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	s.Coverage = append(s.Coverage, "elf-stack")
	if _, err = Read(t.Context(), raw(t, s), Options{Repository: s.Build.Repository}); err == nil {
		t.Fatal("producer declared local stack coverage")
	}
}

func TestFindingStatuses(t *testing.T) {
	a, b := Record{Summary: fixture()}, Record{Summary: fixture()}
	a.Issues = []Issue{
		{ID: "known", Severity: 1, Text: "same", Line: 2, Path: "a.c"},
		{ID: "improving", Severity: 4, Text: "less"},
		{ID: "worse", Severity: 1, Text: "more"},
		{ID: "gone", Severity: 2, Text: "gone"},
		{ID: "ubsan-1", Tool: "UBSan", Text: "runtime", Path: "a.c", Line: 2, Severity: 3},
	}
	b.Issues = []Issue{
		{ID: "known", Severity: 1, Text: "same", Line: 10, Path: "b.c"},
		{ID: "improving", Severity: 2, Text: "less"},
		{ID: "worse", Severity: 2, Text: "more"},
		{ID: "added", Severity: 2, Text: "new"},
		{ID: "ubsan-2", Tool: "UBSan", Text: "runtime", Path: "b.c", Line: 10, Severity: 3},
		{ID: "ubsan-3", Tool: "UBSan", Text: "other", Path: "b.c", Line: 12, Severity: 3},
	}
	for _, compare := range []func(Record, Record, map[string]string, []Budget) Comparison{Compare, Overview} {
		c := compare(a, b, map[string]string{"a.c": "b.c"}, nil)
		var statuses []string
		var listed []bool
		for _, x := range c.Findings {
			statuses = append(statuses, x.Status)
			listed = append(listed, x.InChanges)
		}
		if !slices.Equal(statuses, []string{"Existing", "Improved", "Worsened", "New", "Existing", "Uncompared", "Resolved"}) || len(c.Changes) != 4 || !c.Changes[1].Regression || c.Changes[2].Regression {
			t.Fatal(statuses, c.Changes)
		}
		if !slices.Equal(listed, []bool{false, true, true, true, false, false, true}) {
			t.Fatal("findings that Changes lists:", listed)
		}
	}
	for _, x := range Uncompared(b, nil).Findings {
		if x.Status != "Uncompared" {
			t.Fatal(x)
		}
	}
}

func BenchmarkSharedELFGraph(b *testing.B) {
	code := make([]elfFunction, 6000)
	for i := range code {
		code[i] = elfFunction{fmt.Sprintf("fn%d", i), 0x1000 + uint64(i*16), halves(0xb510, 0xf000, 0xf805, 0xbd10), false}
	}
	code[0].name = "main"
	for i := 63; i < len(code); i += 64 {
		code[i].data = halves(0x4770)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		r := Record{}
		if err := r.scanCalls(b.Context(), code, nil, true, false); err != nil || len(r.Stacks) != 1 || len(r.Stacks[0].Frames) != 64 {
			b.Fatal(err)
		}
	}
}
