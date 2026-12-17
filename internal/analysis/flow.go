package analysis

import (
	"cmp"
	"context"
	"slices"
)

// FlowAdapter translates captured code to a small set of value operations.
// The shared interpreter never executes calls, initializers or project tools.
type FlowAdapter struct {
	Build func(context.Context, Sources) *FlowProgram
	Null  string
}

type FlowResult struct {
	Paths       []ValuePath `json:"paths,omitempty"`
	Barrier     *ValueStep  `json:"barrier,omitempty"`
	Unavailable bool        `json:"unavailable,omitempty"`
	Partial     bool        `json:"partial,omitempty"`
	Typed       bool        `json:"typed,omitempty"`
	ChangedOnly bool        `json:"changedOnly,omitempty"`
}

type ValuePath struct {
	Steps        []ValueStep `json:"steps"`
	Hypothetical bool        `json:"hypothetical,omitempty"`
}

type ValueStep struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Detail string `json:"detail"`
}

type FlowProgram struct {
	funcs          map[Location]*flowFunc
	callers        map[Location][]Location
	null           string
	typed, partial bool
}

type flowParam struct {
	name, key, label    string
	nullable, namedOnly bool
}

type flowFunc struct {
	at        Location
	name      string
	params    []flowParam
	body      []flowStmt
	lastError bool
}

// Keys identify local storage. Operations and steps retain original lines,
// even when a nested call and its assignment occupy the same source line.
type flowExpr struct {
	kind, key, text, label string
	modifier               string
	line                   int
	target                 Location
	args                   []flowExpr
}

type flowStmt struct {
	kind, key, text string
	line            int
	expr            flowExpr
	yes, no         []flowStmt
}

func newProgram(null string, typed bool) *FlowProgram {
	return &FlowProgram{funcs: map[Location]*flowFunc{}, callers: map[Location][]Location{}, null: null, typed: typed}
}

func (p *FlowProgram) link(from, to Location) {
	if to.Line == 0 {
		return
	}
	p.callers[to] = append(p.callers[to], from)
}

func (p *FlowProgram) finish() *FlowProgram {
	for target, list := range p.callers {
		slices.SortFunc(list, func(a, b Location) int {
			return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line))
		})
		p.callers[target] = slices.Compact(list)
	}
	return p
}

// Trace starts with actual callers, including unchanged wrappers. If no
// concrete source reaches the access, try the explicit what-if separately.
// Known nulls, non-nulls and Boolean literals are distinct from unknowns.
func (p *FlowProgram) Trace(ctx context.Context, at Location, input string, accessLine int) FlowResult {
	if p == nil {
		return FlowResult{Partial: true, Unavailable: true}
	}
	r := flowRun{ctx: ctx, p: p, at: at, receiver: input, accessLine: accessLine, budget: 16000,
		result: FlowResult{Typed: p.typed, Partial: p.partial}, active: map[Location]bool{}}
	fn := p.funcs[at]
	if fn == nil {
		return FlowResult{Partial: true, Typed: p.typed, Unavailable: true}
	}
	r.index = slices.IndexFunc(fn.params, func(v flowParam) bool { return v.name == input && v.nullable })
	if r.index < 0 && accessLine == 0 {
		return FlowResult{Partial: true, Typed: p.typed, Unavailable: true}
	}
	// A forced receiver can also be a local initialized inside the
	// function. Look for an actual source before trying any assumptions.
	if accessLine != 0 && r.index < 0 {
		r.call(at, nil)
	}
	seen := map[Location]bool{at: true}
	layer := []Location{at}
	for depth := 0; depth < 3 && len(layer) > 0; depth++ {
		var next []Location
		for _, dest := range layer {
			for _, src := range p.callers[dest] {
				if seen[src] {
					continue
				}
				if len(seen) >= 96 || r.budget <= 0 || len(r.result.Paths) >= 4 || ctx.Err() != nil {
					r.result.Partial = true
					break
				}
				seen[src] = true
				next = append(next, src)
				r.call(src, nil)
			}
		}
		layer = next
	}
	if len(r.result.Paths) == 0 && ctx.Err() == nil {
		r.hypothetical = true
		r.budget = 2000
		// If the receiver is a local alias, seed one parameter at a time.
		// A path must carry that exact value to the edited access.
		selected := r.index
		for i, param := range fn.params {
			if !param.nullable || selected >= 0 && selected != i {
				continue
			}
			r.index = i
			args := make([]flowValue, len(fn.params))
			args[i] = flowValue{kind: "nil"}
			r.call(at, args)
			if len(r.result.Paths) > 0 || r.budget <= 0 {
				break
			}
		}
		if selected < 0 {
			r.result.Barrier = nil
		}
	}
	if len(r.result.Paths) > 0 {
		r.result.Barrier = nil
	}
	return r.result
}

type flowRun struct {
	ctx                       context.Context
	p                         *FlowProgram
	at                        Location
	receiver                  string
	index, accessLine, budget int
	result                    FlowResult
	hypothetical              bool
	active                    map[Location]bool
}

type flowValue struct {
	kind    string
	steps   []ValueStep
	through bool
}

func (r *flowRun) step(v flowValue, fn *flowFunc, line int, detail string) flowValue {
	if v.kind != "nil" {
		return v
	}
	if len(v.steps) >= 32 {
		r.result.Partial = true
		return flowValue{}
	}
	// The expression on the right may have aliases which keep the old path.
	v.steps = append(v.steps[:len(v.steps):len(v.steps)], ValueStep{fn.at.Path, line, detail})
	return v
}

