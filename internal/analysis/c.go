package analysis

import (
	"crypto/sha256"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf16"

	ts "github.com/dcosson/treesitter-go"
	cgrammar "github.com/dcosson/treesitter-go/languages/c"
)

// CDocument contains syntax from one immutable file. It does not choose a
// preprocessor branch, expand a macro, or establish a target's types or ABI.
type CDocument struct {
	Definitions   []CDefinition `json:"definitions"`
	Uses          []CUse        `json:"uses"`
	Includes      []CInclude    `json:"includes"`
	IncludeMacros []string      `json:"includeMacros,omitempty"`
	Partial       bool          `json:"partial,omitempty"`
}

type CPoint struct {
	Name   string `json:"name"`
	Line   int    `json:"line"`
	Column int    `json:"column"` // UTF-16, like the browser inspector
	Offset int    `json:"offset"`
}

type CDefinition struct {
	CPoint
	Kind        string `json:"kind"`
	Text        string `json:"text"`
	Key         string `json:"key"`
	Owner       string `json:"owner,omitempty"`
	Start       int    `json:"start"`
	End         int    `json:"end"` // declaration, excluding a function body
	ScopeStart  int    `json:"scopeStart"`
	ScopeEnd    int    `json:"scopeEnd"`
	BodyEnd     int    `json:"bodyEnd,omitempty"`
	Local       bool   `json:"local,omitempty"` // static linkage
	Body        bool   `json:"body,omitempty"`
	Callback    bool   `json:"callback,omitempty"`
	Conditional bool   `json:"conditional,omitempty"`
}

type CUse struct {
	CPoint
	Kind     string `json:"kind"` // call, reference, type, or macro reference
	Owner    string `json:"owner,omitempty"`
	Member   bool   `json:"member,omitempty"`
	Indirect bool   `json:"indirect,omitempty"`
}

type CInclude struct {
	Path  string `json:"path"`
	Line  int    `json:"line"`
	Angle bool   `json:"angle,omitempty"`
}

var cGrammar = sync.OnceValue(cgrammar.Language)

func ParseC(source []byte) (doc *CDocument) {
	if len(source) > 512<<10 {
		return nil
	}
	defer func() {
		if recover() != nil {
			doc = nil
		}
	}()
	ctx, cancel := parseTime()
	defer cancel()
	tree := parseSyntax(ctx, cGrammar(), source)
	if tree == nil || ctx.Err() != nil {
		return nil
	}
	root := tree.RootNode()
	if root.Type() != "translation_unit" || int(root.EndByte()) != len(source) {
		return nil
	}
	w := cWalker{source: string(source), defined: map[uint32]bool{}, calls: map[uint32]bool{}, indirect: map[uint32]bool{}, static: map[uint32]bool{}, budget: 100000}
	w.lines = []int{0}
	for i, b := range source {
		if b == '\n' {
			w.lines = append(w.lines, i+1)
		}
	}
	w.doc.Partial = ts.GetErrorCost(root.GetSubtree(), tree.Arena()) != 0
	// Keep the recovery tree unless the projection parses cleanly. If the
	// deadline expires, let the next review retry instead of caching a
	// transient failure as a syntax error.
	if w.doc.Partial || cStaticMarker.Match(source) {
		if projection := cSyntaxProjection(source); projection.text != nil && ctx.Err() == nil {
			if t := parseSyntax(ctx, cGrammar(), projection.text); t != nil && ctx.Err() == nil {
				r := t.RootNode()
				if r.Type() == "translation_unit" && int(r.EndByte()) == len(source) && ts.GetErrorCost(r.GetSubtree(), t.Arena()) == 0 {
					root, w.doc.Partial = r, false
					w.prefix, w.suffix = projection.prefix, projection.suffix
					for _, span := range projection.refs {
						w.tokenUses(span[0], w.source[span[0]:span[1]], "")
					}
				}
			}
		}
		if ctx.Err() != nil {
			return nil
		}
	}
	w.walk(root, ts.Node{}, cScope{end: len(source)}, 0)
	slices.SortFunc(w.doc.Definitions, func(a, b CDefinition) int { return a.Offset - b.Offset })
	slices.SortFunc(w.doc.Uses, func(a, b CUse) int { return a.Offset - b.Offset })
	return &w.doc
}

