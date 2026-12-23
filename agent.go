package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

type AgentExitError struct {
	Code    int
	Message string
}

func (e *AgentExitError) Error() string { return e.Message }
func (e *AgentExitError) ExitCode() int { return e.Code }

type AgentGone struct{ Err error }

func (e *AgentGone) Error() string { return e.Err.Error() }
func (e *AgentGone) Unwrap() error { return e.Err }
func IsAgentCommand(s string) bool {
	if strings.HasPrefix(s, "--session=") {
		return true
	}
	switch s {
	case "wait", "say", "do", "lines", "state", "files", "notes", "js", "find", "threads", "thread", "reply", "draft", "run", "history", "status", "stop", "commands", "--session":
		return true
	}
	return false
}
func ProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
func readSession(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s map[string]any
	if err = json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("invalid review session: %w", err)
	}
	if s == nil {
		return nil, errors.New("invalid review session")
	}
	return s, nil
}

// SessionPath turns a server's port or address, as the page shows them, into its session file. Paths pass unchanged.
func SessionPath(s string) string {
	port := s
	if u, err := url.Parse(s); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		port = u.Port()
	}
	if n, err := strconv.Atoi(port); err == nil && n > 0 && n <= 65535 {
		return filepath.Join(CacheDir(), "serve", strconv.Itoa(n)+".json")
	}
	return s
}
func FindSession(path string) (map[string]any, error) {
	if path == "" {
		path = os.Getenv("REVIEW_LENS_SESSION")
	}
	if path != "" {
		s, err := readSession(SessionPath(path))
		if errors.Is(err, os.ErrNotExist) && SessionPath(path) != path {
			return nil, fmt.Errorf("no review page is being served at %s", path)
		}
		return s, err
	}
	pages, err := servedPages()
	if err != nil {
		return nil, err
	}
	if len(pages) == 0 {
		return nil, errors.New("no review page is being served; start one with review-lens --serve")
	}
	return pages[0], nil
}

// servedPages are the sessions of the pages that are served now, the one served last first.
func servedPages() ([]map[string]any, error) {
	entries, err := os.ReadDir(filepath.Join(CacheDir(), "serve"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	type candidate struct {
		path     string
		modified time.Time
	}
	candidates := []candidate{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		candidates = append(candidates, candidate{filepath.Join(CacheDir(), "serve", entry.Name()), info.ModTime()})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].modified.After(candidates[j].modified) })
	pages := []map[string]any{}
	for _, candidate := range candidates {
		s, err := readSession(candidate.path)
		if err == nil && ProcessAlive(asInt(s["pid"])) {
			pages = append(pages, s)
		}
	}
	return pages, nil
}

// otherPages are the pages served now besides this session's, by what a person or an agent needs to tell them apart.
func otherPages(session map[string]any) []any {
	pages, _ := servedPages()
	others := []any{}
	for _, s := range pages {
		if s["token"] != session["token"] {
			others = append(others, map[string]any{"title": pageName(s), "url": s["url"]})
		}
	}
	return others
}

// pageName is what a session's page shows: its title, with the pull request's number where it has one. Somebody else
// wrote the title, and what a terminal would take for a command isn't part of it.
func pageName(session map[string]any) string {
	title := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, asString(session["title"]))
	label := asString(session["label"])
	if title == "" || strings.Contains(title, label) {
		return cmp.Or(title, label, "the review page")
	}
	return title + " (" + label + ")"
}

var agentTransport = &http.Transport{Proxy: nil, DialContext: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext, ResponseHeaderTimeout: 0, MaxIdleConnsPerHost: 4}

