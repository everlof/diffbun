package analysis

import (
	"context"
	"maps"
	"path"
	"slices"
	"strings"
)

// Mobile sources have no required compiler. Bind only unique, unqualified
// functions in the same folder and lexical scope, and keep paths tentative.
type mobileUnit struct {
	fn    *flowFunc
	scope string
	body  []mobileLine
}
type mobileLine struct {
	line   int
	tokens []string
}
type mobileKey struct{ dir, scope, name string }
type mobileReader struct {
	p              *FlowProgram
	names          map[mobileKey]Location
	unit           mobileUnit
	keyword, force string
	locals         map[string]bool
}

func mobileFlow(keyword, force, null string) *FlowAdapter {
	return &FlowAdapter{Null: null, Build: func(ctx context.Context, src Sources) *FlowProgram {
		m := mobileReader{p: newProgram(null, false), names: map[mobileKey]Location{}, keyword: keyword, force: force}
		m.p.partial = src.Partial
		var units []mobileUnit
		for _, file := range slices.Sorted(maps.Keys(src.Files)) {
			if ctx.Err() != nil {
				return nil
			}
			m.read(file, src.Files[file], &units)
		}
		for _, u := range units {
			if ctx.Err() != nil {
				return nil
			}
			m.unit = u
			m.locals = map[string]bool{}
			for _, p := range u.fn.params {
				m.locals[p.key] = true
			}
			u.fn.body = m.block(u.body, 0)
		}
		return m.p.finish()
	}}
}

func (m *mobileReader) read(file string, data []byte, units *[]mobileUnit) {
	snapshot, ok := mobileIndex(m.keyword, m.force)(data)
	if !ok {
		m.p.partial = true
		return
	}
	lines := [][]string{nil}
	var l lexer
	for row := range strings.SplitSeq(string(data), "\n") {
		lines = append(lines, l.scan(row, nil, m.force))
	}
	end := 0
	for _, f := range snapshot.Symbols.Functions {
		at := Location{file, f.Line}
		key := mobileKey{path.Dir(file), f.Scope, f.Name}
		if _, exists := m.names[key]; exists {
			m.names[key] = Location{}
		} else {
			m.names[key] = at
		}
		if f.Line <= end || f.End < f.Line || f.End >= len(lines) || f.End-f.Line > 256 || len(*units) >= 2048 {
			m.p.partial = true
			continue
		}
		end = f.End
		ts := lines[f.Line]
		start := slices.Index(ts, m.keyword)
		if start < 0 || start+2 >= len(ts) || ts[start+1] != f.Name {
			continue
		}
		ts = ts[start+2:]
		parts, ok := callParts(ts)
		if !ok || len(parts) != len(f.Params) {
			continue
		}
		fn := &flowFunc{at: at, name: f.Name}
		for i, p := range f.Params {
			part := parts[i]
			if eq := slices.Index(part, "="); eq >= 0 {
				part = part[:eq]
			}
			fn.params = append(fn.params, flowParam{p.Name, p.Name, p.Label, len(part) > 0 && part[len(part)-1] == "?", p.NamedOnly})
		}
		tail := ts[closingParen(ts)+1:]
		var body []mobileLine
		if open := slices.Index(tail, "{"); open >= 0 {
			for line := f.Line; line <= f.End; line++ {
				row := lines[line]
				if line == f.Line {
					row = tail[open+1:]
				}
				for i := 0; i < len(row); {
					n := slices.IndexFunc(row[i:], func(t string) bool { return t == "{" || t == "}" || t == ";" })
					if n < 0 {
						n = len(row) - i
					}
					if n > 0 {
						body = append(body, mobileLine{line, row[i : i+n]})
					}
					i += n
					if i < len(row) && row[i] != ";" {
						body = append(body, mobileLine{line, row[i : i+1]})
					}
					i++
				}
			}
			if len(body) == 0 || body[len(body)-1].tokens[0] != "}" {
				continue
			}
			body = body[:len(body)-1]
		} else if eq := slices.Index(tail, "="); eq >= 0 && m.keyword == "fun" {
			body = []mobileLine{{f.Line, append([]string{"return"}, tail[eq+1:]...)}}
		} else {
			continue
		}
		m.p.funcs[at] = fn
		*units = append(*units, mobileUnit{fn, f.Scope, body})
	}
}

