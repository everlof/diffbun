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
	"slices"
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
	looked                                                     chan struct{} // gets one as a page opens where none was
	ids                                                        int
	waits                                                      int
	agent                                                      string
	browserPR, browserSession, browserState                    string
	agentAt, pageAt                                            time.Time
	toldAway, channel, closed                                  bool
	onAgentMessage                                             func(map[string]any)
	pageState                                                  map[string]any   // the reader's notes and viewed files, kept with the change
	pageStates                                                 []map[string]any // what the pages had last, which their next changes are since
	saving                                                     *time.Timer
	saveMu                                                     sync.Mutex   // one save at a time, taken before mu, so an older one never lands last
	savedState                                                 []byte       // the same as this server last read or wrote it
	beside                                                     bool         // another server of the change runs, and has its address and its chat
	given                                                      map[int]bool // queued messages the agent has read, once it takes them with wait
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
	h := &Hub{Jev: jev, Port: port, Title: title, PageToken: page, AgentToken: agent, Session: session, URL: fmt.Sprintf("http://127.0.0.1:%d/", port), LocalHosts: map[string]bool{}, Hosts: map[string]bool{}, Origins: map[string]bool{}, streams: map[chan []byte]bool{}, replies: map[string]chan []any{}, changed: make(chan struct{}), done: make(chan struct{}), looked: make(chan struct{}, 1), agent: "none", pageAt: time.Now()}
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

// Restore brings back what the change's chat held when it was last served, the messages no agent had taken, and the
// reader's notes and viewed files, and keeps them with the change from now on. Numbering goes on from the messages kept.
func (h *Hub) Restore(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.Review = id
	h.reconnect = os.Remove(filepath.Join(reviewHome(id), h.reconnectFile())) == nil
	// The chat's numbering goes on across launches, so the page may keep what it remembers by number.
	h.Session = id
	var history []map[string]any
	if loadReviewFile(id, h.chatFile("chat"), &history) {
		h.history = history
		for _, m := range history {
			h.ids = max(h.ids, asInt(m["id"]))
		}
	}
	var inbox []map[string]any
	if loadReviewFile(id, h.chatFile("inbox"), &inbox) {
		h.inbox = inbox
		for _, m := range inbox {
			h.ids = max(h.ids, asInt(m["id"]))
		}
	}
	h.savedState, _ = os.ReadFile(filepath.Join(reviewHome(id), "page.json"))
	var state map[string]any
	if json.Unmarshal(h.savedState, &state) == nil {
		h.pageState = pageVersion(state)
		h.pageStates = []map[string]any{h.pageState}
	}
}

// chatFile is where the chat is kept: with the change, or, for a second server of it, by the server's port. That one
// has a chat of its own, such as with the friends of a trial.
func (h *Hub) chatFile(name string) string {
	if h.beside {
		return fmt.Sprintf("%s-%d.json", name, h.Port)
	}
	return name + ".json"
}

// mark ends the names a second server of the change gives to its threads.
func (h *Hub) mark() string {
	if h.beside {
		return fmt.Sprintf("-%d", h.Port)
	}
	return ""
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
		closed := h.closed // then Flush saves it, and the files are the next server's
		h.mu.Unlock()
		if closed {
			return
		}
		if err := h.keep(); err != nil {
			fmt.Fprintln(os.Stderr, "review-lens: couldn't keep the chat:", err)
		}
	})
}

// keep writes the chat, and the messages that still wait for an agent, which the change's next server gives it.
func (h *Hub) keep() error {
	h.saveMu.Lock()
	defer h.saveMu.Unlock()
	h.mu.Lock()
	id, history, inbox := h.Review, cloneMessages(h.history), cloneMessages(h.inbox)
	h.mu.Unlock()
	if id == "" {
		return nil
	}
	return errors.Join(saveReviewFile(id, h.chatFile("chat"), history), saveReviewFile(id, h.chatFile("inbox"), inbox))
}

