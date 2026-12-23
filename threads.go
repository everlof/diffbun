package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Threads are what the reader, the agent and GitHub say about lines of the change. A thread starts at lines, or at
// the change as a whole, and holds GitHub's comments, the reader's questions to the agent, the agent's answers and
// the experiments it ran, and the reader's draft for GitHub. Everything said about one place stays in one place.
type Thread struct {
	ID      string    `json:"id"`
	Path    string    `json:"path,omitempty"`  // "" for the change as a whole
	Side    string    `json:"side,omitempty"`  // "new", or "old" for lines numbered as in the old file
	Line    int       `json:"line,omitempty"`  // the last line, where the thread shows
	Start   int       `json:"start,omitempty"` // the first line of a range
	Commit  string    `json:"commit,omitempty"`
	Code    string    `json:"code,omitempty"` // the lines when the thread started
	GitHub  *GHThread `json:"github,omitempty"`
	Entries []*Entry  `json:"entries"`
	Draft   *Draft    `json:"draft,omitempty"`
	Created float64   `json:"created"`
	Status  *Status   `json:"status,omitempty"` // worked out each time the thread is sent
	Moved   bool      `json:"moved,omitempty"`  // its lines changed in a later commit, and weren't found again
}

type GHThread struct {
	ID            string `json:"id"`
	Resolved      bool   `json:"resolved,omitempty"`
	Outdated      bool   `json:"outdated,omitempty"`
	ResolvedBy    string `json:"resolvedBy,omitempty"`
	CanReply      bool   `json:"canReply,omitempty"`
	CanResolve    bool   `json:"canResolve,omitempty"`
	OriginalLine  int    `json:"originalLine,omitempty"`
	OriginalStart int    `json:"originalStart,omitempty"`
}

type Entry struct {
	ID         string      `json:"id"`
	Kind       string      `json:"kind"`             // comment, ask, answer or experiment
	Author     string      `json:"author,omitempty"` // a GitHub login, "you" or "agent"
	Body       string      `json:"body,omitempty"`
	At         float64     `json:"at"`
	About      string      `json:"about,omitempty"` // the entry an ask is about, or the ask an answer answers
	Mode       string      `json:"mode,omitempty"`  // an ask: "ask", or "write" to have the agent draft a comment
	Waiting    bool        `json:"waiting,omitempty"`
	Msg        int         `json:"msg,omitempty"` // an ask's message in the chat
	Evidence   []Evidence  `json:"evidence,omitempty"`
	Experiment *Experiment `json:"experiment,omitempty"`
	GitHub     *GHComment  `json:"github,omitempty"`
}

// Evidence is one claim of an answer and what backs it: a run that review-lens recorded ("executed"), the agent's
// reading of the code ("reasoned"), or something the agent took for granted or mocked ("assumed").
type Evidence struct {
	Kind     string `json:"kind"`
	Text     string `json:"text"`
	Run      string `json:"run,omitempty"`
	Unbacked bool   `json:"unbacked,omitempty"` // said to be executed, with no recorded run of this thread behind it
}

type GHComment struct {
	ID       string `json:"id"`
	DBID     int64  `json:"dbid,omitempty"`
	URL      string `json:"url,omitempty"`
	Kind     string `json:"kind,omitempty"` // review-comment, issue-comment, review, or the pull request's description
	Review   string `json:"review,omitempty"`
	Outdated bool   `json:"outdated,omitempty"`
	Commit   string `json:"commit,omitempty"`
}

type Draft struct {
	Body    string  `json:"body"`
	By      string  `json:"by"`
	At      float64 `json:"at"`
	Resolve bool    `json:"resolve,omitempty"`
}

// Status is what a thread waits for, worked out from its entries.
type Status struct {
	Resolved bool   `json:"resolved,omitempty"`
	Outdated bool   `json:"outdated,omitempty"`
	Reply    string `json:"reply,omitempty"` // unanswered, answered or fixed: who said last on GitHub, and what
	Asking   bool   `json:"asking,omitempty"`
	Draft    bool   `json:"draft,omitempty"`
	Running  bool   `json:"running,omitempty"`
	Check    string `json:"check,omitempty"` // newest experiment: fails, passes, fixed, still-fails, changed, matched, incomplete, rerun
}

var claimsFixRE = regexp.MustCompile(`(?i)\b(fixed|done|addressed|resolved|updated|changed it|good catch|should be fine now)\b`)

const (
	maxAskText   = 8000
	maxReplyText = 20000
	maxDraftText = 65536 // GitHub's limit for a comment
)

type ThreadStore struct {
	mu      sync.Mutex
	file    string
	saved   []byte // the file as this store last read or wrote it
	threads []*Thread
	next    int
	mark    string     // ends the names a second server of the change gives, so that no two are the same
	sending sync.Mutex // held while a thread goes to the pages, before mu, so an older view never comes after a newer one
	source  *Source
	files   map[string]*FileDiff
	author  string // the pull request's author, whose replies answer the others
	lines   map[string]map[int]string
	runner  *Runner
	running map[string]func() // run id -> cancel
	publish func(*Thread, bool)
	github  *GHConversation                 // what GitHub said when it was last read
	ahead   func() (*GHConversation, error) // the conversation, when its reading started before the threads were here
	pull    *Pull                           // how the pull request stands
	trying  sync.Mutex                      // held while the clone tries to merge it
	fetched float64
}

