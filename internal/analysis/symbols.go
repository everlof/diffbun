package analysis

import (
	"cmp"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
)

// These are syntax locations, not bindings. A call to a same-named overload
// or method on another type can still be a candidate.
type Symbol struct {
	Name      string
	Line, End int
	Scope     string
	Qualified bool
	FileLocal bool `json:",omitempty"`
	// Nil means the call is incomplete or could bind a label positionally.
	// An empty list means no labels were supplied. Preserve both in JSON.
	Labels    []string    `json:",omitzero"`
	Params    []Parameter `json:",omitempty"`
	Arguments []Argument  `json:",omitempty"`
	Use       string      `json:",omitempty"`
	Module    string      `json:",omitempty"` // explicit relative import, when known
}
type Symbols struct {
	Functions, Calls []Symbol
	Aliases          map[string]string
	C                *CDocument `json:",omitempty"`
}

// Owner returns the innermost unambiguous named function at a physical line.
func (s Symbols) Owner(line int) Symbol {
	var owner Symbol
	for _, f := range s.Functions {
		if f.Line > line || f.End < line {
			continue
		}
		if owner.Name != "" && (owner.Line == f.Line || f.End > owner.End) {
			return Symbol{}
		}
		owner = f
	}
	return owner
}

func goIndex(source []byte) (Snapshot, bool) {
	fs := token.NewFileSet()
	f, err := parser.ParseFile(fs, "", source, parser.SkipObjectResolution)
	if err != nil {
		return Snapshot{}, false
	}
	line := func(pos token.Pos) int { return fs.PositionFor(pos, false).Line }
	var out Symbols
	facts := Facts{}
	var stack []ast.Node
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		switch x := n.(type) {
		case *ast.FuncDecl:
			if x.Body != nil {
				fn := Symbol{Name: x.Name.Name, Line: line(x.Pos()), End: line(x.End())}
				if x.Recv != nil && len(x.Recv.List) == 1 {
					typ := x.Recv.List[0].Type
					if ptr, ok := typ.(*ast.StarExpr); ok {
						typ = ptr.X
					}
					typ = uninstantiated(typ)
					fn.Scope = goName(typ, 1)
				}
				goContract(facts, x, &fn, line)
				goEnclosedGuard(facts, x.Body, line)
				out.Functions = append(out.Functions, fn)
			}
		case *ast.BlockStmt:
			goCheckedResults(facts, x.List, line)
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				n := line(x.Pos())
				facts[n] = append(facts[n], Fact{"member", id.Name, ".", x.Sel.Name})
			}
		case *ast.AssignStmt:
			resultBinding(facts, x, line(x.Pos()))
		case *ast.ReturnStmt:
			if len(x.Results) == 1 {
				if id, ok := x.Results[0].(*ast.Ident); ok {
					recordBool(facts, line(x.Pos()), id.Name)
				}
				if call, ok := x.Results[0].(*ast.CallExpr); ok {
					n := line(x.Pos())
					facts[n] = append(facts[n], Fact{"returned", goName(call.Fun, 4), "", ""})
				}
			}
		case *ast.IndexExpr:
			if src := goInput(x); src != "" {
				n := line(x.Pos())
				facts[n] = append(facts[n], Fact{"input", src, "", ""})
			}
		case *ast.IfStmt:
			goGuard(facts, x, line(x.Pos()))
		case *ast.BinaryExpr:
			goExpression(facts, x, line(x.OpPos))
		case *ast.CallExpr:
			if src := goInput(x); src != "" {
				n := line(x.Pos())
				facts[n] = append(facts[n], Fact{"input", src, "", ""})
			}
			if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "assert" || pkg.Name == "require") {
					n := line(x.Pos())
					text := pkg.Name + "." + sel.Sel.Name + "(…)"
					if start, end := fs.PositionFor(x.Pos(), false).Offset, fs.PositionFor(x.End(), false).Offset; end-start <= 160 && n == line(x.End()) {
						text = string(source[start:end])
					}
					facts[n] = append(facts[n], Fact{"assertion", text, "", ""})
				}
			}
			if id := goCallee(x.Fun); id != nil {
				call := Symbol{Name: id.Name, Line: line(id.Pos()), End: line(x.End())}
				goCall(&call, x, stack[len(stack)-2])
				out.Calls = append(out.Calls, call)
			}
		}
		return true
	})
	return Snapshot{facts, out}, true
}

// The name before a parameter list, and the type that a Kotlin function
// extends. Swift writes type parameters after the name, Kotlin before it.
func declaredName(ts []string, keyword string) (id, receiver string, declares bool) {
	i := len(ts) - 1
	if keyword == "func" {
		i = beforeTypes(ts, i)
	}
	if i < 1 || !name(ts[i]) {
		return "", "", false
	}
	id = ts[i]
	i--
	if keyword == "fun" {
		if ts[i] == "." || ts[i] == "?." {
			i = beforeTypes(ts, i-1)
			if i < 1 || !name(ts[i]) {
				return "", "", false
			}
			receiver = ts[i]
			for i--; i > 1 && ts[i] == "." && name(ts[i-1]); {
				i -= 2
			}
		}
		i = beforeTypes(ts, i)
	}
	return id, receiver, i >= 0 && ts[i] == keyword
}

