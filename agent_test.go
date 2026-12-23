package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgentSessionChoosesNewestLiveProcess(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	folder := filepath.Join(CacheDir(), "serve")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	for i, s := range []map[string]any{{"pid": os.Getpid(), "title": "old"}, {"pid": os.Getpid(), "title": "new"}, {"pid": -1, "title": "dead"}} {
		path := filepath.Join(folder, string(rune('a'+i))+".json")
		raw, _ := json.Marshal(s)
		os.WriteFile(path, raw, 0600)
		stamp := time.Now().Add(time.Duration(i) * time.Second)
		os.Chtimes(path, stamp, stamp)
	}
	os.WriteFile(filepath.Join(folder, "broken.json"), []byte("broken"), 0600)
	session, err := FindSession("")
	if err != nil || session["title"] != "new" {
		t.Fatal(session, err)
	}
	t.Setenv("REVIEW_LENS_SESSION", filepath.Join(folder, "a.json"))
	session, err = FindSession("")
	if err != nil || session["title"] != "old" {
		t.Fatal(session, err)
	}
}

// With several reviews open, stop says which one it stopped, and status which others there are.
func TestPagesAreToldApart(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	served := map[string]map[string]any{
		"7718.json": {"pid": os.Getpid(), "token": "a", "title": "Retry\x1b[2J the request", "label": "PR #7", "url": "http://127.0.0.1:7718/"},
		"7719.json": {"pid": os.Getpid(), "token": "b", "title": "main...feature", "label": "main...feature", "url": "http://127.0.0.1:7719/"},
		"7720.json": {"pid": -1, "token": "c", "title": "Gone", "label": "PR #8", "url": "http://127.0.0.1:7720/"},
	}
	for name, session := range served {
		if _, err := writePrivateJSON(filepath.Join(CacheDir(), "serve"), name, session); err != nil {
			t.Fatal(err)
		}
	}
	others, _ := json.Marshal(otherPages(served["7719.json"]))
	if string(others) != `[{"title":"Retry[2J the request (PR #7)","url":"http://127.0.0.1:7718/"}]` {
		t.Fatal(string(others))
	}
	if name := pageName(served["7719.json"]); name != "main...feature" {
		t.Fatal(name)
	}
}

func TestAgentNeverSendsSessionTokenToRemoteOrRedirect(t *testing.T) {
	for _, remote := range []string{"https://127.0.0.1:80/", "http://example.com:80/", "http://user:pass@127.0.0.1:80/", "http://127.0.0.1/"} {
		_, err := AgentCall(context.Background(), map[string]any{"url": remote, "token": "test-secret"}, "GET", "/agent/status", nil, time.Second)
		if err == nil {
			t.Fatalf("accepted %s", remote)
		}
	}
	calls := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++; w.Write([]byte(`{}`)) }))
	defer target.Close()
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) }))
	defer redirect.Close()
	_, err := AgentCall(context.Background(), map[string]any{"url": redirect.URL, "token": "test-secret"}, "GET", "/agent/status", nil, time.Second)
	if err == nil || calls != 0 {
		t.Fatal("agent followed redirect")
	}
}
func TestAgentCLIParsingAndWaitTimeout(t *testing.T) {
	args, err := parseAgentArgs([]string{"--session", "a.json", "find", "hardcoded", "strings", "--path", "*.kt", "--path=*.swift", "--name", "Strings", "--mark"})
	if err != nil || args.session != "a.json" || strings.Join(args.pos, " ") != "hardcoded strings" || len(args.paths) != 2 || !args.flags["mark"] {
		t.Fatal(args, err)
	}
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	s := testServer(t, "")
	path, err := WriteSession(s.Hub, &Source{})
	if err != nil {
		t.Fatal(err)
	}
	s.session = path
	err = RunAgent([]string{"--session", path, "wait", "--timeout", "0.001"})
	exit, ok := err.(*AgentExitError)
	if !ok || exit.Code != 3 {
		t.Fatal(err)
	}
}
func TestAgentSessionByPortOrAddress(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	folder := filepath.Join(CacheDir(), "serve")
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "title": "on 7718"})
	os.WriteFile(filepath.Join(folder, "7718.json"), raw, 0600)
	for _, given := range []string{"7718", "http://127.0.0.1:7718/", "http://localhost:7718"} {
		session, err := FindSession(given)
		if err != nil || session["title"] != "on 7718" {
			t.Fatal(given, session, err)
		}
	}
	if _, err := FindSession("7719"); err == nil || !strings.Contains(err.Error(), "no review page is being served at 7719") {
		t.Fatal(err)
	}
	if SessionPath("a.json") != "a.json" {
		t.Fatal("a session file's path changed")
	}
	steps := strings.Join(AgentSteps(7718, true), "\n")
	for _, want := range []string{"review-lens wait --session 7718", "review-lens say --session 7718", "review-lens do --session 7718", "review-lens stop --session 7718"} {
		if !strings.Contains(steps, want) {
			t.Fatalf("missing %q in\n%s", want, steps)
		}
	}
}