type storedThreads struct {
	Next    int       `json:"next"`
	Threads []*Thread `json:"threads"`
}

func NewThreadStore(s *Source, files []*FileDiff) *ThreadStore {
	ts := &ThreadStore{source: s, files: map[string]*FileDiff{}, lines: map[string]map[int]string{}, running: map[string]func(){}}
	for _, f := range files {
		ts.files[f.Path] = f
	}
	if s != nil && s.PR != nil {
		ts.author = asString(asMap(s.PR["author"])["login"])
	}
	if s != nil {
		ts.runner = NewRunner(s)
		ts.file = filepath.Join(reviewHome(ReviewID(s)), "threads.json")
		ts.load()
		ts.mu.Lock()
		ts.reanchorLocked()
		ts.mu.Unlock()
	}
	return ts
}

// Close stops the runs. The file is the next server's to write from now on.
func (ts *ThreadStore) Close() {
	ts.mu.Lock()
	ts.file = ""
	for _, cancel := range ts.running {
		cancel()
	}
	ts.mu.Unlock()
	// The program may end right after this, and what a run started would go on without it.
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		ts.mu.Lock()
		n := len(ts.running)
		ts.mu.Unlock()
		if n == 0 {
			return
		}
	}
}

func (ts *ThreadStore) load() {
	raw, err := os.ReadFile(ts.file)
	ts.saved = raw
	if errors.Is(err, os.ErrNotExist) {
		// Where the first threads were kept, before each change had a home of its own.
		raw, err = os.ReadFile(filepath.Join(CacheDir(), "threads", ReviewID(ts.source)+".json"))
	}
	if err != nil {
		return
	}
	var stored storedThreads
	if json.Unmarshal(raw, &stored) != nil {
		return
	}
	ts.next = stored.Next
	for _, t := range stored.Threads {
		if t == nil || t.ID == "" {
			continue
		}
		for _, e := range t.Entries {
			// A server that stopped mid-run left the run unfinished; nothing will finish it now.
			if e.Experiment != nil {
				for _, r := range e.Experiment.Runs {
					if !r.finished() {
						r.State, r.Error = "error", "the server stopped during the run"
					}
				}
			}
		}
		if t.GitHub != nil {
			if same := ts.findGitHubLocked(t.GitHub.ID); same != nil {
				same.join(t) // two servers of the change each had it
				continue
			}
		}
		ts.threads = append(ts.threads, t)
	}
}

// join adds what was said in another copy of the same GitHub thread. The comments are GitHub's, and come from there.
func (t *Thread) join(other *Thread) {
	for _, e := range other.Entries {
		if e.Kind != "comment" {
			t.Entries = append(t.Entries, e)
		}
	}
	sort.SliceStable(t.Entries, func(i, j int) bool { return t.Entries[i].At < t.Entries[j].At })
	if t.Draft == nil {
		t.Draft = other.Draft
	} else if other.Draft != nil && other.Draft.Body != t.Draft.Body {
		t.Draft.Body += "\n\n" + other.Draft.Body
	}
}

// saveLocked keeps the threads with the change, readable only by their owner: they hold code and what was said.
func (ts *ThreadStore) saveLocked() error {
	if ts.file == "" {
		return nil
	}
	keep := []*Thread{}
	for _, t := range ts.threads {
		if t.local() {
			keep = append(keep, t)
		}
	}
	_, err := saveShared(ts.file, storedThreads{Next: ts.next, Threads: keep}, &ts.saved)
	return err
}

// local says whether the thread holds anything review-lens has to keep, beyond what GitHub keeps.
func (t *Thread) local() bool {
	if t.Draft != nil {
		return true
	}
	for _, e := range t.Entries {
		if e.Kind != "comment" {
			return true
		}
	}
	return false
}

func (ts *ThreadStore) nextIDLocked(prefix string) string {
	ts.next++
	return prefix + strconv.Itoa(ts.next) + ts.mark
}

func now() float64 { return float64(time.Now().UnixMilli()) / 1000 }

var excerptLineRE = regexp.MustCompile(`^> +\d+  (.*)$`)

// reanchorLocked moves the reader's threads with their code when the change has newer commits, or has no commit yet:
// lines that are still there, elsewhere in the file, take the thread along; lines that are gone leave it marked as
// moved, with the code it was about. GitHub moves its own threads.
func (ts *ThreadStore) reanchorLocked() {
	for _, t := range ts.threads {
		if t.GitHub != nil || t.Path == "" || t.Line == 0 || t.Moved {
			continue
		}
		now := ts.commitFor(t.Side)
		if now != "" && t.Commit == now {
			continue
		}
		var anchored []string
		for _, l := range strings.Split(t.Code, "\n") {
			if m := excerptLineRE.FindStringSubmatch(l); m != nil {
				anchored = append(anchored, m[1])
			}
		}
		if len(anchored) == 0 {
			continue
		}
		lines := ts.fileLinesLocked(t.Path, t.Side)
		matches := func(first int) bool {
			for k, text := range anchored {
				if got, ok := lines[first+k]; !ok || got != text {
					return false
				}
			}
			return true
		}
		first := t.excerptStart()
		found := []int{}
		if matches(first) {
			found = append(found, first)
		} else {
			for n := range lines {
				if matches(n) {
					found = append(found, n)
				}
			}
		}
		if len(found) != 1 {
			t.Moved = true
			continue
		}
		delta := found[0] - first
		t.Line += delta
		if t.Start > 0 {
			t.Start += delta
		}
		t.Commit = now
		t.Code = ts.excerptLocked(t, 0)
	}
}

