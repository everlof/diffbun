package analysis

import "strings"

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
	if len(n.kids) != 2 {
		return
	}
	cond, exit := n.at(0).unwrap(), n.at(1)
	if exit.kind == "statement_block" {
		exit = exit.last()
	}
	if exit.kind != "return_statement" && exit.kind != "throw_statement" {
		return
	}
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
	w.emit(n.line, f)
}

func (w *webFile) promise(n, parent webNode, caught bool) {
	id := n.at(0).path()
	if id == "" {
		return
	}
	mode := "call"
	if parent.kind == "await_expression" {
		mode = "await"
	}
	protection := ""
	if caught {
		protection = "catch"
	}
	w.emit(n.line, Fact{"webCall", id, mode, protection})
}

func webAwaitChange(a, b Fact) (Finding, bool) {
	call := a.Subject + "(…)"
	if a.Operator == "await" && b.Operator == "call" {
		return Finding{Kind: "Await removed", Before: "await " + call, After: call, Confidence: Likely,
			Evidence: "The call is no longer directly awaited. A caller may still await its result.",
			WhatIf:   &Scenario{a.Subject + " returns a pending promise", "This expression waits for settlement.", "The expression now produces the promise itself."}}, true
	}
	if a.Operand == "catch" && b.Operand == "" && a.Operator == "await" && b.Operator == "await" {
		return Finding{Kind: "Catch removed", Before: "try { await " + call + " } catch …", After: "await " + call,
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
