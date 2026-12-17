package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"review-lens/internal/analysis"
)

func TestScopedImpactOnCommonNames(t *testing.T) {
	source := "let AppSettings = Settings.shared\nextension Settings {\n func setup() {\n if count > 0 { }\n }\n}"
	calls := "func start() {\n RPC.setup()\n AppSettings.setup()\n Appearance.setup()\n}\n"
	other := "class Other {\n func start() { setup() }\n}"
	files := []*FileDiff{{Path: "Settings.swift", Lang: "swift", Content: &source}, {Path: "Start.swift", Lang: "swift", Content: &calls}, {Path: "Other.swift", Lang: "swift", Content: &other}}
	got := findImpact(&Source{HeadMode: "worktree"}, files, []locatedFinding{{Finding: analysis.Finding{Line: 4}}}, nil)[0]
	if got.Symbol != "Settings.setup" || len(got.Calls) != 1 || got.Calls[0].Code != "AppSettings.setup()" {
		t.Fatalf("%+v", got)
	}
}

func TestHistoryThroughBase(t *testing.T) {
	root := sourceFixture(t)
	for i := range 10 {
		value := fmt.Sprint(i)
		for _, path := range []string{"common", "Fee.swift", "other", "Skip.swift", "Fee Tests.swift"} {
			if path == "common" || (i < 5 && path != "other") || (i >= 5 && path == "other") {
				sourceWrite(t, root, path, value)
			}
		}
		sourceGit(t, root, "add", "-A")
		sourceGit(t, root, "commit", "-qm", "Edit "+value)
	}
	base := sourceGit(t, root, "rev-parse", "HEAD")
	sourceWrite(t, root, "Fee.swift", "later")
	sourceGit(t, root, "commit", "-qam", "After the base")
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	w := loadHistoryWindow(&Source{Repo: repo, Base: base}, []*FileDiff{{Path: "Fee.swift"}, {Path: "Skip.swift"}}, nil)
	if w == nil {
		t.Fatal("missing history")
	}
	got := w.forPath("Fee.swift")
	if got.Eligible != 5 || len(got.Recent) != 3 || got.Recent[0].Subject != "Edit 4" || len(got.Companions) != 1 || got.Companions[0] != (companion{"Fee Tests.swift", 5}) {
		t.Fatal(got)
	}
}

func TestContextMemberEvidenceIsLocal(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	const body = "package sample\nfunc Display(account *Account) string {\n"
	const access = "return account.DisplayName\n}\n"
	sourceWrite(t, root, "view.go", body+"if account == nil { return \"\" }\n"+access)
	sourceGit(t, root, "add", "view.go")
	sourceGit(t, root, "commit", "-qm", "Before")
	sourceWrite(t, root, "view.go", body+access)
	a := sourceArgs(root)
	a.Worktree = true
	src, byPath := sourceLoad(t, a)
	files := []*FileDiff{byPath["view.go"]}
	ScoreHeuristics(files)
	for _, local := range []bool{false, true} {
		result := analyzeFiles(src, files, "", "test", nil, local)
		data, err := json.Marshal(result)
		if err != nil || len(result.Findings) != 1 || strings.Contains(string(data), "DisplayName") != local {
			t.Errorf("local=%t: wrong context in report, findings=%d", local, len(result.Findings))
		}
	}
}

func TestFlowCapturedAndLocal(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	const prefix = "package sample\ntype Account struct { Name string }\nfunc Display(a *Account) string {\n"
	const suffix = "return a.Name\n}\nfunc Entry() string { return Display(nil) }\n"
	sourceWrite(t, root, "sample.go", prefix+"if a == nil { return \"guest\" }\n"+suffix)
	sourceGit(t, root, "add", "sample.go")
	sourceGit(t, root, "commit", "-qm", "Before")
	sourceWrite(t, root, "sample.go", prefix+suffix)
	a := sourceArgs(root)
	a.Worktree = true
	src, byPath := sourceLoad(t, a)
	files := []*FileDiff{byPath["sample.go"]}
	ScoreHeuristics(files)
	sourceWrite(t, root, "sample.go", prefix+strings.Replace(suffix, "Display(nil)", "Display(new(Account))", 1))
	for _, origin := range []string{"", "https://review.example.ts.net"} {
		s := testServer(t, origin)
		h := s.Hub
		h.Jev = NewJevChat(src, files, a)
		h.Build = "flow"
		auth := map[string]string{"X-Lens-Token": h.PageToken}
		const url = "/api/analysis/context?build=flow&part=flow&finding=0"
		overview := serverRequest(t, s, "GET", "/api/analysis?build=flow", "", auth)
		if strings.Contains(overview.Body.String(), "nullFlow") != (origin == "") {
			t.Fatal("unexpected availability")
		}
		if _, ok := s.analysis.flowPrograms.Load("go"); ok {
			t.Fatal("eager analysis")
		}
		if res := serverRequest(t, s, "GET", url, "", nil); res.Code != 403 {
			t.Fatal("token required")
		}
		res := serverRequest(t, s, "GET", url, "", auth)
		if origin != "" {
			if res.Code != 403 {
				t.Fatal("shared flow")
			}
			continue
		}
		var trace analysis.FlowResult
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &trace) != nil || !trace.ChangedOnly || len(trace.Paths) != 1 || trace.Paths[0].Hypothetical {
			t.Fatal(res.Code, trace)
		}
		again := serverRequest(t, s, "GET", url, "", auth)
		if res.Body.String() != again.Body.String() {
			t.Fatal("inconsistent result")
		}
	}
}

