package analysis

import (
	"context"
	"strings"
	"sync"

	ts "github.com/dcosson/treesitter-go"
	"github.com/dcosson/treesitter-go/languages/tsx"
	"github.com/dcosson/treesitter-go/parser"
)

// The TSX grammar handles JS, JSX and ordinary TS in one pass. Keep one
// immutable grammar and a fresh parser per blob. Incomplete trees must never
// turn parser recovery into apparent removals.
var webGrammar = sync.OnceValue(tsx.Language)

// The parser only stops at its deadline while it reads a token. When that
// passes in the recovery from a syntax error, it goes round without an end.
// It asks for the deadline there too, so leave it from this call.
type parseContext struct{ context.Context }

func (c parseContext) Done() <-chan struct{} {
	if err := c.Err(); err != nil {
		panic(err)
	}
	return c.Context.Done()
}

// Don't wait for a parser that is late: one step can take minutes in a file
// with a hundred thousand open brackets.
func parseSyntax(ctx context.Context, grammar *ts.Language, source []byte) *ts.Tree {
	done := make(chan *ts.Tree, 1)
	parsers.Add(1)
	go func() {
		var tree *ts.Tree
		defer func() {
			_ = recover()
			parsers.Add(-1)
			done <- tree
		}()
		p := parser.NewParser()
		p.SetLanguage(grammar)
		tree = p.ParseString(parseContext{ctx}, source)
	}()
	select {
	case tree := <-done:
		return tree
	case <-ctx.Done():
		return nil
	}
}

type webNode struct {
	kind, text string
	line, end  int
	kids       []webNode
}

func parseWeb(data []byte) (root webNode, ok bool) {
	if len(data) > 1<<20 {
		return webNode{}, false
	}
	// A malformed source or parser failure must not take down a served review.
	defer func() {
		if recover() != nil {
			root, ok = webNode{}, false
		}
	}()
	ctx, cancel := parseTime()
	defer cancel()
	t := parseSyntax(ctx, webGrammar(), data)
	if t == nil || ctx.Err() != nil {
		return webNode{}, false
	}
	r := t.RootNode()
	if r.Type() != "program" || int(r.EndByte()) != len(data) || ts.GetErrorCost(r.GetSubtree(), t.Arena()) != 0 {
		return webNode{}, false
	}
	// A cursor visits each edge once, including long flat blocks. Keep only
	// named syntax and borrow text until compact facts have been extracted.
	src := string(data)
	cursor := ts.NewTreeCursor(r)
	budget := 100000
	var visit func(int) (webNode, bool)
	visit = func(depth int) (webNode, bool) {
		budget--
		n := cursor.CurrentNode()
		if depth > 160 || budget < 0 || n.IsMissing() || n.Type() == "ERROR" {
			return webNode{}, false
		}
		node := webNode{kind: n.Type(), text: src[n.StartByte():n.EndByte()], line: int(n.StartPoint().Row) + 1, end: int(n.EndPoint().Row) + 1}
		if n.NamedChildCount() != 0 && cursor.GotoFirstChild() {
			node.kids = make([]webNode, 0, min(n.NamedChildCount(), 64))
			for {
				if child := cursor.CurrentNode(); child.IsNamed() && !child.IsExtra() {
					v, valid := visit(depth + 1)
					if !valid {
						return webNode{}, false
					}
					node.kids = append(node.kids, v)
				}
				if !cursor.GotoNextSibling() {
					break
				}
			}
			cursor.GotoParent()
		}
		return node, true
	}
	return visit(0)
}

func (n webNode) at(i int) webNode {
	if i < 0 || i >= len(n.kids) {
		return webNode{}
	}
	return n.kids[i]
}
func (n webNode) last() webNode { return n.at(len(n.kids) - 1) }
func (n webNode) child(kind string) webNode {
	for _, c := range n.kids {
		if c.kind == kind {
			return c
		}
	}
	return webNode{}
}
func (n webNode) unwrap() webNode {
	for n.kind == "parenthesized_expression" && len(n.kids) == 1 {
		n = n.kids[0]
	}
	return n
}

// Accept identifier paths only. Arbitrary computed keys, templates and
// function calls are not stable identities for before/after matching.
func (n webNode) path() string {
	if len(n.text) > 128 {
		return ""
	}
	switch n.kind {
	case "identifier", "property_identifier", "shorthand_property_identifier_pattern", "shorthand_property_identifier", "type_identifier", "this":
		return n.text
	case "member_expression":
		if len(n.kids) == 2 && n.last().kind == "property_identifier" {
			base := n.at(0).path()
			if base != "" && n.text == base+"."+n.last().text {
				return n.text
			}
		}
	}
	return ""
}
func (n webNode) literal() string {
	if len(n.text) > 80 {
		return ""
	}
	switch n.kind {
	case "true", "false", "null", "undefined":
		return n.text
	case "number":
		if decimal(n.text) {
			return n.text
		}
	case "string":
		if len(n.text) >= 2 && !strings.ContainsAny(n.text, "\\\n\r") {
			return n.text
		}
	}
	return ""
}

func (n webNode) operator() string {
	if len(n.kids) != 2 {
		return ""
	}
	left, right := len(n.kids[0].text), len(n.text)-len(n.kids[1].text)
	if left > right {
		return ""
	}
	return strings.TrimSpace(n.text[left:right])
}