type cScope struct {
	owner, record string
	start, end    int
	conditional   bool
}

type cWalker struct {
	prefix, suffix map[uint32]int
	source         string
	doc            CDocument
	defined, calls map[uint32]bool
	indirect       map[uint32]bool
	static         map[uint32]bool
	budget         int
	lines          []int
	last           CPoint
}

func cChildren(n ts.Node) func(func(ts.Node) bool) {
	return func(yield func(ts.Node) bool) {
		if n.IsNull() {
			return
		}
		cursor := ts.NewTreeCursor(n)
		if !cursor.GotoFirstChild() {
			return
		}
		for {
			child := cursor.CurrentNode()
			if child.IsNamed() && !child.IsExtra() && !yield(child) {
				return
			}
			if !cursor.GotoNextSibling() {
				return
			}
		}
	}
}

// Use the cursor's structural child indices for fields. Visible child indices
// differ when the grammar inserts hidden nodes or comments between fields.
func cField(n ts.Node, name string) ts.Node {
	if n.IsNull() {
		return ts.Node{}
	}
	cursor := ts.NewTreeCursor(n)
	if !cursor.GotoFirstChild() {
		return ts.Node{}
	}
	grammar, arena := cGrammar(), cursor.Tree.Arena()
	for {
		child := cursor.CurrentNode()
		if !child.IsExtra() {
			for i := 1; i < len(cursor.Stack); i++ {
				parent, entry := cursor.Stack[i-1], cursor.Stack[i]
				for _, field := range grammar.FieldMapForProduction(ts.GetProductionID(parent.Subtree, arena)) {
					if !field.Inherited && int(field.ChildIndex) == int(entry.StructuralChildIndex) && grammar.FieldName(field.FieldID) == name {
						return child
					}
				}
			}
		}
		if !cursor.GotoNextSibling() {
			return ts.Node{}
		}
	}
}

func (w *cWalker) text(n ts.Node) string {
	if n.IsNull() {
		return ""
	}
	return w.source[n.StartByte():n.EndByte()]
}

func (w *cWalker) point(n ts.Node) CPoint {
	return w.at(int(n.StartByte()), w.text(n))
}

// A generated table can have thousands of names on one line. Count the
// columns from the previous name, not from the start of the line.
func (w *cWalker) at(offset int, name string) CPoint {
	line := w.line(offset)
	start, column := w.lines[line-1], 0
	if last := w.last; last.Line == line && last.Offset <= offset {
		start, column = last.Offset, last.Column
	} else if last.Line == line && last.Offset-offset < offset-start {
		start, column = offset, last.Column-utf16Len(w.source[offset:last.Offset])
	}
	w.last = CPoint{strings.Clone(name), line, column + utf16Len(w.source[start:offset]), offset}
	return w.last
}

func utf16Len(text string) (n int) {
	for _, r := range text {
		n += utf16.RuneLen(r)
	}
	return n
}

func (w *cWalker) line(offset int) int {
	i, found := slices.BinarySearch(w.lines, offset)
	if found {
		return i + 1
	}
	return i
}
func (w *cWalker) end(n ts.Node) int { return w.line(max(int(n.StartByte()), int(n.EndByte())-1)) }

// Follow the declarator, never its parameter list or initializer. The last
// operator before the name distinguishes a function from a function pointer.
func cName(n ts.Node) (ts.Node, string) {
	last := ""
	for depth := 0; depth < 40 && !n.IsNull(); depth++ {
		switch n.Type() {
		case "identifier", "type_identifier", "field_identifier":
			return n, last
		case "pointer_declarator", "function_declarator", "array_declarator":
			last = n.Type()
		}
		next := cField(n, "declarator")
		if next.IsNull() && n.Type() == "parenthesized_declarator" {
			for child := range cChildren(n) {
				next = child
				break
			}
		}
		n = next
	}
	return ts.Node{}, ""
}