func TestContextSnapshotAndPermissions(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	sourceWrite(t, root, "price.go", "package fee\nfunc Fee(n int) bool { return n >= 9 }\n")
	sourceWrite(t, root, "cart.go", "package fee\nfunc Cart() bool { return Fee(9) }\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Before")
	sourceWrite(t, root, "price.go", "package fee\nfunc Fee(n int) bool { return n > 9 }\n")
	sourceWrite(t, root, "cart.go", "package fee\nfunc Cart() bool { return Fee(19) }\n")
	a := sourceArgs(root)
	a.Worktree = true
	src, byPath := sourceLoad(t, a)
	files := []*FileDiff{byPath["price.go"], byPath["cart.go"]}
	ScoreHeuristics(files)
	sourceWrite(t, root, "cart.go", "package fee\nfunc Cart() bool { return Fee(999) }\n")
	for _, origin := range []string{"", "https://review.example.ts.net"} {
		s := testServer(t, origin)
		h := s.Hub
		h.Jev = NewJevChat(src, files, a)
		h.Build = "review"
		auth := map[string]string{"X-Lens-Token": h.PageToken}
		path := "/api/analysis/context?build=review&part=impact&finding=0"
		if res := serverRequest(t, s, "GET", path, "", nil); res.Code != 403 {
			t.Fatal(res.Code)
		}
		res := serverRequest(t, s, "GET", path, "", auth)
		if origin != "" {
			if res.Code != 403 {
				t.Fatal("shared page got repository context")
			}
			if run := serverRequest(t, s, "POST", "/api/analysis/run?build=review&finding=0", "{}", auth); run.Code != 403 {
				t.Fatal(run.Code)
			}
			continue
		}
		var result impactResult
		if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &result) != nil || !result.ChangedOnly || len(result.Calls) != 1 || !strings.Contains(result.Calls[0].Code, "Fee(19)") {
			t.Fatal(res.Code, result)
		}
		if res := serverRequest(t, s, "GET", path+"&since="+src.Base, "", auth); res.Code != 409 {
			t.Fatal(res.Code)
		}
	}
}

func TestStructuredExperimentStatus(t *testing.T) {
	ts := threadStore(t)
	ts.source.Head = "after"
	file := filepath.Join(t.TempDir(), "results.json")
	parse := func(data string) []Case {
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return readCases(file)
	}
	for _, tc := range []struct{ a, b, want string }{
		{`[{"input":0,"output":0}]`, `[{"input":0,"output":5}]`, "changed"},
		{`[{"input":0,"output":5}]`, `[{"input":0,"output":"5"}]`, "changed"},
		{`[{"input":0,"output":null}]`, `[{"input":0,"output":""}]`, "changed"},
		{`[{"input":0,"output":9007199254740992}]`, `[{"input":0,"output":9007199254740993}]`, "changed"},
		{`[{"input":1,"output":2},{"input":2,"output":3}]`, `[{"input":2,"output":3},{"input":1,"output":2}]`, "passes"},
		{`[{"input":1,"error":"failed"}]`, `[{"input":2,"output":3}]`, "incomplete"},
		{`[{"input":1,"output":2}]`, `[{"input":1}]`, "incomplete"},
		{`[{"input":1,"output":2}]`, `[]`, "incomplete"},
		{`[{"input":1,"output":2},{"input":1,"output":2}]`, `[{"input":1,"output":2},{"input":1,"output":2}]`, "incomplete"},
	} {
		got := ts.check(&Experiment{Runs: []*Run{{At: "head", Commit: "before", State: "passed", Cases: parse(tc.a)}, {At: "head", Commit: "after", State: "passed", Cases: parse(tc.b)}}})
		if got != tc.want {
			t.Errorf("%s to %s got %s want %s", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestProbeRerunRevalidatesSource(t *testing.T) {
	root := sourceFixture(t)
	path := "Limit.swift"
	sourceWrite(t, root, path, "func fee(_ n: Int) -> Int { return n > 1 ? 0 : 5 }\nprint(101)\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "New file shape")
	src, _ := sourceLoad(t, sourceArgs(root))
	if !probeAvailable(src) {
		t.Skip("requires local Swift and macOS sandbox")
	}
	run := NewRunner(src).Execute(context.Background(), RunSpec{Probe: &integerProbe{path, "fee", []int64{1}}}, "head", nil)
	if run.State != "error" || !strings.Contains(run.Error, "changed shape") || run.Stdout != "" {
		t.Fatal(run.State, run.Error)
	}
}
