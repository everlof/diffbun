package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type LensServer struct {
	HTTP           *http.Server
	Listener       net.Listener
	Hub            *Hub
	ExtensionFrame bool // the browser extension's own page
	pullRequest    bool
	browser        *ExtensionServer
	Seen           bool // the change was served before, so a tab of it may be open and reconnect
	sessionMu      sync.Mutex
	session        string
	closeOnce      sync.Once
	analysis       analysisCache
	comparison     atomic.Pointer[reviewComparison]
	stages         *progressiveServer // the frame and the stages, while a page is made in them
	building       atomic.Bool        // the page isn't made yet: only the stages, the chat's history and its status work
	ahead          func() (*GHConversation, error)
}

func SecretMatches(given, secret string) bool {
	return subtle.ConstantTimeCompare([]byte(given), []byte(secret)) == 1
}
func MakeServer(b *Built) (*LensServer, error) {
	if b.Args.ServeOrigin != "" {
		origin, err := ServeOrigin(b.Args.ServeOrigin)
		if err != nil {
			return nil, err
		}
		b.Args.ServeOrigin = origin
	}
	id := ReviewID(b.Source)
	listener, addr, seen, err := claimAddress(id, b.Args.Port, b.Args.Aside)
	if err != nil {
		return nil, err
	}
	hub, err := NewHub(NewJevChat(b.Source, b.Files, b.Args), listener.Addr().(*net.TCPAddr).Port, asString(asMap(b.Data["meta"])["title"]), b.Args.ServeOrigin)
	if err != nil {
		listener.Close()
		return nil, err
	}
	// The change's page keeps its token, so a tab left open from an earlier launch can reconnect to this server.
	if addr.Token != "" {
		hub.PageToken = addr.Token
	}
	hub.beside = LiveReview(id) != nil
	if err := keepAddress(id, hub); err != nil {
		listener.Close()
		return nil, err
	}
	hub.Restore(id)
	hub.Build = buildID(b.Data)
	hub.Threads = NewThreadStore(b.Source, b.Files)
	hub.Threads.mark = hub.mark()
	hub.Threads.publish = func(t *Thread, deleted bool) {
		hub.Publish(map[string]any{"type": "thread", "thread": t, "deleted": deleted})
	}
	if hub.Threads.CanFetchGitHub() && !b.Args.NoGH {
		go func() { _ = hub.RefreshGitHub() }()
		go hub.WatchGitHub(GitHubWatch, b.Source.Head)
	}
	data := make(map[string]any, len(b.Data))
	for k, v := range b.Data {
		data[k] = v
	}
	meta := cloneObject(asMap(b.Data["meta"]))
	meta["host"] = hub.pageHost()
	data["meta"] = meta
	page, err := RenderPage(data)
	if err != nil {
		listener.Close()
		return nil, err
	}
	hub.Page = string(page)
	server := &LensServer{Listener: listener, Hub: hub, Seen: seen, pullRequest: isPullRequest(b.Source)}
	server.HTTP = &http.Server{Handler: server, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 20}
	return server, nil
}

// A saved address by itself can be weeks old. Wait only for a connected tab.
func (s *LensServer) OpenWhenAlone() {
	var grace time.Duration
	if s.Seen && s.Hub.reconnect {
		grace = 2500 * time.Millisecond
	}
	if s.Hub.needsBrowser(grace) {
		_ = OpenBrowser(s.Hub.URL)
	}
}
func (s *LensServer) Run() error {
	err := s.HTTP.Serve(s.Listener)
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}
func (s *LensServer) Close() { s.closeWithin(3 * time.Second) }

// closeWithin stops the server, and gives the requests it's answering this long to finish. What the change keeps is
// then its next server's to write, which may be in this same process.
func (s *LensServer) closeWithin(grace time.Duration) {
	s.closeOnce.Do(func() {
		s.Hub.Close()
		s.Hub.Flush()
		// While it still has the port: once that is free, the change's next server writes its session to the same file.
		s.sessionMu.Lock()
		if s.session != "" {
			_ = os.Remove(s.session)
		}
		s.sessionMu.Unlock()
		ctx, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		_ = s.HTTP.Shutdown(ctx)
		_ = s.HTTP.Close()
		_ = s.Listener.Close()
		s.Hub.mu.Lock()
		threads := s.Hub.Threads
		s.Hub.mu.Unlock()
		if threads != nil {
			threads.Close()
		}
	})
}

