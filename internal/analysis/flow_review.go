package analysis

import (
	"context"
	"slices"
)

// TraceReview follows a changed decision, external read or error. Unlike
// the nil interpreter, a use trace describes consumers without evaluating
// the value. Branches end the trace. Calls return to their own call site.
func (p *FlowProgram) TraceReview(ctx context.Context, at Location, finding Finding, anchor int) FlowResult {
	if p == nil || p.funcs[at] == nil {
		return FlowResult{Unavailable: true, Partial: true}
	}
	r := useTrace{ctx: ctx, p: p, result: FlowResult{Typed: p.typed, Partial: p.partial}, mode: finding.ReviewFlow(), budget: 16000}
	fn := p.funcs[at]
	switch finding.Kind {
	case "Authorization check removed":
		r.removed(fn, finding, anchor)
	case "Error check removed":
		r.errorCheck(fn, finding, anchor)
	case "Catch removed":
		r.escape(fn, trail{}.add(fn, fn.at.Line, "If an error escapes "+fn.name+" after the catch was removed"))
	case "Catch returns":
		r.entries(fn, trail{}.add(fn, finding.Line, "The catch returns here instead of rethrowing"), -1)
	default:
		r.start(fn, fn.body, finding, 0)
	}
	if len(r.result.Paths) == 0 {
		r.result.Partial = true
	}
	return r.result
}

type useTrace struct {
	ctx    context.Context
	p      *FlowProgram
	mode   string
	budget int
	result FlowResult
}

type trail []ValueStep

func (t trail) add(fn *flowFunc, line int, detail string) trail {
	return append(t[:len(t):len(t)], ValueStep{fn.at.Path, line, detail})
}

func (r *useTrace) more(t trail) bool {
	r.budget--
	if r.budget <= 0 || len(t) >= 24 || len(r.result.Paths) >= 4 || r.ctx.Err() != nil {
		r.result.Partial = true
		return false
	}
	return true
}

func (r *useTrace) record(t trail) {
	if len(t) == 0 || len(r.result.Paths) >= 4 || r.ctx.Err() != nil {
		return
	}
	for _, path := range r.result.Paths {
		if slices.Equal(path.Steps, t) {
			return
		}
	}
	r.result.Paths = append(r.result.Paths, ValuePath{Steps: t})
}

func (r *useTrace) end(t trail) {
	r.result.Partial = true
	r.record(t)
}

// A site represents one statement in its own lexical block. Only the
// straight-line remainder of that block can consume an assignment.
type useSite struct {
	fn         *flowFunc
	list       []flowStmt
	i, handler int
	back       *useSite
}

func (s useSite) stmt() flowStmt { return s.list[s.i] }

func (r *useTrace) start(fn *flowFunc, list []flowStmt, f Finding, handler int) {
	for i, s := range list {
		if !r.more(nil) {
			return
		}
		site := useSite{fn, list, i, handler, nil}
		if s.kind == "handled" {
			r.start(fn, s.yes, f, s.line)
			continue
		}
		if s.line != f.Line && s.expr.line != f.Line {
			continue
		}
		switch f.Kind {
		case "External input":
			t := trail{}.add(fn, f.Line, "Possible external read from "+f.Subject)
			r.use(site, t, func(e flowExpr) bool { return e.kind == "source" && e.text == f.Subject && e.line == f.Line })
		case "Authorization decision", "Boolean logic":
			if f.Kind == "Authorization decision" && (s.kind != "return" || s.expr.kind != "true" && s.expr.kind != "false") {
				continue
			}
			if f.Kind == "Boolean logic" && s.expr.kind != "predicate" {
				continue
			}
			t := trail{}.add(fn, f.Line, fn.name+" computes the changed decision")
			r.consume(site, t)
		case "Error result discarded":
			discarded := s.kind == "multi" && s.text == "_" || s.kind == "discard"
			if !discarded || s.expr.key != f.Subject {
				continue
			}
			t := trail{}
			if dst := r.p.funcs[s.expr.target]; dst != nil {
				detail := dst.name + " declares the last result"
				if dst.lastError {
					detail = dst.name + " declares error as its last result"
				}
				t = t.add(dst, dst.at.Line, detail)
			}
			t = t.add(fn, s.line, fn.name+" discards the last result of "+s.expr.text)
			r.entries(fn, t, -1)
		case "Error handling":
			if s.expr.modifier == "" {
				continue
			}
			t := trail{}.add(fn, f.Line, "If "+f.Subject+" throws")
			r.throwSite(site, t)
		}
	}
}

