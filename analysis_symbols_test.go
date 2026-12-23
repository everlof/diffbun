package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"review-lens/internal/analysis"
)

func waitForTypes(t *testing.T, wait time.Duration) {
	before := typeCheckWait
	typeCheckWait = wait
	t.Cleanup(func() { typeCheckWait = before })
}

func TestTypesThatTookTooLongAreNamedLater(t *testing.T) {
	waitForTypes(t, 20*time.Millisecond)
	s := testServer(t, "")
	src := &Source{HeadMode: "commit", Head: strings.Repeat("a", 40)}
	s.analysis.folders = map[folderKey]*checkedFolder{{src.Head, "Shop", "swift"}: {
		bindings: analysis.Bindings{Symbols: []analysis.TypedSymbol{{Name: "count", Type: "$sSi"}}},
	}}
	asked, slow := 0, true
	compiler := typeCompilers["swiftc"]
	compiler.format = func(ctx context.Context, symbols []analysis.TypedSymbol) {
		asked++
		name := symbols[0].Type
		symbols[0].Type = ""
		if slow {
			<-ctx.Done()
		} else if name == "$sSi" {
			symbols[0].Type = "Int"
		}
	}
	typeCompilers["test"] = compiler
	t.Cleanup(func() { delete(typeCompilers, "test") })
	types := func() string {
		check := s.checkSymbols(src, "Shop/Pay.swift", "new", &analysis.Resolver{Compiler: "test"})
		if len(check.Symbols) != 1 {
			t.Fatalf("got %d symbols", len(check.Symbols))
		}
		return check.Symbols[0].Type
	}
	if got := types(); got != "" {
		t.Fatalf("showed %q when the time ran out", got)
	}
	slow = false
	typeCheckWait = time.Minute
	if got := types(); got != "Int" {
		t.Fatalf("the next request got %q", got)
	}
	if got := types(); got != "Int" || asked != 2 {
		t.Fatalf("got %q after asking %d times", got, asked)
	}
}

