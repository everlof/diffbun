package analysis

import (
	"fmt"
	"strings"
	"testing"
)

func TestContractGuardEdits(t *testing.T) {
	for _, tc := range []struct{ lang, signature, guard, kind string }{
		{"go", "package sample; func display(account *Account) string {", "if account == nil { return \"guest\" }", "Null check removed"},
		{"go", "package sample; func save() error {", "if err != nil { return err }", "Error check removed"},
		{"go", "package sample; func save() error {", "if !canEdit(user) { return err }", "Authorization check removed"},
		{"swift", "func save() {", "guard isAuthorized else { return }", "Authorization check removed"},
		{"swift", "func load(user: User?) {", "guard let user else { return }", "Null check removed"},
		{"kotlin", "fun load(user: User?) {", "if (user == null) return", "Null check removed"},
		{"kotlin", "fun load(user: User?) {", "requireNotNull(user)", "Null check removed"},
		{"kotlin", "fun load(user: User?) {", "val current = user ?: return", "Null check removed"},
		{"kotlin", "fun save() {", "if (!hasPermission(user)) return", "Authorization check removed"},
		{"kotlin", "fun save() {", "require(hasPermission(user))", "Authorization check removed"},
		{"kotlin", "fun save(user: User) {", "if (!user.canEdit) return", "Authorization check removed"},
		{"kotlin", "fun save(user: User) {", "if (!access.rules.hasPermission(user)) return", "Authorization check removed"},
		{"swift", "func save(user: User) {", "if !user.canEdit { return }", "Authorization check removed"},
		{"swift", "func save(user: User) {", "guard user.canEdit else { return }", "Authorization check removed"},
		{"kotlin", "fun load(user: User?) {", "if (user == null) {\n return\n}", "Null check removed"},
		{"swift", "func load(user: User?) {", "if user == nil {\n return\n}", "Null check removed"},
	} {
		a := tc.signature + "\n" + tc.guard + "\n submit()\n}"
		b := strings.Replace(a, tc.guard, "", 1)
		engine := New()
		if !engine.Adapters[tc.lang].MayMatch(tc.guard) {
			t.Error("prefilter missed", tc.guard)
		}
		got, ok := engine.Compare(tc.lang, []byte(a), []byte(b), []Pair{{Old: 2}})
		if !ok || len(got) != 1 || got[0].Kind != tc.kind || got[0].WhatIf == nil || !got[0].Removed {
			t.Errorf("%s: %+v", tc.guard, got)
		}
		moved := tc.signature + "\n submit()\n" + tc.guard + "\n}"
		if changes, _ := engine.Compare(tc.lang, []byte(a), []byte(moved), []Pair{{Old: 2}, {New: 3}}); len(changes) != 0 {
			t.Error("move", changes)
		}
	}
}