func (m *mobileReader) block(lines []mobileLine, depth int) []flowStmt {
	stop := flowStmt{kind: "stop"}
	if depth > 12 || len(lines) > 512 {
		return []flowStmt{stop}
	}
	var out []flowStmt
	for i := 0; i < len(lines); i++ {
		row := lines[i]
		ts := row.tokens
		step := flowStmt{line: row.line, kind: "stop"}
		switch ts[0] {
		case "if", "guard":
			guard := ts[0] == "guard"
			cond := ts[1:]
			if guard && len(cond) > 1 && cond[len(cond)-1] == "else" {
				cond = cond[:len(cond)-1]
			}
			var inline []string
			if len(cond) > 0 && cond[0] == "(" {
				end := closingParen(cond)
				if end < 2 {
					return append(out, stop)
				}
				cond, inline = cond[1:end], cond[end+1:]
			}
			if len(cond) == 3 && name(cond[0]) && cond[2] == m.p.null && (cond[1] == "==" || cond[1] == "!=") {
				step.kind = "nil"
				if cond[1] == "!=" {
					step.kind = "non-nil"
				}
				step.expr = m.expr(cond[:1], row.line, 0)
			} else if guard && len(cond) == 2 && cond[0] == "let" {
				step.kind = "non-nil"
				step.expr = m.expr(cond[1:], row.line, 0)
			} else if len(cond) == 2 && cond[0] == "!" && name(cond[1]) {
				step.kind = "false"
				step.expr = m.expr(cond[1:], row.line, 0)
			} else if len(cond) > 1 {
				step.kind = "true"
				step.expr = m.expr(cond, row.line, 0)
			} else if len(cond) == 1 && name(cond[0]) {
				step.kind = "true"
				step.expr = m.expr(cond, row.line, 0)
			} else {
				return append(out, stop)
			}
			if len(inline) > 0 {
				step.yes = m.block([]mobileLine{{row.line, inline}}, depth+1)
			} else {
				close, ok := mobileBraces(lines, i+1)
				if !ok {
					return append(out, stop)
				}
				step.yes = m.block(lines[i+2:close], depth+1)
				i = close
			}
			if guard {
				step.no, step.yes = step.yes, nil
			}
			if !guard && i+1 < len(lines) && lines[i+1].tokens[0] == "else" {
				close, ok := mobileBraces(lines, i+2)
				if !ok || len(lines[i+1].tokens) != 1 {
					return append(out, stop)
				}
				step.no = m.block(lines[i+3:close], depth+1)
				i = close
			}
		case "do", "try":
			// A do/try with a handler marks an exception boundary. Normal
			// return-value flow cannot assume the handler was entered.
			if len(ts) == 1 && i+1 < len(lines) && lines[i+1].tokens[0] == "{" {
				end, ok := mobileBraces(lines, i+1)
				if !ok || end+1 >= len(lines) || lines[end+1].tokens[0] != "catch" {
					return append(out, stop)
				}
				step.kind = "handled"
				step.yes = m.block(lines[i+2:end], depth+1)
				step.line = lines[end+1].line
				return append(out, step)
			}
			step.kind = "expr"
			step.expr = m.expr(ts, row.line, 0)
		case "return", "throw":
			step.kind = "return"
			if ts[0] == "throw" {
				step.kind = "stop"
			} else if len(ts) > 1 {
				step.expr = m.expr(ts[1:], row.line, 0)
			}
		case "checkNotNull", "requireNotNull":
			if len(ts) == 4 && ts[1] == "(" && ts[3] == ")" {
				step.kind = "nil"
				step.expr = m.expr(ts[2:3], row.line, 0)
				step.yes = []flowStmt{stop}
			}
		default:
			if eq := slices.Index(ts, "="); eq == 1 || eq > 1 && (ts[0] == "let" || ts[0] == "var" || ts[0] == "val") {
				if eq+1 >= len(ts) {
					return append(out, stop)
				}
				key := ts[0]
				if ts[0] == "let" || ts[0] == "var" || ts[0] == "val" {
					key = ts[1]
					if m.locals[key] {
						return append(out, stop)
					}
					m.locals[key] = true
				} else if eq != 1 || !m.locals[key] {
					return append(out, stop)
				}
				step.kind = "set"
				step.key = key
				step.text = key
				rhs := ts[eq+1:]
				if len(rhs) >= 3 && rhs[1] == "?:" && rhs[2] == "return" {
					exit := flowStmt{kind: "return", line: row.line}
					if len(rhs) > 3 {
						exit.expr = m.expr(rhs[3:], row.line, 0)
					}
					rhs = rhs[:1]
					out = append(out, flowStmt{kind: "nil", line: row.line, expr: m.expr(rhs, row.line, 0), yes: []flowStmt{exit}})
				}
				step.expr = m.expr(rhs, row.line, 0)
			} else {
				step.kind = "expr"
				if m.keyword == "func" && depth == 0 && len(lines) == 1 {
					step.kind = "return"
				}
				step.expr = m.expr(ts, row.line, 0)
			}
		}
		out = append(out, step)
		if step.kind == "stop" || step.kind == "return" {
			break
		}
	}
	return out
}

