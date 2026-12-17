package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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
