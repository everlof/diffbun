package analysis

import (
	"cmp"
	"go/ast"
	"go/token"
)

// Only match a plain early return at entry and a branch enclosing the
// entire replacement body. An unrelated later test is insufficient.
func goEnclosedGuard(out Facts, body *ast.BlockStmt, line func(token.Pos) int) {
	if len(body.List) == 0 {
		return
	}
	test, ok := body.List[0].(*ast.IfStmt)
	if !ok || test.Init != nil || test.Else != nil || len(test.Body.List) == 0 {
		return
	}
	if id, ok := test.Cond.(*ast.Ident); ok && len(body.List) == 1 {
		n := line(test.Pos())
		out[n] = append(out[n], Fact{"enclosed", id.Name, "", ""})
		return
	}
	neg, ok := test.Cond.(*ast.UnaryExpr)
	if !ok || neg.Op != token.NOT || len(test.Body.List) != 1 {
		return
	}
	id, simple := neg.X.(*ast.Ident)
	exit, returns := test.Body.List[0].(*ast.ReturnStmt)
	if simple && returns && len(exit.Results) == 0 {
		n := line(test.Pos())
		out[n] = append(out[n], Fact{"entryExit", id.Name, "", ""})
	}
}

// A binding and its check must be consecutive statements in the same block,
// or one if statement. The comparison also requires a unique call, variable
// and guard.
func goCheckedResults(out Facts, list []ast.Stmt, line func(token.Pos) int) {
	for i, stmt := range list {
		check, ok := stmt.(*ast.IfStmt)
		if !ok || check.Else != nil || len(check.Body.List) == 0 {
			continue
		}
		binding := check.Init
		if binding == nil && i > 0 {
			binding = list[i-1]
		}
		if !goReturns(check.Body.List[len(check.Body.List)-1]) {
			continue
		}
		cond, ok := check.Cond.(*ast.BinaryExpr)
		if !ok || cond.Op != token.NEQ {
			continue
		}
		assign, ok := binding.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 || len(assign.Lhs) == 0 {
			continue
		}
		id, ok := assign.Lhs[len(assign.Lhs)-1].(*ast.Ident)
		if !ok || !errorName(id.Name) {
			continue
		}
		left, right := goName(cond.X, 1), goName(cond.Y, 1)
		if left == "nil" {
			left, right = right, left
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok || left != id.Name || right != "nil" {
			continue
		}
		if callee := goName(call.Fun, 4); callee != "" {
			n := line(check.Pos())
			out[n] = append(out[n], Fact{"checkedResult", id.Name, callee, ""})
		}
	}
}

// Keep the original fallback and member distinct. Replacing a check with
// a different fallback or a forced access still warrants review.
func kotlinNullReturn(out Facts, ts []string, line int) {
	switch {
	case len(ts) == 8 && ts[0] == "if" && ts[1] == "(" && name(ts[2]) && ts[3] == "==" && ts[4] == "null" && ts[5] == ")" && ts[6] == "return" && literal(ts[7]):
		out[line] = append(out[line], Fact{"nullDefault", ts[2], "", ts[7]})
	case len(ts) == 4 && ts[0] == "return" && name(ts[1]) && ts[2] == "." && name(ts[3]):
		out[line] = append(out[line], Fact{"returnedMember", ts[1], "", ts[3]})
	case len(ts) == 6 && ts[0] == "return" && name(ts[1]) && ts[2] == "?." && name(ts[3]) && ts[4] == "?:" && literal(ts[5]):
		out[line] = append(out[line], Fact{"safeDefault", ts[1], ts[3], ts[5]})
	}
}

// tested keys an early exit by what it tests, however that is written.
func tested(owner ownerKey, f Fact) factKey {
	if f.Subject == "" || f.Kind != "guard" && f.Kind != "joined" {
		return factKey{}
	}
	return factKey{owner, "tested", f.Operator + " " + cmp.Or(f.Operand, f.Subject)}
}

func retainedGuard(a, b scopeFacts, k factKey, old occurrence) bool {
	input := old.fact.Operand
	test := tested(k.owner, old.fact)
	if _, found := b.edits[test]; found && a.edits[test].line == old.line {
		return true
	}
	switch old.fact.Operator {
	case "error":
		// Returning the call's own result passes its error on as well.
		check := a.edits[factKey{k.owner, "checkedResult", input}]
		result := factKey{k.owner, "returned", check.fact.Operator}
		return check.line == old.line && a.edits[result].line == 0 && b.edits[result].line > 0
	case "check", "authorization":
		return a.edits[factKey{k.owner, "entryExit", input}].line == old.line &&
			b.edits[factKey{k.owner, "enclosed", input}].line > 0
	case "null":
		fallback := a.edits[factKey{k.owner, "nullDefault", input}]
		member := a.edits[factKey{k.owner, "returnedMember", input}]
		safe := b.edits[factKey{k.owner, "safeDefault", input}]
		return fallback.line == old.line && old.line == a.owners[k.owner]+1 && member.line == old.line+1 &&
			safe.line == b.owners[k.owner]+1 && safe.fact.Operator == member.fact.Operand && safe.fact.Operand == fallback.fact.Operand
	}
	return false
}