func AgentCall(ctx context.Context, session map[string]any, method, path string, body any, timeout time.Duration) (map[string]any, error) {
	base, err := url.Parse(asString(session["url"]))
	if err != nil || base == nil || base.Scheme != "http" || base.User != nil || (base.Hostname() != "127.0.0.1" && base.Hostname() != "localhost") || base.Port() == "" {
		return nil, errors.New("the review session must name a local HTTP server")
	}
	token := asString(session["token"])
	if token == "" {
		return nil, errors.New("the review session has no agent token")
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = strings.NewReader(string(raw))
	}
	request, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(base.String(), "/")+path, reader)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: agentTransport, CheckRedirect: func(req *http.Request, via []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, fmt.Errorf("the review page's server at %s didn't answer within %s", base.Host, timeout.Round(time.Second))
	}
	if err != nil {
		return nil, &AgentGone{err}
	}
	defer response.Body.Close()
	var result map[string]any
	err = json.NewDecoder(io.LimitReader(response.Body, 32<<20)).Decode(&result)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		detail := asString(result["error"])
		if detail == "" {
			detail = fmt.Sprintf("HTTP %d", response.StatusCode)
		}
		return nil, errors.New(detail)
	}
	if err != nil {
		return nil, fmt.Errorf("invalid server response: %w", err)
	}
	return result, nil
}
func AgentRun(ctx context.Context, session map[string]any, cmds []any, timeout time.Duration) ([]any, error) {
	got, err := AgentCall(ctx, session, "POST", "/agent/do", map[string]any{"cmds": cmds, "timeout": timeout.Seconds()}, timeout+15*time.Second)
	if err != nil {
		return nil, agentError(err)
	}
	return asSlice(got["results"]), nil
}
func AgentRunOne(ctx context.Context, session map[string]any, cmd map[string]any) (map[string]any, error) {
	results, err := AgentRun(ctx, session, []any{cmd}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	if len(results) != 1 {
		return nil, errors.New("expected one page result")
	}
	result := asMap(results[0])
	if !asBool(result["ok"]) {
		message := asString(result["error"])
		if message == "" {
			message = "the page refused"
		}
		return nil, errors.New(message)
	}
	return result, nil
}
func agentError(err error) error {
	var gone *AgentGone
	if errors.As(err, &gone) {
		return fmt.Errorf("the review page's server has stopped (%s)", gone)
	}
	return err
}

// nextServer is the server that took over the change from one that stopped: the change was launched again, or the
// reader pressed Update in the page. Its agent goes on there, with the messages nobody had taken.
func nextServer(session map[string]any, wait time.Duration) map[string]any {
	id := asString(session["review"])
	for deadline := time.Now().Add(wait); id != ""; time.Sleep(100 * time.Millisecond) {
		if s := LiveReview(id); s != nil && s["token"] != session["token"] && asString(s["started"]) >= asString(session["started"]) {
			return s
		}
		if time.Now().After(deadline) {
			break
		}
	}
	return nil
}
func prettyJSON(v any) string {
	raw, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		return "null"
	}
	return string(raw)
}
func formatLine(l map[string]any, probability bool) string {
	where := fmt.Sprintf("%s:%d", asString(l["path"]), asInt(l["line"]))
	if asString(l["side"]) == "old" {
		where += " (old)"
	}
	if probability {
		return fmt.Sprintf("%s\t%.2f\t%s", where, asFloat(l["p"]), asString(l["text"]))
	}
	score := ""
	if l["score"] != nil {
		score = fmt.Sprint(l["score"])
	}
	return fmt.Sprintf("%s\t%s\t%s %s", where, score, asString(l["change"]), chatTruncate(strings.TrimSpace(asString(l["text"])), 240))
}
func describeAgent(got, session map[string]any) string {
	title := asString(got["title"])
	if title == "" {
		title = asString(session["title"])
	}
	out := []string{fmt.Sprintf("The reader wrote in the review page for %q (%s):", title, asString(got["url"])), ""}
	browser := asString(got["browserSession"])
	if browser != "" {
		out[0] = fmt.Sprintf("The reader wrote on %s, %q (%s). Use --session %d for this PR.", asString(got["pr"]), title, asString(got["url"]), asInt(session["port"]))
	}
	msgs := asSlice(got["messages"])
	for _, msg := range msgs {
		for _, line := range strings.Split(asString(asMap(msg)["text"]), "\n") {
			out = append(out, "> "+line)
		}
		out = append(out, "")
	}
	if len(msgs) > 0 {
		summary := asString(asMap(asMap(msgs[len(msgs)-1])["state"])["summary"])
		if summary != "" {
			out = append(out, "Their page: "+summary+".", "")
		}
	}
	threads := []string{}
	for _, msg := range msgs {
		if thread := asString(asMap(msg)["thread"]); thread != "" && !slices.Contains(threads, thread) {
			threads = append(threads, thread)
		}
	}
	steps := AgentSteps(asInt(session["port"]), false)
	if len(threads) > 0 {
		if len(threads) > 1 {
			out = append(out, "They asked in threads "+strings.Join(threads, ", ")+": answer each in its own.", "")
		}
		chat := slices.ContainsFunc(msgs, func(msg any) bool { return asString(asMap(msg)["thread"]) == "" })
		if chat {
			out = append(out, steps[0]) // what they wrote in the chat has its answer there
		}
		steps = ThreadSteps(asInt(session["port"]), threads[len(threads)-1])
	}
	if browser != "" {
		steps[len(steps)-1] = "Then listen across PRs again with review-lens wait --session " + browser + " in the background. Stop if disconnected."
	}
	return strings.Join(append(out, steps...), "\n")
}

