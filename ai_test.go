package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func aiFixture(t *testing.T, flags ...string) (*Source, []*FileDiff, *Args) {
	t.Helper()
	a, e := ParseArgs(flags)
	if e != nil {
		t.Fatal(e)
	}
	text := "diff --git a/a.kt b/a.kt\n--- a/a.kt\n+++ b/a.kt\n@@ -1,2 +1,3 @@\n class Repo {\n+    fun load(id: String) = if (id.isEmpty()) null else cache[id]\n }\n"
	files := ParseDiff(text, nil)
	for _, f := range files {
		f.Lang, f.Ext = LangOf(f.Path)
		f.Kind = KindOf(f.Path, f.Lang, f.Ext)
	}
	ScoreHeuristics(files)
	s := &Source{Title: "Fix loading", Key: "patch:test", HeadMode: "patch", Patches: []Patch{{Text: text}}}
	return s, files, a
}
func isolatedAI(t *testing.T) {
	t.Helper()
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "TYPESAFE_API_KEY"} {
		t.Setenv(k, "")
	}
}
func fakeAIReply() map[string]any {
	return map[string]any{"stop_reason": "end_turn", "content": []any{map[string]any{"type": "text", "text": `{"lines":[{"from":1,"to":1,"score":80,"why":"Check missing IDs"}],"summary":"Guards the lookup.","checks":["Check empty IDs"],"risk":70}`}}, "usage": map[string]any{"input_tokens": 100, "output_tokens": 20, "cache_read_input_tokens": 30, "cache_creation_input_tokens": 40}}
}