func TestAgentTextMayStartWithADash(t *testing.T) {
	for _, argv := range [][]string{{"say", "- one\n- two"}, {"say", "-1 comes back"}, {"reply", "t3", "- the guard comes first"}, {"draft", "t3", "--- a/app/Repo.kt"}, {"say", "--no-gh is what you want"}} {
		a, err := parseAgentArgs(argv)
		if err != nil || a.pos[len(a.pos)-1] != argv[len(argv)-1] {
			t.Errorf("%q: %v", argv, err)
		}
	}
	for _, argv := range [][]string{{"say", "--sesion", "7717", "hi"}, {"say", "--text=hi"}, {"history", "-x"}, {"lines", "--path", "*.kt", "--path", "*.swift"}} {
		if _, err := parseAgentArgs(argv); err == nil {
			t.Errorf("%q: accepted", argv)
		}
	}
}
func TestAgentWaitWithoutTimeLooksOnce(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	s := testServer(t, "")
	path, err := WriteSession(s.Hub, &Source{})
	if err != nil {
		t.Fatal(err)
	}
	s.session = path
	done := make(chan error, 1)
	go func() { done <- RunAgent([]string{"wait", "--session", path, "--timeout", "0"}) }()
	select {
	case err := <-done:
		if exit, ok := err.(*AgentExitError); !ok || exit.Code != 3 {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("--timeout 0 waits for good")
	}
	_, _ = s.Hub.Chat("Is this safe?", "agent", nil)
	if err := RunAgent([]string{"wait", "--session", path, "--timeout", "0"}); err != nil || len(s.Hub.Queued()) != 0 {
		t.Fatal("a message that was there already:", err)
	}
}

// Update in the page, and launching the change again, put another server in the place of the one the agent listens to.
func TestAgentWaitGoesOnAtTheNextServer(t *testing.T) {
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
	done := make(chan error, 1)
	go func() { done <- RunAgent([]string{"wait", "--session", first.Hub.URL, "--timeout", "30"}) }()
	for deadline := time.Now().Add(5 * time.Second); first.Hub.Status()["agent"] != "listening"; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("nobody waits")
		}
	}
	second := serve()
	if !first.Hub.Closed() {
		t.Fatal("the first server didn't hand over")
	}
	_, _ = second.Hub.Chat("Are you still there?", "agent", nil)
	select {
	case err := <-done:
		if err != nil || len(second.Hub.Queued()) != 0 {
			t.Fatalf("the agent left with the first server: %v, queued %v", err, second.Hub.Queued())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the agent never heard of the second server")
	}
}
func TestAgentIsToldToAnswerTheChatToo(t *testing.T) {
	got := map[string]any{"url": "http://127.0.0.1:7718/", "title": "A change", "messages": []any{map[string]any{"text": "Hello"}, map[string]any{"text": "Why?", "thread": "t3"}}}
	text := describeAgent(got, map[string]any{"port": 7718})
	if !strings.Contains(text, "review-lens say --session 7718") || !strings.Contains(text, "review-lens reply t3 --session 7718") {
		t.Fatal(text)
	}
}

func TestRunRefusesAFileThatIsNoText(t *testing.T) {
	picture := filepath.Join(t.TempDir(), "logo.png")
	if err := os.WriteFile(picture, []byte("\x89PNG\r\n\x1a\n\x00"), 0600); err != nil {
		t.Fatal(err)
	}
	args, err := parseAgentArgs([]string{"run", "t1", "--file", "assets/logo.png=" + picture, "--", "make"})
	if err != nil {
		t.Fatal(err)
	}
	// JSON would carry it with its bytes replaced, and the run would test another file than the one named.
	if err := runThreadCommand(t.Context(), nil, args); err == nil || !strings.Contains(err.Error(), "logo.png isn't text") {
		t.Fatal(err)
	}
}

func TestSlowServerHasNotStopped(t *testing.T) {
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer slow.Close()
	defer close(release)
	_, err := AgentCall(t.Context(), map[string]any{"url": slow.URL, "token": "t"}, "GET", "/agent/status", nil, 50*time.Millisecond)
	var gone *AgentGone
	if err == nil || errors.As(err, &gone) || !strings.Contains(err.Error(), "didn't answer within") {
		t.Fatalf("%T %v", err, err)
	}
}
