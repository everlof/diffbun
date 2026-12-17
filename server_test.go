package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testServer(t *testing.T, origin string) *LensServer {
	t.Helper()
	args, err := ParseArgs([]string{"--port", "0"})
	if err != nil {
		t.Fatal(err)
	}
	args.ServeOrigin = origin
	built := &Built{Source: &Source{Label: "fixture"}, Args: args, Data: map[string]any{"meta": map[string]any{"title": "A change"}, "files": []any{}, "types": map[string]any{}}}
	s, err := MakeServer(built)
	if err != nil {
		t.Fatal(err)
	}
	s.Hub.Jev.Key = ""
	go func() { _ = s.Run() }()
	t.Cleanup(s.Close)
	return s
}
func serverRequest(t *testing.T, s *LensServer, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, s.Hub.URL+strings.TrimPrefix(path, "/"), strings.NewReader(body))
	for k, v := range headers {
		if k == "Host" {
			r.Host = v
		} else {
			r.Header.Set(k, v)
		}
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}
func TestServerAccessBoundaries(t *testing.T) {
	t.Setenv("TYPESAFE_API_KEY", "")
	s := testServer(t, "https://review.example.ts.net")
	h := s.Hub
	page := map[string]string{"Origin": strings.TrimSuffix(h.URL, "/"), "X-Lens-Token": h.PageToken}
	agent := map[string]string{"Authorization": "Bearer " + h.AgentToken}
	tests := []struct {
		name, method, path, body string
		headers                  map[string]string
		want                     int
	}{
		{"unknown host", "GET", "/", "", map[string]string{"Host": "evil.example"}, 421},
		{"foreign origin", "POST", "/api/chat", `{"text":"hello"}`, map[string]string{"Origin": "https://evil.example", "X-Lens-Token": h.PageToken}, 403},
		{"no page token", "POST", "/api/chat", `{"text":"hello"}`, nil, 403},
		{"wrong event token", "GET", "/api/events?t=wrong", "", nil, 403},
		{"no agent token", "GET", "/agent/status", "", nil, 403},
		{"browser cannot act as agent", "GET", "/agent/status", "", map[string]string{"Authorization": "Bearer " + h.AgentToken, "Origin": h.URL}, 403},
		{"proxy cannot act as agent", "GET", "/agent/status", "", map[string]string{"Authorization": "Bearer " + h.AgentToken, "Host": "review.example.ts.net"}, 403},
		{"tailscale identity cannot act as agent", "GET", "/agent/status", "", map[string]string{"Authorization": "Bearer " + h.AgentToken, "Tailscale-User-Login": "person@example.com"}, 403},
		{"agent status", "GET", "/agent/status", "", agent, 200},
		{"page chat", "POST", "/api/chat", `{"text":"hello","to":"agent"}`, page, 200},
		{"empty message", "POST", "/api/chat", `{"text":"  "}`, page, 400},
		{"malformed body", "POST", "/api/chat", `[1]`, page, 400},
		{"two JSON bodies", "POST", "/api/chat", `{} {}`, page, 400},
		{"wrong method", "GET", "/api/chat", "", page, 404},
		{"invalid wait", "GET", "/agent/next?timeout=NaN", "", agent, 400},
		{"invalid history", "GET", "/agent/history?n=oops", "", agent, 400},
		{"proxy page", "GET", "/", "", map[string]string{"Host": "review.example.ts.net", "Origin": "https://review.example.ts.net"}, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := serverRequest(t, s, tt.method, tt.path, tt.body, tt.headers)
			if w.Code != tt.want {
				t.Fatalf("%d: %s", w.Code, w.Body.String())
			}
		})
	}
	w := serverRequest(t, s, "GET", "/", "", nil)
	if strings.Contains(w.Body.String(), h.AgentToken) || !strings.Contains(w.Body.String(), h.PageToken) {
		t.Fatal("wrong tokens in page")
	}
	if w.Header().Get("X-Frame-Options") != "DENY" || w.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal(w.Header())
	}
}
func TestServerRejectsOversizeAndNonFiniteTimeout(t *testing.T) {
	s := testServer(t, "")
	r := httptest.NewRequest("POST", s.Hub.URL+"api/chat", strings.NewReader("{}"))
	r.Header.Set("X-Lens-Token", s.Hub.PageToken)
	r.ContentLength = 5 << 20
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatal(w.Code)
	}
	for _, v := range []any{"NaN", "+Inf", true} {
		if _, err := boundedSeconds(v, 30, 0, 120); err == nil {
			t.Fatalf("accepted %v", v)
		}
	}
	if d, err := boundedSeconds(.05, 30, 0, 120); err != nil || d != 50*time.Millisecond {
		t.Fatalf("numeric timeout: %v %v", d, err)
	}
}
func TestServeOriginExactValidation(t *testing.T) {
	for _, bad := range []string{"http://example.com", "https://*.example.com", "https://user:pass@example.com", "https://example.com/path", "https://example.com?x=1", "https://example.com#fragment", "https://example.com:0", "https://example.com:99999", "https://example.com:", "https://example.com\\evil", "https://example.com\n"} {
		if _, err := ServeOrigin(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	got, err := ServeOrigin("https://REVIEW.example.ts.net:8443/")
	if err != nil || got != "https://review.example.ts.net:8443" {
		t.Fatal(got, err)
	}
}
func TestServerSSEAndAgentRoundTrip(t *testing.T) {
	s := testServer(t, "")
	h := s.Hub
	client := &http.Client{Transport: agentTransport, Timeout: 3 * time.Second}
	response, err := client.Get(h.URL + "api/events?t=" + h.PageToken)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	scan := bufio.NewScanner(response.Body)
	events := make(chan map[string]any, 20)
	go func() {
		defer close(events)
		for scan.Scan() {
			if strings.HasPrefix(scan.Text(), "data: ") {
				var event map[string]any
				_ = json.Unmarshal([]byte(strings.TrimPrefix(scan.Text(), "data: ")), &event)
				events <- event
			}
		}
	}()
	next := func(kind string) map[string]any {
		t.Helper()
		for {
			select {
			case event := <-events:
				if event == nil {
					t.Fatal("closed stream")
				}
				if event["type"] == kind {
					return event
				}
			case <-time.After(time.Second):
				t.Fatal("event timeout")
			}
		}
	}
	if next("hello")["session"] != h.Session {
		t.Fatal("no session")
	}
	session := map[string]any{"url": h.URL, "token": h.AgentToken}
	result := make(chan map[string]any, 1)
	go func() {
		got, err := AgentCall(context.Background(), session, "POST", "/agent/do", map[string]any{"cmds": []any{map[string]any{"do": "state"}}}, 3*time.Second)
		if err != nil {
			result <- map[string]any{"error": err.Error()}
			return
		}
		result <- got
	}()
	cmd := next("do")
	reply, _ := json.Marshal(map[string]any{"id": cmd["id"], "results": []any{map[string]any{"ok": true, "state": map[string]any{"shown": 1}}}})
	r, _ := http.NewRequest("POST", h.URL+"api/reply", strings.NewReader(string(reply)))
	r.Header.Set("X-Lens-Token", h.PageToken)
	res, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if got := <-result; len(asSlice(got["results"])) != 1 {
		t.Fatal(got)
	}
	if _, err := AgentCall(context.Background(), session, "POST", "/agent/stop", map[string]any{}, time.Second); err != nil {
		t.Fatal(err)
	}
}
func TestSessionPermissionsAndCleanup(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	s := testServer(t, "")
	path, err := WriteSession(s.Hub, &Source{Label: "a"})
	if err != nil {
		t.Fatal(err)
	}
	s.session = path
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil || dir.Mode().Perm() != 0700 {
		t.Fatal(dir, err)
	}
	session, err := FindSession("")
	if err != nil || session["token"] != s.Hub.AgentToken {
		t.Fatal("could not find saved session")
	}
	s.Close()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("session was not cleaned")
	}
}
