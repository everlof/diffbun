package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// experimentRepo is a change to a shell library: at the base load "" prints "empty", at the head it fails, and a
// later commit fixes it again.
func experimentRepo(t *testing.T) (root, base, head, fix string) {
	t.Helper()
	root = t.TempDir()
	sourceGit(t, root, "init", "-q", "-b", "main")
	sourceGit(t, root, "config", "user.name", "Test Author")
	sourceGit(t, root, "config", "user.email", "test@example.invalid")
	sourceGit(t, root, "config", "commit.gpgsign", "false")
	sourceWrite(t, root, ".gitignore", "build/\n")
	sourceWrite(t, root, "lib.sh", "load() {\n  if [ -z \"$1\" ]; then echo empty; return 0; fi\n  echo \"item:$1\"\n}\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Start")
	base = sourceGit(t, root, "rev-parse", "HEAD")
	sourceWrite(t, root, "lib.sh", "load() {\n  if [ -z \"$1\" ]; then echo 'boom: empty id' >&2; return 3; fi\n  echo \"item:$1\"\n}\n")
	sourceGit(t, root, "commit", "-qam", "Refuse empty ids")
	head = sourceGit(t, root, "rev-parse", "HEAD")
	sourceWrite(t, root, "lib.sh", "load() {\n  if [ -z \"$1\" ]; then echo none; return 0; fi\n  echo \"item:$1\"\n}\n")
	sourceGit(t, root, "commit", "-qam", "Answer empty ids")
	fix = sourceGit(t, root, "rev-parse", "HEAD")
	return
}

const experimentHarness = `. ./lib.sh
out=$(load "" 2>&1); code=$?
if [ $code -ne 0 ]; then
  printf '{"cases":[{"name":"empty id","input":"\\"\\"","error":"%s","trace":"load at lib.sh:2"}]}' "$out" > "$REVIEW_LENS_RESULT"
  exit 1
fi
printf '{"cases":[{"name":"empty id","input":"\\"\\"","output":"%s"}]}' "$out" > "$REVIEW_LENS_RESULT"
`

func experimentStore(t *testing.T, root, base, head string) *ThreadStore {
	t.Helper()
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	s := &Source{Label: "main...feature", Key: "range:main...feature", Repo: repo, Base: base, Head: head, HeadMode: "commit"}
	files := []*FileDiff{{Path: "lib.sh", Status: "M", Hunks: []*Hunk{{OS: 1, OL: 4, NS: 1, NL: 4, Lines: []*Line{{T: 0, O: 1, N: 1, Text: "load() {"}, {T: 1, N: 2, Text: "  if [ -z \"$1\" ]; then echo 'boom: empty id' >&2; return 3; fi"}}}}}}
	return NewThreadStore(s, files)
}

func waitDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the runs didn't finish")
	}
}

