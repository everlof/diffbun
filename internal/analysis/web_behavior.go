package analysis

import (
	"cmp"
	"strings"
)

func (w *webFile) binary(n webNode) {
	a, b := n.at(0), n.at(1)
	left, right := a.path(), b.path()
	if left == "" {
		return
	}
	op := n.operator()
	if op == "" {
		return
	}
	if v := b.literal(); v != "" {
		right = v
	}
	if right == "" {
		return
	}
	// Anchor at the operator when it starts a continuation line.
	line := a.end
	if sep := n.text[len(a.text) : len(n.text)-len(b.text)]; strings.Contains(sep, "\n") && strings.HasPrefix(strings.TrimSpace(sep), op) {
		line += strings.Count(sep[:strings.Index(sep, op)], "\n")
	}
	switch {
	case relational(op) && (decimal(right) || b.path() != ""):
		w.emit(line, Fact{"comparison", left, op, right})
	case op == "&&" || op == "||":
		if b.path() != "" {
			w.emit(line, Fact{"logic", left, op, right})
		}
		if op == "||" {
			w.emit(line, Fact{"webCoalesce", left, op, right})
		}
	case op == "??":
		w.emit(line, Fact{"webCoalesce", left, op, right})
	case op == "==" || op == "===" || op == "!=" || op == "!==":
		if b.literal() != "" {
			w.emit(line, Fact{"webEquality", left, op, right})
		}
	}
}

func (w *webFile) member(n webNode) {
	obj, prop := n.at(0).path(), n.last().path()
	if obj == "" || prop == "" {
		return
	}
	op := "."
	if n.child("optional_chain").kind != "" {
		op = "?."
	}
	w.emit(n.last().line, Fact{"webAccess", obj, op, prop})
	if op == "." {
		w.emit(n.line, Fact{"member", obj, ".", prop})
	}
}

func (w *webFile) guard(n webNode) {
	cond, exit := n.at(0).unwrap(), n.at(1)
	if exit.kind == "statement_block" {
		exit = exit.last()
	}
	switch exit.kind {
	case "return_statement", "throw_statement":
		w.emit(n.line, webCheck(cond, exit))
		w.joined(n.line, cond, exit)
	case "continue_statement", "break_statement":
		// Only counted, so that rewriting an exit doesn't look like its removal.
		w.emit(n.line, Fact{Kind: "guard"})
	}
}

// Each side of an || still exits by itself, so joining two checks removes none.
func (w *webFile) joined(line int, cond, exit webNode) {
	if cond.kind != "binary_expression" || cond.operator() != "||" {
		return
	}
	for _, side := range cond.kids {
		side = side.unwrap()
		if f := webCheck(side, exit); f.Subject != "" {
			f.Kind = "joined"
			w.emit(line, f)
		}
		w.joined(line, side, exit)
	}
}

func webCheck(cond, exit webNode) Fact {
	f := Fact{Kind: "guard"}
	switch {
	case cond.kind == "unary_expression" && strings.HasPrefix(cond.text, "!") && cond.at(0).path() != "":
		f.Operand = cond.at(0).path()
		f.Operator = checkKind(f.Operand)
		f.Subject = "if (!" + f.Operand + ")"
	case cond.kind == "binary_expression" && (cond.operator() == "===" || cond.operator() == "==") && cond.at(0).path() != "" && cond.last().kind == "null":
		f.Operand = cond.at(0).path()
		f.Operator = "null"
		f.Subject = "if (" + f.Operand + " " + cond.operator() + " null)"
	}
	if f.Subject != "" {
		f.Subject += " { " + strings.TrimSuffix(exit.kind, "_statement") + " … }"
	}
	return f
}

func (w *webFile) promise(n webNode, scope webScope) {
	if id := n.at(0).path(); id != "" {
		w.emit(n.line, Fact{"webCall", id, cmp.Or(scope.wait, "call"), scope.handler})
	}
}

// What waits for a promise that child i of n produces: an await, or the
// caller. A chain and an array of promises pass on what waits for them.
func webWait(n, parent webNode, i int, wait string) string {
	switch n.kind {
	case "await_expression":
		return "await"
	case "return_statement", "arrow_function":
		return "returned"
	case "as_expression", "satisfies_expression", "non_null_expression":
		return wait
	case "ternary_expression":
		if i > 0 {
			return wait
		}
	case "binary_expression":
		if op := n.operator(); i == 1 && (op == "&&" || op == "||" || op == "??") {
			return wait
		}
	case "member_expression":
		switch n.last().text {
		case "then", "catch", "finally":
			return wait
		}
	case "call_expression":
		switch n.at(0).path() {
		case "Promise.all", "Promise.allSettled", "Promise.any", "Promise.race":
			return wait
		}
		if i == 0 && n.at(0).kind == "member_expression" {
			return wait
		}
	case "arguments":
		if n.at(i).kind == "array" {
			return wait
		}
	case "array":
		if parent.kind == "arguments" {
			return wait
		}
	}
	return ""
}

