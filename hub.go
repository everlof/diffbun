package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const ServePort = 7717
const AgentWait = 300 * time.Second

// Hub coordinates the browser, agent, and Jev. All mutable state belongs to mu.
// A closed notification channel wakes current waiters without consuming messages.
type Hub struct {
	Jev                                                        *JevChat
	Threads                                                    *ThreadStore
	Review, Build                                              string         // the change, and the version of its page
	reconnect                                                  bool           // a tab was connected when the previous server stopped
	Owner                                                      map[string]any // who serves it: an agent's MCP server, or a process of its own
	Port                                                       int
	Title, Page, PageToken, AgentToken, Session, URL, ShareURL string
	LocalHosts, Hosts, Origins                                 map[string]bool
	mu                                                         sync.Mutex
	history, inbox                                             []map[string]any
	streams                                                    map[chan []byte]bool
	replies                                                    map[string]chan []any
	changed                                                    chan struct{}
	done                                                       chan struct{}
	ids                                                        int
	waits                                                      int
	agent                                                      string
	browserPR, browserSession, browserState                    string
	agentAt, pageAt                                            time.Time
	toldAway, channel, closed                                  bool
	onAgentMessage                                             func(map[string]any)
	pageState                                                  map[string]any // the reader's notes and viewed files, kept with the change
	saving                                                     *time.Timer
	newHead                                                    string       // GitHub's head, when the pull request has commits the page lacks
	checks                                                     *Checks      // on the page's commit, once GitHub was read
	following                                                  atomic.Bool  // followPull is finding out the rest
	onUpdate                                                   func() error // makes the page again with the pull request's newest commits
}