var cTokens = regexp.MustCompile(`(?s)/\*.*?\*/|//[^\n]*|(?:u8|u|U|L)?(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*')|[\p{L}\p{N}_]+|##|->|<<=?|>>=?|\.\.\.|\+\+|--|[+*/%&|^!=<>-]=|&&|\|\||[^\s]`)

func cKey(text string) string {
	// C splices physical lines before recognizing tokens or comments. Do
	// not insert a space here: a splice can also join two identifier parts.
	if strings.Contains(text, "\\") {
		text = strings.ReplaceAll(strings.ReplaceAll(text, "\\\r\n", ""), "\\\n", "")
	}
	tokens := cTokens.FindAllString(text, -1)
	tokens = slices.DeleteFunc(tokens, func(s string) bool { return strings.HasPrefix(s, "/*") || strings.HasPrefix(s, "//") })
	return strings.Join(tokens, "\x00")
}

func (w *cWalker) members(n ts.Node) string {
	var names []string
	for child := range cChildren(cField(n, "body")) {
		if child.Type() == "enumerator" {
			names = append(names, w.text(cField(child, "name")))
		} else if child.Type() == "field_declaration" {
			for item := range cChildren(child) {
				if name, _ := cName(item); !name.IsNull() {
					names = append(names, w.text(name))
				}
			}
		}
	}
	return strings.Join(names, " ")
}

func (w *cWalker) define(n, name ts.Node, kind, text, key string, scope cScope) {
	if name.IsNull() || w.defined[name.StartByte()] || len(w.text(name)) > 128 {
		return
	}
	if start, ok := w.prefix[n.StartByte()]; ok {
		attribute := w.source[start:n.StartByte()]
		text, key = attribute+text, attribute+key
	}
	if len(w.doc.Definitions) >= 4096 || len(text) > 4096 {
		w.doc.Partial = true
		return
	}
	w.defined[name.StartByte()] = true
	owner := scope.owner
	if kind == "field" || kind == "enumerator" {
		owner = scope.record
	}
	d := CDefinition{CPoint: w.point(name), Kind: kind, Text: strings.TrimSpace(text), Key: cKey(key), Owner: owner,
		Start: w.line(int(n.StartByte())), End: w.end(n), ScopeStart: scope.start, ScopeEnd: scope.end, Conditional: scope.conditional}
	// Choose the compact representation by token count in bytes. Otherwise
	// formatting alone could move only one side across the preview limit.
	if len(d.Key) > 4096 {
		d.Key = fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(d.Key)))
	}
	// A declaration can introduce thousands of names. Read its storage class
	// once, rather than scanning the same sibling list for every declarator.
	local, known := w.static[n.StartByte()]
	if !known {
		for child := range cChildren(n) {
			if child.Type() == "storage_class_specifier" && w.text(child) == "static" {
				local = true
				break
			}
		}
		w.static[n.StartByte()] = local
	}
	d.Local = local
	if kind == "function" {
		body := cField(n, "body")
		if !body.IsNull() {
			d.Body, d.BodyEnd = true, w.end(body)
			d.End = w.line(int(body.StartByte()))
		}
	}
	w.doc.Definitions = append(w.doc.Definitions, d)
}

func (w *cWalker) declaration(n ts.Node, scope cScope) {
	typ := cField(n, "type")
	first := cField(n, "declarator")
	if first.IsNull() {
		return
	}
	prefix := w.source[n.StartByte():first.StartByte()]
	keyPrefix := prefix
	if body := cField(typ, "body"); !body.IsNull() {
		keyPrefix = w.source[n.StartByte():body.StartByte()] + "{" + w.members(typ) + "}" + w.source[body.EndByte():first.StartByte()]
	}
	for declarator := range cChildren(n) {
		if declarator.StartByte() < first.StartByte() {
			continue
		}
		name, operator := cName(declarator)
		if name.IsNull() {
			if declarator.Type() == "bitfield_clause" && len(w.doc.Definitions) > 0 {
				d := &w.doc.Definitions[len(w.doc.Definitions)-1]
				if d.Kind == "field" {
					d.Text += w.text(declarator)
					d.Key += "\x00" + cKey(w.text(declarator))
				}
			}
			continue
		}
		kind := "variable"
		switch n.Type() {
		case "type_definition":
			kind = "typedef"
		case "field_declaration":
			kind = "field"
		case "parameter_declaration":
			kind = "parameter"
		default:
			if operator == "function_declarator" {
				kind = "function"
			}
		}
		part := w.text(declarator)
		if end, ok := w.suffix[declarator.EndByte()]; ok {
			part = w.source[declarator.StartByte():end]
		}
		text, key := prefix+part, keyPrefix+part
		// Retain the full declaration and compare initializer tokens, even
		// when a large data table cannot fit in a declaration preview.
		if kind == "variable" && len(text) > 4096 && declarator.Type() == "init_declarator" {
			if decl := cField(declarator, "declarator"); !decl.IsNull() {
				text = prefix + w.text(decl) + " = …"
			}
		}
		count := len(w.doc.Definitions)
		w.define(n, name, kind, text, key, scope)
		if len(w.doc.Definitions) > count && operator != "function_declarator" {
			for d := declarator; !d.IsNull(); d = cField(d, "declarator") {
				if d.Type() == "function_declarator" {
					w.doc.Definitions[count].Callback = true
					break
				}
			}
		}
	}
}