// Where names the thread's place as the agent and the chat write it: `app/Repo.kt:40-58`.
func (t *Thread) Where() string {
	if t.Path == "" {
		return "the change as a whole"
	}
	if t.Line == 0 {
		return t.Path
	}
	at := strconv.Itoa(t.Line)
	if t.Start > 0 && t.Start != t.Line {
		at = strconv.Itoa(t.Start) + "-" + at
	}
	where := t.Path + ":" + at
	if t.Side == "old" {
		where += " (old)"
	}
	return where
}

func (t *Thread) entry(id string) *Entry {
	for _, e := range t.Entries {
		if e.ID == id {
			return e
		}
	}
	return nil
}

// describes says whether the entry is the pull request's description, which opens its conversation.
func (e *Entry) describes() bool { return e.GitHub != nil && e.GitHub.Kind == "description" }

func (t *Thread) run(id string) *Run {
	for _, e := range t.Entries {
		if e.Experiment == nil {
			continue
		}
		for _, r := range e.Experiment.Runs {
			if r.ID == id {
				return r
			}
		}
	}
	return nil
}

func (ts *ThreadStore) status(t *Thread) *Status {
	st := &Status{Draft: t.Draft != nil && strings.TrimSpace(t.Draft.Body) != "", Outdated: t.Moved}
	if t.GitHub != nil {
		st.Resolved, st.Outdated = t.GitHub.Resolved, t.GitHub.Outdated
	}
	var last *Entry
	for _, e := range t.Entries {
		switch e.Kind {
		case "comment":
			last = e
		case "ask":
			st.Asking = st.Asking || e.Waiting
		case "experiment":
			if e.Experiment != nil {
				for _, r := range e.Experiment.Runs {
					st.Running = st.Running || !r.finished()
				}
				if check := ts.check(e.Experiment); check != "" {
					st.Check = check
				}
			}
		}
	}
	if last != nil && !st.Resolved && !(t.GitHub != nil && t.GitHub.ID == conversationID) {
		switch {
		case ts.author == "" || last.Author != ts.author:
			st.Reply = "unanswered"
		case claimsFixRE.MatchString(last.Body):
			st.Reply = "fixed"
		default:
			st.Reply = "answered"
		}
	}
	if st.Reply == "fixed" && st.Check == "fails" {
		st.Check = "rerun"
	}
	return st
}

// check sums up the newest attempt of an experiment: what it showed at the change's head, and at a newer head
// against the one before.
func (ts *ThreadStore) check(x *Experiment) string {
	head := ts.newestHeadLocked()
	var heads []*Run
	var base *Run
	for _, r := range x.Runs {
		if r.Attempt != x.Attempt {
			continue
		}
		if r.At == "base" {
			base = r
		} else {
			heads = append(heads, r)
		}
	}
	if len(heads) == 0 {
		return ""
	}
	latest := heads[len(heads)-1]
	if !latest.finished() {
		return ""
	}
	if latest.State != "passed" && latest.State != "failed" {
		return "incomplete"
	}
	if head != "" && latest.Commit != head {
		if latest.failed() || len(latest.Cases) > 0 {
			return "rerun"
		}
		return ""
	}
	var before *Run
	for i := len(heads) - 2; i >= 0; i-- {
		if heads[i].Commit != latest.Commit && (heads[i].State == "passed" || heads[i].State == "failed") {
			before = heads[i]
			break
		}
	}
	// A direct comparison observes outputs. It has no assertion to pass or
	// fail. The first run compares against the base, later ones against the
	// previous head using exactly the same inputs.
	if x.Probe != nil {
		if before == nil {
			before = base
		}
		if before == nil || before.State != "passed" || latest.State != "passed" || len(latest.Cases) != len(x.Probe.Inputs) || !comparableCases(before, latest) {
			return "incomplete"
		}
		if before.signature() != latest.signature() {
			return "changed"
		}
		return "matched"
	}
	if before != nil && !comparableCases(before, latest) {
		return "incomplete"
	}
	if before == nil && len(latest.Cases) > 0 && !comparableCases(latest, latest) {
		return "incomplete"
	}
	switch {
	case before == nil && latest.failed():
		return "fails"
	case before == nil:
		return "passes"
	case before.failed() && !latest.failed():
		return "fixed"
	case before.signature() != latest.signature():
		return "changed"
	case latest.failed():
		return "still-fails"
	}
	return "passes"
}

