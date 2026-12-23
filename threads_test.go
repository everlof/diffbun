package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// threadFiles is one file of a change, as the diff gives it, without a repository.
func threadFiles() []*FileDiff {
	f := &FileDiff{Path: "app/Repo.kt", Status: "M", Hunks: []*Hunk{{OS: 1, OL: 3, NS: 1, NL: 4, Lines: []*Line{
		{T: 0, O: 1, N: 1, Text: "class Repo {"},
		{T: 2, O: 2, Text: "    fun load(id: String) = cache[id]"},
		{T: 1, N: 2, Text: "    fun load(id: String): Item? = if (id.isEmpty()) null else cache[id]"},
		{T: 1, N: 3, Text: "    val title = \"Saved items\""},
		{T: 0, O: 3, N: 4, Text: "}"},
	}}}}
	return []*FileDiff{f}
}

func threadStore(t *testing.T) *ThreadStore {
	t.Helper()
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	return NewThreadStore(&Source{Label: "fixture", Key: "range:fixture", HeadMode: "patch"}, threadFiles())
}

func TestThreadAskAndAnswerWithEvidence(t *testing.T) {
	ts := threadStore(t)
	sent := []*Thread{}
	ts.publish = func(t *Thread, deleted bool) { sent = append(sent, t) }
	th, ask, err := ts.Ask("", Anchor{Path: "app/Repo.kt", Side: "new", Line: 3, Start: 2}, "", "What if id is empty?", "ask")
	if err != nil {
		t.Fatal(err)
	}
	if th.Where() != "app/Repo.kt:2-3" || !strings.Contains(th.Code, "> 2      fun load") || !ask.Waiting || th.Status == nil {
		t.Fatalf("thread %q, code %q", th.Where(), th.Code)
	}
	ts.SetAskMsg(th.ID, ask.ID, 7)
	text := ts.AskText(th.ID, ask.ID)
	for _, want := range []string{"`app/Repo.kt:2-3` (thread " + th.ID + ")", "> What if id is empty?", "The lines (new side):", "> 2      fun load", "  4  }", "`reply`", "`run`"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the agent's text lacks %q:\n%s", want, text)
		}
	}
	// The same lines open the same thread.
	again, _, err := ts.Ask("", Anchor{Path: "app/Repo.kt", Line: 2, Start: 3}, "", "And if it's blank?", "ask")
	if err != nil || again.ID != th.ID {
		t.Fatalf("a second ask at the lines opened %v (%v)", again, err)
	}
	_, msgs, err := ts.Reply(th.ID, ask.ID, "It returns null.", []Evidence{
		{Kind: "executed", Text: "load(\"\") returns null", Run: "r99"},
		{Kind: "mocked", Text: "cache is empty"},
		{Kind: "", Text: "the guard comes first"},
		{Kind: "reasoned", Text: "  "},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 1 || msgs[0] != 7 {
		t.Fatalf("answered messages %v", msgs)
	}
	got, _ := ts.Get(th.ID)
	answer := got.Entries[len(got.Entries)-1]
	if answer.Kind != "answer" || answer.About != ask.ID || len(answer.Evidence) != 3 {
		t.Fatalf("answer %+v", answer)
	}
	if ev := answer.Evidence[0]; ev.Kind != "reasoned" || !ev.Unbacked || ev.Run != "" {
		t.Fatalf("an executed claim without a run must count as reasoned: %+v", ev)
	}
	if answer.Evidence[1].Kind != "assumed" || answer.Evidence[2].Kind != "reasoned" {
		t.Fatalf("evidence kinds %+v", answer.Evidence)
	}
	if got.Entries[0].Waiting || !got.Entries[1].Waiting || !got.Status.Asking {
		t.Fatal("only the ask the answer names is settled")
	}
	if len(sent) < 3 {
		t.Fatalf("each change goes to the pages, got %d", len(sent))
	}
}

func TestThreadAskAboutAnEntryAndOldSide(t *testing.T) {
	ts := threadStore(t)
	th, _, err := ts.Ask("", Anchor{Path: "app/Repo.kt", Side: "old", Line: 2}, "", "Was this ever called with an empty id?", "ask")
	if err != nil {
		t.Fatal(err)
	}
	if th.Where() != "app/Repo.kt:2 (old)" || !strings.Contains(th.Code, "fun load(id: String) = cache[id]") {
		t.Fatalf("old side: %q %q", th.Where(), th.Code)
	}
	ts.mu.Lock()
	live := ts.findLocked(th.ID)
	live.Entries = append(live.Entries, &Entry{ID: "e50", Kind: "comment", Author: "alice", Body: "This can't be empty.", At: now()})
	ts.mu.Unlock()
	_, ask, err := ts.Ask(th.ID, Anchor{}, "e50", "Is this comment right?", "ask")
	if err != nil {
		t.Fatal(err)
	}
	if text := ts.AskText(th.ID, ask.ID); !strings.Contains(text, "a comment by @alice (e50)") || !strings.Contains(text, "> This can't be empty.") {
		t.Fatal(text)
	}
	if _, _, err := ts.Ask(th.ID, Anchor{}, "e404", "?", "ask"); err == nil {
		t.Fatal("an ask about a missing entry must fail")
	}
	if _, _, err := ts.Ask("", Anchor{Path: "nope.kt", Line: 1}, "", "?", "ask"); err == nil {
		t.Fatal("a file outside the change must fail")
	}
	// An answer about the comment settles every waiting ask.
	if _, msgs, err := ts.Reply(th.ID, "e50", "Yes.", nil); err != nil || len(msgs) != 0 {
		t.Fatal(msgs, err)
	}
	if got, _ := ts.Get(th.ID); got.Status.Asking {
		t.Fatal("asks still waiting")
	}
}

func TestThreadDraftsAndDeleting(t *testing.T) {
	ts := threadStore(t)
	th, gone, _, err := ts.SetDraft("", Anchor{Path: "app/Repo.kt", Line: 3}, "Move this to strings.xml", "you", false)
	if err != nil || gone {
		t.Fatal(err, gone)
	}
	if got, _ := ts.Get(th.ID); !got.Status.Draft || got.Draft.By != "you" {
		t.Fatalf("draft %+v", got.Draft)
	}
	_, ask, _ := ts.Ask(th.ID, Anchor{}, "", "make it kinder", "write")
	ts.SetAskMsg(th.ID, ask.ID, 12)
	_, _, msgs, err := ts.SetDraft(th.ID, Anchor{}, "Could this come from strings.xml, so it's translated?", "agent", true)
	if err != nil || len(msgs) != 1 || msgs[0] != 12 {
		t.Fatal(msgs, err)
	}
	got, _ := ts.Get(th.ID)
	if got.Status.Asking || !got.Draft.Resolve || got.Draft.By != "agent" {
		t.Fatalf("after the agent drafted: %+v %+v", got.Status, got.Draft)
	}
	if _, gone, err := ts.Delete(th.ID, ask.ID); err != nil || gone {
		t.Fatal(err, gone)
	}
	if _, gone, _, err := ts.SetDraft(th.ID, Anchor{}, "  ", "you", false); err != nil || !gone {
		t.Fatalf("a thread left empty goes: %v %v", gone, err)
	}
	if _, err := ts.Get(th.ID); err == nil {
		t.Fatal("the empty thread stayed")
	}
	if _, _, _, err := ts.SetDraft("", Anchor{Path: "app/Repo.kt", Line: 3}, strings.Repeat("x", maxDraftText+1), "you", false); err == nil {
		t.Fatal("a draft over GitHub's limit must fail")
	}
}

func TestThreadsPersistWithTheChange(t *testing.T) {
	ts := threadStore(t)
	th, _, _ := ts.Ask("", Anchor{Path: "app/Repo.kt", Line: 2}, "", "Why null?", "ask")
	ts.mu.Lock()
	live := ts.findLocked(th.ID)
	live.Entries = append(live.Entries, &Entry{ID: ts.nextIDLocked("e"), Kind: "experiment", Author: "agent", At: now(), Experiment: &Experiment{Command: "true", Attempt: 1, Runs: []*Run{{ID: "r1", At: "base", Attempt: 1, State: "running"}, {ID: "r2", At: "head", Attempt: 1, State: "queued"}}}})
	ts.mu.Unlock()
	ts.changed(live, false)
	info, err := os.Stat(ts.file)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("the threads file: %v %v", info, err)
	}
	again := NewThreadStore(ts.source, threadFiles())
	got, err := again.Get(th.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range got.Entries[1].Experiment.Runs {
		if r.State != "error" || r.Error == "" {
			t.Fatalf("a run the server didn't finish can't stay running: %+v", r)
		}
	}
	if got.Status.Running {
		t.Fatal("nothing runs in a store that was just read")
	}
	next, _, _ := again.Ask("", Anchor{Path: "app/Repo.kt", Line: 3}, "", "?", "ask")
	if next.ID == th.ID {
		t.Fatal("ids must not repeat after a reload")
	}
}

func TestThreadStatusFromGitHubAndExperiments(t *testing.T) {
	ts := threadStore(t)
	ts.author = "bob"
	ts.source.Head = "head2"
	comment := func(who, body string) *Entry { return &Entry{Kind: "comment", Author: who, Body: body} }
	run := func(commit, state string) *Run { return &Run{At: "head", Commit: commit, Attempt: 1, State: state} }
	exp := func(runs ...*Run) *Entry {
		return &Entry{Kind: "experiment", Experiment: &Experiment{Attempt: 1, Runs: runs}}
	}
	for _, tt := range []struct {
		name         string
		th           *Thread
		reply, check string
	}{
		{"waiting for the author", &Thread{GitHub: &GHThread{}, Entries: []*Entry{comment("alice", "Why?")}}, "unanswered", ""},
		{"the author answered", &Thread{GitHub: &GHThread{}, Entries: []*Entry{comment("alice", "Why?"), comment("bob", "Because.")}}, "answered", ""},
		{"the author says it's fixed", &Thread{GitHub: &GHThread{}, Entries: []*Entry{comment("alice", "Crash"), comment("bob", "Fixed in 1a2b")}}, "fixed", ""},
		{"resolved", &Thread{GitHub: &GHThread{Resolved: true}, Entries: []*Entry{comment("alice", "Why?")}}, "", ""},
		{"fails at the head", &Thread{Entries: []*Entry{exp(run("head2", "failed"))}}, "", "fails"},
		{"passes at the head", &Thread{Entries: []*Entry{exp(run("head2", "passed"))}}, "", "passes"},
		{"fix verified", &Thread{Entries: []*Entry{exp(run("head1", "failed"), run("head2", "passed"))}}, "", "fixed"},
		{"still fails", &Thread{Entries: []*Entry{exp(&Run{At: "head", Commit: "head1", Attempt: 1, State: "failed", Stderr: "boom at line 12"}, &Run{At: "head", Commit: "head2", Attempt: 1, State: "failed", Stderr: "boom at line 14"})}}, "", "still-fails"},
		{"the head moved", &Thread{Entries: []*Entry{exp(run("head1", "failed"))}}, "", "rerun"},
		{"claimed fixed, not yet run again", &Thread{GitHub: &GHThread{}, Entries: []*Entry{comment("alice", "Crash"), exp(run("head1", "failed")), comment("bob", "Done")}}, "fixed", "rerun"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := ts.status(tt.th)
			if st.Reply != tt.reply || st.Check != tt.check {
				t.Fatalf("got reply %q, check %q", st.Reply, st.Check)
			}
		})
	}
}

