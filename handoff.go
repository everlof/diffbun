package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// When an agent runs review-lens in its shell, the page opens in that agent's own review-lens MCP server, as if the
// agent had called the open tool: the agent answers the chat with its MCP tools, its shell gets the prompt back, and
// the server stops with the agent's session. Each MCP server lists itself in the cache with its parent, which is the
// agent, and the command looks for the one whose parent is the nearest of its own ancestors. Without one, the
// command serves the page from a process of its own in the background.

const DetachedIdle = 30 * time.Minute
const DetachedReady = "  With no page open and no agent listening for 30 minutes, it stops by itself."

// joinsEnv tells a detached server that an agent joins its chat next.
const joinsEnv = "REVIEW_LENS_JOINS"

// RunByAgent says whether a coding agent runs this command, from what agents put in their commands' environment:
// Claude Code sets CLAUDECODE and AI_AGENT, and Codex CODEX_THREAD_ID. REVIEW_LENS_AGENT=1 or 0 decides instead.
func RunByAgent() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("REVIEW_LENS_AGENT"))) {
	case "1", "true", "yes":
		return true
	case "0", "false", "no":
		return false
	}
	for _, name := range []string{"CLAUDECODE", "AI_AGENT", "CODEX_THREAD_ID"} {
		if os.Getenv(name) != "" {
			return true
		}
	}
	return false
}

// AgentServes says whether an agent's command serves its page with the chat: wherever a terminal would have the
// page opened in the browser, and when it asks to serve. With --no-open it only writes the page, as for a script.
func AgentServes(a *Args) bool {
	if a.Estimate || slices.Contains(a.Sources, "-") {
		return false
	}
	return a.Serve || a.Open == nil || *a.Open
}

// parentOf is a process's parent, from ps, which macOS and Linux both have. It asks about that process alone: with
// thousands of them, a list of all can take ps minutes on a busy computer.
func parentOf(ctx context.Context, pid int) int {
	out, err := exec.CommandContext(ctx, "ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0
	}
	parent, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return parent
}

// AgentMCP finds the review-lens MCP server of the agent that runs this command: the one listed with the nearest of
// this process's ancestors as its parent.
func AgentMCP() map[string]any {
	folder := filepath.Join(CacheDir(), "mcp")
	entries, _ := os.ReadDir(folder)
	listed := map[int][]map[string]any{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(folder, entry.Name())
		s, err := readSession(path)
		if err != nil {
			continue
		}
		pid, parent := asInt(s["pid"]), asInt(s["parent"])
		if !ProcessAlive(pid) {
			_ = os.Remove(path)
			continue
		}
		if parent > 1 {
			listed[parent] = append(listed[parent], s)
		}
	}
	if len(listed) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for p, seen := os.Getppid(), map[int]bool{}; p > 1 && !seen[p]; p = parentOf(ctx, p) {
		seen[p] = true
		slices.SortFunc(listed[p], func(a, b map[string]any) int { return strings.Compare(asString(b["started"]), asString(a["started"])) })
		for _, s := range listed[p] {
			if parentOf(ctx, asInt(s["pid"])) == p { // or its number belongs to another process now
				return s
			}
		}
	}
	return nil
}

// ListenForHandoff lists this MCP server where its agent's review-lens commands find it, and opens the reviews they
// hand it. The function it returns takes the server off the list.
func (m *LensMCP) ListenForHandoff() (func(), error) {
	token, err := randomToken(32, false)
	if err != nil {
		return nil, err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/open" {
			serverError(w, 404, errors.New("not found"))
			return
		}
		if !SecretMatches(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), token) {
			serverError(w, 403, errors.New("wrong token"))
			return
		}
		body, err := readBody(w, r)
		if err != nil {
			serverError(w, 400, err)
			return
		}
		text, err := m.open(r.Context(), body)
		if err != nil {
			serverError(w, 422, err)
			return
		}
		if asBool(body["joins"]) {
			m.joins()
		}
		writeJSON(w, 200, map[string]any{"text": text})
	})}
	info := map[string]any{"pid": os.Getpid(), "parent": os.Getppid(), "url": "http://" + listener.Addr().String() + "/", "token": token, "started": time.Now().Format(time.RFC3339Nano), "version": Version}
	path, err := writePrivateJSON(filepath.Join(CacheDir(), "mcp"), strconv.Itoa(os.Getpid())+".json", info)
	if err != nil {
		listener.Close()
		return nil, err
	}
	go func() { _ = server.Serve(listener) }()
	return func() {
		_ = os.Remove(path)
		_ = server.Close()
	}, nil
}

