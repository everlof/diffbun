package analysis

import (
	"strings"
	"testing"
)

func TestBoundaryCasesAcrossAdapters(t *testing.T) {
	engine := New()
	for _, tc := range []struct{ lang, source string }{
		{"kotlin", "fun enabled(total: Int) = total >= 100"},
		{"swift", "func fee(_ total: Int) -> Int { return total >= 100 ? 0 : 5 }"},
		{"go", "package fee\nfunc enabled(total int) bool { return total >= 100 }"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			n := strings.Count(tc.source, "\n") + 1
			change := "\n" + strings.Replace(tc.source, ">=", ">", 1)
			results, _ := engine.Compare(tc.lang, []byte(tc.source), []byte(change), []Pair{{n, n + 1}})
			if len(results) != 1 || results[0].Line != n+1 || results[0].OldLine != n {
				t.Fatal(results)
			}
			cases := results[0].Cases
			if len(cases) != 3 || cases[0] != (Case{99, false, false}) || cases[1] != (Case{100, true, false}) || cases[2] != (Case{101, true, true}) {
				t.Fatal(cases)
			}
		})
	}
}

func TestIgnoreLexicalNoiseAndAmbiguity(t *testing.T) {
	engine := New()
	for _, lang := range []string{"kotlin", "swift"} {
		for _, s := range []string{
			"// if total >= 10 {", "/* outer /* nested */\nif total >= 10 {\n*/",
			"val text = \"\"\"\nif total >= 10 {\n\"\"\"",
			"print(\"if total >= 10 {\")",
			"return total >= 10 && total >= 20",
			"return total >= 10 + adjustment",
			"return qty + total >= 10",
			"return total >= 10.1",
		} {
			results, _ := engine.Compare(lang, []byte(s), []byte(strings.ReplaceAll(s, ">=", ">")), []Pair{{1, 1}, {2, 2}})
			if len(results) > 0 {
				t.Errorf("%s matched %q: %+v", lang, s, results)
			}
		}
	}
}

func TestForcedAccessAndThresholdMoves(t *testing.T) {
	engine := New()
	for lang, op := range map[string]string{"kotlin": "!!.", "swift": "!."} {
		old := "return user?.name\nif amount < 50 {"
		current := "return user" + op + "name\nif amount < 30 {"
		results, _ := engine.Compare(lang, []byte(old), []byte(current), []Pair{{1, 1}, {2, 2}})
		if len(results) != 2 || results[0].After != "user"+op+"name" || len(results[1].Cases) != 6 || results[1].Cases[1] != (Case{30, true, false}) {
			t.Fatal(results)
		}
		want := map[string]string{"kotlin": "user is null", "swift": "user is nil"}
		if results[0].WhatIf == nil || results[0].WhatIf.Condition != want[lang] {
			t.Fatal(results[0].WhatIf)
		}
	}
}

func TestInvalidGoIsIncomplete(t *testing.T) {
	_, ok := New().Compare("go", []byte("package fee\nvar x = a > 1"), []byte("package fee\nvar x = a >"), []Pair{{2, 2}})
	if ok {
		t.Fatal("invalid source counted as checked")
	}
}

func TestAdditionalExtractorReusesSharedRules(t *testing.T) {
	engine := New()
	engine.Adapters["example"] = Adapter{Extract: func(input []byte, _ map[int]bool) Facts {
		return Facts{1: {{"comparison", "count", string(input), "limit"}}}
	}}
	out, _ := engine.Compare("example", []byte("<"), []byte("<="), []Pair{{1, 1}})
	if len(out) != 1 || out[0].Before != "count < limit" || len(out[0].Cases) != 0 {
		t.Fatal(out)
	}
}
