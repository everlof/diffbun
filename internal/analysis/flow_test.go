package analysis

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func traceFixture(t *testing.T, lang string, files map[string]string, at Location, param string, line int) FlowResult {
	t.Helper()
	src := Sources{Files: map[string][]byte{}}
	for path, s := range files {
		src.Files[path] = []byte(s)
	}
	program := New().Adapters[lang].Flow.Build(t.Context(), src)
	return program.Trace(t.Context(), at, param, line)
}

func TestFlowGoAcrossPackagesAndReturns(t *testing.T) {
	files := map[string]string{
		"go.mod": "module example.test/trace\n",
		"model/user.go": `package model
type User struct{Name string}
func Label(entry *User) string {
 alias:=entry
 if alias != nil {return "ok"}
 return read(alias)
}
func read(item *User)string {return item.Name}`,
		"caller.go": `package caller
import "example.test/trace/model"
func forward(value *model.User) string { return model.Label(value) }
func missing() *model.User {return nil}
func View() string {
 u := missing()
 return forward(u)
}`,
	}
	r := traceFixture(t, "go", files, Location{"model/user.go", 3}, "entry", 0)
	if len(r.Paths) != 1 || r.Paths[0].Hypothetical || !r.Typed || r.Partial {
		t.Fatalf("%+v", r)
	}
	steps := r.Paths[0].Steps
	if len(steps) != 11 || steps[0].Line != 4 || steps[0].Path != "caller.go" || steps[len(steps)-1] != (ValueStep{"model/user.go", 8, "item.Name dereferences nil"}) {
		t.Fatalf("%+v", steps)
	}
}

func TestFlowReturnsToCaller(t *testing.T) {
	files := map[string]string{"entry.go": `package example
type User struct{Name string}
func normalize(u *User)*User {return u}
func show()string {return normalize(nil).Name}`}
	r := traceFixture(t, "go", files, Location{"entry.go", 3}, "u", 0)
	if len(r.Paths) != 1 || r.Paths[0].Hypothetical || !strings.Contains(r.Paths[0].Steps[2].Detail, "returns nil") || r.Paths[0].Steps[3].Line != 4 {
		t.Fatal(r)
	}
}

func TestFlowGoStopsAndAliases(t *testing.T) {
	for _, tc := range []struct {
		body, caller           string
		concrete, hypothetical bool
	}{
		{"return a.Name", "return view(nil)", true, false},
		{"return a.Name", "var v *User; return view(v)", true, false},
		{"return a.Name", "return view(&User{})", false, true},
		{"return a.Name", "return view(new(User))", false, true},
		{"if a == nil { return \"guest\" };return a.Name", "return view(nil)", false, false},
		{"if nil == a { a=&User{} }; return a.Name", "return view(nil)", false, false},
		{"a=&User{};return a.Name", "return view(nil)", false, false},
		{"alias:=a; a=&User{};return alias.Name", "return view(nil)", true, false},
		{"alias:=a; if alias==nil{return \"guest\"};return a.Name", "return view(nil)", false, false},
		{"{a:=&User{};return a.Name}", "return view(nil)", false, false},
		{"return a.safe()", "return view(nil)", false, false},
		{"return view(a)", "return view(nil)", false, false},
		{"return a.Name", "var v *User; if v==nil {return \"guest\"};return view(v)", false, true},
		{"return a.Name", "var v *User; v=&User{};return view(v)", false, true},
		{"return a.Name", "var v *User; if v!=nil {return view(v)};return \"guest\"", false, true},
	} {
		text := fmt.Sprintf("package test\ntype User struct{Name string}\nfunc (a *User) safe() string{return \"guest\"}\nfunc view(a *User) string {%s}\nfunc entry() string {%s}", tc.body, tc.caller)
		got := traceFixture(t, "go", map[string]string{"a.go": text}, Location{"a.go", 4}, "a", 0)
		if (len(got.Paths) > 0) != (tc.concrete || tc.hypothetical) || len(got.Paths) > 0 && got.Paths[0].Hypothetical != tc.hypothetical {
			t.Errorf("%s / %s: %+v", tc.body, tc.caller, got)
		}
	}
}