func (w *cWalker) walk(n, parent ts.Node, scope cScope, depth int) {
	w.budget--
	if depth > 160 || w.budget < 0 || len(w.doc.Uses) >= 16000 {
		w.doc.Partial = true
		return
	}
	if n.IsMissing() || n.Type() == "ERROR" {
		w.doc.Partial = true
		return
	}
	switch n.Type() {
	case "preproc_if", "preproc_ifdef", "preproc_elif", "preproc_else":
		scope.conditional = true
	case "function_definition":
		name, op := cName(cField(n, "declarator"))
		body := cField(n, "body")
		if name.IsNull() || op != "function_declarator" || body.IsNull() {
			w.doc.Partial = true
			return
		}
		text := w.source[n.StartByte():body.StartByte()]
		w.define(n, name, "function", text, text, scope)
		scope.owner, scope.start, scope.end = w.text(name), int(n.StartByte()), int(n.EndByte())
	case "compound_statement":
		scope.start, scope.end = int(n.StartByte()), int(n.EndByte())
	case "for_statement":
		scope.start, scope.end = int(n.StartByte()), int(n.EndByte())
	case "function_declarator":
		if scope.owner == "" {
			if name, _ := cName(n); !name.IsNull() {
				scope.owner, scope.start, scope.end = w.text(name), int(n.StartByte()), int(n.EndByte())
			}
		}
	case "declaration", "type_definition", "field_declaration", "parameter_declaration":
		w.declaration(n, scope)
		if n.Type() == "type_definition" {
			if name, _ := cName(cField(n, "declarator")); !name.IsNull() {
				scope.record = w.text(name)
			}
		}
	case "struct_specifier", "union_specifier", "enum_specifier":
		name, body := cField(n, "name"), cField(n, "body")
		if !name.IsNull() && (!body.IsNull() || parent.Type() == "declaration" && cField(parent, "declarator").IsNull()) {
			text, key := w.text(n), w.text(n)
			if !body.IsNull() {
				key = w.source[n.StartByte():body.StartByte()] + "{" + w.members(n) + "}"
			}
			w.define(n, name, strings.TrimSuffix(n.Type(), "_specifier"), text, key, scope)
			scope.record = w.text(name)
		}
	case "enumerator":
		name := cField(n, "name")
		w.define(n, name, "enumerator", w.text(n), w.text(n), scope)
	case "preproc_def", "preproc_function_def":
		name := cField(n, "name")
		w.define(n, name, "macro", w.text(n), n.Type()+" "+w.text(n), scope)
		scope.owner, scope.start, scope.end = w.text(name), int(n.StartByte()), int(n.EndByte())
		for param := range cChildren(cField(n, "parameters")) {
			if param.Type() == "identifier" {
				w.define(param, param, "parameter", w.text(param), w.text(param), scope)
			}
		}
	case "preproc_include":
		path := cField(n, "path")
		value := w.text(path)
		if path.Type() == "string_literal" || path.Type() == "system_lib_string" {
			if len(value) >= 2 && len(value) < 1024 {
				w.doc.Includes = append(w.doc.Includes, CInclude{value[1 : len(value)-1], w.line(int(path.StartByte())), strings.HasPrefix(value, "<")})
			}
		} else if path.Type() == "identifier" && value != "" {
			// A computed include is valid syntax. It cannot supply a path
			// until the preprocessor has expanded the identifier.
			w.doc.IncludeMacros = append(w.doc.IncludeMacros, value)
			w.tokenUses(int(path.StartByte()), value, scope.owner)
		} else {
			w.doc.Partial = true
		}
		return
	case "call_expression":
		function := cField(n, "function")
		if name, indirect := cCallee(function); !name.IsNull() {
			w.calls[name.StartByte()] = true
			w.indirect[name.StartByte()] = indirect
		}
	case "identifier", "type_identifier", "field_identifier":
		if !w.defined[n.StartByte()] && parent.Type() != "goto_statement" && parent.Type() != "labeled_statement" {
			kind := "reference"
			if w.calls[n.StartByte()] {
				kind = "call"
			} else if n.Type() == "type_identifier" {
				kind = "type"
			}
			w.doc.Uses = append(w.doc.Uses, CUse{w.point(n), kind, scope.owner, n.Type() == "field_identifier", w.indirect[n.StartByte()]})
		}
	case "preproc_arg":
		w.tokenUses(int(n.StartByte()), w.text(n), scope.owner)
		return
	case "comment", "string_literal", "char_literal":
		return
	}
	for child := range cChildren(n) {
		w.walk(child, n, scope, depth+1)
	}
}