// SetPageState keeps the reader's notes and viewed files with the change. since is the version that the page changed:
// what another browser, or another server of the change, changed since then stays. It gives the version that the page
// has now, and what is kept when that isn't the same.
func (h *Hub) SetPageState(state map[string]any, since string) (version string, kept map[string]any, err error) {
	h.saveMu.Lock()
	defer h.saveMu.Unlock()
	mine := pageVersion(state)
	h.mu.Lock()
	id, now := h.Review, h.pageState
	var base any
	for _, had := range h.pageStates {
		if had["version"] == since {
			base = had
		}
	}
	h.mu.Unlock()
	all := mine
	if now != nil && now["version"] != since {
		all = pageVersion(asMap(merged(base, mine, now)))
	}
	if id != "" {
		var raw []byte
		if raw, err = saveShared(filepath.Join(reviewHome(id), "page.json"), all, &h.savedState); err == nil {
			h.savedState = raw
			var file map[string]any
			_ = json.Unmarshal(raw, &file)
			all = pageVersion(file)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pageState = all
	h.pageStates = append(h.pageStates, mine)
	if all["version"] != mine["version"] {
		h.pageStates, kept = append(h.pageStates, all), all
	}
	h.pageStates = slices.Clone(h.pageStates[max(0, len(h.pageStates)-50):])
	return asString(mine["version"]), kept, err
}

// pageVersion is a page's notes, viewed files and flags with a name for them, which is the same wherever they are.
func pageVersion(state map[string]any) map[string]any {
	later := slices.Clone(stringList(state["later"]))
	slices.Sort(later)
	out := map[string]any{"notes": map[string]any{}, "viewed": map[string]any{}, "later": append([]string{}, later...)}
	for _, name := range []string{"notes", "viewed"} {
		if had := asMap(state[name]); had != nil {
			out[name] = had
		}
	}
	raw, _ := json.Marshal(out)
	out = cloneObject(out)
	out["version"], out["at"] = shortHash(string(raw)), float64(time.Now().UnixMilli())/1000
	return out
}

// Flush saves the chat now, as the server stops.
func (h *Hub) Flush() {
	h.mu.Lock()
	if h.saving != nil {
		h.saving.Stop()
		h.saving = nil
	}
	h.mu.Unlock()
	_ = h.keep()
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
	} else if h.agent == "joining" && idle < agentJoins {
		agent = "joining"
	} else if h.agent == "none" || h.agent == "joining" {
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
func (h *Hub) SetChannel(on bool) { h.mu.Lock(); defer h.mu.Unlock(); h.channel = on }
func (h *Hub) Channel() bool      { h.mu.Lock(); defer h.mu.Unlock(); return h.channel }

// agentJoins is how long an agent that had the page served gets to join its chat, before the page asks the reader to
// bring one in.
const agentJoins = 3 * time.Minute

// AgentJoins says that an agent had the page served, and comes to its chat next.
func (h *Hub) AgentJoins() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.agent == "none" {
		h.agent, h.agentAt = "joining", time.Now()
		h.publishStatusLocked()
	}
}

// AgentActs says that an agent writes in the chat or changes the page. So it's there, also before it first waits for
// what the reader writes. One that listens to every browser review has a state of its own.
func (h *Hub) AgentActs() {
	h.mu.Lock()
	defer h.mu.Unlock()
	was := h.statusLocked()["agent"]
	h.agentAt = time.Now()
	if h.waits == 0 && h.browserState == "" {
		h.agent = "working"
	}
	if h.statusLocked()["agent"] != was {
		h.publishStatusLocked()
	}
}

// AgentThere says whether an agent is in the chat or on its way to it.
func (h *Hub) AgentThere() bool {
	agent := h.Status()["agent"]
	return agent != "none" && agent != "away"
}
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

// Take waits for the reader's messages and gives them without dropping them: that takes Ack or Settle. A closed hub
// gives none, since the change's next server has them.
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
			if !h.closed {
				msgs = h.giveLocked()
			}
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

// giveLocked is the queued messages for the agent, which has read them from now on.
func (h *Hub) giveLocked() []map[string]any {
	if h.given == nil {
		h.given = map[int]bool{}
	}
	for _, m := range h.inbox {
		h.given[asInt(m["id"])] = true
	}
	return cloneMessages(h.inbox)
}

// Ack drops the messages an agent took, up to and including the one named. They're in the order they came to the
// agent, which isn't always that of their numbers: Jev can read one while a later one goes straight to the agent.
func (h *Hub) Ack(upto int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for i, m := range h.inbox {
		if asInt(m["id"]) == upto {
			h.dropLocked(func(k int) bool { return k <= i })
			break
		}
	}
	h.publishStatusLocked()
}

// UpdateFailed tells the page that it stays as it is, and offers it the update again.
func (h *Hub) UpdateFailed(err error) {
	h.Post("lens", "The page couldn't be made again, so it stays as it is: "+err.Error(), nil)
	h.mu.Lock()
	head := h.newHead
	h.mu.Unlock()
	if head != "" {
		h.Publish(map[string]any{"type": "newHead", "head": head})
	}
}

// Settle drops the messages named and no others, such as the questions an answer in a thread settles.
func (h *Hub) Settle(ids ...int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.dropLocked(func(k int) bool { return slices.Contains(ids, asInt(h.inbox[k]["id"])) })
	h.publishStatusLocked()
}

// Queued are the numbers of the messages no agent has answered or taken for good.
func (h *Hub) Queued() []int {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]int, len(h.inbox))
	for i, m := range h.inbox {
		out[i] = asInt(m["id"])
	}
	return out
}

