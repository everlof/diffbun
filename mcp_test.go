package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const serverTestPatch = "diff --git a/app/Repo.kt b/app/Repo.kt\nindex 1111111..2222222 100644\n--- a/app/Repo.kt\n+++ b/app/Repo.kt\n@@ -1,3 +1,4 @@\n class Repo {\n-    fun load(id: String) = cache[id]\n+    fun load(id: String): Item? = if (id.isEmpty()) null else cache[id]\n+    val title = \"Saved items\"\n }\n"

type mcpWire struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (w *mcpWire) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.data.Write(p)
}
func (w *mcpWire) Messages() []map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(w.data.String()), "\n") {
		if line == "" {
			continue
		}
		var msg map[string]any
		if json.Unmarshal([]byte(line), &msg) == nil {
			out = append(out, msg)
		}
	}
	return out
}
func testMCP(t *testing.T) (*LensMCP, *mcpWire) {
	t.Helper()
	t.Setenv("REVIEW_LENS_CHANNEL", "0")
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("TYPESAFE_API_KEY", "")
	wire := &mcpWire{}
	m := NewLensMCP(wire)
	t.Cleanup(m.Finish)
	return m, wire
}
func toolText(result map[string]any) string {
	return asString(asMap(asSlice(result["content"])[0])["text"])
}
func openTestMCP(t *testing.T, m *LensMCP) *Hub {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fix.patch"), []byte(serverTestPatch), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := m.Call(context.Background(), "open", map[string]any{"args": []any{"fix.patch", "-o", "page.html", "--top", "0", "--port", "0", "--no-gh"}, "cwd": dir})
	if err != nil || asBool(result["isError"]) {
		t.Fatalf("open: %v %v", result, err)
	}
	hub, err := m.NeedHub()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(toolText(result), "Serving "+hub.URL) || !strings.Contains(toolText(result), "Call `wait`") {
		t.Fatal(toolText(result))
	}
	if _, err := os.Stat(filepath.Join(dir, "page.html")); err != nil {
		t.Fatal(err)
	}
	return hub
}
func TestMCPHandshakeAndDocumentedTools(t *testing.T) {
	m, _ := testMCP(t)
	for _, version := range []string{"2025-06-18", "2026-07-28"} {
		got, err := m.Handle(context.Background(), "initialize", map[string]any{"protocolVersion": version})
		if err != nil {
			t.Fatal(err)
		}
		expected := version
		if version == "2026-07-28" {
			expected = MCPProtocols[0]
		}
		if got["protocolVersion"] != expected || asMap(got["serverInfo"])["name"] != "review-lens" {
			t.Fatal(got)
		}
		if !strings.Contains(asString(got["instructions"]), "<channel source=\"review-lens\"") {
			t.Fatal("missing channel instructions")
		}
	}
	listed, err := m.Handle(context.Background(), "tools/list", nil)
	if err != nil || len(asSlice(listed["tools"])) != 16 {
		t.Fatal(listed, err)
	}
	if _, err := m.Handle(context.Background(), "resources/list", nil); err == nil {
		t.Fatal("unknown method accepted")
	}
	if _, err := m.Call(context.Background(), "nope", nil); err == nil {
		t.Fatal("unknown tool accepted")
	}
	got, err := m.Call(context.Background(), "say", map[string]any{"text": "hello"})
	if err != nil || !asBool(got["isError"]) || !strings.Contains(toolText(got), "open one first") {
		t.Fatal(got, err)
	}
}
func TestMCPReaderPushWaitAndAcknowledgment(t *testing.T) {
	m, wire := testMCP(t)
	hub := openTestMCP(t, m)
	_, err := hub.Chat("Which strings are shown?", "agent", map[string]any{"summary": "1 file shown"})
	if err != nil {
		t.Fatal(err)
	}
	messages := wire.Messages()
	if len(messages) != 1 || messages[0]["method"] != "notifications/claude/channel" {
		t.Fatal(messages)
	}
	params := asMap(messages[0]["params"])
	if asString(params["content"]) != "Which strings are shown?\n\n(Their page: 1 file shown.)" {
		t.Fatal(params)
	}
	wait, err := m.Call(context.Background(), "wait", map[string]any{"timeout": .01})
	if err != nil || !strings.Contains(toolText(wait), "> Which strings are shown?") {
		t.Fatal(wait, err)
	}
	again, _ := m.Call(context.Background(), "wait", map[string]any{"timeout": .001})
	if !strings.Contains(toolText(again), "Nobody wrote") {
		t.Fatal(again)
	}
	_, _ = m.Call(context.Background(), "say", map[string]any{"text": "Hello", "reply_to": asInt(asMap(params["meta"])["msg_id"])})
	if hub.Channel() {
		t.Fatal("wait response incorrectly detected a channel")
	}
	m.CloseReview()
	if _, err := m.NeedHub(); err == nil {
		t.Fatal("review still open")
	}
}
func TestMCPAnswerToPushDetectsChannel(t *testing.T) {
	m, wire := testMCP(t)
	hub := openTestMCP(t, m)
	_, _ = hub.Chat("Hi", "agent", nil)
	id := asInt(asMap(asMap(wire.Messages()[0]["params"])["meta"])["msg_id"])
	if id == 0 {
		t.Fatal("missing message id")
	}
	got, err := m.Call(context.Background(), "say", map[string]any{"text": "Hello", "reply_to": id})
	if err != nil || asBool(got["isError"]) {
		t.Fatal(got, err)
	}
	if !hub.Channel() || hub.Status()["agent"] != "listening" || asInt(hub.Status()["queued"]) != 0 {
		t.Fatal(hub.Status())
	}
	_, _ = hub.Chat("Again?", "agent", nil)
	_, _ = m.Call(context.Background(), "say", map[string]any{"text": "Yes"})
	if asInt(hub.Status()["queued"]) != 0 {
		t.Fatal("push was not acknowledged")
	}
}
func TestMCPPageToolsPreserveNumericScores(t *testing.T) {
	m, _ := testMCP(t)
	hub := openTestMCP(t, m)
	q, _ := hub.Subscribe()
	defer hub.Unsubscribe(q)
	go func() {
		for raw := range q {
			var e map[string]any
			_ = json.Unmarshal(raw, &e)
			if e["type"] != "do" {
				continue
			}
			results := []any{}
			for _, cmd := range asSlice(e["cmds"]) {
				if asMap(cmd)["do"] == "lines" {
					results = append(results, map[string]any{"ok": true, "lines": []any{map[string]any{"path": "a.kt", "line": 3, "score": 40, "change": "+", "side": "new", "text": "  hello"}}, "total": 1, "more": false})
				} else {
					results = append(results, map[string]any{"ok": true, "said": "done"})
				}
			}
			hub.Answer(asString(e["id"]), results)
		}
	}()
	lines, err := m.Call(context.Background(), "lines", map[string]any{"kind": []any{"source"}, "min": 0, "limit": 50})
	if err != nil || toolText(lines) != "a.kt:3\t40\t+ hello\n1 line" {
		t.Fatal(lines, err)
	}
	done, err := m.Call(context.Background(), "do", map[string]any{"commands": []any{map[string]any{"do": "set", "fold": true}}})
	if err != nil || asBool(done["isError"]) {
		t.Fatal(done, err)
	}
}
func TestMCPWireErrorsCancellationAndCleanEOF(t *testing.T) {
	m, wire := testMCP(t)
	input := strings.NewReader("broken\n{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"initialize\",\"params\":{\"protocolVersion\":\"2025-06-18\"}}\n{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"ping\"}\n")
	if err := m.Run(context.Background(), input); err != nil {
		t.Fatal(err)
	}
	m.Finish()
	messages := wire.Messages()
	if len(messages) != 3 {
		t.Fatal(messages)
	}
	for _, msg := range messages {
		if msg["jsonrpc"] != "2.0" {
			t.Fatal(msg)
		}
	}
	m2, wire2 := testMCP(t)
	hub := openTestMCP(t, m2)
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- m2.Run(context.Background(), r) }()
	_, _ = io.WriteString(w, "{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"tools/call\",\"params\":{\"name\":\"wait\",\"arguments\":{\"timeout\":60}}}\n")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		hub.mu.Lock()
		waits := hub.waits
		hub.mu.Unlock()
		if waits > 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	_, _ = io.WriteString(w, "{\"jsonrpc\":\"2.0\",\"method\":\"notifications/cancelled\",\"params\":{\"requestId\":3}}\n")
	w.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	m2.Finish()
	found := false
	for _, msg := range wire2.Messages() {
		if asInt(msg["id"]) == 3 {
			found = true
			if !asBool(asMap(msg["result"])["isError"]) {
				t.Fatal(msg)
			}
		}
	}
	if !found {
		t.Fatal("cancelled call has no answer")
	}
}
func TestChannelDetectionUsesOnlyExplicitEnvironment(t *testing.T) {
	for value, want := range map[string]bool{"": false, "0": false, "false": false, "no": false, "1": true, "true": true} {
		t.Setenv("REVIEW_LENS_CHANNEL", value)
		if ChannelLoaded() != want {
			t.Fatalf("%q", value)
		}
	}
}

