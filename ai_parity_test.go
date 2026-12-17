package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func aiParityFixture(t *testing.T, variant string) (*Source, *FileDiff, *Args) {
	t.Helper()
	a, err := ParseArgs([]string{"--ai", "--no-ai-plan"})
	if err != nil {
		t.Fatal(err)
	}
	s := &Source{Label: "fixture.patch", Key: "patch:parity", Title: "Säker 🦄 & <review>", Description: "  " + strings.Repeat("å🌿 review & \"quoted\"\n", 190) + "  ", Commits: []Commit{{SHA: "a", Subject: "Ship “quotes”", Author: "alice 🦄"}, {SHA: "b", Subject: "Fix åäö", Author: "bob"}}, Patches: []Patch{{}}}
	f := &FileDiff{Path: "src/\"svärd\"&'é.kt", OldPath: "old/'svärd'.kt", Status: "R", Lang: "kotlin", Kind: "source", Module: ":core&\"unicode\"", Package: "com.example.å"}
	switch variant {
	case "unicode":
		f.Hunks = []*Hunk{{OS: 1, OL: 3, NS: 1, NL: 4, Section: "fun review()", Lines: []*Line{{O: 1, N: 1, Text: "class Repo {"}, {T: 2, O: 2, Text: "val label = \"före 🦄\""}, {T: 1, N: 2, Text: "val label = \"efter 🌿\""}, {T: 1, N: 3, Text: "val separator = \"\\u2028\" + \"\u2029\""}, {T: 1, N: 4, Text: "}\u2003 )"}, {O: 3, N: 5, Text: "}"}}}}
	case "split":
		h := &Hunk{OS: 1, OL: 1, NS: 1, NL: 652, Section: "fun review()", Lines: []*Line{{O: 1, N: 1, Text: "class Repo {"}}}
		for i := 1; i < 652; i++ {
			text := fmt.Sprintf("val färg%d = \"%d 🦄\"", i, i)
			if i%31 == 0 {
				text = "}"
			}
			h.Lines = append(h.Lines, &Line{T: 1, N: i + 1, Text: text})
			if i%40 == 0 {
				h.Lines = append(h.Lines, &Line{O: i + 1, N: i + 1, Text: "// surrounding å🌿"})
			}
		}
		f.Hunks = []*Hunk{h}
	case "chars":
		for i := 0; i < 7; i++ {
			h := &Hunk{OS: i*40 + 1, NS: i*40 + 1, NL: 40, Section: "section å🌿"}
			for j := 0; j < 40; j++ {
				h.Lines = append(h.Lines, &Line{T: 1, N: i*40 + j + 1, Text: fmt.Sprintf("val färg%d_%d = \"", i, j) + strings.Repeat("å🌿", 190) + "\""})
			}
			f.Hunks = append(f.Hunks, h)
		}
	}
	return s, f, a
}

func parityHash(s string) string {
	hash := sha256.Sum256([]byte(s))
	return hex.EncodeToString(hash[:])
}

