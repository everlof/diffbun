package analysis

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"slices"
	"strconv"
	"strings"
)

func contractLine(line string) bool {
	return strings.Contains(line, "func ") || strings.Contains(line, "fun ") || strings.Contains(line, "if ") || strings.Contains(line, "if(") || strings.Contains(line, "NotNull(")
}

func callOwner(o ownerKey) string {
	if o.scope == "" {
		return o.name
	}
	return o.scope + "." + o.name
}

func goCall(c *Symbol, x *ast.CallExpr, parent ast.Node) {
	if len(x.Args) <= 32 && x.Ellipsis == token.NoPos {
		for _, arg := range x.Args {
			text := ""
			switch v := arg.(type) {
			case *ast.Ident:
				text = v.Name
			case *ast.BasicLit:
				text = v.Value
			case *ast.UnaryExpr:
				if n, ok := v.X.(*ast.BasicLit); ok && v.Op == token.SUB {
					text = "-" + n.Value
				}
			}
			c.Arguments = append(c.Arguments, Argument{Value: argumentValue(text)})
		}
	}
	switch p := parent.(type) {
	case *ast.ReturnStmt:
		c.Use = "Returns the result"
	case *ast.SelectorExpr:
		c.Use = "Accesses ." + p.Sel.Name + " on the result"
	case *ast.AssignStmt:
		c.Use = "Assigns the result"
		if len(p.Rhs) == 1 && len(p.Lhs) > 1 {
			if id, ok := p.Lhs[len(p.Lhs)-1].(*ast.Ident); ok && id.Name == "_" {
				c.Use = "Discards the last return value"
			}
		}
	case *ast.ExprStmt:
		c.Use = "Discards the result"
	case *ast.CallExpr:
		c.Use = "Passes the result to another call"
	case *ast.IfStmt:
		c.Use = "Tests the result"
	case *ast.IndexExpr:
		c.Use = "Indexes or uses the result as an index"
	}
}

func mobileCall(c *Symbol, out Facts, ts []string, i int, keyword string, line int) {
	end := closingParen(ts[i:])
	if end < 0 {
		return
	}
	start := i - 1
	for start >= 2 && (ts[start-1] == "." || ts[start-1] == "?.") && name(ts[start-2]) {
		start -= 2
	}
	if start > 0 {
		switch ts[start-1] {
		case "return":
			c.Use = "Returns the result"
		case "=":
			c.Use = "Assigns the result"
		case "try":
			c.Use = "Uses try"
		case "?", "!":
			if start >= 2 && ts[start-2] == "try" {
				c.Use = "Uses try" + ts[start-1]
			}
		}
	}
	if i+end+2 < len(ts) && slices.Contains([]string{".", "?.", "!.", "!!."}, ts[i+end+1]) && name(ts[i+end+2]) {
		c.Use = "Uses " + ts[i+end+1] + ts[i+end+2] + " on the result"
	}
	if keyword == "func" && start > 0 {
		j := start - 1
		suffix := ""
		if ts[j] == "?" || ts[j] == "!" {
			suffix = ts[j]
			j--
		}
		if j >= 0 && ts[j] == "try" {
			out[line] = append(out[line], Fact{"try", strings.Join(ts[start:i], ""), suffix, ""})
		}
	}
}

func tryChange(a, b Fact) (Finding, bool) {
	if a.Operator != "?" || b.Operator == "?" {
		return Finding{}, false
	}
	now := "The error leaves this expression. Check for an enclosing catch or a throwing caller."
	if b.Operator == "!" {
		now = "A throwing call traps here."
	}
	return Finding{Kind: "Error handling", Before: "try? " + a.Subject + "(…)", After: "try" + b.Operator + " " + b.Subject + "(…)", WhatIf: &Scenario{a.Subject + " throws", "The expression produces nil.", now}}, true
}

// Only annotate literal inputs tied to a known parameter. Unknown positions
// and unresolved overloads remain possible calls, never runtime claims.
func (f Finding) ExplainCall(params []Parameter, call Symbol) string {
	switch f.Kind {
	case "Default argument":
		if call.Use == "Positional arguments" && call.Labels != nil {
			for i, p := range params {
				if p.Name == f.Parameter && i >= len(call.Arguments) {
					return "Omits " + f.Parameter + " and may use the new default"
				}
			}
		}
	case "Required parameter":
		if call.Labels != nil && call.Use == "Positional arguments" {
			for i, p := range params {
				if p.Name == f.Subject && i >= len(call.Arguments) {
					return "Omits required parameter " + f.Subject
				}
			}
		}
	case "Required property", "Property type", "Type alias":
		if call.Use == "Renders this component" && f.Kind == "Required property" && call.Labels != nil && f.Subject != "children" && !slices.Contains(call.Labels, f.Subject) {
			return "Omits required prop " + f.Subject
		}
		return call.Use
	case "Effect dependency removed", "Memo dependency removed", "Effect cleanup removed", "Effect runs after every render", "Render condition removed", "Initial state":
		return call.Use
	case "Return type", "Error handling", "Error check removed", "Catch returns", "Catch removed":
		return call.Use
	case "Authorization check removed":
		return "May reach the changed access check"
	}
	var value string
	for i, p := range params {
		if p.Name == "" || p.Name != f.Input {
			continue
		}
		for j, arg := range call.Arguments {
			if (arg.Label != "" && arg.Label == p.Label) || (!p.NamedOnly && arg.Label == "" && i == j) {
				value = arg.Value
				break
			}
		}
	}
	if value == "" {
		return ""
	}
	if value == "nil" || value == "null" {
		if f.Kind == "Null check removed" || f.Kind == "Forced access" || f.Kind == "Fallback removed" || f.Kind == "Optional chaining removed" {
			return "Passes " + value + " for " + f.Input
		}
		return ""
	}
	if n, err := strconv.ParseInt(value, 10, 32); err == nil {
		if len(f.Cases) > 0 {
			index, _ := slices.BinarySearchFunc(f.Cases, n, func(c Case, v int64) int { return cmp.Compare(c.Input, v) })
			if index >= len(f.Cases) || index > 0 && f.Cases[index].Input != n {
				index--
			}
			c := f.Cases[index]
			if c.Before != c.After {
				return fmt.Sprintf("Passes %s = %s · predicate %t → %t", f.Input, value, c.Before, c.After)
			}
		}
	}
	return ""
}
