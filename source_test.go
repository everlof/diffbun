package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func sourceGit(t testing.TB, root string, args ...string) string {
	t.Helper()
	out, err := RunProcess(append([]string{"git", "-C", root}, args...), "", true, 0)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}
func sourceWrite(t testing.TB, root, path, text string) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(text), 0644); err != nil {
		t.Fatal(err)
	}
}
func sourceFixture(t testing.TB) string {
	t.Helper()
	root := t.TempDir()
	sourceGit(t, root, "init", "-q", "-b", "main")
	sourceGit(t, root, "config", "user.name", "Test Author")
	sourceGit(t, root, "config", "user.email", "test@example.invalid")
	sourceGit(t, root, "config", "commit.gpgsign", "false")
	sourceWrite(t, root, "settings.gradle.kts", "include(\":app\")\n")
	sourceWrite(t, root, "app/build.gradle.kts", "plugins { kotlin(\"jvm\") }\n")
	sourceWrite(t, root, "app/src/main/kotlin/a/Repo.kt", "package a\n\nclass Repo {\n    fun load(id: String): Item? {\n        return cache[id]\n    }\n}\n")
	sourceWrite(t, root, "app/src/main/kotlin/a/Old.kt", "package a\n\nobject Old {\n    const val NAME = \"old\"\n}\n")
	sourceWrite(t, root, "logo.png", "\x89PNG\r\n\x1a\n\x00old")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Start")
	sourceGit(t, root, "checkout", "-qb", "feature")
	sourceWrite(t, root, "app/src/main/kotlin/a/Repo.kt", "package a\n\nclass Repo {\n    fun load(id: String): Item? {\n        if (id.isEmpty()) return null\n        return cache[id]\n    }\n}\n")
	sourceGit(t, root, "commit", "-qam", "Make loading safe")
	sourceGit(t, root, "mv", "app/src/main/kotlin/a/Old.kt", "app/src/main/kotlin/a/Renamed.kt")
	sourceWrite(t, root, "app/src/test/kotlin/a/RepoTest.kt", "package a\n\nclass RepoTest\n")
	sourceWrite(t, root, "docs/svärd.md", "# Svärd\n\nÅ, ä och ö.\n")
	sourceWrite(t, root, "logo.png", "\x89PNG\r\n\x1a\n\x00new")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Rename, test and docs")
	return root
}
func sourceArgs(root string) *Args { return &Args{Repo: root, NoGH: true, Context: 3, EmbedLimit: 20} }
func sourceLoad(t testing.TB, a *Args) (*Source, map[string]*FileDiff) {
	t.Helper()
	s, err := ResolveSource(a)
	if err != nil {
		t.Fatal(err)
	}
	files, err := LoadFiles(s, a)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]*FileDiff{}
	for _, f := range files {
		byPath[f.Path] = f
	}
	return s, byPath
}
func TestSourceRangeLoadsContentsAndCommitAttribution(t *testing.T) {
	root := sourceFixture(t)
	a := sourceArgs(root)
	a.Sources = []string{"main...feature"}
	s, files := sourceLoad(t, a)
	if len(files) != 5 || len(s.Commits) != 2 || s.Label != "main...feature" {
		t.Fatalf("unexpected source: %s, %d files, %d commits", s.Label, len(files), len(s.Commits))
	}
	f := files["app/src/main/kotlin/a/Repo.kt"]
	if f.Module != ":app" || f.Package != "a" || f.Kind != "source" || !f.Commits[0] || f.Content == nil {
		t.Fatalf("unexpected Kotlin metadata: %+v", f)
	}
	for _, line := range f.Changed() {
		if line.T == 1 && (line.Commit == nil || *line.Commit != 0) {
			t.Fatalf("missing added line attribution: %+v", line)
		}
	}
	renamed := files["app/src/main/kotlin/a/Renamed.kt"]
	if renamed.Status != "R" || renamed.OldPath != "app/src/main/kotlin/a/Old.kt" || !renamed.Commits[1] {
		t.Fatalf("unexpected rename: %+v", renamed)
	}
	if len(files["logo.png"].Images) != 2 || !files["logo.png"].Binary {
		t.Fatal("missing before/after image data")
	}
	if files["app/src/test/kotlin/a/RepoTest.kt"].Kind != "test" {
		t.Fatal("test file was not classified")
	}
}
func TestSourceBlameMultipleCommits(t *testing.T) {
	root := sourceFixture(t)
	sourceWrite(t, root, "app/src/main/kotlin/a/Repo.kt", "package a\n\nclass Repo {\n    fun load(id: String): Item? {\n        if (id.isEmpty()) return null\n        log(id)\n        return cache[id]\n    }\n}\n")
	sourceGit(t, root, "commit", "-qam", "Log loads")
	a := sourceArgs(root)
	a.Sources = []string{"main...feature"}
	_, files := sourceLoad(t, a)
	f := files["app/src/main/kotlin/a/Repo.kt"]
	if !f.Commits[0] || !f.Commits[2] {
		t.Fatalf("file commits: %v", f.Commits)
	}
	for _, line := range f.Changed() {
		want := 0
		if strings.Contains(line.Text, "log(id)") {
			want = 2
		}
		if line.T == 1 && (line.Commit == nil || *line.Commit != want) {
			t.Fatalf("line %q attribution %v want %d", line.Text, line.Commit, want)
		}
	}
}
func TestSourceLocalAndStaged(t *testing.T) {
	root := sourceFixture(t)
	sourceWrite(t, root, "notes/todo.txt", "remember\n")
	sourceWrite(t, root, "app/src/test/kotlin/a/RepoTest.kt", "package a\n\nclass RepoTest {\n}\n")
	sourceWrite(t, root, "app/build.gradle.kts", "plugins { kotlin(\"jvm\") }\nversion = \"2\"\n")
	sourceGit(t, root, "add", "app/build.gradle.kts")
	a := sourceArgs(root)
	a.Worktree = true
	s, files := sourceLoad(t, a)
	if s.HeadMode != "worktree" || len(files) != 3 || files["notes/todo.txt"].Status != "A" {
		t.Fatalf("unexpected worktree files: %v", files)
	}
	a.Worktree = false
	a.Staged = true
	s, files = sourceLoad(t, a)
	if s.HeadMode != "index" || len(files) != 1 || files["app/build.gradle.kts"].Content == nil || !strings.Contains(*files["app/build.gradle.kts"].Content, `version = "2"`) {
		t.Fatal("staged content mismatch")
	}
}
func TestSourceStagedNamesFilesWithConflicts(t *testing.T) {
	root := sourceFixture(t)
	sourceGit(t, root, "checkout", "-qb", "ours", "main")
	sourceWrite(t, root, "both.txt", "ours\n")
	sourceGit(t, root, "add", "both.txt")
	sourceGit(t, root, "commit", "-qm", "Ours")
	sourceGit(t, root, "checkout", "-qb", "theirs", "main")
	sourceWrite(t, root, "both.txt", "theirs\n")
	sourceWrite(t, root, "one.txt", "theirs\n")
	sourceGit(t, root, "add", "both.txt", "one.txt")
	sourceGit(t, root, "commit", "-qm", "Theirs")
	sourceGit(t, root, "checkout", "-q", "ours")
	if _, err := RunProcess([]string{"git", "-C", root, "merge", "-q", "theirs"}, "", true, 0); err == nil {
		t.Fatal("the merge has no conflict")
	}
	a := sourceArgs(root)
	a.Staged = true
	s, files := sourceLoad(t, a)
	if len(files) != 1 || files["one.txt"] == nil || !strings.HasSuffix(s.Description, "leaves them out: `both.txt`.") {
		t.Fatalf("%d files, %q", len(files), s.Description)
	}
}
func TestSourceCommitAndPatchSeries(t *testing.T) {
	root := sourceFixture(t)
	a := sourceArgs(root)
	sha := sourceGit(t, root, "rev-parse", "feature~1")
	a.Sources = []string{sha}
	s, files := sourceLoad(t, a)
	if s.Label != sha[:10] || s.Title != "Make loading safe" || len(files) != 1 {
		t.Fatalf("single commit: %+v", s)
	}
	patch := sourceGit(t, root, "format-patch", "-M", "--stdout", "main..feature") + "\n"
	path := filepath.Join(t.TempDir(), "series.patch")
	if err := os.WriteFile(path, []byte(patch), 0644); err != nil {
		t.Fatal(err)
	}
	a.Sources = []string{path}
	s, files = sourceLoad(t, a)
	if s.HeadMode != "patch" || len(s.Commits) != 2 || len(files) != 5 || !files["app/src/main/kotlin/a/Repo.kt"].Commits[0] {
		t.Fatalf("patch series mismatch: %+v files=%d", s, len(files))
	}
	a.Worktree = true
	if _, err := ResolveSource(a); err == nil {
		t.Fatal("mixed patch and worktree should fail")
	}
	for _, other := range []*Args{{Sources: []string{"main"}}, {Sources: []string{"515"}}, {PR: "515"}, {Base: "main"}} {
		other.Repo, other.NoGH, other.Worktree = root, true, true
		if _, err := ResolveSource(other); err == nil || !strings.Contains(err.Error(), "compare with HEAD") {
			t.Fatalf("a revision, pull request or base with --worktree: %v", err)
		}
		if _, load := stagedPRIdentity(other); load != nil {
			t.Fatal("--worktree should not open a pull request")
		}
	}
}
func TestSourceBranchNamedLikeAFile(t *testing.T) {
	root := sourceFixture(t)
	sourceWrite(t, root, "feature", "a file\n")
	t.Chdir(root)
	a := sourceArgs(root)
	a.Sources = []string{"feature"}
	if s, err := ResolveSource(a); err != nil || s.HeadMode != "commit" || s.HeadLabel != "feature" {
		t.Fatalf("the branch is what's meant: %+v %v", s, err)
	}
	a.Sources = []string{"./feature"}
	if s, err := ResolveSource(a); err != nil || s.HeadMode != "patch" {
		t.Fatalf("the file: %+v %v", s, err)
	}
}
func TestSourceMergeCommit(t *testing.T) {
	root := sourceFixture(t)
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	sourceGit(t, root, "checkout", "-q", "main")
	sourceWrite(t, root, "main.txt", "main\n")
	sourceGit(t, root, "add", "main.txt")
	sourceGit(t, root, "commit", "-qm", "Work on main")
	sourceGit(t, root, "merge", "-q", "--no-ff", "-m", "Merge safer loading", "-m", "It never loads without an id.", "feature")
	sha := sourceGit(t, root, "rev-parse", "HEAD")
	a := sourceArgs(root)
	a.Sources = []string{sha}
	s, files := sourceLoad(t, a)
	if s.Title != "Merge safer loading" || s.Description != "It never loads without an id." || s.Label != sha[:10] || len(s.Commits) != 3 || len(files) != 5 {
		t.Fatalf("merge commit: %+v files=%d", s, len(files))
	}
}
func TestSourceSaysWhichUntrackedFilesItLeavesOut(t *testing.T) {
	root := sourceFixture(t)
	for i := range 300 {
		sourceWrite(t, root, fmt.Sprintf("build/%03d.o", i), "")
	}
	a := sourceArgs(root)
	a.Worktree = true
	s, err := ResolveSource(a)
	if err != nil || len(s.Untracked) != 300 || s.Description != "" {
		t.Fatalf("300 untracked files: %d, %q, %v", len(s.Untracked), s.Description, err)
	}
	sourceWrite(t, root, "src/new.txt", "")
	s, err = ResolveSource(a)
	if err != nil || len(s.Untracked) != 300 || !strings.Contains(s.Description, "first 300 of 301") {
		t.Fatalf("301 untracked files: %d, %q, %v", len(s.Untracked), s.Description, err)
	}
}
func TestSourceDefaultBaseAfterARename(t *testing.T) {
	root := sourceFixture(t)
	sourceGit(t, root, "update-ref", "refs/remotes/origin/main", "main")
	sourceGit(t, root, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/master")
	s, files := sourceLoad(t, sourceArgs(root))
	if s.BaseLabel != "origin/main" || len(files) != 5 {
		t.Fatalf("base %q, %d files", s.BaseLabel, len(files))
	}
}
func TestSourceSignedCommits(t *testing.T) {
	root := sourceFixture(t)
	gpg := filepath.Join(t.TempDir(), "gpg")
	script := "#!/bin/sh\ncat >/dev/null\ncase \"$*\" in\n*--verify*) echo '[GNUPG:] GOODSIG 1234567890ABCDEF Test'; echo 'gpg: Good signature from Test' >&2 ;;\n*) echo '[GNUPG:] SIG_CREATED ' >&2; printf -- '-----BEGIN PGP SIGNATURE-----\\n\\nxx\\n-----END PGP SIGNATURE-----\\n' ;;\nesac\n"
	if err := os.WriteFile(gpg, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	sourceGit(t, root, "config", "gpg.program", gpg)
	sourceGit(t, root, "config", "log.showSignature", "true")
	sourceWrite(t, root, "app/src/main/kotlin/a/Repo.kt", "package a\n\nclass Repo\n")
	sourceGit(t, root, "commit", "-qaS", "-m", "Sign this one")
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	a := sourceArgs(root)
	a.Sources = []string{"main...feature"}
	s, files := sourceLoad(t, a)
	if len(s.Commits) != 3 || !isObjectID(s.Commits[2].SHA) || s.Commits[2].Subject != "Sign this one" {
		t.Fatalf("commits: %+v", s.Commits)
	}
	for _, line := range files["app/src/main/kotlin/a/Repo.kt"].Changed() {
		if line.T == 1 && (line.Commit == nil || *line.Commit != 2) {
			t.Fatalf("%q is attributed to %v", line.Text, line.Commit)
		}
	}
}
func TestSourceFilters(t *testing.T) {
	root := sourceFixture(t)
	a := sourceArgs(root)
	a.Sources = []string{"main...feature"}
	a.Ext = []string{".kt"}
	a.NoTests = true
	_, files := sourceLoad(t, a)
	if len(files) != 2 {
		t.Fatalf("got %d Kotlin production files", len(files))
	}
	a.Module = []string{"app"}
	a.Path = []string{"app/src/main"}
	a.Include = []string{"*.kt"}
	a.Exclude = []string{"Renamed*"}
	_, files = sourceLoad(t, a)
	if len(files) != 1 || files["app/src/main/kotlin/a/Repo.kt"] == nil {
		t.Fatalf("combined filters: %v", files)
	}
	a = sourceArgs(root)
	a.Sources = []string{"main...feature"}
	for folder, want := range map[string]int{"./app/src/main/": 2, "/app/src/main": 2, "app/src/main/kotlin/a/Repo.kt": 1, "app/src/ma": 0, ".": 5} {
		a.Path = []string{folder}
		if _, files = sourceLoad(t, a); len(files) != want {
			t.Errorf("--path %s: %d files, want %d", folder, len(files), want)
		}
	}
}
func TestPRTargets(t *testing.T) {
	cases := map[string][]string{"https://github.com/acme/mobile-app/pull/515": {"acme", "mobile-app", "515"}, "https://github.com/acme/mobile-app/pull/515/files#diff-1a2b": {"acme", "mobile-app", "515"}, "acme/mobile-app#515": {"acme", "mobile-app", "515"}, "mobile-app#515": {"", "mobile-app", "515"}, "mobile-app/#515": {"", "mobile-app", "515"}, "#515": {"", "", "515"}, "515": {"", "", "515"}, "main...feature": nil, "feature/515": nil, "1234567": nil}
	for text, want := range cases {
		if got := PRTarget(text); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v want %v", text, got, want)
		}
	}
}
func TestSourceCheckoutDiscoveryAndWorktrees(t *testing.T) {
	root := sourceFixture(t)
	sourceGit(t, root, "remote", "add", "origin", "git@github.com:me/mobile-app.git")
	sourceGit(t, root, "remote", "add", "upstream", "https://github.com/acme/mobile-app.git")
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(repo.Github(), []string{"me", "mobile-app"}) || repo.RemoteFor([]string{"acme", "Mobile-App"}) != "upstream" {
		t.Fatal("remote identity mismatch")
	}
	wt := filepath.Join(t.TempDir(), "wt")
	sourceGit(t, root, "worktree", "add", "-q", wt, "main")
	r, err := NewRepo(wt)
	if err != nil {
		t.Fatal(err)
	}
	realHome, _ := filepath.EvalSymlinks(r.Home)
	realRoot, _ := filepath.EvalSymlinks(root)
	if realHome != realRoot || !reflect.DeepEqual(RemoteSlug(wt), repo.Github()) {
		t.Fatalf("worktree home/remote mismatch: %s %v", r.Home, RemoteSlug(wt))
	}
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	Remember(repo)
	known := RememberedCheckouts()
	if len(known) != 1 || known[0].key != "me/mobile-app" || known[0].path != repo.Home {
		t.Fatalf("remembered checkout mismatch: %+v", known)
	}
	found, err := FindCheckout("me", "mobile-app", "")
	if err != nil || found == nil || found.Home != repo.Home {
		t.Fatalf("remembered lookup: %v %v", found, err)
	}
}
func TestSourceScanSkipsPrivateAndDeepDirectories(t *testing.T) {
	root := t.TempDir()
	for _, path := range []string{"code/a", "code/a/nested", "work/team/b", "Documents/c", "deep/one/two/three/d", ".hidden/e"} {
		if err := os.MkdirAll(filepath.Join(root, path, ".git"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("REVIEW_LENS_ROOTS", root)
	want := []string{filepath.Join(root, "code/a"), filepath.Join(root, "work/team/b")}
	if got := ScanCheckouts(5000); !reflect.DeepEqual(got, want) {
		t.Fatalf("scan %v want %v", got, want)
	}
}
func TestSourcePRMetadataWithLocalCommits(t *testing.T) {
	root := sourceFixture(t)
	bin := t.TempDir()
	pr := map[string]any{"number": 1, "title": "Load safely", "body": "Why it matters", "url": "https://github.com/acme/mobile-app/pull/1", "baseRefName": "main", "headRefName": "feature", "baseRefOid": sourceGit(t, root, "rev-parse", "main"), "headRefOid": sourceGit(t, root, "rev-parse", "feature")}
	raw, _ := json.Marshal(pr)
	fixture := filepath.Join(bin, "pr.json")
	if err := os.WriteFile(fixture, raw, 0600); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\ncat \"" + fixture + "\"\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	a := sourceArgs(root)
	a.PR = "1"
	s, files := sourceLoad(t, a)
	if s.Title != "Load safely" || s.Description != "Why it matters" || len(files) != 5 || len(s.Github) != 2 {
		t.Fatalf("PR resolution mismatch: %+v", s)
	}
	early, load := stagedPRIdentity(a)
	if load == nil {
		t.Fatal("expected a deferred PR lookup")
	}
	resolved, err := load()
	if err != nil || resolved.Repo != early.Repo || ReviewID(resolved) != ReviewID(s) || resolved.Head != s.Head {
		t.Fatalf("staged lookup did not reuse the checkout and resolve the same PR: %v", err)
	}
}
func TestSourceRunProcessTimeout(t *testing.T) {
	_, err := RunProcess([]string{"sh", "-c", "exec sleep 2"}, "", true, 10*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("timeout error: %v", err)
	}
	out, err := RunProcess([]string{"sh", "-c", "printf okay; exit 1"}, "", false, 0)
	if err != nil || string(out) != "okay" {
		t.Fatalf("unchecked output: %q, %v", out, err)
	}
}

func TestSourceRepoDiscoveryUnusualPathAndRemoteRewrite(t *testing.T) {
	root := filepath.Join(t.TempDir(), "newline\ncheckout")
	if err := os.Mkdir(root, 0755); err != nil {
		t.Fatal(err)
	}
	sourceGit(t, root, "init", "-q", "-b", "main")
	sourceGit(t, root, "remote", "add", "origin", "https://example.invalid/elsewhere.git")
	sourceGit(t, root, "remote", "add", "upstream", "review-lens-test:team/repo.git")
	sourceGit(t, root, "config", "url.https://github.com/.insteadOf", "review-lens-test:")
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	realRoot, _ := filepath.EvalSymlinks(root)
	if repo.Root != realRoot || repo.Home != realRoot || !reflect.DeepEqual(repo.Github(), []string{"team", "repo"}) {
		t.Fatalf("unusual checkout/remote rewrite mismatch: %+v, %v", repo, repo.Github())
	}
}

func TestSourceGitHubRemotes(t *testing.T) {
	for url, want := range map[string][]string{
		"git@github.com:acme/app.git":               {"acme", "app"},
		"git@github.com-app:acme/app.git":           {"acme", "app"},
		"ssh://git@ssh.github.com:443/acme/app.git": {"acme", "app"},
		"https://github.com/acme/app/":              {"acme", "app"},
		"git@github.com:1234/app.git":               {"1234", "app"},
		"https://github.example.com/acme/app.git":   nil,
	} {
		if got := githubSlug(url); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v want %v", url, got, want)
		}
	}
	// A partial clone's remotes say what they leave out.
	root := sourceFixture(t)
	sourceGit(t, root, "remote", "add", "origin", "https://github.com/acme/app.git")
	sourceGit(t, root, "config", "remote.origin.promisor", "true")
	sourceGit(t, root, "config", "remote.origin.partialclonefilter", "blob:none")
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sourceGit(t, root, "remote", "-v"), "[blob:none]") || !reflect.DeepEqual(repo.Github(), []string{"acme", "app"}) {
		t.Fatalf("partial clone: %v", repo.Github())
	}
}

func TestSourceRangeEndpointValidation(t *testing.T) {
	root := sourceFixture(t)
	sourceGit(t, root, "tag", "-am", "Tagged baseline", "baseline", "main")
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, pair := range [][2]string{{"main", "feature"}, {"HEAD", "HEAD"}, {"baseline", "feature"}, {"missing", "feature"}, {"main", "missing"}, {"missing-first", "missing-second"}, {"main^{tree}", "feature"}} {
		first, wantErr := repo.Need(pair[0])
		second := ""
		if wantErr == nil {
			second, wantErr = repo.Need(pair[1])
		}
		gotFirst, gotSecond, err := repo.needPair(pair[0], pair[1])
		if gotFirst != first || gotSecond != second || fmt.Sprint(err) != fmt.Sprint(wantErr) {
			t.Errorf("%v: pair (%s, %s, %v) want (%s, %s, %v)", pair, gotFirst, gotSecond, err, first, second, wantErr)
		}
	}
}
