package analysis

import (
	"context"
	"go/ast"
	"go/token"
	"go/types"
	"strconv"
)

// Reuse Go's in-memory binder. A method selection on a nil receiver need
// not panic. Only a pointer field selection or explicit indirection is a sink.
func buildGoFlow(ctx context.Context, src Sources) *FlowProgram {
	p := newProgram("nil", true)
	evidence := bindGo(ctx, src, p)
	p.partial = p.partial || src.Partial || evidence.Partial || ctx.Err() != nil
	return p.finish()
}

type goFlow struct {
	*goCheck
	info *types.Info
	fn   *flowFunc
	bad  map[Location]bool
}

func (c *goCheck) addFlowFunction(info *types.Info, x *ast.FuncDecl, at Location, bad map[Location]bool) {
	if len(c.flow.funcs) >= 4096 || x.End()-x.Pos() > 65536 || c.ctx.Err() != nil {
		c.flow.partial = true
		return
	}
	fn := &flowFunc{at: at, name: x.Name.Name}
	if sig, ok := info.TypeOf(x.Name).(*types.Signature); ok && sig.Results().Len() > 0 {
		last := sig.Results().At(sig.Results().Len() - 1)
		fn.lastError = types.Identical(last.Type(), types.Universe.Lookup("error").Type())
	}
	g := goFlow{c, info, fn, bad}
	if _, exists := c.flow.funcs[at]; exists {
		c.flow.funcs[at] = nil
		c.flow.partial = true
		return
	}
	for _, field := range x.Type.Params.List {
		if len(field.Names) == 0 {
			fn.params = append(fn.params, flowParam{})
			continue
		}
		for _, id := range field.Names {
			v := g.local(id)
			fn.params = append(fn.params, flowParam{name: id.Name, key: v.key, nullable: isPointer(info.TypeOf(id))})
		}
	}
	if len(fn.params) > 32 {
		c.flow.partial = true
		return
	}
	c.flow.funcs[at] = fn
	fn.body = g.block(x.Body.List, 0)
}

func isPointer(t types.Type) bool {
	if t == nil {
		return false
	}
	_, ok := t.Underlying().(*types.Pointer)
	return ok
}

// Bind storage by declaration position, not spelling. Inner declarations
// cannot accidentally clear or inherit an outer parameter's nullness.
func (g *goFlow) local(id *ast.Ident) flowExpr {
	v, ok := g.info.ObjectOf(id).(*types.Var)
	if !ok || v.IsField() || v.Pkg() == nil || v.Parent() == v.Pkg().Scope() {
		return flowExpr{}
	}
	return flowExpr{kind: "ref", key: strconv.Itoa(int(v.Pos())), text: id.Name}
}

