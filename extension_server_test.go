package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type testExtensionListener struct{}

func (testExtensionListener) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (testExtensionListener) Close() error              { return nil }
func (testExtensionListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: ExtensionPort}
}

func TestExtensionServerRequestBoundary(t *testing.T) {
	s := &ExtensionServer{Listener: testExtensionListener{}, entries: map[string]*extensionEntry{}}
	origin := ExtensionOrigin
	request := func(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "http://127.0.0.1:7716"+path, strings.NewReader(body))
		for key, value := range headers {
			if key == "Host" {
				r.Host = value
			} else {
				r.Header.Set(key, value)
			}
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	jsonHeaders := map[string]string{"Origin": origin, "Content-Type": "application/json", "X-Review-Lens-Extension": "1"}
	// Safari gives the extension a new address each time it starts, and sends it in lower case.
	safari := "safari-web-extension://3f2504e0-4f89-41d3-9a0c-0305e82c3301"
	safariJSON := map[string]string{"Origin": safari, "Content-Type": "application/json", "X-Review-Lens-Extension": "1"}
	for _, tc := range []struct {
		name, method, path, body string
		headers                  map[string]string
		want                     int
	}{
		{"wrong host", "POST", "/open", `{}`, map[string]string{"Host": "evil.example", "Origin": origin}, 421},
		{"website", "POST", "/open", `{}`, map[string]string{"Origin": "https://github.com"}, 403},
		{"no origin", "POST", "/open", `{}`, nil, 403},
		{"simple form", "POST", "/open", `{}`, map[string]string{"Origin": origin}, 405},
		{"invalid PR", "POST", "/open", `{"pr":"main"}`, jsonHeaders, 400},
		{"unknown field", "POST", "/open", `{"pr":"a/b#1","extra":1}`, jsonHeaders, 400},
		{"two objects", "POST", "/open", `{"pr":"a/b#1"} {}`, jsonHeaders, 400},
		{"wrong path", "POST", "/other", `{}`, jsonHeaders, 404},
		{"preflight", "OPTIONS", "/open", "", map[string]string{"Origin": origin}, 204},
		{"Safari preflight", "OPTIONS", "/open", "", map[string]string{"Origin": safari}, 204},
		{"Safari request", "POST", "/open", `{"pr":"main"}`, safariJSON, 400},
		{"Safari without an address", "OPTIONS", "/open", "", map[string]string{"Origin": "safari-web-extension://"}, 403},
		{"another Chrome extension", "OPTIONS", "/open", "", map[string]string{"Origin": "chrome-extension://abcdefghijklmnopabcdefghijklmnop"}, 403},
		{"Firefox extension", "OPTIONS", "/open", "", map[string]string{"Origin": "moz-extension://3f2504e0-4f89-41d3-9a0c-0305e82c3301"}, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := request(tc.method, tc.path, tc.body, tc.headers)
			if w.Code != tc.want {
				t.Fatalf("got %d: %s", w.Code, w.Body.String())
			}
			if tc.want == 204 && w.Header().Get("Access-Control-Allow-Origin") != tc.headers["Origin"] {
				t.Fatal("preflight did not allow the extension")
			}
		})
	}
}

func TestExtensionReportCanBeFramedOnlyByExtension(t *testing.T) {
	s := testServer(t, "")
	s.ExtensionFrame = true
	w := serverRequest(t, s, http.MethodGet, "/", "", nil)
	if w.Code != 200 || w.Header().Get("X-Frame-Options") != "" || w.Header().Get("Content-Security-Policy") != "frame-ancestors chrome-extension: safari-web-extension:" {
		t.Fatal(w.Code, w.Header())
	}
}