// HandOff has the agent's MCP server open the review, as its open tool would. joins says that it's the agent itself
// that asks, and not a terminal. When that server has gone, the error is an AgentGone.
func HandOff(mcp map[string]any, argv []string, cwd string, open, joins bool) (string, error) {
	got, err := AgentCall(context.Background(), mcp, "POST", "/open", map[string]any{"args": argv, "cwd": cwd, "open_browser": open, "joins": joins}, 30*time.Minute)
	if err != nil {
		return "", err
	}
	return asString(got["text"]), nil
}

// ServeForAgent serves the page for the agent that runs this command, from its MCP server or else in the
// background, and says how to take part in the chat.
func ServeForAgent(argv []string, a *Args) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	open := a.Open == nil || *a.Open
	if mcp := AgentMCP(); mcp != nil {
		text, err := HandOff(mcp, argv, cwd, open, true)
		if err == nil {
			fmt.Println("review-lens: this review opened in your review-lens MCP server, so its tools drive the page and its chat:\n`wait` (or channel events) for what the reader writes, `say` to answer, `do` to change the page.")
			fmt.Println()
			fmt.Println(text)
			return nil
		}
		var gone *AgentGone
		if !errors.As(err, &gone) {
			return err
		}
	}
	return serveDetached(argv, open, false, joinsEnv+"=1")
}

// ServeDetached serves the page from a process of its own, which outlives this command, and prints what that
// process says up to the point where it serves. In a terminal that shows how far it is, and Ctrl-C stops it.
func ServeDetached(argv []string, open bool) error { return serveDetached(argv, open, false) }

func serveDetached(argv []string, open, staged bool, env ...string) error {
	watched := isTerminal()
	said, err := startDetached(argv, open, staged, func(text string) {
		if watched {
			fmt.Print(text)
		}
	}, env...)
	if err != nil && !watched {
		fmt.Fprint(os.Stderr, said)
	} else if err == nil && !watched {
		fmt.Println(said)
	}
	return err
}

// startDetached starts that process and gives all it said once it serves or has failed. tell gets the same as it
// comes.
func startDetached(argv []string, open, staged bool, tell func(string), env ...string) (said string, err error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	folder := filepath.Join(CacheDir(), "serve")
	if err = os.MkdirAll(folder, 0700); err != nil {
		return "", err
	}
	log, err := os.CreateTemp(folder, "detached-*.log")
	if err != nil {
		return "", err
	}
	args := []string{"--serve"} // in front, since what follows a -- is a source
	if open {
		args = append(args, "--open")
	}
	cmd := exec.Command(exe, append(args, argv...)...)
	cmd.Env = append(os.Environ(), "REVIEW_LENS_AGENT=0", "REVIEW_LENS_DETACHED="+log.Name(), stagedEnv+"=", joinsEnv+"=")
	if staged {
		cmd.Env = append(cmd.Env, stagedEnv+"=1")
	}
	cmd.Env = append(cmd.Env, env...)
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // so the agent's shell can end without ending it
	err = cmd.Start()
	log.Close()
	if err != nil {
		os.Remove(log.Name())
		return "", err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	interrupted := make(chan os.Signal, 1)
	signal.Notify(interrupted, os.Interrupt)
	defer signal.Stop(interrupted)
	read := func() bool {
		raw, _ := os.ReadFile(log.Name())
		now, ready := string(raw), false
		if i := strings.Index(now, DetachedReady); i >= 0 {
			now, ready = now[:i+len(DetachedReady)], true
		}
		if len(now) > len(said) {
			tell(now[len(said):])
			said = now
		}
		return ready
	}
	for {
		if read() {
			tell("\n")
			return said, nil
		}
		select {
		case err := <-exited:
			read()
			os.Remove(log.Name())
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return said, &AgentExitError{Code: exit.ExitCode()} // it said why
			}
			return said, err
		case <-interrupted:
			// It has a session of its own, which the terminal's Ctrl-C doesn't reach, and can be paying for scores.
			_ = cmd.Process.Signal(syscall.SIGTERM)
			select {
			case <-exited:
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
			}
			os.Remove(log.Name())
			return said, &AgentExitError{Code: 130}
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// stopSignals are the signals that end a server: Ctrl-C, a request to stop, and the end of its terminal, unless it
// was started to go on after that.
func stopSignals() []os.Signal {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		signals = append(signals, syscall.SIGHUP)
	}
	return signals
}
