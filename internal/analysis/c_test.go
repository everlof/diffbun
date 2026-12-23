package analysis

import (
	"context"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	ts "github.com/dcosson/treesitter-go"
)

func TestCDeclarationsAndReferences(t *testing.T) {
	source := `#ifndef DEVICE_H
#define DEVICE_H
#include <stdint.h>
#include "board/pins.h"
#define RATE_HZ 25
#define TICKS(seconds) ((seconds) * RATE_HZ)
typedef void (*completion_t)(int result);
typedef struct {
    volatile uint32_t count;
    completion_t complete;
} packet_t;
enum device_state { DEVICE_IDLE = 1, DEVICE_READY = 2 };
extern const unsigned int device_version;
__attribute__((warn_unused_result))
int device_read(
    const packet_t *packet,
    unsigned int count);
static inline int ready(packet_t *packet) {
    return packet->count > RATE_HZ;
}
#endif
`
	doc := ParseC([]byte(source))
	if doc == nil || doc.Partial {
		t.Fatalf("expected a complete C header, got %+v", doc)
	}
	for name, kind := range map[string]string{
		"RATE_HZ": "macro", "TICKS": "macro", "completion_t": "typedef", "packet_t": "typedef",
		"count": "field", "complete": "field", "device_state": "enum", "DEVICE_READY": "enumerator",
		"device_version": "variable", "device_read": "function", "ready": "function",
	} {
		if !slices.ContainsFunc(doc.Definitions, func(d CDefinition) bool { return d.Name == name && d.Kind == kind }) {
			t.Errorf("missing %s %s: %+v", kind, name, doc.Definitions)
		}
	}
	if len(doc.Includes) != 2 || !doc.Includes[0].Angle || doc.Includes[1].Path != "board/pins.h" {
		t.Fatalf("incorrect includes: %+v", doc.Includes)
	}
	for _, d := range doc.Definitions {
		if d.Name == "ready" && (!d.Local || !d.Body || !d.Conditional) {
			t.Errorf("lost function context: %+v", d)
		}
		if d.Name == "completion_t" && !d.Callback {
			t.Errorf("callback typedef lost: %+v", d)
		}
		if d.Kind == "field" && d.Owner != "packet_t" {
			t.Errorf("anonymous record lost its typedef: %+v", d)
		}
	}
	if !slices.ContainsFunc(doc.Uses, func(u CUse) bool { return u.Name == "RATE_HZ" && u.Kind == "macro reference" }) {
		t.Fatal("macro expansion source must remain navigable")
	}
}

func TestCFunctionPointersAndScopes(t *testing.T) {
	snapshot, ok := cIndex([]byte(`static int read_value(void) { return 1; }
int run(int (*callback)(void)) {
    int (*local_callback)(void) = read_value;
    const char *text = "read_value()"; // read_value()
    return callback() + (*callback)() + local_callback() + read_value();
}
`))
	if !ok || snapshot.Symbols.C.Partial {
		t.Fatal("expected complete C syntax")
	}
	if len(snapshot.Symbols.Functions) != 2 || len(snapshot.Symbols.Calls) != 1 || snapshot.Symbols.Calls[0].Name != "read_value" || !snapshot.Symbols.Calls[0].FileLocal {
		t.Fatalf("indirect calls became direct functions: %+v", snapshot.Symbols)
	}
	if !slices.ContainsFunc(snapshot.Symbols.C.Uses, func(u CUse) bool { return u.Name == "callback" && u.Kind == "call" && u.Indirect }) {
		t.Fatal("explicit pointer call lost its indirect identity")
	}
	refs := 0
	for _, u := range snapshot.Symbols.C.Uses {
		if u.Name == "read_value" {
			refs++
		}
	}
	if refs != 2 {
		t.Fatalf("expected assignment reference and call, got %d", refs)
	}
}

func TestCIncompleteSourceAndPhysicalPositions(t *testing.T) {
	doc := ParseC([]byte("int first(void) { return 1; }\nint broken(\n"))
	if doc == nil || !doc.Partial || !slices.ContainsFunc(doc.Definitions, func(d CDefinition) bool { return d.Name == "first" }) {
		t.Fatal("incomplete source should retain valid declarations with partial coverage")
	}
	doc = ParseC([]byte("#line 900 \"virtual.c\"\n/* 🌱 */ int value;\n"))
	if doc == nil || doc.Partial {
		t.Fatal("source mapping directive should parse")
	}
	for _, d := range doc.Definitions {
		if d.Name == "value" && (d.Line != 2 || d.Column != 13) {
			t.Fatalf("expected physical UTF-16 position: %+v", d)
		}
	}
	if ParseC([]byte(strings.Repeat(" ", (512<<10)+1))) != nil {
		t.Fatal("oversized C source should not be parsed")
	}
}