func TestExtensionShowsReviewBeforeGitHubReturns(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("REVIEW_LENS_ROOTS", t.TempDir())
	t.Setenv("TYPESAFE_API_KEY", "")
	bin := sourceGHFixture(t, sourceFixture(t))
	if err := os.Rename(filepath.Join(bin, "gh"), filepath.Join(bin, "fixture")); err != nil {
		t.Fatal(err)
	}
	// Hold the metadata lookup until the frame is visible, with a bound in
	// case /open regresses to waiting for the entire build.
	script := `#!/bin/sh
if [ "$2" = view ]; then
  for i in $(seq 1 200); do
    [ -f "$SOURCE_GH_FIXTURE/continue" ] && exec "$SOURCE_GH_FIXTURE/fixture" "$@"
    sleep 0.02
  done
  exit 1
fi
exec "$SOURCE_GH_FIXTURE/fixture" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	s, err := NewExtensionServer(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	const ref = "acme/mobile-app#1"
	url, err := s.open(context.Background(), ref)
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	entry := s.entries[ref]
	s.mu.Unlock()
	if entry == nil {
		t.Fatal("opening the review waited for GitHub")
	}
	page := entry.server
	frame := serverRequest(t, page, "GET", "/", "", nil)
	if frame.Code != 200 || !strings.Contains(frame.Body.String(), `class="loading"`) || frame.Header().Get("Content-Security-Policy") != "frame-ancestors chrome-extension: safari-web-extension:" || frame.Header().Get("X-Frame-Options") != "" {
		t.Fatal("extension cannot show the loading frame")
	}
	if second, err := s.open(context.Background(), ref); err != nil || second != url {
		t.Fatal("concurrent opens should share the pending build")
	}
	sourceWrite(t, bin, "continue", "")
	select {
	case <-page.stages.pageReady:
	case <-time.After(10 * time.Second):
		t.Fatal("report never became ready")
	}
	if page.stages.pageErr != nil || page.building.Load() || !strings.Contains(string(page.stages.page), "Load safely") {
		t.Fatal("did not receive the interactive report", page.stages.pageErr)
	}
	select {
	case <-page.stages.ready:
	case <-time.After(10 * time.Second):
		t.Fatal("commit attribution never arrived")
	}
	if page.stages.resultErr != nil {
		t.Fatal(page.stages.resultErr)
	}
}

// A pull request opened again gets a fresh page at the address it had, where the browser keeps what the reader folded.
func TestExtensionServerOpensFreshReports(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("TYPESAFE_API_KEY", "")
	s, err := NewExtensionServer(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	builds := 0
	s.build = func(args []string) (*Built, error) {
		if strings.Join(args, " ") != "owner/repo#12 --no-open --serve" {
			return nil, fmt.Errorf("unexpected build args: %v", args)
		}
		a, err := ParseArgs(nil)
		if err != nil {
			return nil, err
		}
		builds++
		return &Built{Source: &Source{Label: "PR 12"}, Args: a,
			Data: map[string]any{"meta": map[string]any{"title": fmt.Sprintf("Build %d", builds)}, "files": []any{}, "types": map[string]any{}}}, nil
	}
	go func() { _ = s.HTTP.Serve(s.Listener) }()
	client := &http.Client{Timeout: 5 * time.Second}
	open := func() (string, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://"+s.Listener.Addr().String()+"/open", strings.NewReader(`{"pr":"owner/repo#12"}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Origin", ExtensionOrigin)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Review-Lens-Extension", "1")
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatalf("open returned %d", response.StatusCode)
		}
		var result struct {
			URL string `json:"url"`
		}
		if err := json.NewDecoder(response.Body).Decode(&result); err != nil {
			t.Fatal(err)
		}
		page, err := client.Get(result.URL)
		if err != nil {
			t.Fatal(err)
		}
		defer page.Body.Close()
		if page.StatusCode != 200 || page.Header.Get("Content-Security-Policy") != "frame-ancestors chrome-extension: safari-web-extension:" {
			t.Fatal(page.StatusCode, page.Header)
		}
		body, err := io.ReadAll(page.Body)
		if err != nil {
			t.Fatal(err)
		}
		return result.URL, string(body)
	}
	first, _ := open()
	second, body := open()
	if first != second {
		t.Fatalf("a PR should keep its address: %s, then %s", first, second)
	}
	if !strings.Contains(body, "Build 2") {
		t.Fatal("reopening a PR should build a fresh report")
	}
	if len(s.pages) != 1 {
		t.Fatalf("the earlier report should be closed, %d are open", len(s.pages))
	}
	s.reap(time.Now().Add(31 * time.Minute))
	if len(s.pages) != 0 {
		t.Fatal("unused reports should be closed")
	}
}

