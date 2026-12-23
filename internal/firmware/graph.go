package firmware

import (
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// StackRoot lets a producer identify a task without depending on its RTOS
// ABI or guessing the layout of its task control block.
type StackRoot struct {
	Context, Name, Entry string
	Allocation           *int64
}

type CallGraph struct {
	ISA                               string
	Nodes                             []CallNode
	Functions, Direct, Tail, Indirect int
	Truncated                         bool
}
type CallNode struct {
	Name      string
	Frame     int
	Calls     []CallEdge `json:",omitempty"`
	Indirect  int        `json:",omitempty"`
	Uncertain bool       `json:",omitempty"`
	Missing   bool       `json:",omitempty"`
}
type CallEdge struct {
	To   int
	Live int  // bytes still reserved by the caller at the transfer
	Tail bool `json:",omitempty"`
}

type elfFunction struct {
	name string
	addr uint64
	data []byte
	weak bool
}
type tableRange struct {
	name, kind string
	data       []byte
}

func tableKind(name string) string {
	switch name {
	case ".isr_vector", ".vectors", ".vector_table", ".intvec", ".interrupt_vector", ".irq_vector":
		return "interrupt"
	case ".init_array", ".preinit_array", ".fini_array", ".ctors", ".dtors":
		return "registry"
	}
	if name == ".registry" || strings.HasPrefix(name, ".registry.") || strings.HasPrefix(name, ".z_init_") {
		return "registry"
	}
	return ""
}

type walker struct {
	graph       *CallGraph
	index       map[uint64]int
	thumb, wide bool
	// Reuse the same arrays for every function. Offsets in seen are
	// halfwords, 0 is unseen, -1 is the middle of a wide instruction.
	seen  []int32
	edges []CallEdge
	todo  []int
	left  int
}

func (w *walker) walk(fn elfFunction, n *CallNode) {
	size := len(fn.data)
	if size > 512<<10 || size < 2 || size%2 != 0 || w.left < size {
		n.Uncertain = true
		w.graph.Truncated = true
		return
	}
	w.left -= size
	// Most functions have only one or two calls. Store their edges in
	// contiguous runs instead of allocating a slice per call site.
	first := len(w.edges)
	if cap(w.seen) < size/2 {
		w.seen = make([]int32, size/2)
	} else {
		w.seen = w.seen[:size/2]
		clear(w.seen)
	}
	w.todo = append(w.todo[:0], 0)
	w.seen[0] = 1
	for len(w.todo) > 0 {
		i := len(w.todo) - 1
		pc := w.todo[i]
		w.todo = w.todo[:i]
		live := int(w.seen[pc/2]) - 1
		if live < 0 {
			n.Uncertain = true
			continue
		}
		for {
			var d instruction
			if w.thumb {
				d = thumb(fn.data[pc:])
			} else {
				d = riscv(fn.data[pc:], w.wide)
			}
			if d.op == unsupported {
				n.Uncertain = true
				break
			}
			for k := 2; k < d.size; k += 2 {
				if w.seen[(pc+k)/2] != 0 {
					n.Uncertain = true
				}
				w.seen[(pc+k)/2] = -1
			}
			live += d.stack
			if live < 0 || live > 16<<20 {
				n.Uncertain = true
				break
			}
			n.Frame = max(n.Frame, live)
			n.Uncertain = n.Uncertain || d.uncertain
			switch d.op {
			case returnToCaller:
				if live != 0 {
					n.Uncertain = true
				}
			case indirect, indirectJump:
				n.Indirect++
				w.graph.Indirect++
			case jump, conditional, call:
				dest := pc + d.offset
				if d.op != call && dest >= 0 && dest < size {
					if dest&1 != 0 {
						n.Uncertain = true
					} else if v := w.seen[dest/2]; v == 0 {
						w.seen[dest/2] = int32(live + 1)
						w.todo = append(w.todo, dest)
					} else if int(v) != live+1 {
						n.Uncertain = true
					}
				} else if target, ok := w.index[fn.addr+uint64(dest)]; !ok {
					n.Missing = true
				} else if w.graph.Direct >= 65536 {
					n.Missing = true
					w.graph.Truncated = true
				} else {
					tail := d.op != call
					if tail {
						w.graph.Tail++
						if live != 0 {
							n.Uncertain = true
						}
					}
					w.graph.Direct++
					w.edges = append(w.edges, CallEdge{target, live, tail})
				}
			}
			if d.op == returnToCaller || d.op == indirectJump || d.op == jump {
				break
			}
			pc += d.size
			if pc >= size {
				n.Uncertain = true
				break
			}
			if v := w.seen[pc/2]; v != 0 {
				if int(v) != live+1 {
					n.Uncertain = true
				}
				break
			}
			w.seen[pc/2] = int32(live + 1)
		}
	}
	if first != len(w.edges) {
		n.Calls = w.edges[first:len(w.edges):len(w.edges)]
	}
}

func (r *Record) scanCalls(ctx context.Context, code []elfFunction, tables []tableRange, arm, wide bool) error {
	g := &CallGraph{ISA: "RV32"}
	if arm {
		g.ISA = "Thumb"
	} else if wide {
		g.ISA = "RV64"
	}
	r.Graph = g
	slices.SortFunc(code, func(a, b elfFunction) int {
		if a.addr != b.addr {
			return cmp.Compare(a.addr, b.addr)
		}
		if a.weak != b.weak {
			if a.weak {
				return 1
			}
			return -1
		}
		return cmp.Compare(a.name, b.name)
	})
	w := walker{graph: g, thumb: arm, wide: wide, index: make(map[uint64]int, len(code)), left: 32 << 20}
	byName := make(map[string]int, len(code))
	unique := code[:0]
	for _, fn := range code {
		id, exists := w.index[fn.addr]
		if !exists {
			id = len(unique)
			w.index[fn.addr] = id
			unique = append(unique, fn)
		}
		if other, found := byName[fn.name]; found && other != id {
			byName[fn.name] = -1
		} else {
			byName[fn.name] = id
		}
	}
	w.edges = make([]CallEdge, 0, len(unique))
	g.Functions = len(unique)
	g.Nodes = make([]CallNode, len(unique))
	for i, fn := range unique {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		g.Nodes[i].Name = fn.name
		w.walk(fn, &g.Nodes[i])
	}
	roots := slices.Clone(r.Roots)
	// Resolve only exact function pointers in named tables. Never scan
	// arbitrary data for apparent addresses.
	slices.SortFunc(tables, func(a, b tableRange) int { return cmp.Compare(a.name, b.name) })
	known := make(map[string]bool, len(r.Entries))
	for _, e := range r.Entries {
		known[entryKey(e)] = true
	}
	slots := 32768
	width := 4
	if wide {
		width = 8
	}
	for _, t := range tables {
		for slot := 0; len(t.data) >= width; slot++ {
			if slots == 0 || len(r.Entries) >= 4096 {
				g.Truncated = true
				break
			}
			slots--
			addr := uint64(binary.LittleEndian.Uint32(t.data))
			if wide {
				addr = binary.LittleEndian.Uint64(t.data)
			}
			t.data = t.data[width:]
			if addr == 0 || arm && (addr&1 == 0 || t.kind == "interrupt" && slot == 0) {
				continue
			}
			if arm {
				addr &^= 1
			}
			i, ok := w.index[addr]
			if !ok {
				continue
			}
			name := g.Nodes[i].Name
			e := Entry{Kind: t.kind, Group: t.name, Name: strconv.Itoa(slot), Handler: name}
			key := entryKey(e)
			if known[key] {
				continue
			}
			r.Entries = append(r.Entries, e)
			known[key] = true
			if t.kind == "interrupt" {
				roots = append(roots, StackRoot{Context: "interrupt", Entry: name})
			}
		}
	}
	declared := map[string]bool{}
	for _, root := range r.Roots {
		declared[root.Entry] = true
	}
	for _, n := range g.Nodes {
		name := n.Name
		if declared[name] {
			continue
		}
		kind := ""
		switch {
		case name == "main":
			kind = "system"
		case strings.HasSuffix(name, "_IRQHandler"), strings.HasSuffix(name, "_Handler"), strings.HasSuffix(name, "_ISR"), strings.HasSuffix(name, "_isr"):
			kind = "interrupt"
		case strings.HasSuffix(name, "_task"), strings.HasSuffix(name, "Task"), strings.HasSuffix(name, "_thread"):
			kind = "task"
		}
		if kind != "" {
			roots = append(roots, StackRoot{Context: kind, Entry: name})
		}
	}
	r.traceRoots(roots, byName)
	if g.Truncated {
		r.Limits = append(r.Limits, "ELF graph limits reached. Some functions, calls or roots were omitted.")
	}
	r.Limits = append(r.Limits, "Static stack estimates use reachable instructions and direct calls. Entry names can be inferred. Hardware exception frames and interrupt nesting are excluded.")
	return ctx.Err()
}

type trace struct {
	depth                                   int64
	best                                    int // one-based edge index
	state                                   uint8
	recursive, indirect, missing, uncertain bool
}

// Memoize the maximum below each node once. At a tail call the caller may
// already have released its frame. Do not add two maxima which cannot coexist.
// Start again for every root: what is below a recursive function depends on
// where its cycle was entered, and must not depend on the order of addresses.
func (g *CallGraph) depths(root int, results []trace) {
	clear(results)
	var visit func(int)
	visit = func(i int) {
		t, n := &results[i], &g.Nodes[i]
		t.state = 1
		t.depth = int64(n.Frame)
		t.indirect, t.uncertain, t.missing = n.Indirect != 0, n.Uncertain, n.Missing
		for j, e := range n.Calls {
			sub := &results[e.To]
			if sub.state == 1 {
				t.recursive = true
				continue
			}
			if sub.state == 0 {
				visit(e.To)
			}
			t.recursive = t.recursive || sub.recursive
			t.indirect = t.indirect || sub.indirect
			t.uncertain = t.uncertain || sub.uncertain
			t.missing = t.missing || sub.missing
			if candidate := int64(e.Live) + sub.depth; candidate > t.depth || candidate == t.depth && t.best == 0 {
				t.depth, t.best = candidate, j+1
			}
		}
		t.state = 2
	}
	visit(root)
}

func (r *Record) traceRoots(roots []StackRoot, byName map[string]int) {
	g := r.Graph
	paths := make([]trace, len(g.Nodes))
	taken := map[string]bool{}
	for _, s := range r.Stacks {
		taken[stackKey(s)] = true
	}
	seen := map[string]bool{}
	for _, issue := range r.Issues {
		seen[issue.ID] = true
	}
	remaining := 4096
	for _, root := range roots {
		s := Stack{Native: true, Context: root.Context, Name: cmp.Or(root.Name, root.Entry), Allocation: root.Allocation}
		key := stackKey(s)
		if taken[key] {
			continue
		}
		taken[key] = true
		if len(r.Stacks) >= 256 || remaining <= 0 {
			g.Truncated = true
			break
		}
		i, found := byName[root.Entry]
		if !found || i < 0 {
			s.Unresolved = []string{"missing or ambiguous entry"}
		} else {
			g.depths(i, paths)
			t := paths[i]
			if t.depth > 0 || !t.uncertain {
				depth := t.depth
				s.Depth = &depth
			}
			s.Recursive = t.recursive
			if t.indirect {
				s.Unresolved = append(s.Unresolved, "indirect call or jump")
			}
			if t.missing {
				s.Unresolved = append(s.Unresolved, "unresolved direct target")
			}
			if t.uncertain {
				s.Unresolved = append(s.Unresolved, "uncertain stack or control flow")
			}
			for {
				if len(s.Frames) == 512 || remaining == 0 {
					s.Unresolved = append(s.Unresolved, "path limit")
					g.Truncated = true
					break
				}
				remaining--
				n := &g.Nodes[i]
				size := int64(n.Frame)
				origin := g.ISA + " · static"
				edge := paths[i].best
				if edge != 0 {
					e := n.Calls[edge-1]
					if e.Tail {
						origin += " · tail call"
					}
					if e.Live != n.Frame {
						origin += fmt.Sprintf(" · %d B live at call", e.Live)
					}
					i = e.To
				}
				frame := Frame{Name: n.Name, Bytes: &size, Origin: origin}
				if n.Frame == 0 && n.Uncertain {
					frame.Bytes = nil
				}
				s.Frames = append(s.Frames, frame)
				if edge == 0 {
					break
				}
			}
			s.Complete = !s.Recursive && len(s.Unresolved) == 0
		}
		r.Stacks = append(r.Stacks, s)
		if s.Complete {
			continue
		}
		causes := s.Unresolved
		if s.Recursive {
			causes = append(slices.Clone(causes), "recursion")
		}
		for _, cause := range causes {
			id := "stack-" + Identity([]string{s.Context, s.Name, cause})
			if len(r.Issues) >= 2048 {
				g.Truncated = true
				break
			}
			if seen[id] {
				continue
			}
			seen[id] = true
			r.Issues = append(r.Issues, Issue{Tool: "ELF stack", Root: key, ID: id, Severity: 1, Text: key + " · " + cause})
		}
	}
	if !g.Truncated {
		r.Coverage = append(r.Coverage, "elf-stack")
	}
}
