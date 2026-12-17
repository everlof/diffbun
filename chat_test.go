package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func routeChoice(value string, p float64) map[string]any {
	return map[string]any{"choice": value, "confidence": p, "probabilities": map[string]any{value: p}}
}
func TestJevRouteCommandsUseOnlyConfidentAnswers(t *testing.T) {
	both := routeChoice(".kt", .6)
	both["probabilities"] = map[string]any{".kt": .6, ".swift": .3, ".md": .1}
	got := RouteCommands(map[string]any{"intent": routeChoice("show_files", .9), "files.mode": routeChoice("only", .9), "files.by_ext": map[string]any{"noul": .8}, "files.ext": both, "files.by_kind": map[string]any{"noul": .2}, "files.kind": routeChoice("test", .9)})
	want := `[{"clear":true,"do":"filter","inc":{"ext":[".kt",".swift"]}}]`
	raw, _ := json.Marshal(got["cmds"])
	if string(raw) != want || got["label"] != "show files, 90% sure" {
		t.Fatal(got)
	}
	got = RouteCommands(map[string]any{"intent": routeChoice("change_view", .9), "view.view": routeChoice("split", .9), "view.fold": routeChoice("on", .8), "view.theme": routeChoice("unchanged", .9), "view.wrap": routeChoice("on", .4), "view.threshold": routeChoice("higher", .7)})
	cmd := asMap(asSlice(got["cmds"])[0])
	if cmd["view"] != "split" || cmd["fold"] != true || cmd["threshold"] != "+10" || cmd["wrap"] != nil || cmd["theme"] != nil {
		t.Fatal(got)
	}
	reset := RouteCommands(map[string]any{"intent": routeChoice("reset", .9), "reset.what": routeChoice("all", .9)})
	if len(asSlice(reset["cmds"])) != 3 {
		t.Fatal(reset)
	}
	if RouteCommands(nil)["intent"] != "ask_agent" {
		t.Fatal("wrong default")
	}
}
func TestRouteQuestionsDescribeAvailableFiles(t *testing.T) {
	files := []*FileDiff{{Path: "app/Repo.kt", Ext: "kt", Kind: "source", HRisk: 50}}
	one := RouteBody("only kotlin", files, map[string]any{"settings": map[string]any{"view": "unified"}}, "jev-test", false)
	questions := asMap(one["questions"])
	for key := range questions {
		if strings.HasPrefix(key, "files.by_") {
			t.Fatal("one file has a selection question")
		}
	}
	if questions["view.source"] != nil {
		t.Fatal("heuristic review offered AI scores")
	}
	files = append(files, &FileDiff{Path: "ios/Title.swift", Ext: "swift", Kind: "source"})
	two := asMap(RouteBody("only kotlin", files, nil, "jev-test", true)["questions"])
	if two["files.by_ext"] == nil || two["view.source"] == nil || two["files.kind"] != nil {
		t.Fatal(two)
	}
	if _, ok := asMap(asMap(two["files.folder"])["criteria"])["ios/"]; !ok {
		t.Fatal("missing folder")
	}
}
func TestJevChatFindUsesMockedAPIAndCache(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	args, err := ParseArgs([]string{"--context", "20"})
	if err != nil {
		t.Fatal(err)
	}
	files := []*FileDiff{{Path: "app/Repo.kt", Ext: "kt", Kind: "source", Hunks: []*Hunk{{OS: 1, OL: 2, NS: 1, NL: 2, Lines: []*Line{{T: 1, N: 1, Text: "if (id == null) return"}, {T: 1, N: 2, Text: "val title = \"Hello\""}}}}}, {Path: "ios/Title.swift", Ext: "swift", Kind: "source", Hunks: []*Hunk{{OS: 1, OL: 1, NS: 1, NL: 1, Lines: []*Line{{T: 1, N: 1, Text: "let title = \"Hello\""}}}}}}
	var mu sync.Mutex
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" {
			t.Error("missing API auth")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		mu.Lock()
		calls++
		mu.Unlock()
		answers := map[string]any{}
		for q := range asMap(body["questions"]) {
			key := strings.Split(q, ".")[0]
			code := asString(asMap(asMap(asMap(body["state"])["lines"])[key])["code"])
			p := .1
			if strings.Contains(code, "if (") {
				p = .9
			}
			answers[q] = map[string]any{"noul": p}
		}
		writeJSON(w, 200, map[string]any{"answers": answers, "usage": map[string]any{"input_tokens": 1000}})
	}))
	defer server.Close()
	oldAPI := jevAPI
	jevAPI = server.URL
	defer func() { jevAPI = oldAPI }()
	chat := NewJevChat(&Source{Title: "test"}, files, args)
	chat.Key = "test-key"
	found, err := chat.Find("null checks", []string{"app/Repo.kt"})
	if err != nil {
		t.Fatal(err)
	}
	if asInt(found["checked"]) != 2 || asInt(found["requests"]) != 1 || len(asSlice(found["lines"])) != 1 {
		t.Fatal(found)
	}
	line := asMap(asSlice(found["lines"])[0])
	if line["path"] != "app/Repo.kt" || asInt(line["line"]) != 1 || line["side"] != "new" {
		t.Fatal(line)
	}
	cached, err := chat.Find("null checks", []string{"app/Repo.kt"})
	if err != nil || asFloat(cached["cost"]) != 0 {
		t.Fatal(cached, err)
	}
	mu.Lock()
	n := calls
	mu.Unlock()
	if n != 1 {
		t.Fatalf("cache missed: %d calls", n)
	}
	args.AIMaxCost = 0
	if _, err := chat.Find("another question", nil); err == nil || !strings.Contains(err.Error(), "--ai-max-cost") {
		t.Fatal("cost guard missing", err)
	}
}
func TestJevRoutingFallsBackToAgentAndCachesAnswers(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	h := testHub(t)
	h.Jev.Key = "test-key"
	calls := 0
	h.Jev.Call = func(body map[string]any, key string) (map[string]any, error) {
		calls++
		return map[string]any{"answers": map[string]any{"intent": routeChoice("ask_agent", .9)}, "usage": map[string]any{"input_tokens": 500}}, nil
	}
	msg := h.Post("you", "Why?", map[string]any{"to": "auto"})
	h.JevTurn(msg, nil, true)
	if asInt(h.Status()["queued"]) != 1 {
		t.Fatal(h.Status())
	}
	h.JevTurn(h.Post("you", "Why?", map[string]any{"to": "jev"}), nil, false)
	if calls != 1 {
		t.Fatal("route answer not cached")
	}
	last := h.History(1)[0]
	if !strings.Contains(asString(last["text"]), "Send it to the agent instead") {
		t.Fatal(last)
	}
}
