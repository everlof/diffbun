package main

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type JevJob struct {
	File    *FileDiff
	Body    map[string]any
	Index   map[string]*Line
	Answers map[string]any
	Tokens  int
	Cached  bool
	Error   string
}

var fixPattern = regexp.MustCompile(`(?i)\b(fix|fixes|fixed|fixing|bug|bugs|crash|crashes|revert|reverts|hotfix)\b`)

func jevCloser(s string) bool {
	for _, r := range s {
		if !isTextSpace(r) && !strings.ContainsRune(")}]>;,", r) {
			return false
		}
	}
	return true
}

func FileHistory(s *Source, f *FileDiff) map[string]any {
	if f.Status == "A" {
		return map[string]any{"new_file": true}
	}
	if s.Repo == nil || s.Base == "" || s.Base == EmptyTree {
		return nil
	}
	stamp, e := strconv.ParseInt(s.Repo.OutUnchecked("show", "-s", "--format=%ct", s.Base), 10, 64)
	if e != nil {
		return nil
	}
	since := time.Unix(stamp-180*86400, 0).Local().Format("2006-01-02T15:04:05")
	path := f.Path
	if f.OldPath != "" {
		path = f.OldPath
	}
	raw := s.Repo.OutUnchecked("log", s.Base, "--since="+since, "--no-merges", "--format=%s%x1f%an", "--", path)
	count, fixes := 0, 0
	authors := map[string]bool{}
	subjects := []string{}
	for _, line := range strings.Split(raw, "\n") {
		subject, author, ok := strings.Cut(line, "\x1f")
		if !ok {
			continue
		}
		count++
		authors[author] = true
		if fixPattern.MatchString(subject) {
			fixes++
		}
		if len(subjects) < 5 {
			subjects = append(subjects, subject)
		}
	}
	return map[string]any{"commits_in_the_6_months_before": count, "of_which_bug_fixes": fixes, "authors": len(authors), "latest_commit_subjects": subjects}
}
func contextView(s *Source, files []*FileDiff, a *Args, context int) (map[string]*FileDiff, error) {
	wanted := map[string]*FileDiff{}
	for _, f := range files {
		wanted[f.Path] = f
	}
	if len(s.Patches) > 0 || a.Context >= context {
		return wanted, nil
	}
	text, e := GitDiff(s, context, a)
	if e != nil {
		return nil, e
	}
	out := map[string]*FileDiff{}
	for _, f := range ParseDiff(text, nil) {
		if wanted[f.Path] != nil {
			out[f.Path] = f
		}
	}
	return out, nil
}
func JevView(s *Source, files []*FileDiff, a *Args) (map[string]*FileDiff, error) {
	return contextView(s, files, a, JevContext)
}
func lineIdentity(l *Line) [2]int {
	n := l.N
	if l.T == 2 {
		n = l.O
	}
	return [2]int{l.T, n}
}
func statusWord(s string) string {
	if v := asString(asMap(aiPrompts["STATUS_WORDS"])[s]); v != "" {
		return v
	}
	return s
}

type jevUnit struct {
	text string
	keys []string
}

