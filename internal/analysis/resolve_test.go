package analysis

import (
	"context"
	"testing"
)

func TestGoBindsDeclarationsAcrossPackages(t *testing.T) {
	files := map[string][]byte{
		"go.mod":            []byte("module example.test/review\n"),
		"price/fee.go":      []byte("package price\ntype Cart[T any] struct{ n T }\nfunc (c *Cart[T]) Fee(n int) bool { return n > 10 }\nfunc Fee(n int) bool { return n > 2 }\n"),
		"price/other.go":    []byte("package price\ntype Order struct{}\nfunc (o Order) Fee(n int) bool { return n > 7 }\n"),
		"store.go":          []byte("package store\nimport p \"example.test/review/price\"\ntype Rule interface{ Fee(int) bool }\nfunc check(c p.Cart[string],o p.Order,r Rule) {\n c.Fee(1)\n o.Fee(2)\n p.Fee(3)\n r.Fee(4)\n (*p.Cart[string]).Fee(&c,5)\n}\n"),
		"price/fee_test.go": []byte("package price_test\nimport \"example.test/review/price\"\nfunc example() { price.Fee(3) }\n"),
		"price/ignored.go":  []byte("//go:build review_lens_unused_test_tag\n\npackage price\nfunc Fee(int) bool { return false }"),
	}
	got := New().Adapters["go"].Resolver.Resolve(context.Background(), Sources{Files: files})
	want := map[Location]Location{
		{"store.go", 5}:          {"price/fee.go", 3},
		{"store.go", 6}:          {"price/other.go", 3},
		{"store.go", 7}:          {"price/fee.go", 4},
		{"store.go", 8}:          {},
		{"store.go", 9}:          {"price/fee.go", 3},
		{"price/fee_test.go", 3}: {"price/fee.go", 4},
	}
	for _, c := range got.Calls {
		if c.Name != "Fee" {
			continue
		}
		if target, ok := want[c.Site]; !ok || c.Target != target || target.Line > 0 && !got.Functions[target] {
			t.Errorf("wrong target %+v, want %+v", c, target)
		}
		delete(want, c.Site)
	}
	if len(want) != 0 {
		t.Fatalf("missing bindings: %v", want)
	}
}

func TestGoTypeResolutionPreservesUncertainty(t *testing.T) {
	src := Sources{Files: map[string][]byte{
		"price.go": []byte("package price\nfunc Fee(n int) bool { return n > 3 }\n"),
		"cart.go":  []byte("package price\nimport \"not.available/example\"\nfunc run(Fee func(int)bool) {\n Fee(1)\n example.Fee(2)\n}\n"),
	}}
	got := resolveGo(context.Background(), src)
	if !got.Partial || len(got.Calls) != 2 {
		t.Fatal(got)
	}
	for _, c := range got.Calls {
		if c.Target.Line != 0 {
			t.Fatal(c)
		}
	}
	src.Files["dupe.go"] = []byte("package price\nfunc Fee(float64) bool {return true}\n")
	if dup := resolveGo(context.Background(), src); len(dup.Functions) > 0 {
		t.Fatal(dup)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r := resolveGo(ctx, src); len(r.Calls) > 0 {
		t.Fatal("cancelled check returned bindings")
	}
}

func TestSwiftMalformedOutputAndDirectivesStayUnconfirmed(t *testing.T) {
	for _, data := range []string{"", "garbage", "{}", "{\"_kind\":\"source_file\",\"filename\":\"f0.swift\"} unexpected"} {
		got := swiftBindings([]byte(data), map[string]string{"f0.swift": "File.swift"}, map[string][]byte{"File.swift": []byte("func fee() {}")})
		if len(got.Functions) > 0 || len(got.Calls) > 0 || len(got.Symbols) > 0 {
			t.Fatal(got)
		}
	}
	got := resolveSwift(context.Background(), Sources{Files: map[string][]byte{"File.swift": []byte("#if DEBUG\nfunc fee() {}\n#endif")}, Compile: func(context.Context, map[string][]byte) ([]byte, bool) {
		t.Fatal("sent a conditional build to the compiler")
		return nil, false
	}})
	if len(got.Functions) > 0 {
		t.Fatal(got)
	}
}

func TestSwiftTypeLinksRequireTheExactLocalType(t *testing.T) {
	// Deliberately put the type declaration last in the tree. References
	// can arrive before their declaration, including across source files.
	raw := []byte(`{"_kind":"source_file","filename":"f0.swift","decls":[
		{"_kind":"declref_expr","range":{"start":14},"decl":{"base_name":"x","type_usr":"$s4Shop3BoxVD"}},
		{"_kind":"declref_expr","range":{"start":16},"decl":{"base_name":"y","type_usr":"$s4Shop3BoxVSgD"}},
		{"_kind":"declref_expr","range":{"start":18},"decl":{"base_name":"z","type_usr":"$s5Other3BoxVD"}},
		{"_kind":"type_expr","range":{"start":20},"type":"$s4Shop3BoxVmD"},
		{"_kind":"struct_decl","name":{"base_name":{"name":"Box"}},"range":{"start":0},"usr":"s:4Shop3BoxV","interface_type":"$s4Shop3BoxVmD"}
	]}`)
	files := map[string][]byte{"Box.swift": []byte("struct Box {}\nx\ny\nz\nBox()")}
	got := swiftBindings(raw, map[string]string{"f0.swift": "Box.swift"}, files)
	byLine := map[int]TypedSymbol{}
	for _, symbol := range got.Symbols {
		byLine[symbol.Line] = symbol
	}
	id := byLine[1].ID
	if len(byLine) != 5 || id == 0 || byLine[2].TypeID != id || byLine[5].ID != id {
		t.Fatal("lost the locally declared type")
	}
	if byLine[3].TypeID != 0 || byLine[4].TypeID != 0 {
		t.Fatal("linked an optional or a different module's type to Box")
	}
}
