package analysis

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"path"
	"runtime"
	"slices"
	"strings"
)

var goResolver = &Resolver{
	Name: "Go", Manifest: "go.mod", MaxFiles: 160, MaxBytes: 4 << 20, Resolve: resolveGo,
}

func uninstantiated(expr ast.Expr) ast.Expr {
	switch x := ast.Unparen(expr).(type) {
	case *ast.IndexExpr:
		return ast.Unparen(x.X)
	case *ast.IndexListExpr:
		return ast.Unparen(x.X)
	default:
		return x
	}
}

func goCallee(expr ast.Expr) *ast.Ident {
	switch x := uninstantiated(expr).(type) {
	case *ast.Ident:
		return x
	case *ast.SelectorExpr:
		return x.Sel
	}
	return nil
}

// The importer only sees source supplied for this check. Do not invoke the
// go command, look in GOPATH or consult the user's current module cache.
type goCheck struct {
	ctx      context.Context
	fs       *token.FileSet
	packages map[string]*sourcePackage
	result   Bindings
	flow     *FlowProgram
}

type sourcePackage struct {
	dir, name       string
	files           []*ast.File
	active, invalid bool
	checked         *types.Package
}

func resolveGo(ctx context.Context, src Sources) Bindings {
	return bindGo(ctx, src, nil)
}

func bindGo(ctx context.Context, src Sources, flow *FlowProgram) Bindings {
	c := &goCheck{ctx: ctx, fs: token.NewFileSet(), packages: map[string]*sourcePackage{}, flow: flow}
	c.result.Functions = map[Location]bool{}
	var paths []string
	for p := range src.Files {
		if strings.HasSuffix(p, ".go") {
			paths = append(paths, p)
		}
	}
	slices.Sort(paths)
	for _, p := range paths {
		if ctx.Err() != nil {
			return Bindings{}
		}
		data := src.Files[p]
		// Respect host-platform suffixes and build constraints using only
		// the captured bytes. No file is opened on the real filesystem.
		cfg := build.Default
		cfg.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil }
		if match, err := cfg.MatchFile(path.Dir(p), path.Base(p)); err != nil || !match {
			c.result.Partial = true
			continue
		}
		file, err := parser.ParseFile(c.fs, p, data, parser.SkipObjectResolution)
		if err != nil {
			c.result.Partial = true
			continue
		}
		dir := path.Dir(p)
		key := goPackagePath(dir, src.Files)
		if strings.HasSuffix(file.Name.Name, "_test") && strings.HasSuffix(p, "_test.go") {
			key += "#test"
		}
		g := c.packages[key]
		if g == nil {
			g = &sourcePackage{dir: dir, name: file.Name.Name}
			c.packages[key] = g
		}
		if g.dir != dir || g.name != file.Name.Name {
			g.invalid = true
			c.result.Partial = true
		}
		g.files = append(g.files, file)
	}
	for name := range c.packages {
		if ctx.Err() != nil {
			return Bindings{}
		}
		_, _ = c.Import(name)
	}
	return c.result
}

func goPackagePath(dir string, files map[string][]byte) string {
	for root := dir; ; root = path.Dir(root) {
		if mod, found := files[path.Join(root, "go.mod")]; found {
			for line := range strings.SplitSeq(string(mod), "\n") {
				fields := strings.Fields(line)
				if len(fields) >= 2 && fields[0] == "module" {
					relative := strings.TrimPrefix(strings.TrimPrefix(dir, root), "/")
					return path.Join(strings.Trim(fields[1], "\""), relative)
				}
			}
			break
		}
		if root == "." || root == "/" {
			break
		}
	}
	// Lacking a module declaration, link only within this directory.
	return "\x00" + dir
}

func (c *goCheck) location(pos token.Pos) Location {
	p := c.fs.PositionFor(pos, false)
	return Location{p.Filename, p.Line}
}

func (c *goCheck) Import(name string) (*types.Package, error) {
	g := c.packages[name]
	if g == nil || g.invalid || g.active || c.ctx.Err() != nil {
		return nil, fmt.Errorf("package outside the available snapshot")
	}
	if g.checked != nil {
		return g.checked, nil
	}
	g.active = true
	defer func() { g.active = false }()
	info := types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	if c.flow != nil {
		info.Types = map[ast.Expr]types.TypeAndValue{}
	}
	bad := map[Location]bool{}
	cfg := types.Config{Importer: c, Sizes: types.SizesFor("gc", runtime.GOARCH), Error: func(err error) {
		c.result.Partial = true
		if e, ok := err.(types.Error); ok {
			bad[c.location(e.Pos)] = true
			if strings.Contains(e.Msg, "redeclared") || strings.Contains(e.Msg, "already declared") {
				g.invalid = true
			}
		}
	}}
	pkg, _ := cfg.Check(name, c.fs, g.files, &info)
	if pkg == nil || g.invalid || c.ctx.Err() != nil {
		return nil, fmt.Errorf("incomplete package")
	}
	g.checked = pkg
	for _, file := range g.files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncDecl:
				loc := c.location(x.Name.Pos())
				if _, ok := info.Defs[x.Name].(*types.Func); ok && !bad[loc] && x.Body != nil {
					c.result.Functions[loc] = true
					if c.flow != nil {
						c.addFlowFunction(&info, x, loc, bad)
					}
				}
			case *ast.CallExpr:
				id := goCallee(x.Fun)
				if id == nil {
					return true
				}
				b := Binding{Site: c.location(id.Pos()), Name: id.Name}
				if !bad[b.Site] {
					b.Target, b.Dynamic = c.calleeTarget(&info, x.Fun, id)
				}
				c.result.Calls = append(c.result.Calls, b)
			}
			return true
		})
	}
	return pkg, nil
}

func (c *goCheck) calleeTarget(info *types.Info, expr ast.Expr, id *ast.Ident) (Location, bool) {
	fn, ok := info.Uses[id].(*types.Func)
	if !ok || !fn.Pos().IsValid() {
		return Location{}, false
	}
	// Dispatch through an interface stays open, including a method
	// promoted from an embedded interface on a concrete struct.
	if sel, ok := uninstantiated(expr).(*ast.SelectorExpr); ok {
		if s := info.Selections[sel]; s != nil && types.IsInterface(s.Recv()) {
			return Location{}, true
		}
	}
	if sig, ok := fn.Type().(*types.Signature); ok && sig.Recv() != nil && types.IsInterface(sig.Recv().Type()) {
		return Location{}, true
	}
	return c.location(fn.Origin().Pos()), false
}