func aiParityGolden(t *testing.T) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal([]byte(aiParityExpected), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestPythonAIRequestAndCacheParity(t *testing.T) {
	golden := aiParityGolden(t)
	for _, variant := range []string{"unicode", "split", "chars"} {
		t.Run(variant, func(t *testing.T) {
			s, f, a := aiParityFixture(t, variant)
			want := asMap(golden[variant])
			context := changeContext(s, []*FileDiff{f})
			if got := parityHash(context); got != want["context"] {
				t.Errorf("change context differs from Python: %s", got)
			}
			system := systemBlocks(context, asString(aiPrompts["SYSTEM_PROMPT"]))
			jobs := buildAIJobs([]*FileDiff{f}, map[string]*FileDiff{f.Path: f}, a)
			wantedJobs := asSlice(want["jobs"])
			if len(jobs) != len(wantedJobs) {
				t.Fatalf("got %d jobs, want %d", len(jobs), len(wantedJobs))
			}
			for i, j := range jobs {
				expected := asMap(wantedJobs[i])
				params := requestParams(a, system, j.Prompt, aiPrompts["LINE_SCHEMA"], 16000)
				if j.Key != expected["key"] || len(j.Index) != asInt(expected["count"]) {
					t.Errorf("job %d changed identity or coverage", i)
				}
				if got := parityHash(j.Prompt); got != expected["prompt"] {
					t.Errorf("job %d prompt differs from Python: %s", i, got)
				}
				if got := CacheKey(params); got != expected["cache"] {
					t.Errorf("job %d cache differs from Python: %s", i, got)
				}
			}
			history := map[string]any{"commits_in_the_6_months_before": 7, "of_which_bug_fixes": 2, "authors": 3, "latest_commit_subjects": []string{"Fix å🌿", "Review & < >"}}
			for _, mode := range []string{"attention", "find"} {
				question := ""
				if mode == "find" {
					question = "Var ändras 🦄 till 🌿?"
				}
				jobs := JevRequests(s, f, f, history, a.JevModel, question)
				expected := asSlice(want[mode])
				if len(jobs) != len(expected) {
					t.Fatalf("%s: %d jobs, want %d", mode, len(jobs), len(expected))
				}
				for i, j := range jobs {
					e := asMap(expected[i])
					if len(j.Index) != asInt(e["count"]) || CacheKey(j.Body) != e["cache"] {
						t.Errorf("%s job %d differs from Python: %s", mode, i, CacheKey(j.Body))
					}
				}
				for i, half := range jevHalves(jobs[0]) {
					if CacheKey(half.Body) != asSlice(want[mode+"_halves"])[i] {
						t.Errorf("%s half %d differs from Python", mode, i)
					}
				}
			}
		})
	}
}

func TestPythonCanonicalJSONParity(t *testing.T) {
	for i, value := range asSlice(aiParityGolden(t)["canonical"]) {
		fixture := asMap(value)
		input := asMap(fixture["input"])
		if got := canonicalJSON(input); got != fixture["json"] {
			t.Errorf("case %d: canonical JSON differs\ngot  %q\nwant %q", i, got, fixture["json"])
		}
		if got := CacheKey(input); got != fixture["cache"] {
			t.Errorf("case %d: cache differs from Python: %s", i, got)
		}
	}
}

func TestPythonThinkingRequestParity(t *testing.T) {
	for _, value := range asSlice(aiParityGolden(t)["params"]) {
		fixture := asMap(value)
		a := &Args{AIModel: asString(fixture["model"]), AIThinking: asString(fixture["thinking"]), AIEffort: asString(fixture["effort"])}
		params := requestParams(a, systemBlocks("context å🌿", "system & < >"), "user \"é\"", map[string]any{"type": "object"}, 8000)
		if got := CacheKey(params); got != fixture["cache"] {
			t.Errorf("%s/%s/%s request differs from Python", a.AIModel, a.AIThinking, a.AIEffort)
		}
	}
}

func TestReusePythonAICacheWithoutCredentials(t *testing.T) {
	isolatedAI(t)
	s, f, a := aiParityFixture(t, "unicode")
	expected := asMap(asSlice(asMap(aiParityGolden(t)["unicode"])["jobs"])[0])
	key := asString(expected["cache"])
	path := filepath.Join(CacheDir(), "ai", key[:2], key+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	// This is the on-disk format produced by Python write_cache, under its known cache key.
	entry := `{"reply": {"lines": [{"from": 1, "to": 4, "score": 75}], "summary": "Säker 🦄", "checks": [], "risk": 60}, "usage": {"input": 100, "output": 20}}`
	if err := os.WriteFile(path, []byte(entry), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := ScoreWithAI(s, []*FileDiff{f}, a)
	if err != nil {
		t.Fatalf("Python cache could not be reused without credentials: %v", err)
	}
	if asInt(result["cached"]) != 1 || result["usage"].(*AIUsage).Requests != 0 {
		t.Fatal("cache hit was not reused")
	}
	for _, line := range f.Changed() {
		if line.A == nil || *line.A != 75 {
			t.Fatal("cached scores were not applied")
		}
	}
}

func TestPythonBatchRequestAndResultParity(t *testing.T) {
	isolatedAI(t)
	t.Setenv("ANTHROPIC_API_KEY", "test-only")
	s, f, a := aiParityFixture(t, "split")
	system := systemBlocks(changeContext(s, []*FileDiff{f}), asString(aiPrompts["SYSTEM_PROMPT"]))
	jobs := buildAIJobs([]*FileDiff{f}, map[string]*FileDiff{f.Path: f}, a)
	wanted := asSlice(asMap(aiParityGolden(t)["split"])["jobs"])
	for _, j := range jobs {
		j.Params = requestParams(a, system, j.Prompt, aiPrompts["LINE_SCHEMA"], 16000)
		j.Cache = CacheKey(j.Params)
	}
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/messages/batches":
			posts.Add(1)
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
			requests := asSlice(body["requests"])
			if len(requests) != len(wanted) {
				t.Errorf("got %d batch requests", len(requests))
				w.WriteHeader(400)
				return
			}
			for i, value := range requests {
				request := asMap(value)
				expect := asMap(wanted[i])
				if request["custom_id"] != expect["key"] || CacheKey(asMap(request["params"])) != expect["cache"] {
					t.Errorf("batch request %d differs from Python", i)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "batch-parity"})
		case "/v1/messages/batches/batch-parity":
			_ = json.NewEncoder(w).Encode(map[string]any{"processing_status": "ended", "request_counts": map[string]any{"succeeded": 2, "expired": 1}})
		case "/v1/messages/batches/batch-parity/results":
			// Results may arrive out of request order, with unrelated IDs when collecting an existing batch.
			encoder := json.NewEncoder(w)
			_ = encoder.Encode(map[string]any{"custom_id": "unrelated", "result": map[string]any{"type": "expired"}})
			_ = encoder.Encode(map[string]any{"custom_id": jobs[2].Key, "result": map[string]any{"type": "expired"}})
			for _, index := range []int{1, 0} {
				_ = encoder.Encode(map[string]any{"custom_id": jobs[index].Key, "result": map[string]any{"type": "succeeded", "message": fakeAIReply()}})
			}
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	t.Setenv("ANTHROPIC_BASE_URL", server.URL)
	if err := runAIBatch(jobs, a); err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 1 || jobs[0].Reply == nil || jobs[1].Reply == nil || jobs[2].Error != "batch request expired" {
		t.Fatal("batch responses were not associated with their original requests")
	}
	for _, j := range jobs[:2] {
		if ReadCache(j.Cache) == nil || asInt(j.Spent["input"]) != 100 {
			t.Fatal("successful batch result was not cached with its usage")
		}
	}
	a.AIBatchID = "batch-parity"
	if err := runAIBatch(jobs, a); err != nil {
		t.Fatal(err)
	}
	if posts.Load() != 1 {
		t.Fatal("collecting an existing batch created another batch")
	}
}

func TestReusePythonJevCacheWithoutCredentials(t *testing.T) {
	isolatedAI(t)
	s, f, a := aiParityFixture(t, "unicode")
	history := map[string]any{"commits_in_the_6_months_before": 7, "of_which_bug_fixes": 2, "authors": 3, "latest_commit_subjects": []string{"Fix å🌿", "Review & < >"}}
	jobs := JevRequests(s, f, f, history, a.JevModel, "")
	wanted := asSlice(asMap(aiParityGolden(t)["unicode"])["attention"])
	key := asString(asMap(wanted[0])["cache"])
	path := filepath.Join(CacheDir(), "ai", key[:2], key+".json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	entry := `{"reply": {"L1.attention": {"score": 3}, "L2.attention": {"score": 2.5}, "L3.attention": {"score": 2}}, "usage": {"input": 100}}`
	if err := os.WriteFile(path, []byte(entry), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); w.WriteHeader(401) }))
	defer server.Close()
	previous := jevAPI
	jevAPI = server.URL
	t.Cleanup(func() { jevAPI = previous })
	result := RunJevJobs(jobs, "", a)
	if calls.Load() != 0 || len(result) != 1 || !result[0].Cached {
		t.Fatal("Python Jev cache was not reused")
	}
	applyJev(result[0])
	for i, want := range []int{75, 62, 50} {
		line := f.Changed()[i]
		if line.A == nil || *line.A != want {
			t.Errorf("line %d cached score differs", i)
		}
	}
}

// Golden hashes and maps generated from the Python implementation; no API calls.
const aiParityExpected = `{
  "unicode": {
    "context": "2475c093d3551651096ec840f8253f6aa31756006e710fc56ac206bf03d2390e",
    "jobs": [
      {
        "key": "f0p0",
        "prompt": "f4e9da09ec1203f11ad47f4100acf3385d333e63d7df5085c92527c2a1c4b39c",
        "count": 4,
        "cache": "b5dad8f01fd3273f5622fb6e8c8aff52ae3f5a9c7c52c6def9c2e51aa83f2ec3"
      }
    ],
    "attention": [
      {
        "count": 3,
        "cache": "7982229c749904f624c80f1706c4fa6a6035f665083fb543cbdf2563265f467d"
      }
    ],
    "attention_halves": [
      "e6633cabfd13f371bb8924d5c419052299394089f39d094c99b5fc747aa086b7",
      "e14674fe7a91e24a220503bd6d170e11c9b68369b57c12a56395b514c9528536"
    ],
    "find": [
      {
        "count": 3,
        "cache": "484a8ec91cf8abd3cd92c333313d85b383773b87824f77aeb77b1c7be8748a39"
      }
    ],
    "find_halves": [
      "1be5e927b5aa88df3d61367f0b50c577c35eca1cacc9a73e6e3ef1efcd0661c0",
      "f78324ace16c1a3e72694b075106b0eb9426d05695d991b5a09d6de173c9b767"
    ]
  },
  "split": {
    "context": "3ceb10d1bfbb7cce709ca15a4c9ba3b455377a2adf591f845121e18cfc51931e",
    "jobs": [
      {
        "key": "f0p0",
        "prompt": "ad4ce398e3b261c56408fdd855c5a20d417884bc6ccd0b28ba64f81848d62a49",
        "count": 300,
        "cache": "a7cfa85db936163aadc6d58c6a35521f4e17093163c1c3cce6f5c3df7340b44c"
      },
      {
        "key": "f0p1",
        "prompt": "921dd47543ff8a665948477e935420c23df2b2f3bbf58cf7d3593d7bd79e2638",
        "count": 300,
        "cache": "cfb1f25f3a1e4dea27cfad5bb5bc70527b1b2b0ef82a4835ff74132682db79e5"
      },
      {
        "key": "f0p2",
        "prompt": "6fc0dd898c3658865162b3159423f74ff703efa3a62276a2eb3a0d785e0f056c",
        "count": 51,
        "cache": "826f96dabd8d496112b4925a6afc0bcfc95000413ffb1cd788fa9c6e4dd8c016"
      }
    ],
    "attention": [
      {
        "count": 40,
        "cache": "3f15d30b9ce31d786424d1b5ad3375babcc61fb9360cd5616a8e4420c0ca407d"
      },
      {
        "count": 40,
        "cache": "976221f706bded7b70f4b3d5bbc37bf55219c8d922f3e26b5610c1b073d1686b"
      },
      {
        "count": 40,
        "cache": "536550390b6eccbd2a2dce0ebfb848b6b6493fff576dcac828cd588065dee36d"
      },
      {
        "count": 40,
        "cache": "8ed2bffe70c46dc67455ac0a461be3402f8eb6714f2601000606ba51d5cd4aeb"
      },
      {
        "count": 40,
        "cache": "47da8c2c96b45a040bb288a329328da811b6cc282b91ef1b44fb2c6bf7254c86"
      },
      {
        "count": 40,
        "cache": "cab3a3872e6f8caeee08f6cdfebd6468b7aeb0c57aa3376aca6bff4d84bfe645"
      },
      {
        "count": 40,
        "cache": "63d4b4a45cac2c1be06d398012a4934a90b90887fc89e80a960dec4ab6e4a9df"
      },
      {
        "count": 40,
        "cache": "89ca944260336b17a3756c042bb4e3906838a5834abdab4b40152337ddcbb8b1"
      },
      {
        "count": 40,
        "cache": "4ea2ceccfd1038fcead56cd2b1eed2a890a74f68e54b6afe69847cd5be0809fe"
      },
      {
        "count": 40,
        "cache": "9ac5cd7176cde4cd77dc9f9fe69e29e9b5dc17dcdf92879a7a1d2ed3c6b8083c"
      },
      {
        "count": 40,
        "cache": "f8202e43f669b5f2b125d3fbfa09ed79ee89d76192580517634bab91bd2bb0cb"
      },
      {
        "count": 40,
        "cache": "c77b4f8ce5ae04e15a13a19f0ab3989863471dc146bdf5722f5b0ff75f745edc"
      },
      {
        "count": 40,
        "cache": "c1e0f5051564adf10750ae97ead84bf522cbfce3e7f5120b23ce527bc95f6c4a"
      },
      {
        "count": 40,
        "cache": "ea40d2ebb3027e71eb7dd48ea0f4f5b47acc8981606a17ac1ab96de18ead31ff"
      },
      {
        "count": 40,
        "cache": "975208f176a1009194775e829c811a68f02257a2968e747b60f0f53e03ef7b96"
      },
      {
        "count": 30,
        "cache": "259b6c4dd34a83665e0f22455678b2b1cd359acfb016512ae859e2ae201f6ac4"
      }
    ],
    "attention_halves": [
      "41a0fe916e0cd8de355285a1c6556be1d9a4a415176992aebf43b3598fffe61b",
      "0e570d72f96f3ca5c1d8f338fcb6506f623809d57ee8a4ff073e450bd919e187"
    ],
    "find": [
      {
        "count": 40,
        "cache": "c180236d1ecec013b6d09d40cf74504456fcd96ba02a0278ed649e4d907dca6d"
      },
      {
        "count": 40,
        "cache": "451a6740fc2afeea2649dd3c9fd4a8088ae4a957c3cf1d8c571df6ef88afd0c5"
      },
      {
        "count": 40,
        "cache": "09ccfcd6201e546b9b77056949c77b850d0b826f565c85575251abe70aabffb9"
      },
      {
        "count": 40,
        "cache": "d5e9a6792daf519a1bada7ed34812ac922e26c726d46a4a8c9454248a95d3f6d"
      },
      {
        "count": 40,
        "cache": "d464a4d87797aa267b3a28e24cea4534336f214e9bb65ead0820ccd4d3fd8ec2"
      },
      {
        "count": 40,
        "cache": "d73a73da6f79f2488339c8c757f522a4f6097493b96e515ed4a2df8055bdfece"
      },
      {
        "count": 40,
        "cache": "65ff7267b24a2ad3d1e654c663e3e47b4d4648b834cce5b86ff2c361a2b98fbd"
      },
      {
        "count": 40,
        "cache": "9a8867ec7d91e3d41f925767c6588d3ff4bdb2b00f3789d11cdfc304b378a0f8"
      },
      {
        "count": 40,
        "cache": "50e703904a660100194b26fd7f9e99100164cbc3255e30ca44fd8f390ebca8f4"
      },
      {
        "count": 40,
        "cache": "92c5a106d7e868048ad349ba1a10aa8fb5222b8af704c99b8b4053b001cb9419"
      },
      {
        "count": 40,
        "cache": "436c0827142682d5fec7d7f66e63535e3b486e2fcde709aab8d2a7329ebf6353"
      },
      {
        "count": 40,
        "cache": "625a4f44d0fc4f7ec265a53afaa55ebbdb1a44d6fa0fca11e06c1d00d0376ff5"
      },
      {
        "count": 40,
        "cache": "aebb724b213d096addb639dd587f55d46214d581192a2d6fb4273aeecfdf09d8"
      },
      {
        "count": 40,
        "cache": "31f590e722b2f63cd240562390b3582c88728deac5914f518d760df1a30fcd7d"
      },
      {
        "count": 40,
        "cache": "79f929016d554752c4d7f37895bf3edacbd0ea3ceb7664d6e4f1d41a369537c4"
      },
      {
        "count": 30,
        "cache": "ee5580881dab364c755ef4a07c5ed97ef183dba807833f854bf97eca06632230"
      }
    ],
    "find_halves": [
      "89785da9245d9d0576761c38b7bfec6bd98097421081e968441f227ce88b9108",
      "34fa107de3d6a37f0f5217069edca30d1d61c86997e0c13ba4d6596a8d8852b9"
    ]
  },
  "chars": {
    "context": "ea69b4cc24cb7a5fe4adfd05cf3e79e5b466e10abf5f3185c5126c493f056ed4",
    "jobs": [
      {
        "key": "f0p0",
        "prompt": "076ac9f6463acdfb4b0fa9f12f1d4853bdb4c488278893637ba286c9d7ba494b",
        "count": 80,
        "cache": "494129eb5d0f52a26c8c3f5bc8e8ed36412b87ccfea590254b85660849c327c8"
      },
      {
        "key": "f0p1",
        "prompt": "0175e37e0d5e875b5319651397b522a85c8ed18da922a703635c35bf395ab535",
        "count": 80,
        "cache": "e791c026766fdd6f022d8b62c5d84c5eb8fefd6f6fcb924e3c6453ad2330dca5"
      },
      {
        "key": "f0p2",
        "prompt": "37145239918f499ba3217689f76401fcb2a24368302f74b592f5628c3ed718aa",
        "count": 80,
        "cache": "6c2bd8d45445bef76267a39ee20737aebf90be230221633275997de924119896"
      },
      {
        "key": "f0p3",
        "prompt": "3c79468840202dbdb907a8862755b0dd9fdadb850566ab0305d5765119fcf4e2",
        "count": 40,
        "cache": "8969c80e4d2e5385690b351a9eaa449852101fcde060f77a4398cec5c29e0431"
      }
    ],
    "attention": [
      {
        "count": 40,
        "cache": "f750badd6f1374f8f9b26d22db11b00bb0fa1bb0a16a238c56a01d0bc6c297e4"
      },
      {
        "count": 40,
        "cache": "c8a252e3d5dd3ea2fd00f80447b3c53da9657c98e57c4eddfe303cdbe392ff3b"
      },
      {
        "count": 40,
        "cache": "aba8952df91e3a86ce39abaa3773e8cd35d64770cab21eb705dcdd704de72ce4"
      },
      {
        "count": 40,
        "cache": "29071919c5b453e5a5e9539b3eab98376f15edcdb512b3e2bef8c37c0b3fa67d"
      },
      {
        "count": 40,
        "cache": "21f19bb3a5811b5eeec06e04043f81c99fb9d953a783de8e77b3459d9663f3b6"
      },
      {
        "count": 40,
        "cache": "c325208f6ac63b7812b47b9f1887e01085def53b16e934a857973b62f90296e9"
      },
      {
        "count": 40,
        "cache": "d4b5f5d1d5bdf3280f4c3bf05241ae81d31eb323da15103427b2153549e86f01"
      }
    ],
    "attention_halves": [
      "4b452fa49180b9a9a1ead7df7d901739ead5db24f2417cc6e8f79c72d7542f16",
      "d20c1dc3451c7b4b8c797b017d922955d91bcf20e0f41c9ccc007fcc67db6995"
    ],
    "find": [
      {
        "count": 40,
        "cache": "e4e9b27264f0f06323ae47f7f66f0998743e9c3c7df469bf5c481000a3a43b60"
      },
      {
        "count": 40,
        "cache": "5067210615905bd1a6abd61bebba4de63d8d7a0b6369b24a91d13fa779440cbf"
      },
      {
        "count": 40,
        "cache": "bd6efad5dcb9a7d5f393f51cde79b09fbef4608a007d8abf62d76482a4d7a351"
      },
      {
        "count": 40,
        "cache": "7bcd9a4461e5defd3f8c0da3f097fc61404d784af7d9bbd9626ccb39bace2a4a"
      },
      {
        "count": 40,
        "cache": "1cea2dbe0132cc00d2e02265f15f758b5a5166328a25a72ab96b25243cf66695"
      },
      {
        "count": 40,
        "cache": "c86406b6e3dc323851a2ca716a5eae3c99b7fbd44c4e4a5c4c99eaa9ff86d559"
      },
      {
        "count": 40,
        "cache": "543e10406903c8bf4b27f5da7aecc9efed5fe4f05adcbbffd66ecb48b9215674"
      }
    ],
    "find_halves": [
      "30104ab947a4e925174d032ae4a3866c167802735b3ae44e680acad0125dad8f",
      "051b21de00278bbd9c8b0a549836a3f3774b8d2a00725862d39145fb5880a433"
    ]
  },
  "canonical": [
    {
      "input": {
        "plain": "å🌿 <>&",
        "actual": "  ",
        "literal": "\\u2028 and \\u2029",
        "nested": [
          true,
          false,
          null,
          {
            "value": "é\"\\\n"
          }
        ]
      },
      "json": "{\"actual\": \"  \", \"literal\": \"\\\\u2028 and \\\\u2029\", \"nested\": [true, false, null, {\"value\": \"é\\\"\\\\\\n\"}], \"plain\": \"å🌿 <>&\"}",
      "cache": "3bcf77a01a502613a388b2279d29774eeb8f01c45c7895e4349819bbb9f47c76"
    },
    {
      "input": {
        "model": "claude-opus-5-5",
        "max_tokens": 16000,
        "schema": {
          "required": [
            "a",
            "b"
          ],
          "minimum": 0,
          "maximum": 100
        }
      },
      "json": "{\"max_tokens\": 16000, \"model\": \"claude-opus-5-5\", \"schema\": {\"maximum\": 100, \"minimum\": 0, \"required\": [\"a\", \"b\"]}}",
      "cache": "2ec175077bb13a569c43c828c3f855c1b400a0ab68c4e2fffde477582eee2c78"
    }
  ],
  "params": [
    {
      "model": "claude-opus-5-5",
      "thinking": "off",
      "effort": "low",
      "cache": "9a74b14fbfd1d5068e5f6da92ae773d02f914e11ea1d6d899fb65f976dbd9cea"
    },
    {
      "model": "claude-opus-5-5",
      "thinking": "off",
      "effort": "xhigh",
      "cache": "00c8ab6fb3d21d17146932782e083bb6256d5298f93f3d5e6f3834cdb592569c"
    },
    {
      "model": "claude-opus-5-5",
      "thinking": "off",
      "effort": "max",
      "cache": "d7bf243137841504ea48ee3de2e784fc9c607def3a086a4ce627ce502ccbb83b"
    },
    {
      "model": "claude-opus-5-5",
      "thinking": "on",
      "effort": "low",
      "cache": "9a74b14fbfd1d5068e5f6da92ae773d02f914e11ea1d6d899fb65f976dbd9cea"
    },
    {
      "model": "claude-opus-5-5",
      "thinking": "on",
      "effort": "xhigh",
      "cache": "00c8ab6fb3d21d17146932782e083bb6256d5298f93f3d5e6f3834cdb592569c"
    },
    {
      "model": "claude-opus-5-5",
      "thinking": "on",
      "effort": "max",
      "cache": "d7bf243137841504ea48ee3de2e784fc9c607def3a086a4ce627ce502ccbb83b"
    },
    {
      "model": "claude-sonnet-5-5",
      "thinking": "off",
      "effort": "low",
      "cache": "5c0a6d1079c15353da1b858737d35b448b0da8e2f92a07809098d896cb746d9b"
    },
    {
      "model": "claude-sonnet-5-5",
      "thinking": "off",
      "effort": "xhigh",
      "cache": "374604d801f9f0e6929746491757afd1e395c5bacba60d46e46d4864d98c706f"
    },
    {
      "model": "claude-sonnet-5-5",
      "thinking": "off",
      "effort": "max",
      "cache": "39021500822b91e1d2086a4bcdc297113777994db6557ac0a6d587b7a011eb42"
    },
    {
      "model": "claude-sonnet-5-5",
      "thinking": "on",
      "effort": "low",
      "cache": "f0a175f3f391c7fc8a69536c6ef9608e8a972961409dc0fa1063ca813a0a871a"
    },
    {
      "model": "claude-sonnet-5-5",
      "thinking": "on",
      "effort": "xhigh",
      "cache": "374604d801f9f0e6929746491757afd1e395c5bacba60d46e46d4864d98c706f"
    },
    {
      "model": "claude-sonnet-5-5",
      "thinking": "on",
      "effort": "max",
      "cache": "39021500822b91e1d2086a4bcdc297113777994db6557ac0a6d587b7a011eb42"
    },
    {
      "model": "claude-haiku-5",
      "thinking": "off",
      "effort": "low",
      "cache": "f89efb3b9b238f9e2965dd4946a9f4bda511cd7bae073f86e6610a58e4a0ccee"
    },
    {
      "model": "claude-haiku-5",
      "thinking": "off",
      "effort": "xhigh",
      "cache": "cbe5f676f750030bd20e8fc1383b4bae4db5d4c2efe4865715f5904fc0335a36"
    },
    {
      "model": "claude-haiku-5",
      "thinking": "off",
      "effort": "max",
      "cache": "b1546b51e149c4d30ec0db3d9235bb10957c0233c38b2756472a18756981ccd4"
    },
    {
      "model": "claude-haiku-5",
      "thinking": "on",
      "effort": "low",
      "cache": "c20b3393f4adf101793e4a607807d321bd481f25aea77e44af18dc59184b75ac"
    },
    {
      "model": "claude-haiku-5",
      "thinking": "on",
      "effort": "xhigh",
      "cache": "cbe5f676f750030bd20e8fc1383b4bae4db5d4c2efe4865715f5904fc0335a36"
    },
    {
      "model": "claude-haiku-5",
      "thinking": "on",
      "effort": "max",
      "cache": "b1546b51e149c4d30ec0db3d9235bb10957c0233c38b2756472a18756981ccd4"
    },
    {
      "model": "custom",
      "thinking": "off",
      "effort": "low",
      "cache": "0c96b8caac947328ad4c1bea45c0e423f45b494b80c7f7988d137c99eb20237d"
    },
    {
      "model": "custom",
      "thinking": "off",
      "effort": "xhigh",
      "cache": "5a01d353406816a5467d629390a7c6fea5b8278ce7e5a4e02dd6e8ec0de55de7"
    },
    {
      "model": "custom",
      "thinking": "off",
      "effort": "max",
      "cache": "fa950b4febe083e9b479c1945a1ed17b3f849d70cecb2ddc0a810d2ad83beb19"
    },
    {
      "model": "custom",
      "thinking": "on",
      "effort": "low",
      "cache": "0c96b8caac947328ad4c1bea45c0e423f45b494b80c7f7988d137c99eb20237d"
    },
    {
      "model": "custom",
      "thinking": "on",
      "effort": "xhigh",
      "cache": "5a01d353406816a5467d629390a7c6fea5b8278ce7e5a4e02dd6e8ec0de55de7"
    },
    {
      "model": "custom",
      "thinking": "on",
      "effort": "max",
      "cache": "fa950b4febe083e9b479c1945a1ed17b3f849d70cecb2ddc0a810d2ad83beb19"
    }
  ]
}`
