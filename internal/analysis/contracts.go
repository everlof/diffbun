package analysis

import (
	"go/ast"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

// Only describe a declaration's explicit result types. Never infer types from
// the spelling of a returned value. Parameter names are kept for call matching.
func goContract(out Facts, fn *ast.FuncDecl, sym *Symbol, line func(token.Pos) int) {
	for _, field := range fn.Type.Params.List {
		if len(field.Names) == 0 {
			sym.Params = append(sym.Params, Parameter{})
			continue
		}
		for _, id := range field.Names {
			sym.Params = append(sym.Params, Parameter{Name: id.Name})
		}
	}
	results := fn.Type.Results
	if results == nil {
		return
	}
	var types []string
	for _, field := range results.List {
		typ := field.Type
		prefix := ""
		if p, ok := typ.(*ast.StarExpr); ok {
			prefix = "*"
			typ = p.X
		}
		name := goName(typ, 3)
		if name == "" {
			return
		}
		for range max(1, len(field.Names)) {
			types = append(types, prefix+name)
		}
	}
	if len(types) > 0 && len(types) <= 8 && line(results.Pos()) == line(results.End()) {
		n := line(results.Pos())
		out[n] = append(out[n], Fact{"result", "return", "go", strings.Join(types, ", ")})
	}
}

func goGuard(out Facts, x *ast.IfStmt, line int) {
	if x.Else != nil || len(x.Body.List) == 0 {
		return
	}
	if _, ok := x.Body.List[len(x.Body.List)-1].(*ast.ReturnStmt); !ok {
		return
	}
	// Count other early exits too: a rewritten check isn't necessarily removed.
	f := Fact{Kind: "guard"}
	switch c := x.Cond.(type) {
	case *ast.BinaryExpr:
		if c.Op != token.EQL && c.Op != token.NEQ {
			break
		}
		left, right := goName(c.X, 4), goName(c.Y, 4)
		if left == "nil" {
			left, right = right, left
		}
		if left == "" || right != "nil" {
			break
		}
		if c.Op == token.EQL {
			f.Operator = "nil"
		} else if errorName(left) {
			f.Operator = "error"
		} else {
			break
		}
		f.Operand = left
		f.Subject = "if " + left + " " + c.Op.String() + " nil { return … }"
	case *ast.UnaryExpr:
		if c.Op != token.NOT {
			break
		}
		who := goName(c.X, 4)
		if call, ok := c.X.(*ast.CallExpr); ok {
			who = goName(call.Fun, 4)
			if who != "" {
				who += "(…)"
			}
		}
		if who != "" {
			f.Subject = "if !" + who + " { return … }"
			f.Operand = who
			f.Operator = checkKind(who)
		}
	}
	out[line] = append(out[line], f)
}

func checkKind(name string) string {
	// Match a decision predicate, not an arbitrary mention in a receiver
	// or a presentation function such as showPermissionTooltip.
	lower := strings.ToLower(name[strings.LastIndexByte(name, '.')+1:])
	for _, part := range []string{"authorize", "authorise", "isauthorized", "isauthorised", "haspermission", "checkpermission", "isallowed", "authenticated", "isauthenticated", "isadmin", "canread", "canwrite", "canedit", "hasrole", "hasaccess", "isowner", "canaccess"} {
		if strings.HasPrefix(lower, part) {
			return "authorization"
		}
	}
	return "check"
}

type Parameter struct {
	Name, Label string
	NamedOnly   bool `json:",omitempty"`
}
type Argument struct{ Label, Value string }

// Split only complete, bounded argument lists. Ignore nested calls, closures
// and strings when mapping names. No inference from partial argument lists.
func callParts(tokens []string) ([][]string, bool) {
	if len(tokens) == 0 || tokens[0] != "(" {
		return nil, false
	}
	end := closingParen(tokens)
	if end < 0 {
		return nil, false
	}
	if end == 1 {
		return nil, true
	}
	var parts [][]string
	start, depth := 1, 0
	for i := 1; i <= end; i++ {
		switch tokens[i] {
		case "(", "[", "{":
			depth++
		case "]", "}", ")":
			if i < end {
				depth--
			}
		case "<", ">":
			return nil, false
		}
		if depth < 0 {
			return nil, false
		}
		if depth == 0 && (i == end || tokens[i] == ",") {
			if i == start || len(parts) >= 32 {
				return nil, false
			}
			parts = append(parts, tokens[start:i])
			start = i + 1
		}
	}
	return parts, depth == 0
}

func mobileContract(out Facts, sym *Symbol, ts []string, keyword string, line int) {
	parts, ok := callParts(ts)
	if !ok {
		return
	}
	for _, part := range parts {
		colon := slices.Index(part, ":")
		if colon != 1 && colon != 2 {
			sym.Params = nil
			break
		}
		if !name(part[colon-1]) {
			sym.Params = nil
			break
		}
		label := part[0]
		if label == "_" {
			label = ""
		}
		sym.Params = append(sym.Params, Parameter{Name: part[colon-1], Label: label, NamedOnly: keyword == "func" && label != ""})
	}
	tail := ts[closingParen(ts)+1:]
	if keyword == "func" {
		for len(tail) > 0 && (tail[0] == "async" || tail[0] == "throws" || tail[0] == "rethrows") {
			tail = tail[1:]
		}
	}
	if len(tail) < 2 || (keyword == "func" && tail[0] != "->") || (keyword == "fun" && tail[0] != ":") || !name(tail[1]) {
		return
	}
	typ := tail[1]
	tail = tail[2:]
	if len(tail) > 0 && tail[0] == "?" {
		typ += "?"
		tail = tail[1:]
	}
	if len(tail) > 0 && tail[0] != "{" && tail[0] != "=" {
		return
	}
	out[line] = append(out[line], Fact{"result", "return", keyword, typ})
}

func (s *statements) mobileGuards(out Facts, ts []string, line int, keyword string) {
	// An opening brace or the first return can be on the next nonempty
	// line. Keep the condition anchored to its own line across formatting.
	if len(s.condition) > 0 {
		cond, start := s.condition, s.conditionLine
		s.condition = nil
		s.earlyExit(out, start, cond, ts)
	}
	for i, t := range ts {
		rest := ts[i:]
		if keyword == "fun" && (t == "requireNotNull" || t == "checkNotNull") && len(rest) >= 4 && rest[1] == "(" && name(rest[2]) && rest[3] == ")" {
			out[line] = append(out[line], Fact{"guard", t + "(" + rest[2] + ")", "null", rest[2]})
		}
		if keyword == "fun" && t == "?:" && i > 0 && name(ts[i-1]) && (i < 2 || ts[i-2] != "." && ts[i-2] != "?.") && len(rest) > 1 && (rest[1] == "return" || rest[1] == "throw") {
			out[line] = append(out[line], Fact{"guard", ts[i-1] + " ?: " + rest[1] + " …", "null", ts[i-1]})
		}
		if keyword == "fun" && (t == "require" || t == "check") && len(rest) >= 4 && rest[1] == "(" && name(rest[2]) && checkKind(rest[2]) == "authorization" {
			end := closingParen(rest[1:])
			if end == 2 || end > 3 && rest[3] == "(" && closingParen(rest[3:]) == end-3 {
				out[line] = append(out[line], Fact{"guard", t + "(" + rest[2] + "…)", "authorization", rest[2]})
			}
		}
		if t != "if" || len(rest) < 4 {
			continue
		}
		rest = rest[1:]
		var cond []string
		if rest[0] == "(" {
			end := closingParen(rest)
			if end < 2 {
				continue
			}
			cond, rest = rest[1:end], rest[end+1:]
		} else {
			end := slices.Index(rest, "{")
			if end < 1 {
				continue
			}
			cond, rest = rest[:end], rest[end:]
		}
		s.earlyExit(out, line, cond, rest)
	}
}

func (s *statements) earlyExit(out Facts, line int, cond, rest []string) {
	if len(rest) > 0 && rest[0] == "{" {
		rest = rest[1:]
	}
	if len(rest) == 0 && len(cond) <= 48 {
		s.condition, s.conditionLine = slices.Clone(cond), line
		return
	}
	if len(rest) == 0 || rest[0] != "return" && rest[0] != "throw" {
		return
	}
	f := Fact{Kind: "guard"}
	if len(cond) == 3 && name(cond[0]) && cond[1] == "==" && (cond[2] == "null" || cond[2] == "nil") {
		f.Operator, f.Operand = cond[2], cond[0]
	} else if len(cond) >= 2 && cond[0] == "!" && name(cond[1]) && (len(cond) == 2 || cond[2] == "(" && closingParen(cond[2:]) == len(cond)-3) {
		f.Operand = cond[1]
		f.Operator = checkKind(f.Operand)
	}
	if f.Operator != "" {
		f.Subject = "if " + strings.Join(cond, " ") + " { " + rest[0] + " … }"
	}
	out[line] = append(out[line], f)
}

func guardRemoved(f *Finding, g Fact) {
	condition, old := "", "The check exits early."
	switch g.Operator {
	case "nil", "null":
		f.Kind = "Null check removed"
		condition = g.Operand + " is " + g.Operator
	case "error":
		f.Kind = "Error check removed"
		condition = g.Operand + " is non-nil"
	case "authorization":
		f.Kind = "Authorization check removed"
		condition = "the access check fails"
	case "check":
		condition = "the check fails"
	}
	if condition != "" {
		f.WhatIf = &Scenario{condition, old, "This exit is gone. Check the remaining paths."}
	}
}

func resultChange(a, b Fact) (Finding, bool) {
	if a.Operator != b.Operator || a.Operand == b.Operand {
		return Finding{}, false
	}
	f := Finding{Kind: "Return type", Before: a.Operand, After: b.Operand}
	if strings.HasSuffix(b.Operand, "?") && !strings.HasSuffix(a.Operand, "?") {
		f.WhatIf = &Scenario{"the result is missing", "The declared result was non-optional.", "Callers now need to handle a missing value."}
	}
	return f, true
}

func argumentValue(s string) string {
	if s == "nil" || s == "null" || s == "true" || s == "false" {
		return s
	}
	if _, err := strconv.ParseInt(s, 10, 32); err == nil && decimal(strings.TrimPrefix(s, "-")) {
		return s
	}
	return ""
}

func mobileArguments(ts []string) []Argument {
	parts, ok := callParts(ts)
	if !ok {
		return nil
	}
	var args []Argument
	for _, part := range parts {
		var a Argument
		if len(part) >= 3 && name(part[0]) && (part[1] == ":" || part[1] == "=") {
			a.Label = part[0]
			part = part[2:]
		}
		if len(part) == 1 {
			a.Value = argumentValue(part[0])
		} else if len(part) == 2 && part[0] == "-" {
			a.Value = argumentValue("-" + part[1])
		}
		args = append(args, a)
	}
	return args
}