func TestThreadListAndDescribe(t *testing.T) {
	ts := threadStore(t)
	th, _, _ := ts.Ask("", Anchor{Path: "app/Repo.kt", Line: 3}, "", "Is the title translated?", "ask")
	ts.SetDraft("", Anchor{Path: "app/Repo.kt", Line: 2}, "Nice guard.", "you", false)
	if list := ts.List("unanswered"); !strings.Contains(list, th.ID+"  app/Repo.kt:3") || strings.Contains(list, "Nice guard") {
		t.Fatal(list)
	}
	if list := ts.List("drafts"); !strings.Contains(list, "has a draft") || strings.Contains(list, th.ID+" ") {
		t.Fatal(list)
	}
	text, err := ts.Describe(th.ID)
	if err != nil || !strings.Contains(text, "a question waits for the agent") || !strings.Contains(text, "The reader asked, waiting for you") {
		t.Fatal(text, err)
	}
}

func TestServerThreadAPIAndAgentTools(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	args, _ := ParseArgs([]string{"--port", "0"})
	built := &Built{Source: &Source{Label: "fixture", Key: "range:fixture", HeadMode: "patch"}, Files: threadFiles(), Args: args, Data: map[string]any{"meta": map[string]any{"title": "A change"}, "files": []any{}, "types": map[string]any{}}}
	s, err := MakeServer(built)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Run() }()
	t.Cleanup(s.Close)
	h := s.Hub
	page := map[string]string{"X-Lens-Token": h.PageToken}
	agent := map[string]string{"Authorization": "Bearer " + h.AgentToken}
	w := serverRequest(t, s, "POST", "/api/thread", `{"op":"ask","anchor":{"path":"app/Repo.kt","line":3},"text":"What if the title is long?"}`, page)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var reply map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &reply)
	id := asString(reply["thread"])
	msgs := h.Take(context.Background(), 0)
	if len(msgs) != 1 || asString(msgs[0]["thread"]) != id || !strings.Contains(asString(msgs[0]["text"]), "The reader asks at `app/Repo.kt:3`") {
		t.Fatalf("the agent's message: %v", msgs)
	}
	var asked map[string]any
	for _, m := range h.History(10) {
		if asString(m["thread"]) == id {
			asked = m
		}
	}
	if asString(asked["text"]) != "What if the title is long?" || asString(asked["where"]) != "app/Repo.kt:3" || asString(asked["from"]) != "you" {
		t.Fatalf("the chat shows the reader's words: %v", asked)
	}
	for _, bad := range []string{`{"op":"ask","anchor":{"path":"app/Repo.kt","line":3},"text":" "}`, `{"op":"nope"}`, `{"op":"ask","anchor":{"path":"app/Repo.kt","side":"left","line":3},"text":"x"}`} {
		if w := serverRequest(t, s, "POST", "/api/thread", bad, page); w.Code != 400 {
			t.Fatalf("%s: %d", bad, w.Code)
		}
	}
	if w := serverRequest(t, s, "POST", "/api/thread", `{"op":"ask","text":"x"}`, nil); w.Code != 403 {
		t.Fatal("the page's token is needed", w.Code)
	}
	w = serverRequest(t, s, "POST", "/agent/reply", `{"thread":"`+id+`","text":"It wraps.","evidence":[{"kind":"reasoned","text":"the view wraps text"}]}`, agent)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Answered in thread "+id) {
		t.Fatal(w.Code, w.Body.String())
	}
	if last := h.History(1)[0]; asString(last["kind"]) != "thread" || asString(last["from"]) != "agent" {
		t.Fatalf("the chat says the agent answered: %v", last)
	}
	w = serverRequest(t, s, "GET", "/agent/thread?id="+id, "", agent)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "You answered") || !strings.Contains(w.Body.String(), "reasoned: the view wraps text") {
		t.Fatal(w.Code, w.Body.String())
	}
	w = serverRequest(t, s, "POST", "/agent/run", `{"thread":"`+id+`","command":"true"}`, agent)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "patch") {
		t.Fatalf("a patch has no commit to run at: %d %s", w.Code, w.Body.String())
	}
	q, hello := h.Subscribe()
	defer h.Unsubscribe(q)
	if threads, ok := hello["threads"].([]*Thread); !ok || len(threads) != 1 || threads[0].Status == nil {
		t.Fatalf("hello carries the threads: %#v", hello["threads"])
	}
	w = serverRequest(t, s, "POST", "/api/thread", `{"op":"delete","thread":"`+id+`"}`, page)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"deleted":true`) {
		t.Fatal(w.Code, w.Body.String())
	}
	for deleted := false; !deleted; {
		select {
		case event := <-q:
			deleted = strings.Contains(string(event), `"type":"thread"`) && strings.Contains(string(event), `"deleted":true`)
		case <-time.After(15 * time.Second):
			t.Fatal("no event for the deleted thread")
		}
	}
	_ = http.MethodGet
	if _, err := os.Stat(filepath.Join(reviewHome(ReviewID(built.Source)), "threads.json")); err != nil {
		t.Fatal("threads are kept in the change's home:", err)
	}
}

func TestMCPThreadTools(t *testing.T) {
	m, _ := testMCP(t)
	hub := openTestMCP(t, m)
	result, err := m.Handle(context.Background(), "tools/list", nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range asSlice(result["tools"]) {
		names[asString(asMap(tool)["name"])] = true
	}
	for name := range ThreadTools {
		if !names[name] {
			t.Fatalf("tools/list lacks %s", name)
		}
	}
	call := func(name string, args map[string]any) string {
		t.Helper()
		r, err := m.Call(context.Background(), name, args)
		if err != nil {
			t.Fatal(err)
		}
		return toolText(r)
	}
	if text := call("draft", map[string]any{"path": "app/Repo.kt", "line": 3, "body": "Should this be translated?"}); !strings.Contains(text, "Drafted in thread t1 at app/Repo.kt:3") {
		t.Fatal(text)
	}
	if text := call("threads", map[string]any{"state": "drafts"}); !strings.Contains(text, "t1  app/Repo.kt:3") {
		t.Fatal(text)
	}
	if text := call("reply", map[string]any{"thread": "t404", "text": "x"}); !strings.Contains(text, "no thread t404") {
		t.Fatal(text)
	}
	if text := call("run", map[string]any{"thread": "t1", "command": "true"}); !strings.Contains(text, "patch") {
		t.Fatal(text)
	}
	if got, _ := hub.Threads.Get("t1"); got.Draft == nil || got.Draft.By != "agent" {
		t.Fatalf("draft %+v", got.Draft)
	}
}

func TestAgentThreadCommandArguments(t *testing.T) {
	for _, tt := range []struct {
		argv []string
		ok   bool
	}{
		{[]string{"threads", "--state", "open"}, true},
		{[]string{"thread", "t3", "--wait", "30"}, true},
		{[]string{"thread"}, false},
		{[]string{"reply", "t3", "It", "holds.", "--evidence", "[]"}, true},
		{[]string{"draft", "--path", "a.kt", "--line", "4", "Hm"}, true},
		{[]string{"draft"}, false},
		{[]string{"run", "t3", "--file", "h.sh=/tmp/h.sh", "--assume", "no network", "--network", "--", "sh", "h.sh"}, true},
		{[]string{"run", "t3", "--mark"}, false},
		{[]string{"threads", "extra"}, false},
	} {
		a, err := parseAgentArgs(tt.argv)
		if (err == nil) != tt.ok {
			t.Fatalf("%v: %v", tt.argv, err)
		}
		if tt.ok && tt.argv[0] == "run" && (len(a.lists["file"]) != 1 || len(a.lists["assume"]) != 1 || strings.Join(a.pos, " ") != "t3 sh h.sh") {
			t.Fatalf("run arguments: %+v", a)
		}
	}
	if got := shellQuote("it's"); got != `'it'\''s'` {
		t.Fatal(got)
	}
}

