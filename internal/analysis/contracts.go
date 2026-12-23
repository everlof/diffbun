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
	if len(x.Body.List) == 0 {
		return
	}
	// Count other early exits too: a rewritten check isn't necessarily removed.
	if exit := x.Body.List[len(x.Body.List)-1]; goReturns(exit) {
		out[line] = append(out[line], goCondition(x.Cond))
		goJoined(out, x.Cond, line)
	} else if goLeaves(exit) {
		out[line] = append(out[line], Fact{Kind: "guard"})
	}
}

// Each side of an || still exits by itself, so joining two checks removes none.
func goJoined(out Facts, cond ast.Expr, line int) {
	c, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok || c.Op != token.LOR {
		return
	}
	for _, side := range []ast.Expr{c.X, c.Y} {
		if f := goCondition(ast.Unparen(side)); f.Subject != "" {
			f.Kind = "joined"
			out[line] = append(out[line], f)
		}
		goJoined(out, side, line)
	}
}

func goCondition(cond ast.Expr) Fact {
	f := Fact{Kind: "guard"}
	switch c := cond.(type) {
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
	return f
}

func goReturns(stmt ast.Stmt) bool {
	_, ok := stmt.(*ast.ReturnStmt)
	return ok
}

// The other ways to skip what follows: a jump, or a call that doesn't return.
func goLeaves(stmt ast.Stmt) bool {
	switch x := stmt.(type) {
	case *ast.BranchStmt:
		return x.Tok != token.FALLTHROUGH
	case *ast.ExprStmt:
		if call, ok := x.X.(*ast.CallExpr); ok {
			name := goName(call.Fun, 3)
			switch name[strings.LastIndexByte(name, '.')+1:] {
			case "panic", "Panic", "Panicf", "Panicln", "Fatal", "Fatalf", "Fatalln", "FailNow", "Exit", "Goexit":
				return true
			}
		}
	}
	return false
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
	open := s.bodies[:0]
	for _, b := range s.bodies {
		b.fresh = true
		if !b.read(out, ts) {
			open = append(open, b)
		}
	}
	s.bodies = open
	// An opening brace or the first return can be on the next nonempty
	// line. Keep the condition anchored to its own line across formatting.
	if len(s.condition) > 0 {
		cond, start := s.condition, s.conditionLine
		s.condition = nil
		s.earlyExit(out, start, cond, ts, s.opened)
	}
	for i, t := range ts {
		rest := ts[i:]
		if keyword == "fun" && (t == "requireNotNull" || t == "checkNotNull") && len(rest) >= 4 && rest[1] == "(" && name(rest[2]) && rest[3] == ")" {
			out[line] = append(out[line], Fact{"guard", t + "(" + rest[2] + ")", "null", rest[2]})
		}
		if keyword == "fun" && t == "?:" {
			s.elvis(out, ts[:i], rest[1:], line)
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
		s.earlyExit(out, line, cond, rest, false)
	}
	if len(ts) > 0 {
		s.tail = append(s.tail[:0], ts[max(0, len(ts)-2):]...)
	}
}

// The fallback can start its own line, after the value that it replaces.
func (s *statements) elvis(out Facts, value, fallback []string, line int) {
	if len(value) == 0 {
		value = s.tail
	}
	n := len(value)
	if n == 0 || !name(value[n-1]) || n > 1 && (value[n-2] == "." || value[n-2] == "?.") || len(fallback) == 0 {
		return
	}
	switch exit := leaves(fallback); {
	case exit == "return" || exit == "throw":
		out[line] = append(out[line], Fact{"guard", value[n-1] + " ?: " + exit + " …", "null", value[n-1]})
	case exit != "" || fallback[0] == "run":
		out[line] = append(out[line], Fact{Kind: "guard"})
	}
}

// leaves names the statement that ts begins with, if it skips what follows.
func leaves(ts []string) string {
	switch ts[0] {
	case "return", "throw", "continue", "break":
		return ts[0]
	case "fatalError", "preconditionFailure", "error", "exitProcess":
		if len(ts) > 1 && ts[1] == "(" {
			return ts[0]
		}
	}
	return ""
}

// The block of an if that does something else before it leaves, such as
// logging. Only its last statement tells whether it's an early exit.
type guardBody struct {
	condition      []string
	line           int
	braces, parens int
	fresh          bool // the next token can begin a statement
	exit           string
}

func (b *guardBody) read(out Facts, ts []string) (closed bool) {
	for i, t := range ts {
		if b.fresh && b.braces == 1 && b.parens == 0 && name(t) && t != "else" {
			b.exit = leaves(ts[i:])
		}
		b.fresh = t == ";"
		switch t {
		case "{":
			b.braces++
		case "}":
			b.braces--
		case "(", "[":
			b.parens++
		case ")", "]":
			b.parens--
		}
		if b.braces == 0 {
			if b.exit != "" {
				out[b.line] = append(out[b.line], exitFacts(b.condition, b.exit)...)
			}
			return true
		}
	}
	return false
}

func (s *statements) earlyExit(out Facts, line int, cond, rest []string, opened bool) {
	if !opened && len(rest) > 0 && rest[0] == "{" {
		rest, opened = rest[1:], true
	}
	if len(rest) == 0 {
		if len(cond) <= 48 {
			s.condition, s.conditionLine, s.opened = slices.Clone(cond), line, opened
		}
		return
	}
	exit := leaves(rest)
	if exit == "return" || exit == "throw" || exit != "" && !opened {
		out[line] = append(out[line], exitFacts(cond, exit)...)
	} else if opened && len(cond) <= 48 && len(s.bodies) < 16 {
		b := guardBody{condition: slices.Clone(cond), line: line, braces: 1, fresh: true}
		if !b.read(out, rest) {
			s.bodies = append(s.bodies, b)
		}
	}
}

func exitFacts(cond []string, exit string) []Fact {
	facts := []Fact{exitFact(cond, exit)}
	for _, part := range joinedChecks(cond, ",", "||") {
		if f := exitFact(part, exit); f.Subject != "" {
			f.Kind = "joined"
			facts = append(facts, f)
		}
	}
	return facts
}

// joinedChecks splits a condition whose parts each decide by themselves. An
// operator that binds them in another way leaves it whole.
func joinedChecks(cond []string, other string, joins ...string) [][]string {
	var parts [][]string
	start, depth := 0, 0
	for i, t := range cond {
		switch t {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		}
		if depth == 0 && t == other {
			return nil
		}
		if depth == 0 && slices.Contains(joins, t) {
			parts = append(parts, cond[start:i])
			start = i + 1
		}
	}
	if start == 0 {
		return nil
	}
	return append(parts, cond[start:])
}

// predicate names what a check asks: a name or a path, called or not.
func predicate(ts []string) string {
	if len(ts) == 0 || !name(ts[0]) {
		return ""
	}
	n := 1
	for n+1 < len(ts) && ts[n] == "." && name(ts[n+1]) {
		n += 2
	}
	if n < len(ts) && (ts[n] != "(" || closingParen(ts[n:]) != len(ts)-n-1) {
		return ""
	}
	return strings.Join(ts[:n], "")
}

func exitFact(cond []string, exit string) Fact {
	f := Fact{Kind: "guard"}
	if exit != "return" && exit != "throw" {
		return f
	}
	if len(cond) == 3 && name(cond[0]) && cond[1] == "==" && (cond[2] == "null" || cond[2] == "nil") {
		f.Operator, f.Operand = cond[2], cond[0]
	} else if len(cond) >= 2 && cond[0] == "!" {
		if f.Operand = predicate(cond[1:]); f.Operand != "" {
			f.Operator = checkKind(f.Operand)
		}
	}
	if f.Operator != "" {
		f.Subject = "if " + strings.Join(cond, " ") + " { " + exit + " … }"
	}
	return f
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