// A PR lookup can finish after the companion has closed this report. Never
// recreate its session file after Close has removed it.
func (s *LensServer) saveSession(source *Source) error {
	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()
	select {
	case <-s.Hub.done:
		return errors.New("review closed")
	default:
	}
	var err error
	s.session, err = WriteSession(s.Hub, source)
	return err
}

func WriteSession(h *Hub, source *Source) (string, error) {
	info := map[string]any{"url": h.URL, "port": h.Port, "pid": os.Getpid(), "token": h.AgentToken, "title": h.TitleText(), "label": source.Label, "started": time.Now().Format(time.RFC3339), "review": h.Review, "owner": h.Owner, "frame": isPullRequest(source)}
	return writePrivateJSON(filepath.Join(CacheDir(), "serve"), strconv.Itoa(h.Port)+".json", info)
}

// writePrivateJSON writes a file that holds a token: only its owner can read it, and it appears whole.
func writePrivateJSON(folder, name string, info map[string]any) (string, error) {
	if err := os.MkdirAll(folder, 0700); err != nil {
		return "", err
	}
	if err := os.Chmod(folder, 0700); err != nil {
		return "", err
	}
	file, err := os.CreateTemp(folder, ".session-")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(0600); err == nil {
		err = json.NewEncoder(file).Encode(info)
	}
	closeErr := file.Close()
	if err != nil {
		return "", err
	}
	if closeErr != nil {
		return "", closeErr
	}
	path := filepath.Join(folder, name)
	if err = os.Rename(file.Name(), path); err != nil {
		return "", err
	}
	return path, nil
}
func Serve(b *Built) error {
	s, err := MakeServer(b)
	if err != nil {
		return err
	}
	defer s.Close()
	s.Hub.Owner = map[string]any{"kind": "serve", "pid": os.Getpid()}
	if os.Getenv("REVIEW_LENS_DETACHED") != "" {
		s.Hub.Owner["kind"] = "detached"
		s.Hub.onUpdate = relaunch(s.Hub, b.Argv, b.Args)
	}
	if os.Getenv(joinsEnv) == "1" {
		s.Hub.AgentJoins()
	}
	stopped := make(chan os.Signal, 1) // from before there is a session to take away again
	signal.Notify(stopped, stopSignals()...)
	defer signal.Stop(stopped)
	s.session, err = WriteSession(s.Hub, b.Source)
	if err != nil {
		return err
	}
	h := s.Hub
	fmt.Fprintf(os.Stderr, "review-lens: serving %s\n", h.URL)
	if h.ShareURL != "" {
		fmt.Fprintf(os.Stderr, "  Proxy address: %s (configure Tailscale Serve separately)\n", h.ShareURL)
	}
	fmt.Fprintln(os.Stderr, "  The reader writes to you in the page's chat, and you answer there and drive the page:")
	for _, step := range AgentSteps(h.Port, true) {
		fmt.Fprintln(os.Stderr, "    "+step)
	}
	if !h.Jev.Ready() {
		fmt.Fprintln(os.Stderr, "  Jev is off: set TYPESAFE_API_KEY to let it change the page and find lines.")
	}
	if log := os.Getenv("REVIEW_LENS_DETACHED"); log != "" {
		// Started for an agent in the background, where nobody presses Ctrl-C.
		fmt.Fprintln(os.Stderr, DetachedReady)
		go stopWhenIdle(s)
		if filepath.Dir(log) == filepath.Join(CacheDir(), "serve") {
			defer os.Remove(log)
		}
	} else {
		fmt.Fprintln(os.Stderr, "  Ctrl-C stops it too.")
	}
	if (b.Args.Open != nil && *b.Args.Open) || (b.Args.Open == nil && isTerminal()) {
		go s.OpenWhenAlone()
	}
	done := make(chan error, 1)
	go func() { done <- s.Run() }()
	select {
	case err = <-done:
	case <-stopped:
		s.Close()
		err = <-done
	}
	fmt.Fprintln(os.Stderr, "review-lens: stopped serving")
	return err
}
func stopWhenIdle(s *LensServer) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			if s.Hub.IdleFor() >= DetachedIdle {
				s.Close()
				return
			}
		case <-s.Hub.done:
			return
		}
	}
}
func OpenBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
func writeJSON(w http.ResponseWriter, status int, data any) {
	body, err := json.Marshal(data)
	if err != nil {
		status = 500
		body = []byte(`{"error":"could not encode response"}`)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
func serverError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]any{"error": err.Error()})
}
func readBody(w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	if r.ContentLength > 4<<20 {
		return nil, errors.New("the request is too big")
	}
	reader := http.MaxBytesReader(w, r.Body, 4<<20)
	defer reader.Close()
	dec := json.NewDecoder(reader)
	var value any
	if err := dec.Decode(&value); err != nil {
		if errors.Is(err, io.EOF) {
			return map[string]any{}, nil
		}
		return nil, fmt.Errorf("not JSON: %w", err)
	}
	body, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("expected a JSON object")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("expected one JSON object")
	}
	return body, nil
}
func boundedSeconds(v any, def, low, high float64) (time.Duration, error) {
	n := def
	if v != nil {
		switch x := v.(type) {
		case string:
			if x == "" {
				break
			}
			var err error
			n, err = strconv.ParseFloat(x, 64)
			if err != nil {
				return 0, errors.New("invalid timeout")
			}
		case float64:
			n = x
		case int:
			n = float64(x)
		case json.Number:
			var err error
			n, err = x.Float64()
			if err != nil {
				return 0, errors.New("invalid timeout")
			}
		default:
			return 0, errors.New("invalid timeout")
		}
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, errors.New("invalid timeout")
	}
	return time.Duration(min(high, max(low, n)) * float64(time.Second)), nil
}