func TestClaudeHTTPScoringPlanAndCache(t *testing.T) {
	isolatedAI(t)
	t.Setenv("ANTHROPIC_API_KEY", "test-only")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/messages" || r.Header.Get("X-Api-Key") != "test-only" {
			t.Error("unexpected Claude request")
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("invalid request")
		}
		if body["fallbacks"] != "default" || r.Header.Get("Anthropic-Beta") == "" {
			t.Error("fallback contract missing")
		}
		reply := fakeAIReply()
		if asInt(body["max_tokens"]) == 8000 {
			reply["content"] = []any{map[string]any{"type": "text", "text": `{"overview":"Guard lookups.","plan":["Review empty IDs."]}`}}
		}
		_ = json.NewEncoder(w).Encode(reply)
	}))
	defer server.Close()
	t.Setenv("ANTHROPIC_BASE_URL", server.URL)
	s, files, a := aiFixture(t, "--ai")
	result, e := ScoreWithAI(s, files, a)
	if e != nil {
		t.Fatal(e)
	}
	if calls.Load() != 2 || asInt(result["failed"]) != 0 || asMap(result["plan"])["overview"] != "Guard lookups." {
		t.Fatal("scoring or plan failed")
	}
	line := files[0].Changed()[0]
	if line.A == nil || *line.A != 80 || line.Why != "Check missing IDs" {
		t.Fatal("line score not applied")
	}
	t.Setenv("ANTHROPIC_API_KEY", "")
	s, files, a = aiFixture(t, "--ai")
	result, e = ScoreWithAI(s, files, a)
	if e != nil {
		t.Fatal(e)
	}
	if calls.Load() != 2 || asInt(result["cached"]) != 1 || result["usage"].(*AIUsage).Requests != 0 {
		t.Fatal("cache hit made a request")
	}
}
func TestAICostAndEstimateNeverSend(t *testing.T) {
	isolatedAI(t)
	s, f, a := aiFixture(t, "--ai", "--ai-max-cost", "0")
	if _, e := ScoreWithAI(s, f, a); e == nil || !strings.Contains(e.Error(), "--ai-max-cost") {
		t.Fatal("cost guard must precede credential check")
	}
	a.Estimate = true
	if _, e := ScoreWithAI(s, f, a); e != nil {
		t.Fatal(e)
	}
	a.Jev = true
	a.Estimate = false
	if _, e := ScoreWithJev(s, f, a); e == nil || !strings.Contains(e.Error(), "--ai-max-cost") {
		t.Fatal("Jev cost guard failed")
	}
	a.Estimate = true
	if _, e := ScoreWithJev(s, f, a); e != nil {
		t.Fatal(e)
	}
}
func TestAIReplyFailuresAndSpans(t *testing.T) {
	for reason, billed := range map[string]bool{"refusal": false, "max_tokens": true, "schema_enforcement_failed": true} {
		m := fakeAIReply()
		m["stop_reason"] = reason
		if _, spent, e := readAIReply(m); e == nil || (spent != nil) != billed {
			t.Fatalf("%s: %v, %v", reason, spent, e)
		}
	}
	// A model that refused halfway leaves unfinished JSON before the answer of the one that took over.
	m := fakeAIReply()
	m["content"] = append([]any{map[string]any{"type": "text", "text": `{"lines":[{"fr`}, map[string]any{"type": "fallback"}}, asSlice(m["content"])...)
	if reply, _, e := readAIReply(m); e != nil || asString(reply["summary"]) != "Guards the lookup." {
		t.Fatalf("the answer after a fallback: %v, %v", reply, e)
	}
	m = fakeAIReply()
	m["content"] = []any{map[string]any{"type": "text", "text": "not json"}}
	if _, _, e := readAIReply(m); e == nil {
		t.Fatal("invalid JSON accepted")
	}
	j := &AIJob{File: &FileDiff{}, Index: map[int]*Line{}}
	for i := 1; i <= 8; i++ {
		j.Index[i] = &Line{T: 1, N: i}
	}
	j.Reply = map[string]any{"lines": []any{map[string]any{"from": 1, "to": 2, "score": 80, "why": "short"}, map[string]any{"from": 8, "to": 3, "score": 140, "why": "long"}, map[string]any{"from": "bad", "score": 5}}, "summary": "First.", "checks": []string{"a", " ", "b"}, "risk": 30}
	applyAIReply(j)
	j.Reply = map[string]any{"summary": "Second.", "checks": []string{"c", "d", "e", "f"}, "risk": "20"}
	applyAIReply(j)
	if *j.Index[1].A != 80 || *j.Index[8].A != 100 || j.Index[3].Why != "long" || j.Index[8].Why != "" || j.File.AI["summary"] != "First. Second." || len(asSlice(j.File.AI["checks"])) != 5 {
		t.Fatal("span/summary behavior changed")
	}
}
func TestAIChunkCoverage(t *testing.T) {
	a, _ := ParseArgs([]string{"--ai"})
	f := &FileDiff{Path: "Big.kt", Kind: "source", Lang: "kotlin", Status: "A", Hunks: []*Hunk{{}}}
	for i := 1; i <= 650; i++ {
		f.Hunks[0].Lines = append(f.Hunks[0].Lines, &Line{T: 1, N: i, Text: fmt.Sprintf("val v%d = %d", i, i)})
	}
	jobs := buildAIJobs([]*FileDiff{f}, map[string]*FileDiff{f.Path: f}, a)
	if len(jobs) != 3 || len(jobs[0].Index) != 300 || len(jobs[2].Index) != 50 || jobs[2].Index[50] != f.Hunks[0].Lines[649] {
		t.Fatal("chunk boundaries lost or duplicated lines")
	}
	if !strings.Contains(jobs[1].Prompt, `part="2 of 3"`) || !strings.Contains(jobs[1].Prompt, "continued") {
		t.Fatal("chunk metadata missing")
	}
}
func TestJevHTTPScoringSplittingAndCache(t *testing.T) {
	isolatedAI(t)
	t.Setenv("TYPESAFE_API_KEY", "test-only")
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if r.Header.Get("Authorization") != "Bearer test-only" {
			t.Error("missing Jev authorization")
		}
		qs := asMap(body["questions"])
		if len(qs) > 1 {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error_type":"max_tokens_exceeded"}`))
			return
		}
		answers := map[string]any{}
		for k := range qs {
			answers[k] = map[string]any{"score": 3.6, "probabilities": map[string]any{"3": 0.7, "4": 0.2, "2": 0.1}}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"answers": answers, "usage": map[string]any{"input_tokens": 1000}})
	}))
	defer server.Close()
	before := jevAPI
	jevAPI = server.URL
	t.Cleanup(func() { jevAPI = before })
	s, files, a := aiFixture(t, "--jev")
	files[0].Hunks[0].Lines = append(files[0].Hunks[0].Lines, &Line{T: 1, N: 4, Text: "return item"})
	result, e := ScoreWithJev(s, files, a)
	if e != nil {
		t.Fatal(e)
	}
	if calls.Load() != 3 || asInt(result["requests"]) != 2 || asInt(result["failed"]) != 0 {
		t.Fatal("request was not split")
	}
	for _, l := range files[0].Changed() {
		if l.A == nil || *l.A != 90 || l.Why != "Jev: a mistake would matter 70%, a subtle mistake would harm 20%" {
			t.Fatal("Jev score/probabilities changed")
		}
	}
	jobs := JevRequests(s, files[0], files[0], nil, a.JevModel, "")
	for _, half := range jevHalves(jobs[0]) {
		t.Setenv("TYPESAFE_API_KEY", "")
		got := RunJevJobs([]*JevJob{half}, "", a)
		if !got[0].Cached {
			t.Fatal("split cache unavailable")
		}
	}
}
func TestBatchResults(t *testing.T) {
	isolatedAI(t)
	t.Setenv("ANTHROPIC_API_KEY", "test-only")
	s, files, a := aiFixture(t, "--ai", "--ai-batch", "--no-ai-plan")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/messages/batches":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "batch-test"})
		case "/v1/messages/batches/batch-test":
			_ = json.NewEncoder(w).Encode(map[string]any{"processing_status": "ended", "request_counts": map[string]any{"succeeded": 1}})
		case "/v1/messages/batches/batch-test/results":
			_ = json.NewEncoder(w).Encode(map[string]any{"custom_id": "f0p0", "result": map[string]any{"type": "succeeded", "message": fakeAIReply()}})
		default:
			t.Error("unexpected batch endpoint")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	t.Setenv("ANTHROPIC_BASE_URL", server.URL)
	result, e := ScoreWithAI(s, files, a)
	if e != nil {
		t.Fatal(e)
	}
	if asInt(result["failed"]) != 0 || files[0].Changed()[0].A == nil {
		t.Fatal("batch reply was lost")
	}
}

