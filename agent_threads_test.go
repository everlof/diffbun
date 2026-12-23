package main

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func threadServer(t *testing.T) *LensServer {
	t.Helper()
	t.Setenv("TYPESAFE_API_KEY", "")
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	args, _ := ParseArgs([]string{"--port", "0"})
	s, err := MakeServer(&Built{Source: &Source{Label: "fixture", Key: "range:fixture", HeadMode: "patch"}, Files: threadFiles(), Args: args, Data: map[string]any{"meta": map[string]any{"title": "A change"}, "files": []any{}, "types": map[string]any{}}})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Run() }()
	t.Cleanup(s.Close)
	return s
}

// The reader writes on while the agent works. Its answer settles what it had read, and the rest still comes to it.
func TestAnswerSettlesOnlyWhatTheAgentRead(t *testing.T) {
	s := threadServer(t)
	h := s.Hub
	page := map[string]string{"X-Lens-Token": h.PageToken}
	agent := map[string]string{"Authorization": "Bearer " + h.AgentToken}
	ask := func(op, text string) string {
		t.Helper()
		w := serverRequest(t, s, "POST", "/api/thread", `{"op":"`+op+`","anchor":{"path":"app/Repo.kt","line":3},"text":"`+text+`"}`, page)
		var reply map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &reply)
		return asString(reply["thread"])
	}
	take := func() []map[string]any {
		msgs := h.Take(t.Context(), 0)
		if len(msgs) > 0 {
			h.Ack(asInt(msgs[len(msgs)-1]["id"]))
		}
		return msgs
	}
	id := ask("ask", "What if it's long?")
	if len(take()) != 1 {
		t.Fatal("the agent didn't get the question")
	}
	_, _ = h.Chat("And in the chat", "agent", nil)
	ask("ask", "What if it's blank?")
	w := serverRequest(t, s, "POST", "/agent/reply", `{"thread":"`+id+`","text":"It wraps."}`, agent)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "asked something else there meanwhile") {
		t.Fatal(w.Code, w.Body.String())
	}
	th, _ := h.Threads.Get(id)
	if th.Entries[0].Waiting || !th.Entries[1].Waiting || th.Entries[2].About != th.Entries[0].ID {
		t.Fatalf("the answer was to the first question: %+v %+v %+v", th.Entries[0], th.Entries[1], th.Entries[2])
	}
	if left := take(); len(left) != 2 || left[0]["text"] != "And in the chat" || asString(left[1]["thread"]) != id {
		t.Fatalf("the agent never gets what came meanwhile: %v", left)
	}
	// The same goes for a request to write a comment.
	ask("write", "make it kinder")
	if w := serverRequest(t, s, "POST", "/agent/draft", `{"thread":"`+id+`","body":"Could this wrap?"}`, agent); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if left := h.Queued(); len(left) != 1 {
		t.Fatalf("a draft settled a request the agent hadn't read: %v", left)
	}
	// Once the thread has shown it, the next draft is for it.
	if w := serverRequest(t, s, "GET", "/agent/thread?id="+id, "", agent); !strings.Contains(w.Body.String(), "make it kinder") {
		t.Fatal(w.Body.String())
	}
	serverRequest(t, s, "POST", "/agent/draft", `{"thread":"`+id+`","body":"Could this wrap, please?"}`, agent)
	if left := h.Queued(); len(left) != 0 {
		t.Fatalf("the agent had read it in the thread: %v", left)
	}
}

func TestDeletedQuestionLeavesTheQueue(t *testing.T) {
	s := threadServer(t)
	page := map[string]string{"X-Lens-Token": s.Hub.PageToken}
	for _, line := range []string{"2", "3"} {
		serverRequest(t, s, "POST", "/api/thread", `{"op":"ask","anchor":{"path":"app/Repo.kt","line":`+line+`},"text":"Line `+line+`?"}`, page)
	}
	if w := serverRequest(t, s, "POST", "/api/thread", `{"op":"delete","thread":"t1"}`, page); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if left := s.Hub.Take(t.Context(), 0); len(left) != 1 || strings.Contains(asString(left[0]["text"]), "Line 2?") {
		t.Fatalf("the agent is asked what the reader took back: %v", left)
	}
}