// extensionAncestors lets the browser extension's page show the report in a frame, in Chrome and in Safari.
const extensionAncestors = "frame-ancestors chrome-extension: safari-web-extension:"

// framed says whether the extension's page may show this one: a page its own server made, or a pull request that
// another program serves while that server runs, since it sends the reader there.
func (s *LensServer) framed() bool { return s.ExtensionFrame || s.pullRequest && companionRuns() }

func companionRuns() bool {
	sessions, _ := filepath.Glob(filepath.Join(CacheDir(), "browser", "*.json"))
	return slices.ContainsFunc(sessions, func(path string) bool {
		s, err := readSession(path)
		return err == nil && ProcessAlive(asInt(s["pid"]))
	})
}

func reportHeaders(w http.ResponseWriter, extensionFrame bool) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if extensionFrame {
		w.Header().Set("Content-Security-Policy", extensionAncestors)
	} else {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
	}
}

func (s *LensServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := s.Hub
	host, origin := r.Host, r.Header.Get("Origin")
	if !h.Hosts[host] {
		serverError(w, 421, errors.New("unknown host"))
		return
	}
	building := s.building.Load()
	reader := h.LocalHosts[host] && r.Header.Get("Tailscale-User-Login") == "" // not someone who sees the page through a proxy
	settings := ""
	if r.URL.Path == "/" && reader {
		settings = settingsAttribute()
	}
	if s.stages != nil && r.Method == http.MethodGet && (origin == "" || h.Origins[origin]) && (isStagePath(r.URL.Path) || r.URL.Path == "/" && building) {
		s.stages.serve(w, r, reader && s.framed(), settings)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/agent/") {
		if !h.LocalHosts[host] || origin != "" || r.Header.Get("Tailscale-User-Login") != "" || !SecretMatches(r.Header.Get("Authorization"), "Bearer "+h.AgentToken) {
			serverError(w, 403, errors.New("only the agent may do that"))
			return
		}
		action := strings.TrimPrefix(r.URL.Path, "/agent/")
		if building && action != "next" && action != "status" && action != "history" && action != "ack" && action != "say" && action != "stop" {
			stillMaking(w)
			return
		}
		s.agent(w, r, action)
		return
	}
	if origin != "" && !h.Origins[origin] {
		serverError(w, 403, errors.New("requests from other sites aren't allowed"))
		return
	}
	if r.URL.Path == "/" && r.Method == http.MethodGet {
		reportHeaders(w, reader && s.framed())
		servePage(w, h.PageHTML(), settings)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		serverError(w, 404, errors.New("not found"))
		return
	}
	token := r.Header.Get("X-Lens-Token")
	if r.URL.Path == "/api/events" || r.URL.Path == "/api/state" && token == "" {
		// An event stream and a beacon can't send headers.
		token = r.URL.Query().Get("t")
	}
	if !SecretMatches(token, h.PageToken) {
		serverError(w, 403, errors.New("reload the page"))
		return
	}
	if r.URL.Path == "/api/events" && r.Method == http.MethodGet {
		s.events(w, r)
		return
	}
	if r.URL.Path == "/api/settings" && r.Method == http.MethodPost && reader {
		body, err := readBody(w, r)
		if err != nil {
			serverError(w, 400, err)
			return
		}
		if err := keepSettings(body); err != nil {
			serverError(w, 500, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	if building {
		stillMaking(w)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/api/disconnect" && s.browser != nil && h.LocalHosts[host] {
		body, err := readBody(w, r)
		if err != nil {
			serverError(w, 400, err)
			return
		}
		if !s.browser.disconnect(asString(body["session"])) {
			serverError(w, 409, errors.New("the browser agent has changed"))
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if r.Method == http.MethodPost && (r.URL.Path == "/api/chat" || r.URL.Path == "/api/reply") {
		body, err := readBody(w, r)
		if err != nil {
			serverError(w, 400, err)
			return
		}
		if r.URL.Path == "/api/reply" {
			h.Answer(asString(body["id"]), body["results"])
			writeJSON(w, 200, map[string]any{"ok": true})
			return
		}
		text := strings.TrimSpace(asString(body["text"]))
		if text == "" {
			serverError(w, 400, errors.New("nothing to send"))
			return
		}
		to := asString(body["to"])
		if to != "agent" && to != "jev" {
			to = "auto"
		}
		reply, err := h.Chat(chatTruncate(text, 8000), to, asMap(body["state"]))
		if err != nil {
			serverError(w, 409, err)
			return
		}
		writeJSON(w, 200, reply)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/api/update" {
		h.mu.Lock()
		update := h.onUpdate
		h.mu.Unlock()
		if update == nil {
			serverError(w, 409, errors.New("this page is served in a terminal: run review-lens there again to update it"))
			return
		}
		if err := update(); err != nil {
			serverError(w, 409, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodPost) && r.URL.Path == "/api/analysis/firmware" ||
		(r.Method == http.MethodGet && (r.URL.Path == "/api/analysis" || r.URL.Path == "/api/analysis/context" || r.URL.Path == "/api/analysis/symbols")) ||
		(r.Method == http.MethodPost && (r.URL.Path == "/api/analysis/run" || r.URL.Path == "/api/analysis/access")) {
		s.serveAnalysis(w, r)
		return
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodPost) && r.URL.Path == "/api/checkpoint" {
		s.checkpoint(w, r)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == "/api/since-review" {
		s.sinceReview(w)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/api/state" {
		body, err := readBody(w, r)
		if err != nil {
			serverError(w, 400, err)
			return
		}
		version, kept, err := h.SetPageState(body, asString(body["since"]))
		if err != nil {
			serverError(w, 500, err)
			return
		}
		reply := map[string]any{"version": version}
		if kept != nil {
			reply["state"] = kept
		}
		writeJSON(w, 200, reply)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/api/thread" {
		body, err := readBody(w, r)
		if err != nil {
			serverError(w, 400, err)
			return
		}
		reply, status, err := s.threadOp(body, h.ShareURL == "" && h.LocalHosts[r.Host] && r.Header.Get("Tailscale-User-Login") == "")
		if err != nil {
			serverError(w, status, err)
			return
		}
		writeJSON(w, 200, reply)
		return
	}
	serverError(w, 404, errors.New("not found"))
}

// threadOp is what the reader does in a thread: ask the agent, have it write a comment, draft one, delete what
// they or the agent said, or run an experiment again at the head.
func (s *LensServer) threadOp(body map[string]any, local bool) (map[string]any, int, error) {
	ts := s.Hub.Threads
	id, entry := asString(body["thread"]), asString(body["entry"])
	var anchor Anchor
	if id == "" {
		var err error
		if anchor, err = AnchorFrom(body["anchor"]); err != nil {
			return nil, 400, err
		}
	}
	switch op := asString(body["op"]); op {
	case "ask", "write":
		t, e, err := ts.Ask(id, anchor, asString(body["about"]), asString(body["text"]), op)
		if err != nil {
			return nil, 400, err
		}
		s.Hub.AskAgent(t, e, asMap(body["state"]))
		return map[string]any{"thread": t.ID, "entry": e.ID}, 0, nil
	case "draft":
		t, gone, _, err := ts.SetDraft(id, anchor, asString(body["text"]), "you", asBool(body["resolve"]))
		if err != nil {
			return nil, 400, err
		}
		return map[string]any{"thread": t.ID, "deleted": gone}, 0, nil
	case "delete":
		before, err := ts.Get(id)
		if err != nil {
			return nil, 409, err
		}
		t, gone, err := ts.Delete(id, entry)
		if err != nil {
			return nil, 409, err
		}
		// A question the reader took back isn't one for the agent any more.
		for _, e := range before.Entries {
			if e.Kind == "ask" && e.Waiting && t.entry(e.ID) == nil {
				s.Hub.Settle(e.Msg)
			}
		}
		return map[string]any{"thread": t.ID, "deleted": gone}, 0, nil
	case "rerun":
		if !local {
			t, err := ts.Get(id)
			if err == nil {
				if e := t.entry(entry); e != nil && e.Experiment != nil && e.Experiment.Probe != nil {
					return nil, 403, errors.New("this experiment requires a local review")
				}
			}
		}
		e, runs, _, err := ts.Rerun(id, entry)
		if err != nil {
			return nil, 409, err
		}
		return map[string]any{"thread": id, "entry": e.ID, "run": runs[0].ID}, 0, nil
	case "stop":
		if err := ts.Stop(id); err != nil {
			return nil, 409, err
		}
		return map[string]any{"thread": id}, 0, nil
	case "refresh":
		go s.Hub.RefreshChecks()
		if err := s.Hub.RefreshGitHub(); err != nil {
			return nil, 409, err
		}
		return map[string]any{"ok": true}, 0, nil
	case "merge":
		if !local {
			return nil, 403, errors.New("a pull request is merged from the computer that serves this page")
		}
		seen := asMap(body["seen"])
		if err := s.Hub.Merge(Merging{Method: asString(body["method"]), Title: asString(body["title"]), Body: asString(body["body"]), Seen: Pull{
			Status: asString(seen["status"]), Decision: asString(seen["decision"]), Threads: asBool(seen["threads"]), Checks: stringList(seen["checks"]),
		}}); err != nil {
			return nil, 409, err
		}
		return map[string]any{"ok": true}, 0, nil
	case "post":
		items := []PostItem{}
		for _, v := range asSlice(body["items"]) {
			m := asMap(v)
			items = append(items, PostItem{Thread: asString(m["thread"]), Body: asString(m["body"]), Resolve: asBool(m["resolve"])})
		}
		url, err := s.Hub.PostReview(asString(body["event"]), asString(body["summary"]), items)
		if err != nil && url == "" {
			return nil, 409, err
		}
		reply := map[string]any{"url": url}
		if err != nil {
			reply["warning"] = err.Error()
		}
		return reply, 0, nil
	default:
		return nil, 400, fmt.Errorf("no thread operation %q", op)
	}
}
func (s *LensServer) agent(w http.ResponseWriter, r *http.Request, action string) {
	h := s.Hub
	query := r.URL.Query()
	if r.Method == http.MethodGet {
		switch action {
		case "next":
			timeout, err := boundedSeconds(query.Get("timeout"), 50, 0, AgentWait.Seconds())
			if err != nil {
				serverError(w, 400, err)
				return
			}
			msgs := h.Take(r.Context(), timeout)
			reply := h.Status()
			reply["messages"] = msgs
			reply["url"] = h.URL
			reply["title"] = h.TitleText()
			writeJSON(w, 200, reply)
			return
		case "status":
			reply := h.Status()
			reply["url"] = h.URL
			reply["title"] = h.TitleText()
			writeJSON(w, 200, reply)
			return
		case "history":
			n := 50
			if text := query.Get("n"); text != "" {
				var err error
				n, err = strconv.Atoi(text)
				if err != nil {
					serverError(w, 400, errors.New("invalid history count"))
					return
				}
			}
			writeJSON(w, 200, map[string]any{"messages": h.History(n)})
			return
		case "threads", "thread":
			args := map[string]any{"state": query.Get("state"), "thread": query.Get("id"), "wait": query.Get("wait")}
			text, _, err := h.ThreadTool(r.Context(), action, args)
			if err != nil {
				serverError(w, 409, err)
				return
			}
			writeJSON(w, 200, map[string]any{"text": text})
			return
		}
	}
	if r.Method != http.MethodPost {
		serverError(w, 404, errors.New("not found"))
		return
	}
	body, err := readBody(w, r)
	if err != nil {
		serverError(w, 400, err)
		return
	}
	h.AgentActs()
	if ThreadTools[action] {
		text, msgs, err := h.ThreadTool(r.Context(), action, body)
		if err != nil {
			serverError(w, 409, err)
			return
		}
		h.Settle(msgs...)
		writeJSON(w, 200, map[string]any{"text": text})
		return
	}
	switch action {
	case "ack":
		h.Ack(asInt(body["id"]))
		writeJSON(w, 200, map[string]any{"ok": true})
	case "say":
		text := strings.TrimSpace(asString(body["text"]))
		if text == "" {
			serverError(w, 400, errors.New("nothing to say"))
			return
		}
		h.Post("agent", chatTruncate(text, 20000), nil)
		writeJSON(w, 200, map[string]any{"ok": true, "pages": h.Status()["pages"]})
	case "do":
		cmds, ok := body["cmds"].([]any)
		if !ok {
			cmds = []any{body["cmds"]}
		}
		timeout, err := boundedSeconds(body["timeout"], 30, 1, 120)
		if err != nil {
			serverError(w, 400, err)
			return
		}
		results, err := h.AskPage(r.Context(), cmds, "agent", timeout, asString(body["label"]))
		if err != nil {
			serverError(w, 409, err)
			return
		}
		writeJSON(w, 200, map[string]any{"results": results})
	case "find":
		question := strings.Join(strings.Fields(asString(body["question"])), " ")
		if question == "" {
			serverError(w, 400, errors.New("find needs a question"))
			return
		}
		paths, err := matchingChatPaths(h.Jev.Files, stringList(body["paths"]))
		if err != nil {
			serverError(w, 400, err)
			return
		}
		found, err := h.Find(question, paths, "agent", asString(body["name"]), body["only"] != false)
		if err != nil {
			serverError(w, 409, err)
			return
		}
		writeJSON(w, 200, found)
	case "stop":
		writeJSON(w, 200, map[string]any{"ok": true})
		go s.Close()
	default:
		serverError(w, 404, fmt.Errorf("no action %q", action))
	}
}
func (s *LensServer) events(w http.ResponseWriter, r *http.Request) {
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	q, hello := s.Hub.Subscribe()
	defer s.Hub.Unsubscribe(q)
	write := func(data []byte) bool {
		_ = controller.SetWriteDeadline(time.Now().Add(20 * time.Second))
		if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
			return false
		}
		return controller.Flush() == nil
	}
	// A tab whose server stops tries again every second: the next server of the change takes its place.
	_ = controller.SetWriteDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.WriteString(w, "retry: 1000\n\n"); err != nil {
		return
	}
	data, _ := json.Marshal(hello)
	if !write(data) {
		return
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case data, ok := <-q:
			if !ok || !write(data) {
				return
			}
		case <-heartbeat.C:
			event := s.Hub.Status()
			event["type"] = "status"
			data, _ := json.Marshal(event)
			if !write(data) {
				return
			}
		case <-r.Context().Done():
			return
		}
	}
}
func matchingChatPaths(files []*FileDiff, globs []string) ([]string, error) {
	if len(globs) == 0 {
		return nil, nil
	}
	paths := []string{}
	for _, f := range files {
		for _, g := range globs {
			if GlobMatch(f.Path, g) {
				paths = append(paths, f.Path)
				break
			}
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no file matches %s", strings.Join(globs, ", "))
	}
	return paths, nil
}

// ServeOrigin accepts one exact HTTPS reverse-proxy origin, never a URL path,
// user credentials, wildcard, or an origin that browsers normalize differently.
func ServeOrigin(value string) (string, error) {
	invalid := func() (string, error) {
		return "", errors.New("expected an HTTPS origin, such as https://review.example.ts.net")
	}
	if strings.ContainsAny(value, " \t\n\r*\\") {
		return invalid()
	}
	u, err := url.Parse(value)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery {
		return invalid()
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n <= 0 || n > 65535 {
			return invalid()
		}
	}
	if strings.HasSuffix(u.Host, ":") {
		return invalid()
	}
	return "https://" + strings.ToLower(u.Host), nil
}
