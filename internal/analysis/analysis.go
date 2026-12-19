// Package analysis compares language-neutral facts from two source snapshots.
// It has no access to the project, build tools or network.
package analysis

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Index runs once per blob, independently of any diff. Small adapters can
// instead provide Extract when they only support line comparisons.
type Adapter struct {
	Index   func(source []byte) (Snapshot, bool)
	Extract func(source []byte, wanted map[int]bool) Facts
	// Languages sharing a module ecosystem can share caller lookups.
	CallFamily string
	// Optional browser worker for on-demand symbol navigation. Adapters
	// sharing a worker also share a single source snapshot.
	Inspector string
	// Optional second pass over immutable sources when inspecting callers.
	Resolver *Resolver
	// Optional, explicitly requested missing-value analysis.
	Flow *FlowAdapter
	// Optional cheap test on either side, before loading either snapshot.
	MayMatch func(line string) bool
	// Optional standalone program to run when the reader requests it.
	Probe func(source []byte, inputs []int64) (Program, bool)
}
type Snapshot struct {
	Facts   Facts
	Symbols Symbols
}

func (a Adapter) Supported() bool { return a.Index != nil || a.Extract != nil }

func (e Engine) CallFamily(lang string) string {
	if family := e.Adapters[lang].CallFamily; family != "" {
		return family
	}
	return lang
}

type Facts map[int][]Fact

type Fact struct {
	Kind, Subject, Operator, Operand string
}

type Pair struct{ Old, New int }

type Finding struct {
	Line        int           `json:"line"`
	OldLine     int           `json:"oldLine"`
	Kind        string        `json:"kind"`
	Before      string        `json:"before"`
	After       string        `json:"after"`
	Confidence  string        `json:"confidence"`
	Evidence    string        `json:"evidence,omitempty"`
	Cases       []Case        `json:"cases,omitempty"`
	WhatIf      *Scenario     `json:"whatIf,omitempty"`
	Removed     bool          `json:"removed,omitempty"`
	Parameter   string        `json:"parameter,omitempty"`
	Logic       *LogicPreview `json:"logic,omitempty"`
	Owner       string        `json:"-"`
	FactKind    string        `json:"-"`
	Subject     string        `json:"-"`
	Input       string        `json:"-"`
	Member      string        `json:"-"`
	checkedCall string        // original call shared by a discard and an adjacent guard
}

type Scenario struct {
	Condition string `json:"condition"`
	Before    string `json:"before"`
	After     string `json:"after"`
}

type Case struct {
	Input  int64 `json:"input"`
	Before bool  `json:"before"`
	After  bool  `json:"after"`
}

type Rule func(before, after Fact) (Finding, bool)

type Engine struct {
	Adapters map[string]Adapter
	Rules    map[string]Rule
}

func New() Engine {
	comparison := func(s string) bool {
		return strings.ContainsAny(s, "<>") || strings.Contains(s, "&&") || strings.Contains(s, "||") ||
			strings.Contains(s, "return true") || strings.Contains(s, "return false") || sourceCandidate(s) ||
			strings.Contains(s, "assert") || strings.Contains(s, "require.") || strings.Contains(s, "Assert")
	}
	mobile := func(s string) bool {
		return comparison(s) || contractLine(s) || strings.Contains(s, "require(") || strings.Contains(s, "check(") ||
			strings.Contains(s, "try") || strings.Contains(s, "!.") || strings.Contains(s, "??") ||
			strings.Contains(s, "?:") || strings.Contains(s, "guard") || strings.Contains(s, "throw") || strings.Contains(s, "catch") ||
			strings.Contains(s, ":") && strings.Contains(s, "=")
	}
	web := Adapter{Index: webIndex, CallFamily: "js", Inspector: "js"}
	return Engine{
		Adapters: map[string]Adapter{
			"c":  {Index: cIndex, Inspector: "c"},
			"js": web, "ts": web,
			"go": {Index: goIndex, MayMatch: func(s string) bool {
				return comparison(s) || contractLine(s) || strings.Contains(s, "_") && strings.Contains(s, "=")
			}, Resolver: goResolver, Flow: &FlowAdapter{buildGoFlow, "nil"}},
			"kotlin": {Index: mobileIndex("fun", "!!."), Inspector: "kotlin", MayMatch: mobile, Flow: mobileFlow("fun", "!!.", "null")},
			"swift":  {Index: mobileIndex("func", "!."), Inspector: "swift", MayMatch: mobile, Probe: swiftProbe, Resolver: swiftResolver, Flow: mobileFlow("func", "!.", "nil")},
		},
		Rules: map[string]Rule{"comparison": boundary, "access": forcedAccess, "logic": booleanChange, "answer": answerChange, "errorResult": discardChange,
			"webEquality": webEqualityChange, "webCoalesce": webCoalesceChange, "webAccess": webAccessChange, "webCall": webAwaitChange,
			"webProperty": webRequired, "webParameter": webRequired, "webType": webTypeChange, "webRender": renderChange,
			"webState": webStateChange, "webAlias": webTypeChange,
			"webDependency": hookChange, "webCleanup": hookChange, "webSchedule": hookChange,
			"default": defaultChange, "fallback": fallbackChange, "catch": catchChange, "result": resultChange, "try": tryChange},
	}
}