func TestOnlyARunThatRanBacksAClaim(t *testing.T) {
	ts := threadStore(t)
	th, _, _ := ts.Ask("", Anchor{Path: "app/Repo.kt", Line: 2}, "", "Why null?", "ask")
	states := []string{"queued", "running", "cancelled", "error", "passed", "failed", "timeout"}
	x, claims := &Experiment{Command: "true", Attempt: 1}, []Evidence{}
	for i, state := range states {
		id := "r" + string(rune('1'+i))
		x.Runs = append(x.Runs, &Run{ID: id, At: "head", Attempt: 1, State: state})
		claims = append(claims, Evidence{Kind: "executed", Text: state, Run: id})
	}
	ts.mu.Lock()
	live := ts.findLocked(th.ID)
	live.Entries = append(live.Entries, &Entry{ID: "e9", Kind: "experiment", Author: "agent", Experiment: x})
	ts.mu.Unlock()
	got, _, err := ts.Reply(th.ID, "", "It returns null.", claims)
	if err != nil {
		t.Fatal(err)
	}
	for i, ev := range got.Entries[len(got.Entries)-1].Evidence {
		if backed := i >= 4; (ev.Kind == "executed") != backed || ev.Unbacked == backed {
			t.Errorf("a claim on a run that is %s: %+v", states[i], ev)
		}
	}
}

func TestEvidenceIsNeverLeftOutSilently(t *testing.T) {
	for _, one := range []any{map[string]any{"kind": "assumed", "text": "The cache is empty."}, "The cache is empty."} {
		if got, err := evidenceFrom(one); err != nil || len(got) != 1 || got[0].Text != "The cache is empty." {
			t.Fatalf("a single claim: %+v %v", got, err)
		}
	}
	if got, err := evidenceFrom(nil); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
	for _, bad := range []any{[]any{map[string]any{"kind": "assumed", "claim": "The cache is empty."}}, []any{4.0}, true} {
		if got, err := evidenceFrom(bad); err == nil {
			t.Fatalf("%v came out as %+v", bad, got)
		}
	}
}

func TestThreadViewsReachThePagesInOrder(t *testing.T) {
	ts := threadStore(t)
	sent, release, held := make(chan int, 2), make(chan struct{}), make(chan struct{})
	var slow atomic.Bool
	ts.publish = func(t *Thread, deleted bool) {
		if slow.CompareAndSwap(false, true) { // the first one is slow to reach the pages
			close(held)
			<-release
		}
		sent <- len(t.Entries)
	}
	ask := func(text string) {
		_, _, _ = ts.Ask("", Anchor{Path: "app/Repo.kt", Line: 3}, "", text, "ask")
	}
	go ask("first")
	<-held
	go ask("second")
	select {
	case n := <-sent:
		t.Fatalf("a view with %d entries overtook the one before it", n)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if first, second := <-sent, <-sent; first >= second {
		t.Fatalf("the pages end up with the older view: %d entries, then %d", first, second)
	}
}

func TestExperimentListsItsFilesInOrder(t *testing.T) {
	ts := threadStore(t)
	th, _, err := ts.Ask("", Anchor{Path: "app/Repo.kt", Line: 3}, "", "Does it hold?", "ask")
	if err != nil {
		t.Fatal(err)
	}
	ts.mu.Lock()
	at := ts.findLocked(th.ID)
	at.Entries = append(at.Entries, &Entry{ID: "e9", Kind: "experiment", Experiment: &Experiment{Files: map[string]string{"d": "", "b": "", "a": "", "c": "", "e": ""}}})
	ts.mu.Unlock()
	if text := newestRuns(ts, th.ID); !strings.Contains(text, "Its files: a, b, c, d, e") {
		t.Fatal(text)
	}
}

func TestAgentIsToldWhenItReplacesTheReadersDraft(t *testing.T) {
	h := testHub(t)
	h.Threads = threadStore(t)
	mine, _, _, err := h.Threads.SetDraft("", Anchor{Path: "app/Repo.kt", Line: 3}, "Is the title\ntranslated?", "you", false)
	if err != nil {
		t.Fatal(err)
	}
	draft := func(text string) string {
		said, _, err := h.ThreadTool(t.Context(), "draft", map[string]any{"thread": mine.ID, "text": text})
		if err != nil {
			t.Fatal(err)
		}
		return said
	}
	if said := draft("The title isn't translated."); !strings.Contains(said, "> Is the title\n> translated?") {
		t.Fatalf("the reader's words are gone without a word: %s", said)
	}
	if said := draft("The title should be a resource."); strings.Contains(said, "translated") {
		t.Fatalf("that one was the agent's own: %s", said)
	}
	if _, _, _, err := h.Threads.SetDraft(mine.ID, Anchor{}, "A resource, please.", "you", false); err != nil {
		t.Fatal(err)
	}
	if said := draft(""); !strings.Contains(said, "> A resource, please.") {
		t.Fatalf("dropped without a word: %s", said)
	}
}