// newestHeadLocked is the newest head the change is known to have: GitHub's, once read, when the author pushed
// since the page was made.
func (ts *ThreadStore) newestHeadLocked() string {
	if ts.source == nil {
		return ""
	}
	if ts.github != nil && ts.github.Head != "" && ts.source.HeadMode == "commit" {
		return ts.github.Head
	}
	return ts.source.Head
}

// view is the thread as the page and the agent get it, with its status.
func (ts *ThreadStore) view(t *Thread) *Thread {
	raw, _ := json.Marshal(t)
	var out Thread
	_ = json.Unmarshal(raw, &out)
	out.Status = ts.status(t)
	return &out
}

func (ts *ThreadStore) All() []*Thread {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	out := make([]*Thread, 0, len(ts.threads))
	for _, t := range ts.threads {
		out = append(out, ts.view(t))
	}
	return out
}

func (ts *ThreadStore) Get(id string) (*Thread, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t := ts.findLocked(id)
	if t == nil {
		return nil, fmt.Errorf("no thread %s", id)
	}
	return ts.view(t), nil
}

func (ts *ThreadStore) findLocked(id string) *Thread {
	for _, t := range ts.threads {
		if t.ID == id || t.GitHub != nil && t.GitHub.ID == id {
			return t
		}
	}
	return nil
}

// changed saves the store and sends the thread to the pages. It runs without the store's lock, which the hub's
// publishing must never wait for.
func (ts *ThreadStore) changed(t *Thread, deleted bool) {
	ts.sending.Lock()
	defer ts.sending.Unlock()
	ts.mu.Lock()
	err := ts.saveLocked()
	view := ts.view(t)
	fn := ts.publish
	ts.mu.Unlock()
	if err != nil {
		fmt.Fprintln(os.Stderr, "review-lens: couldn't save the threads:", err)
	}
	if fn != nil {
		fn(view, deleted)
	}
}

// Anchor is where the reader starts a thread: a file's lines, or nothing for the change as a whole.
type Anchor struct {
	Path        string
	Side        string
	Line, Start int
}

func AnchorFrom(v any) (Anchor, error) {
	m := asMap(v)
	a := Anchor{Path: strings.TrimSpace(asString(m["path"])), Side: asString(m["side"]), Line: asInt(m["line"]), Start: asInt(m["start"])}
	return a, a.normalize()
}

// normalize puts the range in order, with the side "new" unless it's "old".
func (a *Anchor) normalize() error {
	if a.Side == "" {
		a.Side = "new"
	}
	if a.Side != "new" && a.Side != "old" {
		return errors.New(`side is "new" or "old"`)
	}
	if a.Path == "" {
		*a = Anchor{Side: "new"}
		return nil
	}
	if a.Line < 0 || a.Start < 0 {
		return errors.New("lines count from 1")
	}
	if a.Start > a.Line {
		a.Start, a.Line = a.Line, a.Start
	}
	if a.Start == a.Line {
		a.Start = 0
	}
	return nil
}

// Open finds the thread at an anchor that review-lens started, or starts one. A GitHub thread at the same lines is
// someone else's conversation, and a moved one is about lines that are gone, so either gets a thread of its own.
func (ts *ThreadStore) openLocked(a Anchor) (*Thread, error) {
	if err := a.normalize(); err != nil {
		return nil, err
	}
	if a.Path != "" {
		f := ts.files[a.Path]
		if f == nil {
			for _, x := range ts.files {
				if x.OldPath == a.Path && a.Side == "old" {
					f = x
				}
			}
		}
		if f == nil {
			return nil, fmt.Errorf("%s isn't in this change", a.Path)
		}
		a.Path = f.Path
	}
	for _, t := range ts.threads {
		if t.GitHub == nil && !t.Moved && t.Path == a.Path && (t.Side == a.Side || t.Path == "") && t.Line == a.Line && t.Start == a.Start {
			return t, nil
		}
	}
	t := &Thread{ID: ts.nextIDLocked("t"), Path: a.Path, Line: a.Line, Start: a.Start, Created: now(), Entries: []*Entry{}}
	if a.Path != "" {
		t.Side = a.Side
		t.Commit = ts.commitFor(a.Side)
		t.Code = ts.excerptLocked(t, 0)
	}
	ts.threads = append(ts.threads, t)
	return t, nil
}

func (ts *ThreadStore) commitFor(side string) string {
	if ts.source == nil {
		return ""
	}
	if side == "old" {
		return ts.source.Base
	}
	return ts.source.Head
}

// Ask adds the reader's question, or their request for a written comment, to the thread at the anchor or with the
// id, and gives back the thread and the ask.
func (ts *ThreadStore) Ask(id string, a Anchor, about, text, mode string) (*Thread, *Entry, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil, errors.New("nothing to ask")
	}
	if mode != "write" {
		mode = "ask"
	}
	ts.mu.Lock()
	t, err := ts.threadLocked(id, a)
	if err != nil {
		ts.mu.Unlock()
		return nil, nil, err
	}
	if about != "" && t.entry(about) == nil {
		ts.mu.Unlock()
		return nil, nil, fmt.Errorf("thread %s has no entry %s", t.ID, about)
	}
	e := &Entry{ID: ts.nextIDLocked("e"), Kind: "ask", Author: "you", Body: chatTruncate(text, maxAskText), At: now(), About: about, Mode: mode, Waiting: true}
	t.Entries = append(t.Entries, e)
	v := ts.view(t)
	ts.mu.Unlock()
	ts.changed(t, false)
	return v, v.entry(e.ID), nil
}

