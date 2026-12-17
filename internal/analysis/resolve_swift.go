package analysis

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Swift emits one JSON syntax tree per source file. Bind calls using the
// compiler's declaration IDs within this invocation, never mangled names
// guessed from source text. Unrecognized formats yield no confirmations.
var swiftResolver = &Resolver{
	Name: "Swift", Compiler: "swiftc", MaxFiles: 16, MaxBytes: 256 << 10, Resolve: resolveSwift,
}

func resolveSwift(ctx context.Context, src Sources) Bindings {
	if src.Compile == nil {
		return Bindings{}
	}
	var paths []string
	for p, data := range src.Files {
		// Conditional builds, user-defined macros and compiler directives
		// need project settings which a standalone check cannot reproduce.
		if bytes.ContainsAny(data, "#") || bytes.Contains(data, []byte(" macro ")) {
			return Bindings{}
		}
		paths = append(paths, p)
	}
	slices.Sort(paths)
	input := map[string][]byte{}
	original := map[string]string{}
	for i, p := range paths {
		name := fmt.Sprintf("f%d.swift", i)
		input[name] = src.Files[p]
		original[name] = p
	}
	raw, ok := src.Compile(ctx, input)
	if !ok || ctx.Err() != nil {
		return Bindings{}
	}
	return swiftBindings(raw, original, src.Files)
}

type swiftNode = map[string]any

func swiftBindings(raw []byte, original map[string]string, files map[string][]byte) Bindings {
	result := Bindings{Functions: map[Location]bool{}}
	symbols := newSwiftSymbols()
	dest := map[string]Location{}
	var ids []string
	seen := map[string]bool{}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	for {
		var tree swiftNode
		if err := decoder.Decode(&tree); err == io.EOF {
			break
		} else if err != nil {
			return Bindings{}
		}
		name, _ := tree["filename"].(string)
		file := original[name]
		if tree["_kind"] != "source_file" || file == "" || seen[name] {
			return Bindings{}
		}
		seen[name] = true
		source := files[file]
		var newlines []int
		for i, c := range source {
			if c == '\n' {
				newlines = append(newlines, i)
			}
		}
		at := func(node swiftNode) Location {
			span, _ := node["range"].(swiftNode)
			start, ok := span["start"].(float64)
			if !ok || start < 0 || start >= float64(len(source)) {
				return Location{}
			}
			line, _ := slices.BinarySearch(newlines, int(start))
			return Location{file, line + 1}
		}
		walkSwift(tree, func(node swiftNode) {
			symbols.record(node, file, source, newlines)
			switch node["_kind"] {
			case "func_decl":
				id, _ := node["usr"].(string)
				loc := at(node)
				if id != "" && loc.Line != 0 && node["body"] != nil {
					result.Functions[loc] = true
					dest[id] = loc
				}
			case "call_expr":
				fn, _ := node["fn"].(swiftNode)
				if fn["_kind"] == "dot_syntax_call_expr" {
					fn, _ = fn["fn"].(swiftNode)
				}
				if fn["_kind"] != "declref_expr" {
					return
				}
				ref, _ := fn["decl"].(swiftNode)
				id, _ := ref["decl_usr"].(string)
				base, _ := ref["base_name"].(string)
				site := at(fn)
				if site.Line == 0 || base == "" || !strings.HasPrefix(id, "s:") {
					return
				}
				result.Calls = append(result.Calls, Binding{Site: site, Name: base, Defaults: swiftDefaults(node, id)})
				ids = append(ids, id)
			}
		})
	}
	if len(seen) != len(files) {
		return Bindings{}
	}
	for i, id := range ids {
		result.Calls[i].Target = dest[id]
	}
	result.Symbols = symbols.finish()
	return result
}

// Omission is conclusive only when the compiler inserted a default
// expression owned by the very declaration this call resolved to.
func swiftDefaults(call swiftNode, id string) []string {
	list, _ := call["args"].(swiftNode)
	args, _ := list["args"].([]any)
	var result []string
	for _, item := range args {
		arg, _ := item.(swiftNode)
		expr, _ := arg["expr"].(swiftNode)
		owner, _ := expr["default_args_owner"].(swiftNode)
		label, _ := arg["label"].(string)
		if expr["_kind"] == "default_argument_expr" && owner["decl_usr"] == id && label != "" {
			result = append(result, label)
		}
	}
	return result
}

func walkSwift(value any, visit func(swiftNode)) {
	switch v := value.(type) {
	case []any:
		for _, x := range v {
			walkSwift(x, visit)
		}
	case swiftNode:
		visit(v)
		for _, x := range v {
			walkSwift(x, visit)
		}
	}
}
