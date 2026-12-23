package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// An experiment answers a question about the change by running code: the project's type check, one of its tests, or
// a harness the agent writes. Each run happens in a checkout of its own at the commit it is about, the change's base
// or its head, so what it shows belongs to that commit and nothing else. review-lens runs the command and records
// what happened; only such runs count as executed evidence.
type Experiment struct {
	Probe       *integerProbe     `json:"probe,omitempty"`
	Name        string            `json:"name,omitempty"`
	Method      string            `json:"method,omitempty"` // typecheck, test, harness or other
	Command     string            `json:"command"`
	Files       map[string]string `json:"files,omitempty"` // the harness, by path in the checkout
	Assumptions []string          `json:"assumptions,omitempty"`
	Network     bool              `json:"network,omitempty"`
	Timeout     float64           `json:"timeout,omitempty"`
	Attempt     int               `json:"attempt"`
	Runs        []*Run            `json:"runs"`
}

type Run struct {
	ID      string  `json:"id"`
	At      string  `json:"at"` // base or head
	Commit  string  `json:"commit,omitempty"`
	Attempt int     `json:"attempt"`
	State   string  `json:"state"` // queued, running, passed, failed, timeout, cancelled or error
	Exit    int     `json:"exit"`
	Stdout  string  `json:"stdout,omitempty"`
	Stderr  string  `json:"stderr,omitempty"`
	Cases   []Case  `json:"cases,omitempty"`
	Started float64 `json:"started,omitempty"`
	Seconds float64 `json:"seconds,omitempty"`
	Sandbox string  `json:"sandbox,omitempty"`
	Error   string  `json:"error,omitempty"` // why it couldn't run
	Note    string  `json:"note,omitempty"`  // what its checkout lacks
}

// Case is one input a harness tried and what came of it, from the JSON it writes to $REVIEW_LENS_RESULT.
type Case struct {
	Name       string `json:"name,omitempty"`
	Input      string `json:"input,omitempty"`
	Output     string `json:"output,omitempty"`
	Error      string `json:"error,omitempty"`
	Trace      string `json:"trace,omitempty"`
	InputType  string `json:"inputType,omitempty"`
	OutputType string `json:"outputType,omitempty"`
	Incomplete bool   `json:"incomplete,omitempty"`
}

func (r *Run) finished() bool { return r.State != "queued" && r.State != "running" }

// ran says whether the command ran to an end, or until its time was up, so the run shows something.
func (r *Run) ran() bool { return r.State == "passed" || r.State == "failed" || r.State == "timeout" }
func (x *Experiment) running() bool {
	return slices.ContainsFunc(x.Runs, func(r *Run) bool { return !r.finished() })
}
func (r *Run) failed() bool {
	if r.State == "failed" || r.State == "timeout" {
		return true
	}
	for _, c := range r.Cases {
		if c.Error != "" {
			return true
		}
	}
	return false
}

var signatureNumberRE = regexp.MustCompile(`0x[0-9a-fA-F]+|\d+`)

// Only free-form failure logs normalize line numbers and addresses. Structured
// results preserve the actual value, type, and error for each named input.
func (r *Run) signature() string {
	if len(r.Cases) > 0 {
		var rows []string
		for _, c := range r.Cases {
			row, _ := json.Marshal([]string{c.Name, c.InputType, c.Input, c.OutputType, c.Output, c.Error})
			rows = append(rows, string(row))
		}
		sort.Strings(rows)
		return r.State + "\n" + strings.Join(rows, "\n")
	}
	if r.State != "failed" {
		return r.State
	}
	return r.State + "\n" + signatureNumberRE.ReplaceAllString(strings.ToLower(lastLine(r.Stderr+"\n"+r.Stdout)), "#")
}

