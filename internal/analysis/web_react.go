package analysis

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// The name of React's own function, or "" for any other. One that isn't
// imported only counts in a component or in another hook.
func (w *webFile) hookName(name, owner string) string {
	if qualifier, method, qualified := strings.Cut(name, "."); qualified {
		origin, imported := w.hooks[qualifier]
		if imported && origin != "React" || !imported && qualifier != "React" {
			return ""
		}
		return method
	}
	if original, imported := w.hooks[name]; imported {
		return original
	}
	if r, _ := utf8.DecodeRuneInString(owner); !unicode.IsUpper(r) && !strings.HasPrefix(owner, "use") {
		return ""
	}
	return name
}

// The names that a component declares. React keeps a state setter, a dispatch
// function and a ref for as long as the component is mounted.
type webBound struct {
	function      webNode
	names, stable map[string]bool
}

// A dependency matters when a render can change it. A stable name can't
// change, and neither can one from outside the component.
func (w *webFile) reactive(name string, scope webScope) bool {
	b := scope.bound
	if b.names == nil {
		b.names, b.stable = map[string]bool{}, map[string]bool{}
		w.bind(b.function, scope.owner, b)
	}
	return !b.stable[name] && (b.names[name] || !w.outer[name])
}

func (w *webFile) bind(n webNode, owner string, b *webBound) {
	switch n.kind {
	case "variable_declarator":
		target, value := n.at(0), n.last().unwrap()
		webNames(target, b.names)
		if value.kind != "call_expression" {
			break
		}
		switch w.hookName(value.at(0).path(), owner) {
		case "useState", "useReducer":
			setter := target.at(1)
			if strings.HasPrefix(strings.TrimLeft(target.text, "[ \t\r\n"), ",") {
				setter = target.at(0)
			}
			if target.kind == "array_pattern" {
				b.stable[setter.path()] = true
			}
		case "useRef":
			b.stable[target.path()] = true
		}
	case "required_parameter", "optional_parameter", "arrow_function", "function_declaration", "class_declaration":
		webNames(n.at(0), b.names)
	}
	for _, kid := range n.kids {
		w.bind(kid, owner, b)
	}
}

// The names in a declaration, however deep it takes its value apart.
func webNames(n webNode, names map[string]bool) {
	switch n.kind {
	case "identifier", "type_identifier", "shorthand_property_identifier_pattern":
		names[n.text] = true
	case "pair_pattern":
		webNames(n.last(), names)
	case "assignment_pattern", "object_assignment_pattern":
		webNames(n.at(0), names)
	case "object_pattern", "array_pattern", "rest_pattern":
		for _, kid := range n.kids {
			webNames(kid, names)
		}
	}
}

func (w *webFile) hook(n, parent webNode, scope webScope) {
	name := n.at(0).path()
	if name == "" || scope.owner == "" {
		return
	}
	name = w.hookName(name, scope.owner)
	args := n.child("arguments")
	switch name {
	case "useState":
		binding := parent.at(0)
		if parent.kind == "variable_declarator" && binding.kind == "array_pattern" && len(args.kids) == 1 {
			id, value := binding.at(0).path(), args.at(0).literal()
			if id != "" && value != "" {
				w.emit(args.at(0).line, Fact{"webState", id, "=", value})
			}
		}
		return
	case "useEffect", "useLayoutEffect", "useMemo", "useCallback":
	default:
		return
	}
	// If two hooks have the same name in one owner, reordering them cannot
	// establish a match. The collector invalidates duplicate identities.
	w.emit(n.line, Fact{"hookIdentity", name, "", ""})
	callback := args.at(0)
	if !webFunction(callback) || len(args.kids) > 2 || name != "useCallback" && len(callback.child("formal_parameters").kids) > 0 {
		return
	}
	body := callback.last()
	// Match repeated hooks by a stable binding or the first direct call,
	// never ordinal position. Duplicate anchors still cancel each other.
	identity := name
	first := body
	if first.kind == "statement_block" {
		first = first.at(0)
	}
	if first.kind == "expression_statement" {
		first = first.at(0)
	}
	if parent.kind == "variable_declarator" && parent.at(0).path() != "" {
		identity += ":binding:" + parent.at(0).path()
	} else if first.kind == "call_expression" && first.at(0).path() != "" {
		identity += ":call:" + first.at(0).path()
	}
	if identity != name {
		w.emit(n.line, Fact{"hookIdentity", identity, "", ""})
	}
	isEffect := name == "useEffect" || name == "useLayoutEffect"
	if isEffect {
		if body.kind == "statement_block" {
			cleanup, line := "none", callback.line
			for _, stmt := range body.kids {
				if stmt.kind == "return_statement" {
					if !webFunction(stmt.at(0)) {
						cleanup = "unknown"
						break
					}
					cleanup, line = "function", stmt.line
				} else if stmt.kind != "expression_statement" && stmt.kind != "lexical_declaration" && stmt.kind != "variable_declaration" {
					cleanup = "unknown"
				}
			}
			if cleanup != "unknown" {
				w.emit(line, Fact{"webCleanup", name, "", cleanup})
			}
		}
	}
	deps := args.at(1)
	if deps.kind == "" && isEffect {
		w.emit(n.line, Fact{"webSchedule", name, "", "every"})
		return
	}
	if deps.kind != "array" || len(deps.kids) > 32 {
		return
	}
	if isEffect {
		w.emit(deps.line, Fact{"webSchedule", name, "", "array"})
	}
	listed := map[string]int{}
	roots := map[string]bool{}
	for _, dep := range deps.kids {
		id := dep.path()
		if id == "" || listed[id] != 0 {
			return
		}
		listed[id] = dep.line
		root, _, _ := strings.Cut(id, ".")
		roots[root] = true
	}
	reads := map[string]bool{}
	local := map[string]bool{}
	webReferences(callback, reads, local)
	if len(reads) > 128 || len(local) > 128 {
		return
	}
	for id := range reads {
		root, _, _ := strings.Cut(id, ".")
		if local[root] || !w.reactive(root, scope) {
			continue
		}
		mode, line := "absent", deps.line
		if at := listed[id]; at > 0 {
			mode, line = "listed", at
		} else if roots[root] {
			continue
		}
		w.emit(line, Fact{"webDependency", identity + " " + id, identity, mode})
	}
}

