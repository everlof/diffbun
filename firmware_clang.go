package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	fw "review-lens/internal/firmware"
)

type cCheck struct {
	Key, Compiler, Status string
	Notes                 []cNote
	Layouts               []string
}

// Never invoke the driver from the compilation database. The front end
// receives a closed virtual filesystem and explicitly reconstructed flags.
func checkUnit(ctx context.Context, in cInput) cCheck {
	result := cCheck{Status: "Compiler unavailable. Syntax navigation remains available."}
	if len(in.Limits) > 0 || in.sources[in.File] == "" {
		result.Status = "Compilation inputs are incomplete."
		return result
	}
	if !sandboxAvailable() || ctx.Err() != nil {
		return result
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	work, err := os.MkdirTemp("", "lens-c-")
	if err != nil {
		return result
	}
	defer os.RemoveAll(work)
	run := func(args ...string) ([]byte, bool) {
		cmd := sandboxCommand(append([]string{"/usr/bin/clang"}, args...), work, work, false)
		return runTypeTool(ctx, work, cmd, "")
	}
	version, ok := run("--version")
	if !ok {
		return result
	}
	result.Compiler, _, _ = strings.Cut(string(version), "\n")
	result.Key = fw.Identity([]any{"clang-v5", version, in.Key})
	cache := filepath.Join(CacheDir(), "analysis", "clang", result.Key+".json")
	var hit cCheck
	if readAnalysisJSON(cache, 2<<20, &hit) && hit.Key == result.Key {
		return hit
	}
	var roots []map[string]string
	for name, text := range in.sources {
		local := filepath.Join(work, fmt.Sprintf("input-%d", len(roots)))
		if !fw.Path(name) || os.WriteFile(local, []byte(text), 0600) != nil {
			return result
		}
		roots = append(roots, map[string]string{"type": "file", "name": "/snapshot/" + name, "external-contents": local})
	}
	vfs, _ := json.Marshal(map[string]any{"version": 0, "case-sensitive": true, "use-external-names": false, "fallthrough": false, "roots": roots})
	overlay := filepath.Join(work, "tree.json")
	if os.WriteFile(overlay, vfs, 0600) != nil {
		return result
	}
	args := []string{"-cc1", "-x", "c", "-nostdsysteminc", "-nobuiltininc", "-ivfsoverlay", overlay, "-w", "-ferror-limit", "2"}
	if in.Standard != "" {
		args = append(args, "-std="+in.Standard)
	}
	target := in.Target
	if slices.Contains(in.Options, "-mthumb") && (strings.HasPrefix(target, "arm-") || strings.HasPrefix(target, "armv")) {
		target = "thumb" + strings.TrimPrefix(target, "arm")
	}
	if target != "" {
		args = append(args, "-triple", target)
	}
	if in.CPU != "" {
		args = append(args, "-target-cpu", in.CPU)
	}
	if in.ABI != "" {
		args = append(args, "-target-abi", in.ABI)
	}
	if in.Optimization != "" {
		args = append(args, in.Optimization)
	}
	for _, o := range in.Options {
		switch o {
		case "-funsigned-char":
			o = "-fno-signed-char"
		case "-fsigned-char":
			o = "-fsigned-char"
		case "-fshort-wchar":
			o = "-fwchar-type=short"
		case "-mthumb":
			if strings.HasPrefix(target, "thumb") {
				continue
			}
			result.Status = "Select a Thumb target triple to inspect this unit."
			return result
		}
		args = append(args, o)
	}
	// Ask the same front end for target properties on an empty input.
	// Project defines, forced headers and source cannot change this model.
	var model cIntegerModel
	if macros, ok := run(append(args, "-E", "-dM", "-")...); ok {
		model = integerModel(macros)
	}
	args = append(args, "-ast-dump=json", "-fdump-record-layouts-complete")
	args = append(args, in.Defines...)
	for _, set := range []struct {
		flag  string
		names []string
	}{{"-iquote", in.Quote}, {"-I", in.Includes}, {"-isystem", in.System}, {"-include", in.Forced}} {
		for _, dir := range set.names {
			args = append(args, set.flag, path.Join("/snapshot", dir))
		}
	}
	data, ok := run(append(args, "/snapshot/"+in.File)...)
	if !ok || !readClang(data, in.File, in.sources, model, &result) {
		result.Status = "Clang could not check this snapshot within the limits. Check target flags and missing headers."
		return result
	}
	result.Status = "Clang preview for this translation unit. Only captured headers are visible."
	if in.Target == "" {
		result.Status += " Using the local Clang target. No board ABI was specified."
	}
	if len(result.Notes) == 1000 || len(result.Layouts) == 100 {
		result.Status += " Lists end after 1000 notes and 100 record layouts."
	}
	writeAnalysisJSON(cache, 2<<20, result)
	return result
}

type clangPoint struct {
	File                      string
	Offset                    *int
	SpellingLoc, ExpansionLoc *clangPoint
}
type clangType struct{ QualType, DesugaredQualType string }

func (t clangType) canonical() string {
	if t.DesugaredQualType != "" {
		return t.DesugaredQualType
	}
	return t.QualType
}

type cIntegerModel map[string]int

func integerModel(macros []byte) cIntegerModel {
	m := cIntegerModel{}
	for line := range strings.SplitSeq(string(macros), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[0] != "#define" {
			continue
		}
		switch f[1] {
		case "__CHAR_BIT__", "__CHAR_UNSIGNED__", "__SHRT_WIDTH__", "__INT_WIDTH__", "__LONG_WIDTH__", "__LLONG_WIDTH__", "__STDC_VERSION__":
			m[f[1]], _ = strconv.Atoi(strings.TrimSuffix(f[2], "L"))
		}
	}
	return m
}

func (m cIntegerModel) integer(t clangType) (bits int, unsigned bool) {
	name := t.canonical()
	unsigned = strings.HasPrefix(name, "unsigned ") || name == "char" && m["__CHAR_UNSIGNED__"] != 0
	switch strings.TrimPrefix(name, "unsigned ") {
	case "char", "signed char":
		bits = m["__CHAR_BIT__"]
	case "short":
		bits = m["__SHRT_WIDTH__"]
	case "int":
		bits = m["__INT_WIDTH__"]
	case "long":
		bits = m["__LONG_WIDTH__"]
	case "long long":
		bits = m["__LLONG_WIDTH__"]
	}
	return
}

func (m cIntegerModel) conversion(from, to clangType, arithmetic bool) string {
	label := from.QualType + " → " + to.QualType
	a, ua := m.integer(from)
	b, ub := m.integer(to)
	if a <= 0 || b <= 0 {
		return label
	}
	label += fmt.Sprintf(" · %d → %d bits", a, b)
	if a > b {
		label += " · narrowing"
	} else if arithmetic && a < b && to.canonical() == "int" {
		label += " · integer promotion"
	}
	if ua != ub {
		if ub {
			label += " · signed to unsigned"
		} else {
			label += " · unsigned to signed"
		}
	}
	if ub && (!ua || a > b) {
		label += fmt.Sprintf(" · reduced modulo 2^%d", b)
	} else if !ub && (a > b || ua && a == b) {
		label += " · some input values are outside the signed range"
	}
	return label
}

type clangNode struct {
	ID, Kind, Name, CastKind, Opcode string
	Type                             clangType
	Loc                              clangPoint
	Range                            struct{ Begin, End clangPoint }
	ReferencedDecl                   struct{ ID, Name string }
	Inner                            []clangNode
}

func readClang(data []byte, file string, sources map[string]string, model cIntegerModel, r *cCheck) bool {
	start := bytes.Index(data, []byte("{\n  \"id\":"))
	if start < 0 {
		return false
	}
	var root clangNode
	if json.Unmarshal(data[start:], &root) != nil || root.Kind != "TranslationUnitDecl" {
		return false
	}
	lines := map[string][]int{}
	for name, s := range sources {
		for i, b := range []byte(s) {
			if b == '\n' {
				lines[name] = append(lines[name], i)
			}
		}
	}
	var current string
	// Clang names a file only when it isn't the one of the location before.
	// In a macro the spelling is written first, and counts as one.
	enter := func(p clangPoint) {
		if p.File != "" {
			current = strings.TrimPrefix(p.File, "/snapshot/")
		}
	}
	point := func(p clangPoint) cLocation {
		if p.SpellingLoc != nil {
			enter(*p.SpellingLoc)
		}
		if p.ExpansionLoc != nil {
			p = *p.ExpansionLoc
		}
		enter(p)
		text, ok := sources[current]
		if !ok || p.Offset == nil || *p.Offset < 0 || *p.Offset >= len(text) {
			return cLocation{}
		}
		indices := lines[current]
		i := sort.SearchInts(indices, *p.Offset)
		a, b := 0, len(text)
		if i > 0 {
			a = indices[i-1] + 1
		}
		if i < len(indices) {
			b = indices[i]
		}
		return cLocation{current, i + 1, shortC(text[a:b])}
	}
	decl := map[string]cLocation{}
	records := map[string]bool{}
	// One device header can fill the list. The notes on the unit's own file
	// come first, and those on its headers get the room that is left.
	var headers []cNote
	var walk func(*clangNode, int, bool)
	walk = func(n *clangNode, depth int, arithmetic bool) {
		if len(r.Notes) >= 1000 || depth > 128 {
			return
		}
		here := point(n.Loc)
		begin := point(n.Range.Begin)
		point(n.Range.End)
		if here.Path == "" {
			here = begin
		}
		if here.Path != "" {
			note := cNote{cLocation: here}
			typ := n.Type.QualType
			switch n.Kind {
			case "RecordDecl":
				if n.Name != "" {
					records[n.Name] = true
				}
			case "FunctionDecl", "ParmVarDecl", "VarDecl", "FieldDecl", "TypedefDecl", "EnumConstantDecl":
				decl[n.ID] = here
				if n.Name != "" {
					note.Kind = "Declaration"
					note.Explanation = n.Name + " · " + typ
				}
			case "DeclRefExpr":
				if dest, ok := decl[n.ReferencedDecl.ID]; ok {
					note.Kind = "Binding"
					note.Explanation = n.ReferencedDecl.Name + " · " + typ
					note.Related = []cLocation{dest}
				}
			case "ImplicitCastExpr", "CStyleCastExpr":
				if n.CastKind == "IntegralCast" && len(n.Inner) > 0 {
					note.Kind = "Integer conversion"
					note.Explanation = model.conversion(n.Inner[0].Type, n.Type, arithmetic && n.Kind == "ImplicitCastExpr")
				}
			case "BinaryOperator":
				switch n.Opcode {
				case "/", "%", "*", "+", "-", "<<", ">>":
					note.Kind = "Arithmetic"
					note.Explanation = n.Opcode + " · " + typ
					if width, unsigned := model.integer(n.Type); width > 0 {
						note.Explanation += fmt.Sprintf(" · %d bits", width)
						if n.Opcode == "/" && (unsigned || model["__STDC_VERSION__"] >= 199901) {
							note.Explanation += " · integer division truncates toward zero when defined"
						}
						if unsigned && strings.Contains("+-*", n.Opcode) {
							note.Explanation += fmt.Sprintf(" · wraps modulo 2^%d", width)
						}
					}
				}
			}
			if note.Kind != "" && len(note.Explanation) <= 500 {
				if here.Path == file {
					r.Notes = append(r.Notes, note)
				} else if len(headers) < 1000 {
					headers = append(headers, note)
				}
			}
		}
		for i := range n.Inner {
			walk(&n.Inner[i], depth+1, n.Kind == "BinaryOperator" && n.Opcode != "=" && n.Opcode != ",")
		}
	}
	walk(&root, 0, false)
	r.Notes = append(r.Notes, headers[:min(len(headers), 1000-len(r.Notes))]...)
	for _, layout := range strings.Split(string(data[:start]), "*** Dumping AST Record Layout") {
		layout = strings.TrimSpace(layout)
		head, _, _ := strings.Cut(layout, "\n")
		words := strings.Fields(head)
		if len(words) == 4 && records[words[3]] && len(layout) < 8192 && len(r.Layouts) < 100 {
			r.Layouts = append(r.Layouts, layout)
		}
	}
	return true
}
