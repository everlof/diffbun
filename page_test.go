package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func FuzzScriptJSONEscaping(f *testing.F) {
	for _, seed := range []string{"", "plain < value", "</script>", "<!--", "<!--</script><!--", "<</<!-<!--</", "Åtgärd 🎉 __CSS__ __DATA__", "\\\"</script>\u2028"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		var out bytes.Buffer
		writeScriptJSON(&out, []byte(raw))
		want := strings.ReplaceAll(strings.ReplaceAll(raw, "</", `<\/`), "<!--", `<\u0021--`)
		if out.String() != want {
			t.Fatalf("script escaping changed: got %q; want %q", out.String(), want)
		}
	})
}

func TestPageEscapesEmbeddedData(t *testing.T) {
	data := map[string]any{"meta": map[string]any{"title": "</script><b>Hi</b>"}, "files": []any{map[string]any{"path": "a</script>.html", "x": "<!-- y -->"}}}
	page, e := RenderPage(data)
	if e != nil {
		t.Fatal(e)
	}
	m := regexp.MustCompile(`(?s)<script id="data" type="application/json">(.*?)</script>`).FindSubmatch(page)
	if len(m) != 2 || strings.Contains(string(m[1]), "<!--") {
		t.Fatal("embedded data can break out of script")
	}
	var got map[string]any
	if e = json.Unmarshal(m[1], &got); e != nil {
		t.Fatal(e)
	}
	if canonicalJSON(got) != canonicalJSON(data) {
		t.Fatal("escaping changed data")
	}
	if !strings.Contains(string(page), "<title>&lt;/script&gt;&lt;b&gt;Hi&lt;/b&gt; · review-lens</title>") {
		t.Fatal("title was not escaped")
	}
}
func TestRowsKeepNullSlots(t *testing.T) {
	l := &Line{T: 1, N: 2, Text: "x", A: intPtr(80), Commit: intPtr(0)}
	b, e := compactJSON(l.Row())
	if e != nil {
		t.Fatal(e)
	}
	if string(b) != `[1,0,2,"x",null,80,null,0]` {
		t.Fatalf("unexpected row: %s", b)
	}
	l.WD = [][2]int{}
	b, _ = compactJSON(l.Row())
	if !strings.HasSuffix(string(b), `,[]]`) {
		t.Fatal("empty word range was dropped")
	}
}
func TestSubtitleShortensCommitIDs(t *testing.T) {
	base, head := strings.Repeat("a1", 20), strings.Repeat("b2", 20)
	for _, tc := range []struct{ base, head, want string }{
		{base, head, "a1a1a1a1a1 → b2b2b2b2b2"},
		{"main", "feature/a-long-name-that-says-what-it-does", "main → feature/a-long-name-that-says-what-it-does"},
	} {
		data := BuildPageData(&Source{Title: "A change", BaseLabel: tc.base, HeadLabel: tc.head, HeadMode: "commit"}, nil, &Args{Context: 3}, nil)
		if got := data["meta"].(map[string]any)["subtitle"]; got != tc.want {
			t.Errorf("subtitle is %q, want %q", got, tc.want)
		}
	}
}

func TestCLIValidation(t *testing.T) {
	a, e := ParseArgs([]string{"main...feature", "--ext", "kt,go", "--ext=swift", "-U8", "--threshold", "0", "--port=0", "--no-open"})
	if e != nil {
		t.Fatal(e)
	}
	if a.Context != 8 || a.Threshold == nil || *a.Threshold != 0 || a.Port == nil || *a.Port != 0 || a.Open == nil || *a.Open || len(a.Ext) != 2 || len(a.Sources) != 1 {
		t.Fatal("argument values changed")
	}
	for _, flags := range [][]string{{"--jev", "--ai"}, {"--serve-origin", "http://example.test"}, {"--view", "bad"}, {"--port", "70000"}, {"--top"}, {"--unknown"}, {"--serve=true"}} {
		if _, e := ParseArgs(flags); e == nil {
			t.Fatalf("accepted invalid arguments: %v", flags)
		}
	}
}
func TestCanonicalCacheFormat(t *testing.T) {
	got := canonicalJSON(map[string]any{"z": []any{true, nil, "å<&\u2028"}, "a": 2})
	if got != "{\"a\": 2, \"z\": [true, null, \"å<&\u2028\"]}" {
		t.Fatalf("cache JSON format differs: %q", got)
	}
}
func TestReopenArgsMakeThePageAgainFromAnyFolder(t *testing.T) {
	threshold := 40
	repo := &Repo{Root: "/src/app", Name: "app"}
	pr := &Source{Key: "pr:717", Github: []string{"acme", "app"}, Repo: repo}
	args := &Args{Context: 3, Ext: []string{"kt"}, NoTests: true, Jev: true, JevModel: "jev-1.14.0", View: "split", Threshold: &threshold}
	if got := strings.Join(ReopenArgs(pr, args), " "); got != "acme/app#717 --ext kt --no-tests --jev --view split --threshold 40" {
		t.Fatal(got)
	}
	plain := &Args{Context: 5, AI: true, AIModel: "claude-haiku-5-5", AIEffort: "low"}
	for _, c := range []struct {
		source *Source
		want   string
	}{
		{&Source{Key: "pr:9", Repo: repo}, "--pr 9 --repo /src/app"},
		{&Source{Key: "range:main...feature", Label: "main...feature", Repo: repo, HeadMode: "commit"}, "main...feature --repo /src/app"},
		{&Source{Key: "staged", Label: "staged", Repo: repo, HeadMode: "index"}, "--staged --repo /src/app"},
		{&Source{Key: "worktree", Label: "uncommitted", Repo: repo, HeadMode: "worktree"}, "--worktree --repo /src/app"},
	} {
		if got := strings.Join(ReopenArgs(c.source, plain), " "); got != c.want+" --ai -U 5 --ai-model claude-haiku-5-5" {
			t.Fatal(got)
		}
	}
	if got := ReopenArgs(&Source{Key: "patch:fix.patch", Label: "fix.patch", Repo: repo, HeadMode: "patch"}, plain); got != nil {
		t.Fatal(got)
	}
}