// companionPages is a companion whose pages are served where a change is served first, as the installed one does.
func companionPages(t *testing.T) *ExtensionServer {
	t.Helper()
	s, _ := testBrowserAgent(t)
	build := s.build
	s.build = func(args []string) (*Built, error) {
		b, err := build(args)
		b.Args.Port = nil
		return b, err
	}
	return s
}

func TestExtensionPassesAReviewToItsNextPage(t *testing.T) {
	s := companionPages(t)
	first := browserPage(t, s, "owner/repo#1")
	_, _ = first.Hub.Chat("Is this safe?", "agent", nil)
	got, err := s.waitBrowser(t.Context(), "", 0)
	questions, _ := got["messages"].([]map[string]any)
	if err != nil || len(questions) != 1 {
		t.Fatal("the agent didn't get the question", err)
	}

	// The reader reloads the tab while the agent is at work.
	second := browserPage(t, s, "owner/repo#1")
	if second == first || second.Hub.URL != first.Hub.URL {
		t.Fatalf("expected a fresh page at %s, got %s", first.Hub.URL, second.Hub.URL)
	}
	if st := second.Hub.Status(); st["agent"] != "working" || st["queued"] != 1 {
		t.Fatalf("the agent's work didn't come along: %v", st)
	}
	session, err := FindSession(strconv.Itoa(asInt(got["port"])))
	if err != nil {
		t.Fatal(err)
	}
	for action, body := range map[string]map[string]any{"ack": {"id": questions[0]["id"]}, "say": {"text": "Yes, it is."}} {
		if _, err := AgentCall(t.Context(), session, "POST", "/agent/"+action, body, time.Second); err != nil {
			t.Fatalf("the agent can't %s on the page it was asked on: %v", action, err)
		}
	}
	history := second.Hub.History(10)
	if second.Hub.Status()["queued"] != 0 || history[0]["text"] != "Is this safe?" || history[len(history)-1]["text"] != "Yes, it is." {
		t.Fatalf("the chat didn't go on: %v", history)
	}

	// What the closed page still hears doesn't replace what its successor keeps.
	second.Hub.Flush()
	if _, _, err := second.Hub.Threads.Ask("", Anchor{}, "", "Why a retry?", "ask"); err != nil {
		t.Fatal(err)
	}
	first.Hub.Post("lens", "Too late", nil)
	_, _, _ = first.Hub.Threads.Ask("", Anchor{}, "", "Too late", "ask")
	time.Sleep(400 * time.Millisecond)
	for name, says := range map[string]string{"chat.json": "Yes, it is.", "threads.json": "Why a retry?"} {
		kept, err := os.ReadFile(filepath.Join(reviewHome(second.Hub.Review), name))
		if err != nil || !strings.Contains(string(kept), says) || strings.Contains(string(kept), "Too late") {
			t.Fatalf("the closed page wrote over %s: %s (%v)", name, kept, err)
		}
	}
}

