package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// Exercise the entire build pipeline and its public report format. The browser
// consumes these positional rows, content IDs, commits, and settings directly.
func contractReport(t *testing.T, repo string, options ...string) map[string]any {
	t.Helper()
	folder := t.TempDir()
	output, exported := filepath.Join(folder, "review.html"), filepath.Join(folder, "review.json")
	argv := append([]string{"--repo", repo, "--no-gh", "--no-open", "--top", "0", "-o", output, "--json", exported}, options...)
	built, err := BuildWithOutput(argv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if built == nil || built.Page != output {
		t.Fatal("the build did not return its standalone report")
	}
	raw, err := os.ReadFile(exported)
	if err != nil {
		t.Fatal(err)
	}
	var data map[string]any
	if err = json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	page, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(page), "<!doctype html>") {
		t.Fatal("the HTML report has no doctype")
	}
	if regexp.MustCompile(`__(CSS|JS|TITLE|DATA|CONTENTS)__`).Match(page) {
		t.Fatal("the report still contains template placeholders")
	}
	payload := regexp.MustCompile(`(?s)<script id="data" type="application/json">(.*?)</script>`).FindSubmatch(page)
	if len(payload) != 2 {
		t.Fatal("the standalone report has no embedded review data")
	}
	var embedded map[string]any
	if err = json.Unmarshal(payload[1], &embedded); err != nil {
		t.Fatal(err)
	}
	mergeEmbeddedContents(t, page, embedded)
	if !reflect.DeepEqual(data, embedded) {
		t.Fatal("HTML and JSON exports describe different reviews")
	}
	meta := asMap(data["meta"])
	if meta["host"] != nil {
		t.Fatal("a standalone report contains live-server credentials")
	}
	if _, err = time.Parse(time.RFC3339, asString(meta["generated"])); err != nil {
		t.Fatal("invalid generation timestamp")
	}
	files, commits, reasons := asSlice(data["files"]), asSlice(data["commits"]), asSlice(data["reasons"])
	paths := make([]string, len(files))
	if len(files) == 0 || len(reasons) == 0 {
		t.Fatal("the report omitted its files or reason dictionary")
	}
	for i, value := range files {
		file := asMap(value)
		paths[i] = asString(file["path"])
		if paths[i] == "" || len(asString(file["hash"])) != 12 || len(asSlice(asMap(data["types"])[asString(file["ext"])])) != 2 {
			t.Fatalf("file %d lost its identity or type metadata", i)
		}
		adds, dels := 0, 0
		for _, value := range asSlice(file["hunks"]) {
			hunk := asSlice(value)
			if len(hunk) != 6 {
				t.Fatalf("file %s has an invalid hunk layout", paths[i])
			}
			for _, value := range asSlice(hunk[5]) {
				row := asSlice(value)
				if len(row) < 4 {
					t.Fatalf("file %s has an invalid row layout", paths[i])
				}
				kind := asInt(row[0])
				switch kind {
				case 0:
				case 1:
					adds++
				case 2:
					dels++
				default:
					t.Fatalf("invalid line kind %d", kind)
				}
				if (kind != 1 && asInt(row[1]) <= 0) || (kind != 2 && asInt(row[2]) <= 0) {
					t.Fatal("a row lost its source line number")
				}
				if kind != 0 && (len(row) < 5 || row[4] == nil || asInt(row[4]) < 0 || asInt(row[4]) > 100) {
					t.Fatal("a changed row lost its heuristic score")
				}
				if len(row) > 6 {
					for _, reason := range asSlice(row[6]) {
						if asInt(reason) < 0 || asInt(reason) >= len(reasons) {
							t.Fatal("line refers to an unknown reason")
						}
					}
				}
				if len(row) > 7 && row[7] != nil && (asInt(row[7]) < 0 || asInt(row[7]) >= len(commits)) {
					t.Fatal("line refers to an unknown commit")
				}
			}
		}
		if asInt(file["add"]) != adds || asInt(file["del"]) != dels {
			t.Fatalf("file %s line counts disagree with its rows", paths[i])
		}
	}
	if !sort.StringsAreSorted(paths) {
		t.Fatal("report file IDs no longer follow path order")
	}
	return data
}

