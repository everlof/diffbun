package main

import (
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
	for _, reason := range []string{"refusal", "max_tokens"} {
		m := fakeAIReply()
		m["stop_reason"] = reason
		if _, _, e := readAIReply(m); e == nil {
			t.Fatal("incomplete/refused response accepted")
		}
	}
	m := fakeAIReply()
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
