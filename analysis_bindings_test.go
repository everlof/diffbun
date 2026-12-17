package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"review-lens/internal/analysis"
)

func TestCompilerBackedImpact(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	sourceWrite(t, root, "go.mod", "module example.test/price\n")
	sourceWrite(t, root, "billing/rules.go", "package billing\ntype Cart struct{}\nfunc (c Cart) Fee(n int) bool { return n >= 100 }\ntype Order struct{}\nfunc (o Order) Fee(n int) bool { return n >= 8 }\n")
	var calls strings.Builder
	calls.WriteString("package store\nimport b \"example.test/price/billing\"\nfunc use(cart b.Cart, order b.Order, unknown interface{Fee(int) bool}) {\n")
	for range 14 {
		calls.WriteString(" order.Fee(7)\n")
	}
	calls.WriteString(" cart.Fee(99)\n unknown.Fee(44)\n order.Fee(1); cart.Fee(2)\n}\n")
	sourceWrite(t, root, "client/store.go", calls.String())
	sourceWrite(t, root, "billing/rules_test.go", "package billing\nfunc example(){ Cart{}.Fee(1) }\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Before")
	sourceWrite(t, root, "billing/rules.go", "package billing\ntype Cart struct{}\nfunc (c Cart) Fee(n int) bool { return n > 100 }\ntype Order struct{}\nfunc (o Order) Fee(n int) bool { return n > 8 }\n")
	sourceGit(t, root, "commit", "-qam", "After")
	a := sourceArgs(root)
	a.Sources = []string{"HEAD^..HEAD"}
	src, byPath := sourceLoad(t, a)
	files := []*FileDiff{byPath["billing/rules.go"]}
	ScoreHeuristics(files)
	sourceWrite(t, root, "client/store.go", "package store\nfunc edited() {}\n")
	for _, origin := range []string{"", "https://review.example.ts.net"} {
		s := testServer(t, origin)
		h := s.Hub
		h.Jev = NewJevChat(src, files, a)
		h.Build = "commit"
		auth := map[string]string{"X-Lens-Token": h.PageToken}
		get := func(i int, part string) impactResult {
			t.Helper()
			res := serverRequest(t, s, "GET", fmt.Sprintf("/api/analysis/context?build=commit&part=%s&finding=%d", part, i), "", auth)
			if origin != "" {
				if res.Code != 403 {
					t.Fatal("shared page got type information")
				}
				return impactResult{}
			}
			var got impactResult
			if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &got) != nil {
				t.Fatal(res.Code)
			}
			return got
		}
		if origin != "" {
			get(0, "bindings")
			continue
		}
		if raw := get(0, "impact"); raw.Checker != "Go" || raw.Checked || len(raw.Calls) != 12 {
			t.Fatal(raw)
		}
		cart := get(0, "bindings")
		if cart.Symbol != "Cart.Fee" || !cart.Checked || len(cart.Calls) != 3 || !cart.Calls[0].Confirmed || !cart.Calls[1].Confirmed || cart.Calls[2].Confirmed ||
			len(cart.Tests) != 1 || !cart.Tests[0].Confirmed || !strings.Contains(cart.Calls[0].Code, "cart.Fee(99)") {
			t.Fatalf("%+v", cart)
		}
		order := get(1, "bindings")
		if order.Symbol != "Order.Fee" || !order.Checked || len(order.Calls) != 12 || !order.Partial || len(order.Tests) != 0 || !order.Calls[0].Confirmed {
			t.Fatal(order)
		}
		if get(0, "impact").Calls[0].Confirmed {
			t.Fatal("type check mutated syntax cache")
		}
		if !get(0, "bindings").Calls[0].Confirmed {
			t.Fatal("missing cached check")
		}
	}
}

func TestGoCapturedResolutionAndInterface(t *testing.T) {
	before := "package fee\ntype Cart struct{}\nfunc (c Cart) Fee(n int) bool {return n > 9}\n"
	calls := "package fee\nfunc use(c Cart, r interface{Fee(int)bool}) {\n c.Fee(5)\n r.Fee(6)\n}\n"
	files := []*FileDiff{{Path: "fee.go", Lang: "go", Content: &before}, {Path: "caller.go", Lang: "go", Content: &calls}}
	src := &Source{HeadMode: "worktree"}
	findings := []locatedFinding{{Finding: analysis.Finding{Line: 3}}}
	impact := findImpact(src, files, findings, nil)
	s := testServer(t, "")
	s.analysis.impact = impact
	s.analysis.report.Findings = findings
	got := s.checkImpact(src, files, &s.analysis, 0)
	if !got.Checked || !got.ChangedOnly || len(got.Calls) != 2 || !got.Calls[0].Confirmed || got.Calls[1].Confirmed {
		t.Fatal(got)
	}
}

func TestSwiftCompilerCheck(t *testing.T) {
	if !sandboxAvailable() {
		t.Skip("requires macOS sandbox")
	}
	if _, err := os.Stat("/usr/bin/swiftc"); err != nil {
		t.Skip("requires Swift compiler")
	}
	src := analysis.Sources{Files: map[string][]byte{
		"Cart.swift":              []byte("struct Cart {\n func pay(_ x: Int) -> Bool { return x > 10 }\n}\nfunc pay(_ x: Int) -> Bool { return x > 1 }\n"),
		"folder/Weird name.swift": []byte("func first(_ c: Cart) -> Bool {\n let label = \"åℤ\"; _ = label; let ok = c.pay(1)\n return ok || pay(5)\n}\n"),
	}, Compile: compileTree}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	got := analyzers.Adapters["swift"].Resolver.Resolve(ctx, src)
	seen := map[int]int{}
	for _, c := range got.Calls {
		if c.Name == "pay" {
			seen[c.Site.Line] = c.Target.Line
		}
	}
	if seen[2] != 2 || seen[3] != 4 {
		t.Fatalf("expected method and free function, got %v, declarations %d", seen, len(got.Functions))
	}
}
