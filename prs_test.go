package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func sourceGHFixture(t *testing.T, root string) string {
	t.Helper()
	bin := t.TempDir()
	pr := map[string]any{"number": 1, "title": "Load safely", "body": "Why it matters", "url": "https://github.com/acme/mobile-app/pull/1", "baseRefName": "main", "headRefName": "feature", "baseRefOid": sourceGit(t, root, "rev-parse", "main"), "headRefOid": sourceGit(t, root, "rev-parse", "feature")}
	raw, _ := json.Marshal(pr)
	sourceWrite(t, bin, "pr.json", string(raw))
	sourceWrite(t, bin, "series.patch", sourceGit(t, root, "format-patch", "-M", "--stdout", "main..feature")+"\n")
	sourceWrite(t, bin, "shown.patch", sourceGit(t, root, "diff", "-M", "main...feature")+"\n")
	script := "#!/bin/sh\ncase \"$1 $2\" in\n 'pr view') cat \"$SOURCE_GH_FIXTURE/pr.json\" ;;\n 'pr diff') case \"$*\" in *--patch*) cat \"$SOURCE_GH_FIXTURE/series.patch\" ;; *) cat \"$SOURCE_GH_FIXTURE/shown.patch\" ;; esac ;;\n *) exit 2 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOURCE_GH_FIXTURE", bin)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return bin
}
func TestRemotePRUsesCombinedDiffAndCommitTouches(t *testing.T) {
	root := sourceFixture(t)
	sourceGHFixture(t, root)
	s, err := RemotePRSource("acme", "mobile-app", "1")
	if err != nil {
		t.Fatal(err)
	}
	files, err := LoadFiles(s, sourceArgs(root))
	if err != nil {
		t.Fatal(err)
	}
	if s.Repo != nil || s.HeadMode != "patch" || len(s.Commits) != 2 || len(files) != 5 {
		t.Fatalf("remote PR mismatch: %+v files=%d", s, len(files))
	}
	for _, f := range files {
		if f.Path == "app/src/main/kotlin/a/Repo.kt" && !f.Commits[0] {
			t.Fatal("combined PR diff lost file commit attribution")
		}
		if f.Path == "app/src/main/kotlin/a/Renamed.kt" && !f.Commits[1] {
			t.Fatal("PR rename lost file commit attribution")
		}
		if f.Content != nil {
			t.Fatal("remote PR should not claim local contents")
		}
	}
}
func TestPRFetchesMissingCommitsTogether(t *testing.T) {
	remote := sourceFixture(t)
	head := sourceGit(t, remote, "rev-parse", "feature")
	sourceGit(t, remote, "update-ref", "refs/pull/1/head", head)
	// Advance main independently, so fetching the head alone cannot bring in the base tip.
	sourceGit(t, remote, "checkout", "-q", "main")
	sourceGit(t, remote, "commit", "-q", "--allow-empty", "-m", "New base")
	sourceGHFixture(t, remote)

	root := t.TempDir()
	sourceGit(t, root, "init", "-q")
	sourceGit(t, root, "remote", "add", "origin", remote)
	sourceGit(t, root, "config", "remote.origin.uploadpack", "echo fetch >> .git/fetches && git-upload-pack")
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s, err := PRSource(repo, "1", sourceArgs(root), nil)
		if err != nil || s.HeadMode != "commit" || s.Head != head || len(s.Commits) != 2 {
			t.Fatalf("expected the local PR diff, got %v", err)
		}
	}
	fetches, err := os.ReadFile(filepath.Join(root, ".git", "fetches"))
	if err != nil || string(fetches) != "fetch\n" {
		t.Fatalf("expected one fetch for both commits and none on reopen, got %q (%v)", fetches, err)
	}
}