// Messages are the queued messages, for whoever sends them on without an agent asking for them.
func (h *Hub) Messages() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return cloneMessages(h.inbox)
}

func (h *Hub) dropLocked(drop func(int) bool) {
	kept := make([]map[string]any, 0, len(h.inbox))
	for k, m := range h.inbox {
		if drop(k) {
			delete(h.given, asInt(m["id"]))
		} else {
			kept = append(kept, m)
		}
	}
	h.inbox = kept
	h.dirtyLocked()
}

// unread tells an ask the agent hasn't read from one it has, by its message in the chat. While it answers one, another
// can come, and that one stays queued until it takes it. An agent that never took a message has them some other way,
// such as channel events, so nothing counts as unread.
func (h *Hub) unread() func(msg int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.given == nil || h.channel {
		return nil
	}
	queued, newest := map[int]bool{}, h.ids
	for _, m := range h.inbox {
		if id := asInt(m["id"]); !h.given[id] {
			queued[id] = true
		}
	}
	return func(msg int) bool { return msg == 0 || msg > newest || queued[msg] }
}
func (h *Hub) Subscribe() (chan []byte, map[string]any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	q := make(chan []byte, 256)
	if h.closed {
		close(q)
		return q, map[string]any{}
	}
	if len(h.streams) == 0 {
		select {
		case h.looked <- struct{}{}:
		default:
		}
	}
	h.streams[q] = true
	h.notifyLocked()
	h.pageAt = time.Now()
	n := min(200, len(h.history))
	hello := map[string]any{"type": "hello", "history": cloneMessages(h.history[len(h.history)-n:]), "status": h.statusLocked(), "session": h.Session, "build": h.Build, "state": h.pageState, "newHead": h.newHead, "updates": h.onUpdate != nil}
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

// readThread notes that the agent has read what a thread asks, so its next answer there settles that.
func (h *Hub) readThread(t *Thread) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.given == nil {
		return
	}
	for _, e := range t.Entries {
		if e.Kind == "ask" && e.Waiting {
			h.given[e.Msg] = true
		}
	}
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
	github := h.Threads.GitHubInfo()
	h.Publish(map[string]any{"type": "threads", "threads": h.Threads.All(), "github": github})
	h.noticeHead(asString(github["head"]), h.Threads.source.Head)
	go h.followPull()
}

// noticeHead tells the pages, once, that the pull request has commits on GitHub that they lack, so they offer to be made
// again with them.
func (h *Hub) noticeHead(newest, head string) {
	h.mu.Lock()
	news := newest != "" && newest != head && newest != h.newHead
	if news {
		h.newHead = newest
	}
	h.mu.Unlock()
	if news {
		h.Publish(map[string]any{"type": "newHead", "head": newest})
	}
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
	said := map[string]string{"APPROVE": "approved", "REQUEST_CHANGES": "requested changes", "COMMENT": "posted a review"}[event] + " on GitHub"
	if n := len(items); n > 0 {
		said += fmt.Sprintf(" with %d %s", n, plural(n, "comment"))
	}
	h.Post("lens", "You "+said+": "+url, nil)
	return url, err
}

// WatchGitHub reads the pull request's checks, then reads them and how it stands again every few minutes while a page of
// it is open, and as one opens after a while without. When it changed, new comments come into their threads, and when the
// author pushed, the pages offer to make the page again with the new commits.
func (h *Hub) WatchGitHub(every time.Duration, head string) {
	updated, read := "", time.Now()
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
		case <-h.looked: // nobody read GitHub while there was no page
			if time.Since(read) < GitHubFresh {
				continue
			}
		}
		if asInt(h.Status()["pages"]) == 0 {
			continue
		}
		read = time.Now()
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
		h.noticeHead(newest, head)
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

func (h *Hub) Closed() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.closed }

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