// An early exit that also logs, or leaves in another way, is still there.
func TestRewrittenExitIsNotRemoved(t *testing.T) {
	kotlin, swift := "fun load(user: User?) {", "func load(user: User?) {"
	golang := "package p; func save(items []string) error {"
	for _, tc := range []struct {
		lang, signature, old, new string
		kind                      string
	}{
		{"kotlin", kotlin, "if (user == null) return", "if (user == null) {\n log()\n return\n}", ""},
		{"kotlin", kotlin, "if (user == null) { return }", "if (user == null) { log(); return }", ""},
		{"kotlin", kotlin, "if (!hasPermission(user)) return", "if (!hasPermission(user))\n{\n log(user) { it }\n throw Denied()\n}", ""},
		{"kotlin", kotlin, "if (user == null) return", "if (user == null) error(\"No user\")", ""},
		{"kotlin", kotlin, "val current = user ?: return", "val current = user\n ?: return", ""},
		{"kotlin", kotlin, "val current = user ?: return", "val current = user ?: run {\n log()\n return\n}", ""},
		{"kotlin", kotlin, "if (user == null) return", "if (user == null) {\n log()\n}", "Null check removed"},
		{"kotlin", kotlin, "if (user == null) {\n log()\n return\n}", "if (user == null) {\n log()\n users.any { return }\n}", "Null check removed"},
		{"swift", swift, "if user == nil { return }", "if user == nil {\n log()\n return\n}", ""},
		{"swift", swift, "if user == nil { return }", "if user == nil { fatalError() }", ""},
		{"go", golang, "if err != nil { return err }", "if err != nil { return err } else { log() }", ""},
		{"go", golang, "for range items { if err != nil { return err } }", "for range items { if err != nil { continue } }", ""},
		{"go", golang, "if err != nil { return err }", "if err != nil { log.Fatalf(\"%v\", err) }", ""},
		{"go", golang, "err := run()\nif err != nil { return err }", "return run()", ""},
		{"go", golang, "if err := run(); err != nil { return err }", "return run()", ""},
		{"go", golang, "if err := run(); err != nil { return err }", "return other()", "Error check removed"},
		{"go", golang, "if err != nil { return err }", "if err != nil { log.Print(err) }", "Error check removed"},
		{"js", "function load(user) {", "if (!user) return;", "if (!user) return; else log()", ""},
		{"js", "function load(user) {", "for (;;) { if (!user) return; }", "for (;;) { if (!user) { log(); continue } }", ""},
		{"js", "function load(user) {", "if (!user) return;", "if (!user) log()", "Guard removed"},
		{"kotlin", kotlin, "if (user == null) return\nif (!ready) return", "if (user == null || !ready) return", ""},
		{"kotlin", kotlin, "if (user == null) return\nif (!ready) return", "if (user == null || late(1, 2)) {\n return\n}", "Guard removed"},
		{"swift", swift, "if user == nil { return }\nif !ready { return }", "if late(1, 2) || user == nil || !ready { return }", ""},
		{"swift", swift, "if user == nil { return }\nif late { return }", "if late || user == nil, ready { return }", "Null check removed"},
		{"swift", swift, "guard let user = user else { return }\nguard user.ready else { return }", "guard let user, user.ready else { return }", ""},
		{"swift", swift, "guard let user else { return }\nif late { return }", "guard late || ready, let user else { return }", "Null check removed"},
		{"go", golang, "if items == nil { return nil }\nif !ready { return err }", "if len(items) > 9 || (items == nil || !ready) { return err }", ""},
		{"go", golang, "if items == nil { return nil }\nif late { return err }", "if items == nil && late { return err }", "Null check removed"},
		{"js", "function load(user) {", "if (!user) return;\nif (user.name === null) return;", "if (!user || (user.name === null || late)) return;", ""},
		{"js", "function load(user) {", "if (!user) return;\nif (late) return;", "if (!user && late) return;", "Guard removed"},
	} {
		source := func(body string) []byte { return []byte(tc.signature + "\n" + body + "\n submit()\n}") }
		var pairs []Pair
		for i := range max(strings.Count(tc.old, "\n"), strings.Count(tc.new, "\n")) + 1 {
			pairs = append(pairs, Pair{Old: i + 2, New: i + 2})
		}
		e := New()
		got, ok := e.Compare(tc.lang, source(tc.old), source(tc.new), pairs)
		if !ok || len(got) > 1 || len(got) == 1 && got[0].Kind != tc.kind || len(got) == 0 && tc.kind != "" {
			t.Errorf("%s => %s: ok=%v %+v", tc.old, tc.new, ok, got)
		}
		a, _ := e.Adapters[tc.lang].Index(source(tc.old))
		b, _ := e.Adapters[tc.lang].Index(source(tc.new))
		if got := e.Evolution(a, a, b, false); (len(got) > 0) != (tc.kind != "") {
			t.Errorf("%s => %s since the last review: %+v", tc.old, tc.new, got)
		}
	}
}

