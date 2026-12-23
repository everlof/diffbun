package analysis

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Both languages use the same grammar and call graph. No tsconfig, package
// scripts, host imports or checkout contents are consulted here.
func webIndex(source []byte) (Snapshot, bool) {
	root, ok := parseWeb(source)
	if !ok {
		return Snapshot{}, false
	}
	w := webFile{Snapshot: Snapshot{Facts: Facts{}}, imports: map[string]string{}, modules: map[string]string{}, hooks: map[string]string{}, outer: map[string]bool{}}
	w.readImports(root)
	w.visit(root, webNode{}, webScope{})
	return w.Snapshot, true
}

type webFile struct {
	Snapshot
	imports map[string]string
	modules map[string]string
	hooks   map[string]string
	outer   map[string]bool // imports and declarations outside every function
}
type webScope struct {
	owner, class string
	anonymous    bool
	wait         string    // what waits for a promise in this place
	handler      string    // what receives its rejection
	bound        *webBound // the names of the enclosing component
}

func (w *webFile) emit(line int, f Fact) { w.Facts[line] = append(w.Facts[line], f) }

func (w *webFile) readImports(root webNode) {
	for _, stmt := range root.kids {
		if stmt.kind == "export_statement" {
			stmt = stmt.last()
		}
		switch stmt.kind {
		case "lexical_declaration", "variable_declaration":
			for _, d := range stmt.kids {
				webNames(d.at(0), w.outer)
			}
		case "function_declaration", "class_declaration", "enum_declaration":
			webNames(stmt.at(0), w.outer)
		}
		if stmt.kind != "import_statement" {
			continue
		}
		module := strings.Trim(stmt.last().text, "'\"")
		react := module == "react"
		if len(module) > 256 || !strings.HasPrefix(module, "./") && !strings.HasPrefix(module, "../") {
			module = ""
		}
		clause := stmt.child("import_clause")
		for _, spec := range clause.child("named_imports").kids {
			name, local := spec.at(0).path(), spec.last().path()
			if name == "" || local == "" {
				continue
			}
			w.outer[local] = true
			w.imports[local] = name
			w.modules[local] = module
			w.hooks[local] = ""
			if react {
				w.hooks[local] = name
			}
		}
		for _, item := range clause.kids {
			id := item.path()
			if item.kind == "namespace_import" {
				id = item.last().path()
			}
			if id != "" {
				w.outer[id] = true
				w.modules[id] = module
				w.hooks[id] = ""
				if react {
					w.hooks[id] = "React"
				}
			}
		}
	}
}

func webFunction(n webNode) bool {
	switch n.kind {
	case "function_declaration", "function_expression", "arrow_function", "method_definition", "generator_function_declaration":
		return true
	}
	return false
}

func (w *webFile) visit(n, parent webNode, scope webScope) {
	switch n.kind {
	case "parenthesized_expression":
		if len(n.kids) == 1 {
			w.visit(n.at(0), parent, scope)
		}
		return
	case "class_declaration":
		scope.class = n.at(0).path()
	case "type_alias_declaration", "interface_declaration":
		id := n.at(0).path()
		if id != "" {
			w.Symbols.Functions = append(w.Symbols.Functions, Symbol{Name: id, Line: n.line, End: n.end})
			w.contract(id, n.last())
			if n.kind == "type_alias_declaration" && (n.last().kind == "predefined_type" || n.last().kind == "type_identifier") {
				w.emit(n.last().line, Fact{"webAlias", id, "=", n.last().text})
			}
		}
		return
	case "import_statement", "type_annotation", "type_arguments", "type_parameters":
		return
	}
	if webFunction(n) {
		id := n.child("identifier").path()
		line := n.line
		if parent.kind == "variable_declarator" {
			id = parent.at(0).path()
			line = parent.line
		} else if n.kind == "arrow_function" || n.kind == "function_expression" {
			id = ""
		} else if n.kind == "method_definition" {
			id = n.child("property_identifier").path()
		}
		scope.anonymous = id == ""
		if id != "" {
			fn := Symbol{Name: id, Line: line, End: n.end, Scope: scope.class}
			w.parameters(n, &fn)
			w.Symbols.Functions = append(w.Symbols.Functions, fn)
			scope.owner = id
			scope.handler = ""
			scope.bound = &webBound{function: n}
		}
	}
	if !scope.anonymous {
		switch n.kind {
		case "binary_expression":
			w.binary(n)
		case "member_expression":
			w.member(n)
		case "if_statement":
			w.guard(n)
		case "return_statement":
			if len(n.kids) == 1 {
				recordBool(w.Facts, n.line, n.at(0).text)
			}
		case "call_expression":
			w.hook(n, parent, scope)
			w.promise(n, scope)
		case "jsx_element", "jsx_self_closing_element":
			w.renderCondition(n, parent)
		}
	}
	switch n.kind {
	case "call_expression":
		w.call(n)
	case "jsx_opening_element", "jsx_self_closing_element":
		w.jsx(n)
	}
	for i, c := range n.kids {
		child := scope
		child.wait = webWait(n, parent, i, scope.wait)
		if n.kind == "try_statement" && i == 0 && n.child("catch_clause").kind != "" {
			child.handler = "catch"
		} else if n.kind == "member_expression" && parent.kind == "call_expression" && n.last().text == "catch" {
			child.handler = ".catch"
		}
		w.visit(c, n, child)
	}
}

