package analysis

import (
	"reflect"
	"strings"
	"testing"
)

func TestArgumentLabels(t *testing.T) {
	for _, tc := range []struct {
		lang, call string
		want       []string
	}{
		{"swift", "run()", []string{}},
		{"swift", "run(5, timeout: 1)", []string{"timeout"}},
		{"kotlin", "run(5)", nil},
		{"kotlin", "run(timeout = 1)", []string{"timeout"}},
		{"swift", "run(value: make(timeout: 1))", []string{"value"}},
		{"swift", "run(value: 2,\n timeout: 1)", nil},
	} {
		got, ok := New().Adapters[tc.lang].Index([]byte(tc.call))
		if !ok || len(got.Symbols.Calls) == 0 || !reflect.DeepEqual(got.Symbols.Calls[0].Labels, tc.want) {
			t.Fatalf("%s: %+v", tc.call, got.Symbols)
		}
	}
}

func TestGenericAndExtensionDeclarations(t *testing.T) {
	for _, tc := range []struct{ lang, src, scope, id string }{
		{"kotlin", "fun String.label(loud: Boolean = true) { go() }", "String", "label"},
		{"kotlin", "fun kotlin.String?.label(loud: Boolean = true) { go() }", "String", "label"},
		{"kotlin", "fun <T> label(loud: Boolean = true) { go() }", "", "label"},
		{"kotlin", "fun <K, V : List<K>> Map<K, List<V>>.label(loud: Boolean = true) { go() }", "Map", "label"},
		{"swift", "func label<T: Hashable>(loud: Bool = true) { go() }", "", "label"},
		{"swift", "extension Cart { func label<K, V: Box<K>>(loud: Bool = true) { go() } }", "Cart", "label"},
	} {
		e := New()
		s, ok := e.Adapters[tc.lang].Index([]byte(tc.src))
		if !ok || len(s.Symbols.Functions) != 1 || s.Symbols.Functions[0].Name != tc.id || s.Symbols.Functions[0].Scope != tc.scope {
			t.Errorf("%s: ok=%v %+v", tc.src, ok, s.Symbols.Functions)
		}
		if len(s.Symbols.Calls) != 1 || s.Symbols.Calls[0].Name != "go" {
			t.Errorf("%s: a declaration isn't a call: %+v", tc.src, s.Symbols.Calls)
		}
		got, _ := e.Compare(tc.lang, []byte(tc.src), []byte(strings.Replace(tc.src, "true", "false", 1)), []Pair{{1, 1}})
		if len(got) != 1 || got[0].Kind != "Default argument" {
			t.Errorf("%s: %+v", tc.src, got)
		}
	}
}

func TestBehaviorAcrossFunctions(t *testing.T) {
	e := New()
	for _, tc := range []struct {
		lang, src, was, now, kind string
	}{
		{"go", "package p\nfunc check() bool { return active && paid }", "&&", "||", "Boolean logic"},
		{"swift", "func check() -> Bool { return active || paid }", "||", "&&", "Boolean logic"},
		{"kotlin", "fun check() = active && paid", "&&", "||", "Boolean logic"},
		{"swift", "func start(timeout: Int = 30) { }", "30", "5", "Default argument"},
		{"kotlin", "fun start(timeout: Int = 30) = client(timeout)", "30", "5", "Default argument"},
		{"swift", "func label() -> String? { return user?.name ?? \"Guest\" }", " ?? \"Guest\"", "", "Fallback removed"},
		{"kotlin", "fun label() = user?.name ?: \"Guest\"", " ?: \"Guest\"", "", "Fallback removed"},
		{"swift", "func save() throws {\n do { try send() } catch {\n throw error\n }\n}", "throw error", "return", "Catch returns"},
		{"kotlin", "fun save() { try { send() } catch (e: Exception) { throw e } }", "throw e", "return", "Catch returns"},
	} {
		t.Run(tc.lang+tc.kind, func(t *testing.T) {
			line := strings.Count(strings.SplitN(tc.src, tc.was, 2)[0], "\n") + 1
			head := strings.Replace(tc.src, tc.was, tc.now, 1)
			results, ok := e.Compare(tc.lang, []byte(tc.src), []byte("\n"+head), []Pair{{Old: line}, {New: line + 1}})
			if !ok || len(results) != 1 || results[0].Kind != tc.kind || results[0].Line != line+1 || results[0].OldLine != line {
				t.Fatalf("got %+v", results)
			}
			f := results[0]
			switch tc.kind {
			case "Boolean logic":
				if f.Logic == nil || len(f.Logic.Rows) != 4 {
					t.Fatal(f)
				}
				for _, row := range f.Logic.Rows {
					if (row.Before != row.After) != (row.Left != row.Right) || row.Before != (row.Left && row.Right || tc.was == "||" && (row.Left || row.Right)) {
						t.Fatal(row)
					}
				}
			case "Default argument":
				if f.Parameter != "timeout" || f.Before != "timeout = 30" || f.After != "timeout = 5" {
					t.Fatal(f)
				}
			case "Fallback removed":
				if !strings.Contains(f.WhatIf.Before, "\"Guest\"") || f.After != "user?.name" {
					t.Fatal(f)
				}
			default:
				if f.WhatIf == nil {
					t.Fatal(f)
				}
			}
		})
	}
}

