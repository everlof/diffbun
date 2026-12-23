package analysis

import (
	"slices"
	"strings"
)

// Zero in a pair means a pure addition or deletion. A declaration has to
// survive on both sides for an unpaired edit to have a meaningful match.
type ownerKey struct {
	scope, name string
	pair        int // file-level expressions still require an explicit diff pair
}
type factKey struct {
	owner         ownerKey
	kind, subject string
}
type occurrence struct {
	line int
	fact Fact
}
type scopeFacts struct {
	edits  map[factKey]occurrence
	count  map[ownerKey]map[string]int
	owners map[ownerKey]int
}

func collect(s Snapshot, changed map[int]int) scopeFacts {
	out := scopeFacts{map[factKey]occurrence{}, map[ownerKey]map[string]int{}, map[ownerKey]int{}}
	for _, fn := range s.Symbols.Functions {
		key := ownerKey{fn.Scope, fn.Name, 0}
		if _, seen := out.owners[key]; seen {
			out.owners[key] = 0 // same-named overloads or nested declarations
		} else {
			out.owners[key] = fn.Line
		}
	}
	// Walk nested spans once in source order. Don't compare two functions
	// merely because their bodies happened to be aligned by the text diff.
	lines := make([]int, 0, len(s.Facts))
	for line := range s.Facts {
		lines = append(lines, line)
	}
	slices.Sort(lines)
	functions := s.Symbols.Functions
	var stack []Symbol
	for _, line := range lines {
		for len(functions) > 0 && functions[0].Line <= line {
			fn := functions[0]
			functions = functions[1:]
			for len(stack) > 0 && stack[len(stack)-1].End < fn.Line {
				stack = stack[:len(stack)-1]
			}
			stack = append(stack, fn)
		}
		for len(stack) > 0 && stack[len(stack)-1].End < line {
			stack = stack[:len(stack)-1]
		}
		pair := changed[line]
		var key ownerKey
		if len(stack) == 0 {
			if pair <= 0 {
				continue
			}
			key.pair = pair
		} else {
			fn := stack[len(stack)-1]
			if len(stack) > 1 && stack[len(stack)-2].Line == fn.Line {
				continue
			}
			key.scope, key.name = fn.Scope, fn.Name
			if out.owners[key] == 0 {
				continue
			}
		}
		for _, f := range s.Facts[line] {
			if f.Kind == "guard" || f.Kind == "assertion" || f.Kind == "catch" {
				if out.count[key] == nil {
					out.count[key] = map[string]int{}
				}
				out.count[key][f.Kind]++
			}
			// Include unchanged occurrences so that moving or duplicating a
			// statement within the function cannot look like its removal.
			keys := [2]factKey{{key, f.Kind, f.Subject}, tested(key, f)}
			for _, k := range keys {
				if _, found := out.edits[k]; found {
					out.edits[k] = occurrence{}
				} else if k.kind != "" {
					out.edits[k] = occurrence{line, f}
				}
			}
		}
	}
	return out
}

func (e Engine) CompareSnapshots(before, after Snapshot, pairs []Pair, testFile bool) []Finding {
	left, right := make(map[int]int, len(pairs)), make(map[int]int, len(pairs))
	for i, p := range pairs {
		id := i + 1
		if p.Old == 0 || p.New == 0 {
			id = -1
		}
		if p.Old != 0 {
			left[p.Old] = id
		}
		if p.New != 0 {
			right[p.New] = id
		}
	}
	return e.compareFacts(collect(before, left), collect(after, right), left, right, testFile)
}

