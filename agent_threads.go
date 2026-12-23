package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// ThreadTools are the agent's tools for threads, the same through MCP and through review-lens's commands.
var ThreadTools = map[string]bool{"threads": true, "thread": true, "reply": true, "draft": true, "run": true}

// ThreadTool runs one of the agent's thread tools and says what happened. It also gives the chat messages an answer
// settles, which leave the queue.
func (h *Hub) ThreadTool(ctx context.Context, name string, args map[string]any) (string, []int, error) {
	ts := h.Threads
	if ts == nil {
		return "", nil, errors.New("this page has no threads")
	}
	id := asString(args["thread"])
	if id == "" {
		id = asString(args["id"])
	}
	switch name {
	case "threads":
		if asBool(args["refresh"]) {
			if err := h.RefreshGitHub(); err != nil {
				return "", nil, err
			}
		}
		return ts.List(asString(args["state"])), nil, nil
	case "thread":
		if id == "" {
			return "", nil, errors.New("thread needs a thread's id; threads lists them")
		}
		wait, err := boundedSeconds(args["wait"], 0, 0, 600)
		if err != nil {
			return "", nil, err
		}
		if err := waitForRuns(ctx, ts, id, wait); err != nil {
			return "", nil, err
		}
		t, err := ts.Get(id)
		if err != nil {
			return "", nil, err
		}
		text, err := ts.Describe(id)
		if err != nil {
			return "", nil, err
		}
		h.readThread(t)
		return text + newestRuns(ts, id), nil, nil
	case "reply":
		if id == "" {
			return "", nil, errors.New("reply needs the thread")
		}
		evidence, err := evidenceFrom(args["evidence"])
		if err != nil {
			return "", nil, err
		}
		unread := h.unread()
		t, msgs, err := ts.reply(id, asString(args["about"]), asString(args["text"]), evidence, unread)
		if err != nil {
			return "", nil, err
		}
		h.AgentActs()
		h.Answered(t, "Answered")
		said := fmt.Sprintf("Answered in thread %s.", t.ID)
		for _, ev := range evidence {
			if ev.Kind == "executed" || ev.Kind == "ran" || ev.Kind == "run" {
				if r := t.run(ev.Run); r == nil || !r.ran() {
					said += fmt.Sprintf(" A claim said to be executed cites %q, which isn't a finished run of this thread, so it shows as reasoned.", ev.Run)
				}
			}
		}
		return said + stillAsked(t, unread), msgs, nil
	case "draft":
		var anchor Anchor
		if id == "" {
			var err error
			if anchor, err = AnchorFrom(args); err != nil {
				return "", nil, err
			}
			if anchor.Path == "" && !asBool(args["general"]) {
				return "", nil, errors.New("draft needs a thread, or a path and line to start one at")
			}
		}
		body := asString(args["body"])
		if body == "" {
			body = asString(args["text"])
		}
		unread := h.unread()
		t, gone, msgs, was, err := ts.setDraft(id, anchor, body, "agent", asBool(args["resolve"]), unread)
		if err != nil {
			return "", nil, err
		}
		h.AgentActs()
		if gone {
			return fmt.Sprintf("Dropped the draft, and thread %s with it.", t.ID) + replacedWords(was, ""), msgs, nil
		}
		if t.Draft == nil {
			return fmt.Sprintf("Dropped the draft in thread %s.", t.ID) + replacedWords(was, ""), msgs, nil
		}
		h.Answered(t, "Drafted a comment")
		return fmt.Sprintf("Drafted in thread %s at %s. The reader edits it and posts it with their review.", t.ID, t.Where()) + replacedWords(was, t.Draft.Body) + stillAsked(t, unread), msgs, nil
	case "run":
		if id == "" {
			return "", nil, errors.New("run needs the thread it answers")
		}
		spec, err := RunSpecFrom(args)
		if err != nil {
			return "", nil, err
		}
		wait, err := boundedSeconds(args["wait"], 50, 0, 600)
		if err != nil {
			return "", nil, err
		}
		h.AgentActs()
		e, runs, done, err := ts.Run(id, spec)
		if err != nil {
			return "", nil, err
		}
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		case <-ctx.Done():
			return "", nil, ctx.Err()
		}
		t, err := ts.Get(id)
		if err != nil || t.entry(e.ID) == nil {
			return "", nil, fmt.Errorf("experiment %s was deleted in the page while it ran, so there's no result", e.ID)
		}
		x := t.entry(e.ID).Experiment
		out := []string{fmt.Sprintf("Experiment %s in thread %s, attempt %d:", e.ID, t.ID, x.Attempt)}
		ids := map[string]bool{}
		for _, r := range runs {
			ids[r.ID] = true
		}
		unfinished := false
		for _, r := range x.Runs {
			if !ids[r.ID] {
				continue
			}
			unfinished = unfinished || !r.finished()
			if r.finished() {
				out = append(out, runDetail(r))
			} else {
				out = append(out, runSummary(r))
			}
		}
		if len(x.Runs) > 0 {
			out = append(out, "", "Sandbox: "+x.Runs[len(x.Runs)-1].Sandbox+".")
		}
		if unfinished {
			out = append(out, fmt.Sprintf("Still running. `thread` with id %s and wait gives the result when it's done.", t.ID))
		} else {
			out = append(out, fmt.Sprintf("Cite a run as executed evidence in `reply`, by its id. `run` again on thread %s for another attempt.", t.ID))
		}
		return strings.Join(out, "\n"), nil, nil
	}
	return "", nil, fmt.Errorf("no thread tool %s", name)
}

