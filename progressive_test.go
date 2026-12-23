package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestProgressivePageDeliversAttributionAndSavesCompleteReport(t *testing.T) {
	root := sourceFixture(t)
	path := "app/src/main/kotlin/a/Repo.kt"
	sourceWrite(t, root, path, "package a\n\nclass Repo {\n    fun load(id: String): Item? {\n        if (id.isEmpty()) return null\n        log(id)\n        return cache[id]\n    }\n}\n")
	sourceGit(t, root, "commit", "-qam", "Log loads")
	dir := t.TempDir()
	t.Setenv("REVIEW_LENS_CACHE", filepath.Join(dir, "cache"))
	a := sourceArgs(root)
	a.Sources = []string{"main...feature"}
	a.Output = filepath.Join(dir, "report.html")
	a.JSON = filepath.Join(dir, "report.json")
	a.Timings = filepath.Join(dir, "timings.json")
	type delivered struct {
		status int
		body   []byte
		err    error
	}
	updateDone := make(chan delivered, 1)
	var initial map[string]any
	var meta progressiveMeta
	var preview progressiveFiles
	open := func(url string) error {
		for _, endpoint := range []string{"api/meta", "api/files", "api/page"} {
			unauthorized, err := http.Get(url + endpoint)
			if err != nil {
				return err
			}
			unauthorized.Body.Close()
			if unauthorized.StatusCode != http.StatusNotFound {
				t.Fatal("update endpoint accepted a request without its page token")
			}
		}
		response, err := http.Get(url)
		if err != nil {
			return err
		}
		shell, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			return err
		}
		if !strings.Contains(string(shell), `class="top"`) || !strings.Contains(string(shell), `id="overview"`) || !strings.Contains(string(shell), `id="tree"`) {
			t.Fatal("first page does not contain the report layout")
		}
		match := regexp.MustCompile(`X-Lens-Token":"([a-f0-9]+)"`).FindSubmatch(shell)
		if len(match) != 2 {
			t.Fatal("first page has no update token")
		}
		token := string(match[1])
		go func() {
			for _, step := range []struct {
				path string
				into any
			}{{"api/meta", &meta}, {"api/files", &preview}} {
				request, err := http.NewRequest(http.MethodGet, url+step.path, nil)
				if err != nil {
					updateDone <- delivered{err: err}
					return
				}
				request.Header.Set("X-Lens-Token", token)
				response, err := http.DefaultClient.Do(request)
				if err != nil {
					updateDone <- delivered{err: err}
					return
				}
				err = json.NewDecoder(response.Body).Decode(step.into)
				response.Body.Close()
				if err != nil {
					updateDone <- delivered{err: err}
					return
				}
			}
			request, err := http.NewRequest(http.MethodGet, url+"api/page", nil)
			if err != nil {
				updateDone <- delivered{err: err}
				return
			}
			request.Header.Set("X-Lens-Token", token)
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				updateDone <- delivered{err: err}
				return
			}
			page, err := io.ReadAll(response.Body)
			response.Body.Close()
			if err != nil {
				updateDone <- delivered{err: err}
				return
			}
			block := regexp.MustCompile(`(?s)<script id="data" type="application/json">(.*?)</script>`).FindSubmatch(page)
			if len(block) != 2 {
				updateDone <- delivered{err: errors.New("diff page has no data")}
				return
			}
			if err := json.Unmarshal(block[1], &initial); err != nil {
				updateDone <- delivered{err: err}
				return
			}
			request, err = http.NewRequest(http.MethodGet, url+"api/attribution", nil)
			if err != nil {
				updateDone <- delivered{err: err}
				return
			}
			request.Header.Set("X-Lens-Token", token)
			response, err = http.DefaultClient.Do(request)
			if err != nil {
				updateDone <- delivered{err: err}
				return
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			updateDone <- delivered{status: response.StatusCode, body: body, err: err}
		}()
		return nil
	}
	if err := runProgressive(a, open); err != nil {
		t.Fatal(err)
	}
	result := <-updateDone
	if result.err != nil || result.status != http.StatusOK {
		t.Fatalf("update delivery: status %d, error %v", result.status, result.err)
	}
	if len(asSlice(initial["files"])) == 0 {
		t.Fatal("first page has no diff")
	}
	if meta.Title == "" || preview.Count != len(asSlice(initial["files"])) || len(preview.Files) != preview.Count {
		t.Fatal("source or file preview is incomplete")
	}
	var update attributionUpdate
	if err := json.Unmarshal(result.body, &update); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(a.JSON)
	if err != nil {
		t.Fatal(err)
	}
	var final map[string]any
	if err := json.Unmarshal(raw, &final); err != nil {
		t.Fatal(err)
	}
	if asMap(final["meta"])["progressive"] != nil || len(update.Files) != len(asSlice(final["files"])) {
		t.Fatal("saved report retained the live update or lost files")
	}
	for i, row := range update.Files {
		file := asMap(asSlice(final["files"])[i])
		commits := asSlice(file["commits"])
		if len(row.Commits) != len(commits) {
			t.Fatalf("file %d commit update differs from saved report", i)
		}
		for _, line := range row.Lines {
			hunk := asSlice(asSlice(file["hunks"])[line[0]])
			encoded := asSlice(asSlice(hunk[5])[line[1]])
			if line[2] >= 0 && (len(encoded) < 8 || asInt(encoded[7]) != line[2]) {
				t.Fatalf("file %d line attribution differs from saved report", i)
			}
		}
	}
	if _, err := os.Stat(a.Output); err != nil {
		t.Fatal("saved HTML missing:", err)
	}
	timings, err := os.ReadFile(a.Timings)
	if err != nil || !strings.Contains(string(timings), `"initial_load"`) || !strings.Contains(string(timings), `"attribution"`) {
		t.Fatal("stage timings missing")
	}
	full, err := Build([]string{"main...feature", "--repo", root, "--no-gh", "--no-open", "--top", "0", "-o", filepath.Join(dir, "control.html"), "--json", filepath.Join(dir, "control.json")})
	if err != nil || full == nil {
		t.Fatalf("control build failed: %v", err)
	}
	control, err := os.ReadFile(filepath.Join(dir, "control.json"))
	if err != nil {
		t.Fatal(err)
	}
	var expected map[string]any
	if err := json.Unmarshal(control, &expected); err != nil {
		t.Fatal(err)
	}
	delete(asMap(final["meta"]), "generated")
	delete(asMap(expected["meta"]), "generated")
	if !reflect.DeepEqual(final, expected) {
		t.Fatal("progressive saved report differs from the complete build")
	}
}