// fakeGitHub answers review-lens's GraphQL with a pull request's conversation: a thread waiting for its author, an
// outdated one the author says is fixed, and a review that asks for changes. It has no checks, and counts the calls
// about the rest.
func fakeGitHub(t *testing.T, calls *int, extra string) {
	t.Helper()
	fakePullRequest(t, calls, extra, "Adds a retry.")
}

// fakePullRequest is fakeGitHub with another description.
func fakePullRequest(t *testing.T, calls *int, extra, body string) {
	t.Helper()
	old := GitHubGraphQL
	t.Cleanup(func() { GitHubGraphQL = old })
	GitHubGraphQL = func(cwd, query string, vars map[string]any) (map[string]any, error) {
		if strings.Contains(query, "statusCheckRollup") || strings.Contains(query, "latestOpinionatedReviews") || strings.Contains(query, "mergeStateStatus") {
			return map[string]any{}, nil
		}
		*calls++
		if asString(vars["owner"]) != "acme" || asInt(vars["number"]) != 7 {
			t.Fatalf("asked for %v", vars)
		}
		comment := func(id, who, body, at string) string {
			return `{"id":"` + id + `","databaseId":1,"author":{"login":"` + who + `"},"body":"` + body + `","createdAt":"` + at + `","url":"https://github.com/acme/app/pull/7#` + id + `","outdated":false,"diffHunk":"@@ -1 +1 @@\n-old\n+new","originalCommit":{"oid":"abc"},"pullRequestReview":{"id":"R1","state":"COMMENTED"}}`
		}
		threads := `{"id":"PRRT_1","isResolved":false,"isOutdated":false,"path":"app/Repo.kt","line":3,"startLine":2,"originalLine":3,"originalStartLine":2,"diffSide":"RIGHT","subjectType":"LINE","viewerCanReply":true,"viewerCanResolve":true,"resolvedBy":null,"comments":{"nodes":[` + comment("C1", "alice", "Should this be translated?", "2026-12-01T10:00:00Z") + extra + `]}},` +
			`{"id":"PRRT_2","isResolved":false,"isOutdated":true,"path":"app/Repo.kt","line":null,"startLine":null,"originalLine":2,"originalStartLine":null,"diffSide":"LEFT","subjectType":"LINE","viewerCanReply":true,"viewerCanResolve":true,"resolvedBy":null,"comments":{"nodes":[` + comment("C2", "alice", "This crashes on empty ids", "2026-12-01T10:05:00Z") + `,` + comment("C3", "bob", "Fixed, thanks", "2026-12-02T09:00:00Z") + `]}}`
		raw := `{"viewer":{"login":"carol"},"repository":{"pullRequest":{"id":"PR_7","url":"https://github.com/acme/app/pull/7","body":"` + body + `","createdAt":"2026-12-01T08:00:00Z","author":{"login":"bob"},"headRefOid":"abc","pending":{"nodes":[]},
			"reviewThreads":{"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[` + threads + `]},
			"comments":{"nodes":[{"id":"IC_1","databaseId":2,"author":{"login":"dave"},"body":"Thanks for this!","createdAt":"2026-12-01T09:00:00Z","url":"u"}]},
			"reviews":{"nodes":[{"id":"RV_1","databaseId":3,"author":{"login":"alice"},"body":"","state":"CHANGES_REQUESTED","submittedAt":"2026-12-01T10:06:00Z","url":"u"},{"id":"RV_2","databaseId":4,"author":{"login":"alice"},"body":"","state":"COMMENTED","submittedAt":"2026-12-01T10:07:00Z","url":"u"}]}}}}`
		var data map[string]any
		if err := json.Unmarshal([]byte(raw), &data); err != nil {
			t.Fatal(err)
		}
		return data, nil
	}
}