func webAwaitChange(a, b Fact) (Finding, bool) {
	call := a.Subject + "(…)"
	if a.Operator == "await" && b.Operator == "returned" && a.Operand == "catch" && b.Operand == "catch" {
		return Finding{Kind: "Await removed", Before: "try { await " + call + " } catch …", After: "try { return " + call + " } catch …", Confidence: Likely,
			Evidence: "A try block doesn't catch the rejection of a promise that it returns without await.",
			WhatIf:   &Scenario{a.Subject + " rejects", "The local catch receives the rejection.", "The promise is returned before it settles, so the caller receives the rejection."}}, true
	}
	if a.Operator == "await" && b.Operator == "call" {
		return Finding{Kind: "Await removed", Before: "await " + call, After: call, Confidence: Likely,
			Evidence: "The call is no longer directly awaited. A caller may still await its result.",
			WhatIf:   &Scenario{a.Subject + " returns a pending promise", "This expression waits for settlement.", "The expression now produces the promise itself."}}, true
	}
	if a.Operand == "catch" && b.Operand == "" && a.Operator == "await" && b.Operator != "call" {
		after := "await " + call
		if b.Operator == "returned" {
			after = "return " + call
		}
		return Finding{Kind: "Catch removed", Before: "try { await " + call + " } catch …", After: after,
			WhatIf: &Scenario{a.Subject + " rejects", "The local catch receives the rejection.", "Check how callers handle a rejected promise."}}, true
	}
	return Finding{}, false
}

func webAccessChange(a, b Fact) (Finding, bool) {
	if a.Operator != "?." || b.Operator != "." || a.Operand != b.Operand {
		return Finding{}, false
	}
	return Finding{Kind: "Optional chaining removed", Before: a.Subject + "?." + a.Operand, After: a.Subject + "." + a.Operand,
		WhatIf: &Scenario{a.Subject + " is null or undefined", "The optional chain yields undefined.", "Reading the property throws a TypeError."}}, true
}

func webCoalesceChange(a, b Fact) (Finding, bool) {
	if a.Operand != b.Operand || a.Operator == b.Operator {
		return Finding{}, false
	}
	result := func(f Fact) string {
		if f.Operator == "??" {
			return "Keeps the original value."
		}
		return "Evaluates the fallback " + f.Operand + "."
	}
	return Finding{Kind: "Fallback condition", Before: comparison(a), After: comparison(b),
		WhatIf: &Scenario{a.Subject + " is 0, false or an empty string", result(a), result(b)}}, true
}

func webEqualityChange(a, b Fact) (Finding, bool) {
	if a.Operand != b.Operand || a.Operator[0] != b.Operator[0] || a.Operator == b.Operator {
		return Finding{}, false
	}
	var sample string
	switch a.Operand {
	case "null":
		sample = "undefined"
	case "undefined":
		sample = "null"
	case "true":
		sample = "1"
	case "false", "''", `""`:
		sample = "0"
	default:
		if decimal(a.Operand) {
			sample = "\"" + a.Operand + "\""
		} else if len(a.Operand) > 2 && decimal(a.Operand[1:len(a.Operand)-1]) {
			sample = a.Operand[1 : len(a.Operand)-1]
		}
	}
	if sample == "" {
		return Finding{}, false
	}
	value := func(op string) string {
		if op == "==" || op == "!==" {
			return "The comparison is true."
		}
		return "The comparison is false."
	}
	return Finding{Kind: "Equality coercion", Before: comparison(a), After: comparison(b),
		WhatIf: &Scenario{a.Subject + " is " + sample, value(a.Operator), value(b.Operator)}}, true
}

func webRequired(a, b Fact) (Finding, bool) {
	if a.Operator != b.Operator || a.Operand != "optional" || b.Operand != "required" {
		return Finding{}, false
	}
	kind := "Required parameter"
	if a.Kind == "webProperty" {
		kind = "Required property"
	}
	return Finding{Kind: kind, Before: a.Subject + " (optional)", After: a.Subject + " (required)",
		WhatIf: &Scenario{a.Subject + " is omitted", "The declaration allowed omission.", "Callers must supply the field or argument to satisfy this declaration."}}, true
}

func webTypeChange(a, b Fact) (Finding, bool) {
	if a.Operator != b.Operator || a.Operand == b.Operand {
		return Finding{}, false
	}
	if a.Kind == "webAlias" {
		return Finding{Kind: "Type alias", Before: comparison(a), After: comparison(b)}, true
	}
	return Finding{Kind: "Property type", Before: a.Subject + ": " + a.Operand, After: b.Subject + ": " + b.Operand}, true
}

func webStateChange(a, b Fact) (Finding, bool) {
	return Finding{Kind: "Initial state", Before: comparison(a), After: comparison(b), Confidence: Likely,
		Evidence: "The literal passed to useState changed. Existing mounted instances can keep their state.",
		WhatIf:   &Scenario{"the component mounts", a.Subject + " starts as " + a.Operand + ".", b.Subject + " starts as " + b.Operand + "."}}, a.Operand != b.Operand
}
