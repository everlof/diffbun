package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunByAgentReadsWhatAgentsSet(t *testing.T) {
	for _, name := range []string{"CLAUDECODE", "AI_AGENT", "CODEX_THREAD_ID", "REVIEW_LENS_AGENT"} {
		t.Setenv(name, "")
	}
	if RunByAgent() {
		t.Fatal("no agent set anything")
	}
	t.Setenv("CODEX_THREAD_ID", "thread")
	if !RunByAgent() {
		t.Fatal("Codex runs it")
	}
	t.Setenv("REVIEW_LENS_AGENT", "0")
	if RunByAgent() {
		t.Fatal("REVIEW_LENS_AGENT=0 decides")
	}
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("REVIEW_LENS_AGENT", "1")
	if !RunByAgent() {
		t.Fatal("REVIEW_LENS_AGENT=1 decides")
	}
}
func TestAgentServesWhereATerminalWouldOpenThePage(t *testing.T) {
	for _, c := range []struct {
		argv  []string
		serve bool
	}{
		{nil, true}, {[]string{"--pr", "717", "-o", "page.html"}, true}, {[]string{"--open"}, true},
		{[]string{"--no-open"}, false}, {[]string{"--no-open", "--serve"}, true}, {[]string{"--estimate"}, false}, {[]string{"-"}, false},
	} {
		a, err := ParseArgs(c.argv)
		if err != nil || AgentServes(a) != c.serve {
			t.Fatal(c.argv, err)
		}
	}
}
func TestHandOffOpensTheReviewInTheAgentsMCPServer(t *testing.T) {
	m, _ := testMCP(t)
	folder := filepath.Join(CacheDir(), "mcp")
	stop, err := m.ListenForHandoff()
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	// Listings of a process that has gone, and of one whose parent isn't the one listed, don't count.
	for name, s := range map[string]map[string]any{"gone.json": {"pid": -1, "parent": os.Getppid()}, "other.json": {"pid": os.Getpid(), "parent": os.Getppid() + 1, "started": "9999"}} {
		raw, _ := json.Marshal(s)
		os.WriteFile(filepath.Join(folder, name), raw, 0600)
	}
	// This test is both the MCP server and the command, so the server's parent is the command's nearest ancestor.
	mcp := AgentMCP()
	if mcp == nil || asInt(mcp["pid"]) != os.Getpid() || asInt(mcp["parent"]) != os.Getppid() {
		t.Fatal(mcp)
	}
	if _, err := os.Stat(filepath.Join(folder, "gone.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the listing of a process that has gone stays")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fix.patch"), []byte(serverTestPatch), 0600); err != nil {
		t.Fatal(err)
	}
	argv := []string{"fix.patch", "-o", "page.html", "--top", "0", "--port", "0", "--no-gh"}
	wrong := cloneObject(mcp)
	wrong["token"] = "wrong"
	if _, err := HandOff(wrong, argv, dir, false, true); err == nil || !strings.Contains(err.Error(), "wrong token") {
		t.Fatal(err)
	}
	text, err := HandOff(mcp, argv, dir, false, true)
	if err != nil {
		t.Fatal(err)
	}
	hub, err := m.NeedHub()
	if err != nil || !strings.Contains(text, "Serving "+hub.URL) {
		t.Fatal(text, err)
	}
	if agent := hub.Status()["agent"]; agent != "joining" {
		t.Fatalf("the agent asked for the page, and the page says %q", agent)
	}
	if _, err := os.Stat(filepath.Join(dir, "page.html")); err != nil {
		t.Fatal("relative paths are the command's:", err)
	}
	stop()
	os.Remove(filepath.Join(folder, "other.json"))
	if AgentMCP() != nil {
		t.Fatal("a stopped server stays listed")
	}
	var gone *AgentGone
	if _, err := HandOff(mcp, argv, dir, false, true); !errors.As(err, &gone) {
		t.Fatal("a stopped server must read as gone, so the command serves the page itself:", err)
	}
}
func TestHubIdleTimeCountsPagesAndTheAgent(t *testing.T) {
	h, err := NewHub(nil, 0, "", "")
	if err != nil {
		t.Fatal(err)
	}
	h.pageAt = time.Now().Add(-time.Hour)
	if h.IdleFor() < 59*time.Minute {
		t.Fatal(h.IdleFor())
	}
	h.AgentActs()
	if h.IdleFor() > time.Minute {
		t.Fatal("the agent acted just now")
	}
	q, _ := h.Subscribe()
	h.agentAt = time.Time{}
	if h.IdleFor() != 0 {
		t.Fatal("a page is open")
	}
	h.Unsubscribe(q)
	if h.IdleFor() > time.Minute {
		t.Fatal("the page left just now")
	}
}
