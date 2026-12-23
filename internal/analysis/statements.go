package analysis

import (
	"slices"
	"strings"
)

func literal(s string) bool {
	return decimal(s) || s == "true" || s == "false" || strings.HasPrefix(s, "\"")
}

// Limit defaults to simple typed parameters. The external Swift label is
// the one visible at the call site. Unlabelled arguments need type resolution.
func defaultArgument(out Facts, ts []string, eq, line int, keyword string) {
	if eq < 3 || eq+2 >= len(ts) || ts[eq-2] != ":" || !name(ts[eq-1]) ||
		!literal(ts[eq+1]) || (ts[eq+2] != "," && ts[eq+2] != ")") {
		return
	}
	i := eq - 3
	if keyword == "func" && i > 0 && name(ts[i-1]) {
		i--
	}
	label := ts[i]
	if !name(label) || label == "_" || i > 0 && ts[i-1] != "(" && ts[i-1] != "," {
		return
	}
	out[line] = append(out[line], Fact{"default", label, ts[eq-1], ts[eq+1]})
}

// Only a closed call with known labels can provide evidence of omission.
// Swift positional arguments cannot bind a labelled parameter. Kotlin's can.
func callLabels(args []string, keyword string) []string {
	if len(args) == 0 {
		return nil
	}
	if args[0] == ")" {
		return []string{}
	}
	separator := ":"
	if keyword == "fun" {
		separator = "="
	}
	labels := []string{}
	start, depth := 0, 0
	for i, t := range args {
		switch t {
		case "(", "[", "{":
			depth++
			continue
		case ")", "]", "}":
			if depth > 0 {
				depth--
				continue
			}
			if t != ")" {
				return nil
			}
		case ",":
			if depth != 0 {
				continue
			}
		default:
			continue
		}
		if i >= start+3 && name(args[start]) && args[start+1] == separator {
			labels = append(labels, args[start])
		} else if keyword == "fun" || i <= start {
			return nil
		}
		if t == ")" {
			return labels
		}
		start = i + 1
	}
	return nil
}

type statements struct {
	block         []string
	line, action  int
	slot          int
	prev          int
	condition     []string
	conditionLine int
	opened        bool // the block after that condition
	bodies        []guardBody
	tail          []string // the end of the previous line
}

func (s *statements) scan(out Facts, ts []string, line int, keyword string) {
	if ts[0] == "??" || ts[0] == "?:" {
		// Moving a fallback to its own line does not remove it.
		for i, f := range out[s.prev] {
			if f.Kind == "fallback" {
				out[s.prev][i] = Fact{}
			}
		}
	}
	s.prev = line
	for i, t := range ts {
		if t == "catch" || t == "guard" && keyword == "func" {
			s.block, s.line = []string{t}, line
			// Count even empty or complex blocks. A rewritten body does
			// not mean that the guard or handler was deleted.
			s.slot = len(out[line])
			out[line] = append(out[line], Fact{Kind: t})
		} else if len(s.block) > 0 {
			if t == "throw" || t == "return" {
				s.action = line
			}
			s.block = append(s.block, t)
			if t == "}" || len(s.block) > 48 {
				s.finish(out, keyword)
				s.block = nil
			}
		}
		if i+1 >= len(ts) || ts[i+1] != "(" {
			continue
		}
		if !strings.HasPrefix(t, "XCTAssert") && !strings.HasPrefix(t, "assert") {
			continue
		}
		if i > 0 && ts[i-1] == keyword {
			continue
		}
		text := t + "(…)"
		if n := closingParen(ts[i+1:]); n > 0 {
			if expr := strings.Join(ts[i:i+n+2], ""); len(expr) <= 160 && !strings.Contains(expr, "#") {
				text = expr
			}
		}
		out[line] = append(out[line], Fact{"assertion", text, "", ""})
	}
}

func closingParen(tokens []string) int {
	depth := 0
	for i, t := range tokens {
		switch t {
		case "(":
			depth++
		case ")":
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func (s *statements) finish(out Facts, keyword string) {
	b := s.block
	open := slices.Index(b, "{")
	if open < 1 || open+2 >= len(b) || b[len(b)-1] != "}" {
		return
	}
	if b[0] == "guard" {
		if open < 3 || b[open-1] != "else" || b[open+1] != "return" && b[open+1] != "throw" {
			return
		}
		expr := strings.Join(b[1:open-1], " ")
		if len(expr) > 140 || strings.Contains(expr, "#") {
			return
		}
		if slices.Contains(b[open+1:], "{") {
			return
		}
		exit := b[open+1]
		if open+3 < len(b) {
			exit += " …"
		}
		cond := b[1 : open-1]
		out[s.line][s.slot] = guardFact("guard", cond, exit)
		for _, part := range joinedChecks(cond, "||", ",", "&&") {
			out[s.line] = append(out[s.line], guardFact("joined", part, exit))
		}
		return
	}
	variable := "error"
	if keyword == "fun" {
		if open != 6 || b[1] != "(" || !name(b[2]) || b[3] != ":" || !name(b[4]) || b[5] != ")" {
			return
		}
		variable = b[2]
	} else if open != 1 {
		return
	}
	body := b[open+1 : len(b)-1]
	if slices.Equal(body, []string{"throw", variable}) || slices.Equal(body, []string{"return"}) {
		out[s.line][s.slot] = Fact{}
		out[s.action] = append(out[s.action], Fact{"catch", strings.Join(b[:open], " "), body[0], variable})
	}
}

func guardFact(kind string, cond []string, exit string) Fact {
	expr := strings.Join(cond, " ")
	f := Fact{Kind: kind, Subject: "guard " + expr + " else { " + exit + " }"}
	switch {
	case len(cond) == 3 && cond[1] == "!=" && cond[2] == "nil":
		f.Operator, f.Operand = "nil", cond[0]
	case (len(cond) == 2 || len(cond) == 4 && cond[2] == "=") && cond[0] == "let":
		f.Operator, f.Operand = "nil", cond[len(cond)-1]
	case checkKind(expr) == "authorization", checkKind(predicate(cond)) == "authorization":
		f.Operator = "authorization"
		if len(cond) == 1 {
			f.Operand = cond[0]
		}
	}
	return f
}
