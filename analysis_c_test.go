package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"review-lens/internal/analysis"
)

func TestCRevisionSourcesAndAPIs(t *testing.T) {
	root := sourceFixture(t)
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	sourceWrite(t, root, "include/device.h", "#ifndef DEVICE_H\n#define DEVICE_H\n#define RATE 10\nint read_value(int count);\n#endif\n")
	sourceWrite(t, root, "include/common.h", "typedef unsigned tick_t;\n")
	sourceWrite(t, root, "src/device.c", "#include <device.h>\n#include <common.h>\nint read_value(int count) { return count * RATE; }\n")
	sourceWrite(t, root, "src/removed.c", "int removed(void) { return 1; }\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "C base")
	sourceGit(t, root, "mv", "include/device.h", "include/reader.h")
	sourceWrite(t, root, "include/reader.h", "#ifndef DEVICE_H\n#define DEVICE_H\n#define RATE 10\nint read_value(long count);\n#endif\n")
	sourceWrite(t, root, "src/device.c", "#include <reader.h>\n#include <common.h>\nint read_value(long count) { return count * RATE; }\n")
	sourceGit(t, root, "rm", "src/removed.c")
	sourceWrite(t, root, "src/added.c", "int added(void) { return 2; }\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "C declarations")
	a := sourceArgs(root)
	a.Sources = []string{"HEAD~1..HEAD"}
	src, byPath := sourceLoad(t, a)
	var files []*FileDiff
	for _, f := range byPath {
		files = append(files, f)
	}
	for _, name := range []string{"src/device.c", "src/removed.c", "src/added.c"} {
		f := byPath[name]
		if f == nil || f.CReview == nil || f.CReview.Partial || len(f.CReview.Changes) != 1 {
			t.Fatalf("missing complete API change for %s", name)
		}
		if FileJSON(f, src)["c"] == nil {
			t.Fatal("C facts absent from report")
		}
	}
	if f := byPath["include/reader.h"]; f == nil || f.OldPath != "include/device.h" {
		t.Fatal("fixture must exercise a rename")
	}
	if p := loadSymbolProject(src, files, "include/reader.h", "old", nil); p == nil || p.Entry != "include/device.h" {
		t.Fatal("renamed header lost its old entry")
	}
	sourceWrite(t, root, "include/common.h", "typedef char edited_after_snapshot;\n")
	for _, side := range []string{"old", "new"} {
		p := loadSymbolProject(src, files, "src/device.c", side, nil)
		if p == nil || p.Partial || p.C["include/common.h"] == nil || strings.Contains(p.Files["include/common.h"], "edited_after_snapshot") {
			t.Fatalf("%s did not use immutable headers", side)
		}
		header := "include/reader.h"
		if side == "old" {
			header = "include/device.h"
		}
		if p.C[header] == nil {
			t.Fatalf("missing header on %s", side)
		}
	}
	if loadSymbolProject(src, files, "src/added.c", "old", nil) != nil || loadSymbolProject(src, files, "src/removed.c", "new", nil) != nil {
		t.Fatal("invented source for absent side")
	}
	if p := loadSymbolProject(src, files, "src/removed.c", "old", nil); p == nil || p.C["src/removed.c"] == nil {
		t.Fatal("deleted file is not inspectable on old side")
	}
}

func TestCIncludesAndIncompleteCoverage(t *testing.T) {
	names := map[string]int{"src/config.h": 1, "include/config.h": 1, "include/api/device.h": 1}
	if got := cIncludePath("src/device.c", analysis.CInclude{Path: "config.h"}, names); got != "src/config.h" {
		t.Fatalf("relative include: %s", got)
	}
	if got := cIncludePath("src/device.c", analysis.CInclude{Path: "config.h", Angle: true}, names); got != "" {
		t.Fatal("guessed an ambiguous search root")
	}
	if got := cIncludePath("src/device.c", analysis.CInclude{Path: "api/device.h", Angle: true}, names); got != "include/api/device.h" {
		t.Fatalf("unique suffix: %s", got)
	}
	f := &FileDiff{Path: "device.h", Lang: "c", Status: "M"}
	budget := 1000
	loadCReview(f, &Source{}, []byte("int read_value(void);"), []byte("int broken("), &budget)
	if !f.CReview.Partial || len(f.CReview.Changes) != 0 {
		t.Fatal("partial syntax manufactured API removals")
	}
	budget = 0
	loadCReview(f, &Source{}, []byte("int read_value(void);"), []byte("int write_value(void);"), &budget)
	if !f.CReview.Partial {
		t.Fatal("budget exhaustion was hidden")
	}
}

func TestCStaticCallerIsolation(t *testing.T) {
	data := []byte("static int read_value(void) { return 1; }\nint run(void) { return read_value(); }\n")
	snapshot, ok := analyzers.Adapters["c"].Index(data)
	if !ok {
		t.Fatal("parse failed")
	}
	targets := map[impactKey]*impactResult{{"c", "read_value", "a.c"}: {}, {"c", "read_value", "b.c"}: {}, {"c", "read_value", ""}: {}}
	recordCalls(targets, "a.c", "c", false, snapshot.Symbols, data)
	if len(targets[impactKey{"c", "read_value", "a.c"}].Calls) != 1 || len(targets[impactKey{"c", "read_value", "b.c"}].Calls) != 0 || len(targets[impactKey{"c", "read_value", ""}].Calls) != 0 {
		t.Fatal("static call crossed a translation unit")
	}
	if !slices.ContainsFunc(snapshot.Symbols.Functions, func(s analysis.Symbol) bool { return s.Name == "read_value" && s.FileLocal }) {
		t.Fatal("lost static linkage")
	}
}

func TestCProjectPrioritizesHeaders(t *testing.T) {
	root := sourceFixture(t)
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	sourceWrite(t, root, "entry.c", "#include <api.h>\nint run(void) { return RATE; }\n")
	sourceWrite(t, root, "z/api.h", "#include <common.h>\nint read_value(void);\n")
	sourceWrite(t, root, "z/common.h", "#define RATE 10\n")
	for i := 0; i < symbolCountLimit+5; i++ {
		sourceWrite(t, root, fmt.Sprintf("a/file%d.c", i), "int value;\n")
	}
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "C sources")
	a := sourceArgs(root)
	a.Sources = []string{"HEAD~1..HEAD"}
	src, files := sourceLoad(t, a)
	p := loadSymbolProject(src, []*FileDiff{files["entry.c"]}, "entry.c", "new", nil)
	if p == nil || !p.Partial || len(p.Files) != symbolCountLimit || p.C["z/api.h"] == nil || p.C["z/common.h"] == nil {
		t.Fatal("bounded project omitted explicit transitive headers")
	}
}