func TestGitHubConversationMergesIntoThreads(t *testing.T) {
	calls := 0
	fakeGitHub(t, &calls, "")
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	ts := NewThreadStore(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "patch", PR: map[string]any{"number": 7.0, "author": map[string]any{"login": "bob"}}, Github: []string{"acme", "app"}}, threadFiles())
	if !ts.CanFetchGitHub() {
		t.Fatal("a pull request with a slug can be read")
	}
	if err := ts.FetchGitHub(); err != nil {
		t.Fatal(err)
	}
	all := ts.All()
	if len(all) != 3 {
		t.Fatalf("two review threads and the conversation: %d", len(all))
	}
	byGitHub := map[string]*Thread{}
	for _, th := range all {
		byGitHub[th.GitHub.ID] = th
	}
	waiting, fixed, conv := byGitHub["PRRT_1"], byGitHub["PRRT_2"], byGitHub[conversationID]
	if waiting.Line != 3 || waiting.Start != 2 || waiting.Side != "new" || waiting.Status.Reply != "unanswered" {
		t.Fatalf("thread at lines: %+v %+v", waiting, waiting.Status)
	}
	if fixed.Line != 2 || fixed.Side != "old" || !fixed.Status.Outdated || fixed.Status.Reply != "fixed" || fixed.Code == "" {
		t.Fatalf("outdated thread keeps its original line: %+v %+v", fixed, fixed.Status)
	}
	if conv.Path != "" || len(conv.Entries) != 3 || conv.Entries[2].GitHub.Review != "CHANGES_REQUESTED" || conv.Status.Reply != "" {
		t.Fatalf("the conversation: %+v", conv.Entries)
	}
	opens := conv.Entries[0]
	if !opens.describes() || conv.Entries[1].describes() || opens.Author != "bob" || opens.Body != "Adds a retry." || opens.GitHub.URL != "https://github.com/acme/app/pull/7" {
		t.Fatalf("the description opens the conversation: %+v %+v", opens, opens.GitHub)
	}
	// The reader asks about Alice's comment; GitHub is read again with a reply in the thread.
	_, ask, err := ts.Ask(waiting.ID, Anchor{}, waiting.Entries[0].ID, "Is she right?", "ask")
	if err != nil {
		t.Fatal(err)
	}
	if text := ts.AskText(waiting.ID, ask.ID); !strings.Contains(text, "a comment by @alice") {
		t.Fatal(text)
	}
	if text := ts.AskText(fixed.ID, fixed.Entries[0].ID); text == "" {
		// Not an ask: there's nothing to send.
	}
	fakeGitHub(t, &calls, `,`+`{"id":"C9","databaseId":9,"author":{"login":"bob"},"body":"Yes, done.","createdAt":"2026-12-03T10:00:00Z","url":"u","outdated":false,"diffHunk":"","originalCommit":{"oid":"abc"},"pullRequestReview":{"id":"R2","state":"COMMENTED"}}`)
	if err := ts.FetchGitHub(); err != nil {
		t.Fatal(err)
	}
	again, _ := ts.Get(waiting.ID)
	if again.Entries[0].ID != waiting.Entries[0].ID || again.Entries[1].Author != "bob" || again.Entries[2].ID != ask.ID {
		t.Fatalf("ids stay, and entries are in the order they were written: %+v", again.Entries)
	}
	if again.Status.Reply != "fixed" || !again.Status.Asking {
		t.Fatalf("status %+v", again.Status)
	}
	// What review-lens holds of a GitHub thread is kept with the change; GitHub's own comments are read again.
	reloaded := NewThreadStore(ts.source, threadFiles())
	if kept, err := reloaded.Get(waiting.ID); err != nil || kept.GitHub == nil || kept.GitHub.ID != "PRRT_1" {
		t.Fatalf("the thread with the reader's ask is kept: %+v %v", kept, err)
	}
	if list := ts.List("unanswered"); !strings.Contains(list, waiting.ID) || strings.Contains(list, fixed.ID+" ") {
		t.Fatal(list)
	}
	if info := ts.GitHubInfo(); info["viewer"] != "carol" || info["author"] != "bob" {
		t.Fatal(info)
	}
}