func comparableCases(a, b *Run) bool {
	if len(a.Cases) != len(b.Cases) {
		return false
	}
	type key struct{ name, kind, input string }
	keys := make(map[key]bool, len(a.Cases))
	for i, run := range []*Run{a, b} {
		if run.State != "passed" && run.State != "failed" {
			return false
		}
		for _, c := range run.Cases {
			k := key{c.Name, c.InputType, c.Input}
			if c.Incomplete || (c.OutputType == "" && c.Output == "" && c.Error == "") {
				return false
			}
			if i == 0 {
				if keys[k] {
					return false
				}
				keys[k] = true
			} else {
				if !keys[k] {
					return false
				}
				delete(keys, k)
			}
		}
	}
	return true
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

const (
	maxHarnessFiles = 40
	maxHarnessBytes = 1 << 20
	maxResultBytes  = 1 << 20
	maxRunTimeout   = 30 * time.Minute
	runHead         = 8 << 10
	runTail         = 56 << 10
)

// RunSpec is what the agent asks to run.
type RunSpec struct {
	Probe                             *integerProbe
	Command, Name, Method, Experiment string
	Head                              string // a newer head to run at than the change's, such as GitHub's after a push
	Files                             map[string]string
	At, Assumptions                   []string
	Timeout                           time.Duration
	Network, New                      bool
}

func RunSpecFrom(m map[string]any) (RunSpec, error) {
	spec := RunSpec{Command: strings.TrimSpace(asString(m["command"])), Name: strings.TrimSpace(asString(m["name"])), Method: asString(m["method"]), Experiment: asString(m["experiment"]), Network: asBool(m["network"]), New: asBool(m["new"]), Files: map[string]string{}}
	for k, v := range asMap(m["files"]) {
		s, ok := v.(string)
		if !ok {
			return spec, fmt.Errorf("files[%q] must be the file's text", k)
		}
		spec.Files[k] = s
	}
	spec.At = stringList(m["at"])
	if s, ok := m["at"].(string); ok {
		spec.At = strings.Split(s, ",")
	}
	spec.Assumptions = stringList(m["assumptions"])
	timeout, err := boundedSeconds(m["timeout"], 120, 1, maxRunTimeout.Seconds())
	if err != nil {
		return spec, err
	}
	spec.Timeout = timeout
	return spec, nil
}

func (spec *RunSpec) check() error {
	if spec.Command == "" {
		return errors.New("run needs a command")
	}
	if len(spec.Command) > 8000 {
		return errors.New("the command is too long; put it in a script among the files")
	}
	if len(spec.Files) > maxHarnessFiles {
		return fmt.Errorf("up to %d files", maxHarnessFiles)
	}
	total := 0
	clean := map[string]string{}
	for path, text := range spec.Files {
		p, err := harnessPath(path)
		if err != nil {
			return err
		}
		total += len(text)
		clean[p] = text
	}
	if total > maxHarnessBytes {
		return errors.New("the files come to more than 1 MB")
	}
	spec.Files = clean
	if len(spec.At) == 0 {
		spec.At = []string{"base", "head"}
	}
	seen := map[string]bool{}
	at := []string{}
	for _, a := range spec.At {
		a = strings.TrimSpace(a)
		if a != "base" && a != "head" {
			return fmt.Errorf(`at takes "base" and "head", not %q`, a)
		}
		if !seen[a] {
			seen[a] = true
			at = append(at, a)
		}
	}
	sort.Slice(at, func(i, j int) bool { return at[i] == "base" })
	spec.At = at
	switch spec.Method {
	case "", "typecheck", "test", "harness", "other":
	default:
		spec.Method = "other"
	}
	return nil
}

// harnessPath keeps a file the agent writes inside the checkout, and out of its .git.
func harnessPath(path string) (string, error) {
	p := filepath.ToSlash(filepath.Clean(strings.TrimSpace(path)))
	first, _, _ := strings.Cut(p, "/")
	if p == "." || p == "" || filepath.IsAbs(path) || first == "" || first == ".." || strings.EqualFold(first, ".git") {
		return "", fmt.Errorf("%q isn't a path inside the checkout", path)
	}
	return p, nil
}

// Run starts an experiment in a thread: an attempt with the spec's recipe, run at each commit in turn. Without an
// experiment named, a new attempt goes to the thread's newest experiment if nothing was said after it and it isn't
// running still.
func (ts *ThreadStore) Run(threadID string, spec RunSpec) (*Entry, []*Run, <-chan struct{}, error) {
	if err := spec.check(); err != nil {
		return nil, nil, nil, err
	}
	if ts.runner == nil {
		return nil, nil, nil, errors.New("there's no repository to run code in")
	}
	if err := ts.runner.canRun(spec.At); err != nil {
		return nil, nil, nil, err
	}
	ts.mu.Lock()
	t := ts.findLocked(threadID)
	if t == nil {
		ts.mu.Unlock()
		return nil, nil, nil, fmt.Errorf("no thread %s", threadID)
	}
	var e *Entry
	if spec.Experiment != "" {
		e = t.entry(spec.Experiment)
		if e == nil || e.Experiment == nil {
			ts.mu.Unlock()
			return nil, nil, nil, fmt.Errorf("thread %s has no experiment %s", t.ID, spec.Experiment)
		}
		if e.Experiment.running() {
			ts.mu.Unlock()
			return nil, nil, nil, fmt.Errorf("experiment %s is running already; wait for it, or start another with new", e.ID)
		}
	} else if n := len(t.Entries); !spec.New && n > 0 && t.Entries[n-1].Experiment != nil && t.Entries[n-1].Experiment.Probe == nil && !t.Entries[n-1].Experiment.running() {
		e = t.Entries[n-1]
	}
	if e == nil {
		e = &Entry{ID: ts.nextIDLocked("e"), Kind: "experiment", Author: "agent", At: now(), Experiment: &Experiment{}}
		if spec.Probe != nil {
			e.Author = "you"
		}
		t.Entries = append(t.Entries, e)
	}
	x := e.Experiment
	x.Attempt++
	x.Probe = spec.Probe
	x.Command, x.Files, x.Network, x.Timeout = spec.Command, spec.Files, spec.Network, spec.Timeout.Seconds()
	if spec.Name != "" {
		x.Name = chatClip(spec.Name, 120)
	}
	if spec.Method != "" {
		x.Method = spec.Method
	}
	if spec.Assumptions != nil {
		x.Assumptions = spec.Assumptions
	}
	runs := []*Run{}
	for _, at := range spec.At {
		r := &Run{ID: ts.nextIDLocked("r"), At: at, Attempt: x.Attempt, State: "queued"}
		x.Runs = append(x.Runs, r)
		runs = append(runs, r)
	}
	v, copies, done := ts.view(t).entry(e.ID), copyRuns(runs), ts.startLocked(t, x, runs, "")
	ts.mu.Unlock()
	ts.changed(t, false)
	return v, copies, done, nil
}

// copyRuns are runs as they are now, for whoever asked for them while the runner goes on changing the runs.
func copyRuns(runs []*Run) []*Run {
	out := make([]*Run, len(runs))
	for i, r := range runs {
		c := *r
		out[i] = &c
	}
	return out
}

// Rerun runs an experiment's newest recipe at the change's head as it is now: after the author pushed a fix, it
// says whether what the experiment showed has changed.
func (ts *ThreadStore) Rerun(threadID, entryID string) (*Entry, []*Run, <-chan struct{}, error) {
	if ts.runner == nil {
		return nil, nil, nil, errors.New("there's no repository to run code in")
	}
	if err := ts.runner.canRun([]string{"head"}); err != nil {
		return nil, nil, nil, err
	}
	ts.mu.Lock()
	t := ts.findLocked(threadID)
	var e *Entry
	if t != nil {
		e = t.entry(entryID)
	}
	if e == nil || e.Experiment == nil || e.Experiment.Command == "" {
		ts.mu.Unlock()
		return nil, nil, nil, fmt.Errorf("no experiment %s in thread %s", entryID, threadID)
	}
	x := e.Experiment
	if x.running() {
		ts.mu.Unlock()
		return nil, nil, nil, errors.New("it's running already")
	}
	head := ts.newestHeadLocked()
	r := &Run{ID: ts.nextIDLocked("r"), At: "head", Attempt: x.Attempt, State: "queued"}
	x.Runs = append(x.Runs, r)
	v, copies, done := ts.view(t).entry(e.ID), copyRuns([]*Run{r}), ts.startLocked(t, x, []*Run{r}, head)
	ts.mu.Unlock()
	ts.changed(t, false)
	return v, copies, done, nil
}

// Stop cancels a thread's runs that haven't finished.
func (ts *ThreadStore) Stop(threadID string) error {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t := ts.findLocked(threadID)
	if t == nil {
		return fmt.Errorf("no thread %s", threadID)
	}
	for _, e := range t.Entries {
		ts.cancelRunsLocked(e)
	}
	return nil
}

// startLocked has an experiment's runs go one after the other, until they are done or stopped.
func (ts *ThreadStore) startLocked(t *Thread, x *Experiment, runs []*Run, head string) <-chan struct{} {
	ctx, cancel := context.WithCancel(context.Background())
	for _, r := range runs {
		ts.running[r.ID] = cancel
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		ts.execute(ctx, t, x, runs, head)
	}()
	return done
}

func (ts *ThreadStore) execute(ctx context.Context, t *Thread, x *Experiment, runs []*Run, head string) {
	ts.mu.Lock()
	spec := RunSpec{Command: x.Command, Files: x.Files, Network: x.Network, Timeout: time.Duration(x.Timeout * float64(time.Second)), Probe: x.Probe}
	if ts.source != nil && head != ts.source.Head {
		spec.Head = head
	}
	ts.mu.Unlock()
	defer func() {
		ts.mu.Lock()
		for _, r := range runs {
			delete(ts.running, r.ID)
		}
		ts.mu.Unlock()
	}()
	for _, r := range runs {
		if ctx.Err() != nil {
			ts.mu.Lock()
			r.State = "cancelled"
			ts.mu.Unlock()
			ts.changed(t, false)
			continue
		}
		ts.mu.Lock()
		r.State, r.Started = "running", now()
		ts.mu.Unlock()
		ts.changed(t, false)
		last := time.Time{}
		result := ts.runner.Execute(ctx, spec, r.At, func(stdout, stderr string) {
			if time.Since(last) < time.Second {
				return
			}
			last = time.Now()
			ts.mu.Lock()
			r.Stdout, r.Stderr = stdout, stderr
			view := ts.view(t)
			fn := ts.publish
			ts.mu.Unlock()
			if fn != nil {
				fn(view, false)
			}
		})
		ts.mu.Lock()
		id, attempt, started := r.ID, r.Attempt, r.Started
		*r = *result
		r.ID, r.Attempt, r.Started = id, attempt, started
		ts.mu.Unlock()
		ts.changed(t, false)
	}
}

// Runner runs experiments in checkouts of the change's repository, one for each commit, kept between runs so a
// build's caches survive. Each checkout shares the repository's objects and changes nothing in it.
type Runner struct {
	source   *Source
	mu       sync.Mutex
	snapshot string
}

func NewRunner(s *Source) *Runner { return &Runner{source: s} }

func (r *Runner) canRun(at []string) error {
	s := r.source
	if s.Repo == nil || s.HeadMode == "patch" {
		return errors.New("this page was made from a patch, so there's no commit to run code at; open the change from its branch or pull request")
	}
	for _, a := range at {
		if a == "base" && (s.Base == "" || s.Base == EmptyTree) {
			return errors.New(`the change has no base commit to run at; run at "head" only`)
		}
	}
	return nil
}

func (r *Runner) headLabel() string {
	switch r.source.HeadMode {
	case "worktree":
		return "the uncommitted changes"
	case "index":
		return "the staged changes"
	}
	return shortSHA(r.source.Head)
}

// commit is the commit to run at: the base, or the head, which for uncommitted changes is a commit made of them that
// no branch points to.
func (r *Runner) commit(at string) (string, error) {
	s := r.source
	if at == "base" {
		return s.Base, nil
	}
	if s.HeadMode == "commit" {
		return s.Head, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.snapshot != "" {
		return r.snapshot, nil
	}
	env := []string{"GIT_AUTHOR_NAME=review-lens", "GIT_AUTHOR_EMAIL=review-lens@localhost", "GIT_COMMITTER_NAME=review-lens", "GIT_COMMITTER_EMAIL=review-lens@localhost"}
	var tree []byte
	var err error
	if s.HeadMode == "index" {
		tree, err = gitWith(s.Repo.Root, env, "write-tree")
	} else {
		// A copy of the index takes in every change, untracked files too, and leaves the real one as it was.
		var index []byte
		index, err = gitWith(s.Repo.Root, nil, "rev-parse", "--path-format=absolute", "--git-path", "index")
		if err != nil {
			return "", err
		}
		tmp, e := os.CreateTemp("", "review-lens-index-")
		if e != nil {
			return "", e
		}
		tmp.Close()
		defer os.Remove(tmp.Name())
		if raw, e := os.ReadFile(strings.TrimSpace(string(index))); e == nil {
			_ = os.WriteFile(tmp.Name(), raw, 0600)
		} else {
			os.Remove(tmp.Name())
		}
		scratch := append(env, "GIT_INDEX_FILE="+tmp.Name())
		if _, err = gitWith(s.Repo.Root, scratch, "add", "-A"); err == nil {
			tree, err = gitWith(s.Repo.Root, scratch, "write-tree")
		}
	}
	if err != nil {
		return "", err
	}
	args := []string{"commit-tree", strings.TrimSpace(string(tree)), "-m", "review-lens: the change as it was when an experiment ran"}
	if s.Base != "" && s.Base != EmptyTree {
		args = append(args, "-p", s.Base)
	}
	commit, err := gitWith(s.Repo.Root, env, args...)
	if err != nil {
		return "", err
	}
	r.snapshot = strings.TrimSpace(string(commit))
	return r.snapshot, nil
}

// fetch makes sure a newer head of the pull request is in the repository, fetching the pull request's head from
// GitHub when it isn't, as making its page did.
func (r *Runner) fetch(head string) (string, error) {
	s := r.source
	if s.Repo.Commit(head) == "" && s.PR != nil && len(s.Github) == 2 {
		s.Repo.GitUnchecked("fetch", "--quiet", "--no-tags", s.Repo.RemoteFor(s.Github), fmt.Sprintf("refs/pull/%d/head", asInt(s.PR["number"])))
	}
	if commit := s.Repo.Commit(head); commit != "" {
		return commit, nil
	}
	return "", fmt.Errorf("the pull request's newest head, %s, couldn't be fetched into the clone", shortSHA(head))
}

func gitWith(root string, env []string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return nil, fmt.Errorf("git %s failed: %s", args[0], detail)
	}
	return out, nil
}

func sandboxRoot(s *Source) string {
	return filepath.Join(CacheDir(), "sandboxes", shortHash(s.Repo.Root))
}

// lock keeps every other run out of the checkout at a commit until unlock. Two changes with the same base share its
// checkout, and their pages can have servers of their own, so the lock is on a file.
func (r *Runner) lock(ctx context.Context, commit string) (unlock func(), err error) {
	root := sandboxRoot(r.source)
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(root, shortSHA(commit)+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			now := time.Now()
			_ = os.Chtimes(f.Name(), now, now)
			return func() { f.Close() }, nil
		}
		if err != syscall.EWOULDBLOCK && err != syscall.EINTR {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// checkout readies the checkout at a commit: made the first time, then put back to the commit with the files of
// earlier runs taken away. Ignored files stay, and with them the build's outputs. One that git can't put back, such as
// after a run that was stopped while it used git, is made again.
func (r *Runner) checkout(ctx context.Context, commit string) (dir, note string, _ error) {
	dir = filepath.Join(sandboxRoot(r.source), shortSHA(commit))
	// Git LFS fetches the files of the commits that somebody checks out. Those of another commit can be missing, and stay
	// pointers. A file beside the checkout says so, where no run can write.
	pointers := dir + ".pointers"
	ready := func() error {
		checkout := []string{"checkout", "--quiet", "--force", "--detach", commit}
		_, err := gitInCheckout(ctx, dir, nil, checkout...)
		if err != nil && strings.Contains(err.Error(), "smudge filter lfs failed") {
			if _, err = gitInCheckout(ctx, dir, map[string]string{"GIT_LFS_SKIP_SMUDGE": "1"}, checkout...); err == nil {
				err = os.WriteFile(pointers, nil, 0600)
			}
		}
		if err != nil {
			return err
		}
		if _, err := os.Lstat(pointers); err == nil {
			if said, err := gitInCheckout(ctx, dir, nil, "lfs", "checkout"); err != nil || strings.Contains(said, "content not local") {
				note = fmt.Sprintf("The clone lacks Git LFS files of this commit, so they are pointers in this run. `git lfs fetch origin %s` gets them.", shortSHA(commit))
			} else {
				_ = os.Remove(pointers)
			}
		}
		_, err = gitInCheckout(ctx, dir, nil, "clean", "-fdq")
		return err
	}
	// A link in its place would have git clean what it leads to.
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || ready() != nil {
		if ctx.Err() != nil {
			return "", "", ctx.Err()
		}
		if err := removeTree(dir); err != nil {
			return "", "", err
		}
		go pruneCheckouts(time.Now().Add(-checkoutAge))
		if _, err := gitWith(filepath.Dir(dir), nil, "clone", "--quiet", "--shared", "--no-checkout", r.source.Repo.Root, dir); err != nil {
			return "", "", err
		}
		if err := ready(); err != nil {
			return "", "", err
		}
	}
	now := time.Now()
	_ = os.Chtimes(dir, now, now)
	_ = os.Chtimes(pointers, now, now) // it goes along with its checkout, and not before
	return dir, note, nil
}

// gitInCheckout runs git where code of the change ran before. That code can have left a setting in .git which has git
// start a program, so git runs in the sandbox as well.
func gitInCheckout(ctx context.Context, dir string, env map[string]string, args ...string) (string, error) {
	argv := append([]string{"git", "-C", dir, "-c", "core.hooksPath=/dev/null"}, args...)
	if wrapped := sandboxCommand(argv, dir, dir, false); wrapped != nil {
		argv = wrapped
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = sandboxEnv(env)
	stopWithGroup(cmd)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return string(out), nil
	}
	if detail := strings.TrimSpace(string(out)); detail != "" {
		return "", fmt.Errorf("git %s failed: %s", args[0], detail)
	}
	return "", fmt.Errorf("git %s failed: %w", args[0], err)
}

// stopWithGroup has a command stopped along with everything it started.
func stopWithGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 3 * time.Second
}

// checkoutAge is how long a checkout stays that no run uses.
const checkoutAge = 14 * 24 * time.Hour

// pruneCheckouts removes the checkouts of every repository that no run used since then, with their build's outputs,
// and what a run that was cut off left beside them.
func pruneCheckouts(before time.Time) {
	found, _ := filepath.Glob(filepath.Join(CacheDir(), "sandboxes", "*", "*"))
	for _, path := range found {
		if info, err := os.Lstat(path); err == nil && info.ModTime().Before(before) {
			_ = removeTree(path)
		}
	}
}

// removeTree removes a folder and everything in it, also where a build took away the right to.
func removeTree(path string) error {
	if os.RemoveAll(path) == nil {
		return nil
	}
	_ = filepath.WalkDir(path, func(p string, d os.DirEntry, _ error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(p, 0700)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// Execute runs the spec at a commit and says what happened. progress gets the output so far, now and then.
func (r *Runner) Execute(ctx context.Context, spec RunSpec, at string, progress func(stdout, stderr string)) *Run {
	run := &Run{At: at, Exit: -1, Sandbox: sandboxName(spec.Network)}
	start := time.Now()
	fail := func(err error) *Run {
		run.State, run.Error, run.Seconds = "error", err.Error(), time.Since(start).Seconds()
		if ctx.Err() != nil {
			// Stopped before its command started, such as while the checkout was being made.
			run.State, run.Error = "cancelled", ""
		}
		return run
	}
	commit, err := r.commit(at)
	if at == "head" && spec.Head != "" {
		commit, err = r.fetch(spec.Head)
	}
	if err != nil {
		return fail(err)
	}
	run.Commit = commit
	if spec.Probe != nil {
		return r.executeProbe(ctx, run, spec, progress)
	}
	unlock, err := r.lock(ctx, commit)
	if err != nil {
		return fail(err)
	}
	defer unlock()
	dir, note, err := r.checkout(ctx, commit)
	if err != nil {
		return fail(fmt.Errorf("couldn't check out %s: %w", shortSHA(commit), err))
	}
	run.Note = note
	if err := writeHarness(dir, spec.Files); err != nil {
		return fail(err)
	}
	if ctx.Err() != nil {
		return fail(ctx.Err())
	}
	work, err := os.MkdirTemp(filepath.Dir(dir), "run-")
	if err != nil {
		return fail(err)
	}
	defer removeTree(work)
	return runCommand(ctx, spec, run, start, dir, work, []string{"/bin/sh", "-c", spec.Command}, progress)
}

// writeHarness puts the agent's files in the checkout. A folder there can be a link of the change's own, and one that
// leads out of the checkout is refused.
func writeHarness(dir string, files map[string]string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for path, text := range files {
		name := filepath.FromSlash(path)
		err := root.MkdirAll(filepath.Dir(name), 0755)
		if err == nil {
			err = root.WriteFile(name, []byte(text), 0644)
		}
		if err != nil {
			return fmt.Errorf("couldn't write the harness's %s into the checkout: %w", path, err)
		}
	}
	return nil
}

func runCommand(ctx context.Context, spec RunSpec, run *Run, start time.Time, dir, work string, argv []string, progress func(stdout, stderr string)) *Run {
	fail := func(err error) *Run {
		run.State, run.Error, run.Seconds = "error", err.Error(), time.Since(start).Seconds()
		if ctx.Err() != nil {
			run.State, run.Error = "cancelled", ""
		}
		return run
	}
	tmp := filepath.Join(work, "tmp")
	if err := os.Mkdir(tmp, 0700); err != nil {
		return fail(err)
	}
	result := filepath.Join(work, "result.json")
	if wrapped := sandboxCommand(argv, dir, work, spec.Network); wrapped != nil {
		argv = wrapped
	} else if spec.Probe != nil {
		return fail(errors.New("this experiment requires the macOS sandbox"))
	}
	timeout := spec.Timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	cmd.Dir = dir
	env := map[string]string{"REVIEW_LENS_RESULT": result, "REVIEW_LENS_AT": run.At, "REVIEW_LENS_COMMIT": run.Commit, "TMPDIR": tmp, "TERM": "dumb", "NO_COLOR": "1", "CLICOLOR": "0"}
	// Gradle would hand the build to a daemon that is there already, which works outside the sandbox, or leave one
	// that your own builds then find, and which may write nothing of theirs.
	// It reads both of these, and the command may set one itself.
	for _, name := range []string{"JAVA_OPTS", "GRADLE_OPTS"} {
		env[name] = strings.TrimSpace(os.Getenv(name) + " -Dorg.gradle.daemon=false " + shellQuote("-Dorg.gradle.daemon.registry.base="+filepath.Join(work, "gradle")))
	}
	cmd.Env = sandboxEnv(env)
	stopWithGroup(cmd)
	stdout, stderr := newCapture(), newCapture()
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Stdin = nil
	if err := cmd.Start(); err != nil {
		return fail(err)
	}
	finished := make(chan struct{})
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-finished:
				return
			case <-tick.C:
				if progress != nil {
					progress(stdout.String(), stderr.String())
				}
			}
		}
	}()
	err := cmd.Wait()
	close(finished)
	// What the command left in the background ends with it: a server from the base would answer the head's run. It can
	// also have held on to the command's output, which is no fault of a command that passed.
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	run.Seconds = time.Since(start).Seconds()
	// Paths in the checkout read as the project's own: src/cart.js:5, not the checkout's place in the cache.
	inCheckout := []string{dir + string(filepath.Separator)}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		inCheckout = append([]string{real + string(filepath.Separator)}, inCheckout...) // first, as it can end in the other
	}
	relative := func(s string) string {
		for _, p := range inCheckout {
			s = strings.ReplaceAll(s, p, "")
		}
		return s
	}
	run.Stdout, run.Stderr = relative(stdout.String()), relative(stderr.String())
	run.Cases = readCases(result)
	for i := range run.Cases {
		c := &run.Cases[i]
		c.Output, c.Error, c.Trace = relative(c.Output), relative(c.Error), relative(c.Trace)
	}
	if cmd.ProcessState != nil {
		run.Exit = cmd.ProcessState.ExitCode()
	}
	switch {
	case ctx.Err() != nil:
		run.State = "cancelled"
	case runCtx.Err() == context.DeadlineExceeded:
		run.State = "timeout"
	case err == nil:
		run.State = "passed"
	default:
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			return fail(err)
		}
		run.State = "failed"
	}
	return run
}

