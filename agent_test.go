package main

import (
	"context"
	"encoding/json"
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