func (g *goFlow) block(list []ast.Stmt, depth int) []flowStmt {
	if depth > 16 || len(list) > 256 {
		return []flowStmt{{kind: "stop"}}
	}
	var out []flowStmt
	for _, s := range list {
		at := g.location(s.Pos())
		step := flowStmt{line: at.Line, kind: "stop"}
		if !g.bad[at] || g.hasInput(s) {
			switch x := s.(type) {
			case *ast.ReturnStmt:
				if len(x.Results) > 1 {
					step.kind = "returnLast"
					step.expr = g.expr(x.Results[len(x.Results)-1], 0)
				} else {
					step.kind = "return"
					if len(x.Results) == 1 {
						step.expr = g.expr(x.Results[0], 0)
					}
				}
			case *ast.ExprStmt:
				step.kind = "expr"
				step.expr = g.expr(x.X, 0)
			case *ast.AssignStmt:
				if len(x.Lhs) > 1 && len(x.Rhs) == 1 {
					if id, ok := x.Lhs[len(x.Lhs)-1].(*ast.Ident); ok {
						step.kind = "multi"
						step.key = g.local(id).key
						step.text = id.Name
						step.expr = g.expr(x.Rhs[0], 0)
					}
					break
				}
				if len(x.Lhs) != 1 || len(x.Rhs) != 1 || x.Tok != token.DEFINE && x.Tok != token.ASSIGN {
					break
				}
				id, ok := x.Lhs[0].(*ast.Ident)
				if !ok {
					break
				}
				if id.Name == "_" {
					step.kind = "discard"
				} else {
					step.key = g.local(id).key
					if step.key == "" {
						break
					}
					step.kind = "set"
					step.text = id.Name
				}
				step.expr = g.expr(x.Rhs[0], 0)
			case *ast.DeclStmt:
				d, ok := x.Decl.(*ast.GenDecl)
				if !ok || d.Tok != token.VAR || len(d.Specs) != 1 {
					break
				}
				v := d.Specs[0].(*ast.ValueSpec)
				if len(v.Names) != 1 || len(v.Values) > 1 {
					break
				}
				id := v.Names[0]
				step.key = g.local(id).key
				if step.key == "" {
					break
				}
				step.kind = "set"
				step.text = id.Name
				if len(v.Values) == 1 {
					step.expr = g.expr(v.Values[0], 0)
				} else if isPointer(g.info.TypeOf(id)) {
					step.expr = flowExpr{kind: "nil", text: "its zero value"}
				}
			case *ast.IfStmt:
				if x.Init != nil {
					if rhs := g.checkedResult(x); rhs != nil {
						step.kind = "checkResult"
						step.expr = g.expr(rhs, 0)
					}
					break
				}
				step.kind, step.expr = g.condition(ast.Unparen(x.Cond))
				step.yes = g.block(x.Body.List, depth+1)
				if x.Else != nil {
					if other, ok := x.Else.(*ast.BlockStmt); ok {
						step.no = g.block(other.List, depth+1)
					} else {
						step.no = g.block([]ast.Stmt{x.Else}, depth+1)
					}
				}
			case *ast.BlockStmt:
				out = append(out, g.block(x.List, depth+1)...)
				continue
			}
		}
		out = append(out, step)
		if step.kind == "stop" || step.kind == "return" {
			break
		}
	}
	return out
}

// Match an if-initializer only when its final binding is the same error
// tested against nil. A different condition cannot establish a check.
func (g *goFlow) checkedResult(x *ast.IfStmt) ast.Expr {
	init, ok := x.Init.(*ast.AssignStmt)
	if !ok || len(init.Rhs) != 1 || len(init.Lhs) == 0 {
		return nil
	}
	id, ok := init.Lhs[len(init.Lhs)-1].(*ast.Ident)
	if !ok || !types.Identical(g.info.TypeOf(id), types.Universe.Lookup("error").Type()) {
		return nil
	}
	b, ok := ast.Unparen(x.Cond).(*ast.BinaryExpr)
	if !ok || b.Op != token.EQL && b.Op != token.NEQ {
		return nil
	}
	left, right := b.X, b.Y
	if g.info.Types[left].IsNil() {
		left, right = right, left
	}
	check, ok := left.(*ast.Ident)
	if !ok || !g.info.Types[right].IsNil() || g.info.ObjectOf(id) != g.info.ObjectOf(check) {
		return nil
	}
	return init.Rhs[0]
}

func (g *goFlow) condition(cond ast.Expr) (string, flowExpr) {
	if b, ok := cond.(*ast.BinaryExpr); ok && (b.Op == token.EQL || b.Op == token.NEQ) {
		left, right := b.X, b.Y
		if g.info.Types[left].IsNil() {
			left, right = right, left
		}
		if g.info.Types[right].IsNil() && isPointer(g.info.TypeOf(left)) {
			if b.Op == token.EQL {
				return "nil", g.expr(left, 0)
			}
			return "non-nil", g.expr(left, 0)
		}
	}
	if x, ok := cond.(*ast.UnaryExpr); ok && x.Op == token.NOT {
		return "false", g.expr(x.X, 0)
	}
	return "true", g.expr(cond, 0)
}