// capture keeps the start and the end of a stream: a build's first error and a test's last trace.
type capture struct {
	mu         sync.Mutex
	head, tail []byte
	dropped    int
}

func newCapture() *capture { return &capture{} }
func (c *capture) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := len(p)
	if room := runHead - len(c.head); room > 0 {
		take := min(room, len(p))
		c.head = append(c.head, p[:take]...)
		p = p[take:]
	}
	c.tail = append(c.tail, p...)
	if over := len(c.tail) - runTail; over > 0 {
		c.dropped += over
		c.tail = append(c.tail[:0], c.tail[over:]...)
	}
	return n, nil
}
func (c *capture) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dropped == 0 {
		return decodeBytes(append(append([]byte{}, c.head...), c.tail...))
	}
	return decodeBytes(c.head) + fmt.Sprintf("\n… %s bytes left out …\n", chatCount(c.dropped)) + decodeBytes(c.tail)
}

var _ io.Writer = (*capture)(nil)

// readCases reads what a harness wrote to $REVIEW_LENS_RESULT: {"cases": [...]}, a list, or one case. Fields that
// aren't text are kept as JSON.
func readCases(path string) []Case {
	broken := func(why string) []Case { return []Case{{Name: "result", Incomplete: true, Error: why}} }
	// The change's code can have put a link to somebody's secrets there, or a pipe that nobody writes to.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return broken("the harness's result can't be read: it must be a file")
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return broken("the harness's result can't be read: it must be a file")
	} else if info.Size() > maxResultBytes {
		return broken("the harness wrote a result of more than 1 MB; write fewer or shorter cases")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxResultBytes))
	if err != nil {
		return nil
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if !json.Valid(raw) || decoder.Decode(&value) != nil {
		return broken("the harness wrote a result that isn't JSON: " + chatClip(strings.TrimSpace(decodeBytes(raw)), 300))
	}
	items := asSlice(value)
	if m := asMap(value); m != nil {
		items = asSlice(m["cases"])
		if items == nil {
			items = []any{m}
		}
	}
	var incomplete bool
	text := func(m map[string]any, kind *string, keys ...string) string {
		for _, k := range keys {
			v, ok := m[k]
			if !ok || (v == nil && kind == nil) {
				continue
			}
			s, isString := v.(string)
			if !isString {
				raw, _ := json.Marshal(v)
				s = string(raw)
			}
			if kind != nil {
				*kind = "json"
				if isString {
					*kind = "string"
				}
			}
			value := chatClip(s, 20000)
			if value != s {
				incomplete = true
			}
			return value
		}
		return ""
	}
	out := []Case{}
	for _, item := range items {
		m := asMap(item)
		if m == nil {
			continue
		}
		incomplete = len(items) > 50
		c := Case{Name: text(m, nil, "name", "case")}
		c.Input = text(m, &c.InputType, "input", "inputs")
		c.Output = text(m, &c.OutputType, "output", "result", "returned")
		c.Error = text(m, nil, "error", "exception", "threw")
		c.Incomplete = incomplete
		c.Trace = text(m, nil, "trace", "stack", "stacktrace")
		out = append(out, c)
		if len(out) == 50 {
			break
		}
	}
	return out
}