func TestExtensionLeavesAnotherServerItsAddress(t *testing.T) {
	s := companionPages(t)
	id := ReviewID(&Source{Key: "owner/repo#1"})
	theirs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("opening a PR in the browser asked another program's server to %s", r.URL.Path)
	}))
	defer theirs.Close()
	address := reviewAddress{Port: theirs.Listener.Addr().(*net.TCPAddr).Port, Token: "its tabs have this"}
	if err := saveReviewFile(id, "address.json", address); err != nil {
		t.Fatal(err)
	}
	// go test is as good a program as any: it runs as long as this does.
	if _, err := writePrivateJSON(filepath.Join(CacheDir(), "serve"), strconv.Itoa(address.Port)+".json",
		map[string]any{"url": theirs.URL + "/", "token": "t", "pid": os.Getppid(), "review": id, "port": address.Port}); err != nil {
		t.Fatal(err)
	}
	waiting := []map[string]any{{"id": 1, "from": "you", "text": "For the other server's agent"}}
	if err := saveReviewFile(id, "inbox.json", waiting); err != nil {
		t.Fatal(err)
	}
	page := browserPage(t, s, "owner/repo#1")
	if page.Hub.Review != id || page.Hub.Port == address.Port {
		t.Fatalf("review %s at %d", page.Hub.Review, page.Hub.Port)
	}
	if queued := page.Hub.Queued(); len(queued) != 0 {
		t.Fatalf("both agents would answer what waits at the other server: %v", queued)
	}
	_, _ = page.Hub.Chat("Is this safe?", "agent", nil)
	var kept reviewAddress
	if !loadReviewFile(id, "address.json", &kept) || kept != address {
		t.Fatalf("the change's address is the other server's: %+v", kept)
	}
	again := browserPage(t, s, "owner/repo#1")
	if again.Hub.Port != page.Hub.Port {
		t.Fatalf("a page beside another server should keep its address too: %d, then %d", page.Hub.Port, again.Hub.Port)
	}
	if queued := again.Hub.Messages(); len(queued) != 1 || queued[0]["text"] != "Is this safe?" {
		t.Fatalf("the page's own question should come along: %v", queued)
	}
	again.Hub.Flush()
	if !loadReviewFile(id, "inbox.json", &waiting) || len(waiting) != 1 || waiting[0]["text"] != "For the other server's agent" {
		t.Fatalf("the page wrote over what waits at the other server: %v", waiting)
	}
}

// Where an agent's own server has the pull request, the extension shows that page. A second one would have none of the
// agent's marks and chat. A server that nobody uses any more makes way for a new page.
func TestExtensionShowsThePageAnAgentServes(t *testing.T) {
	s := companionPages(t)
	t.Setenv("REVIEW_LENS_ROOTS", t.TempDir())
	const ref = "acme/mobile-app#7"
	source, _ := stagedPRIdentity(&Args{Sources: []string{ref}})
	built := func([]string) (*Built, error) {
		b := reviewBuilt(t)
		b.Source = source
		return b, nil
	}
	s.build = built
	b, _ := built(nil)
	theirs, err := MakeServer(b)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(theirs.Close)
	go func() { _ = theirs.Run() }()
	served := func(kind string) {
		t.Helper()
		theirs.Hub.Owner = map[string]any{"kind": kind}
		file, err := WriteSession(theirs.Hub, source)
		if err != nil {
			t.Fatal(err)
		}
		session, err := readSession(file)
		if err != nil {
			t.Fatal(err)
		}
		session["pid"] = os.Getppid() // go test is as good another program as any
		if _, err := writePrivateJSON(filepath.Dir(file), filepath.Base(file), session); err != nil {
			t.Fatal(err)
		}
	}
	shows := func(who string) {
		t.Helper()
		if url, err := s.open(t.Context(), ref); err != nil || url != theirs.Hub.URL || len(s.pages) != 0 {
			t.Fatalf("%s: %s, not %s (%v)", who, url, theirs.Hub.URL, err)
		}
	}
	served("mcp")
	shows("an agent's MCP server")
	if w := serverRequest(t, theirs, "GET", "/", "", nil); w.Header().Get("Content-Security-Policy") != extensionAncestors || w.Header().Get("X-Frame-Options") != "" {
		t.Fatal("the extension can't show the page:", w.Header())
	}

	served("detached")
	tab, _ := theirs.Hub.Subscribe()
	shows("a page that somebody looks at")
	theirs.Hub.Unsubscribe(tab)
	theirs.Hub.AgentActs()
	theirs.Hub.mu.Lock()
	theirs.Hub.agent = "working"
	theirs.Hub.mu.Unlock()
	shows("an agent at work")
	theirs.Hub.mu.Lock()
	theirs.Hub.agent = "none"
	theirs.Hub.mu.Unlock()
	url, err := s.open(t.Context(), ref)
	if err != nil || url != theirs.Hub.URL || len(s.pages) != 1 {
		t.Fatalf("a new page at the same address: %s (%v), %d pages", url, err, len(s.pages))
	}
	select {
	case <-theirs.Hub.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the server that nobody uses goes on")
	}
}