func TestSwiftInspectorTypes(t *testing.T) {
	waitForTypes(t, 2*time.Minute)
	root := sourceFixture(t)
	sourceWrite(t, root, "Shop/Cart.swift", "struct Cart {\n func load(_ n: Int) -> Int { n }\n func load(_ text: String) -> String { text }\n func transact(_ work: (Int) -> Int) -> Int { work(1) }\n}\nfunc makeCart() -> Cart { Cart() }\n")
	write := func(arg string) {
		sourceWrite(t, root, "Shop/Pay.swift", "func pay() {\n let cart = makeCart()\n let s = \"🌱\"; _ = s; _ = cart.load("+arg+")\n _ = cart.transact { item in cart.load(item) }\n}\n")
	}
	write("\"x\"")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Start")
	write("3")
	sourceGit(t, root, "commit", "-qam", "Overload")
	a := sourceArgs(root)
	a.Sources = []string{"HEAD~1..HEAD"}
	src, byPath := sourceLoad(t, a)
	if !swiftCheckerAvailable(src) {
		t.Skip("requires Swift compiler and macOS sandbox")
	}
	s := testServer(t, "")
	s.Hub.Jev = NewJevChat(src, []*FileDiff{byPath["Shop/Pay.swift"]}, a)
	s.Hub.Build = "symbols"
	write("nil")
	key := folderKey{src.Head, "Shop", "swift"}
	s.analysis.impact = []impactResult{{target: callTarget{lang: "swift", name: "load", decl: analysis.Location{Path: "Shop/Cart.swift", Line: 2}}}}
	s.analysis.report.Findings = []locatedFinding{{}}
	impact := s.checkImpact(src, nil, &s.analysis, 0)
	checked := s.analysis.folders[key]
	if !impact.Checked || len(impact.Calls) != 2 || checked == nil || checked.formatted {
		t.Fatal("expected Blast radius to cache the compiler result without formatting types")
	}
	auth := map[string]string{"X-Lens-Token": s.Hub.PageToken}
	url := "/api/analysis/symbols?build=symbols&part=types&path=Shop/Pay.swift&side="
	for _, tc := range []struct {
		side   string
		target int
	}{{"new", 2}, {"old", 3}, {"new", 2}} {
		res := serverRequest(t, s, "GET", url+tc.side, "", auth)
		var check symbolCheck
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &check) != nil || check.Files != 2 {
			t.Fatalf("no bindings on %s, status %d", tc.side, res.Code)
		}
		var method, call, closure, item, cart, use bool
		var declID, refID, cartID, cartType, initType int
		for _, x := range check.Symbols {
			if x.Name == "Cart" && x.Path == "Shop/Cart.swift" {
				if x.Decl && x.Line == 1 {
					cartID = x.ID
				} else if !x.Decl && x.Line == 6 {
					initType = x.ID
				}
			}
			if x.Name == "load" && x.Decl && x.Path == "Shop/Cart.swift" && x.Line == tc.target {
				declID = x.ID
				method = x.ID > 0
			}
			if x.Path != "Shop/Pay.swift" {
				continue
			}
			switch x.Name {
			case "load":
				if x.Line == 3 {
					refID = x.ID
					call = x.Call && x.Column == len(" let s = \"xx\"; _ = s; _ = cart.")
				}
			case "transact":
				closure = x.Call && x.ID > 0
			case "item":
				if x.Decl {
					item = x.Type == "Int"
				} else {
					use = x.Type == "Int"
				}
			case "cart":
				if x.Decl {
					cart = x.Type == "Cart"
					cartType = x.TypeID
				}
			}
		}
		if cartID == 0 || cartID != cartType || cartID != initType {
			t.Fatalf("inconsistent type identity on %s", tc.side)
		}
		if !method || !call || declID != refID || !closure || !cart || !item || !use {
			t.Fatalf("%s method=%v call=%v bound=%v trailing=%v inferred=%v closure parameter=%v use=%v", tc.side, method, call, declID == refID, closure, cart, item, use)
		}
	}
	if len(s.analysis.folders) != 2 || s.analysis.folders[key] != checked || !checked.formatted {
		t.Fatal("expected one shared compiler result per revision")
	}
	if serverRequest(t, s, "GET", strings.Replace(url+"new", "Pay.swift", "Cart.swift", 1), "", auth).Code != 404 {
		t.Fatal("accepted a non-reviewed entry")
	}
}

func TestSymbolProjectBoundaries(t *testing.T) {
	root := sourceFixture(t)
	sourceWrite(t, root, "web/cart.ts", "import {fee} from './fee'\nfee(42)\n")
	sourceWrite(t, root, "web/fee.ts", "export function fee(n: number) { return n }\n")
	sourceWrite(t, root, "web/vendor/generated.ts", "export const skip = true\n")
	sourceWrite(t, root, "web/data.ts", "a\x00b")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Web")
	a := sourceArgs(root)
	a.Sources = []string{"main...feature"}
	src, byPath := sourceLoad(t, a)
	path := "web/cart.ts"
	rename := "app/src/main/kotlin/a/Renamed.kt"
	files := []*FileDiff{byPath[path], byPath[rename]}
	s := testServer(t, "")
	h := s.Hub
	h.Jev, h.Build = NewJevChat(src, files, a), "current"
	if inspectors, ok := h.pageHost()["symbols"].(map[string]string); !ok || inspectors["ts"] != "js" {
		t.Fatal("added file did not enable navigation")
	}
	sourceWrite(t, root, "web/fee.ts", "edited after opening")
	auth := map[string]string{"X-Lens-Token": h.PageToken}
	url := "/api/analysis/symbols?part=project&build=current&path=" + path + "&side=new"
	for _, tc := range []struct {
		path    string
		headers map[string]string
		code    int
	}{
		{url, nil, 403},
		{url, map[string]string{"X-Lens-Token": h.PageToken, "Tailscale-User-Login": "remote"}, 403},
		{strings.Replace(url, "current", "old", 1), auth, 409},
		{url + "&since=unknown", auth, 409},
		{strings.Replace(url, path, "web/fee.ts", 1), auth, 404},
		{strings.Replace(url, "new", "old", 1), auth, 404},
		{strings.Replace(url, "new", "unknown", 1), auth, 404},
	} {
		if got := serverRequest(t, s, "GET", tc.path, "", tc.headers).Code; got != tc.code {
			t.Fatalf("got %d, want %d", got, tc.code)
		}
	}
	res := serverRequest(t, s, "GET", url, "", auth)
	var project symbolProject
	if res.Code != 200 || res.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(res.Body.Bytes(), &project) != nil ||
		project.Entry != path || len(project.Files) != 2 || !project.Partial || !strings.Contains(project.Files["web/fee.ts"], "return n") {
		t.Fatal("expected pinned same-language sources only")
	}
	if s.analysis.report.Build != "" {
		t.Fatal("inspection started a separate analysis")
	}
	s.comparison.Store(&reviewComparison{source: src, files: []*FileDiff{byPath[rename]}})
	if serverRequest(t, s, "GET", url+"&since="+src.Base, "", auth).Code != 404 {
		t.Fatal("comparison accepted a path only present in the main review")
	}
	old := loadSymbolProject(src, files, rename, "old", h.done)
	if old == nil || !strings.HasSuffix(old.Entry, "/Old.kt") || !strings.Contains(old.Files[old.Entry], "object Old") {
		t.Fatal("old-side lookup lost the renamed source")
	}
	h.ShareURL = "https://review.example.invalid"
	if h.pageHost()["symbols"] != nil || serverRequest(t, s, "GET", url, "", auth).Code != 403 {
		t.Fatal("repository sources exposed to shared review")
	}
}