var secretEnvRE = regexp.MustCompile(`(?i)(token|secret|passw|credential|api_?key|private_?key|access_?key|_auth|auth_|cookie|^gh_|^github_|^anthropic_|^typesafe_|^openai_|^aws_|^azure_|^google_application|^review_lens_|^npm_config__auth)`)

// sandboxGit are git's settings in a run, whatever yours are: no process that stays behind to watch the checkout, and
// no signatures, whose keys are out of reach.
var sandboxGit = []string{"core.fsmonitor=false", "commit.gpgSign=false", "tag.gpgSign=false"}

// sandboxEnv is the environment of a run: this one, without its tokens and secrets.
func sandboxEnv(extra map[string]string) []string {
	set := map[string]string{"GIT_CONFIG_COUNT": strconv.Itoa(len(sandboxGit))}
	for i, setting := range sandboxGit {
		key, value, _ := strings.Cut(setting, "=")
		set[fmt.Sprintf("GIT_CONFIG_KEY_%d", i)], set[fmt.Sprintf("GIT_CONFIG_VALUE_%d", i)] = key, value
	}
	for k, v := range extra {
		set[k] = v
	}
	out := []string{}
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if _, ok := set[name]; ok || secretEnvRE.MatchString(name) {
			continue
		}
		out = append(out, kv)
	}
	for k, v := range set {
		out = append(out, k+"="+v)
	}
	return out
}