func randomToken(n int, hexadecimal bool) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	if hexadecimal {
		return hex.EncodeToString(b), nil
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
func cloneObject(m map[string]any) map[string]any {
	b, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	if out == nil {
		return map[string]any{}
	}
	return out
}
func cloneMessages(v []map[string]any) []map[string]any {
	out := make([]map[string]any, len(v))
	for i, m := range v {
		out[i] = cloneObject(m)
	}
	return out
}
func NewHub(jev *JevChat, port int, title, origin string) (*Hub, error) {
	page, err := randomToken(24, false)
	if err != nil {
		return nil, err
	}
	agent, err := randomToken(32, false)
	if err != nil {
		return nil, err
	}
	session, err := randomToken(4, true)
	if err != nil {
		return nil, err
	}
	h := &Hub{Jev: jev, Port: port, Title: title, PageToken: page, AgentToken: agent, Session: session, URL: fmt.Sprintf("http://127.0.0.1:%d/", port), LocalHosts: map[string]bool{}, Hosts: map[string]bool{}, Origins: map[string]bool{}, streams: map[chan []byte]bool{}, replies: map[string]chan []any{}, changed: make(chan struct{}), done: make(chan struct{}), agent: "none", pageAt: time.Now()}
	for _, host := range []string{fmt.Sprintf("127.0.0.1:%d", port), fmt.Sprintf("localhost:%d", port)} {
		h.LocalHosts[host] = true
		h.Hosts[host] = true
		h.Origins["http://"+host] = true
	}
	if origin != "" {
		u, err := url.Parse(origin)
		if err != nil {
			return nil, err
		}
		h.ShareURL = origin + "/"
		h.Hosts[u.Host] = true
		h.Origins[origin] = true
	}
	return h, nil
}
func (h *Hub) nextIDLocked() int { h.ids++; return h.ids }

func (h *Hub) TitleText() string     { h.mu.Lock(); defer h.mu.Unlock(); return h.Title }
func (h *Hub) SetTitle(title string) { h.mu.Lock(); h.Title = title; h.mu.Unlock() }

// PageHTML is the page as it is served now, which a rebuild may replace.
func (h *Hub) PageHTML() string { h.mu.Lock(); defer h.mu.Unlock(); return h.Page }

// SetPage replaces the page that is served, such as once a change's commit history is read.
func (h *Hub) SetPage(page string) { h.mu.Lock(); defer h.mu.Unlock(); h.Page = page }

// Only a tab at the same address can reconnect. The next server consumes the hint once.
func (h *Hub) reconnectFile() string { return fmt.Sprintf("reconnect-%d", h.Port) }

// Restore brings back what the change's chat held when it was last served, and the reader's notes and viewed files,
// and keeps them with the change from now on. Numbering goes on from the messages kept.
func (h *Hub) Restore(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.Review = id
	h.reconnect = os.Remove(filepath.Join(reviewHome(id), h.reconnectFile())) == nil
	// The chat's numbering goes on across launches, so the page may keep what it remembers by number.
	h.Session = id
	var history []map[string]any
	if loadReviewFile(id, "chat.json", &history) {
		h.history = history
		for _, m := range history {
			h.ids = max(h.ids, asInt(m["id"]))
		}
	}
	var state map[string]any
	if loadReviewFile(id, "page.json", &state) {
		h.pageState = state
	}
}

// dirtyLocked saves the chat soon after it changes, once for a burst of changes. Once closed, the file belongs to the
// change's next server.
func (h *Hub) dirtyLocked() {
	if h.Review == "" || h.saving != nil || h.closed {
		return
	}
	h.saving = time.AfterFunc(300*time.Millisecond, func() {
		h.mu.Lock()
		h.saving = nil
		history := cloneMessages(h.history)
		id := h.Review
		h.mu.Unlock()
		if err := saveReviewFile(id, "chat.json", history); err != nil {
			fmt.Fprintln(os.Stderr, "review-lens: couldn't keep the chat:", err)
		}
	})
}

// SetPageState keeps the reader's notes and viewed files with the change, and gives the time it kept them.
func (h *Hub) SetPageState(state map[string]any) (float64, error) {
	state = cloneObject(state)
	state["at"] = float64(time.Now().UnixMilli()) / 1000
	h.mu.Lock()
	id := h.Review
	h.pageState = state
	h.mu.Unlock()
	if id == "" {
		return asFloat(state["at"]), nil
	}
	return asFloat(state["at"]), saveReviewFile(id, "page.json", state)
}

// Flush saves the chat now, as the server stops.
func (h *Hub) Flush() {
	h.mu.Lock()
	if h.saving != nil {
		h.saving.Stop()
		h.saving = nil
	}
	history := cloneMessages(h.history)
	id := h.Review
	h.mu.Unlock()
	if id != "" {
		_ = saveReviewFile(id, "chat.json", history)
	}
}
func (h *Hub) notifyLocked() { close(h.changed); h.changed = make(chan struct{}) }
func (h *Hub) publishLocked(event map[string]any) {
	if h.closed {
		return
	}
	data, err := json.Marshal(event)
	if err != nil {
		return
	}
	for q := range h.streams {
		select {
		case q <- data:
		default:
			delete(h.streams, q)
			close(q)
		}
	}
}
func (h *Hub) Publish(event map[string]any) { h.mu.Lock(); defer h.mu.Unlock(); h.publishLocked(event) }
func (h *Hub) Post(sender, text string, extra map[string]any) map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	msg := map[string]any{"id": h.nextIDLocked(), "from": sender, "text": text, "at": float64(time.Now().UnixMilli()) / 1000}
	for k, v := range extra {
		msg[k] = v
	}
	h.history = append(h.history, msg)
	if len(h.history) > 500 {
		h.history = h.history[len(h.history)-500:]
	}
	h.dirtyLocked()
	h.publishLocked(map[string]any{"type": "msg", "msg": msg})
	return cloneObject(msg)
}
func (h *Hub) statusLocked() map[string]any {
	agent := "away"
	idle := time.Since(h.agentAt)
	if h.channel {
		agent = "listening"
		if len(h.inbox) > 0 {
			agent = "working"
		}
	} else if h.waits > 0 || h.agent == "listening" && idle < 90*time.Second {
		agent = "listening"
	} else if h.agent == "working" && idle < 900*time.Second {
		agent = "working"
	} else if h.agent == "none" {
		agent = "none"
	}
	status := map[string]any{"agent": agent, "jev": h.Jev != nil && h.Jev.Ready(), "pages": len(h.streams), "queued": len(h.inbox)}
	if h.browserSession != "" {
		status["browserSession"] = h.browserSession
		status["connected"] = h.browserState != ""
		if h.browserState != "" {
			status["agent"] = h.browserState
		}
	}
	return status
}
func (h *Hub) Status() map[string]any { h.mu.Lock(); defer h.mu.Unlock(); return h.statusLocked() }
func (h *Hub) publishStatusLocked() {
	event := h.statusLocked()
	event["type"] = "status"
	h.publishLocked(event)
}
func (h *Hub) PublishStatus()     { h.mu.Lock(); defer h.mu.Unlock(); h.publishStatusLocked() }
func (h *Hub) AgentActs()         { h.mu.Lock(); defer h.mu.Unlock(); h.agentAt = time.Now() }
func (h *Hub) SetChannel(on bool) { h.mu.Lock(); defer h.mu.Unlock(); h.channel = on }
func (h *Hub) Channel() bool      { h.mu.Lock(); defer h.mu.Unlock(); return h.channel }
func (h *Hub) SetOnAgentMessage(fn func(map[string]any)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onAgentMessage = fn
}
func (h *Hub) History(n int) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n < 1 {
		n = 1
	}
	if n > len(h.history) {
		n = len(h.history)
	}
	return cloneMessages(h.history[len(h.history)-n:])
}
func (h *Hub) Chat(text, to string, state map[string]any) (map[string]any, error) {
	if to == "jev" && !h.Jev.Ready() {
		return nil, errors.New("Jev needs TYPESAFE_API_KEY in the server's environment")
	}
	msg := h.Post("you", text, map[string]any{"to": to})
	if to == "agent" || !h.Jev.Ready() {
		h.ToAgent(msg, state, "")
	} else {
		go h.JevTurn(msg, state, to == "auto")
	}
	return map[string]any{"id": msg["id"]}, nil
}
func (h *Hub) routedLocked(msg map[string]any, to, label string) {
	for _, m := range h.history {
		if asInt(m["id"]) == asInt(msg["id"]) {
			m["routed"] = to
			m["label"] = label
			h.dirtyLocked()
			break
		}
	}
	h.publishLocked(map[string]any{"type": "routed", "id": msg["id"], "to": to, "label": label})
}
func (h *Hub) ToAgent(msg, state map[string]any, label string) {
	entry := cloneObject(msg)
	delete(entry, "routed")
	delete(entry, "label")
	entry["state"] = cloneObject(state)
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.inbox = append(h.inbox, entry)
	h.notifyLocked()
	h.routedLocked(msg, "agent", label)
	fn := h.onAgentMessage
	h.mu.Unlock()
	if fn != nil {
		fn(cloneObject(entry))
	}
	h.mu.Lock()
	status := asString(h.statusLocked()["agent"])
	away := (status == "none" || status == "away") && !h.toldAway
	h.toldAway = h.toldAway || away
	h.mu.Unlock()
	if away {
		h.Post("lens", "No agent is listening right now. Your messages wait until one checks the chat.", nil)
	}
	h.PublishStatus()
}
func (h *Hub) Take(ctx context.Context, timeout time.Duration) []map[string]any {
	h.mu.Lock()
	h.waits++
	h.agent = "listening"
	h.agentAt = time.Now()
	h.toldAway = false
	h.publishStatusLocked()
	h.mu.Unlock()
	msgs := []map[string]any{}
	defer func() {
		h.mu.Lock()
		h.waits--
		h.agentAt = time.Now()
		if len(msgs) > 0 {
			h.agent = "working"
		}
		h.publishStatusLocked()
		h.mu.Unlock()
	}()
	timer := time.NewTimer(max(timeout, 0))
	defer timer.Stop()
	for {
		h.mu.Lock()
		if len(h.inbox) > 0 || h.closed {
			msgs = cloneMessages(h.inbox)
			h.mu.Unlock()
			return msgs
		}
		changed := h.changed
		h.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return msgs
		case <-timer.C:
			return msgs
		}
	}
}
func (h *Hub) Ack(upto int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	kept := make([]map[string]any, 0, len(h.inbox))
	for _, m := range h.inbox {
		if asInt(m["id"]) > upto {
			kept = append(kept, m)
		}
	}
	h.inbox = kept
	h.publishStatusLocked()
}
func (h *Hub) Subscribe() (chan []byte, map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	q := make(chan []byte, 256)
	if h.closed {
		close(q)
		return q, map[string]any{}
	}
	h.streams[q] = true
	h.notifyLocked()
	h.pageAt = time.Now()
	n := min(200, len(h.history))
	hello := map[string]any{"type": "hello", "history": cloneMessages(h.history[len(h.history)-n:]), "status": h.statusLocked(), "session": h.Session, "build": h.Build, "state": h.pageState, "newHead": h.newHead}
	if h.Threads != nil {
		hello["threads"] = h.Threads.All()
		hello["github"] = h.Threads.GitHubInfo()
		hello["pull"] = h.Threads.Pull()
	}
	if h.checks != nil {
		hello["checks"] = h.checks
	}
	h.publishStatusLocked()
	return q, hello
}
func (h *Hub) Unsubscribe(q chan []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.streams[q] {
		delete(h.streams, q)
		close(q)
	}
	h.pageAt = time.Now()
	h.publishStatusLocked()
}