// External packages may be absent from the bounded type-check input.
// Keep source spelling as tentative evidence without binding unknown calls.
func (g *goFlow) hasInput(s ast.Stmt) bool {
	switch x := s.(type) {
	case *ast.AssignStmt:
		return len(x.Rhs) == 1 && goInput(x.Rhs[0]) != ""
	case *ast.ReturnStmt:
		return len(x.Results) == 1 && goInput(x.Results[0]) != ""
	}
	return false
}

func (g *goFlow) expr(expr ast.Expr, depth int) flowExpr {
	stop := flowExpr{kind: "stop"}
	if source := goInput(expr); source != "" {
		return flowExpr{kind: "source", text: source, line: g.location(expr.Pos()).Line}
	}
	if depth > 12 || g.bad[g.location(expr.Pos())] {
		return stop
	}
	expr = ast.Unparen(expr)
	at := g.location(expr.Pos())
	switch x := expr.(type) {
	case *ast.Ident:
		if g.info.Types[x].IsNil() {
			return flowExpr{kind: "nil", text: "nil"}
		}
		if g.info.ObjectOf(x) == types.Universe.Lookup(x.Name) && (x.Name == "false" || x.Name == "true") {
			return flowExpr{kind: x.Name, text: x.Name}
		}
		return g.local(x)
	case *ast.BasicLit:
		return flowExpr{}
	case *ast.BinaryExpr:
		if x.Op == token.LAND || x.Op == token.LOR || x.Op == token.EQL || x.Op == token.NEQ || relational(x.Op.String()) {
			return flowExpr{kind: "predicate", line: g.location(x.OpPos).Line, text: x.Op.String(), args: []flowExpr{g.expr(x.X, depth+1), g.expr(x.Y, depth+1)}}
		}
	case *ast.UnaryExpr:
		if x.Op == token.AND {
			if lit, ok := x.X.(*ast.CompositeLit); ok && len(lit.Elts) == 0 {
				return flowExpr{kind: "non-nil"}
			}
		}
	case *ast.StarExpr:
		if isPointer(g.info.TypeOf(x.X)) {
			ref := g.expr(x.X, depth+1)
			return flowExpr{kind: "access", line: at.Line, text: "*" + ref.text, args: []flowExpr{ref}}
		}
	case *ast.SelectorExpr:
		sel := g.info.Selections[x]
		if sel != nil && sel.Kind() == types.FieldVal && isPointer(sel.Recv()) {
			ref := g.expr(x.X, depth+1)
			return flowExpr{kind: "access", line: g.location(x.Sel.Pos()).Line, text: ref.text + "." + x.Sel.Name, args: []flowExpr{ref}}
		}
	case *ast.CallExpr:
		id := goCallee(x.Fun)
		if id == nil || len(x.Args) > 32 || x.Ellipsis.IsValid() {
			return stop
		}
		if g.info.Uses[id] == types.Universe.Lookup("new") {
			return flowExpr{kind: "non-nil"}
		}
		if sel, ok := uninstantiated(x.Fun).(*ast.SelectorExpr); ok {
			if pick := g.info.Selections[sel]; pick != nil {
				// Method expressions shift argument positions. A receiver expression
				// can also evaluate arbitrary code before arguments are passed.
				if _, simple := sel.X.(*ast.Ident); !simple || pick.Kind() != types.MethodVal {
					return stop
				}
			}
		}
		dst, dynamic := g.calleeTarget(g.info, x.Fun, id)
		call := flowExpr{kind: "call", line: at.Line, key: goName(x.Fun, 4), text: id.Name + "(…)", target: dst}
		if dynamic || dst.Line == 0 {
			call.kind = "boundary"
		}
		g.flow.link(g.fn.at, dst)
		for _, a := range x.Args {
			call.args = append(call.args, g.expr(a, depth+1))
		}
		return call
	}
	return stop
}
