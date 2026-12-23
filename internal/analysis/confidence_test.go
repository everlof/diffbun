package analysis

import (
	"strings"
	"testing"
)

func TestEquivalentGuardAcrossPushes(t *testing.T) {
	e := New()
	snapshot := func(body string) Snapshot {
		s, ok := e.Adapters["go"].Index([]byte("package demo\nfunc save(isAdmin bool) {\n" + body + "\n}"))
		if !ok {
			t.Fatal("invalid fixture")
		}
		return s
	}
	base := snapshot("if !isAdmin {return}\nstore()")
	removed := snapshot("store()")
	restored := snapshot("if isAdmin {store()}")
	if changes := e.Evolution(base, base, restored, false); len(changes) != 0 {
		t.Fatal(changes)
	}
	changes := e.Evolution(base, removed, restored, false)
	if len(changes) != 1 || changes[0].State != "Resolved" || !strings.Contains(changes[0].After, "different form") {
		t.Fatal(changes)
	}
}

func TestErrorEvidenceFollowsCallAcrossPushes(t *testing.T) {
	e := New()
	snapshot := func(body string) Snapshot {
		s, ok := e.Adapters["go"].Index([]byte("package demo\nfunc run() int {\n" + body + "\nreturn n\n}"))
		if !ok {
			t.Fatal("invalid fixture")
		}
		return s
	}
	base := snapshot("n,err:=load()\nif err!=nil{return 0}")
	saved := snapshot("n,_:=load()")
	head := snapshot("n,err:=load()\n_ = err")
	changed := e.Evolution(base, base, saved, false)
	if len(changed) != 1 || changed[0].Kind != "Error result discarded" || changed[0].Confidence != Likely {
		t.Fatal(changed)
	}
	// The result is bound again but the guard is still missing.
	next := e.Evolution(base, saved, head, false)
	if len(next) != 1 || next[0].State != "Changed" || next[0].Kind != "Error check removed" {
		t.Fatal(next)
	}
	if fixed := e.Evolution(base, head, base, false); len(fixed) != 1 || fixed[0].State != "Resolved" {
		t.Fatal(fixed)
	}
}

func TestCheckInOneStatementJoinsItsDiscard(t *testing.T) {
	a := "package p\nfunc run() error { return nil }\nfunc save() error {\n if err := run(); err != nil {\n  return err\n }\n return nil\n}"
	b := strings.Replace(a, "if err := run(); err != nil {\n  return err\n }", "_ = run()\n\n", 1)
	got, ok := New().Compare("go", []byte(a), []byte(b), []Pair{{4, 4}, {5, 5}, {6, 6}})
	if !ok || len(got) != 1 || got[0].Kind != "Error result discarded" || got[0].Confidence != Direct {
		t.Fatalf("ok=%v %+v", ok, got)
	}
}

func TestConfidenceDisambiguation(t *testing.T) {
	e := New()
	for _, tc := range []struct{ lang, before, after, kind, level string }{
		{"kotlin", "fun readln(n: Int) = n\nfun run() = 0", "fun readln(n: Int) = n\nfun run() = readln()", "External input", Likely},
		{"swift", "func readLine() -> String { return \"fixed\" }\nfunc run() { }", "func readLine() -> String { return \"fixed\" }\nfunc run() { print(readLine()) }", "", ""},
		{"go", "package demo\nfunc use() { value, err := source(); _ = err; print(value) }", "package demo\nfunc use() { value, _ := source(); print(value) }", "Error result discarded", Speculative},
		{"go", "package demo\nfunc run() { print(1) }", "package demo\nfunc run() { print(r.FormValue(\"q\")) }", "External input", Speculative},
	} {
		got, ok := e.Compare(tc.lang, []byte(tc.before), []byte(tc.after), []Pair{{2, 2}})
		if !ok || (tc.kind == "" && len(got) != 0) || (tc.kind != "" && (len(got) != 1 || got[0].Kind != tc.kind || got[0].Confidence != tc.level)) {
			t.Errorf("%s: %+v", tc.lang, got)
		}
	}
}

func TestDistinctChecksStaySeparate(t *testing.T) {
	a := "package demo\nfunc run(err error) {\n n, readErr:=source()\n _=readErr\n if err!=nil{return}\n print(n)\n}"
	b := "package demo\nfunc run(err error) {\n n, _:=source()\n print(n)\n}"
	got, ok := New().Compare("go", []byte(a), []byte(b), []Pair{{3, 3}, {4, 0}, {5, 0}})
	if !ok || len(got) != 2 || got[0].Kind != "Error result discarded" || got[1].Kind != "Error check removed" {
		t.Fatal(got)
	}
}