// The normal review limits findings to edited lines. A comparison across
// pushes passes nil line sets to consider every fact in a matched function.
func (e Engine) compareFacts(a, b scopeFacts, left, right map[int]int, testFile bool) []Finding {
	var results []Finding
	var moved map[factKey]bool
	var bindings map[checkSite]int
	// A move, a duplicate or an ambiguous declaration cannot establish
	// an addition. Require the same owner on both sides.
	for k, cur := range b.edits {
		if k.kind != "input" && k.kind != "webProperty" || cur.line == 0 || right != nil && right[cur.line] == 0 || testFile || a.owners[k.owner] == 0 || b.owners[k.owner] == 0 {
			continue
		}
		if _, exists := a.edits[k]; exists {
			continue
		}
		if k.kind == "webProperty" {
			contract := factKey{k.owner, "webContract", k.owner.name}
			if cur.fact.Operand == "required" && a.edits[contract].line > 0 && b.edits[contract].line > 0 {
				results = append(results, Finding{Kind: "Required property", Line: cur.line, OldLine: a.edits[contract].line, Owner: callOwner(k.owner), FactKind: k.kind, Subject: k.subject,
					Before: "No explicit " + k.subject + " property", After: k.subject + " (required)",
					WhatIf: &Scenario{k.subject + " is omitted", "This declaration had no explicit requirement for the property.", "A value must satisfy the new required property."}})
			}
			continue
		}
		if shadowedRead(b, k) {
			continue
		}
		results = append(results, Finding{Kind: "External input", Line: cur.line, OldLine: a.owners[k.owner], Owner: callOwner(k.owner), FactKind: k.kind, Subject: k.subject,
			Before: "No matching read in " + k.owner.name, After: "Reads from " + k.subject,
			WhatIf: &Scenario{"the input changes", "This read was absent from the function.", "Trace the value to see where it is passed or checked."}})
	}
	for k, old := range a.edits {
		if old.line == 0 || left != nil && left[old.line] == 0 {
			continue
		}
		current, found := b.edits[k]
		if !found && k.subject != "" && k.owner.name != "" && b.owners[k.owner] != 0 && a.count[k.owner][k.kind] > b.count[k.owner][k.kind] {
			f := Finding{OldLine: old.line, Line: b.owners[k.owner], Removed: true, Before: old.fact.Subject}
			switch k.kind {
			case "guard":
				f.Kind, f.After = "Guard removed", "Guard absent from "+k.owner.name
			case "catch":
				if old.fact.Operator != "return" {
					continue
				}
				f.Kind = "Catch removed"
				f.Before = old.fact.Subject + " { return }"
				f.After = "Handler absent from " + k.owner.name
				f.WhatIf = &Scenario{"the protected call throws", "The catch returned from this function.", "Check whether another handler catches the error or it can reach callers."}
			case "assertion":
				if !testFile {
					continue
				}
				f.Kind, f.After = "Assertion removed", "Assertion absent from "+k.owner.name
			default:
				continue
			}
			f.Owner = callOwner(k.owner)
			f.Subject = k.subject
			f.FactKind = k.kind
			if k.kind == "guard" {
				if retainedGuard(a, b, k, old) {
					continue
				}
				guardRemoved(&f, old.fact)
				f.Input = old.fact.Operand
				check := factKey{k.owner, "checkedResult", f.Input}
				if old.fact.Operator == "error" && a.edits[check].line == old.line {
					call := a.edits[check].fact.Operator
					if binding := a.edits[factKey{k.owner, "errorResult", call}]; binding.line > 0 && binding.fact.Operand == f.Input {
						f.checkedCall = call
					}
					if moved == nil {
						moved = extractedChecks(a, b)
					}
					if moved[check] {
						f.Confidence, f.Evidence = Speculative, "A new helper checks the same operation. The check may have moved."
					}
				}
				if f.Kind == "Null check removed" {
					use := b.edits[factKey{k.owner, "member", f.Input}]
					if use.line > 0 {
						f.Member = f.Input + "." + use.fact.Operand
					}
				}
			}
			results = append(results, f)
			continue
		}
		if k.kind == "answer" && (testFile || checkKind(k.owner.name) != "authorization") {
			continue
		}
		rule := e.Rules[k.kind]
		if rule == nil || current.line == 0 || old.fact == current.fact {
			continue
		}
		// Deleting one entry from a multiline dependency list or a cleanup
		// return need not edit any surviving line. Validate the same hook
		// on both sides before using the old line as the navigation anchor.
		switch k.kind {
		case "webDependency", "webCleanup", "webSchedule":
			name := old.fact.Subject
			if k.kind == "webDependency" {
				name = old.fact.Operator
			}
			marker := factKey{k.owner, "hookIdentity", name}
			if a.edits[marker].line == 0 || b.edits[marker].line == 0 {
				continue
			}
		default:
			if right != nil && right[current.line] == 0 {
				continue
			}
		}
		if f, ok := rule(old.fact, current.fact); ok {
			f.OldLine, f.Line = old.line, current.line
			f.Owner = callOwner(k.owner)
			f.Subject = k.subject
			f.FactKind = k.kind
			f.Input = strings.SplitN(k.subject, "?", 2)[0]
			if k.kind == "errorResult" {
				if !discardEvidence(&f, a, b, old.fact) {
					continue
				}
				check := a.edits[factKey{k.owner, "checkedResult", old.fact.Operand}]
				if check.line > 0 && check.fact.Operator == k.subject {
					if bindings == nil {
						bindings = make(map[checkSite]int)
					}
					bindings[checkSite{f.Owner, old.fact.Operand, check.line}] = len(results)
				}
			}
			results = append(results, f)
		}
	}
	results = combineChecks(results, bindings)
	for i := range results {
		results[i].qualify()
	}
	slices.SortFunc(results, func(a, b Finding) int {
		if a.OldLine != b.OldLine {
			return a.OldLine - b.OldLine
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		if a.Kind != b.Kind {
			return strings.Compare(a.Kind, b.Kind)
		}
		return strings.Compare(a.Before, b.Before)
	})
	return results
}

type LogicPreview struct {
	Left  string     `json:"left"`
	Right string     `json:"right"`
	Rows  []LogicRow `json:"rows"`
}
type LogicRow struct {
	Left   bool `json:"left"`
	Right  bool `json:"right"`
	Before bool `json:"before"`
	After  bool `json:"after"`
}

func booleanChange(a, b Fact) (Finding, bool) {
	if a.Operand != b.Operand || a.Subject == a.Operand || a.Operator == b.Operator ||
		literal(a.Subject) || literal(a.Operand) {
		return Finding{}, false
	}
	p := &LogicPreview{Left: a.Subject, Right: a.Operand}
	for _, x := range []bool{false, true} {
		for _, y := range []bool{false, true} {
			value := func(op string) bool {
				if op == "&&" {
					return x && y
				}
				return x || y
			}
			p.Rows = append(p.Rows, LogicRow{x, y, value(a.Operator), value(b.Operator)})
		}
	}
	return Finding{Kind: "Boolean logic", Before: comparison(a), After: comparison(b), Logic: p}, true
}

func defaultChange(a, b Fact) (Finding, bool) {
	if a.Operator != b.Operator {
		return Finding{}, false
	}
	return Finding{Kind: "Default argument", Before: a.Subject + " = " + a.Operand, After: b.Subject + " = " + b.Operand,
		Parameter: b.Subject, WhatIf: &Scenario{b.Subject + " is omitted", "The default is " + a.Operand + ".", "The default is " + b.Operand + "."}}, true
}

func fallbackChange(a, b Fact) (Finding, bool) {
	if a.Operator == "" || b.Operator != "" {
		return Finding{}, false
	}
	missing := "nil"
	if a.Operator == "?:" {
		missing = "null"
	}
	return Finding{Kind: "Fallback removed", Before: comparison(a), After: b.Subject,
		WhatIf: &Scenario{a.Subject + " is " + missing, "The expression yields " + a.Operand + ".", "The expression yields " + missing + "."}}, true
}

func catchChange(a, b Fact) (Finding, bool) {
	if a.Operator != "throw" || b.Operator != "return" {
		return Finding{}, false
	}
	return Finding{Kind: "Catch returns", Before: "throw " + a.Operand, After: "return",
		WhatIf: &Scenario{"this catch block runs", "It rethrows the caught error.", "It returns without rethrowing."}}, true
}