// Step back over a list such as <Key, List<Value>> that ends at i.
func beforeTypes(ts []string, i int) int {
	depth := 0
	for j := i; j >= 0 && j > i-48; j-- {
		switch ts[j] {
		case ">":
			depth++
		case ">>":
			depth += 2
		case "<":
			depth--
		}
		if depth <= 0 {
			if j < i {
				return j - 1
			}
			break
		}
	}
	return i
}

// Reuse the comment and literal scanner. Recognize plain named declarations,
// braced bodies and Kotlin's one-line expression bodies. Drop an unfinished
// declaration instead of attaching the following function's body to it.
func mobileIndex(keyword, force string) func([]byte) (Snapshot, bool) {
	return func(source []byte) (Snapshot, bool) {
		var out Symbols
		facts := Facts{}
		var actions statements
		var lex lexer
		var tokens []string
		type block struct {
			function int
			scope    string
		}
		var stack []block
		var scope, declared string
		var pending Symbol
		line, parens := 0, 0
		for text := range strings.SplitSeq(string(source), "\n") {
			line++
			tokens = lex.scan(text, tokens[:0], force)
			if len(tokens) > 256 {
				return Snapshot{}, false
			}
			if len(tokens) == 0 {
				continue
			}
			mobileExpressions(facts, tokens, line, force)
			mobileOrigins(facts, tokens, line, keyword)
			actions.scan(facts, tokens, line, keyword)
			actions.mobileGuards(facts, tokens, line, keyword)
			if keyword == "fun" {
				kotlinNullReturn(facts, tokens, line)
			}
			if tokens[0] != "{" {
				declared = ""
			}
			if pending.Name != "" && parens == 0 && len(tokens) > 0 && tokens[0] != "{" && tokens[0] != "=" {
				pending = Symbol{}
			}
			for i, t := range tokens {
				switch t {
				case "extension", "struct", "class", "enum", "object", "actor", "interface":
					if i+1 < len(tokens) && name(tokens[i+1]) && tokens[i+1] != keyword {
						declared = tokens[i+1]
					}
				case "let", "var", "val":
					// Global typed values, constructors and singleton aliases.
					if len(stack) == 0 && i+3 < len(tokens) && name(tokens[i+1]) && name(tokens[i+3]) &&
						(tokens[i+2] == ":" || tokens[i+2] == "=" && i+4 < len(tokens) && (tokens[i+4] == "(" || tokens[i+4] == ".")) {
						if out.Aliases == nil {
							out.Aliases = map[string]string{}
						}
						out.Aliases[tokens[i+1]] = tokens[i+3]
					}
				case "(":
					if pending.Name != "" {
						parens++
					}
					id, receiver, declares := declaredName(tokens[:i], keyword)
					if !declares && (i == 0 || !name(tokens[i-1])) {
						continue
					}
					if declares {
						pending, parens = Symbol{Name: id, Line: line, Scope: cmp.Or(receiver, scope)}, 1
						mobileContract(facts, &pending, tokens[i:], keyword, line)
						if (id == "readLine" || id == "readln") && i+1 < len(tokens) && tokens[i+1] == ")" {
							facts[line] = append(facts[line], Fact{"localRead", id, "", ""})
						}
					} else {
						id = tokens[i-1]
						c := Symbol{Name: id, Line: line, End: line, Scope: scope}
						c.Labels = callLabels(tokens[i+1:], keyword)
						c.Arguments = mobileArguments(tokens[i:])
						mobileCall(&c, facts, tokens, i, keyword, line)
						if i >= 2 && (tokens[i-2] == "." || tokens[i-2] == "?." || tokens[i-2] == force) {
							c.Qualified = true
							if i < 3 {
								continue
							}
							receiver := tokens[i-3]
							if receiver != "self" && receiver != "Self" && receiver != "this" {
								c.Scope = receiver
							}
						}
						out.Calls = append(out.Calls, c)
					}
				case ")":
					if parens > 0 {
						parens--
					}
				case "=":
					if pending.Name != "" && parens == 1 {
						defaultArgument(facts, tokens, i, line, keyword)
					}
					if keyword == "fun" && pending.Name != "" && parens == 0 {
						pending.End = line
						out.Functions = append(out.Functions, pending)
						pending = Symbol{}
					}
				case "{":
					index := -1
					if pending.Name != "" && parens == 0 {
						index = len(out.Functions)
						out.Functions = append(out.Functions, pending)
						pending = Symbol{}
					}
					stack = append(stack, block{index, scope})
					if declared != "" {
						scope, declared = declared, ""
					}
				case "}":
					if len(stack) == 0 {
						return Snapshot{}, false
					}
					last := stack[len(stack)-1]
					scope = last.scope
					if index := last.function; index >= 0 {
						out.Functions[index].End = line
					}
					stack = stack[:len(stack)-1]
					pending, parens = Symbol{}, 0
				case ";":
					pending, parens = Symbol{}, 0
				}
			}
		}
		// Standalone expressions can come from incomplete snippets. Never
		// infer removals from a file with unfinished named declarations.
		return Snapshot{facts, out}, (len(stack) == 0 || len(out.Functions) == 0) && lex.depth == 0 && !lex.multiline
	}
}