func JevRequests(s *Source, f, wide *FileDiff, history map[string]any, model, question string) []*JevJob {
	if wide == nil {
		wide = f
	}
	keys := map[[2]int]string{}
	byKey := map[string]*Line{}
	for _, line := range f.Changed() {
		t := strings.TrimFunc(line.Text, isTextSpace)
		if t != "" && !jevCloser(t) {
			key := fmt.Sprintf("L%d", len(byKey)+1)
			keys[lineIdentity(line)] = key
			byKey[key] = line
		}
	}
	var units []jevUnit
	for _, h := range wide.Hunks {
		rows := h.Lines
		keyed := make([]string, len(rows))
		for i, r := range rows {
			if r.T != 0 {
				keyed[i] = keys[lineIdentity(r)]
			}
		}
		for start := 0; start < len(rows); {
			end, asked := start, 0
			for end < len(rows) && end-start < 240 && asked < 40 {
				if keyed[end] != "" {
					asked++
				}
				end++
			}
			var inside []string
			for _, k := range keyed[start:end] {
				if k != "" {
					inside = append(inside, k)
				}
			}
			if len(inside) > 0 {
				lo, hi := max(0, start-JevContext), min(len(rows), end+JevContext)
				header := "…"
				if lo == 0 {
					header = strings.TrimRightFunc(fmt.Sprintf("@@ -%d,%d +%d,%d @@ %s", h.OS, h.OL, h.NS, h.NL, h.Section), isTextSpace)
				}
				text := []string{header}
				for j := lo; j < hi; j++ {
					r := rows[j]
					sign := " "
					if r.T == 1 {
						sign = "+"
					} else if r.T == 2 {
						sign = "-"
					}
					text = append(text, fmt.Sprintf("%5s %s %s", keyed[j], sign, clipText(r.Text, 160)))
				}
				if hi < len(rows) {
					text = append(text, "…")
				}
				units = append(units, jevUnit{strings.Join(text, "\n"), inside})
			}
			start = end
		}
	}
	var groups [][]jevUnit
	var cur []jevUnit
	chars, count := 0, 0
	for _, u := range units {
		n := utf8.RuneCountInString(u.text)
		if len(cur) > 0 && (chars+n > 40000 || count+len(u.keys) > 40) {
			groups = append(groups, cur)
			cur = nil
			chars, count = 0, 0
		}
		cur = append(cur, u)
		chars += n
		count += len(u.keys)
	}
	if len(cur) > 0 {
		groups = append(groups, cur)
	}
	file := map[string]any{}
	for k, v := range map[string]string{"path": f.Path, "language": f.Lang, "kind": f.Kind, "module": f.Module, "package": f.Package, "status": statusWord(f.Status), "renamed_from": f.OldPath} {
		if v != "" {
			file[k] = v
		}
	}
	head := map[string]any{"change": map[string]any{"title": s.Title, "description": truncateText(s.Description, 1500)}, "file": file}
	if history != nil {
		head["file_history"] = history
	}
	var out []*JevJob
	for _, group := range groups {
		hunks, lines, questions := map[string]any{}, map[string]any{}, map[string]any{}
		index := map[string]*Line{}
		for i, u := range group {
			h := fmt.Sprintf("H%d", i+1)
			hunks[h] = u.text
			for _, k := range u.keys {
				line := byKey[k]
				change := "added"
				if line.T == 2 {
					change = "removed"
				}
				lines[k] = map[string]any{"change": change, "code": clipText(line.Text, 300), "hunk": h}
				if question == "" {
					questions[k+".attention"] = map[string]any{"type": "score", "instructions": fmt.Sprintf("How carefully must a human code reviewer read the changed line `lines.%s`, given the file and the change it belongs to? It is shown in context in `hunks.%s`.", k, h), "criteria": aiPrompts["JEV_LEVELS"]}
				} else {
					questions[k+".match"] = map[string]any{"type": "noul", "instructions": fmt.Sprintf("A reviewer reading this change asked: «%s». Is the changed line `lines.%s` one of the lines they are asking for? It is shown in context in `hunks.%s`.", question, k, h)}
				}
				index[k] = line
			}
		}
		state := cloneMap(head)
		state["hunks"], state["lines"] = hunks, lines
		out = append(out, &JevJob{File: f, Body: map[string]any{"model": model, "state": state, "questions": questions}, Index: index})
	}
	return out
}
func truncateText(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
func jevHalves(j *JevJob) []*JevJob {
	keys := make([]string, 0, len(j.Index))
	for k := range j.Index {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, k int) bool { return asInt(keys[i][1:]) < asInt(keys[k][1:]) })
	out := []*JevJob{}
	for _, part := range [][]string{keys[:len(keys)/2], keys[len(keys)/2:]} {
		state := cloneMap(asMap(j.Body["state"]))
		lines, index, questions, used := map[string]any{}, map[string]*Line{}, map[string]any{}, map[string]bool{}
		for _, k := range part {
			lines[k] = asMap(state["lines"])[k]
			index[k] = j.Index[k]
			used[asString(asMap(lines[k])["hunk"])] = true
		}
		hunks := map[string]any{}
		for h, v := range asMap(state["hunks"]) {
			if used[h] {
				hunks[h] = v
			}
		}
		for q, v := range asMap(j.Body["questions"]) {
			k, _, _ := strings.Cut(q, ".")
			if index[k] != nil {
				questions[q] = v
			}
		}
		state["lines"], state["hunks"] = lines, hunks
		body := cloneMap(j.Body)
		body["state"], body["questions"] = state, questions
		out = append(out, &JevJob{File: j.File, Body: body, Index: index})
	}
	return out
}
func runJevJob(j *JevJob, key string, a *Args) []*JevJob {
	cache := CacheKey(j.Body)
	if !a.AIRefresh {
		if c := ReadCache(cache); c != nil {
			j.Answers = asMap(c["reply"])
			j.Cached = true
			return []*JevJob{j}
		}
	}
	data, e := JevCall(j.Body, key)
	if e != nil {
		if strings.Contains(e.Error(), "max_tokens_exceeded") && len(j.Index) > 1 {
			var out []*JevJob
			for _, half := range jevHalves(j) {
				out = append(out, runJevJob(half, key, a)...)
			}
			return out
		}
		j.Error = e.Error()
		return []*JevJob{j}
	}
	j.Answers = asMap(data["answers"])
	if j.Answers == nil {
		j.Answers = map[string]any{}
	}
	j.Tokens = asInt(asMap(data["usage"])["input_tokens"])
	WriteCache(cache, j.Answers, map[string]any{"input": j.Tokens})
	return []*JevJob{j}
}
func RunJevJobs(jobs []*JevJob, key string, a *Args) []*JevJob {
	results := make([][]*JevJob, len(jobs))
	parallelJobs(len(jobs), a.AIConcurrency, func(i int) { results[i] = runJevJob(jobs[i], key, a) })
	var out []*JevJob
	for _, r := range results {
		out = append(out, r...)
	}
	return out
}
func parallelJobs(n, concurrency int, run func(int)) {
	if n == 0 {
		return
	}
	next := make(chan int)
	var wg sync.WaitGroup
	for i := 0; i < min(n, max(1, concurrency)); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range next {
				run(index)
			}
		}()
	}
	for i := 0; i < n; i++ {
		next <- i
	}
	close(next)
	wg.Wait()
}
func applyJev(j *JevJob) {
	names := asSlice(aiPrompts["JEV_LEVEL_NAMES"])
	for k, line := range j.Index {
		answer := asMap(j.Answers[k+".attention"])
		if _, ok := answer["score"]; !ok {
			continue
		}
		score := asFloat(answer["score"])
		if math.IsNaN(score) || math.IsInf(score, 0) {
			continue
		}
		line.A = intPtr(max(0, min(100, int(math.RoundToEven(score*25)))))
		type level struct {
			p float64
			n int
		}
		var likely []level
		for l, p := range asMap(answer["probabilities"]) {
			n, e := strconv.Atoi(l)
			if e == nil && n >= 0 && n < len(names) && asFloat(p) >= 0.15 {
				likely = append(likely, level{asFloat(p), n})
			}
		}
		sort.Slice(likely, func(i, j int) bool {
			if likely[i].p == likely[j].p {
				return likely[i].n > likely[j].n
			}
			return likely[i].p > likely[j].p
		})
		if *line.A >= 50 && len(likely) > 0 {
			var why []string
			for _, l := range likely[:min(2, len(likely))] {
				why = append(why, fmt.Sprintf("%s %.0f%%", asString(names[l.n]), l.p*100))
			}
			line.Why = "Jev: " + strings.Join(why, ", ")
		}
	}
}
func ScoreWithJev(s *Source, files []*FileDiff, a *Args) (map[string]any, error) {
	view, e := JevView(s, files, a)
	if e != nil {
		return nil, e
	}
	skip := map[string]bool{}
	for _, k := range SplitList([]string{a.AISkip}) {
		skip[k] = true
	}
	var jobs []*JevJob
	for _, f := range files {
		n := len(f.Changed())
		if f.Binary || skip[f.Kind] || n == 0 {
			continue
		}
		if n > a.AIMaxFileLines {
			f.AINote = fmt.Sprintf("Not sent to Jev: %d changed lines (--ai-max-file-lines)", n)
			continue
		}
		jobs = append(jobs, JevRequests(s, f, view[f.Path], FileHistory(s, f), a.JevModel, "")...)
	}
	if len(jobs) == 0 {
		fmt.Fprintln(aiLog(a), "Jev scoring: nothing to send")
		return map[string]any{}, nil
	}
	pending, tokens, lines := 0, 0, 0
	for _, j := range jobs {
		lines += len(j.Index)
		if a.AIRefresh || ReadCache(CacheKey(j.Body)) == nil {
			pending++
			tokens += utf8.RuneCountInString(canonicalJSON(j.Body))
		}
	}
	tokens /= 3
	expected := float64(tokens) * JevPrice / 1e6
	fmt.Fprintf(aiLog(a), "Jev scoring: %d requests, %d lines, ~%d input tokens, ~$%.3f; %d cached\n", len(jobs), lines, tokens, expected, len(jobs)-pending)
	if a.Estimate {
		return map[string]any{}, nil
	}
	if expected > a.AIMaxCost && !a.Yes {
		return nil, fmt.Errorf("Jev scoring would cost about $%.2f, over --ai-max-cost $%.2f; pass --yes or raise the limit", expected, a.AIMaxCost)
	}
	key := os.Getenv("TYPESAFE_API_KEY")
	if pending > 0 && key == "" {
		return nil, fmt.Errorf("--jev needs TYPESAFE_API_KEY")
	}
	started := time.Now()
	finished := RunJevJobs(jobs, key, a)
	failed, cached, spent, requests := 0, 0, 0, 0
	for _, j := range finished {
		if j.Answers == nil {
			failed++
			j.File.AINote = "Jev scoring failed: " + j.Error
		} else {
			applyJev(j)
		}
		if j.Cached {
			cached++
		}
		spent += j.Tokens
		if j.Tokens > 0 {
			requests++
		}
	}
	for _, f := range files {
		var scores []int
		for _, l := range f.Changed() {
			if l.A != nil {
				scores = append(scores, *l.A)
			}
		}
		if len(scores) > 0 {
			f.AI = map[string]any{"summary": "", "checks": []string{}, "risk": RiskOf(scores, f.Kind)}
		}
	}
	cost := float64(spent) * JevPrice / 1e6
	fmt.Fprintf(aiLog(a), "Jev scoring: %d/%d requests scored (%d cached) in %.0fs, $%.3f\n", len(finished)-failed, len(finished), cached, time.Since(started).Seconds(), cost)
	return map[string]any{"model": a.JevModel, "requests": len(finished), "cached": cached, "failed": failed, "usage": map[string]any{"input": spent, "requests": requests}, "cost": cost, "plan": nil}, nil
}