func mobileBraces(lines []mobileLine, open int) (int, bool) {
	if open >= len(lines) || lines[open].tokens[0] != "{" {
		return 0, false
	}
	depth := 0
	for i := open; i < len(lines); i++ {
		switch lines[i].tokens[0] {
		case "{":
			depth++
		case "}":
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}

func (m *mobileReader) expr(ts []string, line, depth int) flowExpr {
	stop := flowExpr{kind: "stop"}
	if len(ts) == 0 || depth > 12 {
		return stop
	}
	id := ts[0]
	if id == "try" && m.keyword == "func" {
		prefix, n := "try", 1
		if len(ts) > 1 && (ts[1] == "!" || ts[1] == "?") {
			prefix += ts[1]
			n++
		}
		e := m.expr(ts[n:], line, depth+1)
		e.modifier = prefix
		return e
	}
	if src := mobileInput(ts, m.keyword); src != "" {
		if ts[1] == "(" && len(ts) == 3 || len(ts) > 4 && ts[3] == "(" && closingParen(ts[3:]) == len(ts)-4 || ts[1] == "." && ts[3] == "[" && ts[len(ts)-1] == "]" {
			return flowExpr{kind: "source", text: src, line: line}
		}
	}
	if len(ts) == 3 && (ts[1] == "&&" || ts[1] == "||" || ts[1] == "==" || ts[1] == "!=" || relational(ts[1])) {
		return flowExpr{kind: "predicate", text: ts[1], line: line, args: []flowExpr{m.expr(ts[:1], line, depth+1), m.expr(ts[2:], line, depth+1)}}
	}
	if len(ts) == 1 {
		switch id {
		case m.p.null:
			return flowExpr{kind: "nil", text: id}
		case "true", "false":
			return flowExpr{kind: id, text: id}
		}
		if literal(id) {
			return flowExpr{kind: "non-nil"}
		}
		if name(id) {
			return flowExpr{kind: "ref", key: id, text: id}
		}
		return stop
	}
	if len(ts) == 3 && name(id) && ts[1] == m.force && name(ts[2]) {
		return flowExpr{kind: "access", line: line, text: strings.Join(ts, ""), args: []flowExpr{m.expr(ts[:1], line, depth+1)}}
	}
	if !name(id) || m.locals[id] || ts[1] != "(" || closingParen(ts[1:]) != len(ts)-2 {
		return stop
	}
	parts, ok := callParts(ts[1:])
	if !ok {
		return stop
	}
	target := m.names[mobileKey{path.Dir(m.unit.fn.at.Path), m.unit.scope, id}]
	call := flowExpr{kind: "call", line: line, text: id + "(…)", target: target}
	if target.Line == 0 {
		call.kind = "boundary"
	}
	m.p.link(m.unit.fn.at, target)
	for _, part := range parts {
		var label string
		if len(part) >= 3 && name(part[0]) && (part[1] == ":" && m.keyword == "func" || part[1] == "=" && m.keyword == "fun") {
			label, part = part[0], part[2:]
		}
		arg := m.expr(part, line, depth+1)
		arg.label = label
		call.args = append(call.args, arg)
	}
	return call
}
