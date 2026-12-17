package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var MCPProtocols = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

type RPCError struct {
	Code    int
	Message string
}

func (e *RPCError) Error() string { return e.Message }

// ChannelLoaded deliberately never inspects parent command lines: those can
// contain credentials. Without an explicit opt-in, wait is the safe fallback.
func ChannelLoaded() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("REVIEW_LENS_CHANNEL"))) {
	case "", "0", "false", "no":
		return false
	default:
		return true
	}
}

type LensMCP struct {
	out       io.Writer
	writeMu   sync.Mutex
	mu        sync.Mutex
	lifecycle sync.Mutex
	server    *LensServer
	channel   bool
	pushed    int
	waited    map[int]bool
	calls     map[string]context.CancelFunc
	wg        sync.WaitGroup
	closing   bool
}

func NewLensMCP(out io.Writer) *LensMCP {
	return &LensMCP{out: out, channel: ChannelLoaded(), waited: map[int]bool{}, calls: map[string]context.CancelFunc{}}
}
func (m *LensMCP) Send(message map[string]any) {
	raw, err := json.Marshal(message)
	if err != nil {
		return
	}
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	_, _ = m.out.Write(append(raw, '\n'))
}
func (m *LensMCP) NeedHub() (*Hub, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.server == nil {
		return nil, errors.New("no review is open; open one first")
	}
	return m.server.Hub, nil
}
func (m *LensMCP) CloseReview() {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	m.closeReviewLocked()
}
func (m *LensMCP) closeReviewLocked() {
	m.mu.Lock()
	server := m.server
	m.server = nil
	m.mu.Unlock()
	if server != nil {
		server.Close()
	}
}
func (m *LensMCP) Finish() {
	m.mu.Lock()
	m.closing = true
	for _, cancel := range m.calls {
		cancel()
	}
	m.mu.Unlock()
	m.CloseReview()
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
	}
}
func rpcID(v any) string { b, _ := json.Marshal(v); return string(b) }
func (m *LensMCP) Run(ctx context.Context, in io.Reader) error {
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64<<10), 16<<20)
	for scanner.Scan() {
		if ctx.Err() != nil {
			break
		}
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		var value any
		if err := json.Unmarshal([]byte(raw), &value); err != nil {
			m.Send(map[string]any{"jsonrpc": "2.0", "id": nil, "error": map[string]any{"code": -32700, "message": "not JSON"}})
			continue
		}
		batch, ok := value.([]any)
		if !ok {
			batch = []any{value}
		}
		for _, one := range batch {
			request, ok := one.(map[string]any)
			if !ok {
				continue
			}
			method := asString(request["method"])
			id, hasID := request["id"]
			if method == "notifications/cancelled" {
				key := rpcID(asMap(request["params"])["requestId"])
				m.mu.Lock()
				if cancel := m.calls[key]; cancel != nil {
					cancel()
				}
				m.mu.Unlock()
				continue
			}
			if method == "" || !hasID {
				continue
			}
			callCtx, cancel := context.WithCancel(ctx)
			key := rpcID(id)
			m.mu.Lock()
			if m.closing {
				m.mu.Unlock()
				cancel()
				continue
			}
			if previous := m.calls[key]; previous != nil {
				previous()
			}
			m.calls[key] = cancel
			m.wg.Add(1)
			m.mu.Unlock()
			go func(request map[string]any, key string, cancel context.CancelFunc) {
				defer m.wg.Done()
				defer cancel()
				defer func() { m.mu.Lock(); delete(m.calls, key); m.mu.Unlock() }()
				m.Answer(callCtx, request)
			}(request, key, cancel)
		}
	}
	return scanner.Err()
}
func (m *LensMCP) Answer(ctx context.Context, request map[string]any) {
	response := map[string]any{"jsonrpc": "2.0", "id": request["id"]}
	defer func() {
		if r := recover(); r != nil {
			response["error"] = map[string]any{"code": -32603, "message": "internal error"}
			delete(response, "result")
		}
		m.Send(response)
	}()
	result, err := m.Handle(ctx, asString(request["method"]), asMap(request["params"]))
	if err != nil {
		code := -32603
		var rpc *RPCError
		if errors.As(err, &rpc) {
			code = rpc.Code
		}
		response["error"] = map[string]any{"code": code, "message": err.Error()}
	} else {
		response["result"] = result
	}
}
func (m *LensMCP) Handle(ctx context.Context, method string, params map[string]any) (map[string]any, error) {
	switch method {
	case "initialize":
		protocol := MCPProtocols[0]
		for _, p := range MCPProtocols {
			if p == asString(params["protocolVersion"]) {
				protocol = p
				break
			}
		}
		return map[string]any{"protocolVersion": protocol, "capabilities": map[string]any{"tools": map[string]any{}, "experimental": map[string]any{"claude/channel": map[string]any{}}}, "serverInfo": map[string]any{"name": "review-lens", "version": Version}, "instructions": protocolHelp["instructions"]}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": protocolHelp["tools"]}, nil
	case "tools/call":
		return m.Call(ctx, asString(params["name"]), asMap(params["arguments"]))
	}
	return nil, &RPCError{-32601, "no method " + method}
}
func (m *LensMCP) Call(ctx context.Context, name string, args map[string]any) (map[string]any, error) {
	known := false
	for _, tool := range asSlice(protocolHelp["tools"]) {
		if asString(asMap(tool)["name"]) == name {
			known = true
			break
		}
	}
	if !known {
		return nil, &RPCError{-32602, "no tool " + name}
	}
	text, err := m.tool(ctx, name, args)
	response := map[string]any{}
	if err != nil {
		response["isError"] = true
		text = "review-lens: " + err.Error()
	}
	response["content"] = []any{map[string]any{"type": "text", "text": text}}
	return response, nil
}
func (m *LensMCP) push(hub *Hub, entry map[string]any) {
	m.mu.Lock()
	if m.server == nil || m.server.Hub != hub || m.closing {
		m.mu.Unlock()
		return
	}
	id := asInt(entry["id"])
	m.pushed = max(m.pushed, id)
	m.mu.Unlock()
	content := asString(entry["text"])
	if summary := asString(asMap(entry["state"])["summary"]); summary != "" {
		content += "\n\n(Their page: " + summary + ".)"
	}
	m.Send(map[string]any{"jsonrpc": "2.0", "method": "notifications/claude/channel", "params": map[string]any{"content": content, "meta": map[string]any{"msg_id": strconv.Itoa(id)}}})
}
func (m *LensMCP) answered(h *Hub, replyTo any) {
	replied := asInt(replyTo)
	m.mu.Lock()
	if m.server == nil || m.server.Hub != h {
		m.mu.Unlock()
		return
	}
	pushed, waited := m.pushed, m.waited[replied]
	m.mu.Unlock()
	if replied > 0 && replied <= pushed && !waited {
		h.SetChannel(true)
	}
	if h.Channel() && pushed > 0 {
		h.Ack(pushed)
	} else if replied > 0 {
		h.Ack(replied)
	}
	h.PublishStatus()
}
func (m *LensMCP) page(ctx context.Context, cmd map[string]any) (map[string]any, error) {
	h, err := m.NeedHub()
	if err != nil {
		return nil, err
	}
	result, err := h.AskPage(ctx, []any{cmd}, "agent", 30*time.Second, "")
	if err != nil {
		return nil, err
	}
	if len(result) != 1 {
		return nil, errors.New("expected one page result")
	}
	reply := asMap(result[0])
	if !asBool(reply["ok"]) {
		message := asString(reply["error"])
		if message == "" {
			message = "the page refused"
		}
		return nil, errors.New(message)
	}
	delete(reply, "ok")
	return reply, nil
}
func mcpBuildArgs(args map[string]any) ([]string, error) {
	cwd := asString(args["cwd"])
	if cwd == "" {
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return nil, err
		}
	}
	if strings.HasPrefix(cwd, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		cwd = filepath.Join(home, strings.TrimPrefix(cwd, "~/"))
	}
	cwd, err := filepath.Abs(cwd)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(cwd)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("repository folder is unavailable: %s", cwd)
	}
	argv := []string{}
	for _, arg := range asSlice(args["args"]) {
		s := asString(arg)
		if s != "--serve" && s != "--open" {
			argv = append(argv, s)
		}
	}
	parsed, err := ParseArgs(argv)
	if err != nil {
		return nil, err
	}
	sources := map[string]string{}
	for _, source := range parsed.Sources {
		if source == "-" {
			return nil, errors.New("MCP open cannot read a patch from stdin; pass a patch file")
		}
		if !filepath.IsAbs(source) {
			path := filepath.Join(cwd, source)
			if info, err := os.Stat(path); err == nil && !info.IsDir() {
				sources[source] = path
			}
		}
	}
	hasRepo := false
	for i := 0; i < len(argv); i++ {
		key, value, inline := strings.Cut(argv[i], "=")
		switch key {
		case "--repo", "--output", "-o", "--json":
			if key == "--repo" {
				hasRepo = true
			}
			if !inline {
				i++
				if i >= len(argv) {
					break
				}
				value = argv[i]
			}
			if value != "" && value != "-" && !filepath.IsAbs(value) {
				value = filepath.Join(cwd, value)
			}
			if inline {
				argv[i] = key + "=" + value
			} else {
				argv[i] = value
			}
		default:
			if replacement := sources[argv[i]]; replacement != "" {
				argv[i] = replacement
			}
		}
	}
	if !hasRepo {
		argv = append(argv, "--repo", cwd)
	}
	return argv, nil
}
func (m *LensMCP) open(ctx context.Context, args map[string]any) (string, error) {
	m.lifecycle.Lock()
	defer m.lifecycle.Unlock()
	argv, err := mcpBuildArgs(args)
	if err != nil {
		if errors.Is(err, errHelp) {
			return cliHelp, nil
		}
		if errors.Is(err, errVersion) {
			return "review-lens " + Version, nil
		}
		return "", err
	}
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	var output bytes.Buffer
	built, err := BuildWithOutput(argv, &output)
	if err != nil {
		return "", err
	}
	if built == nil {
		return strings.TrimSpace(output.String()), nil
	}
	PrintSummary(built, &output)
	m.mu.Lock()
	closing := m.closing
	m.mu.Unlock()
	if closing || ctx.Err() != nil {
		return "", context.Canceled
	}
	m.closeReviewLocked()
	server, err := MakeServer(built)
	if err != nil {
		return "", err
	}
	// The agent's MCP server owns the review: a later review-lens command for the change hands it back here.
	server.Hub.Owner = map[string]any{"kind": "mcp", "pid": os.Getpid()}
	server.session, err = WriteSession(server.Hub, built.Source)
	if err != nil {
		server.Close()
		return "", err
	}
	h := server.Hub
	h.SetChannel(m.channel)
	// Updating from the page opens the review again here, with the same arguments, so the agent keeps it.
	reopen := cloneObject(args)
	reopen["open_browser"] = false
	h.mu.Lock()
	h.onUpdate = func() error {
		go func() { _, _ = m.open(context.Background(), reopen) }()
		return nil
	}
	h.mu.Unlock()
	h.SetOnAgentMessage(func(entry map[string]any) { m.push(h, entry) })
	m.mu.Lock()
	m.server = server
	m.pushed = 0
	m.waited = map[int]bool{}
	m.mu.Unlock()
	go func() { _ = server.Run() }()
	openBrowser := asBool(args["open_browser"])
	for _, a := range stringList(args["args"]) {
		openBrowser = openBrowser || a == "--open"
	}
	if openBrowser {
		go server.OpenWhenAlone()
	}
	how := "Call `wait` to hear from the reader, unless their messages arrive as <channel source=\"review-lens\"> events."
	if m.channel {
		how = "The reader's messages will arrive as <channel source=\"review-lens\"> events."
	}
	jev := ""
	if h.Jev.Ready() {
		jev = " Jev is in the chat too: it changes the page and finds lines when asked."
	}
	share := ""
	if h.ShareURL != "" {
		share = "\nProxy address: " + h.ShareURL + " (configure Tailscale Serve separately)."
	}
	adds, dels := 0, 0
	for _, f := range built.Files {
		adds += f.Count(1)
		dels += f.Count(2)
	}
	summary := fmt.Sprintf("review-lens: %d files, +%d -%d", len(built.Files), adds, dels)
	if strings.TrimSpace(output.String()) != "" {
		summary = strings.TrimSpace(output.String())
	}
	return "Serving " + h.URL + " ." + share + "\n\n" + summary + "\n\n" + how + jev, nil
}
func (m *LensMCP) tool(ctx context.Context, name string, args map[string]any) (string, error) {
	if name == "open" {
		return m.open(ctx, args)
	}
	if name == "close" {
		m.CloseReview()
		return "Stopped serving the page.", nil
	}
	hub, err := m.NeedHub()
	if err != nil {
		return "", err
	}
	if ThreadTools[name] {
		text, msgs, err := hub.ThreadTool(ctx, name, args)
		if err != nil {
			return "", err
		}
		for _, id := range msgs {
			m.answered(hub, id)
		}
		return text, nil
	}
	switch name {
	case "say":
		text := strings.TrimSpace(asString(args["text"]))
		if text == "" {
			return "", errors.New("nothing to say")
		}
		hub.AgentActs()
		hub.Post("agent", chatTruncate(text, 20000), nil)
		m.answered(hub, args["reply_to"])
		if asInt(hub.Status()["pages"]) > 0 {
			return "Said it.", nil
		}
		return "Said it. No page is open now; it shows when one opens.", nil
	case "do":
		cmds, ok := args["commands"].([]any)
		if c, isObject := args["commands"].(map[string]any); isObject {
			cmds = []any{c}
			ok = true
		}
		if !ok || len(cmds) == 0 {
			return "", errors.New("commands needs page commands, such as [{\"do\": \"state\"}]")
		}
		timeout, err := boundedSeconds(args["timeout"], 30, 1, 120)
		if err != nil {
			return "", err
		}
		hub.AgentActs()
		results, err := hub.AskPage(ctx, cmds, "agent", timeout, asString(args["label"]))
		if err != nil {
			return "", err
		}
		m.answered(hub, args["reply_to"])
		if len(results) == 1 {
			return prettyJSON(results[0]), nil
		}
		return prettyJSON(results), nil
	case "lines":
		cmd := map[string]any{"do": "lines"}
		for k, v := range args {
			if v != nil && v != "" {
				cmd[k] = v
			}
		}
		result, err := m.page(ctx, cmd)
		if err != nil {
			return "", err
		}
		lines := asSlice(result["lines"])
		out := []string{}
		for _, l := range lines {
			out = append(out, formatLine(asMap(l), false))
		}
		more := ""
		if asBool(result["more"]) {
			more = fmt.Sprintf("; the first %d are listed", len(lines))
		}
		out = append(out, fmt.Sprintf("%d %s%s", asInt(result["total"]), plural(asInt(result["total"]), "line"), more))
		return strings.Join(out, "\n"), nil
	case "state", "files", "notes":
		cmd := map[string]any{"do": name}
		if name == "files" {
			cmd["all"] = asBool(args["all"])
		}
		result, err := m.page(ctx, cmd)
		if err != nil {
			return "", err
		}
		return prettyJSON(result[name]), nil
	case "find":
		question := strings.Join(strings.Fields(asString(args["question"])), " ")
		if question == "" {
			return "", errors.New("find needs a question")
		}
		paths, err := matchingChatPaths(hub.Jev.Files, stringList(args["paths"]))
		if err != nil {
			return "", err
		}
		found, err := hub.Find(question, paths, "agent", asString(args["name"]), !asBool(args["mark"]))
		if err != nil {
			return "", err
		}
		out := []string{}
		for _, l := range asSlice(found["lines"]) {
			out = append(out, formatLine(asMap(l), true))
		}
		return strings.Join(append(out, FoundText(found)), "\n"), nil
	case "wait":
		timeout, err := boundedSeconds(args["timeout"], 1200, 0, 1500)
		if err != nil {
			return "", err
		}
		msgs := hub.Take(ctx, timeout)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if len(msgs) == 0 {
			return "Nobody wrote in the chat before the timeout. Call wait again to keep listening.", nil
		}
		hub.Ack(asInt(msgs[len(msgs)-1]["id"]))
		m.mu.Lock()
		for _, msg := range msgs {
			m.waited[asInt(msg["id"])] = true
		}
		m.mu.Unlock()
		out := []string{}
		for _, msg := range msgs {
			out = append(out, fmt.Sprintf("The reader wrote (msg_id %d):", asInt(msg["id"])))
			for _, line := range strings.Split(asString(msg["text"]), "\n") {
				out = append(out, "> "+line)
			}
			out = append(out, "")
		}
		if summary := asString(asMap(msgs[len(msgs)-1]["state"])["summary"]); summary != "" {
			out = append(out, "Their page: "+summary+".", "")
		}
		last := msgs[len(msgs)-1]
		if thread := asString(last["thread"]); thread != "" {
			out = append(out, fmt.Sprintf("Answer in thread %s with `reply`, `run` code there to find out, or `draft` the comment; then call `wait` again.", thread))
		} else {
			out = append(out, fmt.Sprintf("Answer with `say` (reply_to %d), change the page with `do`, then call `wait` again.", asInt(last["id"])))
		}
		return strings.Join(out, "\n"), nil
	case "history":
		n := asInt(args["n"])
		if n == 0 {
			n = 30
		}
		out := []string{}
		for _, msg := range hub.History(n) {
			out = append(out, fmt.Sprintf("[%d] %s: %s", asInt(msg["id"]), asString(msg["from"]), asString(msg["text"])))
		}
		if len(out) == 0 {
			return "The chat is empty.", nil
		}
		return strings.Join(out, "\n"), nil
	}
	return "", fmt.Errorf("no tool %s", name)
}
func RunMCP(argv []string) error {
	if len(argv) > 0 {
		return errors.New("mcp takes no arguments")
	}
	server := NewLensMCP(os.Stdout)
	if stop, err := server.ListenForHandoff(); err == nil {
		defer stop()
	} else {
		fmt.Fprintln(os.Stderr, "review-lens mcp: reviews that review-lens commands open won't come here:", err)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	finished := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = os.Stdin.Close()
		case <-finished:
		}
	}()
	err := server.Run(ctx, os.Stdin)
	close(finished)
	server.Finish()
	if ctx.Err() != nil {
		return nil
	}
	return err
}
