package analysis

import (
	"go/ast"
	"slices"
	"strconv"
	"strings"
)

// Source spelling is evidence of a possible external read, not a verdict
// about validation. Keep literal keys, request data and argument text out.
func sourceCandidate(line string) bool {
	for _, part := range []string{"FormValue", "Query(", "Header.Get", "os.Args", "readLine", "readln", "getStringExtra", "CommandLine.arguments"} {
		if strings.Contains(line, part) {
			return true
		}
	}
	return false
}

func goInput(expr ast.Expr) string {
	switch x := expr.(type) {
	case *ast.IndexExpr:
		if goName(x.X, 2) == "os.Args" {
			return "os.Args"
		}
	case *ast.CallExpr:
		sel, ok := x.Fun.(*ast.SelectorExpr)
		if !ok || len(x.Args) != 1 {
			return ""
		}
		switch sel.Sel.Name {
		case "FormValue", "PostFormValue":
			if _, ok := sel.X.(*ast.Ident); ok {
				return sel.Sel.Name
			}
		case "Get":
			if strings.HasSuffix(goName(sel.X, 3), ".Header") {
				return "Header.Get"
			}
			if call, ok := sel.X.(*ast.CallExpr); ok && len(call.Args) == 0 && strings.HasSuffix(goName(call.Fun, 4), ".URL.Query") {
				return "URL.Query().Get"
			}
		}
	}
	return ""
}

func mobileInput(ts []string, keyword string) string {
	if len(ts) >= 3 && ts[1] == "(" && ts[2] == ")" && (ts[0] == "readLine" || keyword == "fun" && ts[0] == "readln") {
		return ts[0]
	}
	if len(ts) >= 4 && ts[1] == "." {
		if keyword == "func" && ts[0] == "CommandLine" && ts[2] == "arguments" && ts[3] == "[" {
			return "CommandLine.arguments"
		}
		if keyword == "fun" && ts[0] == "intent" && ts[2] == "getStringExtra" && ts[3] == "(" {
			return "intent.getStringExtra"
		}
	}
	return ""
}

func mobileOrigins(out Facts, ts []string, line int, keyword string) {
	for i, t := range ts {
		if i > 0 && (ts[i-1] == keyword || ts[i-1] == "." || ts[i-1] == "?.") {
			continue
		}
		if src := mobileInput(ts[i:], keyword); src != "" {
			out[line] = append(out[line], Fact{"input", src, "", ""})
		}
		if t == "return" && i+1 < len(ts) && (i+2 == len(ts) || ts[i+2] == "}" || ts[i+2] == ";") {
			recordBool(out, line, ts[i+1])
		}
	}
	// Kotlin expression body or a Swift single-expression function.
	if len(ts) > 3 && slices.Contains(ts, keyword) {
		n := len(ts)
		if ts[n-2] == "=" {
			recordBool(out, line, ts[n-1])
		}
		if ts[n-3] == "{" && ts[n-1] == "}" {
			recordBool(out, line, ts[n-2])
		}
	}
}

func recordBool(out Facts, line int, value string) {
	if value == "true" || value == "false" {
		out[line] = append(out[line], Fact{"answer", "return", "", value})
	}
}

func errorName(s string) bool {
	s = strings.ToLower(s)
	return strings.HasSuffix(s, "err") || strings.HasSuffix(s, "error")
}

// Match the same called function and result position on both sides.
// A blank result alone doesn't establish that the call returns an error.
func resultBinding(out Facts, x *ast.AssignStmt, line int) {
	if len(x.Rhs) != 1 || len(x.Lhs) == 0 || len(x.Lhs) > 8 {
		return
	}
	call, ok := x.Rhs[0].(*ast.CallExpr)
	if !ok {
		return
	}
	name := goName(call.Fun, 4)
	id, ok := x.Lhs[len(x.Lhs)-1].(*ast.Ident)
	if !ok || name == "" || id.Name != "_" && !errorName(id.Name) {
		return
	}
	out[line] = append(out[line], Fact{"errorResult", name, strconv.Itoa(len(x.Lhs)), id.Name})
}

func discardChange(a, b Fact) (Finding, bool) {
	if a.Operand == "_" || b.Operand != "_" || a.Operator != b.Operator {
		return Finding{}, false
	}
	return Finding{Kind: "Error result discarded", Before: "Last result of " + a.Subject + "(…) → " + a.Operand, After: "Last result of " + b.Subject + "(…) → _",
		WhatIf: &Scenario{a.Subject + " returns an error", "The last result was bound to " + a.Operand + ".", "The caller discards that result. Check whether failures still reach the caller."}}, true
}

func answerChange(a, b Fact) (Finding, bool) {
	return Finding{Kind: "Authorization decision", Before: "return " + a.Operand, After: "return " + b.Operand}, a.Operand != b.Operand
}

// ReviewFlow is independent of the language adapter. Only the local review
// can ask for supporting context outside the edited lines.
func (f Finding) ReviewFlow() string {
	switch f.Kind {
	case "Authorization check removed", "Authorization decision":
		return "decision"
	case "Boolean logic":
		if checkKind(f.Owner) == "authorization" || checkKind(f.Subject) == "authorization" {
			return "decision"
		}
	case "External input":
		return "input"
	case "Error check removed", "Error handling", "Error result discarded", "Catch returns", "Catch removed":
		return "error"
	}
	return ""
}