func (ts *ThreadStore) threadLocked(id string, a Anchor) (*Thread, error) {
	if id != "" {
		if t := ts.findLocked(id); t != nil {
			return t, nil
		}
		return nil, fmt.Errorf("no thread %s", id)
	}
	return ts.openLocked(a)
}

// SetAskMsg ties an ask to its message in the chat, so an answer in the thread answers the message too.
func (ts *ThreadStore) SetAskMsg(threadID, entryID string, msg int) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if t := ts.findLocked(threadID); t != nil {
		if e := t.entry(entryID); e != nil {
			e.Msg = msg
		}
	}
}

// Reply adds the agent's answer. Each claim says what backs it, and a claim said to be executed needs a run of this
// thread that ran: without one it counts as reasoned. It answers the ask named, or every ask still waiting.
func (ts *ThreadStore) Reply(id, about, text string, evidence []Evidence) (*Thread, []int, error) {
	return ts.reply(id, about, text, evidence, nil)
}

// reply is Reply, but an ask whose message the agent hasn't read waits on, unless the answer names it.
func (ts *ThreadStore) reply(id, about, text string, evidence []Evidence, unread func(msg int) bool) (*Thread, []int, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil, errors.New("nothing to say")
	}
	ts.mu.Lock()
	t := ts.findLocked(id)
	if t == nil {
		ts.mu.Unlock()
		return nil, nil, fmt.Errorf("no thread %s", id)
	}
	if about != "" && t.entry(about) == nil {
		ts.mu.Unlock()
		return nil, nil, fmt.Errorf("thread %s has no entry %s", t.ID, about)
	}
	kept := []Evidence{}
	for _, ev := range evidence {
		ev.Text = strings.TrimSpace(ev.Text)
		if ev.Text == "" {
			continue
		}
		switch ev.Kind {
		case "executed", "ran", "run":
			ev.Kind = "executed"
			if r := t.run(ev.Run); r == nil || !r.ran() {
				ev.Kind, ev.Unbacked = "reasoned", true
			}
		case "assumed", "mocked", "assumption":
			ev.Kind = "assumed"
		default:
			ev.Kind = "reasoned"
		}
		if ev.Kind != "executed" {
			ev.Run = ""
		}
		kept = append(kept, ev)
	}
	answered := ts.answerAsksLocked(t, about, unread)
	if about == "" && len(answered) == 1 {
		about = answered[0].ID
	}
	msgs := []int{}
	for _, e := range answered {
		if e.Msg > 0 {
			msgs = append(msgs, e.Msg)
		}
	}
	t.Entries = append(t.Entries, &Entry{ID: ts.nextIDLocked("e"), Kind: "answer", Author: "agent", Body: chatTruncate(text, maxReplyText), At: now(), About: about, Evidence: kept})
	v := ts.view(t)
	ts.mu.Unlock()
	ts.changed(t, false)
	return v, msgs, nil
}

// answerAsksLocked settles the ask an answer names, or, when it names none or something else, such as the comment
// in question, every ask still waiting in the thread that the agent has read.
func (ts *ThreadStore) answerAsksLocked(t *Thread, about string, unread func(msg int) bool) []*Entry {
	target := t.entry(about)
	out := []*Entry{}
	for _, e := range t.Entries {
		if e != target && unread != nil && unread(e.Msg) {
			continue
		}
		if e.Kind == "ask" && e.Waiting && (target == nil || target.Kind != "ask" || e == target) {
			e.Waiting = false
			out = append(out, e)
		}
	}
	return out
}

// SetDraft sets what the reader will post to GitHub in the thread: a reply to a GitHub thread, or a new comment.
// An empty body drops the draft, and a thread left with nothing in it goes.
func (ts *ThreadStore) SetDraft(id string, a Anchor, body, by string, resolve bool) (*Thread, bool, []int, error) {
	t, gone, msgs, _, err := ts.setDraft(id, a, body, by, resolve, nil)
	return t, gone, msgs, err
}

// setDraft is SetDraft, but a request for a comment whose message the agent hasn't read waits on. It also gives the
// draft that was there before.
func (ts *ThreadStore) setDraft(id string, a Anchor, body, by string, resolve bool, unread func(msg int) bool) (_ *Thread, gone bool, msgs []int, was *Draft, _ error) {
	body = strings.TrimRight(body, " \t\n")
	if len([]rune(body)) > maxDraftText {
		return nil, false, nil, nil, fmt.Errorf("GitHub takes up to %d characters in a comment", maxDraftText)
	}
	ts.mu.Lock()
	t, err := ts.threadLocked(id, a)
	if err != nil {
		ts.mu.Unlock()
		return nil, false, nil, nil, err
	}
	was = t.Draft
	if strings.TrimSpace(body) == "" {
		t.Draft = nil
	} else {
		t.Draft = &Draft{Body: body, By: by, At: now(), Resolve: resolve}
	}
	if by == "agent" {
		msgs = ts.answerWritesLocked(t, unread)
	}
	gone = ts.dropIfEmptyLocked(t)
	v := ts.view(t)
	ts.mu.Unlock()
	ts.changed(t, gone)
	return v, gone, msgs, was, nil
}