func TestRemovalNeedsSurvivingUnambiguousOwner(t *testing.T) {
	e := New()
	for _, tc := range []struct {
		lang, start, expr, end, kind string
	}{
		{"swift", "func send() {", "guard allowed else { return }", "submit()\n}", "Guard removed"},
		{"swift", "func testPrice() {", "XCTAssertEqual(price, 42)", "submit()\n}", "Assertion removed"},
		{"kotlin", "fun testPrice() {", "assertEquals(42, price)", "submit()\n}", "Assertion removed"},
		{"go", "package p; func TestPrice() {", "require.Equal(t, price, 42)", "submit()\n}", "Assertion removed"},
	} {
		index := e.Adapters[tc.lang].Index
		base, ok := index([]byte(tc.start + "\n" + tc.expr + "\n" + tc.end))
		head, ok2 := index([]byte(tc.start + "\n" + tc.end))
		if !ok || !ok2 {
			t.Fatal(tc)
		}
		oldOnly := []Pair{{Old: 2}}
		got := e.CompareSnapshots(base, head, oldOnly, true)
		if len(got) != 1 || got[0].Kind != tc.kind || !got[0].Removed || got[0].OldLine != 2 || got[0].Line != 1 {
			t.Fatalf("%v %+v", tc, got)
		}
		if tc.kind == "Assertion removed" && len(e.CompareSnapshots(base, head, oldOnly, false)) > 0 {
			t.Fatal("assertion flagged outside tests")
		}
		for _, text := range []string{
			tc.start + "\n\n" + tc.expr + "\n" + tc.end,
			tc.start + "\n" + tc.end + "\n" + strings.TrimPrefix(tc.start, "package p; ") + "\n" + tc.end,
			strings.ReplaceAll(tc.start, "(", "Other(") + "\n" + tc.end,
		} {
			moved, ok := index([]byte(text))
			if !ok || len(e.CompareSnapshots(base, moved, oldOnly, true)) > 0 {
				t.Fatal(text)
			}
		}
	}
}

func TestNoSpuriousStructuralMatches(t *testing.T) {
	e := New()
	for _, tc := range []struct{ a, b string }{
		{"func one() { return x > 1 }", "func two() { return x > 2 }"},
		{"func f() { return x && y }", "func f() { return x || z }"},
		{"func f() { return !x && y }", "func f() { return !x || y }"},
		{"func f() { return x && y && z }", "func f() { return x || y && z }"},
		{"func f() { return user?.name ?? fallback() }", "func f() { return user?.name }"},
		{"func f() { return user?.name ?? \"Guest\" }", "func f() { return user?.name ?? \"New\" }"},
		{"func f() { do {} catch { throw other } }", "func f() { do {} catch { return } }"},
		{"func f() { print(\"a && b\") }", "func f() { print(\"a || b\") }"},
		{"func f(_ x: Int = 5) {}", "func f(_ x: Int = 9) {}"},
		{"func f() { guard live else { return } }", "func f() { guard paid else { return } }"},
		{"func f() { guard live else { return } }", "func f() { guard live else { throw error } }"},
		{"func f() { return user?.name ?? \"Guest\" }", "func f() { return user?.name\n ?? \"Guest\" }"},
	} {
		if got, ok := e.Compare("swift", []byte(tc.a), []byte(tc.b), []Pair{{1, 1}}); !ok || len(got) > 0 {
			t.Fatalf("%v %+v", tc, got)
		}
	}
}

func TestStructuralPairingIgnoresTextAlignment(t *testing.T) {
	got, ok := New().Compare("swift", []byte("func first() { return x > 5 }\nfunc second() { return x > 8 }"),
		[]byte("func second() { return x > 8 }\nfunc first() { return x > 3 }"), []Pair{{1, 1}, {2, 2}})
	if !ok || len(got) != 1 || got[0].OldLine != 1 || got[0].Line != 2 || got[0].After != "x > 3" {
		t.Fatal(got)
	}
}