// Only an answer to a message no tool showed says that the session takes channel events. Taken wrongly for one, it would
// lose every message it isn't sent another way.
func TestMCPMessagesReadThroughToolsAreNoChannel(t *testing.T) {
	m, _ := testMCP(t)
	hub := openTestMCP(t, m)
	call := func(name string, args map[string]any) string {
		t.Helper()
		got, err := m.Call(t.Context(), name, args)
		if err != nil || asBool(got["isError"]) {
			t.Fatal(name, got, err)
		}
		return toolText(got)
	}
	_, _ = hub.Chat("One", "agent", nil)
	id := hub.Queued()[0]
	if !strings.Contains(call("history", nil), "One") {
		t.Fatal("history lacks the message")
	}
	call("say", map[string]any{"text": "Answering one", "reply_to": id})
	th, ask, err := hub.Threads.Ask("", Anchor{Path: "app/Repo.kt", Line: 3}, "", "Why null?", "ask")
	if err != nil {
		t.Fatal(err)
	}
	hub.AskAgent(th, ask, nil)
	if !strings.Contains(call("threads", nil), "Why null?") {
		t.Fatal("threads lacks the question")
	}
	call("reply", map[string]any{"thread": th.ID, "text": "The id can be empty."})
	if hub.Channel() || len(hub.Queued()) != 0 {
		t.Fatalf("channel %v, still queued %v", hub.Channel(), hub.Queued())
	}
	_, _ = hub.Chat("Two", "agent", nil)
	call("say", map[string]any{"text": "One more thing about one"})
	if got := call("wait", map[string]any{"timeout": .01}); !strings.Contains(got, "> Two") {
		t.Fatal("a message was dropped unread:", got)
	}
}
func TestMCPWaitWhenTheReviewClosesOrOpensAgain(t *testing.T) {
	m, _ := testMCP(t)
	hub := openTestMCP(t, m)
	wait := func(h *Hub) <-chan map[string]any {
		t.Helper()
		result := make(chan map[string]any, 1)
		go func() {
			got, _ := m.Call(context.Background(), "wait", map[string]any{"timeout": 30})
			result <- got
		}()
		for deadline := time.Now().Add(5 * time.Second); asString(h.Status()["agent"]) != "listening"; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("nobody waits")
			}
		}
		return result
	}
	answer := func(result <-chan map[string]any) map[string]any {
		t.Helper()
		select {
		case got := <-result:
			return got
		case <-time.After(20 * time.Second):
			t.Fatal("wait didn't return")
			return nil
		}
	}
	// Update in the page opens the change again, and the agent goes on listening there.
	result := wait(hub)
	if err := hub.onUpdate(); err != nil {
		t.Fatal(err)
	}
	next := hub
	for deadline := time.Now().Add(10 * time.Second); next == hub && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if h, err := m.NeedHub(); err == nil {
			next = h
		}
	}
	_, _ = next.Chat("After the update", "agent", nil)
	if got := answer(result); next == hub || !strings.Contains(toolText(got), "> After the update") {
		t.Fatal(got)
	}
	// Stopped from elsewhere, there is nothing to wait for, and an answer would reach nobody.
	result = wait(next)
	next.Close()
	if got := answer(result); !asBool(got["isError"]) || !strings.Contains(toolText(got), "isn't served here any more") {
		t.Fatal(got)
	}
	m.mu.Lock()
	server := m.server
	m.mu.Unlock()
	server.Close()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := m.NeedHub(); err != nil {
			break
		} else if time.Now().After(deadline) {
			t.Fatal("the closed review still takes answers")
		}
	}
}
func TestMCPOpenArguments(t *testing.T) {
	dir := t.TempDir()
	argv, err := mcpBuildArgs(map[string]any{"args": []any{"--pr", 717.0}, "cwd": dir})
	if err != nil {
		t.Fatal(err)
	}
	if a, err := ParseArgs(argv); err != nil || a.PR != "717" || a.Repo != dir {
		t.Fatalf("a pull request given as a number: %q %v", argv, err)
	}
	for _, bad := range []any{"--pr 717", []any{map[string]any{"pr": 717.0}}} {
		if argv, err := mcpBuildArgs(map[string]any{"args": bad, "cwd": dir}); err == nil {
			t.Fatalf("%v would open %q", bad, argv)
		}
	}
	argv, err = mcpBuildArgs(map[string]any{"args": []any{"--", "main"}, "cwd": dir})
	if err != nil {
		t.Fatal(err)
	}
	if a, err := ParseArgs(argv); err != nil || a.Repo != dir || len(a.Sources) != 1 {
		t.Fatalf("what follows -- is a source: %q %v", argv, err)
	}
}

func TestMCPAnswersWhatIsNoRequest(t *testing.T) {
	for _, tc := range []struct {
		line string
		ids  []any // of the errors; nil when the line gives none
	}{
		{`[]`, []any{nil}},
		{`1`, []any{nil}},
		{`[1, 2]`, []any{nil, nil}},
		{`{"jsonrpc":"2.0","id":5}`, []any{5.0}},
		{`{"jsonrpc":"2.0","id":5,"result":{}}`, nil}, // an answer to a request of ours asks for nothing
		{`{"jsonrpc":"2.0","method":"notifications/initialized"}`, nil},
	} {
		m, wire := testMCP(t)
		if err := m.Run(context.Background(), strings.NewReader(tc.line+"\n")); err != nil {
			t.Fatal(err)
		}
		m.Finish()
		got := wire.Messages()
		if len(got) != len(tc.ids) {
			t.Fatalf("%s: %v", tc.line, got)
		}
		for i, msg := range got {
			if asInt(asMap(msg["error"])["code"]) != -32600 || msg["id"] != tc.ids[i] {
				t.Fatalf("%s: %v", tc.line, msg)
			}
		}
	}
}