// answerWritesLocked marks the reader's requests for a written comment answered once the agent drafts it, and gives
// their messages in the chat.
func (ts *ThreadStore) answerWritesLocked(t *Thread, unread func(msg int) bool) []int {
	msgs := []int{}
	for _, e := range t.Entries {
		if e.Kind == "ask" && e.Mode == "write" && e.Waiting && (unread == nil || !unread(e.Msg)) {
			e.Waiting = false
			if e.Msg > 0 {
				msgs = append(msgs, e.Msg)
			}
		}
	}
	return msgs
}

func (ts *ThreadStore) dropIfEmptyLocked(t *Thread) bool {
	if t.GitHub != nil || t.Draft != nil || len(t.Entries) > 0 {
		return false
	}
	for i, x := range ts.threads {
		if x == t {
			ts.threads = append(ts.threads[:i], ts.threads[i+1:]...)
			return true
		}
	}
	return false
}

// Delete removes the reader's or the agent's entry from a thread, or a whole thread review-lens started. What
// GitHub holds stays: it changes on GitHub.
func (ts *ThreadStore) Delete(id, entry string) (*Thread, bool, error) {
	ts.mu.Lock()
	t := ts.findLocked(id)
	if t == nil {
		ts.mu.Unlock()
		return nil, false, fmt.Errorf("no thread %s", id)
	}
	if entry == "" {
		if t.GitHub != nil {
			ts.mu.Unlock()
			return nil, false, errors.New("a GitHub thread stays; delete its comments on GitHub")
		}
		for _, e := range t.Entries {
			ts.cancelRunsLocked(e)
		}
		t.Entries, t.Draft = nil, nil
	} else {
		kept := t.Entries[:0]
		for _, e := range t.Entries {
			if e.ID != entry {
				kept = append(kept, e)
				continue
			}
			if e.Kind == "comment" {
				ts.mu.Unlock()
				return nil, false, errors.New("a GitHub comment stays; delete it on GitHub")
			}
			ts.cancelRunsLocked(e)
		}
		t.Entries = kept
	}
	gone := ts.dropIfEmptyLocked(t)
	v := ts.view(t)
	ts.mu.Unlock()
	ts.changed(t, gone)
	return v, gone, nil
}

func (ts *ThreadStore) cancelRunsLocked(e *Entry) {
	if e.Experiment == nil {
		return
	}
	for _, r := range e.Experiment.Runs {
		if cancel := ts.running[r.ID]; cancel != nil {
			cancel()
		}
	}
}

// Waiting lists the asks the agent hasn't answered, oldest first.
func (ts *ThreadStore) Waiting() []*Entry {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	out := []*Entry{}
	for _, t := range ts.threads {
		for _, e := range t.Entries {
			if e.Kind == "ask" && e.Waiting {
				out = append(out, e)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At < out[j].At })
	return out
}

// fileLinesLocked are a file's lines on one side, by number: the whole file where review-lens can read it, else the
// lines the diff shows.
func (ts *ThreadStore) fileLinesLocked(path, side string) map[int]string {
	key := side + ":" + path
	if lines, ok := ts.lines[key]; ok {
		return lines
	}
	lines := map[int]string{}
	ts.lines[key] = lines
	f := ts.files[path]
	text, ok := "", false
	s := ts.source
	switch {
	case f == nil:
	case side == "new" && f.Content != nil:
		text, ok = *f.Content, true
	case s != nil && s.Repo != nil && s.HeadMode != "patch":
		at := s.Head
		name := f.Path
		if side == "old" {
			at = s.Base
			if f.OldPath != "" {
				name = f.OldPath
			}
		}
		if side == "new" && (s.HeadMode == "worktree" || at == "") {
			raw, err := os.ReadFile(filepath.Join(s.Repo.Root, filepath.FromSlash(name)))
			text, ok = decodeBytes(raw), err == nil
		} else if side == "new" && s.HeadMode == "index" {
			raw, err := s.Repo.Git("show", ":"+name)
			text, ok = decodeBytes(raw), err == nil
		} else if at != "" && at != EmptyTree {
			raw, err := s.Repo.Git("show", at+":"+name)
			text, ok = decodeBytes(raw), err == nil
		}
	}
	if ok {
		for i, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
			lines[i+1] = strings.TrimSuffix(l, "\r")
		}
		return lines
	}
	if f != nil {
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				if side == "old" && l.T != 1 {
					lines[l.O] = l.Text
				} else if side == "new" && l.T != 2 {
					lines[l.N] = l.Text
				}
			}
		}
	}
	return lines
}

// excerptStart is the first of the thread's lines that its excerpt shows: a long range shows its end.
func (t *Thread) excerptStart() int {
	first := t.Line
	if t.Start > 0 {
		first = t.Start
	}
	return max(first, t.Line-200)
}