func TestGitPRFallbackWhenGHUnavailable(t *testing.T) {
	root := sourceFixture(t)
	bare := filepath.Join(t.TempDir(), "origin.git")
	sourceGit(t, root, "clone", "-q", "--bare", root, bare)
	sourceGit(t, bare, "update-ref", "refs/pull/1/head", sourceGit(t, root, "rev-parse", "feature"))
	sourceGit(t, root, "remote", "add", "origin", bare)
	sourceGit(t, root, "fetch", "-q", "origin")
	sourceGit(t, root, "remote", "set-head", "origin", "main")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nprintf 'gh auth login required' >&2\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	s, err := PRSource(repo, "1", sourceArgs(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	files, err := LoadFiles(s, sourceArgs(root))
	if err != nil {
		t.Fatal(err)
	}
	if s.HeadMode != "commit" || len(files) != 5 || s.BaseLabel != "origin/main" || asInt(s.PR["number"]) != 1 {
		t.Fatalf("git fallback mismatch: %+v files=%d", s, len(files))
	}
}
func TestPRSectionsDecodeUserAndRepositoryRows(t *testing.T) {
	rows, err := prRows(`[{"number":7,"title":"Fix","author":{"login":"anna"},"updatedAt":"2026-01-02T03:04:05Z","url":"https://github.com/a/b/pull/7","isDraft":true,"repository":{"nameWithOwner":"a/b"}}]`, "")
	if err != nil || len(rows) != 1 {
		t.Fatalf("rows=%v err=%v", rows, err)
	}
	if rows[0].Slug != "a/b" || rows[0].Author != "anna" || !rows[0].Draft {
		t.Fatalf("row: %+v", rows[0])
	}
	rows, err = prRows(`[{"number":8,"title":"Next","author":null}]`, "x/y")
	if err != nil || rows[0].Slug != "x/y" || rows[0].Author != "" {
		t.Fatal("repository rows mismatch")
	}
	if _, err = prRows(`{"unexpected":true}`, ""); err == nil {
		t.Fatal("invalid response should fail")
	}
}
func TestRememberedCheckoutsPreserveMostRecentOrdering(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	a := &Repo{Root: "/a", Home: "/a"}
	a.githubOnce.Do(func() { a.githubSlug = []string{"owner", "a"} })
	b := &Repo{Root: "/b", Home: "/b"}
	b.githubOnce.Do(func() { b.githubSlug = []string{"owner", "b"} })
	Remember(a)
	Remember(b)
	Remember(a)
	got := RememberedCheckouts()
	want := []rememberedCheckout{{"owner/b", "/b"}, {"owner/a", "/a"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	raw, err := os.ReadFile(filepath.Join(CacheDir(), "checkouts.json"))
	if err != nil || !json.Valid(raw) {
		t.Fatalf("invalid shared Python-compatible checkout cache: %v", err)
	}
}
func TestPRAge(t *testing.T) {
	if Age("bad") != "" {
		t.Fatal("invalid age should be empty")
	}
	if got := Age(time.Now().Add(-3 * time.Hour).Format(time.RFC3339)); got != "3h" {
		t.Fatalf("age %q", got)
	}
	if got := Age(time.Now().Add(time.Hour).Format(time.RFC3339)); got != "now" {
		t.Fatalf("future age %q", got)
	}
}
func TestAddSeriesFoldedSubjectAndBodies(t *testing.T) {
	s := &Source{}
	AddSeries(s, "From "+strings.Repeat("a", 40)+" Mon Sep 17 00:00:00 2001\nFrom: A <a@example.invalid>\nDate: Tue, 1 Jan 2030 00:00:00 +0000\nSubject: [PATCH 1/1] A long\n continued subject\n\nBody line\n\n---\n file | 1 +\n\ndiff --git a/file b/file\n--- a/file\n+++ b/file\n@@ -0,0 +1 @@\n+hello\n")
	if len(s.Commits) != 1 || s.Commits[0].Subject != "A long continued subject" || s.Commits[0].Body != "Body line" || len(s.Patches) != 1 || s.Patches[0].Commit == nil || *s.Patches[0].Commit != 0 {
		t.Fatalf("series: %+v", s)
	}
}
func TestAddSeriesMailHeadersAndMissingBody(t *testing.T) {
	series := "From " + strings.Repeat("a", 40) + " Mon Sep 17 00:00:00 2001\nFrom: =?UTF-8?q?=C3=85sa=20Test?= <asa@example.invalid>\nDate: Tue, 1 Jan 2030 00:00:00 +0000\nSubject: [PATCH] =?UTF-8?q?R=C3=A4tta?=\n =?UTF-8?q?=20fr=C3=A5gan?=\n\n---\n q.sql | 1 -\n\ndiff --git a/q.sql b/q.sql\n--- a/q.sql\n+++ b/q.sql\n@@ -1,3 +1,2 @@\n select 1;\n---\n select 2;\n-- \n2.50.0\n"
	for name, text := range map[string]string{"lf": series, "crlf": strings.ReplaceAll(series, "\n", "\r\n")} {
		path := filepath.Join(t.TempDir(), name+".patch")
		if err := os.WriteFile(path, []byte(text), 0644); err != nil {
			t.Fatal(err)
		}
		s, err := PatchSource([]string{path}, &Args{Repo: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		if len(s.Commits) != 1 || s.Commits[0].Subject != "Rätta frågan" || s.Commits[0].Author != "Åsa Test <asa@example.invalid>" || s.Commits[0].Body != "" {
			t.Fatalf("%s: %+v", name, s.Commits)
		}
		files := ParseDiff(s.Patches[0].Text, s.Patches[0].Commit)
		if len(files) != 1 || files[0].Path != "q.sql" || files[0].Count(2) != 1 || files[0].Changed()[0].Text != "--" {
			t.Fatalf("%s: %+v", name, files)
		}
	}
}
func TestPRInAShallowCloneUsesGitHubsPatch(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	remote := sourceFixture(t)
	sourceGit(t, remote, "update-ref", "refs/pull/1/head", "feature")
	sourceGit(t, remote, "checkout", "-q", "main")
	sourceGit(t, remote, "commit", "-q", "--allow-empty", "-m", "New base")
	sourceGHFixture(t, remote)
	clone := filepath.Join(t.TempDir(), "clone")
	sourceGit(t, remote, "clone", "-q", "--depth", "1", "file://"+remote, clone)
	repo, err := NewRepo(clone)
	if err != nil {
		t.Fatal(err)
	}
	s, err := PRSource(repo, "1", sourceArgs(clone), []string{"acme", "mobile-app"})
	if err != nil {
		t.Fatal(err)
	}
	files, err := LoadFiles(s, sourceArgs(clone))
	if err != nil || s.HeadMode != "patch" || len(s.Commits) != 2 || len(files) != 5 {
		t.Fatalf("shallow clone: %+v files=%d %v", s, len(files), err)
	}
	if _, err := repo.MergeBase(repo.Commit("HEAD"), sourceGit(t, remote, "rev-parse", "feature")); err == nil || !strings.Contains(err.Error(), "--unshallow") {
		t.Fatalf("a shallow clone's error should say so: %v", err)
	}
}
func TestGitPRFallbackReadsTheRepositoryAskedFor(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	bare := func(slug string) string {
		path := filepath.Join(t.TempDir(), "github.com", slug+".git")
		sourceGit(t, root, "clone", "-q", "--bare", root, path)
		return path
	}
	sourceGit(t, root, "checkout", "-q", "main")
	fork := bare("someone/app")
	sourceWrite(t, root, "later.txt", "not in the fork yet\n")
	sourceGit(t, root, "add", "later.txt")
	sourceGit(t, root, "commit", "-qm", "Move on")
	sourceGit(t, root, "checkout", "-qb", "change")
	sourceWrite(t, root, "change.txt", "the change\n")
	sourceGit(t, root, "add", "change.txt")
	sourceGit(t, root, "commit", "-qm", "Change it")
	sourceGit(t, root, "checkout", "-q", "main")
	upstream := bare("acme/app")
	sourceGit(t, upstream, "update-ref", "refs/pull/1/head", "change")
	clone := filepath.Join(t.TempDir(), "clone")
	sourceGit(t, root, "clone", "-q", fork, clone)
	sourceGit(t, clone, "remote", "add", "upstream", upstream)
	sourceGit(t, clone, "fetch", "-q", "upstream")
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nprintf 'gh auth login required' >&2\nexit 1\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	repo, err := NewRepo(clone)
	if err != nil {
		t.Fatal(err)
	}
	s, err := PRSource(repo, "1", sourceArgs(clone), []string{"acme", "app"})
	if err != nil {
		t.Fatal(err)
	}
	if s.BaseLabel != "upstream/main" || len(s.Commits) != 1 || asString(s.PR["url"]) != "https://github.com/acme/app/pull/1" || !reflect.DeepEqual(s.Github, []string{"acme", "app"}) {
		t.Fatalf("the fork's branch or address was used: %s %v %v %d commits", s.BaseLabel, s.PR["url"], s.Github, len(s.Commits))
	}
}
func TestGHAnswersWithoutColours(t *testing.T) {
	bin := t.TempDir()
	// What gh does when a colour is forced on it.
	script := "#!/bin/sh\n[ \"$CLICOLOR_FORCE\" = 0 ] && [ -z \"$GH_FORCE_TTY\" ] || printf '\\033[1;37m'\ncase \"$1\" in pr) echo '{\"number\":7}' ;; *) echo '{\"data\":{\"viewer\":{\"login\":\"carol\"}}}' ;; esac\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("CLICOLOR_FORCE", "1")
	t.Setenv("GH_FORCE_TTY", "100%")
	if pr, err := ghPR("", "7", nil); err != nil || asInt(pr["number"]) != 7 {
		t.Fatalf("pull request: %v %v", pr, err)
	}
	if data, err := GitHubGraphQL("", "query { viewer { login } }", nil); err != nil || asString(asMap(data["viewer"])["login"]) != "carol" {
		t.Fatalf("GraphQL: %v %v", data, err)
	}
}

// An agent that lists the pull requests can open the one its user picks: the names are whole there.
func TestPRListOutsideATerminalNamesWhatOpens(t *testing.T) {
	bin := t.TempDir()
	row := func(slug, number, title string) string {
		return `{"number":` + number + `,"title":"` + title + `","author":{"login":"alice"},"updatedAt":"2026-01-02T03:04:05Z","url":"https://github.com/` + slug + `/pull/` + number + `","isDraft":false,"repository":{"nameWithOwner":"` + slug + `"}}`
	}
	long := "Keep the reader's place when the list is sorted again and the rows above it change their height while it loads"
	script := "#!/bin/sh\ncase \"$*\" in\n *--review-requested=@me*) cat <<'EOF'\n[" + row("acme/mobile-app", "717", long) + "]\nEOF\n ;;\n *--author=@me*) echo '[" + row("acme/server", "12", "Retry once") + "]' ;;\n *) exit 2 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	path := filepath.Join(t.TempDir(), "out.txt")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = out
	picked, err := PickPR(nil)
	os.Stdout = old
	out.Close()
	if err != nil || picked != nil {
		t.Fatalf("nobody can pick one here: %v %v", picked, err)
	}
	raw, _ := os.ReadFile(path)
	for _, want := range []string{"Waiting for your review", "acme/mobile-app#717  " + long, "Yours", "acme/server#12", "review-lens acme/mobile-app#717\n"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("missing %q in:\n%s", want, raw)
		}
	}
}
