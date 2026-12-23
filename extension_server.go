package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"time"
)

const ExtensionPort = 7716

// The Chrome extension's ID comes from the key in its manifest. Safari gives the extension an address of its own, a new
// one each time it starts, so from Safari it is known only by the scheme.
const ExtensionOrigin = "chrome-extension://oapemilbnnlfkmoipbcljnffpjhmjbdi"
const safariExtensionScheme = "safari-web-extension://"

// fromExtension says whether a request comes from the browser extension's own pages, in Chrome or in Safari. A website
// can't send either origin.
func fromExtension(origin string) bool {
	id, safari := strings.CutPrefix(origin, safariExtensionScheme)
	return origin == ExtensionOrigin || safari && id != ""
}

type extensionEntry struct {
	ready  chan struct{}
	server *LensServer
	err    error
}

type ExtensionServer struct {
	HTTP     *http.Server
	Listener net.Listener
	mu       sync.Mutex
	entries  map[string]*extensionEntry
	pages    map[*LensServer]time.Time
	agent    browserAgent
	options  []string
	closed   bool
	build    func([]string) (*Built, error)
}

func NewExtensionServer(options []string, port int) (*ExtensionServer, error) {
	listener, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	s := &ExtensionServer{Listener: listener, entries: map[string]*extensionEntry{}, pages: map[*LensServer]time.Time{}, options: options}
	s.agent, err = newBrowserAgent(listener.Addr().(*net.TCPAddr))
	if err != nil {
		listener.Close()
		return nil, err
	}
	// Provider scoring needs the complete diff before it can render a report.
	if len(options) != 0 {
		s.build = func(args []string) (*Built, error) { return BuildWithOutput(args, os.Stderr) }
	}
	s.HTTP = &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 20}
	return s, nil
}