// excerptLocked numbers the thread's lines, with `around` lines either side, and marks the thread's own with ">".
func (ts *ThreadStore) excerptLocked(t *Thread, around int) string {
	if t.Path == "" || t.Line == 0 {
		return ""
	}
	lines := ts.fileLinesLocked(t.Path, t.Side)
	first := t.excerptStart()
	width := len(strconv.Itoa(t.Line + around))
	out := []string{}
	for n := max(1, first-around); n <= t.Line+around; n++ {
		text, ok := lines[n]
		if !ok {
			continue
		}
		mark := " "
		if n >= first && n <= t.Line {
			mark = ">"
		}
		out = append(out, fmt.Sprintf("%s %*d  %s", mark, width, n, text))
	}
	return strings.Join(out, "\n")
}

// AskText is how an ask reaches the agent: the place, the code, what it's about and how to answer.
func (ts *ThreadStore) AskText(threadID, entryID string) string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t := ts.findLocked(threadID)
	if t == nil {
		return ""
	}
	e := t.entry(entryID)
	if e == nil {
		return ""
	}
	where := "`" + t.Where() + "`"
	if t.Path == "" {
		where = "the change as a whole"
	}
	out := []string{}
	if e.Mode == "write" {
		out = append(out, fmt.Sprintf("The reader wants a review comment written at %s (thread %s), from their words:", where, t.ID), "", "> "+strings.ReplaceAll(e.Body, "\n", "\n> "))
	} else {
		out = append(out, fmt.Sprintf("The reader asks at %s (thread %s):", where, t.ID), "", "> "+strings.ReplaceAll(e.Body, "\n", "\n> "))
	}
	if about := t.entry(e.About); about != nil {
		who := "@" + about.Author
		switch about.Author {
		case "you":
			who = "the reader"
		case "agent":
			who = "your earlier answer"
		}
		what := map[string]string{"comment": "comment", "answer": "answer", "experiment": "experiment", "ask": "question"}[about.Kind]
		if about.Author == "agent" {
			out = append(out, "", fmt.Sprintf("It's about %s (%s):", who, about.ID))
		} else if about.describes() {
			out = append(out, "", fmt.Sprintf("It's about the pull request's description, by %s (%s):", who, about.ID))
		} else {
			out = append(out, "", fmt.Sprintf("It's about a %s by %s (%s):", what, who, about.ID))
		}
		body := about.Body
		if about.Experiment != nil {
			body = experimentSummary(about.Experiment)
		}
		out = append(out, "> "+strings.ReplaceAll(chatClip(body, 3000), "\n", "\n> "))
	}
	if t.GitHub != nil || len(t.Entries) > 2 {
		out = append(out, "", "The thread so far, with `thread "+t.ID+"`.")
	}
	if t.GitHub != nil && t.GitHub.Outdated && t.Code != "" {
		out = append(out, "", "GitHub marks the thread outdated: its lines changed since. The lines as the comment saw them:", "```diff", t.Code, "```")
	} else if t.Moved && t.Code != "" {
		out = append(out, "", "The thread's lines changed in a later commit and weren't found again. They were:", "```", t.Code, "```")
	} else if code := ts.excerptLocked(t, 3); code != "" {
		label := t.Side + " side"
		if t.Commit != "" {
			label += ", " + shortSHA(t.Commit)
		}
		out = append(out, "", "The lines ("+label+"):", "```", code, "```")
	}
	if e.Mode == "write" {
		out = append(out, "", fmt.Sprintf("Write the comment with `draft` (thread %s). The reader edits it before posting. If the code doesn't back their point, say so with `reply` instead.", t.ID))
	} else {
		out = append(out, "", fmt.Sprintf("Answer with `reply` (thread %s), giving each claim's evidence: executed (with the run that shows it), reasoned, or assumed.", t.ID),
			"When running code would settle it, `run` a command at the base and the head: each runs in a sandbox at that commit, and only those runs count as executed. Use the project's own type check or tests, or write a small harness.")
	}
	return strings.Join(out, "\n")
}

// Describe is the thread in text, for the agent.
func (ts *ThreadStore) Describe(id string) (string, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t := ts.findLocked(id)
	if t == nil {
		return "", fmt.Errorf("no thread %s", id)
	}
	st := ts.status(t)
	head := []string{fmt.Sprintf("Thread %s at %s", t.ID, t.Where())}
	if t.GitHub != nil {
		state := "open"
		if st.Resolved {
			state = "resolved"
		}
		if st.Outdated {
			state += ", outdated"
		}
		head = append(head, "GitHub thread, "+state)
	}
	if label := statusLabel(st); label != "" {
		head = append(head, label)
	}
	out := []string{strings.Join(head, " · ")}
	if s := ts.source; s != nil && s.HeadMode != "patch" && s.Repo != nil {
		out = append(out, fmt.Sprintf("`run` runs at the base (%s) and the head (%s).", shortSHA(s.Base), ts.runner.headLabel()))
	}
	if t.GitHub != nil && t.GitHub.Outdated && t.Code != "" {
		out = append(out, "", "The lines as the first comment saw them (the thread is outdated):", "```diff", t.Code, "```")
	} else if t.Moved && t.Code != "" {
		out = append(out, "", "The lines it was about, which a later commit changed:", "```", t.Code, "```")
	} else if code := ts.excerptLocked(t, 6); code != "" {
		out = append(out, "", "```", code, "```")
	} else if t.Code != "" {
		out = append(out, "", "When the thread started:", "```", t.Code, "```")
	}
	for _, e := range t.Entries {
		out = append(out, "", describeEntry(e))
	}
	if t.Draft != nil {
		out = append(out, "", fmt.Sprintf("Draft for GitHub (by %s):", t.Draft.By), "> "+strings.ReplaceAll(t.Draft.Body, "\n", "\n> "))
	}
	return strings.Join(out, "\n"), nil
}

