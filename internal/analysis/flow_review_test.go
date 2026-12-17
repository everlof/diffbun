package analysis

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func reviewExample(t *testing.T, lang string, a, b, extra, kind string, anchor int) (Finding, FlowResult) {
	t.Helper()
	e := New()
	adapter := e.Adapters[lang]
	path := "item." + lang
	var pairs []Pair
	for i := range max(strings.Count(a, "\n"), strings.Count(b, "\n")) + 1 {
		pairs = append(pairs, Pair{i + 1, i + 1})
	}
	changes, ok := e.Compare(lang, []byte(a), []byte(b), pairs)
	if !ok {
		t.Fatal("invalid fixture", lang)
	}
	for _, f := range changes {
		if f.Kind != kind {
			continue
		}
		after, _ := adapter.Index([]byte(b))
		decl := after.Symbols.Owner(f.Line)
		files := map[string][]byte{path: []byte(b)}
		if extra != "" {
			files["other."+lang] = []byte(extra)
		}
		p := adapter.Flow.Build(t.Context(), Sources{Files: files})
		got := p.TraceReview(t.Context(), Location{path, decl.Line}, f, anchor)
		if f.ReviewFlow() == "" || got.Unavailable || len(got.Paths) == 0 {
			t.Fatal("missing trace", f, got)
		}
		return f, got
	}
	t.Fatalf("no %s in %+v", kind, changes)
	return Finding{}, FlowResult{}
}

func expectSteps(t *testing.T, r FlowResult, parts ...string) {
	t.Helper()
	var text []string
	for _, p := range r.Paths {
		for _, s := range p.Steps {
			if s.Line < 1 || s.Path == "" {
				t.Fatal(s)
			}
			text = append(text, s.Detail)
		}
	}
	rest := strings.Join(text, " / ")
	for _, part := range parts {
		_, tail, ok := strings.Cut(rest, part)
		if !ok {
			t.Fatalf("missing %q in order in %v", part, text)
		}
		rest = tail
	}
}

func TestReviewFlowSources(t *testing.T) {
	for _, tc := range []struct{ lang, body, read, helper, first, last string }{
		{"go", "package sample\nimport \"os\"\nfunc search() bool {\n q:=SOURCE\n return check(q)\n}", "os.Args[1]", "package sample\nfunc check(q string) bool { return q!=\"\" }", "os.Args", "check tests"},
		{"go", "package sample\ntype request struct{}\nfunc (request) FormValue(key string)string{return key}\nfunc search(r request) string {\n term:=SOURCE\n alias:=term\n return clean(alias)\n}", "r.FormValue(\"PRIVATE_KEY\")", "package sample\nfunc clean(q string) string {return q}", "FormValue", "clean returns"},
		{"kotlin", "fun search(): String {\n val q = SOURCE\n return clean(q)\n}", "readln()", "fun clean(value: String) = value", "readln", "clean returns"},
		{"swift", "func search() -> String? {\n let q = SOURCE\n return clean(value: q)\n}", "readLine()", "func clean(value: String?) -> String? { return value }", "readLine", "clean returns"},
	} {
		a, b := strings.Replace(tc.body, "SOURCE", `"fixed"`, 1), strings.Replace(tc.body, "SOURCE", tc.read, 1)
		f, r := reviewExample(t, tc.lang, a, b, tc.helper, "External input", 0)
		expectSteps(t, r, tc.first, "assigns", "passes", "receives", tc.last)
		raw, _ := json.Marshal([]any{f, r})
		if strings.Contains(string(raw), "PRIVATE_KEY") {
			t.Fatal("literal data leaked")
		}
	}
}

func TestReviewFlowAuthorization(t *testing.T) {
	for _, tc := range []struct{ lang, body, other string }{
		{"go", "package p\nfunc canEdit() bool {return false}", "package p\nfunc mayApply()bool {return canEdit()}\nfunc screen()bool {ok:=mayApply(); if !ok {return false}; return true}"},
		{"swift", "func canEdit() -> Bool { return false }", "func mayApply() -> Bool { return canEdit() }\nfunc screen() { let ok = mayApply(); guard ok else { return }; apply() }"},
		{"kotlin", "fun canEdit() = false", "fun mayApply() = canEdit()\nfun screen() { val ok = mayApply(); if (!ok) return; apply() }"},
	} {
		_, got := reviewExample(t, tc.lang, tc.body, strings.Replace(tc.body, "false", "true", 1), tc.other, "Authorization decision", 0)
		expectSteps(t, got, "canEdit returns", "mayApply returns", "assigns the value to ok", "screen tests")
	}
	before := "package p\nfunc canEdit(owner,staff bool)bool {return owner && staff}"
	_, got := reviewExample(t, "go", before, strings.Replace(before, "&&", "||", 1), "package p\nfunc show(){if !canEdit(true,false){return}}", "Boolean logic", 0)
	expectSteps(t, got, "decision", "show tests")
	a := "package p\nfunc store(){}\nfunc save(isAdmin bool){\n audit()\n if !isAdmin {return}\n store()\n}\nfunc audit(){}"
	_, got = reviewExample(t, "go", a, strings.Replace(a, " if !isAdmin {return}\n", "", 1), "package p\nfunc submit(){save(false)}\nfunc open(){submit()}", "Authorization check removed", 5)
	expectSteps(t, got, "open calls submit", "submit calls save with isAdmin = false", "early exit", "store(")
}