// ThreadSteps say how to answer what the reader asked at lines of the code: in the thread it started.
func ThreadSteps(port int, thread string) []string {
	at := ""
	if port > 0 {
		at = fmt.Sprintf(" --session %d", port)
	}
	return []string{
		"Answer in the thread:  review-lens reply " + thread + at + " \"…\" --evidence '[{\"kind\": \"executed\", \"text\": \"…\", \"run\": \"r1\"}]'",
		"Run code to find out:  review-lens run " + thread + at + " [--file PATH=LOCAL_FILE] -- COMMAND    (at the base and the head, sandboxed)",
		"Or write the comment:  review-lens draft " + thread + at + " \"…\"",
		"Then listen again:     review-lens wait" + at + ", in the background",
	}
}

// AgentSteps say how to take part in the chat of the server on this port, after the reader wrote or, when first,
// before. The port keeps the commands on this page when other pages are served too.
func AgentSteps(port int, first bool) []string {
	at := ""
	if port > 0 {
		at = fmt.Sprintf(" --session %d", port)
	}
	steps := []string{
		"Answer in the page:   review-lens say" + at + " \"…\"    (Markdown; `File.kt:42` links to that line)",
		"Change the page:      review-lens do" + at + " '<command JSON>'    (review-lens commands lists them all)",
		"Then listen again:    review-lens wait" + at + ", in the background",
	}
	if first {
		steps = append([]string{"Listen:               review-lens wait" + at + ", in the background. It returns when the reader writes;", "                      without a background, add --timeout 100 and run it again when it times out."}, steps[:2]...)
		steps = append(steps, "Stop serving:         review-lens stop"+at)
	}
	return steps
}

// An option's name. A comment or an answer can start with a dash too, as a list does.
var agentOptionRE = regexp.MustCompile(`^--?[A-Za-z][A-Za-z-]*$`)

type agentArgs struct {
	command, session string
	pos              []string
	values           map[string]string
	flags            map[string]bool
	paths            []string
	lists            map[string][]string
}