// replacedWords gives the agent the draft it replaced when those were the reader's own words, which nothing else keeps.
func replacedWords(was *Draft, body string) string {
	if was == nil || was.By == "agent" || was.Body == body {
		return ""
	}
	return " That took the place of the reader's own draft. Unless they asked for it, put their words back:\n\n> " + strings.ReplaceAll(was.Body, "\n", "\n> ") + "\n"
}

// evidenceFrom reads an answer's claims: a list, or a single one. A claim it can't read is an error, so that none is
// left out without a word.
func evidenceFrom(v any) ([]Evidence, error) {
	items := asSlice(v)
	switch one := v.(type) {
	case nil:
		return nil, nil
	case map[string]any, string:
		items = []any{one}
	}
	if items == nil {
		return nil, errors.New("evidence is a list of claims, each with a kind and a text")
	}
	out := []Evidence{}
	for i, item := range items {
		m := asMap(item)
		if s, ok := item.(string); ok {
			m = map[string]any{"kind": "reasoned", "text": s}
		}
		ev := Evidence{Kind: asString(m["kind"]), Text: asString(m["text"]), Run: asString(m["run"])}
		if strings.TrimSpace(ev.Text) == "" {
			return nil, fmt.Errorf("claim %d of the evidence has no text", i+1)
		}
		out = append(out, ev)
	}
	return out, nil
}

// stillAsked names what the reader asked in the thread since the agent last took its messages: an answer doesn't
// settle a question the agent hasn't read.
func stillAsked(t *Thread, unread func(msg int) bool) string {
	for _, e := range t.Entries {
		if e.Kind == "ask" && e.Waiting && unread != nil && unread(e.Msg) {
			return fmt.Sprintf(" The reader asked something else there meanwhile (%s): `wait` gives it to you.", e.ID)
		}
	}
	return ""
}