func TestFlowMobile(t *testing.T) {
	for _, tc := range []struct{ lang, body, caller, guard string }{
		{"swift", "func label(_ account: Account?) -> String {\n let alias = account\n return alias!.name\n}", "func open() -> String { return wrapper(value: nil) }\nfunc wrapper(value: Account?) -> String { return label(value) }", "guard let account else { return \"unknown\" }"},
		{"kotlin", "fun label(account: Account?): String {\n val alias = account\n return alias!!.name\n}", "fun open() = wrapper(value = null)\nfun wrapper(value: Account?) = label(value)", "if (account == null) return \"unknown\""},
	} {
		files := map[string]string{"label": tc.body, "view": tc.caller}
		at := Location{"label", 1}
		got := traceFixture(t, tc.lang, files, at, "alias", 3)
		if len(got.Paths) != 1 || got.Paths[0].Hypothetical || got.Typed || len(got.Paths[0].Steps) != 6 {
			t.Errorf("%s: %+v", tc.lang, got)
		}
		if other := traceFixture(t, tc.lang, files, at, "alias", 2); len(other.Paths) > 0 {
			t.Error("wrong sink line", other)
		}
		files["label"] = strings.Replace(tc.body, "{", "{\n"+tc.guard, 1)
		if guarded := traceFixture(t, tc.lang, files, at, "account", 0); len(guarded.Paths) > 0 || guarded.Barrier == nil || guarded.Barrier.Line != 2 {
			t.Error("guarded", guarded)
		}
		files["label"] = tc.body
		files["ambiguous"] = tc.body
		if got := traceFixture(t, tc.lang, files, at, "alias", 3); len(got.Paths) != 1 || !got.Paths[0].Hypothetical {
			t.Error("ambiguous function", got)
		}
	}
}

func BenchmarkFlow120(b *testing.B) {
	src := Sources{Files: map[string][]byte{}}
	for i := range 120 {
		src.Files[fmt.Sprintf("file%d.go", i)] = []byte(fmt.Sprintf("package example\nfunc render%d(v *int) int {alias:=v; return *alias}\nfunc wrapper%d(v *int)int{return render%d(v)}\nfunc caller%d()int{return wrapper%d(nil)}", i, i, i, i, i))
	}
	ctx := b.Context()
	at := Location{"file20.go", 2}
	b.Run("Build", func(b *testing.B) {
		for b.Loop() {
			p := buildGoFlow(ctx, src)
			if len(p.funcs) != 360 {
				b.Fatal("incomplete model")
			}
		}
	})
	p := buildGoFlow(ctx, src)
	b.Run("Trace", func(b *testing.B) {
		for b.Loop() {
			r := p.Trace(ctx, at, "v", 0)
			if len(r.Paths) != 1 || r.Paths[0].Hypothetical {
				b.Fatal(r)
			}
		}
	})
}

func TestFlowLimitAndCancellation(t *testing.T) {
	code := "package p\ntype User struct{Name string}\nfunc show(a *User)string{return a.Name}\n"
	for i := range 10 {
		code += fmt.Sprintf("func open%d()string{return show(nil)}\n", i)
	}
	p := buildGoFlow(t.Context(), Sources{Files: map[string][]byte{"a.go": []byte(code)}})
	at := Location{"a.go", 3}
	got := p.Trace(t.Context(), at, "a", 0)
	if !got.Partial || len(got.Paths) != 4 || !slices.Equal(got.Paths[0].Steps, p.Trace(t.Context(), at, "a", 0).Paths[0].Steps) {
		t.Fatal(got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := p.Trace(ctx, at, "a", 0); len(got.Paths) > 0 {
		t.Error(got)
	}
}