func TestDescriptionInTheConversation(t *testing.T) {
	calls := 0
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	ts := NewThreadStore(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "patch", PR: map[string]any{"number": 7.0, "author": map[string]any{"login": "bob"}}, Github: []string{"acme", "app"}}, threadFiles())
	read := func(body string) *Thread {
		t.Helper()
		fakePullRequest(t, &calls, "", body)
		if err := ts.FetchGitHub(); err != nil {
			t.Fatal(err)
		}
		for _, th := range ts.All() {
			if th.GitHub != nil && th.GitHub.ID == conversationID {
				return th
			}
		}
		t.Fatal("no conversation")
		return nil
	}
	conv := read("Adds a retry.")
	_, ask, err := ts.Ask(conv.ID, Anchor{}, conv.Entries[0].ID, "Does it?", "ask")
	if err != nil {
		t.Fatal(err)
	}
	if text := ts.AskText(conv.ID, ask.ID); !strings.Contains(text, "It's about the pull request's description, by @bob") || !strings.Contains(text, "> Adds a retry.") {
		t.Fatal(text)
	}
	if text, err := ts.Describe(conv.ID); err != nil || !strings.Contains(text, "@bob opened the pull request (") || !strings.Contains(text, "@dave commented (") {
		t.Fatal(text, err)
	}
	// Edited on GitHub, it's the same entry with other words, so what was asked about it stays with it.
	edited := read("Adds two retries.")
	if edited.Entries[0].ID != conv.Entries[0].ID || edited.Entries[0].Body != "Adds two retries." || edited.entry(ask.ID) == nil {
		t.Fatalf("the edited description: %+v", edited.Entries)
	}
	if blank := read("<!-- Say what changed,\\nand why -->\\n"); !blank.Entries[0].describes() || blank.Entries[0].Body != "" {
		t.Fatalf("a template's comments aren't a description: %+v", blank.Entries[0])
	}
	if text, err := ts.Describe(conv.ID); err != nil || !strings.Contains(text, "@bob opened the pull request without a description (") {
		t.Fatal(text, err)
	}
}