func (s *ExtensionServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != s.Listener.Addr().String() {
		serverError(w, 421, errors.New("unknown host"))
		return
	}
	origin := r.Header.Get("Origin")
	if r.URL.Path == "/agent/next" {
		s.waitForBrowserMessage(w, r)
		return
	}
	if !fromExtension(origin) {
		serverError(w, 403, errors.New("only the browser extension may open reports"))
		return
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Vary", "Origin")
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path != "/open" {
		serverError(w, 404, errors.New("not found"))
		return
	}
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "POST")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Review-Lens-Extension")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost || r.Header.Get("X-Review-Lens-Extension") != "1" || !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		serverError(w, 405, errors.New("expected an extension JSON request"))
		return
	}
	defer r.Body.Close()
	var request struct {
		PR string `json:"pr"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		serverError(w, 400, err)
		return
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		serverError(w, 400, errors.New("expected one JSON object"))
		return
	}
	target := PRTarget(request.PR)
	if target == nil || target[0] == "" || target[1] == "" || target[2] == "" {
		serverError(w, 400, errors.New("expected owner/repo#number"))
		return
	}
	ref := target[0] + "/" + target[1] + "#" + target[2]
	url, err := s.open(r.Context(), ref)
	if err != nil {
		serverError(w, 500, err)
		return
	}
	writeJSON(w, 200, map[string]string{"url": url})
}

func (s *ExtensionServer) open(ctx context.Context, ref string) (string, error) {
	if url := servedByOthers(ctx, ref); url != "" {
		return url, nil
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return "", errors.New("extension server stopped")
	}
	entry := s.entries[ref]
	if entry != nil {
		s.mu.Unlock()
		select {
		case <-entry.ready:
			if entry.err != nil {
				return "", entry.err
			}
			return entry.server.Hub.URL, nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	entry = &extensionEntry{ready: make(chan struct{})}
	s.entries[ref] = entry
	s.mu.Unlock()

	args := append([]string{ref, "--no-open", "--serve"}, s.options...)
	page, load, err := s.prepare(args)
	s.mu.Lock()
	if err == nil && s.closed {
		err = errors.New("extension server stopped")
	}
	entry.server, entry.err = page, err
	if err == nil {
		page.ExtensionFrame = true
		page.browser = s
		page.Hub.browserPR = ref
		page.Hub.SetOnAgentMessage(func(map[string]any) {
			s.mu.Lock()
			s.wakeAgentLocked()
			s.mu.Unlock()
		})
		page.Hub.mu.Lock()
		page.Hub.onUpdate = func() error { return s.update(page.Hub, ref) }
		page.Hub.mu.Unlock()
		s.updateBrowserPageLocked(page.Hub)
		s.pages[page] = time.Now()
		s.wakeAgentLocked() // it may have questions from the page before it
		go func() { _ = page.Run() }()
	}
	if err != nil || load == nil {
		delete(s.entries, ref)
	}
	close(entry.ready)
	s.mu.Unlock()
	if err != nil {
		if page != nil {
			page.Close()
		}
		return "", err
	}
	if load != nil {
		// Share this address while a build is in flight. A later visit still
		// resolves the latest head, even when the previous build failed.
		go func() {
			err := load()
			s.mu.Lock()
			delete(s.entries, ref)
			s.mu.Unlock()
			if err != nil {
				page.stages.SetPage(nil, err)
			}
		}()
	}
	return page.Hub.URL, nil
}

func (s *ExtensionServer) prepare(args []string) (*LensServer, func() error, error) {
	if s.build != nil {
		built, err := s.build(args)
		if err != nil {
			return nil, nil, err
		}
		page, err := s.replace(ReviewID(built.Source), built.Args, func() (*LensServer, error) { return MakeServer(built) })
		if err == nil {
			err = page.saveSession(built.Source)
		}
		return page, nil, err
	}
	a, err := ParseArgs(args)
	if err != nil {
		return nil, nil, err
	}
	a.Log = os.Stderr
	source, loadPR := stagedPRIdentity(a)
	if loadPR == nil {
		return nil, nil, errors.New("could not identify the pull request")
	}
	page, err := s.replace(ReviewID(source), a, func() (*LensServer, error) { return newStagedServer(source, a) })
	if err != nil {
		return nil, nil, err
	}
	return page, func() error { return page.loadStages(source, a, loadPR) }, nil
}

// servedByOthers is the pull request's page at a server of another program, such as an agent's own. The reader goes on
// there, with that agent, its marks and the chat, which a page made here would lack. A server left behind, which nobody
// looks at and no agent listens to, makes way for a page with the newest commits instead.
func servedByOthers(ctx context.Context, ref string) string {
	a, err := ParseArgs([]string{ref})
	if err != nil {
		return ""
	}
	source, _ := stagedPRIdentity(a)
	if source == nil {
		return ""
	}
	live := LiveReview(ReviewID(source))
	if live == nil || asInt(live["pid"]) == os.Getpid() || !asBool(live["frame"]) {
		return ""
	}
	if leftBehind(live) {
		status, err := AgentCall(ctx, live, "GET", "/agent/status", nil, 2*time.Second)
		if agent := asString(status["agent"]); err != nil || asInt(status["pages"]) == 0 && (agent == "away" || agent == "none") {
			return ""
		}
	}
	return asString(live["url"])
}

// leftBehind says whether a server may be nobody's: it has a process of its own, and can show its page here.
func leftBehind(live map[string]any) bool {
	return asBool(live["frame"]) && asString(asMap(live["owner"])["kind"]) == "detached"
}

// replace makes a change's page in the place of the one it has here, at the same address: there the browser has what
// the reader folded and where they were, other tabs of the change reconnect, and the agent answers. The questions no
// agent has read go along. A server in another program that is still used, or too old to show its page here, keeps the
// address, and this page gets another.
func (s *ExtensionServer) replace(id string, a *Args, build func() (*LensServer, error)) (*LensServer, error) {
	s.mu.Lock()
	var before []*LensServer
	for page := range s.pages {
		if page.Hub.Review == id {
			delete(s.pages, page)
			before = append(before, page)
		}
	}
	s.mu.Unlock()
	for _, page := range before {
		page.closeWithin(300 * time.Millisecond)
	}
	live := LiveReview(id)
	a.Aside = live != nil && asInt(live["pid"]) != os.Getpid() && !leftBehind(live)
	page, err := build()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, was := range before {
		if was.Hub.beside && !page.Hub.beside { // they're kept apart from the change's own
			page.Hub.inbox = append(page.Hub.inbox, was.Hub.Messages()...)
		}
		if s.agent.working == was.Hub {
			s.agent.working = page.Hub
		}
	}
	return page, nil
}

// update opens the pull request again, in the place of the page that asked. It reads the new commits first, so when it
// can't, that page stays and says why.
func (s *ExtensionServer) update(h *Hub, ref string) error {
	a, err := ParseArgs([]string{ref})
	if err != nil {
		return err
	}
	a.Log = os.Stderr
	_, loadPR := stagedPRIdentity(a)
	if loadPR == nil {
		return errors.New("could not identify the pull request")
	}
	if _, err := loadPR(); err != nil {
		return err
	}
	go func() {
		if _, err := s.open(context.Background(), ref); err != nil {
			fmt.Fprintln(os.Stderr, "review-lens: couldn't make the page again:", err)
			h.UpdateFailed(err)
		}
	}()
	return nil
}

func (s *ExtensionServer) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.disconnectLocked()
	_ = os.Remove(s.agent.path)
	pages := make([]*LensServer, 0, len(s.pages))
	for page := range s.pages {
		pages = append(pages, page)
	}
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = s.HTTP.Shutdown(ctx)
	_ = s.Listener.Close()
	for _, page := range pages {
		page.Close()
	}
}

func (s *ExtensionServer) reap(now time.Time) {
	s.mu.Lock()
	var idle []*LensServer
	for page, lastSeen := range s.pages {
		if asInt(page.Hub.Status()["pages"]) > 0 {
			s.pages[page] = now
		} else if now.Sub(lastSeen) > 30*time.Minute {
			delete(s.pages, page)
			idle = append(idle, page)
		}
	}
	s.mu.Unlock()
	for _, page := range idle {
		page.Close()
	}
}

func RunExtensionServer(argv []string) error {
	for i := 0; i < len(argv); i++ {
		name, _, inline := strings.Cut(argv[i], "=")
		switch name {
		case "--help", "-h":
			fmt.Println("usage: review-lens extension-server [--jev|--ai] [--jev-model MODEL] [--ai-model MODEL] [--ai-effort LEVEL]")
			return nil
		case "--jev", "--ai":
			if inline {
				return fmt.Errorf("%s takes no value", name)
			}
		case "--jev-model", "--ai-model", "--ai-effort":
			if inline {
				break
			}
			i++
			if i >= len(argv) {
				return fmt.Errorf("%s needs a value", name)
			}
		default:
			return fmt.Errorf("unsupported extension-server option: %s", argv[i])
		}
	}
	s, err := NewExtensionServer(argv, ExtensionPort)
	if err != nil {
		return fmt.Errorf("extension server cannot listen on 127.0.0.1:%d: %w", ExtensionPort, err)
	}
	defer s.Close()
	reapStop := make(chan struct{})
	defer close(reapStop)
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				s.reap(now)
			case <-reapStop:
				return
			}
		}
	}()
	fmt.Fprintf(os.Stderr, "review-lens: extension server listening on 127.0.0.1:%d\n", ExtensionPort)
	stopped := make(chan os.Signal, 1)
	signal.Notify(stopped, stopSignals()...)
	defer signal.Stop(stopped)
	done := make(chan error, 1)
	go func() { done <- s.HTTP.Serve(s.Listener) }()
	select {
	case err = <-done:
	case <-stopped:
		s.Close()
		err = <-done
	}
	if errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}
