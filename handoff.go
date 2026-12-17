package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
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

// processParents maps each process to its parent, from ps, which macOS and Linux both have.
func processParents() map[int]int {
	parents := map[int]int{}
	out, err := exec.Command("ps", "-A", "-o", "pid=,ppid=").Output()
	if err != nil {
		return parents
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			continue
		}
		pid, e1 := strconv.Atoi(fields[0])
		ppid, e2 := strconv.Atoi(fields[1])
		if e1 == nil && e2 == nil {
			parents[pid] = ppid
		}
	}
	return parents
}

// ancestors are this process's parent, its parent's parent and so on, nearest first.
func ancestors(parents map[int]int) []int {
	out := []int{}
	seen := map[int]bool{}
	for p := os.Getppid(); p > 1 && !seen[p]; p = parents[p] {
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// AgentMCP finds the review-lens MCP server of the agent that runs this command: the one listed with the nearest of
// this process's ancestors as its parent.
func AgentMCP() map[string]any {
	parents := processParents()
	folder := filepath.Join(CacheDir(), "mcp")
	entries, _ := os.ReadDir(folder)
	listed := map[int]map[string]any{}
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
		if parent <= 1 || parents[pid] != parent { // its number may belong to another process now
			continue
		}
		if old := listed[parent]; old == nil || asString(s["started"]) > asString(old["started"]) {
			listed[parent] = s
		}
	}
	for _, p := range ancestors(parents) {
		if s := listed[p]; s != nil {
			return s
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

// HandOff has the agent's MCP server open the review, as its open tool would. When that server has gone, the error
// is an AgentGone.
func HandOff(mcp map[string]any, argv []string, cwd string, open bool) (string, error) {
	got, err := AgentCall(context.Background(), mcp, "POST", "/open", map[string]any{"args": argv, "cwd": cwd, "open_browser": open}, 30*time.Minute)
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
		text, err := HandOff(mcp, argv, cwd, open)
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
	return ServeDetached(argv, open)
}

// ServeDetached serves the page from a process of its own, which outlives this command, and prints what that
// process says up to the point where it serves.
func ServeDetached(argv []string, open bool) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	folder := filepath.Join(CacheDir(), "serve")
	if err = os.MkdirAll(folder, 0700); err != nil {
		return err
	}
	log, err := os.CreateTemp(folder, "detached-*.log")
	if err != nil {
		return err
	}
	args := append(append([]string{}, argv...), "--serve")
	if open {
		args = append(args, "--open")
	}
	cmd := exec.Command(exe, args...)
	cmd.Env = append(os.Environ(), "REVIEW_LENS_AGENT=0", "REVIEW_LENS_DETACHED="+log.Name())
	cmd.Stdout, cmd.Stderr = log, log
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} // so the agent's shell can end without ending it
	err = cmd.Start()
	log.Close()
	if err != nil {
		os.Remove(log.Name())
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	for {
		raw, _ := os.ReadFile(log.Name())
		if i := strings.Index(string(raw), DetachedReady); i >= 0 {
			fmt.Println(string(raw[:i+len(DetachedReady)]))
			return nil
		}
		select {
		case err := <-exited:
			raw, _ = os.ReadFile(log.Name())
			os.Remove(log.Name())
			fmt.Fprint(os.Stderr, string(raw))
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return &AgentExitError{Code: exit.ExitCode()} // it said why
			}
			return err
		case <-time.After(100 * time.Millisecond):
		}
	}
}
