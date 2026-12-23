package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	fw "review-lens/internal/firmware"
)

func TestFirmwareRevisions(t *testing.T) {
	root := sourceFixture(t)
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	sourceWrite(t, root, "driver.c", "#include <generated.h>\nstruct Packet {char tag; int length;};\nint read_pin(int x){unsigned char y=x;return sample(y+1)/3;}\n")
	sourceWrite(t, root, "board/generated.h", "int sample(int);\n#define RATE (1U << 4)\n")
	sourceWrite(t, root, "compile_commands.json", `[{"file":"../driver.c","directory":"build","command":"clang -std=c11 -I../board --target=arm-none-eabi -c ../driver.c","variant":"release"}]`)
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Old firmware")
	sourceWrite(t, root, "board/generated.h", "int sample(int);\n#define RATE (1U << 6)\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "New firmware")
	a := sourceArgs(root)
	a.Sources = []string{"HEAD~1..HEAD"}
	src, byPath := sourceLoad(t, a)
	sourceWrite(t, root, "board/generated.h", "NOT THE SNAPSHOT")
	files := []*FileDiff{byPath["board/generated.h"]}
	ctx := context.Background()
	before, after := inspectC(ctx, src, files, true), inspectC(ctx, src, files, false)
	if len(before.Units) != 1 || len(after.Units) != 1 || before.Units[0].Key == after.Units[0].Key || len(after.Notes) != 1 || !strings.Contains(after.Notes[0].Explanation, "64 (0x40)") {
		t.Fatalf("before %+v after %+v", before, after)
	}
	if !sandboxAvailable() {
		return
	}
	result := checkUnit(ctx, after.Units[0])
	for _, want := range []string{"32 → 8 bits · narrowing · signed to unsigned", "8 → 32 bits · integer promotion", "integer division truncates toward zero"} {
		if !slices.ContainsFunc(result.Notes, func(n cNote) bool { return strings.Contains(n.Explanation, want) }) {
			t.Fatalf("missing %s in %+v", want, result)
		}
	}
	if len(result.Layouts) != 1 || !slices.ContainsFunc(result.Notes, func(n cNote) bool { return n.Kind == "Binding" && n.Related[0].Path == "board/generated.h" }) {
		t.Fatalf("missing compiler evidence %+v", result)
	}
}
func TestClangIntegerModel(t *testing.T) {
	from := clangType{QualType: "tick_t", DesugaredQualType: "unsigned long"}
	to := clangType{QualType: "unsigned int"}
	for _, bits := range []string{"32", "64"} {
		model := integerModel([]byte("#define __INT_WIDTH__ 32\n#define __LONG_WIDTH__ " + bits + "\n"))
		if s := model.conversion(from, to, false); strings.Contains(s, "narrowing") != (bits == "64") {
			t.Fatal(s)
		}
	}
	if s := cIntegerModel(nil).conversion(from, to, false); s != "tick_t → unsigned int" {
		t.Fatal(s)
	}
}

// Clang leaves out the file of a location that is in the same one as the
// location before, and that can be the spelling inside a macro.
func TestClangFollowsMacroSpelling(t *testing.T) {
	sources := map[string]string{
		"a.h":    "int size(void);\n" + strings.Repeat("int more(void);\n", 9),
		"main.c": "#include \"a.h\"\n#define COUNTER(name) int name;\nCOUNTER(ticks)\nint next(void) { return ticks + 1; }\n",
	}
	ast := `{
  "id": "1", "kind": "TranslationUnitDecl", "loc": {}, "inner": [
    {"id": "2", "kind": "FunctionDecl", "name": "size", "loc": {"offset": 4, "file": "/snapshot/a.h", "line": 1}},
    {"id": "3", "kind": "VarDecl", "name": "ticks", "loc": {
      "spellingLoc": {"offset": 55, "file": "/snapshot/main.c", "line": 3}, "expansionLoc": {"offset": 47, "isMacroArgExpansion": true}}},
    {"id": "4", "kind": "FunctionDecl", "name": "next", "loc": {"offset": 66, "line": 4}}]}`
	var r cCheck
	if !readClang([]byte(ast), "main.c", sources, nil, &r) || len(r.Notes) != 3 {
		t.Fatalf("%+v", r)
	}
	for i, want := range []cLocation{{"main.c", 3, "COUNTER(ticks)"}, {"main.c", 4, "int next(void) { return ticks + 1; }"}, {"a.h", 1, "int size(void);"}} {
		if got := r.Notes[i].cLocation; got != want {
			t.Errorf("%s is at %+v, not at %+v", r.Notes[i].Explanation, got, want)
		}
	}
}

func TestClangNotesBeginWithTheUnit(t *testing.T) {
	var ast strings.Builder
	ast.WriteString("{\n  \"id\": \"0\", \"kind\": \"TranslationUnitDecl\", \"loc\": {}, \"inner\": [")
	for i := range 1200 {
		fmt.Fprintf(&ast, `{"id": "h%d", "kind": "EnumConstantDecl", "name": "IRQ%d", "loc": {"offset": 0, "file": "/snapshot/device.h"}},`, i, i)
	}
	ast.WriteString(`{"id": "f", "kind": "FunctionDecl", "name": "next", "loc": {"offset": 0, "file": "/snapshot/main.c"}}]}`)
	var r cCheck
	sources := map[string]string{"device.h": "enum { IRQ };\n", "main.c": "int next(void);\n"}
	if !readClang([]byte(ast.String()), "main.c", sources, nil, &r) || len(r.Notes) != 1000 || r.Notes[0].Path != "main.c" || r.Notes[1].Path != "device.h" {
		t.Fatal(len(r.Notes), r.Notes[0])
	}
}

func TestFirmwareCommandCoverage(t *testing.T) {
	data := []byte(`[{"directory":"/build/out","file":"../src/lib.c","command":"clang -I'../board a' -DID=42 -c ../src/lib.c"},{"directory":".","file":"src/lib.c","arguments":["cc","src/lib.c","@args","-fplugin=test"]},{"file":"src/lib.c","command":"cc src/lib.c && program"}]`)
	units, issues := fw.Commands(context.Background(), data, "rev", "compile_commands.json", map[string]int{"src/lib.c": 1})
	if len(units) != 2 || len(issues) != 1 || len(units[0].Limits) != 0 || units[0].Includes[0] != "board a" || len(units[1].Limits) != 2 {
		t.Fatal(units, issues)
	}
}

func TestFirmwareConfigurationConsumers(t *testing.T) {
	root := sourceFixture(t)
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("REVIEW_LENS_FIRMWARE", "")
	sourceWrite(t, root, "src/timer.c", "#include <clock.h>\n#if CONFIG_TIMER\nint delay(void) { return RATE; }\n#endif\n")
	sourceWrite(t, root, "src/other.c", "int other(void) { return 0; }\n")
	sourceWrite(t, root, "include/clock.h", "#define MHZ 1000000U\n#define RATE (16U * MHZ)\n")
	sourceWrite(t, root, "prj.conf", "CONFIG_TIMER=n\n")
	sourceWrite(t, root, "compile_commands.json", `[{"file":"src/other.c","command":"cc -c src/other.c"},{"file":"src/timer.c","command":"cc -Iinclude -c src/timer.c","board":"demo","variant":"release"}]`)
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Base configuration")
	sourceWrite(t, root, "prj.conf", "CONFIG_TIMER=y\n")
	sourceWrite(t, root, "include/clock.h", "#define MHZ 1000000U\n#define RATE (48U * MHZ)\n")
	sourceGit(t, root, "commit", "-qam", "Select clock")
	a := sourceArgs(root)
	a.Sources = []string{"HEAD~1..HEAD"}
	src, files := sourceLoad(t, a)
	sourceWrite(t, root, "src/timer.c", "different code")
	side := inspectC(context.Background(), src, []*FileDiff{files["prj.conf"], files["include/clock.h"]}, false)
	if len(side.Units) != 2 || side.Units[0].File != "src/timer.c" || side.Units[0].Board != "demo" || len(side.Notes) != 2 ||
		len(side.Notes[0].Related) != 1 || side.Notes[0].Related[0].Path != "src/timer.c" || !strings.Contains(side.Notes[1].Explanation, "48000000") {
		t.Fatal(side.Units, side.Notes)
	}
	rows := side.excerpt("src/timer.c", 2)
	if len(rows) != 4 || rows[1].Text != "#if CONFIG_TIMER" || side.excerpt("src/timer.c", 5) != nil || side.excerpt("missing.c", 1) != nil {
		t.Fatal(rows)
	}
}

func TestRevisionMatchedBuildCapture(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("REVIEW_LENS_FIRMWARE", dir)
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	sourceWrite(t, root, "driver.c", "#include <generated.h>\nint x=RATE;\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Driver")
	sourceWrite(t, root, "driver.c", "#include <generated.h>\nint x=RATE+1;\n")
	sourceGit(t, root, "commit", "-qam", "New driver")
	a := sourceArgs(root)
	a.Sources = []string{"HEAD~1..HEAD"}
	src, byPath := sourceLoad(t, a)
	src.Github = []string{"acme", "device"}
	file := filepath.Join(dir, src.Head+".context.json")
	capture := map[string]any{"Repository": "acme/device", "Revision": src.Head, "Commands": []any{map[string]string{"file": "driver.c", "command": "clang -Icfg -c driver.c"}}}
	files := []*FileDiff{byPath["driver.c"]}
	ctx := context.Background()
	load := func() cSide { return inspectC(ctx, src, files, false) }
	saveEvidence(t, file, capture)
	first := load()
	if len(first.Units) != 1 || len(first.Units[0].Missing) != 1 {
		t.Fatal(first)
	}
	capture["Headers"] = map[string]string{"cfg/generated.h": "#define RATE 12\n"}
	saveEvidence(t, file, capture)
	second := load()
	if len(second.Units) != 1 || len(second.Units[0].Missing) != 0 || second.Units[0].Key == first.Units[0].Key {
		t.Fatal(second)
	}
	capture["Headers"] = map[string]string{"cfg/generated.h": "#define RATE 13\n"}
	saveEvidence(t, file, capture)
	if next := load(); next.Units[0].Key == second.Units[0].Key {
		t.Fatal("generated header did not invalidate semantic cache")
	}
	saveEvidence(t, filepath.Join(dir, src.Base+".context.json"), capture)
	if old := inspectC(ctx, src, files, true); len(old.Units) != 0 {
		t.Fatal("new capture used for old revision")
	}
	capture["Headers"] = map[string]string{"driver.c": "int other;"}
	saveEvidence(t, file, capture)
	if len(load().Units) != 0 {
		t.Fatal("tracked source replaced")
	}
}
func TestDeferredCFacts(t *testing.T) {
	root := sourceFixture(t)
	sourceWrite(t, root, "api.h", "int read_pin(int x);\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Base")
	sourceWrite(t, root, "api.h", "long read_pin(int x);\n")
	sourceGit(t, root, "commit", "-qam", "Result")
	a := sourceArgs(root)
	a.Sources = []string{"HEAD~1..HEAD"}
	src, _ := sourceLoad(t, a)
	files, finish, err := loadFiles(src, a, true, nil)
	if err != nil || len(files) != 1 || files[0].CReview != nil {
		t.Fatal("blocking first render", err)
	}
	if err = finish(); err != nil {
		t.Fatal(err)
	}
	update := makeAttributionUpdate(files)
	if update.Files[0].C == nil || len(update.Files[0].C.Changes) != 1 {
		t.Fatal("missing deferred API")
	}
}