// The deadline can pass while the parser recovers from a syntax error.
func TestParserStopsDuringRecovery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := runtime.NumGoroutine()
	for name, grammar := range map[string]*ts.Language{"C": cGrammar(), "TSX": webGrammar()} {
		if tree := parseSyntax(ctx, grammar, []byte("int f( { ] ) x = = 1 }")); tree != nil {
			t.Error(name, "returned a tree after its deadline")
		}
	}
	for wait := 0; runtime.NumGoroutine() > before; wait++ {
		if wait == 200 {
			t.Fatal("a parser still runs after its deadline")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestLateParserIsLeftBehind(t *testing.T) {
	source := []byte("int f(void) { return " + strings.Repeat("(", 60000))
	start := time.Now()
	if ParseC(source) != nil {
		t.Error("accepted an unfinished file")
	}
	if took := time.Since(start); took > 4*time.Second {
		t.Error("the deadline is 350 ms, the parser took", took)
	}
}

func TestCColumnsOnALongLine(t *testing.T) {
	source := "/* 🌱 */ enum e { A, B }; " + strings.Repeat("static item_t é = {.go = run}; ", 40) + "\n#define X(a) a + \\\n é /* ö */ + run\n"
	lines := strings.Split(source, "\n")
	check := func(p CPoint) {
		units := utf16.Encode([]rune(lines[p.Line-1]))
		if text := utf16.Encode([]rune(p.Name)); p.Column+len(text) > len(units) || !slices.Equal(units[p.Column:p.Column+len(text)], text) || source[p.Offset:p.Offset+len(p.Name)] != p.Name {
			t.Errorf("%+v isn't in its place", p)
		}
	}
	doc := ParseC([]byte(source))
	if doc == nil || len(doc.Definitions) < 40 || len(doc.Uses) < 80 {
		t.Fatalf("%+v", doc)
	}
	for _, d := range doc.Definitions {
		check(d.CPoint)
	}
	for _, u := range doc.Uses {
		check(u.CPoint)
	}
}

func TestCAPIChanges(t *testing.T) {
	base := `#define RATE 10
typedef int (*completion_t)(const char *message);
typedef struct { unsigned flags:3; volatile int count; } packet_t;
enum state { IDLE, READY };
int read_packet(
    const packet_t *packet,
    unsigned count);
static inline int ready(void) { return 1; }
`
	parse := func(s string) *CDocument {
		d := ParseC([]byte(s))
		if d == nil || d.Partial {
			t.Fatalf("incomplete synthetic header")
		}
		return d
	}
	for _, tc := range []struct{ old, new, name string }{
		{"RATE 10", "RATE 20", "RATE"},
		{"const char *message", "char *message", "completion_t"},
		{"unsigned flags:3", "unsigned flags:4", "packet_t.flags"},
		{"volatile int count", "int count", "packet_t.count"},
		{"unsigned count", "unsigned long count", "read_packet"},
		{"IDLE, READY", "READY, IDLE", "state"},
		{"unsigned flags:3; volatile int count;", "volatile int count; unsigned flags:3;", "packet_t"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changes := CChanges(parse(base), parse(strings.Replace(base, tc.old, tc.new, 1)), true)
			if len(changes) != 1 || changes[0].Name != tc.name {
				t.Fatalf("unexpected changes: %+v", changes)
			}
		})
	}
	for _, current := range []string{strings.Replace(base, "return 1", "return 2", 1), strings.ReplaceAll(base, "unsigned count", "unsigned /* units */   count")} {
		if changes := CChanges(parse(base), parse(current), true); len(changes) != 0 {
			t.Fatalf("body or formatting became API changes: %+v", changes)
		}
	}
	if changes := CChanges(parse(base), ParseC([]byte("int broken(")), true); len(changes) > 0 {
		t.Fatal("parser recovery manufactured removals")
	}
	conditional := "#if MODE\nint read_value(int n);\n#else\nint read_value(long n);\n#endif\n"
	if changes := CChanges(parse(conditional), parse(strings.Replace(conditional, "long n", "short n", 1)), true); len(changes) > 0 {
		t.Fatal("chose a conditional declaration without build context")
	}
}

func TestCGlobalCallbackIsIndirect(t *testing.T) {
	snapshot, ok := cIndex([]byte("extern int (*callback)(int);\nint run(void) { return callback(1); }\n"))
	if !ok || len(snapshot.Symbols.Calls) != 0 {
		t.Fatal("global function pointer became a direct call")
	}
}

func TestCAttributesAndPrivateDeclarations(t *testing.T) {
	for _, pair := range [][2]string{
		{"int read_value(void) __attribute__((warn_unused_result));\n", "int read_value(void) __attribute__((deprecated));\n"},
		{"#define VALUE(x) (x)\n", "#define VALUE (x)\n"},
	} {
		a, b := ParseC([]byte(pair[0])), ParseC([]byte(pair[1]))
		if a == nil || b == nil || a.Partial || b.Partial || len(CChanges(a, b, true)) != 1 {
			t.Fatal("lost an attribute or macro contract")
		}
	}
	a := "static inline int ready(void) { struct private_state { int value; }; return 1; }\n"
	b := strings.Replace(a, "int value", "long value", 1)
	if changes := CChanges(ParseC([]byte(a)), ParseC([]byte(b)), true); len(changes) != 0 {
		t.Fatal("private fields became public APIs")
	}
}

func TestCIndirectCallForms(t *testing.T) {
	source := "struct ops { int (*read)(void); };\nint run(struct ops *ops, int (*slots[])(void)) { return ops->read() + slots[0](); }\n"
	snapshot, ok := cIndex([]byte(source))
	if !ok || snapshot.Symbols.C.Partial || len(snapshot.Symbols.Calls) != 0 {
		t.Fatal("indirect target became a direct function")
	}
	for _, name := range []string{"read", "slots"} {
		if !slices.ContainsFunc(snapshot.Symbols.C.Uses, func(u CUse) bool { return u.Name == name && u.Kind == "call" && u.Indirect }) {
			t.Fatalf("lost indirect %s use", name)
		}
	}
}

func TestCMacroSplicing(t *testing.T) {
	one := ParseC([]byte("#define LIMIT(x) ((x) + MAX_VALUE)\n"))
	for _, nl := range []string{"\n", "\r\n"} {
		source := "#define LIMIT(x) \\" + nl + "    ((x) + MAX_\\" + nl + "VALUE)" + nl
		many := ParseC([]byte(source))
		if one == nil || many == nil || one.Partial || many.Partial || len(CChanges(one, many, true)) != 0 {
			t.Fatalf("reflow changed a macro: %+v", many)
		}
		if len(CChanges(one, ParseC([]byte(strings.Replace(source, "+", "-", 1))), true)) != 1 {
			t.Fatal("lost an operator change on a continuation line")
		}
	}
	if cKey("a b") == cKey("a\\\nb") || cKey("a // note\\\n b") != cKey("a") {
		t.Fatal("splicing must precede tokenization")
	}
}

func TestCInitializerBranchesAndComputedIncludes(t *testing.T) {
	src := `#include DRIVER_HEADER
#define OPEN {
int table[] = {
#if ENABLED
    FAST,
#ifdef EXTRA
    OPTIONAL,
#endif
#else
    SLOW,
#endif
};
int read_table(void);
`
	doc := ParseC([]byte(src))
	if doc == nil || doc.Partial || !slices.Equal(doc.IncludeMacros, []string{"DRIVER_HEADER"}) || len(doc.Includes) != 0 {
		t.Fatalf("computed include should remain unresolved: %+v", doc)
	}
	for name, line := range map[string]int{"DRIVER_HEADER": 1, "ENABLED": 4, "FAST": 5, "EXTRA": 6, "OPTIONAL": 7, "SLOW": 10} {
		if !slices.ContainsFunc(doc.Uses, func(u CUse) bool { return u.Name == name && u.Line == line && u.Offset == strings.Index(src, name) }) {
			t.Errorf("missing original position for %s in %+v", name, doc.Uses)
		}
	}
	next := ParseC([]byte(strings.Replace(src, "int read_table", "long read_table", 1)))
	if diff := CChanges(doc, next, true); len(diff) != 1 || diff[0].Name != "read_table" || diff[0].After.Line != 13 {
		t.Fatalf("lost declaration after initializer: %+v", diff)
	}
	for _, bad := range []string{strings.Replace(src, "#endif", "", 1), strings.Replace(src, "#else", "#else\n#else", 1), src + "int broken("} {
		if d := ParseC([]byte(bad)); d != nil && !d.Partial {
			t.Error("accepted a damaged initializer or declaration")
		}
	}
}

func TestCParameterizedTestDeclarations(t *testing.T) {
	src := `TEST_CASE(1, DEFAULT)
TEST_RANGE([0, 3, 1])
TEST_MATRIX([1, 2],
            [true, false]) // cases
void test_sample(int a, int b) { check(a, b); }
`
	d := ParseC([]byte(src))
	if d == nil || d.Partial || !slices.ContainsFunc(d.Definitions, func(x CDefinition) bool { return x.Name == "test_sample" && x.Body && x.Line == 5 }) {
		t.Fatalf("lost test function: %+v", d)
	}
	for _, name := range []string{"TEST_CASE", "DEFAULT", "TEST_MATRIX"} {
		if !slices.ContainsFunc(d.Uses, func(u CUse) bool {
			return u.Name == name && u.Kind == "macro reference" && u.Offset == strings.Index(src, name)
		}) {
			t.Error(name)
		}
	}
	if malformed := ParseC([]byte(strings.Replace(src, "DEFAULT)", "DEFAULT", 1))); malformed != nil && !malformed.Partial {
		t.Fatal("ignored an unmatched parenthesis")
	}
}

func TestCStaticRecordWithMacroAttribute(t *testing.T) {
	src := `FAST_MEMORY static struct {
    int value;
} state;
static void reset(void) { state.value = 0; }
`
	for _, prefix := range []string{"", "DECLARE_QUEUE(queue, CAPACITY, struct item);\n", "DECLARE_QUEUE(queue, CAPACITY, const item_t *);\n"} {
		doc := ParseC([]byte(prefix + src))
		if doc == nil || doc.Partial || !slices.ContainsFunc(doc.Definitions, func(d CDefinition) bool { return d.Name == "state" && d.Kind == "variable" && d.Local }) {
			t.Fatalf("lost record: %+v", doc)
		}
		var names []string
		for _, d := range doc.Definitions {
			if d.Body {
				names = append(names, d.Name)
			}
		}
		if !slices.Equal(names, []string{"reset"}) || !slices.ContainsFunc(doc.Uses, func(u CUse) bool { return u.Name == "FAST_MEMORY" && u.Kind == "macro reference" }) {
			t.Fatal("incorrect function or marker", names, doc.Uses)
		}
		if prefix != "" && !slices.ContainsFunc(doc.Uses, func(u CUse) bool { return u.Name == "CAPACITY" && u.Kind == "macro reference" }) {
			t.Fatal(doc.Uses)
		}
	}
}

func TestCEmbeddedMacroSyntax(t *testing.T) {
	src := `#include <stdint.h>
struct port {
    __IO uint32_t status;
    __I uint32_t data;
};
extern const port_t active PLACE(ROM);
static uint8_t bytes[10][4] __attribute__((aligned(4)));
RETAINED static port_t current;
FAST inline int read_port(port_t p);
int READY(void);
REGISTER(handler, "reader")
static void handler(void) {
    for_each_entry(items, const port_t *, entry) {
        if LIKELY(entry) use(entry);
    }
    EACH(list, node) {
        active = CONTAINER(node, struct port, next);
    }
    log(STRINGIFY(VERSION) " " STRINGIFY(BUILD));
    open_path(ROOT FILE_NAME, 1);
}
_Static_assert(offsetof(port_t, table[1][2]) == 16, "table offset");
static int READ(FLAGS);
`
	d := ParseC([]byte(src))
	if d == nil || d.Partial {
		t.Fatal("valid embedded macro shapes did not parse")
	}
	for name, part := range map[string]string{"status": "__IO", "data": "__I", "active": "PLACE(ROM)", "bytes": "__attribute__", "current": "RETAINED", "read_port": "FAST", "READY": "READY(void)"} {
		if !slices.ContainsFunc(d.Definitions, func(x CDefinition) bool {
			return x.Name == name && strings.Contains(x.Text, part) && x.Offset == strings.Index(src, name)
		}) {
			t.Errorf("lost %s or its attribute %s", name, part)
		}
	}
	if !slices.ContainsFunc(d.Definitions, func(x CDefinition) bool { return x.Name == "handler" && x.Body && x.Local && x.Line == 12 }) {
		t.Fatal("lost the function following a registration")
	}
	if !slices.ContainsFunc(d.Definitions, func(x CDefinition) bool { return x.Kind == "function" && x.Name == "READ" }) {
		t.Fatal("uppercase function parsed as a placement attribute")
	}
	for _, name := range []string{"REGISTER", "for_each_entry", "EACH", "LIKELY", "STRINGIFY", "FILE_NAME", "ROM"} {
		if !slices.ContainsFunc(d.Uses, func(u CUse) bool { return u.Name == name && u.Offset == strings.Index(src, name) }) {
			t.Error("missing reference", name)
		}
	}
	for _, name := range []string{"use", "log", "open_path"} {
		if !slices.ContainsFunc(d.Uses, func(u CUse) bool { return u.Name == name && u.Kind == "call" && u.Owner == "handler" }) {
			t.Error("missing call", name)
		}
	}
	for _, part := range []string{"__IO", "ROM", "aligned(4)"} {
		next := strings.NewReplacer("__IO", "__I", "ROM", "FLASH", "aligned(4)", "aligned(8)")
		mod := ParseC([]byte(strings.Replace(src, part, next.Replace(part), 1)))
		if changes := CChanges(d, mod, true); len(changes) != 1 {
			t.Errorf("%s change lost: %+v", part, changes)
		}
	}
}

func TestCConditionalStatementSyntax(t *testing.T) {
	src := `void run(void) {
#if MODE == 1
    if (fast()) {
#elif MODE == 2
    if (safe()) {
#endif
        run_step();
    }
#if FIRST
    if (ready()) { start(); }
#endif
#if NEXT
    else if (pending()) { wait_more(); }
#endif
}
`
	d := ParseC([]byte(src))
	if d == nil || d.Partial {
		t.Fatal("guarded conditions should parse")
	}
	for _, name := range []string{"fast", "safe", "run_step", "ready", "start", "pending", "wait_more"} {
		if !slices.ContainsFunc(d.Uses, func(u CUse) bool {
			return u.Name == name && u.Kind == "call" && u.Owner == "run" && u.Offset == strings.Index(src, name)
		}) {
			t.Error(name)
		}
	}
	for _, bad := range []string{strings.Replace(src, "#endif", "", 1), strings.Replace(src, "if (safe())", "if (safe(])", 1), strings.Replace(src, "run_step();", "run_step(;", 1),
		"REGISTER(sensor\nstatic void sample(void) {}\n", "REGISTER(sensor)\nint broken(\n", "static int data[3] = {1, 2;\n"} {
		if invalid := ParseC([]byte(bad)); invalid != nil && !invalid.Partial {
			t.Errorf("accepted malformed source %q", bad)
		}
	}
}

func TestCLargeInitializerKeepsDeclarations(t *testing.T) {
	short := "const int values[] = {" + strings.Repeat("0,", 1600) + "1};\n"
	padded := strings.ReplaceAll(short, ",", ",   ")
	a, b := ParseC([]byte(short)), ParseC([]byte(padded))
	if a == nil || b == nil || a.Partial || b.Partial || len(CChanges(a, b, true)) != 0 {
		t.Fatal("initializer reflow crossed the preview limit")
	}
	src := "const int values[] = {" + strings.Repeat("SAMPLE, ", 1300) + "1};\nint run(void){return values[0];}\n"
	d := ParseC([]byte(src))
	if d == nil || d.Partial || len(d.Definitions) != 2 || d.Definitions[1].Name != "run" || len(d.Definitions[0].Text) > 4096 || len(d.Definitions[0].Key) > 4096 {
		t.Fatal("data table consumed the declaration budget")
	}
	if changes := CChanges(d, ParseC([]byte(strings.Replace(src, "1};", "2};", 1))), false); len(changes) != 1 || changes[0].Name != "values" {
		t.Fatal("lost initializer change", changes)
	}
	if changes := CChanges(d, ParseC([]byte(strings.Replace(src, "1};", "  1};", 1))), false); len(changes) != 0 {
		t.Fatal("reported initializer reflow")
	}
}
