package main

import (
	"encoding/json"
	"fmt"
	"html"
	"math"
	"os"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

type AIJob struct {
	Key    string
	File   *FileDiff
	Prompt string
	Index  map[int]*Line
	Reply  map[string]any
	Error  string
	Cached bool
	Params map[string]any
	Cache  string
	Spent  map[string]any
}
type AIUsage struct {
	Input      int `json:"input"`
	Output     int `json:"output"`
	CacheRead  int `json:"cache_read"`
	CacheWrite int `json:"cache_write"`
	Requests   int `json:"requests"`
}

func (u *AIUsage) Add(m map[string]any) {
	u.Input += asInt(m["input"])
	u.Output += asInt(m["output"])
	u.CacheRead += asInt(m["cache_read"])
	u.CacheWrite += asInt(m["cache_write"])
	u.Requests++
}
func (u *AIUsage) Cost(model string, batch bool) any {
	p := asSlice(asMap(aiPrompts["PRICES"])[model])
	if len(p) != 4 {
		return nil
	}
	cost := (float64(u.Input)*asFloat(p[0]) + float64(u.Output)*asFloat(p[1]) + float64(u.CacheRead)*asFloat(p[2]) + float64(u.CacheWrite)*asFloat(p[3])) / 1e6
	if batch {
		cost /= 2
	}
	return cost
}
func changeContext(s *Source, files []*FileDiff) string {
	parts := []string{"<change>", "<title>" + s.Title + "</title>"}
	if desc := strings.TrimSpace(s.Description); desc != "" {
		parts = append(parts, "<description>\n"+truncateText(desc, 3000)+"\n</description>")
	}
	if len(s.Commits) > 0 {
		var c []string
		for _, v := range s.Commits[:min(60, len(s.Commits))] {
			c = append(c, "- "+v.Subject)
		}
		parts = append(parts, "<commits>\n"+strings.Join(c, "\n")+"\n</commits>")
	}
	var listing []string
	for _, f := range files[:min(300, len(files))] {
		listing = append(listing, fmt.Sprintf("%s (%s, +%d -%d)", f.Path, statusWord(f.Status), f.Count(1), f.Count(2)))
	}
	parts = append(parts, "<files>\n"+strings.Join(listing, "\n")+"\n</files>", "</change>")
	return strings.Join(parts, "\n")
}
func splitAIHunk(h *Hunk, maxLines int) []*Hunk {
	changed := 0
	for _, l := range h.Lines {
		if l.T != 0 {
			changed++
		}
	}
	if changed <= maxLines {
		return []*Hunk{h}
	}
	var pieces []*Hunk
	start, n := 0, 0
	add := func(end int) {
		piece := *h
		piece.Lines = h.Lines[start:end]
		if len(pieces) > 0 {
			piece.Section += " (continued)"
		}
		pieces = append(pieces, &piece)
		start, n = end, 0
	}
	for i, l := range h.Lines {
		if l.T != 0 {
			n++
		}
		if n >= maxLines {
			add(i + 1)
		}
	}
	if start < len(h.Lines) {
		add(len(h.Lines))
	}
	return pieces
}
func chunkAIHunks(hunks []*Hunk) [][]*Hunk {
	var parts [][]*Hunk
	var cur []*Hunk
	lines, chars := 0, 0
	for _, h := range hunks {
		for _, p := range splitAIHunk(h, 300) {
			changed, size := 0, 0
			for _, l := range p.Lines {
				if l.T != 0 {
					changed++
				}
				size += utf8.RuneCountInString(l.Text) + 8
			}
			if len(cur) > 0 && (lines+changed > 300 || chars+size > 48000) {
				parts = append(parts, cur)
				cur = nil
				lines, chars = 0, 0
			}
			cur = append(cur, p)
			lines += changed
			chars += size
		}
	}
	if len(cur) > 0 {
		parts = append(parts, cur)
	}
	return parts
}
func filePrompt(f *FileDiff, hunks []*Hunk, lookup map[[2]int]*Line, part, parts int) (string, map[int]*Line) {
	attrs := [][2]string{{"path", f.Path}, {"language", f.Lang}, {"kind", f.Kind}, {"status", statusWord(f.Status)}}
	for _, a := range [][2]string{{"module", f.Module}, {"package", f.Package}, {"renamed_from", f.OldPath}} {
		if a[1] != "" {
			attrs = append(attrs, a)
		}
	}
	if parts > 1 {
		attrs = append(attrs, [2]string{"part", fmt.Sprintf("%d of %d", part+1, parts)})
	}
	var tags []string
	for _, a := range attrs {
		value := strings.NewReplacer("&#39;", "&#x27;", "&#34;", "&quot;").Replace(html.EscapeString(a[1]))
		tags = append(tags, fmt.Sprintf(`%s="%s"`, a[0], value))
	}
	out := []string{"<file " + strings.Join(tags, " ") + ">"}
	index := map[int]*Line{}
	for _, h := range hunks {
		out = append(out, strings.TrimRightFunc(fmt.Sprintf("@@ -%d,%d +%d,%d @@ %s", h.OS, h.OL, h.NS, h.NL, h.Section), isTextSpace))
		for _, l := range h.Lines {
			target := lookup[lineIdentity(l)]
			if l.T == 0 || target == nil {
				out = append(out, "      "+l.Text)
				continue
			}
			n := len(index) + 1
			index[n] = target
			sign := "+"
			if l.T == 2 {
				sign = "-"
			}
			out = append(out, fmt.Sprintf("[%d] %s %s", n, sign, l.Text))
		}
	}
	out = append(out, "</file>")
	return strings.Join(out, "\n"), index
}
func buildAIJobs(files []*FileDiff, view map[string]*FileDiff, a *Args) []*AIJob {
	skip := map[string]bool{}
	for _, k := range SplitList([]string{a.AISkip}) {
		skip[k] = true
	}
	var jobs []*AIJob
	for fi, f := range files {
		changed := f.Changed()
		if f.Binary || skip[f.Kind] || len(changed) == 0 {
			continue
		}
		if len(changed) > a.AIMaxFileLines {
			f.AINote = fmt.Sprintf("Not sent to the model: %d changed lines (--ai-max-file-lines)", len(changed))
			continue
		}
		lookup := map[[2]int]*Line{}
		for _, l := range changed {
			lookup[lineIdentity(l)] = l
		}
		wide := view[f.Path]
		if wide == nil {
			wide = f
		}
		parts := chunkAIHunks(wide.Hunks)
		for pi, part := range parts {
			prompt, index := filePrompt(f, part, lookup, pi, len(parts))
			if len(index) > 0 {
				jobs = append(jobs, &AIJob{Key: fmt.Sprintf("f%dp%d", fi, pi), File: f, Prompt: prompt, Index: index})
			}
		}
	}
	return jobs
}
func systemBlocks(context, prompt string) []any {
	return []any{map[string]any{"type": "text", "text": prompt}, map[string]any{"type": "text", "text": context, "cache_control": map[string]any{"type": "ephemeral"}}}
}
func requestParams(a *Args, system []any, user string, schema any, maxTokens int) map[string]any {
	params := map[string]any{"model": a.AIModel, "max_tokens": maxTokens, "system": system, "messages": []any{map[string]any{"role": "user", "content": user}}, "output_config": map[string]any{"effort": a.AIEffort, "format": map[string]any{"type": "json_schema", "schema": schema}}}
	if off := thinkingOff(a); off != "" {
		params["thinking"] = map[string]any{"type": off}
	}
	return params
}

// thinkingOff is the setting for --ai-thinking off, or empty when there is none to send. The Opus and Sonnet models
// before 5 don't think unless a request asks, and the rest of the newer ones always do.
func thinkingOff(a *Args) string {
	if a.AIThinking != "off" || a.AIEffort == "xhigh" || a.AIEffort == "max" {
		return ""
	}
	switch {
	case strings.HasPrefix(a.AIModel, "claude-haiku-5"), a.AIModel == "claude-opus-5", a.AIModel == "claude-sonnet-5":
		return "disabled"
	case a.AIModel == "claude-sonnet-5-5":
		return "between_tools"
	}
	return ""
}
func thinksUnasked(model string) bool {
	return !strings.HasPrefix(model, "claude-opus-4") && !strings.HasPrefix(model, "claude-sonnet-4")
}

// The models whose refused request the API can hand to another model.
var fallbackModels = map[string]bool{
	"claude-fable-5-2": true, "claude-fable-5-1": true, "claude-fable-5": true,
	"claude-mythos-5-2": true, "claude-mythos-5-1": true,
	"claude-opus-5-6": true, "claude-opus-5-5": true, "claude-opus-5": true,
	"claude-sonnet-5-6": true, "claude-sonnet-5-5": true,
}

func callModel(params map[string]any, fallback bool) (map[string]any, error) {
	body := cloneMap(params)
	beta := fallback && fallbackModels[asString(body["model"])]
	if beta {
		body["fallbacks"] = "default"
	}
	raw, e := anthropicRequest("POST", "/v1/messages", body, beta)
	if e != nil {
		return nil, e
	}
	var message map[string]any
	if e = json.Unmarshal(raw, &message); e != nil {
		return nil, e
	}
	return message, nil
}

// readAIReply gives the reply and what it cost in tokens, which an unusable reply did too.
func readAIReply(message map[string]any) (map[string]any, map[string]any, error) {
	u := asMap(message["usage"])
	spent := map[string]any{"input": asInt(u["input_tokens"]), "output": asInt(u["output_tokens"]), "cache_read": asInt(u["cache_read_input_tokens"]), "cache_write": asInt(u["cache_creation_input_tokens"])}
	switch asString(message["stop_reason"]) {
	case "refusal":
		category := asString(asMap(message["stop_details"])["category"])
		if category == "" {
			category = "no category"
		}
		return nil, nil, fmt.Errorf("the model declined (%s)", category)
	case "max_tokens":
		return nil, spent, fmt.Errorf("the reply was cut off at max_tokens")
	case "schema_enforcement_failed":
		return nil, spent, fmt.Errorf("the reply didn't have the form that was asked for; running it again can help")
	}
	// The last text is the answer: what a model wrote before it refused, and another took over, comes first.
	text := ""
	found := false
	for _, v := range asSlice(message["content"]) {
		b := asMap(v)
		if asString(b["type"]) == "text" {
			text = asString(b["text"])
			found = true
		}
	}
	if !found {
		return nil, spent, fmt.Errorf("the reply had no text")
	}
	var reply map[string]any
	if e := json.Unmarshal([]byte(text), &reply); e != nil || reply == nil {
		return nil, spent, fmt.Errorf("the reply was not a JSON object")
	}
	return reply, spent, nil
}
func applyAIReply(j *AIJob) {
	reply := j.Reply
	for _, v := range asSlice(reply["lines"]) {
		span := asMap(v)
		if span["from"] == nil || span["score"] == nil {
			continue
		}
		start, end := asInt(span["from"]), asInt(span["from"])
		if span["to"] != nil {
			end = asInt(span["to"])
		}
		if start > end {
			start, end = end, start
		}
		score := max(0, min(100, asInt(span["score"])))
		why := strings.TrimSpace(asString(span["why"]))
		for number := max(1, start); number <= min(len(j.Index), end); number++ {
			if l := j.Index[number]; l != nil {
				l.A = intPtr(score)
				if why != "" && (number == start || end-start < 3) {
					l.Why = why
				}
			}
		}
	}
	f := j.File
	if f.AI == nil {
		f.AI = map[string]any{"summary": "", "checks": []any{}, "risk": 0}
	}
	if summary := strings.TrimSpace(asString(reply["summary"])); summary != "" {
		f.AI["summary"] = strings.TrimSpace(asString(f.AI["summary"]) + " " + summary)
	}
	checks := asSlice(f.AI["checks"])
	for _, v := range asSlice(reply["checks"]) {
		if text := strings.TrimSpace(asString(v)); text != "" {
			checks = append(checks, text)
		}
	}
	f.AI["checks"] = checks[:min(5, len(checks))]
	f.AI["risk"] = max(asInt(f.AI["risk"]), max(0, min(100, asInt(reply["risk"]))))
}

type aiEstimate struct {
	Requests, Files, Changed, Input, Shared, Output int
	Cost                                            map[string]float64
}

func estimateAI(jobs []*AIJob, systemChars int, a *Args) aiEstimate {
	tokens := func(chars int) int { return int(float64(chars)/3.2) + 1 }
	e := aiEstimate{Requests: len(jobs), Shared: tokens(systemChars) + 350, Output: 600, Cost: map[string]float64{}}
	files := map[*FileDiff]bool{}
	thinking := 0
	if thinksUnasked(a.AIModel) && thinkingOff(a) == "" {
		thinking = 300
		if strings.HasPrefix(a.AIModel, "claude-opus") || strings.HasPrefix(a.AIModel, "claude-fable") {
			thinking = 500
		}
	}
	for _, j := range jobs {
		e.Input += tokens(utf8.RuneCountInString(j.Prompt)) + 40
		e.Changed += len(j.Index)
		e.Output += 160 + max(4, len(j.Index)/5)*16 + thinking
		files[j.File] = true
	}
	e.Files = len(files)
	for model, v := range asMap(aiPrompts["PRICES"]) {
		p := asSlice(v)
		e.Cost[model] = (float64(e.Input)*asFloat(p[0]) + float64(e.Output)*asFloat(p[1]) + float64(e.Shared)*asFloat(p[3]) + float64(e.Shared*max(0, len(jobs)-1))*asFloat(p[2])) / 1e6
	}
	return e
}
func printAIEstimate(e aiEstimate, a *Args, cached int, exact *int) {
	fmt.Fprintf(aiLog(a), "AI scoring: %d requests for %d files (%d changed lines), ~%d input + ~%d shared tokens, ~%d output tokens; %d cached\n", e.Requests, e.Files, e.Changed, e.Input, e.Shared, e.Output, cached)
	if exact != nil {
		of := ""
		if e.Requests > countedRequests {
			of = fmt.Sprintf(", for the first %d requests", countedRequests)
		}
		fmt.Fprintf(aiLog(a), "  %d input tokens counted by the API%s\n", *exact, of)
	}
	fmt.Fprintf(aiLog(a), "  %-20s %9s %8s\n", "model", "standard", "batch")
	if cost, known := e.Cost[a.AIModel]; known {
		fmt.Fprintf(aiLog(a), "  %-20s $%8.2f $%7.2f  <- --ai-model\n", a.AIModel, cost, cost/2)
	} else {
		fmt.Fprintf(aiLog(a), "  %-20s %18s  <- --ai-model\n", a.AIModel, "price not known")
	}
	for _, model := range []string{"claude-fable-5-2", "claude-opus-5-6", "claude-sonnet-5-6", "claude-haiku-5-5"} {
		if cost := e.Cost[model]; model != a.AIModel {
			fmt.Fprintf(aiLog(a), "  %-20s $%8.2f $%7.2f\n", model, cost, cost/2)
		}
	}
	if a.AIThinking == "off" && thinksUnasked(a.AIModel) && thinkingOff(a) == "" {
		fmt.Fprintf(aiLog(a), "  --ai-thinking off changes nothing: %s always thinks at this effort\n", a.AIModel)
	}
}

// Counting takes a call for each request.
const countedRequests = 400

func countInputTokens(jobs []*AIJob, system []any, a *Args) *int {
	total := 0
	for _, j := range jobs[:min(countedRequests, len(jobs))] {
		body := map[string]any{"model": a.AIModel, "system": system, "messages": []any{map[string]any{"role": "user", "content": j.Prompt}}}
		raw, e := anthropicRequest("POST", "/v1/messages/count_tokens", body, false)
		var reply map[string]any
		if e == nil {
			e = json.Unmarshal(raw, &reply)
		}
		if e != nil {
			fmt.Fprintf(aiLog(a), "AI scoring: couldn't count tokens (%v); estimating instead\n", e)
			return nil
		}
		total += asInt(reply["input_tokens"])
	}
	return &total
}
func runAIJob(j *AIJob, a *Args) {
	message, e := callModel(j.Params, !a.NoAIFallback)
	if e == nil {
		j.Reply, j.Spent, e = readAIReply(message)
	}
	if e != nil {
		j.Error = e.Error()
		return
	}
	WriteCache(j.Cache, j.Reply, j.Spent)
}
func ScoreWithAI(s *Source, files []*FileDiff, a *Args) (map[string]any, error) {
	view, e := contextView(s, files, a, a.AIContext)
	if e != nil {
		return nil, e
	}
	jobs := buildAIJobs(files, view, a)
	if len(jobs) == 0 {
		fmt.Fprintln(aiLog(a), "AI scoring: nothing to send")
		return map[string]any{}, nil
	}
	context := changeContext(s, files)
	system := systemBlocks(context, asString(aiPrompts["SYSTEM_PROMPT"]))
	var pending []*AIJob
	for _, j := range jobs {
		j.Params = requestParams(a, system, j.Prompt, aiPrompts["LINE_SCHEMA"], 16000)
		j.Cache = CacheKey(j.Params)
		if !a.AIRefresh {
			if c := ReadCache(j.Cache); c != nil {
				j.Reply, j.Cached = asMap(c["reply"]), true
			}
		}
		if !j.Cached {
			pending = append(pending, j)
		}
	}
	est := estimateAI(pending, utf8.RuneCountInString(asString(aiPrompts["SYSTEM_PROMPT"]))+utf8.RuneCountInString(context), a)
	if a.Estimate {
		var exact *int
		if len(pending) > 0 && (os.Getenv("ANTHROPIC_API_KEY") != "" || os.Getenv("ANTHROPIC_AUTH_TOKEN") != "") {
			exact = countInputTokens(pending, system, a)
		}
		printAIEstimate(est, a, len(jobs)-len(pending), exact)
		return map[string]any{}, nil
	}
	if len(pending) > 0 {
		printAIEstimate(est, a, len(jobs)-len(pending), nil)
		expected, known := est.Cost[a.AIModel]
		if a.AIBatch {
			expected /= 2
		}
		// A batch to collect was paid for when it started.
		if a.AIBatchID == "" && !a.Yes {
			if !known {
				return nil, fmt.Errorf("the price of %s isn't known, so --ai-max-cost can't limit what it costs; pass --yes to go ahead", a.AIModel)
			}
			if expected > a.AIMaxCost {
				return nil, fmt.Errorf("AI scoring would cost about $%.2f, over --ai-max-cost $%.2f; pass --yes or raise the limit", expected, a.AIMaxCost)
			}
		}
		if os.Getenv("ANTHROPIC_API_KEY") == "" && os.Getenv("ANTHROPIC_AUTH_TOKEN") == "" {
			return nil, fmt.Errorf("--ai needs ANTHROPIC_API_KEY or ANTHROPIC_AUTH_TOKEN")
		}
	}
	started := time.Now()
	usage := &AIUsage{}
	if len(pending) > 0 {
		if a.AIBatch || a.AIBatchID != "" {
			if e := runAIBatch(pending, a); e != nil {
				return nil, e
			}
		} else {
			runAIJob(pending[0], a)
			parallelJobs(len(pending)-1, a.AIConcurrency, func(i int) { runAIJob(pending[i+1], a) })
		}
	}
	failed, cached := 0, 0
	for _, j := range jobs {
		if j.Reply != nil {
			applyAIReply(j)
		} else {
			failed++
			j.File.AINote = "Model scoring failed: " + j.Error
		}
		if j.Cached {
			cached++
		}
		if j.Spent != nil {
			usage.Add(j.Spent)
		}
	}
	for _, f := range files {
		if f.AI == nil {
			continue
		}
		highest := 0
		for _, l := range f.Changed() {
			if l.A != nil {
				highest = max(highest, *l.A)
			}
		}
		f.AI["risk"] = int(math.RoundToEven(max(asFloat(f.AI["risk"]), float64(highest)*0.6)))
	}
	var plan any
	if !a.NoAIPlan {
		hasAI := false
		for _, f := range files {
			hasAI = hasAI || f.AI != nil
		}
		if hasAI {
			plan = reviewPlan(s, files, usage, a)
		}
	}
	cost := usage.Cost(a.AIModel, a.AIBatch || a.AIBatchID != "")
	fmt.Fprintf(aiLog(a), "AI scoring: %d/%d requests scored (%d cached) in %.0fs\n", len(jobs)-failed, len(jobs), cached, time.Since(started).Seconds())
	return map[string]any{"model": a.AIModel, "effort": a.AIEffort, "requests": len(jobs), "cached": cached, "failed": failed, "usage": usage, "cost": cost, "plan": plan}, nil
}
func reviewPlan(s *Source, files []*FileDiff, usage *AIUsage, a *Args) map[string]any {
	var scored []*FileDiff
	for _, f := range files {
		if f.AI != nil {
			scored = append(scored, f)
		}
	}
	sort.SliceStable(scored, func(i, j int) bool { return asFloat(scored[i].AI["risk"]) > asFloat(scored[j].AI["risk"]) })
	var listing []string
	for _, f := range scored[:min(60, len(scored))] {
		listing = append(listing, fmt.Sprintf("- %s (risk %d): %s", f.Path, asInt(f.AI["risk"]), asString(f.AI["summary"])))
	}
	params := requestParams(a, []any{map[string]any{"type": "text", "text": aiPrompts["PLAN_PROMPT"]}}, changeContext(s, files)+"\n\n<scored_files>\n"+strings.Join(listing, "\n")+"\n</scored_files>", aiPrompts["PLAN_SCHEMA"], 8000)
	key := CacheKey(params)
	if !a.AIRefresh {
		if c := ReadCache(key); c != nil {
			return asMap(c["reply"])
		}
	}
	m, e := callModel(params, !a.NoAIFallback)
	var reply, spent map[string]any
	if e == nil {
		reply, spent, e = readAIReply(m)
	}
	if spent != nil {
		usage.Add(spent)
	}
	if e != nil {
		fmt.Fprintf(aiLog(a), "AI scoring: the review plan failed: %v\n", e)
		return nil
	}
	WriteCache(key, reply, spent)
	return reply
}