func (w *webFile) parameters(n webNode, fn *Symbol) {
	list := n.child("formal_parameters").kids
	if n.kind == "arrow_function" && len(list) == 0 && n.at(0).kind == "identifier" {
		fn.Params = []Parameter{{Name: n.at(0).path()}}
		return
	}
	for i, p := range list {
		param := p.at(0)
		id := param.path()
		typ := p.child("type_annotation").at(0)
		if i == 0 && typ.kind == "type_identifier" {
			ref := Symbol{Name: typ.text, Line: typ.line, End: typ.end, Module: w.modules[typ.text], Use: "Uses this parameter type"}
			if original := w.imports[typ.text]; original != "" {
				ref.Name = original
			}
			w.Symbols.Calls = append(w.Symbols.Calls, ref)
		}
		if i == 0 && typ.kind == "object_type" {
			w.contract(fn.Name, typ)
		}
		if param.kind == "object_pattern" {
			for _, prop := range param.kids {
				if name := prop.path(); name != "" {
					fn.Params = append(fn.Params, Parameter{Name: name, Label: name, NamedOnly: true})
				}
			}
			continue
		}
		fn.Params = append(fn.Params, Parameter{Name: id})
		if id == "" {
			continue
		}
		pos := strconv.Itoa(i)
		if def := p.last().literal(); def != "" && len(p.kids) > 1 {
			w.emit(p.line, Fact{"default", id, pos, def})
		} else if typ.kind != "" && p.last().kind == "type_annotation" {
			mode := "required"
			if p.kind == "optional_parameter" {
				mode = "optional"
			}
			w.emit(p.line, Fact{"webParameter", id, pos, mode})
		}
	}
	if r := n.child("type_annotation").at(0); r.path() != "" || r.kind == "predefined_type" {
		w.emit(r.line, Fact{"result", "return", "ts", r.text})
	}
}

func (w *webFile) contract(owner string, body webNode) {
	if body.kind != "object_type" && body.kind != "interface_body" {
		return
	}
	w.emit(body.line, Fact{"webContract", owner, "", ""})
	for _, p := range body.kids {
		id := p.at(0).path()
		if p.kind != "property_signature" || id == "" {
			continue
		}
		mode := "required"
		if strings.Contains(strings.SplitN(p.text, ":", 2)[0], "?") {
			mode = "optional"
		}
		w.emit(p.line, Fact{"webProperty", id, owner, mode})
		typ := p.child("type_annotation").at(0)
		if typ.kind == "predefined_type" || typ.kind == "type_identifier" {
			w.emit(p.line, Fact{"webType", id, owner, typ.text})
			if typ.kind == "type_identifier" {
				ref := Symbol{Name: typ.text, Line: typ.line, End: typ.end, Module: w.modules[typ.text], Use: "Uses this property type"}
				if original := w.imports[typ.text]; original != "" {
					ref.Name = original
				}
				w.Symbols.Calls = append(w.Symbols.Calls, ref)
			}
		}
	}
}

func (w *webFile) call(n webNode) {
	callee := n.at(0)
	name := callee.path()
	if name == "" {
		return
	}
	c := Symbol{Name: name, Line: n.line, End: n.end, Module: w.modules[name], Use: "Positional arguments"}
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		c.Scope, c.Name, c.Qualified = name[:i], name[i+1:], true
	} else if original := w.imports[name]; original != "" {
		c.Name = original
	}
	args := n.child("arguments")
	if args.kind != "" && len(args.kids) <= 32 {
		c.Labels = []string{}
		for _, arg := range args.kids {
			if arg.kind == "spread_element" {
				c.Labels, c.Arguments = nil, nil
				break
			}
			c.Arguments = append(c.Arguments, Argument{Value: argumentValue(arg.literal())})
		}
	}
	w.Symbols.Calls = append(w.Symbols.Calls, c)
}

func componentName(n webNode) string {
	id := n.at(0).path()
	r, _ := utf8.DecodeRuneInString(id)
	if !unicode.IsUpper(r) {
		return ""
	}
	return id
}

func (w *webFile) jsx(n webNode) {
	id := componentName(n)
	if id == "" {
		return
	}
	module := w.modules[id]
	if original := w.imports[id]; original != "" {
		id = original
	}
	c := Symbol{Name: id, Line: n.line, End: n.end, Module: module, Use: "Renders this component", Labels: []string{}}
	for _, attribute := range n.kids[1:] {
		key := attribute.at(0).path()
		if attribute.kind != "jsx_attribute" || key == "" || len(c.Labels) >= 48 {
			// A spread can provide or replace any prop.
			c.Labels, c.Arguments = nil, nil
			break
		}
		c.Labels = append(c.Labels, key)
		value := "true"
		if len(attribute.kids) > 1 {
			value = argumentValue(attribute.last().at(0).literal())
		}
		c.Arguments = append(c.Arguments, Argument{Label: key, Value: value})
	}
	w.Symbols.Calls = append(w.Symbols.Calls, c)
}
