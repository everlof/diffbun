package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

func testBrowserAgent(t *testing.T) (*ExtensionServer, map[string]any) {
	t.Helper()
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("TYPESAFE_API_KEY", "")
	s, err := NewExtensionServer(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	s.build = func(args []string) (*Built, error) {
		b := reviewBuilt(t)
		b.Args.Port = intPtr(0)
		b.Source.Key = args[0]
		return b, nil
	}
	t.Cleanup(s.Close)
	go func() { _ = s.HTTP.Serve(s.Listener) }()
	session, err := readSession(s.agent.path)
	if err != nil {
		t.Fatal(err)
	}
	return s, session
}

func browserPage(t *testing.T, s *ExtensionServer, pr string) *LensServer {
	t.Helper()
	url, err := s.open(t.Context(), pr)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for page := range s.pages {
		if page.Hub.URL == url {
			return page
		}
	}
	t.Fatal("missing report")
	return nil
}

func TestBrowserAgentFollowsNewPRsAndDisconnectsFromAnyPage(t *testing.T) {
	s, session := testBrowserAgent(t)
	name := s.agent.session
	next := "/agent/next?session=" + name
	type batch struct {
		value map[string]any
		err   error
	}
	listen := func() <-chan batch {
		t.Helper()
		result := make(chan batch, 1)
		go func() {
			got, err := AgentCall(t.Context(), session, "GET", next, nil, 5*time.Second)
			result <- batch{got, err}
		}()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			s.mu.Lock()
			listening := s.agent.waiting
			s.mu.Unlock()
			if listening {
				return result
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("listener did not start")
		return nil
	}
	first := listen()
	a := browserPage(t, s, "owner/repo#1")
	b := browserPage(t, s, "owner/repo#2")
	for _, p := range []*LensServer{a, b} {
		st := p.Hub.Status()
		if st["agent"] != "listening" || st["connected"] != true || st["browserSession"] != name {
			t.Fatal("a new PR missed the listener")
		}
	}
	if _, err := AgentCall(t.Context(), session, "GET", next+"&timeout=0", nil, time.Second); err == nil || !strings.Contains(err.Error(), "already listening") {
		t.Fatal("a second waiter should be refused", err)
	}
	_, _ = a.Hub.Chat("first question", "agent", nil)
	got := <-first
	if got.err != nil || got.value["pr"] != "owner/repo#1" || asInt(got.value["port"]) != a.Hub.Port {
		t.Fatal("wrong first review", got.err)
	}
	if a.Hub.Status()["agent"] != "working" || b.Hub.Status()["agent"] != "listening" {
		t.Fatal("work in one PR should leave the others connected")
	}
	c := browserPage(t, s, "owner/other#3")
	if c.Hub.Status()["connected"] != true {
		t.Fatal("a new PR lost the connection while the agent was answering")
	}
	question := b.Hub.Post("you", "look here", map[string]any{"thread": "t3"})
	b.Hub.ToAgent(question, nil, "")
	if a.Hub.Status()["queued"] != 1 || b.Hub.Status()["queued"] != 1 {
		t.Fatal("messages must wait for acknowledgement")
	}
	a.Hub.Ack(asInt(asMap(asSlice(got.value["messages"])[0])["id"]))
	second, err := AgentCall(t.Context(), session, "GET", next, nil, time.Second)
	if err != nil || second["pr"] != "owner/repo#2" || asInt(second["port"]) != b.Hub.Port {
		t.Fatal("acknowledging the first PR lost the second question", err)
	}
	page, err := FindSession(strconv.Itoa(b.Hub.Port))
	if err != nil {
		t.Fatal(err)
	}
	instructions := describeAgent(second, page)
	if !strings.Contains(instructions, fmt.Sprintf("reply t3 --session %d", b.Hub.Port)) || !strings.Contains(instructions, "wait --session "+name) {
		t.Fatal("thread answer and next wait must target different sessions")
	}
	b.Hub.Ack(asInt(question["id"]))
	waiting := listen()
	body := fmt.Sprintf(`{"session":%q}`, name)
	if w := serverRequest(t, c, "POST", "/api/disconnect", body, nil); w.Code != 403 {
		t.Fatal("disconnect accepted without a page token")
	}
	headers := map[string]string{"X-Lens-Token": c.Hub.PageToken, "Content-Type": "application/json"}
	if w := serverRequest(t, c, "POST", "/api/disconnect", body, headers); w.Code != 200 {
		t.Fatal("disconnect failed", w.Code)
	}
	if result := <-waiting; result.err == nil || !strings.Contains(result.err.Error(), "disconnected") {
		t.Fatal("disconnect did not wake the listener")
	}
	for _, p := range []*LensServer{a, b, c} {
		st := p.Hub.Status()
		if st["connected"] != false || st["browserSession"] == name || st["agent"] == "listening" {
			t.Fatal("stale connection remained")
		}
	}
	_, _ = a.Hub.Chat("after disconnect", "agent", nil)
	if _, err := AgentCall(t.Context(), session, "GET", next, nil, time.Second); err == nil {
		t.Fatal("old prompt reconnected automatically")
	}
	reconnected, err := s.waitBrowser(t.Context(), asString(a.Hub.Status()["browserSession"]), 0)
	if err != nil || reconnected["pr"] != "owner/repo#1" {
		t.Fatal("new prompt missed queued question", err)
	}
	if w := serverRequest(t, c, "POST", "/api/disconnect", body, headers); w.Code != 409 {
		t.Fatal("an old disconnect request stopped a new connection")
	}
}

func TestBrowserAgentIsPrivateAndSeparateFromPageSessions(t *testing.T) {
	s, _ := testBrowserAgent(t)
	if info, err := os.Stat(s.agent.path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("listener file is not private")
	}
	if _, err := FindSession(""); err == nil {
		t.Fatal("ordinary wait must not pick the browser listener")
	}
	for _, headers := range []map[string]string{
		nil, {"Origin": ExtensionOrigin, "Authorization": "Bearer " + s.agent.token},
		{"Tailscale-User-Login": "person@example.com", "Authorization": "Bearer " + s.agent.token},
	} {
		request := httptest.NewRequest(http.MethodGet, "http://"+s.Listener.Addr().String()+"/agent/next?timeout=0", nil)
		for key, value := range headers {
			request.Header.Set(key, value)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, request)
		if w.Code != 403 || w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("an untrusted request reached the agent listener")
		}
	}
	name := s.agent.session
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.waitBrowser(ctx, name, time.Second); err != context.Canceled {
		t.Fatal(err)
	}
	if s.agent.session == name || s.agent.waiting {
		t.Fatal("cancelled agent still attached")
	}
	s.Close()
	if _, err := os.Stat(s.agent.path); !os.IsNotExist(err) {
		t.Fatal("listener file survived shutdown")
	}
}

func TestBrowserWaitCLIUsesOriginatingPageAndKeepsListening(t *testing.T) {
	s, _ := testBrowserAgent(t)
	// Give the CLI the test companion's address without binding the live port.
	if s.agent.path != browserAgentPath(ExtensionPort) {
		if err := os.Link(s.agent.path, browserAgentPath(ExtensionPort)); err != nil {
			t.Fatal(err)
		}
	}
	a := browserPage(t, s, "owner/repo#11")
	b := browserPage(t, s, "owner/repo#12")
	t.Setenv("REVIEW_LENS_SESSION", b.session)
	name := asString(a.Hub.Status()["browserSession"])
	_, _ = a.Hub.Chat("question A", "agent", nil)
	if err := RunAgent([]string{"wait", "--browser", "--timeout", "1"}); err != nil {
		t.Fatal(err)
	}
	if a.Hub.Status()["queued"] != 0 || b.Hub.Status()["connected"] != true {
		t.Fatal("the default page stole the CLI acknowledgement or missed the connection")
	}
	_, _ = b.Hub.Chat("question B", "agent", nil)
	if err := RunAgent([]string{"wait", "--session", name, "--json", "--timeout", "1"}); err != nil {
		t.Fatal(err)
	}
	if b.Hub.Status()["queued"] != 0 {
		t.Fatal("the second PR was not acknowledged")
	}
	if err := RunAgent([]string{"wait", "--browser", "--session", "123"}); err == nil {
		t.Fatal("accepted ambiguous targets")
	}
	s.disconnect(name)
	if err := RunAgent([]string{"wait", "--session", name, "--timeout", "1"}); err == nil || !strings.Contains(err.Error(), "disconnected") {
		t.Fatal("old prompt did not stop", err)
	}
}
