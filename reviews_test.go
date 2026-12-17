package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func reviewBuilt(t *testing.T) *Built {
	t.Helper()
	args, _ := ParseArgs([]string{})
	src := &Source{Label: "PR #7", Key: "pr:7", HeadMode: "patch"}
	return &Built{Source: src, Files: threadFiles(), Args: args, Data: map[string]any{"meta": map[string]any{"title": "A change", "head": "abc"}, "files": []any{map[string]any{"hash": "h1"}}, "types": map[string]any{}}}
}

func TestStagedPRIdentityMatchesResolvedReview(t *testing.T) {
	root := sourceFixture(t)
	a := &Args{Repo: root, Sources: []string{"mobile-app#0554"}}
	source, load := stagedPRIdentity(a)
	if load == nil || source.Key != "pr:554" || source.Repo == nil {
		t.Fatalf("early PR identity: %+v, found: %v", source, load != nil)
	}
	a.Sources, a.PR = nil, "0554"
	other, load := stagedPRIdentity(a)
	if load == nil || ReviewID(source) != ReviewID(other) {
		t.Fatal("PR references should share one review address")
	}
	a.PR = ""
	a.Sources = []string{"main...feature"}
	if _, load := stagedPRIdentity(a); load != nil {
		t.Fatal("a range cannot use a PR address")
	}
}

func TestReconnectOnlyForTabsOnTheSamePort(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	first := testHub(t)
	first.Restore("change")
	q, _ := first.Subscribe()
	first.Unsubscribe(q)
	first.Close()

	second := testHub(t)
	second.Restore("change")
	if second.reconnect || !second.needsBrowser(0) {
		t.Fatal("the last tab closed before the handover")
	}
	second.Subscribe()
	second.Close()

	other := testHub(t)
	other.Port++
	other.Restore("change")
	if other.reconnect {
		t.Fatal("a tab at another port cannot reconnect here")
	}
	third := testHub(t)
	third.Restore("change")
	if !third.reconnect {
		t.Fatal("expected a tab to reconnect at the previous port")
	}
	third.Close()
	if third.needsBrowser(0) {
		t.Fatal("a superseded server must not open a tab")
	}
	last := testHub(t)
	last.Restore("change")
	if last.reconnect {
		t.Fatal("a reconnect hint must only be used once")
	}
}

func TestReviewKeepsItsAddressAndHandsOver(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("TYPESAFE_API_KEY", "")
	b := reviewBuilt(t)
	first, err := MakeServer(b)
	if err != nil {
		t.Fatal(err)
	}
	if first.Seen {
		t.Fatal("a change served for the first time has no tab to wait for")
	}
	if first.session, err = WriteSession(first.Hub, b.Source); err != nil {
		t.Fatal(err)
	}
	go func() { _ = first.Run() }()
	defer first.Close()
	first.Hub.Post("you", "Keep this", map[string]any{"to": "agent"})
	if _, err := first.Hub.SetPageState(map[string]any{"notes": map[string]any{"app/Repo.kt": map[string]any{"n2": map[string]any{"text": "Why?"}}}}); err != nil {
		t.Fatal(err)
	}

	// The change again: the next server asks the first to stop, and takes its port, token and chat.
	second, err := MakeServer(b)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if second.Hub.Port != first.Hub.Port || second.Hub.PageToken != first.Hub.PageToken || !second.Seen {
		t.Fatalf("port %d/%d, token kept %v, seen %v", second.Hub.Port, first.Hub.Port, second.Hub.PageToken == first.Hub.PageToken, second.Seen)
	}
	select {
	case <-first.Hub.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the first server didn't stop")
	}
	history := second.Hub.History(10)
	if len(history) == 0 || asString(history[len(history)-1]["text"]) != "Keep this" {
		t.Fatalf("the chat comes back: %v", history)
	}
	q, hello := second.Hub.Subscribe()
	defer second.Hub.Unsubscribe(q)
	notes := asMap(asMap(hello["state"])["notes"])
	if asString(asMap(asMap(notes["app/Repo.kt"])["n2"])["text"]) != "Why?" {
		t.Fatalf("the notes come back: %v", hello["state"])
	}
	if hello["build"] != second.Hub.Build || second.Hub.Build == "" {
		t.Fatalf("hello names the page's version: %v", hello["build"])
	}
	// A new message goes on from the last number, so the page's remembered sets keep their meaning.
	next := second.Hub.Post("you", "And this", nil)
	if asInt(next["id"]) <= asInt(history[len(history)-1]["id"]) {
		t.Fatalf("numbering restarted: %v", next["id"])
	}
	if !strings.Contains(second.Hub.PageHTML(), second.Hub.Build) {
		t.Fatal("the page carries its version, to compare with what a reconnected tab has")
	}
}