// Local names are keyed by declaration in Go. Never carry a value past
// reassignment, an opaque statement, an early exit or an unresolved branch.
func (r *useTrace) follow(site useSite, key string, t trail) {
	if key == "" {
		r.end(t)
		return
	}
	for i := site.i + 1; i < len(site.list); i++ {
		if !r.more(t) {
			return
		}
		site.i = i
		s := site.stmt()
		if s.expr.kind == "stop" {
			r.end(t)
			return
		}
		if r.use(site, t, func(e flowExpr) bool { return e.kind == "ref" && e.key == key }) {
			return
		}
		switch s.kind {
		case "set", "multi":
			if s.key == key {
				r.record(t.add(site.fn, s.line, s.text+" is reassigned"))
				return
			}
		case "return", "returnLast":
			r.record(t.add(site.fn, s.line, site.fn.name+" returns a different result"))
			return
		case "expr", "discard":
			// A statement with no reference to this binding.
		default:
			r.end(t)
			return
		}
	}
	r.record(t)
}

// Match direct values or a single use inside a call, predicate or access.
// Preserve the argument position or explicit label across a call boundary.
func (r *useTrace) use(site useSite, t trail, match func(flowExpr) bool) bool {
	s := site.stmt()
	e := s.expr
	if match(e) {
		r.consume(site, t)
		return true
	}
	for i, a := range e.args {
		if !match(a) {
			continue
		}
		switch e.kind {
		case "predicate":
			r.record(t.add(site.fn, s.line, site.fn.name+" tests the value with "+e.text))
		case "access":
			r.record(t.add(site.fn, s.line, site.fn.name+" uses the value in "+e.text))
		case "call", "boundary":
			t = t.add(site.fn, s.line, site.fn.name+" passes the value to "+e.text)
			dst := r.p.funcs[e.target]
			if dst == nil || e.kind != "call" {
				r.end(t)
				return true
			}
			j, ok := argumentIndex(dst, e.args, i)
			if !ok {
				r.end(t)
				return true
			}
			param := dst.params[j]
			t = t.add(dst, dst.at.Line, dst.name+" receives it as "+param.name)
			r.follow(useSite{dst, dst.body, -1, 0, &site}, param.key, t)
		default:
			r.end(t)
		}
		return true
	}
	return false
}

func argumentIndex(fn *flowFunc, args []flowExpr, i int) (int, bool) {
	if i >= len(args) || len(args) > len(fn.params) {
		return 0, false
	}
	a := args[i]
	if a.label == "" {
		return i, !fn.params[i].namedOnly
	}
	j := slices.IndexFunc(fn.params, func(p flowParam) bool { return a.label == p.label })
	return j, j >= 0
}

func (r *useTrace) consume(site useSite, t trail) {
	if !r.more(t) {
		return
	}
	fn, s := site.fn, site.stmt()
	switch s.kind {
	case "multi":
		if r.mode != "error" {
			r.end(t)
			return
		}
		if s.text == "_" {
			r.record(t.add(fn, s.line, fn.name+" discards the error result"))
			return
		}
		fallthrough
	case "set":
		r.follow(site, s.key, t.add(fn, s.line, fn.name+" assigns the value to "+s.text))
	case "expr", "discard":
		r.record(t.add(fn, s.line, fn.name+" does not use the result"))
	case "checkResult":
		r.record(t.add(fn, s.line, fn.name+" checks the error before branching"))
	case "true", "false", "nil", "non-nil":
		r.record(t.add(fn, s.line, fn.name+" tests the value before branching"))
	case "returnLast", "return":
		if s.kind == "returnLast" && r.mode != "error" {
			r.end(t)
			return
		}
		t = t.add(fn, s.line, fn.name+" returns the "+r.mode)
		if site.back != nil {
			r.consume(*site.back, t)
			return
		}
		if !r.incoming(fn, t, func(caller useSite) {
			r.use(caller, t, func(e flowExpr) bool { return e.kind == "call" && e.target == fn.at })
		}) {
			r.record(t)
		}
	default:
		r.end(t)
	}
}

// Direct uses only. A call nested deeper in a larger expression cannot
// justify treating the entire enclosing expression as the returned value.
func (r *useTrace) incoming(fn *flowFunc, t trail, visit func(useSite)) bool {
	found := false
	for index, where := range r.p.callers[fn.at] {
		caller := r.p.funcs[where]
		if caller == nil {
			continue
		}
		var scan func([]flowStmt, int)
		scan = func(list []flowStmt, handler int) {
			for i, s := range list {
				if !r.more(t) {
					return
				}
				if s.kind == "handled" {
					scan(s.yes, s.line)
					continue
				}
				n := 0
				if s.expr.target == fn.at {
					n++
				}
				for _, a := range s.expr.args {
					if a.target == fn.at {
						n++
					}
				}
				if n == 1 {
					if slices.ContainsFunc(t, func(step ValueStep) bool { return step.Path == where.Path && step.Line == s.line }) {
						r.result.Partial = true
						continue
					}
					found = true
					visit(useSite{caller, list, i, handler, nil})
				} else if n > 1 {
					r.result.Partial = true
				}
			}
		}
		scan(caller.body, 0)
		if r.budget <= 0 || len(r.result.Paths) >= 4 || r.ctx.Err() != nil {
			if index+1 < len(r.p.callers[fn.at]) {
				r.result.Partial = true
			}
			break
		}
	}
	return found
}