func sandboxAvailable() bool {
	if runtime.GOOS != "darwin" {
		return false
	}
	_, err := os.Stat("/usr/bin/sandbox-exec")
	return err == nil
}

func sandboxName(network bool) string {
	if !sandboxAvailable() {
		return "no sandbox: a checkout of its own, without tokens in its environment"
	}
	if network {
		return "macOS sandbox: writes only to its checkout, temporary folders and build caches; network allowed"
	}
	return "macOS sandbox: writes only to its checkout, temporary folders and build caches; no network beyond this computer"
}

// sandboxCommand wraps a command in a macOS sandbox, where it may write only to the checkout, its own temporary
// folder, the system's temporary folders and build tools' caches, can't read credentials or what review-lens keeps,
// can't have another program act for it, and, unless network is on, reaches no other computer. Elsewhere it gives nil
// and the command runs as it is.
func sandboxCommand(argv []string, dir, work string, network bool) []string {
	if !sandboxAvailable() {
		return nil
	}
	real := func(p string) string {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		return p
	}
	home, _ := os.UserHomeDir()
	home = real(home)
	inHome := func(names ...string) []string {
		for i, name := range names {
			names[i] = real(filepath.Join(home, name)) // a build's cache is often a link to another disk
		}
		return names
	}
	dir, work, cache := real(dir), real(work), real(CacheDir())
	writable := append(inHome(".gradle", ".m2", ".konan", ".kotlin", "Library/Application Support/kotlin", ".java", ".android", ".cache", "Library/Caches", "Library/Developer", ".npm", ".yarn", ".pnpm-store", "Library/pnpm/store", ".bun", ".deno", ".cargo", ".rustup", "go", ".swiftpm", ".cocoapods", ".nuget", ".dotnet"),
		"/dev", "/private/var/folders", "/private/tmp", "/private/var/tmp")
	hidden := inHome(".ssh", ".aws", ".gnupg", ".config/gh", ".config/gcloud", ".azure", ".netrc", ".git-credentials", ".config/git/credentials", ".docker", ".kube", "Library/Keychains", ".claude.json", ".codex/auth.json", ".npmrc", ".pypirc", ".cargo/credentials", ".cargo/credentials.toml", ".gradle/daemon")
	// Programs outside the sandbox that do what they're asked through a socket: ssh's agent signs with your keys, and
	// Docker and tmux run commands. Gradle's daemons, above, take whoever knows what is in their folder.
	hidden = append(hidden, real("/private/var/run/docker.sock"), fmt.Sprintf("/private/tmp/tmux-%d", os.Getuid()))
	for name, inside := range map[string]string{"SSH_AUTH_SOCK": "", "GRADLE_USER_HOME": "daemon"} {
		if p := os.Getenv(name); p != "" {
			hidden = append(hidden, filepath.Join(real(p), inside))
		}
	}
	// What your own shell and builds start or act on, among the caches.
	yours := inHome(".cargo/bin", ".cargo/env", ".cargo/config", ".cargo/config.toml", "go/bin", ".bun/bin", ".deno/bin", ".deno/env", ".gradle/init.d", ".gradle/init.gradle", ".gradle/init.gradle.kts", ".gradle/gradle.properties", ".m2/settings.xml")
	// A folder with one of these in it could be moved to where the rules don't reach, and the checkout replaced.
	above := []string{dir, work}
	for _, p := range slices.Concat([]string{cache}, hidden, yours) {
		for p = filepath.Dir(p); !slices.Contains(above, p); p = filepath.Dir(p) {
			above = append(above, p)
		}
	}
	var b strings.Builder
	rule := func(what, filter string, values ...string) {
		b.WriteString("(" + what)
		for _, v := range values {
			b.WriteString(" (" + filter + ` "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `")`)
		}
		b.WriteString(")\n")
	}
	b.WriteString("(version 1)\n(allow default)\n(deny file-write*)\n")
	rule("allow file-write*", "subpath", writable...)
	// The pages' tokens are in here, with what the reader wrote. Of the sandbox's rules the last one that fits counts.
	rule("deny file-read-data file-write*", "subpath", cache)
	rule("allow file-read-data file-write*", "subpath", dir, work)
	rule("deny file-read* file-write* network-outbound", "subpath", hidden...)
	rule("deny file-write*", "subpath", yours...)
	b.WriteString("(deny network-outbound (regex #\"/com\\.apple\\.launchd\\.[^/]+/Listeners$\"))\n") // ssh's agent, whichever SSH_AUTH_SOCK names
	rule("deny file-write-unlink", "literal", above...)
	if !network {
		rule("deny network-outbound", "remote ip", "*:*")
		rule("allow network-outbound", "remote ip", "localhost:*")
	}
	// Whoever asks a page's server for the page can act as its reader.
	rule("deny network-outbound", "remote ip", pagePorts()...)
	b.WriteString("(deny lsopen appleevent-send user-preference-write)\n")
	return append([]string{"/usr/bin/sandbox-exec", "-p", b.String()}, argv...)
}

// pagePorts are the ports review-lens may answer at: the browser extension's, those a change's page gets, and the
// others in use now.
func pagePorts() []string {
	ports := []string{}
	for port := ExtensionPort; port < ServePort+100; port++ {
		ports = append(ports, fmt.Sprintf("*:%d", port))
	}
	for _, folder := range []string{"serve", "browser"} {
		sessions, _ := os.ReadDir(filepath.Join(CacheDir(), folder))
		for _, s := range sessions {
			if port, err := strconv.Atoi(strings.TrimSuffix(s.Name(), ".json")); err == nil && port > 0 && port < 1<<16 {
				ports = append(ports, fmt.Sprintf("*:%d", port))
			}
		}
	}
	return ports
}

// runSummary is one run in a line, for the agent.
func runSummary(r *Run) string {
	head := fmt.Sprintf("%s %s", r.ID, r.At)
	if r.Commit != "" {
		head += " (" + shortSHA(r.Commit) + ")"
	}
	switch r.State {
	case "queued", "running":
		return head + ": " + r.State
	case "error":
		return head + ": couldn't run: " + r.Error
	}
	out := fmt.Sprintf("%s: %s, exit %d, %.1f s", head, r.State, r.Exit, r.Seconds)
	for _, c := range r.Cases {
		line := "\n    case"
		if c.Name != "" {
			line += " " + fmt.Sprintf("%q", c.Name)
		}
		if c.Input != "" {
			line += " · input " + chatClip(c.Input, 200)
		}
		if c.Output != "" {
			line += " · output " + chatClip(c.Output, 300)
		}
		if c.Error != "" {
			line += " · error " + chatClip(firstLine(c.Error), 300)
		}
		out += line
	}
	return out
}

// experimentSummary is the experiment's newest attempt in text, for the agent.
func experimentSummary(x *Experiment) string {
	if x == nil {
		return ""
	}
	head := []string{}
	if x.Name != "" {
		head = append(head, fmt.Sprintf("%q", x.Name))
	}
	if x.Method != "" {
		head = append(head, x.Method)
	}
	head = append(head, "`"+chatClip(x.Command, 300)+"`", fmt.Sprintf("attempt %d", x.Attempt))
	out := []string{strings.Join(head, " · ")}
	for _, r := range x.Runs {
		if r.Attempt == x.Attempt {
			out = append(out, "  "+runSummary(r))
		}
	}
	for _, a := range x.Assumptions {
		out = append(out, "  assumed: "+a)
	}
	return strings.Join(out, "\n")
}

// runDetail is a finished run's output, cut to what the agent needs to read.
func runDetail(r *Run) string {
	out := []string{runSummary(r)}
	if r.Note != "" {
		out = append(out, "  "+r.Note)
	}
	if r.Stdout != "" {
		out = append(out, "  stdout:", indent(tailText(r.Stdout, 6000), "    "))
	}
	if r.Stderr != "" {
		out = append(out, "  stderr:", indent(tailText(r.Stderr, 6000), "    "))
	}
	for _, c := range r.Cases {
		if c.Trace != "" {
			out = append(out, fmt.Sprintf("  trace of %q:", c.Name), indent(chatClip(c.Trace, 3000), "    "))
		}
	}
	if strings.Contains(r.Stdout+r.Stderr, "sandbox_apply: Operation not permitted") {
		out = append(out, "  The command starts a sandbox of its own, which can't be done inside this one. For SwiftPM, --disable-sandbox leaves it out.")
	}
	return strings.Join(out, "\n")
}

func tailText(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return "…" + string(r[len(r)-n:])
}

func indent(s, prefix string) string {
	return prefix + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n"+prefix)
}