func TestBatchCollectedAfterTheChangeMovedOn(t *testing.T) {
	isolatedAI(t)
	t.Setenv("ANTHROPIC_API_KEY", "test-only")
	ended := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/messages/batches":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "batch-test"})
		case !ended:
			w.WriteHeader(404) // as if the reader left it running
		case strings.HasSuffix(r.URL.Path, "/results"):
			_ = json.NewEncoder(w).Encode(map[string]any{"custom_id": "f0p0", "result": map[string]any{"type": "succeeded", "message": fakeAIReply()}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"processing_status": "ended"})
		}
	}))
	defer server.Close()
	t.Setenv("ANTHROPIC_BASE_URL", server.URL)
	s, files, a := aiFixture(t, "--ai", "--ai-batch", "--no-ai-plan")
	if _, e := ScoreWithAI(s, files, a); e == nil {
		t.Fatal("the batch isn't done yet")
	}
	ended = true
	s, files, a = aiFixture(t, "--ai", "--ai-batch-id", "batch-test", "--no-ai-plan", "--ai-max-cost", "0")
	first := ParseDiff("diff --git a/Billing.kt b/Billing.kt\n--- a/Billing.kt\n+++ b/Billing.kt\n@@ -1 +1,2 @@\n class Billing\n+val vat = 25\n", nil)[0]
	first.Lang, first.Kind, first.Ext = "kotlin", "source", "kt"
	files = append([]*FileDiff{first}, files...)
	ScoreHeuristics(files)
	if _, e := ScoreWithAI(s, files, a); e != nil {
		t.Fatalf("a batch that was paid for is collected at any limit: %v", e)
	}
	if first.Changed()[0].A != nil || files[1].Changed()[0].A == nil {
		t.Fatalf("the reply about a.kt went to %v and %v", first.Changed()[0].A, files[1].Changed()[0].A)
	}
}
func TestAIModels(t *testing.T) {
	isolatedAI(t)
	t.Setenv("ANTHROPIC_API_KEY", "test-only")
	fallbacks := map[string]any{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		fallbacks[asString(body["model"])] = body["fallbacks"]
		_ = json.NewEncoder(w).Encode(fakeAIReply())
	}))
	defer server.Close()
	t.Setenv("ANTHROPIC_BASE_URL", server.URL)
	for model, want := range map[string]any{"claude-opus-5-6": "default", "claude-sonnet-5-6": "default", "claude-haiku-5-5": nil, "claude-opus-4-8": nil} {
		if _, e := callModel(map[string]any{"model": model}, true); e != nil || fallbacks[model] != want {
			t.Errorf("%s fell back to %v, want %v (%v)", model, fallbacks[model], want, e)
		}
	}
	// Reading from the cache costs less than plain input, and writing to it costs more.
	for model, v := range asMap(aiPrompts["PRICES"]) {
		if p := asSlice(v); len(p) != 4 || asFloat(p[2]) >= asFloat(p[0]) || asFloat(p[0]) >= asFloat(p[3]) || asFloat(p[3]) >= asFloat(p[1]) {
			t.Errorf("%s: input %v, output %v, cache read %v, cache write %v", model, p[0], p[1], p[2], p[3])
		}
	}
	for _, c := range []struct{ model, effort, want string }{
		{"claude-haiku-5-5", "low", "disabled"}, {"claude-sonnet-5", "high", "disabled"}, {"claude-sonnet-5-5", "low", "between_tools"},
		{"claude-sonnet-5-5", "max", ""}, {"claude-opus-5-6", "low", ""}, {"claude-opus-4-8", "low", ""},
	} {
		if got := thinkingOff(&Args{AIModel: c.model, AIEffort: c.effort, AIThinking: "off"}); got != c.want {
			t.Errorf("--ai-thinking off, %s at %s: %q, want %q", c.model, c.effort, got, c.want)
		}
	}
	estimate := func(model, thinking string) string {
		var out bytes.Buffer
		a := &Args{Log: &out, AIModel: model, AIEffort: "low", AIThinking: thinking}
		jobs := []*AIJob{{File: &FileDiff{}, Prompt: strings.Repeat("x", 32000), Index: map[int]*Line{1: {}}}}
		printAIEstimate(estimateAI(jobs, 3200, a), a, 0, nil)
		return out.String()
	}
	for _, c := range []struct{ model, thinking, want string }{
		{"claude-opus-5-5", "auto", "claude-opus-5-5      $    0.07 $   0.04  <- --ai-model\n  claude-fable-5-2 "},
		{"claude-sonnet-5-6", "auto", "claude-sonnet-5-6    $    0.03 $   0.02  <- --ai-model\n  claude-fable-5-2 "},
		{"claude-next-1", "auto", "claude-next-1           price not known  <- --ai-model\n"},
		{"claude-opus-5-6", "off", "--ai-thinking off changes nothing: claude-opus-5-6 always thinks at this effort\n"},
	} {
		if got := estimate(c.model, c.thinking); !strings.Contains(got, c.want) || strings.Count(got, c.model+" ") > 2 {
			t.Errorf("%s:\n%s", c.model, got)
		}
	}
}
func TestAIWithoutAKnownPrice(t *testing.T) {
	isolatedAI(t)
	s, files, a := aiFixture(t, "--ai", "--ai-model", "claude-next-1")
	if _, e := ScoreWithAI(s, files, a); e == nil || !strings.Contains(e.Error(), "price of claude-next-1 isn't known") {
		t.Fatalf("--ai-max-cost can't hold a model without a price: %v", e)
	}
	a.Yes = true
	if _, e := ScoreWithAI(s, files, a); e == nil || !strings.Contains(e.Error(), "ANTHROPIC_API_KEY") {
		t.Fatalf("--yes goes ahead: %v", e)
	}
	var out bytes.Buffer
	counted := 12
	printAIEstimate(aiEstimate{Requests: 500}, &Args{Log: &out}, 0, &counted)
	if !strings.Contains(out.String(), "12 input tokens counted by the API, for the first 400 requests") {
		t.Fatal(out.String())
	}
}