type flowFrame struct {
	*flowRun
	fn                *flowFunc
	vars              map[string]flowValue
	stopped, returned bool
	value             flowValue
}

func (r *flowRun) call(at Location, args []flowValue) (flowValue, bool) {
	fn := r.p.funcs[at]
	if fn == nil || r.active[at] || len(r.active) >= 7 || r.budget <= 0 || r.ctx.Err() != nil {
		r.result.Partial = true
		return flowValue{}, false
	}
	// An unseeded wrapper is also visited from its own callers. An
	// unknown argument here cannot establish the requested input.
	if at == r.at && r.accessLine == 0 && (len(args) <= r.index || args[r.index].kind == "") {
		return flowValue{}, false
	}
	r.active[at] = true
	defer delete(r.active, at)
	f := flowFrame{flowRun: r, fn: fn, vars: map[string]flowValue{}}
	for i, arg := range args {
		if i >= len(fn.params) {
			break
		}
		param := fn.params[i]
		if arg.kind == "nil" {
			if !param.nullable {
				continue
			}
			if at == r.at && i == r.index {
				arg.through = true
			}
			arg = r.step(arg, fn, at.Line, fn.name+" receives "+r.p.null+" for "+param.name)
		}
		f.vars[param.key] = arg
	}
	f.exec(fn.body)
	return f.value, !f.stopped
}

func (f *flowFrame) stop() {
	f.stopped = true
	f.result.Partial = true
}

func (f *flowFrame) exec(stmts []flowStmt) {
	for _, s := range stmts {
		if f.stopped || f.returned {
			return
		}
		f.budget--
		if f.budget <= 0 || f.ctx.Err() != nil {
			f.stop()
			return
		}
		v := f.eval(s.expr)
		if f.stopped {
			return
		}
		switch s.kind {
		case "set":
			if len(v.steps) >= 24 {
				f.stop()
				return
			}
			if f.hypothetical && f.vars[s.key].through && v.kind == "non-nil" {
				f.result.Barrier = &ValueStep{f.fn.at.Path, s.line, s.text + " is replaced with a non-null value"}
			}
			if v.kind == "nil" {
				detail := s.text + " is set to " + f.p.null
				if s.expr.text != f.p.null {
					detail += " from " + s.expr.text
				}
				v = f.step(v, f.fn, s.line, detail)
			}
			f.vars[s.key] = v
		case "return":
			f.returned = true
			f.value = f.step(v, f.fn, s.line, f.fn.name+" returns "+f.p.null)
		case "nil", "non-nil", "true", "false":
			// Follow a branch only if this invocation determines its outcome.
			if v.kind == "" {
				f.stop()
				return
			}
			match := v.kind == s.kind
			if s.kind == "non-nil" {
				match = v.kind != "nil"
			}
			if (s.kind == "true" || s.kind == "false") && v.kind != "true" && v.kind != "false" {
				f.stop()
				return
			}
			if v.kind == "nil" && s.expr.kind == "ref" {
				f.vars[s.expr.key] = f.step(v, f.fn, s.line, s.expr.text+" is "+f.p.null+" here")
			}
			branch := s.no
			if match {
				branch = s.yes
			}
			f.exec(branch)
			if f.hypothetical && v.through && f.returned && !f.value.through && len(branch) > 0 && branch[0].kind == "return" {
				f.result.Barrier = &ValueStep{f.fn.at.Path, branch[0].line, f.fn.name + " returns early when " + s.expr.text + " is " + f.p.null}
			}
		case "expr", "discard":
		default:
			f.stop()
		}
	}
}

func (f *flowFrame) eval(e flowExpr) flowValue {
	if f.stopped {
		return flowValue{}
	}
	switch e.kind {
	case "ref":
		return f.vars[e.key]
	case "nil", "non-nil", "true", "false":
		return flowValue{kind: e.kind}
	case "access":
		v := f.eval(e.args[0])
		if v.kind == "nil" {
			match := v.through
			if f.accessLine != 0 {
				match = f.fn.at == f.at && e.line == f.accessLine && e.args[0].key == f.receiver && (v.through || !f.hypothetical)
			}
			if match {
				v = f.step(v, f.fn, e.line, e.text+" dereferences "+f.p.null)
				if len(v.steps) == 0 {
					f.stop()
					return flowValue{}
				}
				if !slices.ContainsFunc(f.result.Paths, func(x ValuePath) bool { return slices.Equal(x.Steps, v.steps) }) {
					f.result.Paths = append(f.result.Paths, ValuePath{v.steps, f.hypothetical})
				}
			}
			f.stopped = true
		}
	case "call":
		dst := f.p.funcs[e.target]
		if dst == nil || len(e.args) > len(dst.params) {
			f.stop()
			break
		}
		args := make([]flowValue, len(dst.params))
		used := map[int]bool{}
		for i, arg := range e.args {
			j, ok := argumentIndex(dst, e.args, i)
			if !ok || used[j] {
				f.stop()
				return flowValue{}
			}
			used[j] = true
			v := f.eval(arg)
			if f.stopped {
				return flowValue{}
			}
			if v.kind == "nil" {
				v = f.step(v, f.fn, e.line, f.fn.name+" passes "+arg.text+" to "+dst.name)
			}
			args[j] = v
		}
		v, ok := f.call(e.target, args)
		if !ok {
			f.stopped = true
		}
		return v
	case "stop", "boundary", "source", "predicate":
		f.stop()
	}
	return flowValue{}
}