func describeEntry(e *Entry) string {
	who := map[string]string{"you": "The reader", "agent": "You"}[e.Author]
	if who == "" {
		who = "@" + e.Author
	}
	stamp := time.UnixMilli(int64(e.At * 1000)).Format("Jan 2 15:04")
	switch e.Kind {
	case "ask":
		verb := "asked"
		if e.Mode == "write" {
			verb = "asked for a written comment"
		}
		if e.Waiting {
			verb += ", waiting for you"
		}
		about := ""
		if e.About != "" {
			about = " about " + e.About
		}
		return fmt.Sprintf("[%s] %s %s%s (%s):\n> %s", e.ID, who, verb, about, stamp, strings.ReplaceAll(e.Body, "\n", "\n> "))
	case "answer":
		lines := []string{fmt.Sprintf("[%s] %s answered (%s):", e.ID, who, stamp), "> " + strings.ReplaceAll(e.Body, "\n", "\n> ")}
		for _, ev := range e.Evidence {
			run := ""
			if ev.Run != "" {
				run = " (" + ev.Run + ")"
			}
			lines = append(lines, fmt.Sprintf("  - %s%s: %s", ev.Kind, run, ev.Text))
		}
		return strings.Join(lines, "\n")
	case "experiment":
		return fmt.Sprintf("[%s] experiment (%s):\n%s", e.ID, stamp, experimentSummary(e.Experiment))
	}
	verb, state := "commented", ""
	if e.describes() {
		verb = "opened the pull request"
		if e.Body == "" {
			return fmt.Sprintf("[%s] %s %s without a description (%s)", e.ID, who, verb, stamp)
		}
	} else if e.GitHub != nil && e.GitHub.Outdated {
		state = ", on an older version"
	}
	return fmt.Sprintf("[%s] %s %s (%s%s):\n> %s", e.ID, who, verb, stamp, state, strings.ReplaceAll(e.Body, "\n", "\n> "))
}

func statusLabel(st *Status) string {
	parts := []string{}
	switch st.Reply {
	case "unanswered":
		parts = append(parts, "waiting for the author")
	case "answered":
		parts = append(parts, "the author answered")
	case "fixed":
		parts = append(parts, "the author says it's fixed")
	}
	if st.Asking {
		parts = append(parts, "a question waits for the agent")
	}
	switch st.Check {
	case "fails":
		parts = append(parts, "the experiment fails at the head")
	case "passes":
		parts = append(parts, "the experiment passes at the head")
	case "fixed":
		parts = append(parts, "fix verified: the experiment failed before and passes at the head")
	case "still-fails":
		parts = append(parts, "still fails at the newer head")
	case "changed":
		parts = append(parts, "the experiment returned a different result")
	case "matched":
		parts = append(parts, "the results matched on the inputs tried")
	case "incomplete":
		parts = append(parts, "the experiment did not produce comparable results")
	case "rerun":
		parts = append(parts, "the head moved since the experiment ran: run it again")
	}
	if st.Draft {
		parts = append(parts, "has a draft")
	}
	return strings.Join(parts, "; ")
}

// List is the threads in text, one line each, for the agent. "open" leaves out resolved threads, "unanswered" keeps
// the GitHub threads waiting for the author and the questions waiting for the agent, and "drafts" the drafts.
func (ts *ThreadStore) List(which string) string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	out := []string{}
	for _, t := range ts.threads {
		st := ts.status(t)
		switch which {
		case "open":
			if st.Resolved {
				continue
			}
		case "unanswered":
			if st.Reply != "unanswered" && !st.Asking {
				continue
			}
		case "drafts":
			if !st.Draft {
				continue
			}
		}
		last := ""
		for i := len(t.Entries) - 1; i >= 0; i-- {
			e := t.Entries[i]
			if e.Body != "" {
				who := e.Author
				if e.Kind == "comment" {
					who = "@" + who
				}
				said := "last"
				if e.describes() {
					said = "description"
				}
				last = fmt.Sprintf(" · %s: %s %q", said, who, chatClip(strings.Join(strings.Fields(e.Body), " "), 120))
				break
			}
		}
		label := statusLabel(st)
		if st.Resolved {
			label = strings.TrimPrefix(label+"; resolved", "; ")
		}
		if label != "" {
			label = " · " + label
		}
		out = append(out, fmt.Sprintf("%s  %s%s%s", t.ID, t.Where(), label, last))
	}
	if len(out) == 0 {
		if which == "" || which == "all" {
			return "No threads yet."
		}
		return "No " + which + " threads."
	}
	return strings.Join(out, "\n")
}