// IdleFor is how long the server has had no page open and no agent listening or acting.
func (h *Hub) IdleFor() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.streams) > 0 || h.waits > 0 {
		return 0
	}
	last := h.pageAt
	if h.agentAt.After(last) {
		last = h.agentAt
	}
	return time.Since(last)
}
func (h *Hub) AskPage(ctx context.Context, cmds []any, sender string, timeout time.Duration, label string) ([]any, error) {
	h.mu.Lock()
	if len(h.streams) == 0 || h.closed {
		h.mu.Unlock()
		return nil, fmt.Errorf("no page is open; open %s", h.URL)
	}
	copied := make([]any, len(cmds))
	for i, c := range cmds {
		if m, ok := c.(map[string]any); ok {
			m = cloneObject(m)
			if asString(m["do"]) == "lens" {
				m["card"] = h.nextIDLocked()
			}
			copied[i] = m
		} else {
			copied[i] = c
		}
	}
	rid := fmt.Sprintf("r%d", h.nextIDLocked())
	reply := make(chan []any, 1)
	h.replies[rid] = reply
	h.publishLocked(map[string]any{"type": "do", "id": rid, "cmds": copied, "from": sender, "label": label})
	h.mu.Unlock()
	defer func() { h.mu.Lock(); delete(h.replies, rid); h.mu.Unlock() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	var results []any
	select {
	case results = <-reply:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, errors.New("the page didn't answer in time")
	case <-h.done:
		return nil, errors.New("the page didn't answer in time")
	}
	for i, c := range copied {
		if i >= len(results) {
			break
		}
		m, ok := c.(map[string]any)
		r := asMap(results[i])
		if ok && m["card"] != nil && asBool(r["ok"]) {
			h.KeepSet(m, sender, r)
		}
	}
	return results, nil
}
func (h *Hub) Answer(rid string, results any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if q, ok := h.replies[rid]; ok {
		r := asSlice(results)
		if r == nil {
			r = []any{}
		}
		select {
		case q <- r:
		default:
		}
	}
}
func (h *Hub) KeepSet(cmd map[string]any, sender string, result map[string]any) {
	spec := cloneObject(cmd)
	delete(spec, "do")
	delete(spec, "card")
	delete(spec, "from")
	name := asString(spec["name"])
	if name == "" {
		name = "Marked lines"
	}
	if s := asString(cmd["from"]); s != "" {
		sender = s
	}
	item := map[string]any{"id": cmd["card"], "from": sender, "kind": "lens", "name": name, "text": asString(result["said"]), "lens": spec, "lines": asInt(result["lines"]), "files": asInt(result["files"]), "at": float64(time.Now().UnixMilli()) / 1000}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.history = append(h.history, item)
	if len(h.history) > 500 {
		h.history = h.history[len(h.history)-500:]
	}
	h.dirtyLocked()
}
func (h *Hub) JevTurn(msg, state map[string]any, auto bool) {
	h.Publish(map[string]any{"type": "busy", "text": "Jev is reading it"})
	defer h.Publish(map[string]any{"type": "busy", "text": ""})
	route, err := h.Jev.Route(asString(msg["text"]), state)
	if err != nil {
		h.Post("jev", "Jev couldn't do that: "+err.Error(), nil)
		return
	}
	intent, label := asString(route["intent"]), asString(route["label"])
	if intent == "ask_agent" && auto {
		h.ToAgent(msg, state, label)
		return
	}
	h.mu.Lock()
	h.routedLocked(msg, "jev", label)
	h.mu.Unlock()
	switch intent {
	case "ask_agent":
		h.Post("jev", "That needs an answer in words, and Jev only changes the page: it shows, hides and marks lines, finds the ones you describe, and changes the view. Send it to the agent instead.", nil)
	case "find_lines":
		_, err = h.Find(asString(msg["text"]), stringList(state["shown"]), "jev", "", true)
		if err != nil {
			h.Post("jev", "Jev couldn't do that: "+err.Error(), nil)
		}
	default:
		if cmds := asSlice(route["cmds"]); len(cmds) > 0 {
			h.Publish(map[string]any{"type": "do", "cmds": cmds, "from": "jev", "label": label})
		} else {
			h.Post("jev", "Jev couldn't tell what to change. Try other words, or send it to the agent.", nil)
		}
	}
}
func (h *Hub) Find(question string, paths []string, sender, name string, only bool) (map[string]any, error) {
	h.Publish(map[string]any{"type": "busy", "text": "Jev is checking the changed lines"})
	defer h.Publish(map[string]any{"type": "busy", "text": ""})
	found, err := h.Jev.Find(question, paths)
	if err != nil {
		return nil, err
	}
	lines := asSlice(found["lines"])
	if len(lines) > 0 {
		if name == "" {
			name = chatClip(strings.Join(strings.Fields(question), " "), 80)
		}
		marks := make([]any, 0, len(lines))
		files := map[string]bool{}
		for _, l := range lines {
			x := asMap(l)
			marks = append(marks, map[string]any{"path": x["path"], "line": x["line"], "side": x["side"]})
			files[asString(x["path"])] = true
		}
		h.mu.Lock()
		id := h.nextIDLocked()
		h.mu.Unlock()
		lens := map[string]any{"do": "lens", "name": name, "only": only, "from": "jev", "lines": marks, "card": id}
		h.Publish(map[string]any{"type": "do", "cmds": []any{lens}, "from": sender, "label": "Jev's find"})
		said := fmt.Sprintf("marked %d %s in %d %s: %q", len(lines), plural(len(lines), "line"), len(files), plural(len(files), "file"), name)
		if only {
			said += ", only these shown"
		}
		h.KeepSet(lens, "jev", map[string]any{"said": said, "lines": len(lines), "files": len(files)})
	}
	h.Post("jev", FoundText(found), nil)
	return found, nil
}

// AskAgent sends the reader's ask in a thread to the agent, as a message of the chat that names the thread.
func (h *Hub) AskAgent(t *Thread, e *Entry, state map[string]any) {
	msg := h.Post("you", e.Body, map[string]any{"to": "agent", "thread": t.ID, "entry": e.ID, "where": t.Where(), "mode": e.Mode})
	h.Threads.SetAskMsg(t.ID, e.ID, asInt(msg["id"]))
	forAgent := cloneObject(msg)
	forAgent["text"] = h.Threads.AskText(t.ID, e.ID)
	h.ToAgent(forAgent, state, "")
}

// showGitHub sends the pages what GitHub said: every thread, and how the pull request stands.
func (h *Hub) showGitHub() {
	h.showPull() // first, so a page that opens draws it with the rest
	h.Publish(map[string]any{"type": "threads", "threads": h.Threads.All(), "github": h.Threads.GitHubInfo()})
	go h.followPull()
}

// RefreshGitHub reads the pull request's conversation on GitHub again, and sends every thread to the pages.
func (h *Hub) RefreshGitHub() error {
	if !h.Threads.CanFetchGitHub() {
		return errors.New("this page isn't a pull request on GitHub")
	}
	h.Publish(map[string]any{"type": "busy", "text": "Reading the pull request's conversation on GitHub"})
	err := h.Threads.FetchGitHub()
	h.Publish(map[string]any{"type": "busy", "text": ""})
	if err != nil {
		h.Publish(map[string]any{"type": "github", "error": err.Error()})
		return err
	}
	h.showGitHub()
	return nil
}

// PostReview posts the reader's review, then shows every thread as GitHub now has it, and says so in the chat.
func (h *Hub) PostReview(event, summary string, items []PostItem) (string, error) {
	h.Publish(map[string]any{"type": "busy", "text": "Posting the review on GitHub"})
	url, err := h.Threads.PostReview(event, summary, items)
	h.Publish(map[string]any{"type": "busy", "text": ""})
	if url == "" {
		return "", err
	}
	h.showGitHub()
	verdict := map[string]string{"APPROVE": "approved", "REQUEST_CHANGES": "requested changes", "COMMENT": "posted a review"}[event]
	h.Post("lens", fmt.Sprintf("You %s on GitHub with %d %s: %s", verdict, len(items), plural(len(items), "comment"), url), nil)
	return url, err
}

// WatchGitHub reads the pull request's checks, then reads them and how it stands again every few minutes while a page of
// it is open. When it changed, new comments come into their threads, and when the author pushed, the pages offer to make
// the page again with the new commits.
func (h *Hub) WatchGitHub(every time.Duration, head string) {
	updated := ""
	h.RefreshChecks()
	for {
		wait := every
		if h.checksRunning() {
			wait /= 3 // someone may be waiting for them
		}
		select {
		case <-h.done:
			return
		case <-time.After(wait):
		}
		if asInt(h.Status()["pages"]) == 0 {
			continue
		}
		h.RefreshChecks()
		p := h.RefreshPull()
		at, newest := p.updated, p.head
		if p.Error != "" || at == updated {
			continue
		}
		if updated != "" || newest != head {
			_ = h.RefreshGitHub()
		}
		updated = at
		h.mu.Lock()
		announce := newest != "" && newest != head && newest != h.newHead
		if announce {
			h.newHead = newest
		}
		h.mu.Unlock()
		if announce {
			h.Publish(map[string]any{"type": "newHead", "head": newest})
		}
	}
}

// Answered tells the chat that the agent answered in a thread, or drafted there, without saying it all twice.
func (h *Hub) Answered(t *Thread, what string) {
	h.Post("agent", what+" at `"+t.Where()+"`", map[string]any{"kind": "thread", "thread": t.ID, "where": t.Where()})
}

// needsBrowser waits only for a tab that may reconnect. Another launch can
// supersede this server during that wait, in which case it must not open a tab.
func (h *Hub) needsBrowser(grace time.Duration) bool {
	deadline := time.Now().Add(grace)
	h.mu.Lock()
	defer h.mu.Unlock()
	for !h.closed && len(h.streams) == 0 {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return true
		}
		changed := h.changed
		h.mu.Unlock()
		select {
		case <-changed:
		case <-time.After(remaining):
		}
		h.mu.Lock()
	}
	return false
}

func (h *Hub) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	close(h.done)
	h.notifyLocked()
	id, hadPages := h.Review, len(h.streams) != 0
	for q := range h.streams {
		close(q)
		delete(h.streams, q)
	}
	h.mu.Unlock()
	if hadPages && id != "" {
		_ = saveReviewFile(id, h.reconnectFile(), true)
	}
}
func stringList(v any) []string {
	if s, ok := v.([]string); ok {
		return s
	}
	var out []string
	for _, x := range asSlice(v) {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}
func plural(n int, s string) string {
	if n == 1 {
		return s
	}
	return s + "s"
}
