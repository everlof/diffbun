package analysis

import (
	"bytes"
	"slices"
	"strings"
	"unicode/utf16"
)

// Swift can repeat a subtree for the original and processed initializer.
// Merge those occurrences, including the call role on the function reference.
type swiftPosition struct {
	file   string
	offset int
}

type swiftSymbols struct {
	ids       map[string]int
	positions map[swiftPosition]int
	types     map[string]int
	metatypes map[string]TypedSymbol
	list      []TypedSymbol
}

func newSwiftSymbols() *swiftSymbols {
	return &swiftSymbols{
		ids: map[string]int{}, positions: map[swiftPosition]int{},
		types: map[string]int{}, metatypes: map[string]TypedSymbol{},
	}
}

// A nominal declaration has a metatype. Link only plain values with the
// matching compiler identity, before demangling destroys module information.
// In particular, do not unwrap optional or generic types by spelling.
func (s *swiftSymbols) finish() []TypedSymbol {
	out := s.list[:0]
	for _, symbol := range s.list {
		if symbol.Name == "" {
			// A type expression (e.g. Cart()) carries only its metatype.
			// The browser additionally verifies the exact source token.
			d, local := s.metatypes[symbol.Type]
			if !local {
				continue
			}
			symbol.ID, symbol.Name = d.ID, d.Name
		}
		symbol.TypeID = s.types[symbol.Type]
		out = append(out, symbol)
	}
	return out
}

func swiftString(node swiftNode, key string) string {
	s, _ := node[key].(string)
	return s
}

func swiftName(node swiftNode) string {
	name, _ := node["name"].(swiftNode)
	base, _ := name["base_name"].(swiftNode)
	return swiftString(base, "name")
}

func (s *swiftSymbols) record(node swiftNode, file string, source []byte, newlines []int) {
	var name, usr, typ string
	var decl, call bool
	at := "start"
	kind := swiftString(node, "_kind")
	switch kind {
	case "type_expr":
		typ = swiftString(node, "type")
		if !strings.HasSuffix(typ, "mD") {
			return
		}
	case "class_decl", "struct_decl", "enum_decl", "func_decl", "var_decl", "parameter_list":
		d := node
		if kind == "parameter_list" {
			// A single unparenthesized closure parameter has an exact
			// position. Never guess offsets for a list of parameters.
			args, _ := node["params"].([]any)
			if len(args) != 1 {
				return
			}
			d, _ = args[0].(swiftNode)
		}
		name, usr, typ = swiftName(d), swiftString(d, "usr"), swiftString(d, "interface_type")
		decl = true
	case "declref_expr", "member_ref_expr", "call_expr":
		if kind == "call_expr" {
			call = true
			node, _ = node["fn"].(swiftNode)
			if node["_kind"] == "dot_syntax_call_expr" {
				node, _ = node["fn"].(swiftNode)
			}
			if node["_kind"] != "declref_expr" && node["_kind"] != "member_ref_expr" {
				return
			}
		}
		if node["_kind"] == "member_ref_expr" {
			at = "end"
		}
		ref, _ := node["decl"].(swiftNode)
		name, usr, typ = swiftString(ref, "base_name"), swiftString(ref, "decl_usr"), swiftString(ref, "type_usr")
	default:
		return
	}
	span, _ := node["range"].(swiftNode)
	start, ok := span[at].(float64)
	if !ok || start < 0 || start >= float64(len(source)) || (name == "" && kind != "type_expr") || len(name) > 256 || node["implicit"] == true {
		return
	}
	off := int(start)
	nominal := kind == "class_decl" || kind == "struct_decl" || kind == "enum_decl"
	if kind == "func_decl" || nominal {
		keyword := strings.TrimSuffix(kind, "_decl")
		if kind == "class_decl" && bytes.HasPrefix(source[off:], []byte("actor")) {
			keyword = "actor"
		}
		if !bytes.HasPrefix(source[off:], []byte(keyword)) {
			return
		}
		off = len(source) - len(bytes.TrimLeft(source[off+len(keyword):], " \r\n\t"))
	}
	if !bytes.HasPrefix(source[off:], []byte(name)) {
		return
	}
	pos := swiftPosition{file, off}
	if i, ok := s.positions[pos]; ok {
		s.list[i].Call = s.list[i].Call || call
		return
	}
	line, _ := slices.BinarySearch(newlines, off)
	begin := 0
	if line > 0 {
		begin = newlines[line-1] + 1
	}
	if off-begin > 16384 {
		return
	}
	col := 0
	for _, r := range string(source[begin:off]) {
		col += utf16.RuneLen(r)
	}
	id := 0
	if strings.HasPrefix(usr, "s:") {
		if s.ids[usr] == 0 {
			s.ids[usr] = len(s.ids) + 1
		}
		id = s.ids[usr]
		if nominal && typ == "$s"+usr[2:]+"mD" {
			s.types["$s"+usr[2:]+"D"] = id
			s.metatypes[typ] = TypedSymbol{ID: id, Name: name}
		}
	}
	s.positions[pos] = len(s.list)
	s.list = append(s.list, TypedSymbol{Path: file, Line: line + 1, Column: col, Name: name, Type: typ, ID: id, Decl: decl, Call: call})
}