func TestReportBuildContractAndOptions(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("TYPESAFE_API_KEY", "")
	repo := sourceFixture(t)
	sourceWrite(t, repo, "web/package-lock.json", "{\"lockfileVersion\": 3}\n")
	sourceGit(t, repo, "add", "web/package-lock.json")
	sourceGit(t, repo, "commit", "-qm", "Update dependency snapshot")
	tests := []struct {
		name    string
		options []string
		count   int
	}{
		{"branch range", []string{"main...feature"}, 6},
		{"zero context", []string{"main..feature", "--context", "0"}, 6},
		{"combined file filters", []string{"main...feature", "--ext", "kt,ts", "--no-tests", "--exclude", "Renamed*"}, 1},
		{"generated files and renames", []string{"main...feature", "--no-generated", "--no-renames", "--ignore-whitespace"}, 6},
		{"view defaults without embedded files", []string{"main...feature", "--embed-limit", "0", "--view", "split", "--group-by", "kind", "--sort", "path", "--theme", "dark", "--threshold", "50"}, 6},
		{"single commit", []string{"feature~1"}, 4},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			data := contractReport(t, repo, test.options...)
			files := asSlice(data["files"])
			if len(files) != test.count {
				t.Fatalf("got %d files, want %d", len(files), test.count)
			}
			switch test.name {
			case "zero context":
				for _, value := range files {
					for _, hunk := range asSlice(asMap(value)["hunks"]) {
						for _, row := range asSlice(asSlice(hunk)[5]) {
							if asInt(asSlice(row)[0]) == 0 {
								t.Fatal("--context 0 included unchanged lines")
							}
						}
					}
				}
			case "combined file filters":
				file := asMap(files[0])
				if file["path"] != "app/src/main/kotlin/a/Repo.kt" || file["kind"] != "source" || file["mod"] != ":app" || file["pkg"] != "a" {
					t.Fatal("filtering or source classification changed")
				}
			case "generated files and renames":
				statuses := map[string]string{}
				for _, value := range files {
					f := asMap(value)
					statuses[asString(f["path"])] = asString(f["st"])
					if f["kind"] == "gen" {
						t.Fatal("--no-generated retained a lockfile")
					}
				}
				if statuses["app/src/main/kotlin/a/Old.kt"] != "D" || statuses["app/src/main/kotlin/a/Renamed.kt"] != "A" {
					t.Fatal("--no-renames did not split the rename")
				}
			case "view defaults without embedded files":
				if len(asMap(data["contents"])) != 0 {
					t.Fatal("--embed-limit 0 embedded file contents")
				}
				wanted := map[string]any{"view": "split", "group": "kind", "sort": "path", "theme": "dark", "threshold": float64(50)}
				if !reflect.DeepEqual(asMap(asMap(data["meta"])["ui"]), wanted) {
					t.Fatal("explicit view defaults were not saved")
				}
			}
		})
	}
	patch := filepath.Join(t.TempDir(), "series.patch")
	if err := os.WriteFile(patch, []byte(sourceGit(t, repo, "format-patch", "-M", "--stdout", "main..feature")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("patch series", func(t *testing.T) {
		data := contractReport(t, repo, patch)
		if len(asSlice(data["files"])) != 6 || len(asSlice(data["commits"])) != 3 || asMap(data["meta"])["mode"] != "patch" {
			t.Fatal("patch series lost its files or commit history")
		}
	})
}

func TestReportBuildContractForLocalChanges(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("TYPESAFE_API_KEY", "")
	repo := sourceFixture(t)
	sourceWrite(t, repo, "app/build.gradle.kts", "plugins { kotlin(\"jvm\") }\nversion = \"2\"\n")
	sourceGit(t, repo, "add", "app/build.gradle.kts")
	sourceWrite(t, repo, "notes/review.txt", "Check the new behavior\n")
	for _, mode := range []struct {
		flag, label string
		count       int
	}{{"--staged", "index", 1}, {"--worktree", "worktree", 2}} {
		t.Run(mode.flag, func(t *testing.T) {
			data := contractReport(t, repo, mode.flag)
			if asMap(data["meta"])["mode"] != mode.label || len(asSlice(data["files"])) != mode.count {
				t.Fatal("local review selected the wrong changes")
			}
		})
	}
}
