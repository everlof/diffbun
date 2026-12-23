package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"
)

func testHub(t *testing.T) *Hub {
	t.Helper()
	args, err := ParseArgs(nil)
	if err != nil {
		t.Fatal(err)
	}
	j := NewJevChat(&Source{}, nil, args)
	j.Key = ""
	h, err := NewHub(j, 7717, "A change", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	return h
}
func eventOfType(t *testing.T, q <-chan []byte, kind string) map[string]any {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case raw, ok := <-q:
			if !ok {
				t.Fatal("event stream closed")
			}
			var event map[string]any
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event["type"] == kind {
				return event
			}
		case <-timer.C:
			t.Fatalf("no %s event", kind)
		}
	}
}
func TestHubMessagesWaitForAcknowledgment(t *testing.T) {
	h := testHub(t)
	if _, err := h.Chat("first", "auto", map[string]any{"summary": "1 file shown"}); err != nil {
		t.Fatal(err)
	}
	_, _ = h.Chat("second", "agent", nil)
	history := h.History(10)
	if len(history) != 3 || history[1]["from"] != "lens" {
		t.Fatalf("history: %v", history)
	}
	first := h.Take(context.Background(), time.Second)
	if len(first) != 2 {
		t.Fatalf("messages: %v", first)
	}
	first[0]["text"] = "mutated"
	again := h.Take(context.Background(), 0)
	if again[0]["text"] != "first" {
		t.Fatal("caller mutated inbox")
	}
	h.Ack(asInt(again[len(again)-1]["id"]))
	if got := h.Take(context.Background(), time.Millisecond); len(got) != 0 {
		t.Fatal(got)
	}
	if h.Status()["agent"] != "listening" {
		t.Fatal(h.Status())
	}
}
func TestHubCancellationAndShutdownWakeWaiters(t *testing.T) {
	h := testHub(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan []map[string]any, 1)
	go func() { done <- h.Take(ctx, time.Hour) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled wait did not return")
	}
	go func() { done <- h.Take(context.Background(), time.Hour) }()
	h.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not wake wait")
	}
}
func TestHubPageCommandsAndKeptSets(t *testing.T) {
	h := testHub(t)
	if _, err := h.AskPage(context.Background(), []any{map[string]any{"do": "state"}}, "agent", time.Second, ""); err == nil {
		t.Fatal("accepted command without page")
	}
	q, hello := h.Subscribe()
	defer h.Unsubscribe(q)
	if hello["session"] != h.Session {
		t.Fatal(hello)
	}
	result := make(chan []any, 1)
	go func() {
		got, err := h.AskPage(context.Background(), []any{map[string]any{"do": "lens", "name": "Strings", "lines": []any{map[string]any{"path": "a.kt", "line": 3}}}}, "agent", time.Second, "a look")
		if err != nil {
			result <- []any{err.Error()}
			return
		}
		result <- got
	}()
	event := eventOfType(t, q, "do")
	cmd := asMap(asSlice(event["cmds"])[0])
	if asInt(cmd["card"]) == 0 {
		t.Fatal(event)
	}
	h.Answer(asString(event["id"]), []any{map[string]any{"ok": true, "said": "marked it", "lines": 1, "files": 1}})
	if got := <-result; len(got) != 1 || !asBool(asMap(got[0])["ok"]) {
		t.Fatal(got)
	}
	kept := h.History(1)[0]
	if kept["kind"] != "lens" || kept["name"] != "Strings" || asMap(kept["lens"])["card"] != nil {
		t.Fatal(kept)
	}
	later, hello := h.Subscribe()
	defer h.Unsubscribe(later)
	if got, ok := hello["history"].([]map[string]any); !ok || len(got) != 1 {
		t.Fatal(hello)
	}
}
func TestHubAskPageCancellationRemovesReply(t *testing.T) {
	h := testHub(t)
	q, _ := h.Subscribe()
	defer h.Unsubscribe(q)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := h.AskPage(ctx, []any{map[string]any{"do": "state"}}, "agent", time.Hour, "")
		done <- err
	}()
	eventOfType(t, q, "do")
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatal(err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.replies) != 0 {
		t.Fatal("leaked pending reply")
	}
}
func TestHubConcurrentPublishingAndChannelStatus(t *testing.T) {
	h := testHub(t)
	h.SetChannel(true)
	if h.Status()["agent"] != "listening" {
		t.Fatal(h.Status())
	}
	q, _ := h.Subscribe()
	done := make(chan struct{})
	go func() {
		for range q {
		}
		close(done)
	}()
	var workers sync.WaitGroup
	for i := 0; i < 8; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for n := 0; n < 40; n++ {
				h.Post("agent", "message", nil)
				h.Status()
				h.History(2)
			}
		}()
	}
	workers.Wait()
	_, _ = h.Chat("hi", "agent", nil)
	if h.Status()["agent"] != "working" {
		t.Fatal(h.Status())
	}
	messages := h.Take(context.Background(), 0)
	h.Ack(asInt(messages[0]["id"]))
	if h.Status()["agent"] != "listening" {
		t.Fatal(h.Status())
	}
	h.Unsubscribe(q)
	<-done
	for _, msg := range h.History(500) {
		if strings.Contains(asString(msg["text"]), "No agent") {
			t.Fatal("channel falsely said agent was away")
		}
	}
}
func TestAnAgentThatWritesIsInTheChat(t *testing.T) {
	h := testHub(t)
	agent := func(want string) {
		t.Helper()
		if got := h.Status()["agent"]; got != want {
			t.Fatalf("the page says %q, not %q", got, want)
		}
	}
	later := func(d time.Duration) { h.mu.Lock(); h.agentAt = h.agentAt.Add(-d); h.mu.Unlock() }
	agent("none")
	q, _ := h.Subscribe()
	defer h.Unsubscribe(q)
	told := func(want string) {
		t.Helper()
		for eventOfType(t, q, "status")["agent"] != want {
		}
	}
	h.AgentJoins()
	agent("joining")
	told("joining")
	// What the reader writes meanwhile waits for it, and nothing says that nobody is there.
	if _, err := h.Chat("Hello?", "agent", nil); err != nil {
		t.Fatal(err)
	}
	for _, msg := range h.History(10) {
		if msg["from"] == "lens" {
			t.Fatal(msg["text"])
		}
	}
	later(agentJoins)
	agent("none") // it never came, so the page asks for one
	h.AgentActs()
	agent("working") // it came after all, and hasn't listened yet
	told("working")
	h.AgentJoins()
	agent("working")
	later(time.Hour)
	agent("away")
	if h.AgentThere() {
		t.Fatal("an hour later it's gone")
	}
}