func TestPageStateEndpoint(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("TYPESAFE_API_KEY", "")
	b := reviewBuilt(t)
	b.Args.Port = intPtr(0)
	s, err := MakeServer(b)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Run() }()
	defer s.Close()
	w := serverRequest(t, s, "POST", "/api/state", `{"notes":{"a.kt":{"n1":{"text":"x"}}},"viewed":{"a.kt":"h1"}}`, map[string]string{"X-Lens-Token": s.Hub.PageToken})
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"at"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	// A beacon sends the token in the address.
	w = serverRequest(t, s, "POST", "/api/state?t="+s.Hub.PageToken, `{"notes":{},"viewed":{"a.kt":"h2"}}`, nil)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var kept map[string]any
	if !loadReviewFile(ReviewID(b.Source), "page.json", &kept) || asString(asMap(kept["viewed"])["a.kt"]) != "h2" {
		t.Fatalf("kept with the change: %v", kept)
	}
	if w := serverRequest(t, s, "POST", "/api/state?t=wrong", `{}`, nil); w.Code != 403 {
		t.Fatal(w.Code)
	}
	if w := serverRequest(t, s, "POST", "/api/update", `{}`, map[string]string{"X-Lens-Token": s.Hub.PageToken}); w.Code != 409 {
		t.Fatalf("a page served from a terminal can't update itself: %d", w.Code)
	}
	called := false
	s.Hub.mu.Lock()
	s.Hub.onUpdate = func() error { called = true; return nil }
	s.Hub.mu.Unlock()
	if w := serverRequest(t, s, "POST", "/api/update", `{}`, map[string]string{"X-Lens-Token": s.Hub.PageToken}); w.Code != 200 || !called {
		t.Fatal(w.Code, called)
	}
}

func TestThreadsMoveWithTheirCode(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	content := "class Repo {\n    fun load(id: String) = cache[id]\n    val title = \"Saved items\"\n}\n"
	f := threadFiles()[0]
	f.Content = &content
	src := &Source{Label: "PR #7", Key: "pr:7", HeadMode: "commit", Head: "head1"}
	ts := NewThreadStore(src, []*FileDiff{f})
	moving, _, _, _ := ts.SetDraft("", Anchor{Path: "app/Repo.kt", Line: 3}, "Translate this", "you", false)
	gone, _, _, _ := ts.SetDraft("", Anchor{Path: "app/Repo.kt", Line: 2}, "Null?", "you", false)

	// A later commit adds two lines above, and rewrites load.
	later := "// Repo\n\nclass Repo {\n    fun load(id: String): Item? = cache[id]\n    val title = \"Saved items\"\n}\n"
	g := threadFiles()[0]
	g.Content = &later
	again := NewThreadStore(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "commit", Head: "head2"}, []*FileDiff{g})
	m, _ := again.Get(moving.ID)
	if m.Line != 5 || m.Commit != "head2" || m.Moved || !strings.Contains(m.Code, "val title") {
		t.Fatalf("the thread follows its line: %+v", m)
	}
	g2, _ := again.Get(gone.ID)
	if !g2.Moved || !g2.Status.Outdated || g2.Line != 2 || !strings.Contains(g2.Code, "fun load(id: String) = cache[id]") {
		t.Fatalf("lines that are gone leave the thread marked, with its code: %+v", g2)
	}
	if text, _ := again.Describe(gone.ID); !strings.Contains(text, "which a later commit changed") {
		t.Fatal(text)
	}
}

func TestWatchGitHubAnnouncesNewCommits(t *testing.T) {
	calls := 0
	fakeGitHub(t, &calls, "")
	conversation := GitHubGraphQL
	var mu sync.Mutex
	head := "abc"
	GitHubGraphQL = func(cwd, query string, vars map[string]any) (map[string]any, error) {
		if strings.Contains(query, "updatedAt") {
			mu.Lock()
			now := head
			mu.Unlock()
			return map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"headRefOid": now, "updatedAt": "t-" + now}}}, nil
		}
		return conversation(cwd, query, vars)
	}
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	h, err := NewHub(nil, 1, "A change", "")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.Threads = NewThreadStore(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "commit", Head: "abc", PR: map[string]any{"number": 7.0}, Github: []string{"acme", "app"}}, threadFiles())
	q, _ := h.Subscribe()
	defer h.Unsubscribe(q)
	go h.WatchGitHub(20*time.Millisecond, "abc")
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	head = "def"
	mu.Unlock()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case raw := <-q:
			var ev map[string]any
			_ = json.Unmarshal(raw, &ev)
			if ev["type"] == "newHead" {
				if ev["head"] != "def" {
					t.Fatal(ev)
				}
				_, hello := h.Subscribe()
				if hello["newHead"] != "def" {
					t.Fatalf("a page that opens later hears of it too: %v", hello["newHead"])
				}
				return
			}
		case <-deadline:
			t.Fatal("no newHead event")
		}
	}
}
