package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// With this set the test binary is the program, so a test runs commands as a shell does, detached servers included.
func init() {
	if os.Getenv("REVIEW_LENS_TEST_PROGRAM") != "" {
		main()
		os.Exit(0)
	}
}

// programFixture is a repository with a feature branch, a cache of the test's own and a browser that opens nothing.
func programFixture(t *testing.T) (root, bin string) {
	t.Helper()
	root = sourceFixture(t)
	bin = sourceGHFixture(t, root)
	if err := os.WriteFile(filepath.Join(bin, "open"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REVIEW_LENS_TEST_PROGRAM", "1")
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("REVIEW_LENS_ROOTS", t.TempDir())
	t.Setenv("REVIEW_LENS_AGENT", "0")
	t.Setenv("TYPESAFE_API_KEY", "")
	return root, bin
}

func sessionsLeft() []string {
	left, _ := filepath.Glob(filepath.Join(CacheDir(), "serve", "*"))
	return left
}

// served waits for the page that a program serves, and stops it when the test ends.
func served(t *testing.T) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if s, err := FindSession(""); err == nil {
			t.Cleanup(func() { _ = syscall.Kill(asInt(s["pid"]), syscall.SIGTERM) })
			return s
		}
	}
	t.Fatal("nothing is served")
	return nil
}

func endsWithin(t *testing.T, cmd *exec.Cmd, limit time.Duration, what string) {
	t.Helper()
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(limit):
		_ = cmd.Process.Kill()
		t.Fatal(what)
	}
}

func TestServerEndsWithItsTerminal(t *testing.T) {
	root, _ := programFixture(t)
	cmd := exec.Command(os.Args[0], "main...feature", "--serve", "--no-open", "--no-gh", "--repo", root)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	served(t)
	if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	endsWithin(t, cmd, 10*time.Second, "the server outlives its terminal")
	if left := sessionsLeft(); len(left) > 0 {
		t.Fatalf("an agent would still find the page that has gone: %v", left)
	}
}

func TestServerStopsWhileItMakesThePage(t *testing.T) {
	root, bin := programFixture(t)
	gh := string(installerRead(t, filepath.Join(bin, "gh")))
	installerWrite(t, filepath.Join(bin, "gh"), strings.Replace(gh, "'pr view')", "'pr view') sleep 8;", 1), 0755)
	if out, err := exec.Command(os.Args[0], "acme/mobile-app#1", "--open", "--repo", root).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	pid := asInt(served(t)["pid"])
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(6 * time.Second); ProcessAlive(pid) && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	if left := sessionsLeft(); ProcessAlive(pid) || len(left) > 0 {
		t.Fatalf("alive: %v, left behind: %v", ProcessAlive(pid), left)
	}
}

func TestMCPServerEndsWhenAsked(t *testing.T) {
	programFixture(t)
	cmd := exec.Command(os.Args[0], "mcp")
	in, err := cmd.StdinPipe() // stays open: the client that asks it to stop can be waiting for it
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(in, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	if line, err := bufio.NewReader(out).ReadString('\n'); err != nil {
		t.Fatal(line, err)
	}
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	endsWithin(t, cmd, 10*time.Second, "the server goes on until its input ends")
}

func TestSourceAfterADoubleDashIsServed(t *testing.T) {
	root, _ := programFixture(t)
	t.Setenv("REVIEW_LENS_AGENT", "1")
	out, err := exec.Command(os.Args[0], "--no-gh", "--repo", root, "-o", filepath.Join(t.TempDir(), "page.html"), "--", "main...feature").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "serving http://127.0.0.1:") {
		t.Fatalf("%v\n%s", err, out)
	}
	served(t)
}

// An agent's shell is no terminal, so the list ends with the name that opens the first one.
func TestPullRequestsAreListed(t *testing.T) {
	root, bin := programFixture(t)
	installerWrite(t, filepath.Join(bin, "gh"), `#!/bin/sh
case "$*" in
'search prs --review-requested=@me '*) echo '[{"number":12,"title":"Try a payment again","author":{"login":"author"},"updatedAt":"2026-01-02T03:04:05Z","url":"https://github.com/acme/mobile-app/pull/12","repository":{"nameWithOwner":"acme/mobile-app"}}]' ;;
'search prs --author=@me '*) echo '[]' ;;
'pr list -R acme/server '*) echo '[{"number":7,"title":"Start faster","author":{"login":"author"},"updatedAt":"2026-01-02T03:04:05Z","url":"https://github.com/acme/server/pull/7"}]' ;;
*) echo "asked for $*" >&2; exit 1 ;;
esac
`, 0755)
	waiting := []string{"Waiting for your review", "Try a payment again", "review-lens acme/mobile-app#12\n"}
	for _, tc := range []struct {
		dir  string
		args []string
		want []string
	}{
		{root, []string{"prs"}, waiting},
		{root, []string{"prs", "acme/server"}, []string{"Open in acme/server", "Start faster", "review-lens acme/server#7\n"}},
		{t.TempDir(), nil, waiting},
	} {
		cmd := exec.Command(os.Args[0], tc.args...)
		cmd.Dir = tc.dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v\n%s", tc.args, err, out)
		}
		for _, want := range tc.want {
			if !strings.Contains(string(out), want) {
				t.Errorf("%v doesn't say %q:\n%s", tc.args, want, out)
			}
		}
	}
}

