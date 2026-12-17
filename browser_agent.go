package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The extension companion has a single listener across its own pages. The
// session name is a public generation, not a credential. Only the CLI reads
// the private bearer token, kept outside the normal per-review session list.
// All mutable fields are protected by ExtensionServer.mu, taken before Hub.mu.
type browserAgent struct {
	token, path, session string
	changed              chan struct{}
	waiting              bool
	working              *Hub
	idle                 *time.Timer
}

func browserAgentPath(port int) string {
	return filepath.Join(CacheDir(), "browser", strconv.Itoa(port)+".json")
}

func browserSession() string {
	return "browser-" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

func isBrowserSession(name string) bool {
	id, ok := strings.CutPrefix(name, "browser-")
	if !ok {
		return false
	}
	_, err := strconv.ParseInt(id, 36, 64)
	return err == nil
}

func newBrowserAgent(addr *net.TCPAddr) (browserAgent, error) {
	token, err := randomToken(32, false)
	if err != nil {
		return browserAgent{}, err
	}
	file := browserAgentPath(addr.Port)
	path, err := writePrivateJSON(filepath.Dir(file), filepath.Base(file), map[string]any{
		"url": "http://" + addr.String() + "/", "token": token, "pid": os.Getpid(),
	})
	return browserAgent{token: token, path: path, session: browserSession(), changed: make(chan struct{})}, err
}

func (s *ExtensionServer) wakeAgentLocked() {
	close(s.agent.changed)
	s.agent.changed = make(chan struct{})
}

func (s *ExtensionServer) updateBrowserPageLocked(h *Hub) {
	a := &s.agent
	state := ""
	if a.working == h {
		state = "working"
	} else if a.waiting || a.idle != nil {
		state = "listening"
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.browserSession == a.session && h.browserState == state {
		return
	}
	h.browserSession, h.browserState = a.session, state
	h.toldAway = false
	h.publishStatusLocked()
}

func (s *ExtensionServer) publishBrowserAgentLocked() {
	for page := range s.pages {
		s.updateBrowserPageLocked(page.Hub)
	}
}

func (s *ExtensionServer) disconnect(session string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if session != s.agent.session || s.closed {
		return false
	}
	s.disconnectLocked()
	return true
}

func (s *ExtensionServer) disconnectLocked() {
	a := &s.agent
	if a.idle != nil {
		a.idle.Stop()
	}
	a.idle, a.working, a.waiting = nil, nil, false
	a.session = browserSession()
	s.wakeAgentLocked()
	s.publishBrowserAgentLocked()
}

// Do not consume any messages here. The CLI acknowledges only the originating
// page, after receiving its batch. Another PR can have the very same message IDs.
func (s *ExtensionServer) nextBrowserPageLocked() *Hub {
	var first *Hub
	var earliest float64
	for page := range s.pages {
		h := page.Hub
		h.mu.Lock()
		if !h.closed && h.waits == 0 && len(h.inbox) > 0 {
			at := asFloat(h.inbox[0]["at"])
			if first == nil || at < earliest {
				first, earliest = h, at
			}
		}
		h.mu.Unlock()
	}
	return first
}

func (s *ExtensionServer) waitForBrowserMessage(w http.ResponseWriter, r *http.Request) {
	a := &s.agent
	if r.Method != http.MethodGet || r.Header.Get("Origin") != "" || r.Header.Get("Tailscale-User-Login") != "" ||
		a.token == "" || !SecretMatches(r.Header.Get("Authorization"), "Bearer "+a.token) {
		serverError(w, 403, errors.New("only a local agent may listen to browser reviews"))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	timeout, err := boundedSeconds(r.URL.Query().Get("timeout"), 50, 0, AgentWait.Seconds())
	if err != nil {
		serverError(w, 400, err)
		return
	}
	reply, err := s.waitBrowser(r.Context(), r.URL.Query().Get("session"), timeout)
	if err != nil {
		serverError(w, 409, err)
		return
	}
	writeJSON(w, 200, reply)
}

var errBrowserDisconnected = errors.New("browser agent disconnected. Stop listening until the reader connects you again")

func (s *ExtensionServer) waitBrowser(ctx context.Context, requested string, timeout time.Duration) (map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a := &s.agent
	session := a.session
	if s.closed || requested != "" && requested != session {
		return nil, errBrowserDisconnected
	}
	if a.waiting {
		return nil, errors.New("an agent is already listening to browser reviews")
	}
	if a.idle != nil {
		a.idle.Stop()
	}
	a.waiting, a.working, a.idle = true, nil, nil
	s.publishBrowserAgentLocked()
	wait, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reply := map[string]any{"browserSession": session}
	for {
		if session != a.session {
			return nil, errBrowserDisconnected
		}
		if ctx.Err() != nil {
			s.disconnectLocked()
			return nil, ctx.Err()
		}
		if h := s.nextBrowserPageLocked(); h != nil {
			h.mu.Lock()
			if len(h.inbox) != 0 && !h.closed && h.waits == 0 {
				reply["messages"] = cloneMessages(h.inbox)
				reply["pr"], reply["port"], reply["url"], reply["title"] = h.browserPR, h.Port, h.URL, h.Title
				a.working = h
			}
			h.mu.Unlock()
			if a.working != nil {
				break
			}
		}
		if wait.Err() != nil {
			break
		}
		changed := a.changed
		s.mu.Unlock()
		select {
		case <-wait.Done():
		case <-changed:
		}
		s.mu.Lock()
	}
	s.pauseBrowserAgentLocked()
	return reply, nil
}

// Bridge successive long polls and the time the agent spends answering.
// An abandoned connection eventually drops even if its client crashed.
func (s *ExtensionServer) pauseBrowserAgentLocked() {
	a := &s.agent
	a.waiting = false
	grace := 90 * time.Second
	if a.working != nil {
		grace = 15 * time.Minute
	}
	var idle *time.Timer
	idle = time.AfterFunc(grace, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if a.idle == idle {
			s.disconnectLocked()
		}
	})
	a.idle = idle
	s.publishBrowserAgentLocked()
}
