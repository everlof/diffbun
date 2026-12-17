package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// These are protocol descriptions, kept independent of implementation code so
// the binary has the same command documentation as existing reports.
//
//go:embed protocol_help.txt
var PageCommands string

//go:embed protocol_help.json
var protocolHelpJSON []byte
var protocolHelp = func() map[string]any {
	var m map[string]any
	if err := json.Unmarshal(protocolHelpJSON, &m); err != nil {
		panic(err)
	}
	return m
}()
var chatDimensions = []string{"ext", "kind", "module", "folder", "name"}
var chatViews = []string{"view", "theme", "wrap", "fold", "hideImports", "hideWhitespace", "showWhitespace", "heat", "nums", "source", "group", "sort", "onlyFocus", "hideViewed"}
var chatSwitches = map[string]bool{"wrap": true, "fold": true, "hideImports": true, "hideWhitespace": true, "showWhitespace": true, "nums": true, "onlyFocus": true, "hideViewed": true}

func chatTruncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
func chatClip(s string, n int) string {
	if len([]rune(s)) > n {
		return chatTruncate(s, n) + "…"
	}
	return s
}
func ParentDirs(path string) []string {
	parts := strings.Split(path, "/")
	result := []string{}
	for k := 1; k < len(parts); k++ {
		result = append(result, strings.Join(parts[:k], "/")+"/")
	}
	return result
}
func commonChatValues(values []string, excludeCount int) []string {
	counts := map[string]int{}
	order := []string{}
	for _, v := range values {
		if counts[v] == 0 {
			order = append(order, v)
		}
		counts[v]++
	}
	sort.SliceStable(order, func(i, j int) bool { return counts[order[i]] > counts[order[j]] })
	out := []string{}
	for _, v := range order {
		if excludeCount > 0 && counts[v] >= excludeCount {
			continue
		}
		out = append(out, v)
		if len(out) >= 255 {
			break
		}
	}
	return out
}
func FileOptions(files []*FileDiff) map[string][]string {
	exts, kinds, modules, folders := []string{}, []string{}, []string{}, []string{}
	for _, f := range files {
		if f.Ext != "" {
			exts = append(exts, "."+f.Ext)
		}
		kinds = append(kinds, f.Kind)
		module := f.Module
		if module == "" {
			module = "(root)"
		}
		modules = append(modules, module)
		folders = append(folders, ParentDirs(f.Path)...)
	}
	ranked := append([]*FileDiff(nil), files...)
	risk := func(f *FileDiff) int {
		if len(f.AI) > 0 {
			return asInt(f.AI["risk"])
		}
		return f.HRisk
	}
	sort.SliceStable(ranked, func(i, j int) bool { return risk(ranked[i]) > risk(ranked[j]) })
	names := []string{}
	for _, f := range ranked[:min(255, len(ranked))] {
		names = append(names, f.Path)
	}
	return map[string][]string{"ext": commonChatValues(exts, 0), "kind": commonChatValues(kinds, 0), "module": commonChatValues(modules, 0), "folder": commonChatValues(folders, len(files)), "name": names}
}
func RouteBody(text string, files []*FileDiff, state map[string]any, model string, hasAI bool) map[string]any {
	options := FileOptions(files)
	questions := map[string]any{"intent": map[string]any{"type": "choice", "instructions": "What does the reviewer ask the review page to do?", "criteria": protocolHelp["routes"]}, "files.mode": map[string]any{"type": "choice", "instructions": "Does the message ask to show only the files it names, or to hide them?", "criteria": map[string]any{"only": "Show only those files", "hide": "Hide those files"}}}
	for _, dim := range chatDimensions {
		values := options[dim]
		if len(values) < 2 {
			continue
		}
		what := asString(asSlice(asMap(protocolHelp["file_dims"])[dim])[0])
		questions["files.by_"+dim] = map[string]any{"type": "noul", "instructions": "Does the message pick files by " + what + "?"}
		criteria := map[string]any{}
		for _, v := range values {
			criteria[v] = nil
			if dim == "kind" {
				criteria[v] = asMap(protocolHelp["kinds"])[v]
			}
		}
		questions["files."+dim] = map[string]any{"type": "choice", "instructions": "Which " + what + " does the message mean?", "criteria": criteria}
	}
	for _, name := range chatViews {
		if name == "source" && !hasAI {
			continue
		}
		spec := asSlice(asMap(protocolHelp["views"])[name])
		criteria := cloneObject(asMap(spec[1]))
		criteria["unchanged"] = "The message doesn't ask to change this."
		questions["view."+name] = map[string]any{"type": "choice", "instructions": spec[0], "criteria": criteria}
	}
	criteria := map[string]any{"unchanged": "The message doesn't ask to change this.", "higher": "Raise it, to see fewer and more important lines", "lower": "Lower it, to see more lines"}
	for n := 0; n <= 100; n += 5 {
		criteria[strconv.Itoa(n)] = fmt.Sprintf("Set it to %d", n)
	}
	questions["view.threshold"] = map[string]any{"type": "choice", "instructions": "What does the message ask the focus threshold to be? It's the score from 0 to 100 at which a changed line counts as worth focus.", "criteria": criteria}
	questions["go.where"] = map[string]any{"type": "choice", "instructions": "Where does the message ask to go?", "criteria": map[string]any{"file": "To a file it names", "next": "To the next important change", "prev": "To the previous important change", "top": "Back to the top of the page", "next_file": "To the next file", "prev_file": "To the previous file"}}
	questions["reset.what"] = map[string]any{"type": "choice", "instructions": "What does the message ask to clear?", "criteria": map[string]any{"marks": "The marked lines", "filters": "The file filters", "search": "The code search", "all": "Everything: marks, filters and search"}}
	return map[string]any{"model": model, "state": map[string]any{"reviewer_message": text, "page": map[string]any{"what_it_is": protocolHelp["page_about"], "settings_now": cloneObject(asMap(state["settings"]))}}, "questions": questions}
}
func chatChosen(v any) string { return asString(asMap(v)["choice"]) }
func chatLikely(v any) []string {
	answer := asMap(v)
	prob := asMap(answer["probabilities"])
	options := make([]string, 0, len(prob))
	for k, p := range prob {
		if asFloat(p) >= .25 {
			options = append(options, k)
		}
	}
	sort.Slice(options, func(i, j int) bool {
		a, b := asFloat(prob[options[i]]), asFloat(prob[options[j]])
		if a == b {
			return options[i] < options[j]
		}
		return a > b
	})
	if len(options) > 6 {
		options = options[:6]
	}
	top := chatChosen(v)
	has := false
	for _, s := range options {
		has = has || s == top
	}
	if top != "" && !has {
		options = append([]string{top}, options[:min(5, len(options))]...)
	}
	return options
}
func chatNoul(v any) float64 { return asFloat(asMap(v)["noul"]) }
func RouteCommands(answers map[string]any) map[string]any {
	intent := chatChosen(answers["intent"])
	if intent == "" {
		intent = "ask_agent"
	}
	confidence := asMap(answers["intent"])["confidence"]
	cmds := []any{}
	switch intent {
	case "show_files":
		picked := map[string]any{}
		for _, dim := range chatDimensions {
			choices := chatLikely(answers["files."+dim])
			if chatNoul(answers["files.by_"+dim]) >= .5 && len(choices) > 0 {
				facet := asString(asSlice(asMap(protocolHelp["file_dims"])[dim])[1])
				picked[facet] = choices
			}
		}
		if len(picked) > 0 {
			key := "inc"
			if chatChosen(answers["files.mode"]) == "hide" {
				key = "exc"
			}
			cmds = append(cmds, map[string]any{"do": "filter", "clear": true, key: picked})
		}
	case "change_view":
		changes := map[string]any{}
		for _, name := range append(append([]string{}, chatViews...), "threshold") {
			answer := asMap(answers["view."+name])
			value := chatChosen(answer)
			if value == "" || value == "unchanged" || asFloat(asMap(answer["probabilities"])[value]) < .5 {
				continue
			}
			if name == "threshold" {
				switch value {
				case "higher":
					changes[name] = "+10"
				case "lower":
					changes[name] = "-10"
				default:
					if n, err := strconv.Atoi(value); err == nil {
						changes[name] = n
					}
				}
			} else if chatSwitches[name] {
				changes[name] = value == "on"
			} else {
				changes[name] = value
			}
		}
		if len(changes) > 0 {
			changes["do"] = "set"
			cmds = append(cmds, changes)
		}
	case "go_to":
		where := chatChosen(answers["go.where"])
		if where == "" {
			where = "next"
		}
		if where != "file" {
			cmds = append(cmds, map[string]any{"do": "goto", "to": where})
		} else if path := chatChosen(answers["files.name"]); path != "" {
			cmds = append(cmds, map[string]any{"do": "goto", "path": path})
		}
	case "reset":
		what := chatChosen(answers["reset.what"])
		if what == "" {
			what = "all"
		}
		if what == "marks" || what == "all" {
			cmds = append(cmds, map[string]any{"do": "clearLens"})
		}
		if what == "filters" || what == "all" {
			cmds = append(cmds, map[string]any{"do": "filter", "clear": true})
		}
		if what == "search" || what == "all" {
			cmds = append(cmds, map[string]any{"do": "search", "query": ""})
		}
	}
	label := asString(asMap(protocolHelp["route_labels"])[intent])
	if label == "" {
		label = intent
	}
	if confidence != nil {
		label += fmt.Sprintf(", %.0f%% sure", asFloat(confidence)*100)
	}
	return map[string]any{"intent": intent, "confidence": confidence, "label": label, "cmds": cmds}
}

