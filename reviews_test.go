package main

import (
	"encoding/json"
	"fmt"
	"net"
	"reflect"
	"slices"
	"strconv"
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
	if _, _, err := first.Hub.SetPageState(map[string]any{"notes": map[string]any{"app/Repo.kt": map[string]any{"n2": map[string]any{"text": "Why?"}}}}, ""); err != nil {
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

func TestMergedKeepsWhatBothWrote(t *testing.T) {
	for name, c := range map[string][4]string{
		"both added":           {`{"a":1}`, `{"a":1,"b":2}`, `{"a":1,"c":3}`, `{"a":1,"b":2,"c":3}`},
		"nothing before":       {``, `{"notes":{"a":"x"}}`, `{"notes":{"b":"y"}}`, `{"notes":{"a":"x","b":"y"}}`},
		"one took away":        {`{"a":1,"b":2}`, `{"b":2}`, `{"a":1,"b":2,"c":3}`, `{"b":2,"c":3}`},
		"the other took away":  {`{"a":1,"b":2}`, `{"a":1,"b":2,"c":3}`, `{"b":2}`, `{"b":2,"c":3}`},
		"the same thing":       {`{"a":"x"}`, `{"a":"mine"}`, `{"a":"theirs"}`, `{"a":"mine"}`},
		"a counter":            {`{"next":4}`, `{"next":5}`, `{"next":9}`, `{"next":9}`},
		"a list by id":         {`[{"id":"t1"},{"id":"t2"}]`, `[{"id":"t1","draft":"x"},{"id":"t2"},{"id":"t3"}]`, `[{"id":"t2","line":4},{"id":"t1"},{"id":"t3-8000"}]`, `[{"draft":"x","id":"t1"},{"id":"t2","line":4},{"id":"t3"},{"id":"t3-8000"}]`},
		"a list, one took out": {`[{"id":1},{"id":2}]`, `[{"id":2}]`, `[{"id":1},{"id":2},{"id":3}]`, `[{"id":2},{"id":3}]`},
		"a list of names":      {`["a","b"]`, `["b","c"]`, `["a","b","d"]`, `["b","c","d"]`},
		"a file's last note":   {`{"a.kt":{"n1":{"text":"x"}}}`, `{}`, `{"a.kt":{"n1":{"text":"x"},"n2":{"text":"y"}}}`, `{"a.kt":{"n2":{"text":"y"}}}`},
		"and the other's":      {`{"a.kt":{"n1":{"text":"x"}}}`, `{"a.kt":{"n1":{"text":"x"},"n2":{"text":"y"}}}`, `{}`, `{"a.kt":{"n2":{"text":"y"}}}`},
		"a note, changed":      {`{"a.kt":{"n1":{"text":"x"}}}`, `{}`, `{"a.kt":{"n1":{"text":"x","from":1}}}`, `{}`},
	} {
		var v [4]any
		for i, raw := range c {
			if raw != "" && json.Unmarshal([]byte(raw), &v[i]) != nil {
				t.Fatal(name, raw)
			}
		}
		if got := merged(v[0], v[1], v[2]); !reflect.DeepEqual(got, v[3]) {
			t.Errorf("%s: %v, not %s", name, got, c[3])
		}
	}
}

// A change can be served twice at once, such as a second time with --port for a trial. What was written at either
// server is there the next time, and each has a chat of its own.
func TestTwoServersKeepEachOthersWords(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("TYPESAFE_API_KEY", "")
	id := ReviewID(reviewBuilt(t).Source)
	serve := func(port *int) *LensServer {
		t.Helper()
		b := reviewBuilt(t)
		b.Args.Port = port
		s, err := MakeServer(b)
		if err != nil {
			t.Fatal(err)
		}
		if s.session, err = WriteSession(s.Hub, b.Source); err != nil {
			t.Fatal(err)
		}
		go func() { _ = s.Run() }()
		t.Cleanup(s.Close)
		return s
	}
	draft := func(s *LensServer, line int, text string) string {
		t.Helper()
		thread, _, _, err := s.Hub.Threads.SetDraft("", Anchor{Path: "app/Repo.kt", Line: line}, text, "you", false)
		if err != nil {
			t.Fatal(err)
		}
		return thread.ID
	}
	note := func(s *LensServer, path string) {
		t.Helper()
		if _, _, err := s.Hub.SetPageState(map[string]any{"notes": map[string]any{path: map[string]any{"n1": map[string]any{"text": "Why?"}}}, "later": []string{path}}, ""); err != nil {
			t.Fatal(err)
		}
	}
	first := serve(nil)
	draft(first, 1, "Taken back later")
	second := serve(intPtr(0))
	if live := LiveReview(id); asInt(live["port"]) != first.Hub.Port {
		t.Fatalf("the change's address is the first server's, %d: %v", first.Hub.Port, live)
	}
	if a, b := draft(second, 2, "At the second"), draft(first, 3, "At the first"); a == b {
		t.Fatalf("two threads are called %s", a)
	}
	note(first, "app/Repo.kt")
	note(second, "README.md")
	draft(first, 1, "")
	first.Hub.Post("you", "To the agent", nil)
	second.Hub.Post("you", "To a friend", nil)
	first.Close()
	second.Close()

	next := serve(nil)
	drafts := []string{}
	for _, thread := range next.Hub.Threads.threads {
		drafts = append(drafts, thread.Draft.Body)
	}
	slices.Sort(drafts)
	if !slices.Equal(drafts, []string{"At the first", "At the second"}) {
		t.Fatalf("the drafts of both servers: %v", drafts)
	}
	if state := next.Hub.pageState; len(asMap(state["notes"])) != 2 || len(asSlice(state["later"])) != 2 {
		t.Fatalf("the notes of both servers: %v", state)
	}
	if history := next.Hub.History(10); len(history) != 1 || history[0]["text"] != "To the agent" {
		t.Fatalf("the change has the first server's chat: %v", history)
	}
}

// Two servers of a pull request can both have a draft in the same GitHub thread.
func TestCopiesOfAGitHubThreadAreJoined(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	src := &Source{Label: "PR #7", Key: "pr:7", HeadMode: "patch"}
	copyOf := func(id, body string, at float64) *Thread {
		return &Thread{ID: id, Path: "app/Repo.kt", Line: 1, GitHub: &GHThread{ID: "T1"}, Draft: &Draft{Body: body},
			Entries: []*Entry{{ID: "e" + id, Kind: "ask", Body: body, At: at}, {ID: "c" + id, Kind: "comment", GitHub: &GHComment{ID: "C1"}, At: 1}}}
	}
	if err := saveReviewFile(ReviewID(src), "threads.json", storedThreads{Next: 9, Threads: []*Thread{copyOf("t3", "One", 3), copyOf("t4-8000", "Two", 2)}}); err != nil {
		t.Fatal(err)
	}
	ts := NewThreadStore(src, threadFiles())
	if len(ts.threads) != 1 || ts.threads[0].Draft.Body != "One\n\nTwo" {
		t.Fatalf("%d threads", len(ts.threads))
	}
	said := []string{}
	for _, e := range ts.threads[0].Entries {
		said = append(said, e.ID)
	}
	if strings.Join(said, " ") != "ct3 et4-8000 et3" {
		t.Fatalf("what was said in both, in order: %v", said)
	}
}

// The same review can be open in two browsers, such as in the extension's frame and in a tab. Each sends all of its
// notes and viewed files, as changes to the version that it had last.
func TestBrowsersKeepEachOthersNotes(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	h := testHub(t)
	h.Restore("change")
	send := func(since, state string) (string, map[string]any) {
		t.Helper()
		var v map[string]any
		if err := json.Unmarshal([]byte(state), &v); err != nil {
			t.Fatal(err)
		}
		version, more, err := h.SetPageState(v, since)
		if err != nil {
			t.Fatal(err)
		}
		return version, more
	}
	want := func(h *Hub, state string) {
		t.Helper()
		var v map[string]any
		if err := json.Unmarshal([]byte(state), &v); err != nil {
			t.Fatal(err)
		}
		if got := h.pageState; got["version"] != pageVersion(v)["version"] {
			t.Fatalf("%v, not %s", got, state)
		}
	}
	both, more := send("", `{"notes":{"a.kt":{"n1":{"text":"Why?"}}},"viewed":{"a.kt":"h1"},"later":["b.kt"]}`)
	if more != nil {
		t.Fatalf("nothing else was there: %v", more)
	}
	if _, more = send(both, `{"notes":{"a.kt":{"n1":{"text":"Why?"}},"b.kt":{"n4":{"text":"From the tab"}}},"viewed":{"a.kt":"h1"},"later":["b.kt"]}`); more != nil {
		t.Fatalf("nothing changed since: %v", more)
	}
	// The other browser never heard of that. It takes away its note, and views another file.
	framed, more := send(both, `{"notes":{},"viewed":{"a.kt":"h1","c.kt":"h3"},"later":[]}`)
	want(h, `{"notes":{"b.kt":{"n4":{"text":"From the tab"}}},"viewed":{"a.kt":"h1","c.kt":"h3"},"later":[]}`)
	if asMap(more["notes"])["b.kt"] == nil || more["version"] == framed {
		t.Fatalf("it hears what it lacks: %v", more)
	}
	// What it took back stays away, also what it added itself.
	framed, _ = send(framed, `{"notes":{"z.kt":{"n9":{"text":"Wait"}}},"viewed":{"a.kt":"h1","c.kt":"h3"},"later":[]}`)
	send(framed, `{"notes":{},"viewed":{"a.kt":"h1"},"later":[]}`)
	want(h, `{"notes":{"b.kt":{"n4":{"text":"From the tab"}}},"viewed":{"a.kt":"h1"},"later":[]}`)

	// The change's next server knows only the last. A page whose changes are to an older version loses nothing there.
	next := testHub(t)
	next.Restore("change")
	h = next
	send(both, `{"notes":{"y.kt":{"n1":{"text":"Written while it was away"}}},"viewed":{},"later":[]}`)
	want(next, `{"notes":{"b.kt":{"n4":{"text":"From the tab"}},"y.kt":{"n1":{"text":"Written while it was away"}}},"viewed":{"a.kt":"h1"},"later":[]}`)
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
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"version"`) {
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
	// The page is told which it is, and offers a button or says how.
	updates := func() any {
		q, hello := s.Hub.Subscribe()
		s.Hub.Unsubscribe(q)
		return hello["updates"]
	}
	if updates() != false {
		t.Fatal("the page offers what its server can't do")
	}
	called := false
	s.Hub.mu.Lock()
	s.Hub.onUpdate = func() error { called = true; return nil }
	s.Hub.mu.Unlock()
	if updates() != true {
		t.Fatal("the page isn't told that it can update itself")
	}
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
	// It writes what it read, so the test ends after it does.
	ended := make(chan struct{})
	go func() { h.WatchGitHub(20*time.Millisecond, "abc"); close(ended) }()
	defer func() { h.Close(); <-ended }()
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

// The reader presses "Read GitHub again" when they were told of a push. The page says at once that it lacks the commits,
// and says so once.
func TestReadingGitHubAgainOffersNewerCommits(t *testing.T) {
	calls := 0
	fakeGitHub(t, &calls, "")
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	h, err := NewHub(nil, 1, "A change", "")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	at := func(head string) *ThreadStore {
		return NewThreadStore(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "commit", Head: head, PR: map[string]any{"number": 7.0}, Github: []string{"acme", "app"}}, threadFiles())
	}
	q, _ := h.Subscribe()
	defer h.Unsubscribe(q)
	news := func() (heads []string) {
		t.Helper()
		if err := h.RefreshGitHub(); err != nil {
			t.Fatal(err)
		}
		for {
			select {
			case raw := <-q:
				if ev := parsed(t, string(raw)); ev["type"] == "newHead" {
					heads = append(heads, asString(ev["head"]))
				}
			default:
				return heads
			}
		}
	}
	h.Threads = at("abc")
	if heads := news(); len(heads) != 0 {
		t.Fatalf("the page has the newest commits: %v", heads)
	}
	h.Threads = at("before")
	if heads := news(); !slices.Equal(heads, []string{"abc"}) {
		t.Fatalf("there are newer commits: %v", heads)
	}
	if heads := news(); len(heads) != 0 {
		t.Fatalf("they were offered already: %v", heads)
	}
}

// Nobody reads GitHub while no page is open. One that opens after that hears the news at once, and not only when it's
// time to read again.
func TestAPageThatOpensAfterAPauseHearsTheNews(t *testing.T) {
	calls := 0
	fakeGitHub(t, &calls, "")
	conversation := GitHubGraphQL
	GitHubGraphQL = func(cwd, query string, vars map[string]any) (map[string]any, error) {
		if strings.Contains(query, "updatedAt") {
			return map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"headRefOid": "def", "updatedAt": "t"}}}, nil
		}
		return conversation(cwd, query, vars)
	}
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	h, err := NewHub(nil, 1, "A change", "")
	if err != nil {
		t.Fatal(err)
	}
	h.Threads = NewThreadStore(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "commit", Head: "abc", PR: map[string]any{"number": 7.0}, Github: []string{"acme", "app"}}, threadFiles())
	fresh, ended := GitHubFresh, make(chan struct{})
	GitHubFresh = 0
	go func() { h.WatchGitHub(time.Hour, "abc"); close(ended) }()
	defer func() { h.Close(); <-ended; GitHubFresh = fresh }()
	q, _ := h.Subscribe()
	defer h.Unsubscribe(q)
	for deadline := time.After(5 * time.Second); ; {
		select {
		case raw := <-q:
			if strings.Contains(string(raw), `"newHead"`) {
				return
			}
		case <-deadline:
			t.Fatal("the page doesn't hear of the new commits")
		}
	}
}

// The page says that messages wait until an agent checks the chat, so they outlive the server they were written to.
func TestQueuedMessagesWaitForTheNextServer(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("TYPESAFE_API_KEY", "")
	b := reviewBuilt(t)
	first, err := MakeServer(b)
	if err != nil {
		t.Fatal(err)
	}
	if first.session, err = WriteSession(first.Hub, b.Source); err != nil {
		t.Fatal(err)
	}
	go func() { _ = first.Run() }()
	defer first.Close()
	_, _ = first.Hub.Chat("Taken", "agent", nil)
	first.Hub.Ack(asInt(first.Hub.Take(t.Context(), 0)[0]["id"]))
	_, _ = first.Hub.Chat("Is this safe?", "agent", nil)

	second, err := MakeServer(b)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	got := second.Hub.Take(t.Context(), 0)
	if len(got) != 1 || got[0]["text"] != "Is this safe?" {
		t.Fatalf("the question didn't come along: %v", got)
	}
	second.Hub.Ack(asInt(got[0]["id"]))
	second.Close()
	third, err := MakeServer(b)
	if err != nil {
		t.Fatal(err)
	}
	defer third.Close()
	if again := third.Hub.Queued(); len(again) != 0 {
		t.Fatalf("an acknowledged message came back: %v", again)
	}
}

func TestLongRangeMovesWithItsCode(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	content := ""
	for i := 1; i <= 400; i++ {
		content += fmt.Sprintf("line %d\n", i)
	}
	store := func(head, content string) *ThreadStore {
		return NewThreadStore(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "commit", Head: head}, []*FileDiff{{Path: "big.txt", Status: "M", Content: &content}})
	}
	th, _, _, err := store("head1", content).SetDraft("", Anchor{Path: "big.txt", Start: 10, Line: 350}, "All of this", "you", false)
	if err != nil {
		t.Fatal(err)
	}
	// The thread keeps the end of so long a range, and moves by as much as that moved.
	if got, _ := store("head2", "one more\n"+content).Get(th.ID); got.Start != 11 || got.Line != 351 || got.Moved {
		t.Fatalf("one line further down is %d-%d, moved %v", got.Start, got.Line, got.Moved)
	}
}

func TestQuestionAtChangedLinesStartsAThread(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	store := func(head, content string) *ThreadStore {
		return NewThreadStore(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "commit", Head: head}, []*FileDiff{{Path: "a.txt", Status: "M", Content: &content}})
	}
	old, _, err := store("head1", "one\ntwo\nthree\n").Ask("", Anchor{Path: "a.txt", Line: 2}, "", "Why two?", "ask")
	if err != nil {
		t.Fatal(err)
	}
	later := store("head2", "one\nsomething else\nthree\n")
	if got, _ := later.Get(old.ID); !got.Moved {
		t.Fatal("the thread's line is gone")
	}
	th, ask, err := later.Ask("", Anchor{Path: "a.txt", Line: 2}, "", "And this?", "ask")
	if err != nil {
		t.Fatal(err)
	}
	if text := later.AskText(th.ID, ask.ID); th.ID == old.ID || !strings.Contains(text, "something else") {
		t.Fatalf("the agent is asked about lines that are gone:\n%s", text)
	}
}

func TestThreadOnUncommittedLinesMovesWithThem(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	store := func(content string) *ThreadStore {
		return NewThreadStore(&Source{Label: "uncommitted", Key: "worktree", HeadMode: "worktree"}, []*FileDiff{{Path: "a.txt", Status: "M", Content: &content}})
	}
	th, _, _, err := store("one\ntwo\nthree\n").SetDraft("", Anchor{Path: "a.txt", Line: 2}, "Why two?", "you", false)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := store("one\ntwo\nthree\nfour\n").Get(th.ID); got.Line != 2 || got.Moved {
		t.Fatalf("a line that stayed is at %d, moved %v", got.Line, got.Moved)
	}
	if got, _ := store("zero\none\ntwo\nthree\n").Get(th.ID); got.Line != 3 || got.Moved {
		t.Fatalf("one line further down is %d, moved %v", got.Line, got.Moved)
	}
	if got, _ := store("one\nthree\n").Get(th.ID); !got.Moved {
		t.Fatal("the thread's line is gone")
	}
}

func TestServerThatHandsOverLeavesTheNextOneItsSession(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("TYPESAFE_API_KEY", "")
	b := reviewBuilt(t)
	serve := func() *LensServer {
		t.Helper()
		s, err := MakeServer(b)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.saveSession(b.Source); err != nil {
			t.Fatal(err)
		}
		go func() { _ = s.Run() }()
		t.Cleanup(s.Close)
		return s
	}
	first := serve()
	// A request that is still on its way keeps the first server for a while after its port is free.
	slow, err := net.Dial("tcp4", first.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Close()
	fmt.Fprintf(slow, "POST /api/chat HTTP/1.1\r\nHost: %s\r\nX-Lens-Token: %s\r\nContent-Length: 100\r\n\r\n{", first.Listener.Addr(), first.Hub.PageToken)
	time.Sleep(100 * time.Millisecond)
	second := serve()
	if second.Hub.Port != first.Hub.Port {
		t.Fatalf("the second server is at %d, not %d", second.Hub.Port, first.Hub.Port)
	}
	slow.Close()
	first.Close() // waits until it has closed
	session, err := FindSession(strconv.Itoa(second.Hub.Port))
	if err != nil || session["token"] != second.Hub.AgentToken {
		t.Fatalf("no agent finds the page that is served: %v", err)
	}
}