func (e Engine) Compare(lang string, before, after []byte, pairs []Pair) ([]Finding, bool) {
	adapter := e.Adapters[lang]
	if adapter.Index != nil && len(pairs) > 0 {
		a, okA := adapter.Index(before)
		b, okB := adapter.Index(after)
		if !okA || !okB {
			return nil, false
		}
		return e.CompareSnapshots(a, b, pairs, false), true
	}
	extract := adapter.Extract
	if extract == nil || len(pairs) == 0 {
		return nil, false
	}
	left, right := make(map[int]bool, len(pairs)), make(map[int]bool, len(pairs))
	for _, p := range pairs {
		if p.Old > 0 {
			left[p.Old] = true
		}
		if p.New > 0 {
			right[p.New] = true
		}
	}
	a, b := extract(before, left), extract(after, right)
	if a == nil || b == nil {
		return nil, false
	}
	return e.CompareSnapshots(Snapshot{Facts: a}, Snapshot{Facts: b}, pairs, false), true
}

func forcedAccess(a, b Fact) (Finding, bool) {
	if a.Operator != "?." || (b.Operator != "!!." && b.Operator != "!.") || a.Operand != b.Operand {
		return Finding{}, false
	}
	scenario := &Scenario{b.Subject + " is nil", "Optional chaining yields nil.", "The forced unwrap traps."}
	if b.Operator == "!!." {
		scenario = &Scenario{b.Subject + " is null", "The safe call yields null.", "The assertion throws a NullPointerException."}
	}
	return Finding{Kind: "Forced access", Before: a.Subject + a.Operator + a.Operand, After: b.Subject + b.Operator + b.Operand, WhatIf: scenario}, true
}

func comparison(f Fact) string { return fmt.Sprintf("%s %s %s", f.Subject, f.Operator, f.Operand) }

func compareInt(x int64, op string, y int64) bool {
	switch op {
	case "<":
		return x < y
	case "<=":
		return x <= y
	case ">":
		return x > y
	case ">=":
		return x >= y
	}
	return false
}

func boundary(a, b Fact) (Finding, bool) {
	f := Finding{Kind: "Boundary", Before: comparison(a), After: comparison(b)}
	x, err1 := strconv.ParseInt(a.Operand, 10, 32)
	y, err2 := strconv.ParseInt(b.Operand, 10, 32)
	if err1 != nil || err2 != nil {
		return f, a.Operand == b.Operand && a.Operator != b.Operator
	}
	// This is a mathematical preview of the predicates, independent of the
	// program's argument types, overloads, and surrounding control flow.
	values := []int64{x - 1, x, x + 1, y - 1, y, y + 1}
	slices.Sort(values)
	for _, v := range slices.Compact(values) {
		c := Case{v, compareInt(v, a.Operator, x), compareInt(v, b.Operator, y)}
		f.Cases = append(f.Cases, c)
	}
	return f, true
}