func TestAnAgentThatWaitsStaysListeningAsItWrites(t *testing.T) {
	h := testHub(t)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { h.Take(ctx, time.Hour); close(done) }()
	for deadline := time.Now().Add(5 * time.Second); h.Status()["agent"] != "listening"; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it doesn't listen")
		}
	}
	h.AgentActs()
	if got := h.Status()["agent"]; got != "listening" {
		t.Fatal(got)
	}
	cancel()
	<-done
	if got := h.Status()["agent"]; got != "listening" {
		t.Fatal("it gets a moment to listen again:", got)
	}
}
func TestHubDropsSlowConsumersWithoutBlocking(t *testing.T) {
	h := testHub(t)
	q, _ := h.Subscribe()
	for i := 0; i < 300; i++ {
		h.Publish(map[string]any{"type": "test", "n": i})
	}
	if asInt(h.Status()["pages"]) != 0 {
		t.Fatal("slow stream kept growing")
	}
	for range q {
	}
}

// Jev can read one message while a later one goes straight to the agent, which acknowledges only what it took.
func TestHubAcknowledgesInTheOrderMessagesCame(t *testing.T) {
	h := testHub(t)
	early := h.Post("you", "Show me the null checks, and why they're there", nil)
	late := h.Post("you", "Is this safe?", nil)
	h.ToAgent(late, nil, "")
	if got := h.Take(context.Background(), 0); len(got) != 1 {
		t.Fatal(got)
	}
	h.ToAgent(early, nil, "")
	h.Ack(asInt(late["id"]))
	if got := h.Queued(); len(got) != 1 || got[0] != asInt(early["id"]) {
		t.Fatalf("the message that came after is gone too: %v", got)
	}
	h.ToAgent(late, nil, "")
	h.Ack(asInt(late["id"]))
	if got := h.Queued(); len(got) != 0 {
		t.Fatalf("both came before it was acknowledged: %v", got)
	}
}