func TestSymbolProjectStagedAddition(t *testing.T) {
	root := sourceFixture(t)
	a := sourceArgs(root)
	a.Staged = true
	sourceWrite(t, root, "new.ts", "export const active = true\n")
	sourceGit(t, root, "add", "new.ts")
	src, byPath := sourceLoad(t, a)
	sourceWrite(t, root, "new.ts", "export const active = false\n")
	sourceGit(t, root, "add", "new.ts")
	changed := []*FileDiff{byPath["new.ts"]}
	project := loadSymbolProject(src, changed, "new.ts", "new", nil)
	if project == nil || !project.Captured || project.Files["new.ts"] != "export const active = true\n" {
		t.Fatal("failed to reconstruct a staged addition from the captured diff")
	}
}

func TestSymbolProjectLimitsAndImports(t *testing.T) {
	root := sourceFixture(t)
	a := sourceArgs(root)
	a.Worktree = true
	sourceWrite(t, root, "client.ts", "export const version = 1\n")
	sourceGit(t, root, "add", "client.ts")
	sourceGit(t, root, "commit", "-qm", "Web")
	sourceWrite(t, root, "client.ts", "import {total} from './z'\ntotal()\n")
	src, byPath := sourceLoad(t, a)
	files := []*FileDiff{byPath["client.ts"]}
	sourceWrite(t, root, "client.ts", "unrelated later edit")
	add := func(name, text string) { files = append(files, &FileDiff{Path: name, Content: &text}) }
	for i := range symbolCountLimit + 2 {
		add(fmt.Sprintf("a%04d.ts", i), "export const a = 1\n")
	}
	add("z/index.ts", "export {total} from './total'\n")
	add("z/total.ts", "export function total() {}\n")
	add("large.ts", strings.Repeat("x", symbolFileLimit+1))
	project := loadSymbolProject(src, files, "client.ts", "new", nil)
	if project == nil {
		t.Fatal("snapshot unavailable")
	}
	if !project.Captured || !project.Partial || len(project.Files) != symbolCountLimit ||
		project.Files["large.ts"] != "" || !strings.Contains(project.Files["client.ts"], "total()") ||
		project.Files["z/index.ts"] == "" || project.Files["z/total.ts"] == "" {
		t.Fatalf("captured=%t partial=%t files=%d entry=%t index=%t total=%t", project.Captured, project.Partial, len(project.Files), strings.Contains(project.Files["client.ts"], "total()"), project.Files["z/index.ts"] != "", project.Files["z/total.ts"] != "")
	}
}