type JevChat struct {
	Source *Source
	Files  []*FileDiff
	Args   *Args
	Key    string
	hasAI  bool
	view   map[string]*FileDiff
	mu     sync.Mutex
	// A test seam keeps network calls out of chat tests.
	Call func(map[string]any, string) (map[string]any, error)
}

func NewJevChat(source *Source, files []*FileDiff, args *Args) *JevChat {
	j := &JevChat{Source: source, Files: files, Args: args, Key: os.Getenv("TYPESAFE_API_KEY"), Call: JevCall}
	for _, f := range files {
		for _, l := range f.Changed() {
			if l.A != nil {
				j.hasAI = true
				break
			}
		}
	}
	return j
}
func (j *JevChat) Ready() bool { return j != nil && j.Key != "" }
func (j *JevChat) Ask(body map[string]any) (map[string]any, error) {
	key := CacheKey(body)
	if cached := ReadCache(key); cached != nil {
		return asMap(cached["reply"]), nil
	}
	if !j.Ready() {
		return nil, errors.New("Jev needs TYPESAFE_API_KEY")
	}
	data, err := j.Call(body, j.Key)
	if err != nil {
		return nil, err
	}
	answers := asMap(data["answers"])
	WriteCache(key, answers, map[string]any{"input": asInt(asMap(data["usage"])["input_tokens"])})
	return answers, nil
}
func (j *JevChat) Route(text string, state map[string]any) (map[string]any, error) {
	answers, err := j.Ask(RouteBody(text, j.Files, state, j.Args.JevModel, j.hasAI))
	if err != nil {
		return nil, err
	}
	return RouteCommands(answers), nil
}
func (j *JevChat) View() (map[string]*FileDiff, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.view == nil {
		var err error
		j.view, err = JevView(j.Source, j.Files, j.Args)
		if err != nil {
			return nil, err
		}
	}
	return j.view, nil
}
func (j *JevChat) Find(question string, paths []string) (map[string]any, error) {
	wanted := map[string]bool{}
	for _, p := range paths {
		wanted[p] = true
	}
	skip := map[string]bool{}
	for _, k := range strings.Split(j.Args.AISkip, ",") {
		skip[strings.TrimSpace(k)] = true
	}
	files := []*FileDiff{}
	for _, f := range j.Files {
		n := len(f.Changed())
		if (len(wanted) == 0 || wanted[f.Path]) && !f.Binary && !skip[f.Kind] && n > 0 && n <= j.Args.AIMaxFileLines {
			files = append(files, f)
		}
	}
	found := map[string]any{"lines": []any{}, "checked": 0, "requests": 0, "failed": 0, "cost": 0.0, "seconds": 0.0}
	if len(files) == 0 {
		return found, nil
	}
	view, err := j.View()
	if err != nil {
		return nil, err
	}
	question = chatClip(strings.Join(strings.Fields(question), " "), 600)
	jobs := []*JevJob{}
	checked, pendingChars, pending := 0, 0, 0
	for _, f := range files {
		wide := view[f.Path]
		if wide == nil {
			wide = f
		}
		for _, job := range JevRequests(j.Source, f, wide, nil, j.Args.JevModel, question) {
			jobs = append(jobs, job)
			checked += len(job.Index)
			if ReadCache(CacheKey(job.Body)) == nil {
				pendingChars += len([]rune(canonicalJSON(job.Body)))
				pending++
			}
		}
	}
	found["checked"] = checked
	if len(jobs) == 0 {
		return found, nil
	}
	expected := float64(pendingChars/3) * JevPrice / 1e6
	if expected > j.Args.AIMaxCost {
		return nil, fmt.Errorf("checking %s lines would cost about $%.2f, over --ai-max-cost; filter the files first", chatCount(checked), expected)
	}
	if pending > 0 && !j.Ready() {
		return nil, errors.New("Jev needs TYPESAFE_API_KEY")
	}
	start := time.Now()
	finished := RunJevJobs(jobs, j.Key, j.Args)
	hits := []any{}
	failed, tokens := 0, 0
	for _, job := range finished {
		if job.Answers == nil {
			failed++
		}
		tokens += job.Tokens
		for key, l := range job.Index {
			p := chatNoul(job.Answers[key+".match"])
			if p < .5 {
				continue
			}
			line, side := l.N, "new"
			if l.T == 2 {
				line, side = l.O, "old"
			}
			hits = append(hits, map[string]any{"path": job.File.Path, "line": line, "side": side, "p": math.Round(p*100) / 100, "text": chatClip(strings.TrimSpace(l.Text), 200)})
		}
	}
	sort.SliceStable(hits, func(a, b int) bool {
		x, y := asMap(hits[a]), asMap(hits[b])
		if asString(x["path"]) != asString(y["path"]) {
			return asString(x["path"]) < asString(y["path"])
		}
		return asInt(x["line"]) < asInt(y["line"])
	})
	found["lines"] = hits
	found["requests"] = len(finished)
	found["failed"] = failed
	found["cost"] = float64(tokens) * JevPrice / 1e6
	found["seconds"] = time.Since(start).Seconds()
	return found, nil
}
func FoundText(found map[string]any) string {
	checked, requests, failed := asInt(found["checked"]), asInt(found["requests"]), asInt(found["failed"])
	if checked == 0 {
		return "There are no changed lines to check in the files shown."
	}
	spent := fmt.Sprintf("%s changed %s checked in %d %s, %.0f s, $%.3f", chatCount(checked), plural(checked, "line"), requests, plural(requests, "request"), asFloat(found["seconds"]), asFloat(found["cost"]))
	if failed > 0 {
		spent += fmt.Sprintf("; %d %s failed, so some lines weren't checked", failed, plural(failed, "request"))
	}
	lines := asSlice(found["lines"])
	if len(lines) == 0 {
		return "Jev found no lines like that (" + spent + ")."
	}
	files := map[string]bool{}
	for _, x := range lines {
		files[asString(asMap(x)["path"])] = true
	}
	return fmt.Sprintf("Marked %d %s in %d %s (%s). n and N step through them.", len(lines), plural(len(lines), "line"), len(files), plural(len(files), "file"), spent)
}

func chatCount(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