// waitForRuns waits until the thread has no run left to finish, for up to wait.
func waitForRuns(ctx context.Context, ts *ThreadStore, id string, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		t, err := ts.Get(id)
		if err != nil {
			return err
		}
		if !t.Status.Running || time.Now().After(deadline) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// newestRuns is the output of the thread's newest experiment, which the agent reads to answer.
func newestRuns(ts *ThreadStore, id string) string {
	t, err := ts.Get(id)
	if err != nil {
		return ""
	}
	for i := len(t.Entries) - 1; i >= 0; i-- {
		x := t.Entries[i].Experiment
		if x == nil {
			continue
		}
		out := []string{"", fmt.Sprintf("The newest attempt of experiment %s, in full:", t.Entries[i].ID)}
		for _, r := range x.Runs {
			if r.Attempt == x.Attempt && r.finished() {
				out = append(out, runDetail(r))
			}
		}
		if len(x.Files) > 0 {
			out = append(out, "Its files: "+strings.Join(slices.Sorted(maps.Keys(x.Files)), ", "))
		}
		return strings.Join(out, "\n")
	}
	return ""
}

var threadCommandHelp = map[string]string{
	"threads": "\nreview-lens threads [--state open|unanswered|drafts]\n  The threads on the change, one line each.\n",
	"thread":  "\nreview-lens thread t3 [--wait SECONDS]\n  One thread in full; --wait waits for its runs to finish.\n",
	"reply":   "\nreview-lens reply t3 \"answer\" [--about e4] [--evidence JSON]\n  Answers in the thread. --evidence is a list such as\n  '[{\"kind\": \"executed\", \"text\": \"load(\\\"\\\") throws\", \"run\": \"r2\"}, {\"kind\": \"reasoned\", \"text\": \"…\"}]'.\n  '-' reads the answer from stdin.\n",
	"draft":   "\nreview-lens draft t3 \"comment\" [--resolve]\nreview-lens draft --path app/Repo.kt --line 42 [--start 40] [--side old] \"comment\"\n  Drafts the reader's comment for GitHub; they edit and post it.\n",
	"run":     "\nreview-lens run t3 [--at base,head] [--file PATH=LOCAL_FILE]... [--assume TEXT]... [--name NAME]\n                [--method typecheck|test|harness|other] [--timeout SECONDS] [--network] [--wait SECONDS] -- COMMAND\n  Runs the command at the base and the head, each in a sandboxed checkout at that commit, and records it.\n  --file copies a local file into the checkout first. A harness can write its cases to $REVIEW_LENS_RESULT.\n",
}

// runThreadCommand is review-lens threads, thread, reply, draft and run, for an agent without the MCP server.
func runThreadCommand(ctx context.Context, session map[string]any, args *agentArgs) error {
	text := func(pos []string) (string, error) {
		if len(pos) == 0 || len(pos) == 1 && pos[0] == "-" {
			raw, err := io.ReadAll(os.Stdin)
			return string(raw), err
		}
		return strings.Join(pos, " "), nil
	}
	call := func(method, path string, body any, timeout time.Duration) error {
		got, err := AgentCall(ctx, session, method, path, body, timeout)
		if err != nil {
			return agentError(err)
		}
		fmt.Println(asString(got["text"]))
		return nil
	}
	switch args.command {
	case "threads":
		return call("GET", "/agent/threads?state="+url.QueryEscape(args.values["state"]), nil, 60*time.Second)
	case "thread":
		wait, err := boundedSeconds(args.values["wait"], 0, 0, 600)
		if err != nil {
			return err
		}
		return call("GET", fmt.Sprintf("/agent/thread?id=%s&wait=%.0f", url.QueryEscape(args.pos[0]), wait.Seconds()), nil, wait+60*time.Second)
	case "reply":
		answer, err := text(args.pos[1:])
		if err != nil {
			return err
		}
		body := map[string]any{"thread": args.pos[0], "text": answer, "about": args.values["about"]}
		if raw := args.values["evidence"]; raw != "" {
			var evidence any
			if err := json.Unmarshal([]byte(raw), &evidence); err != nil {
				return fmt.Errorf("--evidence isn't JSON: %w", err)
			}
			body["evidence"] = evidence
		}
		return call("POST", "/agent/reply", body, 60*time.Second)
	case "draft":
		body := map[string]any{"resolve": args.flags["resolve"]}
		pos := args.pos
		if args.values["path"] != "" {
			line, err := strconv.Atoi(args.values["line"])
			if err != nil || line < 1 {
				return errors.New("draft --path needs --line")
			}
			body["path"], body["line"] = args.values["path"], line
			if s := args.values["start"]; s != "" {
				start, err := strconv.Atoi(s)
				if err != nil {
					return errors.New("--start must be a line number")
				}
				body["start"] = start
			}
			if side := args.values["side"]; side != "" {
				body["side"] = side
			}
		} else {
			body["thread"], pos = pos[0], pos[1:]
		}
		comment, err := text(pos)
		if err != nil {
			return err
		}
		body["body"] = comment
		return call("POST", "/agent/draft", body, 60*time.Second)
	case "run":
		if len(args.pos) < 2 {
			return errors.New("run needs a thread and a command: review-lens run t3 -- ./gradlew test")
		}
		command := args.pos[1]
		if len(args.pos) > 2 {
			words := []string{}
			for _, w := range args.pos[1:] {
				words = append(words, shellQuote(w))
			}
			command = strings.Join(words, " ")
		}
		files := map[string]any{}
		for _, f := range args.lists["file"] {
			target, local, ok := strings.Cut(f, "=")
			if !ok {
				return fmt.Errorf("--file takes PATH=LOCAL_FILE, not %q", f)
			}
			raw, err := os.ReadFile(local)
			if err != nil {
				return err
			}
			if !utf8.Valid(raw) {
				return fmt.Errorf("%s isn't text in UTF-8; have the command make it, or put it in the project", local)
			}
			files[target] = string(raw)
		}
		body := map[string]any{"thread": args.pos[0], "command": command, "files": files, "network": args.flags["network"], "new": args.flags["new"], "name": args.values["name"], "method": args.values["method"], "experiment": args.values["experiment"]}
		if at := args.values["at"]; at != "" {
			body["at"] = strings.Split(at, ",")
		}
		if len(args.lists["assume"]) > 0 {
			body["assumptions"] = args.lists["assume"]
		}
		if s := args.values["timeout"]; s != "" {
			body["timeout"] = s
		}
		wait, err := boundedSeconds(args.values["wait"], 50, 0, 600)
		if err != nil {
			return err
		}
		body["wait"] = wait.Seconds()
		return call("POST", "/agent/run", body, wait+90*time.Second)
	}
	return fmt.Errorf("unknown agent command %q", args.command)
}

// shellQuote writes a word so sh reads it back as it was.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789@%+=:,./_-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