func TestServerReadsGitHubWhenAsked(t *testing.T) {
	calls := 0
	fakeGitHub(t, &calls, "")
	t.Setenv("TYPESAFE_API_KEY", "")
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	args, _ := ParseArgs([]string{"--port", "0", "--no-gh"})
	src := &Source{Label: "PR #7", Key: "pr:7", HeadMode: "patch", PR: map[string]any{"number": 7.0, "author": map[string]any{"login": "bob"}}, Github: []string{"acme", "app"}}
	built := &Built{Source: src, Files: threadFiles(), Args: args, Data: map[string]any{"meta": map[string]any{"title": "A change"}, "files": []any{}, "types": map[string]any{}}}
	s, err := MakeServer(built)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Run() }()
	t.Cleanup(s.Close)
	if calls != 0 {
		t.Fatal("--no-gh keeps GitHub unread")
	}
	w := serverRequest(t, s, "POST", "/api/thread", `{"op":"refresh"}`, map[string]string{"X-Lens-Token": s.Hub.PageToken})
	if w.Code != 200 || calls != 1 {
		t.Fatal(w.Code, w.Body.String(), calls)
	}
	text, _, err := s.Hub.ThreadTool(context.Background(), "threads", map[string]any{"state": "unanswered"})
	if err != nil || !strings.Contains(text, "app/Repo.kt:2-3") || !strings.Contains(text, "waiting for the author") {
		t.Fatal(text, err)
	}
	_, hello := s.Hub.Subscribe()
	if asMap(hello["github"])["viewer"] != "carol" {
		t.Fatalf("hello: %v", hello["github"])
	}
}

