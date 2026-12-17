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