func TestProgressiveBrowserFailureStillSavesReport(t *testing.T) {
	root := sourceFixture(t)
	a := sourceArgs(root)
	a.Sources = []string{"main...feature"}
	a.Output = filepath.Join(t.TempDir(), "report.html")
	want := errors.New("browser unavailable")
	if err := runProgressive(a, func(string) error { return want }); !errors.Is(err, want) {
		t.Fatalf("browser error = %v", err)
	}
	if _, err := os.Stat(a.Output); err != nil {
		t.Fatal("browser failure lost the saved report:", err)
	}
}

func TestStagesAnswerAtEveryAddressOfThePage(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	a, err := ParseArgs([]string{"--port", "0", "--serve-origin", "https://review.example.test"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := newStagedServer(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "patch"}, a)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.stages.SetMeta(progressiveMeta{Title: "A change"})
	port := strconv.Itoa(s.Hub.Port)
	for _, host := range []string{"127.0.0.1:" + port, "localhost:" + port, "review.example.test"} {
		headers := map[string]string{"Host": host, "X-Lens-Token": s.Hub.PageToken}
		if w := serverRequest(t, s, "GET", "/", "", headers); w.Code != 200 || !strings.Contains(w.Body.String(), `class="loading"`) {
			t.Fatalf("%s shows no loading page: %d", host, w.Code)
		}
		if w := serverRequest(t, s, "GET", "/api/meta", "", headers); w.Code != 200 || !strings.Contains(w.Body.String(), "A change") {
			t.Fatalf("%s: %d %s", host, w.Code, w.Body)
		}
	}
	for _, headers := range []map[string]string{{"Host": "elsewhere.example.test"}, {"Origin": "https://elsewhere.example.test"}, {"X-Lens-Token": "wrong"}} {
		if headers["X-Lens-Token"] == "" {
			headers["X-Lens-Token"] = s.Hub.PageToken
		}
		if w := serverRequest(t, s, "GET", "/api/meta", "", headers); w.Code < 400 {
			t.Fatalf("%v got %d", headers, w.Code)
		}
	}
}