// Only count value references. A property key, literal, type, or a name
// redeclared in the callback is insufficient evidence of a captured value.
func webReferences(n webNode, reads, local map[string]bool) {
	if len(reads) > 128 || len(local) > 128 {
		return
	}
	switch n.kind {
	case "type_annotation", "type_arguments", "type_parameters":
		return
	case "variable_declarator", "required_parameter", "optional_parameter", "catch_clause", "function_declaration":
		if id := n.at(0).path(); id != "" {
			local[id] = true
		}
	case "arrow_function":
		if id := n.at(0).path(); id != "" {
			local[id] = true
		}
	case "shorthand_property_identifier_pattern":
		local[n.text] = true
	case "identifier", "shorthand_property_identifier", "member_expression":
		if id := n.path(); id != "" {
			reads[id] = true
		}
	}
	for _, kid := range n.kids {
		webReferences(kid, reads, local)
	}
}

func hookChange(a, b Fact) (Finding, bool) {
	if a.Operand == b.Operand {
		return Finding{}, false
	}
	switch a.Kind {
	case "webDependency":
		if b.Operand != "absent" {
			return Finding{}, false
		}
		name := strings.TrimPrefix(a.Subject, a.Operator+" ")
		hook, _, _ := strings.Cut(a.Operator, ":")
		kind := "Effect dependency removed"
		after := "This change alone no longer triggers the effect."
		if hook == "useMemo" || hook == "useCallback" {
			kind = "Memo dependency removed"
			after = "React may reuse a value or closure from an earlier render."
		}
		return Finding{Kind: kind, Removed: true, Confidence: Likely,
			Before: hook + " lists " + name, After: hook + " omits " + name,
			Evidence: "The callback still references " + name + ".",
			WhatIf:   &Scenario{"only " + name + " changes", "React compares the dependency on the next render.", after}}, true
	case "webSchedule":
		if b.Operand != "every" {
			return Finding{}, false
		}
		return Finding{Kind: "Effect runs after every render", Before: a.Subject + " with a dependency array", After: a.Subject + " without a dependency array", Removed: true,
			WhatIf: &Scenario{"the component renders with unchanged dependencies", "The effect can be skipped.", "The effect runs again after the commit."}}, true
	case "webCleanup":
		if b.Operand != "none" {
			return Finding{}, false
		}
		return Finding{Kind: "Effect cleanup removed", Removed: true, Confidence: Likely, Before: a.Subject + " returns a cleanup function", After: "No cleanup return in the effect",
			Evidence: "Check whether any subscription, timer or listener still needs disposal.",
			WhatIf:   &Scenario{"the component unmounts", "React calls the returned cleanup.", "This effect supplies no cleanup function."}}, true
	}
	return Finding{}, false
}

func (w *webFile) renderCondition(n, parent webNode) {
	tag := n
	if n.kind == "jsx_element" {
		tag = n.at(0)
	}
	id := componentName(tag)
	if id == "" {
		return
	}
	var guard string
	switch parent.kind {
	case "binary_expression":
		if parent.operator() != "&&" || parent.last().unwrap().kind != n.kind {
			return
		}
		guard = parent.at(0).path()
	case "ternary_expression":
		if parent.last().kind != "null" || parent.at(1).unwrap().kind != n.kind {
			return
		}
		guard = parent.at(0).path()
	case "return_statement", "jsx_expression", "arrow_function":
		w.emit(n.line, Fact{"webRender", id, "", ""})
		return
	}
	if guard != "" {
		w.emit(parent.line, Fact{"webRender", id, "", guard})
	}
}

func renderChange(a, b Fact) (Finding, bool) {
	if a.Operand == "" || b.Operand != "" {
		return Finding{}, false
	}
	tag := "<" + a.Subject + " />"
	return Finding{Kind: "Render condition removed", Before: a.Operand + " && " + tag, After: tag, Confidence: Likely,
		Evidence: "The inline condition is gone. An enclosing branch may still control rendering.",
		WhatIf:   &Scenario{a.Operand + " is false", "The expression skips the element.", "The expression now creates the element."}}, true
}