var cIdentifier = regexp.MustCompile(`^[\p{L}_][\p{L}\p{N}_]*$`)

func cCallee(n ts.Node) (ts.Node, bool) {
	indirect := false
	for depth := 0; depth < 40 && !n.IsNull(); depth++ {
		switch n.Type() {
		case "identifier":
			return n, indirect
		case "field_expression":
			return cField(n, "field"), true
		case "pointer_expression", "subscript_expression":
			indirect = true
			n = cField(n, "argument")
		case "parenthesized_expression":
			var child ts.Node
			for item := range cChildren(n) {
				child = item
				break
			}
			n = child
		default:
			return ts.Node{}, false
		}
	}
	return ts.Node{}, false
}

func (w *cWalker) tokenUses(base int, text, owner string) {
	if len(text) > 16384 {
		w.doc.Partial = true
		return
	}
	for _, span := range cTokens.FindAllStringIndex(text, -1) {
		if len(w.doc.Uses) >= 16000 {
			w.doc.Partial = true
			break
		}
		name := text[span[0]:span[1]]
		if !cIdentifier.MatchString(name) || len(name) > 128 {
			continue
		}
		w.doc.Uses = append(w.doc.Uses, CUse{w.at(base+span[0], name), "macro reference", owner, false, false})
	}
}

func cIndex(source []byte) (Snapshot, bool) {
	doc := ParseC(source)
	if doc == nil {
		return Snapshot{}, false
	}
	symbols := Symbols{C: doc}
	byName := map[string][]CDefinition{}
	for _, d := range doc.Definitions {
		byName[d.Name] = append(byName[d.Name], d)
		if d.Kind == "function" && d.Owner == "" {
			symbols.Functions = append(symbols.Functions, Symbol{Name: d.Name, Line: d.Start, End: max(d.End, d.BodyEnd), FileLocal: d.Local})
		}
	}
	for _, use := range doc.Uses {
		if use.Kind != "call" || use.Member || use.Indirect {
			continue
		}
		shadowed, local := false, false
		for _, d := range byName[use.Name] {
			if d.Kind == "function" {
				local = local || d.Local
			} else if d.Kind == "macro" || (d.Kind == "variable" || d.Kind == "parameter") && d.ScopeStart <= use.Offset && use.Offset < d.ScopeEnd && d.Offset <= use.Offset {
				shadowed = true
			}
		}
		if !shadowed {
			symbols.Calls = append(symbols.Calls, Symbol{Name: use.Name, Line: use.Line, End: use.Line, FileLocal: local})
		}
	}
	return Snapshot{Facts: Facts{}, Symbols: symbols}, true
}