func TestContractResultAndFailureChanges(t *testing.T) {
	for _, tc := range []struct{ lang, a, old, new, kind string }{
		{"go", "package p; func load() *Entry {return nil}", "*Entry", "Entry", "Return type"},
		{"swift", "func load() -> String { return text }", "String", "String?", "Return type"},
		{"kotlin", "fun load(): String = text", "String", "String?", "Return type"},
		{"swift", "func load() throws { try? send() }", "try?", "try", "Error handling"},
		{"swift", "func load() { do { try send() } catch { return } }", "do { try send() } catch { return }", "try send()", "Catch removed"},
		{"kotlin", "fun load() { try { send() } catch (e: Exception) { return } }", "try { send() } catch (e: Exception) { return }", "send()", "Catch removed"},
	} {
		got, ok := New().Compare(tc.lang, []byte(tc.a), []byte(strings.Replace(tc.a, tc.old, tc.new, 1)), []Pair{{1, 1}})
		if !ok || len(got) != 1 || got[0].Kind != tc.kind {
			t.Errorf("%s: %+v", tc.a, got)
		}
	}
}

func TestBehaviorEvolution(t *testing.T) {
	e := New()
	index := func(n int) Snapshot {
		src := fmt.Sprintf("package p\nfunc fee(total int) bool {return total >= %d}", n)
		s, _ := e.Adapters["go"].Index([]byte(src))
		return s
	}
	for _, tc := range []struct {
		saved, head int
		want        string
	}{{10, 12, "Introduced"}, {12, 10, "Resolved"}, {11, 12, "Expanded"}, {12, 12, "Unchanged"}, {13, 11, "Changed"}, {12, 8, "Changed"}} {
		got := e.Evolution(index(10), index(tc.saved), index(tc.head), false)
		if len(got) != 1 || got[0].State != tc.want {
			t.Errorf("%+v => %+v", tc, got)
		}
	}
	got := e.Evolution(index(10), index(12), Snapshot{}, false)
	if len(got) != 1 || got[0].State != "Needs review" {
		t.Fatal(got)
	}
}

func TestContractAvoidsAmbiguousCallsAndCatchEdits(t *testing.T) {
	e := New()
	src := "func show(user: User? = nil, _ count: Int?) {}\nfunc other() { show(nil) }"
	s, ok := e.Adapters["swift"].Index([]byte(src))
	if !ok || len(s.Symbols.Functions) != 2 || len(s.Symbols.Calls) != 1 {
		t.Fatal(s.Symbols)
	}
	f := Finding{Kind: "Null check removed", Input: "user"}
	if detail := f.ExplainCall(s.Symbols.Functions[0].Params, s.Symbols.Calls[0]); detail != "" {
		t.Error("attributed an unlabeled argument to an omitted named argument", detail)
	}
	before := "func f() { do { try run() } catch { return } }"
	for _, body := range []string{"", "cleanup()"} {
		after := strings.Replace(before, "return", body, 1)
		if got, _ := e.Compare("swift", []byte(before), []byte(after), []Pair{{1, 1}}); len(got) != 0 {
			t.Error("changing a catch body is not a removal", got)
		}
	}
}

func TestLiteralCallEvidence(t *testing.T) {
	for _, tc := range []struct{ lang, src string }{
		{"go", "package p;func fee(total int)bool{return total >= 10}\nfunc other(){fee(10);fee(11)}"},
		{"swift", "func fee(_ total: Int) -> Bool { return total >= 10 }\nfunc other(){fee(10);fee(11)}"},
		{"kotlin", "fun fee(total: Int) = total >= 10\nfun other(){fee(total = 10);fee(11)}"},
	} {
		e := New()
		a, _ := e.Adapters[tc.lang].Index([]byte(tc.src))
		b, _ := e.Adapters[tc.lang].Index([]byte(strings.Replace(tc.src, ">=", ">", 1)))
		changes := e.CompareSnapshots(a, b, []Pair{{1, 1}}, false)
		if len(changes) != 1 || len(b.Symbols.Calls) != 2 {
			t.Fatal(tc, changes, b.Symbols)
		}
		f := changes[0]
		params := b.Symbols.Functions[0].Params
		if !strings.Contains(f.ExplainCall(params, b.Symbols.Calls[0]), "true → false") || f.ExplainCall(params, b.Symbols.Calls[1]) != "" {
			t.Fatal(tc, changes, b.Symbols)
		}
	}
}