func TestPostReviewToGitHub(t *testing.T) {
	calls := 0
	fakeGitHub(t, &calls, "")
	conversation := GitHubGraphQL
	var mutations []string
	var inputs []map[string]any
	fail := ""
	GitHubGraphQL = func(cwd, query string, vars map[string]any) (map[string]any, error) {
		if strings.Contains(query, "comments { totalCount }") {
			return map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"id": "PR_7", "pending": map[string]any{"nodes": []any{}}}}}, nil
		}
		if strings.HasPrefix(query, "mutation") {
			name := strings.TrimSpace(query[strings.Index(query, "{")+1 : strings.Index(query, "(input")])
			mutations = append(mutations, name)
			inputs = append(inputs, asMap(vars["input"]))
			if name == fail {
				return nil, errors.New("GitHub: line must be part of the diff")
			}
			return map[string]any{
				"addPullRequestReview":            map[string]any{"pullRequestReview": map[string]any{"id": "PRR_1"}},
				"submitPullRequestReview":         map[string]any{"pullRequestReview": map[string]any{"id": "PRR_1", "url": "https://github.com/acme/app/pull/7#pullrequestreview-1"}},
				"addPullRequestReviewThread":      map[string]any{"thread": map[string]any{"id": "PRRT_9"}},
				"addPullRequestReviewThreadReply": map[string]any{"comment": map[string]any{"id": "C9"}},
			}, nil
		}
		return conversation(cwd, query, vars)
	}
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	ts := NewThreadStore(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "patch", PR: map[string]any{"number": 7.0, "author": map[string]any{"login": "bob"}}, Github: []string{"acme", "app"}}, threadFiles())
	if err := ts.FetchGitHub(); err != nil {
		t.Fatal(err)
	}
	var gh *Thread
	for _, th := range ts.All() {
		if th.GitHub != nil && th.GitHub.ID == "PRRT_1" {
			gh = th
		}
	}
	reply, _, _, _ := ts.SetDraft(gh.ID, Anchor{}, "Yes, moved to strings.xml.", "you", true)
	fresh, _, _, _ := ts.SetDraft("", Anchor{Path: "app/Repo.kt", Line: 4, Start: 3}, "```suggestion\n}\n```", "agent", false)
	whole, _, _, _ := ts.SetDraft("", Anchor{}, "Thanks, nearly there.", "you", false)
	items := []PostItem{{reply.ID, "Yes, moved to strings.xml.", true}, {fresh.ID, "```suggestion\n}\n```", false}, {whole.ID, "Thanks, nearly there.", false}}

	if _, err := ts.PostReview("COMMENT", "", []PostItem{{reply.ID, "Something else", true}}); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("a draft that changed since it was shown isn't posted: %v", err)
	}
	if _, err := ts.PostReview("MERGE", "", items); err == nil {
		t.Fatal("an unknown verdict")
	}
	outside, _, _, _ := ts.SetDraft("", Anchor{Path: "app/Repo.kt", Line: 40}, "Far away", "you", false)
	if _, err := ts.PostReview("COMMENT", "", []PostItem{{outside.ID, "Far away", false}}); err == nil || !strings.Contains(err.Error(), "isn't part of the diff") || len(mutations) != 0 {
		t.Fatalf("a line outside the diff is refused before anything is sent: %v %v", err, mutations)
	}
	ts.SetDraft(outside.ID, Anchor{}, "", "you", false)
	gone, _, _, _ := ts.SetDraft("", Anchor{Path: "app/Repo.kt", Line: 1}, "About code that has gone", "you", false)
	ts.findLocked(gone.ID).Moved = true
	if _, err := ts.PostReview("COMMENT", "", []PostItem{{gone.ID, "About code that has gone", false}}); err == nil || !strings.Contains(err.Error(), "has changed since it was written") || len(mutations) != 0 {
		t.Fatalf("a draft whose code has changed would land at other lines: %v %v", err, mutations)
	}
	ts.SetDraft(gone.ID, Anchor{}, "", "you", false)
	fail = "addPullRequestReviewThread"
	if _, err := ts.PostReview("COMMENT", "", items); err == nil || !strings.Contains(err.Error(), "app/Repo.kt couldn't be added") {
		t.Fatal(err)
	}
	if strings.Join(mutations, ",") != "addPullRequestReview,addPullRequestReviewThread,deletePullRequestReview" {
		t.Fatalf("a review it started is taken back when a step fails: %v", mutations)
	}
	if got, _ := ts.Get(reply.ID); got.Draft == nil {
		t.Fatal("the drafts stay when posting fails")
	}
	fail, mutations, inputs = "", nil, nil
	url, err := ts.PostReview("REQUEST_CHANGES", "Please look at the empty id case.", items)
	if err != nil || url != "https://github.com/acme/app/pull/7#pullrequestreview-1" {
		t.Fatal(url, err)
	}
	want := "addPullRequestReview,addPullRequestReviewThread,addPullRequestReviewThreadReply,submitPullRequestReview,resolveReviewThread"
	if strings.Join(mutations, ",") != want {
		t.Fatalf("mutations %v", mutations)
	}
	thread, replyInput, submit := inputs[1], inputs[2], inputs[3]
	if thread["path"] != "app/Repo.kt" || asInt(thread["line"]) != 4 || asInt(thread["startLine"]) != 3 || thread["side"] != "RIGHT" || thread["pullRequestReviewId"] != "PRR_1" {
		t.Fatalf("new thread %v", thread)
	}
	if replyInput["pullRequestReviewThreadId"] != "PRRT_1" || replyInput["body"] != "Yes, moved to strings.xml." {
		t.Fatalf("reply %v", replyInput)
	}
	if submit["event"] != "REQUEST_CHANGES" || submit["body"] != "Thanks, nearly there.\n\nPlease look at the empty id case." {
		t.Fatalf("submit %v", submit)
	}
	if inputs[4]["threadId"] != "PRRT_1" {
		t.Fatalf("resolve %v", inputs[4])
	}
	for _, th := range ts.All() {
		if th.Draft != nil {
			t.Fatalf("posted drafts are gone: %+v", th)
		}
	}
	if _, err := ts.PostReview("COMMENT", "", nil); err == nil || !strings.Contains(err.Error(), "nothing to post") {
		t.Fatal(err)
	}
}

func TestGitHubThreadAcrossVersions(t *testing.T) {
	node := map[string]any{"id": "PRRT_1", "path": "app/Repo.kt", "line": 40.0, "startLine": 45.0, "diffSide": "RIGHT", "startDiffSide": "LEFT", "subjectType": "LINE"}
	if th := ghThread(node); th.Where() != "app/Repo.kt:40" {
		t.Fatalf("from a removed line to an added one: %s", th.Where())
	}
	node["startLine"], node["startDiffSide"] = 38.0, "RIGHT"
	if th := ghThread(node); th.Where() != "app/Repo.kt:38-40" {
		t.Fatalf("within one version: %s", th.Where())
	}
}