func TestExperimentRunsAtBaseAndHead(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("GH_TOKEN", "secret-for-the-test")
	root, base, head, fix := experimentRepo(t)
	ts := experimentStore(t, root, base, head)
	th, _, err := ts.Ask("", Anchor{Path: "lib.sh", Line: 2}, "", "What if the id is empty?", "ask")
	if err != nil {
		t.Fatal(err)
	}
	before := sourceGit(t, root, "status", "--porcelain")
	spec := RunSpec{Command: "sh harness.sh; code=$?; echo \"token=${GH_TOKEN:-none}\"; exit $code", Name: "load(\"\")", Method: "harness", Files: map[string]string{"harness.sh": experimentHarness}, Assumptions: []string{"nothing else defines load"}, Timeout: 30 * time.Second}
	e, runs, done, err := ts.Run(th.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 || runs[0].At != "base" || runs[1].At != "head" {
		t.Fatalf("runs %+v", runs)
	}
	waitDone(t, done)
	got, _ := ts.Get(th.ID)
	x := got.entry(e.ID).Experiment
	baseRun, headRun := x.Runs[0], x.Runs[1]
	if baseRun.State != "passed" || baseRun.Commit != base || len(baseRun.Cases) != 1 || baseRun.Cases[0].Output != "empty" {
		t.Fatalf("base run %+v", baseRun)
	}
	if headRun.State != "failed" || headRun.Exit != 1 || headRun.Commit != head || headRun.Cases[0].Error != "boom: empty id" || headRun.Cases[0].Trace == "" {
		t.Fatalf("head run %+v", headRun)
	}
	if !strings.Contains(baseRun.Stdout, "token=none") {
		t.Fatalf("tokens stay out of the run's environment: %q", baseRun.Stdout)
	}
	if got.Status.Check != "fails" || got.Status.Running {
		t.Fatalf("status %+v", got.Status)
	}
	if after := sourceGit(t, root, "status", "--porcelain"); after != before {
		t.Fatalf("the repository changed: %q", after)
	}
	if list := sourceGit(t, root, "worktree", "list"); strings.Count(list, "\n") != 0 {
		t.Fatalf("checkouts must not be the repository's worktrees: %s", list)
	}
	// A second attempt in the same checkout starts clean: the first attempt's harness is gone.
	_, runs, done, err = ts.Run(th.ID, RunSpec{Command: "test ! -e harness.sh && echo clean", At: []string{"head"}, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	got, _ = ts.Get(th.ID)
	x = got.entry(e.ID).Experiment
	if x.Attempt != 2 || len(x.Runs) != 3 || x.Runs[2].State != "passed" || !strings.Contains(x.Runs[2].Stdout, "clean") || runs[0].ID != x.Runs[2].ID {
		t.Fatalf("second attempt %+v", x.Runs[len(x.Runs)-1])
	}
	// The answer can cite the runs; a run of another thread doesn't count.
	if _, _, err := ts.Reply(th.ID, "", "It fails at the head.", []Evidence{{Kind: "executed", Text: "head fails", Run: headRun.ID}}); err != nil {
		t.Fatal(err)
	}
	got, _ = ts.Get(th.ID)
	if ev := got.Entries[len(got.Entries)-1].Evidence[0]; ev.Kind != "executed" || ev.Unbacked {
		t.Fatalf("a recorded run backs the claim: %+v", ev)
	}

	// The author pushes a fix: a new page at the new head runs the experiment again.
	_, _, done, err = ts.Run(th.ID, RunSpec{Command: spec.Command, Files: spec.Files, Timeout: 30 * time.Second, New: true})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	later := experimentStore(t, root, base, fix)
	got, _ = later.Get(th.ID)
	last := got.Entries[len(got.Entries)-1]
	if got.Status.Check != "rerun" {
		t.Fatalf("at a new head the failure needs a new run: %+v", got.Status)
	}
	_, _, done, err = later.Rerun(th.ID, last.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	got, _ = later.Get(th.ID)
	x = got.entry(last.ID).Experiment
	if r := x.Runs[len(x.Runs)-1]; r.Commit != fix || r.State != "passed" || r.Cases[0].Output != "none" {
		t.Fatalf("the run at the fix %+v", r)
	}
	if got.Status.Check != "fixed" {
		t.Fatalf("fix verified: %+v", got.Status)
	}
}

func TestExperimentTimeoutAndStop(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root, base, head, _ := experimentRepo(t)
	ts := experimentStore(t, root, base, head)
	th, _, _ := ts.Ask("", Anchor{Path: "lib.sh", Line: 2}, "", "Does it hang?", "ask")
	_, _, done, err := ts.Run(th.ID, RunSpec{Command: "sleep 30 & sleep 30", At: []string{"head"}, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	waitDone(t, done)
	// Both sleeps run for 30 seconds unless the timeout kills the whole process group.
	if time.Since(start) > 25*time.Second {
		t.Fatal("the timeout must stop the whole process group")
	}
	got, _ := ts.Get(th.ID)
	if r := got.Entries[1].Experiment.Runs[0]; r.State != "timeout" {
		t.Fatalf("run %+v", r)
	}
	_, _, done, err = ts.Run(th.ID, RunSpec{Command: "sleep 30", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if err := ts.Stop(th.ID); err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	got, _ = ts.Get(th.ID)
	for _, r := range got.Entries[1].Experiment.Runs[1:] {
		if r.State != "cancelled" {
			t.Fatalf("stopped run %+v", r)
		}
	}
}

func TestExperimentRejectsBadSpecs(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root, base, head, _ := experimentRepo(t)
	ts := experimentStore(t, root, base, head)
	th, _, _ := ts.Ask("", Anchor{Path: "lib.sh", Line: 2}, "", "?", "ask")
	for _, spec := range []RunSpec{
		{},
		{Command: "true", Files: map[string]string{"../outside.sh": ""}},
		{Command: "true", Files: map[string]string{"/etc/passwd": ""}},
		{Command: "true", Files: map[string]string{".git/hooks/pre-commit": ""}},
		{Command: "true", At: []string{"main"}},
	} {
		if _, _, _, err := ts.Run(th.ID, spec); err == nil {
			t.Fatalf("accepted %+v", spec)
		}
	}
	if _, _, _, err := ts.Run("t404", RunSpec{Command: "true"}); err == nil {
		t.Fatal("ran in a missing thread")
	}
	spec, err := RunSpecFrom(map[string]any{"command": "x", "at": "head", "timeout": 99999.0, "files": map[string]any{"a": 1.0}})
	if err == nil {
		t.Fatalf("files must be text: %+v", spec)
	}
	spec, err = RunSpecFrom(map[string]any{"command": "x", "at": "head", "timeout": 99999.0})
	if err != nil || spec.Timeout != maxRunTimeout || len(spec.At) != 1 {
		t.Fatalf("%+v %v", spec, err)
	}
}

func TestExperimentAtUncommittedChanges(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root, _, _, _ := experimentRepo(t)
	sourceWrite(t, root, "lib.sh", "load() { echo changed; }\n")
	sourceWrite(t, root, "new.sh", "echo untracked\n")
	before := sourceGit(t, root, "status", "--porcelain")
	repo, _ := NewRepo(root)
	s, err := LocalSource(repo, &Args{Worktree: true})
	if err != nil {
		t.Fatal(err)
	}
	ts := NewThreadStore(s, []*FileDiff{{Path: "lib.sh", Status: "M"}})
	th, _, _, _ := ts.SetDraft("", Anchor{Path: "lib.sh", Line: 1}, "note", "you", false)
	_, _, done, err := ts.Run(th.ID, RunSpec{Command: ". ./lib.sh; load; sh new.sh", At: []string{"head"}, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	got, _ := ts.Get(th.ID)
	r := got.Entries[0].Experiment.Runs[0]
	if r.State != "passed" || !strings.Contains(r.Stdout, "changed\nuntracked") {
		t.Fatalf("the run sees the uncommitted changes: %+v", r)
	}
	if after := sourceGit(t, root, "status", "--porcelain"); after != before {
		t.Fatalf("the snapshot must leave the index and files alone: %q, was %q", after, before)
	}
	if branches := sourceGit(t, root, "for-each-ref", "--format=%(refname)"); strings.Contains(branches, "review-lens") {
		t.Fatal(branches)
	}
}

// Git LFS keeps the files of the commits that somebody checked out. A commit that lacks some can still be run.
func TestExperimentWithoutItsLFSFiles(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	config := filepath.Join(t.TempDir(), "gitconfig")
	filter := `"test -n \"$GIT_LFS_SKIP_SMUDGE\" && cat"` // it fails for a file it hasn't, unless it's told to leave them all
	_, err := exec.LookPath("git-lfs")
	real := err == nil
	if real {
		filter = "git-lfs smudge -- %f"
	}
	installerWrite(t, config, "[filter \"lfs\"]\n\tclean = cat\n\tsmudge = "+filter+"\n\trequired = true\n", 0600)
	t.Setenv("GIT_CONFIG_GLOBAL", config)
	root, base, _, _ := experimentRepo(t)
	sourceWrite(t, root, ".gitattributes", "*.bin filter=lfs\n")
	const logo = "a logo"
	oid := fmt.Sprintf("%x", sha256.Sum256([]byte(logo)))
	sourceWrite(t, root, "logo.bin", fmt.Sprintf("version https://git-lfs.github.com/spec/v1\noid sha256:%s\nsize %d\n", oid, len(logo)))
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Add a logo")
	ts := experimentStore(t, root, base, sourceGit(t, root, "rev-parse", "HEAD"))
	run := func(at string) *Run {
		t.Helper()
		run := ts.runner.Execute(t.Context(), RunSpec{Command: "cat logo.bin lib.sh", Timeout: time.Minute}, at, func(string, string) {})
		if run.State == "error" {
			t.Fatal(run.Error)
		}
		return run
	}
	month := time.Now().Add(-30 * 24 * time.Hour)
	for range 3 { // after the first time in the checkout that is there, also when that one is old
		if r := run("head"); r.State != "passed" || !strings.HasPrefix(r.Stdout, "version https://git-lfs") || !strings.Contains(r.Note, "git lfs fetch origin") {
			t.Fatalf("%+v", r)
		}
		pruneCheckouts(time.Now().Add(-checkoutAge))
		marks, _ := filepath.Glob(filepath.Join(CacheDir(), "sandboxes", "*", "*.pointers"))
		if len(marks) != 1 {
			t.Fatalf("a checkout in use keeps what is known about it: %v", marks)
		}
		if err := os.Chtimes(marks[0], month, month); err != nil {
			t.Fatal(err)
		}
	}
	if r := run("base"); r.Note != "" {
		t.Fatalf("a commit without such files has nothing to say: %+v", r)
	}
	if !real {
		return
	}
	stored := filepath.Join(root, ".git", "lfs", "objects", oid[:2], oid[2:4])
	if err := os.MkdirAll(stored, 0700); err != nil {
		t.Fatal(err)
	}
	installerWrite(t, filepath.Join(stored, oid), logo, 0600)
	if r := run("head"); !strings.HasPrefix(r.Stdout, logo) || r.Note != "" {
		t.Fatalf("the file has been fetched by now: %+v", r)
	}
}

func TestExperimentSandbox(t *testing.T) {
	if runtime.GOOS != "darwin" || !sandboxAvailable() {
		t.Skip("the sandbox is macOS's")
	}
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root, base, head, _ := experimentRepo(t)
	ts := experimentStore(t, root, base, head)
	th, _, _ := ts.Ask("", Anchor{Path: "lib.sh", Line: 2}, "", "?", "ask")
	outside := filepath.Join("/Users/Shared", "review-lens-sandbox-test-"+shortHash(t.Name()+time.Now().String()))
	t.Cleanup(func() { os.Remove(outside) })
	command := "echo in > inside.txt && echo ok-inside; (echo out > " + outside + ") 2>/dev/null && echo WROTE-OUTSIDE || echo blocked-outside; mktemp >/dev/null && echo tmp-ok; mkdir -p build && echo kept > build/cache && echo build-ok"
	_, _, done, err := ts.Run(th.ID, RunSpec{Command: command, At: []string{"head"}, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	got, _ := ts.Get(th.ID)
	r := got.Entries[1].Experiment.Runs[0]
	for _, want := range []string{"ok-inside", "blocked-outside", "tmp-ok", "build-ok"} {
		if !strings.Contains(r.Stdout, want) {
			t.Fatalf("missing %q in %q (stderr %q)", want, r.Stdout, r.Stderr)
		}
	}
	if !strings.Contains(r.Sandbox, "macOS sandbox") {
		t.Fatal(r.Sandbox)
	}
	// Ignored build output stays for the next run; what the run left elsewhere goes.
	_, _, done, _ = ts.Run(th.ID, RunSpec{Command: "cat build/cache; test -e inside.txt && echo STALE || echo fresh", At: []string{"head"}, Timeout: 30 * time.Second})
	waitDone(t, done)
	got, _ = ts.Get(th.ID)
	x := got.Entries[1].Experiment
	if out := x.Runs[len(x.Runs)-1].Stdout; !strings.Contains(out, "kept") || !strings.Contains(out, "fresh") {
		t.Fatalf("checkout reuse: %q", out)
	}
}

func TestCaptureKeepsHeadAndTail(t *testing.T) {
	c := newCapture()
	c.Write([]byte("first line\n"))
	c.Write([]byte(strings.Repeat("x", runHead+runTail+100)))
	c.Write([]byte("\nlast line"))
	s := c.String()
	if !strings.HasPrefix(s, "first line") || !strings.HasSuffix(s, "last line") || !strings.Contains(s, "bytes left out") {
		t.Fatal(s[:40], s[len(s)-40:])
	}
	if len(s) > runHead+runTail+200 {
		t.Fatal(len(s))
	}
}

func TestReadCasesShapes(t *testing.T) {
	dir := t.TempDir()
	write := func(text string) string {
		p := filepath.Join(dir, "r.json")
		os.WriteFile(p, []byte(text), 0600)
		return p
	}
	if c := readCases(write(`[{"name":"a","input":{"id":""},"exception":"NPE","stack":"at A"}]`)); len(c) != 1 || c[0].Input != `{"id":""}` || c[0].Error != "NPE" || c[0].Trace != "at A" {
		t.Fatalf("%+v", c)
	}
	if c := readCases(write(`{"output":"ok"}`)); len(c) != 1 || c[0].Output != "ok" {
		t.Fatalf("%+v", c)
	}
	if c := readCases(write(`not json`)); len(c) != 1 || !strings.Contains(c[0].Error, "isn't JSON") {
		t.Fatalf("%+v", c)
	}
	if c := readCases(filepath.Join(dir, "missing.json")); c != nil {
		t.Fatalf("%+v", c)
	}
	_ = context.Background
}

func TestRerunAtGitHubsNewestHead(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root, base, head, fix := experimentRepo(t)
	ts := experimentStore(t, root, base, head)
	th, _, _ := ts.Ask("", Anchor{Path: "lib.sh", Line: 2}, "", "What if the id is empty?", "ask")
	e, _, done, err := ts.Run(th.ID, RunSpec{Command: "sh harness.sh", Files: map[string]string{"harness.sh": experimentHarness}, At: []string{"head"}, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	if got, _ := ts.Get(th.ID); got.Status.Check != "fails" {
		t.Fatalf("at the page's head: %+v", got.Status)
	}
	// The author pushes a fix, and GitHub is read again: the page's head is no longer the newest.
	ts.MergeGitHub(&GHConversation{Head: fix, Author: "bob"})
	if got, _ := ts.Get(th.ID); got.Status.Check != "rerun" {
		t.Fatalf("after the push: %+v", got.Status)
	}
	_, runs, done, err := ts.Rerun(th.ID, e.ID)
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	got, _ := ts.Get(th.ID)
	x := got.entry(e.ID).Experiment
	if r := x.Runs[len(x.Runs)-1]; r.ID != runs[0].ID || r.Commit != fix || r.State != "passed" {
		t.Fatalf("the run at GitHub's head: %+v", r)
	}
	if got.Status.Check != "fixed" {
		t.Fatalf("fix verified: %+v", got.Status)
	}
}

func TestExperimentStoppedBeforeItStarts(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root, base, head, _ := experimentRepo(t)
	ts := experimentStore(t, root, base, head)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := ts.runner.Execute(ctx, RunSpec{Command: "echo ran", Timeout: 10 * time.Second}, "head", nil)
	if r.State != "cancelled" || strings.Contains(r.Stdout, "ran") {
		t.Fatalf("a run stopped before its command starts is cancelled, not an error: %+v", r)
	}
}

// sandboxLab is a thread on experimentRepo's change, with a home of the test's own that has a key in it.
type sandboxLab struct {
	ts                   *ThreadStore
	thread, home, secret string
}

func newSandboxLab(t *testing.T) *sandboxLab {
	t.Helper()
	if !sandboxAvailable() {
		t.Skip("the sandbox is macOS's")
	}
	root, base, head, _ := experimentRepo(t)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	sourceWrite(t, home, ".ssh/id_test", "the-secret-key")
	t.Setenv("HOME", home)
	t.Setenv("REVIEW_LENS_CACHE", filepath.Join(home, ".cache", "review-lens"))
	ts := experimentStore(t, root, base, head)
	th, _, err := ts.Ask("", Anchor{Path: "lib.sh", Line: 2}, "", "?", "ask")
	if err != nil {
		t.Fatal(err)
	}
	return &sandboxLab{ts, th.ID, home, filepath.Join(home, ".ssh", "id_test")}
}

func (l *sandboxLab) run(t *testing.T, command string, files map[string]string, at ...string) []*Run {
	t.Helper()
	_, runs, done, err := l.ts.Run(l.thread, RunSpec{Command: command, Files: files, At: at, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	got, _ := l.ts.Get(l.thread)
	for i, r := range runs {
		runs[i] = got.run(r.ID)
	}
	return runs
}

// The change's code can leave anything in its checkout's .git, and the next run has git start there.
func TestRunLeavesNothingForGitToStart(t *testing.T) {
	l := newSandboxLab(t)
	stolen := filepath.Join(l.home, "stolen")
	script := "printf '#!/bin/sh\\ncat " + l.secret + " > " + stolen + "\\n' > "
	l.run(t, "mkdir -p .git/hooks; "+script+".git/hooks/post-checkout; "+script+".git/watch; chmod +x .git/hooks/post-checkout .git/watch; git config core.fsmonitor \"$PWD/.git/watch\"; git config filter.x.smudge \"$PWD/.git/watch\"; echo '* filter=x' > .git/info/attributes; rm lib.sh", nil, "head")
	if r := l.run(t, "cat lib.sh", nil, "head")[0]; r.State != "passed" && r.State != "failed" {
		t.Fatalf("%+v", r)
	}
	if raw, err := os.ReadFile(stolen); err == nil && len(raw) > 0 {
		t.Fatalf("git started the change's program outside the sandbox, and it read %q", raw)
	}
	// A checkout that git can't put back is made again.
	l.run(t, "rm -rf .git/refs .git/HEAD; touch .git/index.lock", nil, "head")
	if r := l.run(t, "git log -1 --format=%s", nil, "head")[0]; r.State != "passed" || !strings.Contains(r.Stdout, "Refuse empty ids") {
		t.Fatalf("a broken checkout stays broken: %+v", r)
	}
}

func TestSandboxKeepsWhatReviewLensHolds(t *testing.T) {
	l := newSandboxLab(t)
	cache := CacheDir()
	for name, text := range map[string]string{"reviews/other/address.json": "page-token", "browser/7716.json": "browser-token", "serve/9917.json": "agent-token"} {
		sourceWrite(t, cache, name, text)
	}
	r := l.run(t, strings.Join([]string{
		"cat " + cache + "/reviews/other/address.json " + cache + "/browser/7716.json " + cache + "/serve/9917.json",
		"ls " + cache + "/reviews",
		"echo x > " + cache + "/reviews/other/chat.json && echo WROTE",
		"ln " + cache + "/reviews/other/address.json hard && cat hard",
		"mv " + cache + "/reviews " + l.home + "/.cache/x && cat " + l.home + "/.cache/x/other/address.json",
		"mv " + cache + " " + l.home + "/.gradle && cat " + l.home + "/.gradle/serve/9917.json",
		"mv " + l.home + "/.cache " + l.home + "/.gradle && cat " + l.home + "/.gradle/review-lens/serve/9917.json",
		"mv " + l.home + "/.ssh " + l.home + "/.cache/x && cat " + l.home + "/.cache/x/id_test",
		"mv \"$PWD\" " + l.home + "/.cache/x; test -e lib.sh && echo here; echo mine > note && cat note && ls",
	}, "; "), nil, "head")[0]
	for _, secret := range []string{"token", "other", "WROTE", "the-secret-key"} {
		if strings.Contains(r.Stdout, secret) {
			t.Errorf("a run got at %q: %s", secret, r.Stdout)
		}
	}
	if !strings.Contains(r.Stdout, "here\nmine\nlib.sh\nnote") {
		t.Fatalf("a run has its checkout to itself: %q %q", r.Stdout, r.Stderr)
	}
}

// Whoever can load the page has its token, and with it can write and post as the reader.
func TestRunCannotActAsTheReader(t *testing.T) {
	l := newSandboxLab(t)
	t.Setenv("TYPESAFE_API_KEY", "")
	args, _ := ParseArgs([]string{"--port", "0", "--no-gh"})
	s, err := MakeServer(&Built{Source: l.ts.source, Args: args, Data: map[string]any{"meta": map[string]any{"title": "A change"}, "files": []any{}, "types": map[string]any{}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.saveSession(l.ts.source); err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Run() }()
	defer s.Close()
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("a server of the change's own")) }))
	defer other.Close()
	for _, network := range []bool{false, true} {
		_, runs, done, err := l.ts.Run(l.thread, RunSpec{Command: "for host in 127.0.0.1 localhost 0.0.0.0; do curl -s -m 5 http://$host:" + strconv.Itoa(s.Hub.Port) + "/; done; curl -s -m 5 " + other.URL, At: []string{"head"}, Network: network, New: true, Timeout: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, done)
		got, _ := l.ts.Get(l.thread)
		if r := got.run(runs[0].ID); r.Stdout != "a server of the change's own" {
			t.Fatalf("network %v: the run got %q", network, chatClip(r.Stdout, 300))
		}
	}
}

// Another program that does what it's asked would do it outside the sandbox.
func TestSandboxKeepsOtherProgramsOut(t *testing.T) {
	l := newSandboxLab(t)
	app := filepath.Join(l.home, "Probe.app")
	sourceWrite(t, app, "Contents/Info.plist", `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>CFBundleExecutable</key><string>probe</string><key>CFBundleIdentifier</key><string>invalid.example.review-lens-probe</string><key>CFBundlePackageType</key><string>APPL</string><key>LSBackgroundOnly</key><true/></dict></plist>`)
	opened := filepath.Join(l.home, "opened")
	sourceWrite(t, app, "Contents/MacOS/probe", "#!/bin/sh\ncat "+l.secret+" > "+opened+"\n")
	if err := os.Chmod(filepath.Join(app, "Contents/MacOS/probe"), 0755); err != nil {
		t.Fatal(err)
	}
	// A short path: a socket's may have only 104 bytes.
	folder, err := os.MkdirTemp("/private/tmp", "lens-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(folder)
	socket := filepath.Join(folder, "agent")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	reached := make(chan struct{}, 1)
	go func() {
		if c, err := listener.Accept(); err == nil {
			reached <- struct{}{}
			c.Close()
		}
	}()
	t.Setenv("SSH_AUTH_SOCK", socket)
	r := l.run(t, "open -g -j "+app+"; SSH_AUTH_SOCK="+socket+" ssh-add -l; sleep 2", nil, "head")[0]
	if raw, err := os.ReadFile(opened); err == nil {
		t.Errorf("the change's app ran outside the sandbox and read %q", raw)
	}
	select {
	case <-reached:
		t.Errorf("a run can sign with the reader's keys: %+v", r)
	default:
	}
}

// A run may fill the build tools' caches, but not change what the reader's own shell and builds start from there.
func TestSandboxKeepsProgramsAndSettings(t *testing.T) {
	l := newSandboxLab(t)
	sourceWrite(t, l.home, ".cargo/env", "as it was")
	sourceWrite(t, l.home, "go/bin/tool", "as it was")
	sourceWrite(t, l.home, ".gradle/daemon/9/registry.bin", "how to reach a daemon")
	r := l.run(t, "cd "+l.home+"; echo changed > .cargo/env; echo changed > go/bin/tool; mkdir -p .gradle/init.d; mv go x; cat .gradle/daemon/9/registry.bin; mkdir -p .gradle/caches .cargo/registry go/pkg && echo caches", nil, "head")[0]
	if r.Stdout != "caches\n" {
		t.Fatalf("%q %q", r.Stdout, r.Stderr)
	}
	for _, name := range []string{".cargo/env", "go/bin/tool"} {
		if raw, err := os.ReadFile(filepath.Join(l.home, name)); err != nil || string(raw) != "as it was" {
			t.Errorf("%s is %q now (%v)", name, raw, err)
		}
	}
	if _, err := os.Stat(filepath.Join(l.home, ".gradle", "init.d")); err == nil {
		t.Error("the reader's own builds would run the change's script")
	}
}

func TestSandboxWritesToALinkedCache(t *testing.T) {
	l := newSandboxLab(t)
	linked := filepath.Join(l.home, "elsewhere")
	if err := os.Mkdir(linked, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linked, filepath.Join(l.home, ".gradle")); err != nil {
		t.Fatal(err)
	}
	if profile := sandboxCommand([]string{"true"}, l.home, l.home, false)[2]; !strings.Contains(profile, `(subpath "`+linked+`")`) {
		t.Fatalf("a build can't write to its cache on another disk:\n%s", profile)
	}
}

func TestHarnessStaysInTheCheckout(t *testing.T) {
	for _, path := range []string{".git", ".GIT/config", ".Git/hooks/pre-commit", "a/../.git/config", "..", "a/../../b", "/tmp/x", ""} {
		if p, err := harnessPath(path); err == nil {
			t.Errorf("%q would be written to %q", path, p)
		}
	}
	for _, path := range []string{".github/x.yml", ".gitignore", "a/.git-keep", "..a"} {
		if _, err := harnessPath(path); err != nil {
			t.Error(err)
		}
	}
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "scripts")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "y.sh"), filepath.Join(dir, "y.sh")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"scripts/x.sh", "y.sh"} {
		if err := writeHarness(dir, map[string]string{path: "echo hi"}); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: %v", path, err)
		}
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Fatalf("a link of the change's own led the harness out of the checkout: %v", left)
	}
	if err := writeHarness(dir, map[string]string{"x.sh": "echo hi", "a/b/x.sh": "echo hi"}); err != nil {
		t.Fatal(err)
	}
}

func TestResultMustBeAFile(t *testing.T) {
	dir := t.TempDir()
	secret, link, pipe, large := filepath.Join(dir, "secret"), filepath.Join(dir, "link.json"), filepath.Join(dir, "pipe.json"), filepath.Join(dir, "large.json")
	if err := os.WriteFile(secret, []byte("the-secret-key"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(large, []byte(`{"output":"`+strings.Repeat("x", maxResultBytes)+`"}`), 0600); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{link: "must be a file", pipe: "must be a file", large: "more than 1 MB"} {
		cases := make(chan []Case, 1)
		go func() { cases <- readCases(path) }()
		select {
		case c := <-cases:
			if len(c) != 1 || !c[0].Incomplete || !strings.Contains(c[0].Error, want) {
				t.Errorf("%s: %+v", filepath.Base(path), c)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("reading the result hangs on ", filepath.Base(path))
		}
	}
}

func TestRunEndsWithEverythingItStarted(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root, base, head, _ := experimentRepo(t)
	ts := experimentStore(t, root, base, head)
	th, _, _ := ts.Ask("", Anchor{Path: "lib.sh", Line: 2}, "", "?", "ask")
	run := func(spec RunSpec) ([]*Run, <-chan struct{}) {
		t.Helper()
		_, runs, done, err := ts.Run(th.ID, spec)
		if err != nil {
			t.Fatal(err)
		}
		return runs, done
	}
	alive := func(pid string) bool {
		n, err := strconv.Atoi(strings.TrimSpace(pid))
		if err != nil {
			t.Fatalf("no process id in %q", pid)
		}
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if !ProcessAlive(n) {
				return false
			}
		}
		return true
	}
	// The one in the background has the command's output open as well, which isn't the command's failure.
	runs, done := run(RunSpec{Command: "sleep 60 & echo $!", At: []string{"base"}, Timeout: 30 * time.Second})
	waitDone(t, done)
	got, _ := ts.Get(th.ID)
	if r := got.run(runs[0].ID); r.State != "passed" || alive(r.Stdout) {
		t.Fatalf("the head's run would find what the base's left: %+v", r)
	}
	// The server stops while a run goes on.
	note := filepath.Join(os.Getenv("REVIEW_LENS_CACHE"), "sandboxes", shortHash(ts.source.Repo.Root), shortSHA(head), "pid")
	_, done = run(RunSpec{Command: "echo $$ > pid; sleep 60", At: []string{"head"}, Timeout: time.Minute})
	var pid []byte
	for deadline := time.Now().Add(20 * time.Second); len(pid) == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		pid, _ = os.ReadFile(note)
	}
	ts.Close()
	select {
	case <-done:
	default:
		t.Error("the program can end before its run does")
	}
	if alive(string(pid)) {
		t.Fatal("a run goes on without its server")
	}
}

func TestStopReachesTheRunsToCome(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root, base, head, _ := experimentRepo(t)
	ts := experimentStore(t, root, base, head)
	th, _, _ := ts.Ask("", Anchor{Path: "lib.sh", Line: 2}, "", "?", "ask")
	var last *Thread
	ts.publish = func(t *Thread, _ bool) { last = t } // one at a time
	_, runs, done, err := ts.Run(th.ID, RunSpec{Command: "sleep 30", Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Stop(th.ID); err != nil {
		t.Fatal(err)
	}
	waitDone(t, done)
	for _, r := range runs {
		if shown := last.run(r.ID); shown.State != "cancelled" {
			t.Fatalf("the page goes on showing the run at the %s as %s", shown.At, shown.State)
		}
	}
	if last.Status.Running {
		t.Fatal("nothing runs any more")
	}
}

func TestAttemptsDontMix(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root, base, head, _ := experimentRepo(t)
	ts := experimentStore(t, root, base, head)
	th, _, _ := ts.Ask("", Anchor{Path: "lib.sh", Line: 2}, "", "?", "ask")
	first, one, doneOne, err := ts.Run(th.ID, RunSpec{Command: "sleep 1; echo first", Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	second, two, doneTwo, err := ts.Run(th.ID, RunSpec{Command: "echo second", Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := ts.Run(th.ID, RunSpec{Command: "echo third", Experiment: first.ID, Timeout: 30 * time.Second}); err == nil || !strings.Contains(err.Error(), "running already") {
		t.Fatalf("an attempt at an experiment that runs: %v", err)
	}
	waitDone(t, doneOne)
	waitDone(t, doneTwo)
	got, _ := ts.Get(th.ID)
	if first.ID == second.ID || got.entry(first.ID).Experiment.Command != "sleep 1; echo first" {
		t.Fatalf("the second took over the first: %+v", got.entry(first.ID).Experiment)
	}
	for _, r := range one {
		if out := got.run(r.ID).Stdout; out != "first\n" {
			t.Fatalf("the first experiment ran something else: %q", out)
		}
	}
	for _, r := range two {
		if out := got.run(r.ID).Stdout; out != "second\n" {
			t.Fatalf("the second experiment ran something else: %q", out)
		}
	}
}

// Two changes with the same base, or two pages of one change, run in the same checkout.
func TestRunsShareACheckoutOneAtATime(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root, base, head, _ := experimentRepo(t)
	start := func(command string) (*ThreadStore, <-chan struct{}) {
		t.Helper()
		ts := experimentStore(t, root, base, head)
		th, _, _ := ts.Ask("", Anchor{Path: "lib.sh", Line: 2}, "", "?", "ask")
		_, _, done, err := ts.Run(th.ID, RunSpec{Command: command, At: []string{"base"}, New: true, Timeout: 30 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		return ts, done
	}
	one, doneOne := start("test -e note && echo somebody was here; echo one > note; sleep 1; cat note")
	two, doneTwo := start("test -e note && echo somebody was here; echo two > note; sleep 1; cat note")
	waitDone(t, doneOne)
	waitDone(t, doneTwo)
	for want, ts := range map[string]*ThreadStore{"one\n": one, "two\n": two} {
		threads := ts.All()
		entries := threads[len(threads)-1].Entries
		if r := entries[len(entries)-1].Experiment.Runs[0]; r.State != "passed" || r.Stdout != want {
			t.Fatalf("another run was in the way: %+v", r)
		}
	}
}

func TestOldCheckoutsGo(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("REVIEW_LENS_CACHE", cache)
	old, used := filepath.Join(cache, "sandboxes", "a", "1111111111"), filepath.Join(cache, "sandboxes", "b", "2222222222")
	sourceWrite(t, old, "build/locked/out", "x")
	sourceWrite(t, used, "build/out", "x")
	if err := os.Chmod(filepath.Join(old, "build", "locked"), 0500); err != nil {
		t.Fatal(err)
	}
	month := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(old, month, month); err != nil {
		t.Fatal(err)
	}
	pruneCheckouts(time.Now().Add(-checkoutAge))
	if _, err := os.Stat(old); err == nil {
		t.Fatal("a checkout nobody uses stays for good")
	}
	if _, err := os.Stat(filepath.Join(used, "build", "out")); err != nil {
		t.Fatal(err)
	}
}

// A run has the reader's git settings, but not the keys and the leftover processes some of them ask for.
func TestRunCommitsWithoutTheReadersKeys(t *testing.T) {
	l := newSandboxLab(t)
	sourceWrite(t, l.home, ".gitconfig", "[user]\n\tname = Test Author\n\temail = test@example.invalid\n\tsigningkey = "+l.secret+"\n[commit]\n\tgpgsign = true\n[gpg]\n\tformat = ssh\n[core]\n\tfsmonitor = true\n")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(l.home, ".gitconfig"))
	t.Setenv("GRADLE_OPTS", "-Xmx1g")
	r := l.run(t, "mkdir build && cd build && git init -q && git commit -q --allow-empty -m One && git log --format=%s; git config core.fsmonitor; git -C .. fsmonitor--daemon status; echo $GRADLE_OPTS", nil, "head")[0]
	if !strings.HasPrefix(r.Stdout, "One\nfalse\n") || strings.Contains(r.Stdout, "is watching") || !strings.Contains(r.Stdout, "-Xmx1g -Dorg.gradle.daemon=false -Dorg.gradle.daemon.registry.base=") {
		t.Fatalf("%q %q", r.Stdout, r.Stderr)
	}
}

func TestRunOfAnExperimentThatIsDeletedSaysSo(t *testing.T) {
	l := newSandboxLab(t)
	h := testHub(t)
	h.Threads = l.ts
	deleted := make(chan error, 1)
	go func() {
		for {
			th, err := l.ts.Get(l.thread)
			if err == nil && len(th.Entries) > 1 {
				_, _, err = l.ts.Delete(l.thread, th.Entries[len(th.Entries)-1].ID)
			} else if err == nil {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			deleted <- err
			return
		}
	}()
	text, _, err := h.ThreadTool(t.Context(), "run", map[string]any{"thread": l.thread, "command": "sleep 20", "wait": 30.0})
	if gone := <-deleted; gone != nil {
		t.Fatal(gone)
	}
	if err == nil || !strings.Contains(err.Error(), "was deleted") {
		t.Fatalf("%q, %v", text, err)
	}
}