// Resolve only direct arguments and simple assignment chains. Do not infer
// a decision from a function name, a dynamic expression or a prior branch.
func (s useSite) supplied(target *flowFunc, parameter int) (string, int) {
	if parameter < 0 || s.stmt().expr.target != target.at {
		return "", -1
	}
	args := s.stmt().expr.args
	for i, arg := range args {
		j, ok := argumentIndex(target, args, i)
		if !ok || j != parameter {
			continue
		}
		for k := s.i - 1; k >= 0 && arg.kind == "ref"; k-- {
			previous := s.list[k]
			if previous.kind != "set" {
				return "", -1
			}
			if previous.key == arg.key {
				arg = previous.expr
			}
		}
		switch arg.kind {
		case "false", "true":
			return arg.kind, -1
		case "ref":
			index := slices.IndexFunc(s.fn.params, func(p flowParam) bool { return p.key == arg.key })
			if index >= 0 {
				return s.fn.params[index].name, index
			}
		}
	}
	return "", -1
}

func (r *useTrace) entries(fn *flowFunc, t trail, parameter int) {
	seen := map[Location]bool{}
	var climb func(*flowFunc, trail, int, int)
	climb = func(cur *flowFunc, tail trail, depth, arg int) {
		if !r.more(tail) {
			return
		}
		if depth == 3 || seen[cur.at] {
			r.result.Partial = true
			r.record(tail)
			return
		}
		seen[cur.at] = true
		defer delete(seen, cur.at)
		if !r.incoming(cur, tail, func(site useSite) {
			supplied, next := site.supplied(cur, arg)
			text := site.fn.name + " calls " + cur.name
			if supplied != "" {
				text += " with " + cur.params[arg].name + " = " + supplied
			}
			step := trail{}.add(site.fn, site.stmt().line, text)
			climb(site.fn, append(step, tail...), depth+1, next)
		}) {
			r.record(tail)
		}
	}
	climb(fn, t, 0, parameter)
}

// An absent guard cannot yield an actual authorization decision. Show
// callers and the next statement, never infer a successful operation.
func (r *useTrace) removed(fn *flowFunc, f Finding, anchor int) {
	t := trail{}.add(fn, fn.at.Line, fn.name+" no longer has this early exit")
	for _, s := range fn.body {
		if anchor == 0 || s.line < anchor {
			continue
		}
		switch {
		case s.expr.kind == "call" || s.expr.kind == "boundary":
			t = t.add(fn, s.line, "Next statement calls "+s.expr.text)
		case s.kind == "return" || s.kind == "returnLast":
			t = t.add(fn, s.line, "Next statement returns from "+fn.name)
		case s.kind == "set":
			t = t.add(fn, s.line, "Next statement assigns "+s.text)
		default:
			r.result.Partial = true
		}
		break
	}
	parameter := slices.IndexFunc(fn.params, func(p flowParam) bool { return p.name == f.Input })
	r.entries(fn, t, parameter)
}

func (r *useTrace) errorCheck(fn *flowFunc, f Finding, anchor int) {
	param := slices.IndexFunc(fn.params, func(p flowParam) bool { return p.name == f.Input })
	key := ""
	t := trail{}
	if param >= 0 {
		key = fn.params[param].key
		t = t.add(fn, fn.at.Line, fn.name+" receives "+f.Input)
	}
	start := -1
	for i, s := range fn.body {
		if anchor == 0 || s.line >= anchor {
			break
		}
		start = i
		if (s.kind == "set" || s.kind == "multi") && s.text == f.Input {
			key = s.key
			detail := f.Input + " is assigned"
			if s.expr.kind == "call" || s.expr.kind == "boundary" {
				detail += " from " + s.expr.text
			}
			t = trail{}.add(fn, s.line, detail)
		}
	}
	if key == "" || anchor == 0 {
		r.end(trail{}.add(fn, fn.at.Line, "Could not bind the earlier "+f.Input+" in "+fn.name))
		return
	}
	r.follow(useSite{fn, fn.body, start, 0, nil}, key, t)
}

// Thrown errors follow the exception path, independently of any successful
// return value. A catch ends the trace because its type may be narrower.
func (r *useTrace) throwSite(site useSite, t trail) {
	s := site.stmt()
	switch s.expr.modifier {
	case "try?":
		r.record(t.add(site.fn, s.line, "try? converts the error to nil"))
	case "try!":
		r.record(t.add(site.fn, s.line, "try! traps if the call throws"))
	default:
		if site.handler != 0 {
			r.record(t.add(site.fn, site.handler, "An enclosing catch may handle the error"))
			return
		}
		r.escape(site.fn, t)
	}
}
func (r *useTrace) escape(fn *flowFunc, t trail) {
	if !r.more(t) {
		return
	}
	if !r.incoming(fn, t, func(site useSite) {
		if site.stmt().expr.target != fn.at {
			r.end(t)
			return
		}
		next := t.add(site.fn, site.stmt().line, "The error can reach "+site.fn.name)
		r.throwSite(site, next)
	}) {
		r.record(t)
	}
}