func parseAgentArgs(argv []string) (*agentArgs, error) {
	a := &agentArgs{values: map[string]string{}, flags: map[string]bool{}, lists: map[string][]string{}}
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		key, val, has := strings.Cut(arg, "=")
		if key == "--session" {
			if !has {
				i++
				if i >= len(argv) {
					return nil, errors.New("--session needs a path")
				}
				val = argv[i]
			}
			a.session = val
			continue
		}
		if a.command == "" {
			if !IsAgentCommand(arg) {
				return nil, fmt.Errorf("unknown agent command %q", arg)
			}
			a.command = arg
			continue
		}
		if arg == "--" {
			a.pos = append(a.pos, argv[i+1:]...)
			break
		}
		if arg == "-h" || arg == "--help" {
			a.flags["help"] = true
			continue
		}
		if agentOptionRE.MatchString(key) {
			bools := map[string]bool{"--browser": true, "--json": true, "--context": true, "--marked": true, "--all": true, "--mark": true, "--resolve": true, "--network": true, "--new": true}
			vals := map[string]bool{"--timeout": true, "--match": true, "--path": true, "--kind": true, "--min": true, "--max": true, "--side": true, "--limit": true, "--name": true, "-n": true, "--state": true, "--wait": true, "--about": true, "--evidence": true, "--line": true, "--start": true, "--at": true, "--method": true, "--file": true, "--assume": true, "--experiment": true}
			if bools[key] {
				if has {
					return nil, fmt.Errorf("%s takes no value", key)
				}
				a.flags[strings.TrimPrefix(key, "--")] = true
				continue
			}
			if !vals[key] {
				return nil, fmt.Errorf("unknown option %s", key)
			}
			if !has {
				i++
				if i >= len(argv) {
					return nil, fmt.Errorf("%s needs a value", key)
				}
				val = argv[i]
			}
			a.values[strings.TrimLeft(key, "-")] = val
			if key == "--path" {
				a.paths = append(a.paths, val)
			}
			if key == "--file" || key == "--assume" {
				a.lists[strings.TrimLeft(key, "-")] = append(a.lists[strings.TrimLeft(key, "-")], val)
			}
			continue
		}
		a.pos = append(a.pos, arg)
	}
	if a.command == "" {
		return nil, errors.New("an agent command is required")
	}
	if a.flags["help"] {
		return a, nil
	}
	allowed := map[string]string{
		"wait": "timeout json browser", "say": "", "do": "timeout",
		"lines": "match path kind min max side context marked all limit json",
		"state": "", "files": "all", "notes": "", "js": "timeout",
		"find": "path name mark json", "history": "n", "status": "", "stop": "", "commands": "",
		"threads": "state", "thread": "wait", "reply": "about evidence",
		"draft": "path line start side resolve", "run": "at timeout network name method file assume wait new experiment",
	}
	options := map[string]bool{}
	for _, key := range strings.Fields(allowed[a.command]) {
		options[key] = true
	}
	for key := range a.flags {
		if !options[key] {
			return nil, fmt.Errorf("%s does not accept --%s", a.command, key)
		}
	}
	for key := range a.values {
		if !options[key] {
			return nil, fmt.Errorf("%s does not accept --%s", a.command, key)
		}
	}
	if a.command == "lines" && len(a.paths) > 1 {
		return nil, errors.New("lines takes one --path, such as --path '*.kt !test'")
	}
	switch a.command {
	case "do", "find":
		if len(a.pos) == 0 {
			return nil, fmt.Errorf("%s needs an argument", a.command)
		}
	case "js":
		if len(a.pos) != 1 {
			return nil, errors.New("js needs one script (or '-' for stdin)")
		}
	case "say":
	case "thread", "reply", "run":
		if len(a.pos) == 0 {
			return nil, fmt.Errorf("%s needs a thread's id, such as t3", a.command)
		}
	case "draft":
		if len(a.pos) == 0 {
			return nil, errors.New("draft needs a thread's id, or --path and --line, and the comment")
		}
	default:
		if len(a.pos) != 0 {
			return nil, fmt.Errorf("%s takes no positional arguments", a.command)
		}
	}
	return a, nil
}
func RunAgent(argv []string) error {
	args, err := parseAgentArgs(argv)
	if err != nil {
		return err
	}
	if args.command == "commands" {
		fmt.Print(PageCommands)
		return nil
	}
	if args.flags["help"] {
		fmt.Printf("review-lens %s [options]\n\nAgent commands: wait, say, do, lines, state, files, notes, js, find, threads, thread, reply, draft, run, history, status, stop, commands.\nUse --session PORT (or the page's address, or a session file) to choose a server.\n%s", args.command, threadCommandHelp[args.command])
		if args.command == "wait" {
			fmt.Println("Use --browser to listen across current and future browser PRs. Continue with the browser session printed with each message.")
		}
		return nil
	}
	if args.flags["browser"] && args.session != "" {
		return errors.New("choose --browser or --session, not both")
	}
	browser := args.command == "wait" && (args.flags["browser"] || isBrowserSession(args.session))
	path := args.session
	if browser {
		path = browserAgentPath(ExtensionPort)
	}
	session, err := FindSession(path)
	if err != nil {
		if browser && errors.Is(err, os.ErrNotExist) {
			return errors.New("start the Review Lens extension companion before listening across PRs")
		}
		return err
	}
	ctx := context.Background()
	timeout := 30 * time.Second
	if s, ok := args.values["timeout"]; ok {
		timeout, err = boundedSeconds(s, 30, 0, 86400)
		if err != nil {
			return err
		}
	}
	switch args.command {
	case "wait":
		_, limited := args.values["timeout"]
		deadline := time.Now().Add(timeout)
		for {
			left := 50 * time.Second
			if limited {
				left = min(left, max(time.Until(deadline), 0))
			}
			next := fmt.Sprintf("/agent/next?timeout=%.3f", left.Seconds())
			if browser {
				next += "&session=" + url.QueryEscape(args.session)
			}
			got, err := AgentCall(ctx, session, "GET", next, nil, left+30*time.Second)
			if err != nil {
				var gone *AgentGone
				stopped := errors.As(err, &gone)
				if !browser {
					grace := time.Duration(0)
					if stopped {
						grace = 5 * time.Second
					}
					if next := nextServer(session, grace); next != nil {
						session = next
						continue
					}
				}
				if stopped {
					fmt.Printf("The review page's server at %s has stopped.\n", asString(session["url"]))
					return &AgentExitError{Code: 2}
				}
				return err
			}
			if browser {
				args.session = asString(got["browserSession"])
			}
			msgs := asSlice(got["messages"])
			if len(msgs) > 0 {
				if browser {
					page, err := FindSession(strconv.Itoa(asInt(got["port"])))
					if err != nil || page["url"] != got["url"] || page["pid"] != session["pid"] {
						return errors.New("the originating browser review is no longer available")
					}
					session = page
				}
				if args.flags["json"] {
					fmt.Println(prettyJSON(got))
				} else {
					fmt.Println(describeAgent(got, session))
				}
				_, err = AgentCall(ctx, session, "POST", "/agent/ack", map[string]any{"id": asMap(msgs[len(msgs)-1])["id"]}, 60*time.Second)
				var gone *AgentGone
				if err != nil && !errors.As(err, &gone) {
					return err
				}
				return nil
			}
			if limited && time.Until(deadline) <= 0 {
				fmt.Println("Nobody wrote in the review page before the timeout.")
				return &AgentExitError{Code: 3}
			}
		}
	case "say":
		text := strings.Join(args.pos, " ")
		if len(args.pos) == 0 || len(args.pos) == 1 && args.pos[0] == "-" {
			raw, err := io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
			text = string(raw)
		}
		if strings.TrimSpace(text) == "" {
			return errors.New("nothing to say")
		}
		got, err := AgentCall(ctx, session, "POST", "/agent/say", map[string]any{"text": text}, 60*time.Second)
		if err != nil {
			return agentError(err)
		}
		if asInt(got["pages"]) == 0 {
			fmt.Println("Said it. No page is open right now; it shows when one opens.")
		}
		return nil
	case "do":
		cmds := []any{}
		for _, raw := range args.pos {
			if raw == "-" {
				data, err := io.ReadAll(os.Stdin)
				if err != nil {
					return err
				}
				raw = string(data)
			}
			var value any
			if err := json.Unmarshal([]byte(raw), &value); err != nil {
				return fmt.Errorf("not JSON: %w", err)
			}
			if list, ok := value.([]any); ok {
				cmds = append(cmds, list...)
			} else {
				cmds = append(cmds, value)
			}
		}
		if len(cmds) == 0 {
			return errors.New("no commands; review-lens commands lists them")
		}
		results, err := AgentRun(ctx, session, cmds, timeout)
		if err != nil {
			return err
		}
		if len(results) == 1 {
			fmt.Println(prettyJSON(results[0]))
		} else {
			fmt.Println(prettyJSON(results))
		}
		for _, r := range results {
			if !asBool(asMap(r)["ok"]) {
				return &AgentExitError{Code: 1}
			}
		}
		return nil
	case "lines":
		cmd := map[string]any{"do": "lines", "limit": 300}
		for _, key := range []string{"match", "path", "side"} {
			if s, ok := args.values[key]; ok {
				cmd[key] = s
			}
		}
		if side := asString(cmd["side"]); side != "" && side != "new" && side != "old" {
			return errors.New("--side must be new or old")
		}
		for _, key := range []string{"min", "max", "limit"} {
			if s, ok := args.values[key]; ok {
				n, err := strconv.Atoi(s)
				if err != nil {
					return fmt.Errorf("--%s must be an integer", key)
				}
				cmd[key] = n
			}
		}
		if s := args.values["kind"]; s != "" {
			cmd["kind"] = strings.Split(s, ",")
		}
		for _, key := range []string{"context", "marked", "all"} {
			if args.flags[key] {
				cmd[key] = true
			}
		}
		result, err := AgentRunOne(ctx, session, cmd)
		if err != nil {
			return err
		}
		if args.flags["json"] {
			fmt.Println(prettyJSON(result))
			return nil
		}
		lines := asSlice(result["lines"])
		for _, l := range lines {
			fmt.Println(formatLine(asMap(l), false))
		}
		more := ""
		if asBool(result["more"]) {
			more = fmt.Sprintf("; the first %d are listed (--limit)", len(lines))
		}
		fmt.Fprintf(os.Stderr, "%d %s%s\n", asInt(result["total"]), plural(asInt(result["total"]), "line"), more)
		return nil
	case "state", "files", "notes":
		cmd := map[string]any{"do": args.command}
		if args.flags["all"] {
			cmd["all"] = true
		}
		result, err := AgentRunOne(ctx, session, cmd)
		if err != nil {
			return err
		}
		delete(result, "ok")
		if value, ok := result[args.command]; ok {
			fmt.Println(prettyJSON(value))
		} else {
			fmt.Println(prettyJSON(result))
		}
		return nil
	case "js":
		if len(args.pos) != 1 {
			return errors.New("js needs one script (or '-' for stdin)")
		}
		code := args.pos[0]
		if code == "-" {
			raw, err := io.ReadAll(os.Stdin)
			if err != nil {
				return err
			}
			code = string(raw)
		}
		results, err := AgentRun(ctx, session, []any{map[string]any{"do": "js", "code": code}}, timeout)
		if err != nil {
			return err
		}
		if len(results) != 1 {
			return errors.New("expected one page result")
		}
		result := asMap(results[0])
		if asBool(result["ok"]) {
			fmt.Println(prettyJSON(result["value"]))
			return nil
		}
		fmt.Println(prettyJSON(result))
		return &AgentExitError{Code: 1}
	case "find":
		if len(args.pos) == 0 {
			return errors.New("find needs a question")
		}
		body := map[string]any{"question": strings.Join(args.pos, " "), "only": !args.flags["mark"], "paths": args.paths, "name": args.values["name"]}
		found, err := AgentCall(ctx, session, "POST", "/agent/find", body, 900*time.Second)
		if err != nil {
			return agentError(err)
		}
		if args.flags["json"] {
			fmt.Println(prettyJSON(found))
			return nil
		}
		for _, l := range asSlice(found["lines"]) {
			fmt.Println(formatLine(asMap(l), true))
		}
		fmt.Fprintln(os.Stderr, FoundText(found))
		return nil
	case "history":
		n := 30
		if s, ok := args.values["n"]; ok {
			n, err = strconv.Atoi(s)
			if err != nil {
				return errors.New("-n must be an integer")
			}
		}
		got, err := AgentCall(ctx, session, "GET", fmt.Sprintf("/agent/history?n=%d", n), nil, 60*time.Second)
		if err != nil {
			return agentError(err)
		}
		for _, msg := range asSlice(got["messages"]) {
			m := asMap(msg)
			stamp := time.UnixMilli(int64(asFloat(m["at"]) * 1000)).Format("15:04")
			fmt.Printf("[%s] %s: %s\n", stamp, asString(m["from"]), asString(m["text"]))
		}
		return nil
	case "threads", "thread", "reply", "draft", "run":
		return runThreadCommand(ctx, session, args)
	case "status":
		got, err := AgentCall(ctx, session, "GET", "/agent/status", nil, 60*time.Second)
		if err != nil {
			return agentError(err)
		}
		if others := otherPages(session); len(others) > 0 {
			got["others"] = others
		}
		fmt.Println(prettyJSON(got))
		return nil
	case "stop":
		_, err := AgentCall(ctx, session, "POST", "/agent/stop", map[string]any{}, 60*time.Second)
		var gone *AgentGone
		if err != nil && !errors.As(err, &gone) {
			return err
		}
		fmt.Printf("Stopped serving %s at %s\n", pageName(session), asString(session["url"]))
		for _, other := range otherPages(session) {
			fmt.Printf("Still served: %s at %s\n", asString(asMap(other)["title"]), asString(asMap(other)["url"]))
		}
		return nil
	}
	return fmt.Errorf("unknown agent command %q", args.command)
}