// While a detached process scores, the terminal shows what it says, and Ctrl-C ends it.
func TestDetachedScoringIsSeenAndStopped(t *testing.T) {
	root, _ := programFixture(t)
	asked, gone := make(chan struct{}, 16), make(chan struct{}, 16)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		asked <- struct{}{}
		<-r.Context().Done()
		gone <- struct{}{}
	}))
	defer api.Close()
	t.Setenv("ANTHROPIC_BASE_URL", api.URL)
	t.Setenv("ANTHROPIC_API_KEY", "test-only")
	var mu sync.Mutex
	seen := ""
	go func() {
		<-asked
		time.Sleep(300 * time.Millisecond)
		mu.Lock()
		if !strings.Contains(seen, "AI scoring:") {
			t.Errorf("nothing says what goes on: %q", seen)
		}
		mu.Unlock()
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
	}()
	_, err := startDetached([]string{"main...feature", "--ai", "--yes", "--no-gh", "--repo", root}, false, false, func(text string) {
		mu.Lock()
		seen += text
		mu.Unlock()
	})
	if exit, ok := err.(*AgentExitError); !ok || exit.Code != 130 {
		t.Fatalf("Ctrl-C should end the command with 130: %v", err)
	}
	select {
	case <-gone:
	case <-time.After(5 * time.Second):
		t.Fatal("the scoring goes on")
	}
	if left := sessionsLeft(); len(left) > 0 {
		t.Fatalf("left behind: %v", left)
	}
}

// Somebody whose agent opens the page shouldn't be asked to bring one in, but somebody who opened it themselves should.
func TestThePageExpectsTheAgentThatOpenedIt(t *testing.T) {
	root, _ := programFixture(t)
	open := func(agent string) map[string]any {
		t.Helper()
		cmd := exec.Command(os.Args[0], "main...feature", "--no-gh", "--open", "--repo", root)
		cmd.Env = append(os.Environ(), "REVIEW_LENS_AGENT="+agent)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return served(t)
	}
	state := func(session map[string]any) string {
		t.Helper()
		status, err := AgentCall(t.Context(), session, "GET", "/agent/status", nil, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		return asString(status["agent"])
	}
	if got := state(open("0")); got != "none" {
		t.Fatalf("from a terminal: %q", got)
	}
	session := open("1")
	if got := state(session); got != "joining" {
		t.Fatalf("from an agent: %q", got)
	}
	if out, err := exec.Command(os.Args[0], "--session", strconv.Itoa(asInt(session["port"])), "say", "Reading it now").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if got := state(session); got != "working" {
		t.Fatalf("it wrote in the chat: %q", got)
	}
}

// The next server takes the page's address before it reads the pull request, so an update that can't work must not start.
func TestUpdateThatCannotWorkLeavesThePage(t *testing.T) {
	root, bin := programFixture(t)
	if out, err := exec.Command(os.Args[0], "acme/mobile-app#1", "--open", "--repo", root).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	url := asString(served(t)["url"])
	get := func() string {
		response, err := http.Get(url)
		if err != nil {
			return err.Error()
		}
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		return string(raw)
	}
	var token []string
	for deadline := time.Now().Add(20 * time.Second); token == nil && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if page := get(); strings.Contains(page, "Load safely") {
			token = regexp.MustCompile(`"token":"([^"]+)"`).FindStringSubmatch(page)
		}
	}
	if token == nil {
		t.Fatal("the page never came")
	}
	if err := os.Remove(filepath.Join(bin, "pr.json")); err != nil {
		t.Fatal(err)
	}
	request, _ := http.NewRequest(http.MethodPost, url+"api/update", strings.NewReader("{}"))
	request.Header.Set("X-Lens-Token", token[1])
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("the page should say why it can't be made again: %d", response.StatusCode)
	}
	if page := get(); !strings.Contains(page, "Load safely") {
		t.Fatal("the page that works should stay")
	}
}

func TestPageHearsOfAnUpdateThatFailed(t *testing.T) {
	root, _ := programFixture(t)
	h := testHub(t)
	h.newHead = "def"
	events, _ := h.Subscribe()
	argv := []string{"no-such-branch", "--ai", "--yes", "--no-gh", "--repo", root}
	a, err := ParseArgs(argv)
	if err != nil {
		t.Fatal(err)
	}
	if err := relaunch(h, argv, a)(); err != nil {
		t.Fatal(err)
	}
	said, offered := "", false
	for deadline := time.After(20 * time.Second); said == "" || !offered; {
		select {
		case raw := <-events:
			var ev map[string]any
			if err := json.Unmarshal(raw, &ev); err != nil {
				t.Fatal(err)
			}
			switch {
			case ev["type"] == "newHead":
				offered = ev["head"] == "def"
			case strings.Contains(asString(asMap(ev["msg"])["text"]), "stays as it is"):
				said = asString(asMap(ev["msg"])["text"])
			}
		case <-deadline:
			t.Fatalf("the page heard %q; offered again: %v", said, offered)
		}
	}
	if !strings.Contains(said, "no-such-branch") {
		t.Fatalf("it should say why: %q", said)
	}
}
