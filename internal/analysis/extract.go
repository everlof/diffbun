package analysis

import (
	"go/ast"
	"go/token"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

func relational(op string) bool { return op == "<" || op == ">" || op == "<=" || op == ">=" }

func goExpression(out Facts, expr *ast.BinaryExpr, line int) {
	op := expr.Op.String()
	if !relational(op) && op != "&&" && op != "||" {
		return
	}
	left := goName(expr.X, 8)
	right := goName(expr.Y, 8)
	if op == "&&" || op == "||" {
		if left != "" && right != "" {
			out[line] = append(out[line], Fact{"logic", left, op, right})
		}
		return
	}
	if lit, ok := expr.Y.(*ast.BasicLit); ok && lit.Kind == token.INT && decimal(lit.Value) {
		right = lit.Value
	}
	if left != "" && right != "" {
		out[line] = append(out[line], Fact{"comparison", left, expr.Op.String(), right})
	}
}

func goName(e ast.Expr, depth int) string {
	if depth == 0 {
		return ""
	}
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		if p := goName(x.X, depth-1); p != "" {
			return p + "." + x.Sel.Name
		}
	}
	return ""
}

func decimal(s string) bool {
	if s == "" || len(s) > 1 && s[0] == '0' {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func mobileExpressions(out Facts, tokens []string, i int, force string) {
	for j := 1; j < len(tokens)-1; j++ {
		op := tokens[j]
		if op == "." && name(tokens[j-1]) && name(tokens[j+1]) {
			out[i] = append(out[i], Fact{"member", tokens[j-1], ".", tokens[j+1]})
		}
		logic := op == "&&" || op == "||"
		if op != "?." && op != force && !relational(op) && !logic {
			continue
		}
		start := j - 1
		if !name(tokens[start]) {
			continue
		}
		for start >= 2 && tokens[start-1] == "." && name(tokens[start-2]) {
			start -= 2
		}
		left := strings.Join(tokens[start:j], "")
		right := tokens[j+1]
		if op == "?." || op == force {
			if name(right) {
				out[i] = append(out[i], Fact{"access", left, op, right})
				if op == "?." && (start == 0 || tokens[start-1] == "return" || tokens[start-1] == "=" || tokens[start-1] == "{") {
					tail := tokens[j+2:]
					f := Fact{"fallback", left + "?." + right, "", ""}
					if len(tail) >= 2 && (tail[0] == "??" || tail[0] == "?:") && literal(tail[1]) {
						f.Operator, f.Operand, tail = tail[0], tail[1], tail[2:]
					}
					if len(tail) == 0 || tail[0] == "}" || tail[0] == ";" {
						out[i] = append(out[i], f)
					}
				}
			}
			continue
		}
		if !name(right) && !decimal(right) {
			continue
		}
		if start > 0 {
			switch tokens[start-1] {
			case "if", "while", "return", "guard", "(", "&&", "||", "=", ",", "{", "!":
			default:
				continue
			}
		}
		if j+2 < len(tokens) {
			switch tokens[j+2] {
			case ")", "&&", "||", "{", "}", "else", ",", ";", "?", "->":
			default:
				continue
			}
		}
		if logic {
			if name(right) &&
				(start == 0 || !slices.Contains([]string{"!", "&&", "||"}, tokens[start-1])) &&
				(j+2 == len(tokens) || tokens[j+2] != "&&" && tokens[j+2] != "||") {
				out[i] = append(out[i], Fact{"logic", left, op, right})
			}
		} else {
			out[i] = append(out[i], Fact{"comparison", left, op, right})
		}
	}
}

func name(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return r == '_' || unicode.IsLetter(r)
}

type lexer struct {
	depth     int
	multiline bool
}

// Preserve simple quoted literals as a single opaque token. Ignore string
// interpolation and escaped or multiline values for literal comparisons.
func (l *lexer) scan(line string, tokens []string, force string) []string {
	for len(line) > 0 {
		if len(tokens) > 256 {
			return tokens
		}
		if l.multiline {
			end := strings.Index(line, "\"\"\"")
			if end < 0 {
				break
			}
			line = line[end+3:]
			l.multiline = false
			continue
		}
		if strings.HasPrefix(line, "/*") {
			l.depth++
			line = line[2:]
			continue
		}
		if l.depth > 0 {
			if strings.HasPrefix(line, "*/") {
				l.depth--
				line = line[2:]
			} else {
				line = line[1:]
			}
			continue
		}
		if strings.HasPrefix(line, "//") {
			break
		}
		if strings.HasPrefix(line, "\"\"\"") {
			l.multiline = true
			tokens = append(tokens, "#")
			line = line[3:]
			continue
		}
		c := line[0]
		if c == '"' || c == '\'' || c == 96 {
			start := line
			value := "#"
			line = line[1:]
			for len(line) > 0 {
				if line[0] == c {
					line = line[1:]
					if size := len(start) - len(line); c == '"' && size <= 100 && !strings.ContainsAny(start[:size], "\\$") {
						value = start[:size]
					}
					break
				}
				if line[0] == '\\' && len(line) > 1 {
					line = line[1:]
				}
				line = line[1:]
			}
			tokens = append(tokens, value)
			continue
		}
		if c <= ' ' {
			line = line[1:]
			continue
		}
		n := 0
		for n < len(line) {
			r, width := utf8.DecodeRuneInString(line[n:])
			if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				break
			}
			n += width
		}
		if n == 0 {
			n = 1
			for _, op := range []string{force, "?.", "??", "?:", "<=", ">=", "&&", "||", "->", "==", "!=", "<<", ">>"} {
				if strings.HasPrefix(line, op) {
					n = len(op)
					break
				}
			}
		}
		tokens = append(tokens, line[:n])
		line = line[n:]
	}
	return tokens
}