func TestOnlyAPullRequestIsFramedForTheExtension(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	page := &LensServer{pullRequest: true}
	if page.framed() {
		t.Fatal("nobody frames a page while the extension's server isn't running")
	}
	s, err := NewExtensionServer(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !page.framed() || (&LensServer{}).framed() {
		t.Fatal("the extension shows pull requests and nothing else")
	}
	s.Close()
	if page.framed() {
		t.Fatal("the extension's server has gone")
	}
}

// Update in the page reads the new commits, then opens the pull request again in its place.
func TestExtensionUpdatesAPRInItsPlace(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("REVIEW_LENS_ROOTS", t.TempDir())
	t.Setenv("TYPESAFE_API_KEY", "")
	bin := sourceGHFixture(t, sourceFixture(t))
	s, err := NewExtensionServer(nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	const ref = "acme/mobile-app#1"
	loaded := func(before *LensServer) *LensServer {
		t.Helper()
		for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			s.mu.Lock()
			building := s.entries[ref] != nil
			var page *LensServer
			for p := range s.pages {
				page = p
			}
			s.mu.Unlock()
			if page != nil && page != before && !building {
				return page
			}
		}
		t.Fatal("the page never came")
		return nil
	}
	if _, err := s.open(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	first := loaded(nil)
	update := func() *httptest.ResponseRecorder {
		return serverRequest(t, first, "POST", "/api/update", "{}", map[string]string{"X-Lens-Token": first.Hub.PageToken})
	}

	pr, err := os.ReadFile(filepath.Join(bin, "pr.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(bin, "pr.json")); err != nil {
		t.Fatal(err)
	}
	if w := update(); w.Code != 409 || !strings.Contains(w.Body.String(), "error") {
		t.Fatalf("a PR that can't be read can't be updated: %d %s", w.Code, w.Body)
	}
	if loaded(nil) != first || !strings.Contains(first.Hub.PageHTML(), "Load safely") {
		t.Fatal("the page that works should stay")
	}

	sourceWrite(t, bin, "pr.json", strings.Replace(string(pr), "Load safely", "Load safely, again", 1))
	if w := update(); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	second := loaded(first)
	if second.Hub.URL != first.Hub.URL || !strings.Contains(second.Hub.PageHTML(), "Load safely, again") {
		t.Fatalf("expected the newest version at %s, got %s", first.Hub.URL, second.Hub.URL)
	}
}

func TestExtensionServerTakesOptionsWithTheirValue(t *testing.T) {
	// The wrong option at the end keeps it from starting, and is the one it should name.
	for _, argv := range [][]string{{"--jev", "--jev-model=fast", "--wrong"}, {"--ai", "--ai-model", "large", "--ai-effort=high", "--wrong"}} {
		if err := RunExtensionServer(argv); err == nil || !strings.Contains(err.Error(), "--wrong") {
			t.Fatalf("%v: %v", argv, err)
		}
	}
	for _, argv := range [][]string{{"--ai-model"}, {"--jev=yes"}} {
		if err := RunExtensionServer(argv); err == nil || !strings.Contains(err.Error(), strings.TrimSuffix(argv[0], "=yes")) {
			t.Fatalf("%v: %v", argv, err)
		}
	}
}