func TestReviewFlowGoError(t *testing.T) {
	before := "package p\nfunc save(err error)error{\n if err!=nil {return err}\n return err\n}"
	_, got := reviewExample(t, "go", before, strings.Replace(before, " if err!=nil {return err}\n", "", 1), "package p\nfunc wrap(err error)error{return save(err)}\nfunc caller(e error){err:=wrap(e); if err!=nil {return}}", "Error check removed", 3)
	expectSteps(t, got, "save receives err", "save returns the error", "wrap returns", "caller assigns", "caller tests")
	_, checked := reviewExample(t, "go", before, strings.Replace(before, " if err!=nil {return err}\n", "", 1), "package p\nfunc attempt(e error){if err:=save(e); err!=nil {return}}", "Error check removed", 3)
	expectSteps(t, checked, "save returns the error", "attempt checks the error")
	a := "package p\nfunc read() (string,error){return \"\",nil}\nfunc view()string{\n value, err:=read()\n if err!=nil{return \"\"}\n return value\n}"
	b := strings.Replace(strings.Replace(a, "value, err", "value, _", 1), " if err!=nil{return \"\"}\n", "", 1)
	_, got = reviewExample(t, "go", a, b, "package p\nfunc run(){view()}", "Error result discarded", 0)
	expectSteps(t, got, "run calls view", "read declares error as its last result", "view discards")
}

func TestReviewFlowThrownErrors(t *testing.T) {
	a := "func load() throws { try? request() }"
	for _, tc := range []struct{ after, caller, last string }{
		{"try!", "", "traps"},
		{"try", "func wrapper() throws { try load() }\nfunc screen() { try? wrapper() }", "converts the error to nil"},
		{"try", "func wrapper() { do { try load() } catch { return } }", "catch may handle"},
	} {
		_, got := reviewExample(t, "swift", a, strings.Replace(a, "try?", tc.after, 1), tc.caller, "Error handling", 0)
		expectSteps(t, got, "request throws", tc.last)
	}
	a = "fun load() { try { read() } catch (e: Exception) { return } }"
	_, got := reviewExample(t, "kotlin", a, "fun load() { read() }", "fun screen() { try { load() } catch (e: Exception) { return } }", "Catch removed", 0)
	expectSteps(t, got, "escapes", "screen", "catch may handle")
}

func TestReviewFlowBoundaries(t *testing.T) {
	a := "fun read(): String {\n var text = \"fixed\"\n text = \"replacement\"\n return send(text)\n}"
	b := strings.Replace(a, "\"fixed\"", "readln()", 1)
	_, got := reviewExample(t, "kotlin", a, b, "fun send(value: String) = value", "External input", 0)
	expectSteps(t, got, "text is reassigned")
	if strings.Contains(fmt.Sprint(got.Paths), "send") {
		t.Fatal("trace passed replacement", got)
	}
	e := New()
	index := e.Adapters["kotlin"].Index
	base, _ := index([]byte(a))
	saved, _ := index([]byte(b))
	if result := e.Evolution(base, saved, base, false); len(result) != 1 || result[0].State != "Resolved" {
		t.Fatal(result)
	}
	if result := e.Evolution(base, saved, Snapshot{}, false); len(result) != 1 || result[0].State != "Needs review" {
		t.Fatal(result)
	}
	// A helper returning the traced value must resume at its own call site.
	before := "fun choose(): String {\n val value = \"fixed\"\n return echo(value)\n}"
	after := strings.Replace(before, "\"fixed\"", "readln()", 1)
	_, got = reviewExample(t, "kotlin", before, after, "fun echo(x: String) = x\nfun unrelated() = echo(\"constant\")", "External input", 0)
	if strings.Contains(fmt.Sprint(got.Paths), "unrelated") {
		t.Fatal(got)
	}
	expectSteps(t, got, "echo receives", "echo returns", "choose returns")
}

func TestReviewFlowNoNoise(t *testing.T) {
	for _, tc := range []struct{ lang, a, b string }{
		{"go", "package p\nfunc flag()bool{return false}", "package p\nfunc flag()bool{return true}"},
		{"go", "package p\nfunc f(){v,ok:=load()}", "package p\nfunc f(){v,_:=load()}"},
		{"kotlin", "fun f() { readln() }", "fun f() {\n readln()\n}"},
		{"swift", "func f() { }", "func f() { print(\"readLine()\") }"},
		{"kotlin", "fun f() { }", "fun f() { /* readLine() */ }"},
	} {
		got, ok := New().Compare(tc.lang, []byte(tc.a), []byte(tc.b), []Pair{{1, 1}, {2, 2}})
		if !ok || len(got) > 0 {
			t.Fatal(tc, got)
		}
	}
}

func BenchmarkReviewUses120(b *testing.B) {
	src := Sources{Files: map[string][]byte{}}
	for i := range 120 {
		src.Files[fmt.Sprintf("file%d.go", i)] = []byte(fmt.Sprintf("package p\nfunc canEdit%d()bool{return true}\nfunc wrap%d()bool{return canEdit%d()}\nfunc view%d(){ok:=wrap%d(); if !ok{return}}", i, i, i, i, i))
	}
	p := buildGoFlow(b.Context(), src)
	f := Finding{Kind: "Authorization decision", Line: 2}
	for b.Loop() {
		got := p.TraceReview(b.Context(), Location{"file20.go", 2}, f, 0)
		if len(got.Paths) != 1 {
			b.Fatal(got)
		}
	}
}