func TestPostReviewKeepsWhatGitHubDidNotTake(t *testing.T) {
	calls := 0
	fakeGitHub(t, &calls, "")
	conversation := GitHubGraphQL
	pending, answers, submitted := []any{}, map[string]any{}, false
	var mutations, deleted []string
	GitHubGraphQL = func(cwd, query string, vars map[string]any) (map[string]any, error) {
		if strings.Contains(query, "comments { totalCount }") {
			return map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"id": "PR_7", "pending": map[string]any{"nodes": pending}}}}, nil
		}
		if strings.HasPrefix(query, "mutation") {
			name := strings.TrimSpace(query[strings.Index(query, "{")+1 : strings.Index(query, "(input")])
			mutations = append(mutations, name)
			if name == "deletePullRequestReviewComment" {
				deleted = append(deleted, asString(asMap(vars["input"])["id"]))
			}
			submitted = submitted || name == "submitPullRequestReview"
			return map[string]any{name: answers[name]}, nil
		}
		data, err := conversation(cwd, query, vars)
		if threads := asMap(asMap(asMap(data["repository"])["pullRequest"])["reviewThreads"]); submitted && threads != nil {
			threads["nodes"] = append(asSlice(threads["nodes"]), map[string]any{"id": "PRRT_9", "path": "app/Repo.kt", "line": 3.0, "startLine": 2.0, "diffSide": "RIGHT", "startDiffSide": "RIGHT", "subjectType": "LINE",
				"comments": map[string]any{"nodes": []any{map[string]any{"id": "C9", "author": map[string]any{"login": "carol"}, "body": "Say why.", "createdAt": "2026-12-04T10:00:00Z"}}}})
		}
		return data, err
	}
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	files := append(threadFiles(), &FileDiff{Path: "app/Late.kt", Status: "M", Hunks: []*Hunk{{OS: 10, NS: 10, NL: 1, Lines: []*Line{{T: 1, N: 10, Text: "val late = true"}}}}})
	ts := NewThreadStore(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "patch", PR: map[string]any{"number": 7.0, "author": map[string]any{"login": "bob"}}, Github: []string{"acme", "app"}}, files)
	if err := ts.FetchGitHub(); err != nil {
		t.Fatal(err)
	}
	onGitHub := func(id string) *Thread {
		for _, th := range ts.All() {
			if th.GitHub != nil && th.GitHub.ID == id {
				return th
			}
		}
		return nil
	}
	early, _, _, _ := ts.SetDraft("", Anchor{Path: "app/Late.kt", Line: 10, Start: 5}, "All of this", "you", false)
	if _, err := ts.PostReview("COMMENT", "", []PostItem{{early.ID, "All of this", false}}); err == nil || !strings.Contains(err.Error(), "isn't part of the diff") || len(mutations) != 0 {
		t.Fatalf("a first line outside the diff is refused before anything is sent: %v %v", err, mutations)
	}
	ts.SetDraft(early.ID, Anchor{}, "", "you", false)

	// The reader's own thread, at the lines Alice's is at.
	own, ask, err := ts.Ask("", Anchor{Path: "app/Repo.kt", Side: "new", Line: 3, Start: 2}, "", "Why this?", "ask")
	if err != nil {
		t.Fatal(err)
	}
	ts.SetDraft(own.ID, Anchor{}, "Say why.", "you", false)
	reply, _, _, _ := ts.SetDraft(onGitHub("PRRT_1").ID, Anchor{}, "Yes.", "you", false)
	items := []PostItem{{own.ID, "Say why.", false}, {reply.ID, "Yes.", false}}
	drafts := func(step string) {
		t.Helper()
		for _, item := range items {
			if th, err := ts.Get(item.Thread); err != nil || th.Draft == nil {
				t.Fatalf("%s: the draft in %s is gone", step, item.Thread)
			}
		}
	}
	answers["addPullRequestReview"] = map[string]any{"pullRequestReview": map[string]any{"id": "PRR_1"}}
	answers["addPullRequestReviewThread"] = map[string]any{"thread": nil}
	if _, err := ts.PostReview("COMMENT", "", items); err == nil || !strings.Contains(err.Error(), "app/Repo.kt couldn't be added") || mutations[len(mutations)-1] != "deletePullRequestReview" {
		t.Fatalf("a comment GitHub leaves out: %v %v", err, mutations)
	}
	drafts("a comment left out")

	// With a review of their own pending there, only what was added is taken back.
	pending, mutations = []any{map[string]any{"id": "PRR_0", "comments": map[string]any{"totalCount": 1.0}}}, nil
	answers["addPullRequestReviewThread"] = map[string]any{"thread": map[string]any{"id": "PRRT_9", "comments": map[string]any{"nodes": []any{map[string]any{"id": "C9"}}}}}
	if _, err := ts.PostReview("COMMENT", "", items); err == nil || !strings.Contains(err.Error(), "a reply couldn't be added") {
		t.Fatalf("a reply GitHub leaves out: %v", err)
	}
	if strings.Join(mutations, ",") != "addPullRequestReviewThread,addPullRequestReviewThreadReply,deletePullRequestReviewComment" || strings.Join(deleted, ",") != "C9" {
		t.Fatalf("their pending review stays as it was: %v %v", mutations, deleted)
	}
	drafts("a reply left out")

	answers["addPullRequestReviewThreadReply"] = map[string]any{"comment": map[string]any{"id": "C10"}}
	answers["submitPullRequestReview"] = map[string]any{"pullRequestReview": map[string]any{"id": "PRR_0", "url": "u"}}
	if _, err := ts.PostReview("COMMENT", "", items); err != nil {
		t.Fatal(err)
	}
	if th := onGitHub("PRRT_1"); th.entry(ask.ID) != nil {
		t.Fatalf("the reader's question went to Alice's thread: %+v", th.Entries)
	}
	if th := onGitHub("PRRT_9"); th == nil || th.entry(ask.ID) == nil {
		t.Fatalf("the reader's question should be in the thread it became: %+v", th)
	}
}
