package main

import (
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestGlobMatchGitignoreSemantics(t *testing.T) {
	path := "Android/checkout/src/commonMain/kotlin/Vm.kt"
	cases := map[string]bool{"*.kt": true, "Vm*": true, "checkout": true, "Android/": true, "Android/checkout": true, "/Android": true, "Android/*/src/*Main/*": true, "*.swift": false, "iOS": false, "check": false, "src/commonMain": false, "[AV]m.kt": true, "[!X]m.kt": true, "V?.kt": true}
	for pattern, want := range cases {
		if got := GlobMatch(path, pattern); got != want {
			t.Errorf("%q: %v want %v", pattern, got, want)
		}
	}
	for _, tc := range []struct {
		path, pattern string
		want          bool
	}{
		{"main.go", "**/main.go", true},
		{"cmd/app/main.go", "**/main.go", true},
		{"a/b", "a/**/b", true},
		{"a/x/y/b", "a/**/b", true},
		{"ab", "a/**/b", false},
		{"docs/a.md", "**/docs/**", true},
		{"docs/a.md", "./docs", true},
		{"site/docs/a.md", "./docs", false},
		{"docs/svärd.md", "svärd*", true},
		{"docs/svärd.md", "docs/sv?rd.md", true},
		{"docs/svärd.md", "docs/sv[åä]rd.md", true},
	} {
		if got := GlobMatch(tc.path, tc.pattern); got != tc.want {
			t.Errorf("%q in %q: %v want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
}
func TestBlobsBatchAndProcessFailure(t *testing.T) {
	root := sourceFixture(t)
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	b := NewBlobs(&Source{Repo: repo, HeadMode: "commit", Head: "feature"})
	defer b.Close()
	main := "main"
	if raw := b.Read(&main, "app/src/main/kotlin/a/Repo.kt"); !strings.HasPrefix(string(raw), "package a") {
		t.Fatalf("base file: %q", raw)
	}
	if raw := b.Read(nil, "docs/svärd.md"); string(raw) != "# Svärd\n\nÅ, ä och ö.\n" {
		t.Fatalf("unicode file: %q", raw)
	}
	if b.Read(&main, "docs/svärd.md") != nil || b.Read(&main, "app") != nil {
		t.Fatal("missing/tree object should not be embedded")
	}
	if b.Read(&main, "docs/old notes.md") != nil || string(b.Read(nil, "docs/svärd.md")) != "# Svärd\n\nÅ, ä och ö.\n" {
		t.Fatal("a missing file with a space in its name should not end the batch")
	}
	if err := b.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = b.cmd.Wait()
	if b.Read(nil, "docs/svärd.md") != nil {
		t.Fatal("dead git process should yield no contents")
	}
}
func TestBlobsSkipLargeObjectsWithoutDesync(t *testing.T) {
	root := sourceFixture(t)
	sourceWrite(t, root, "large.txt", strings.Repeat("x", 2000001))
	sourceGit(t, root, "add", "large.txt")
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	b := NewBlobs(&Source{Repo: repo, HeadMode: "index"})
	defer b.Close()
	if b.Read(nil, "large.txt") != nil {
		t.Fatal("large blob should be skipped")
	}
	if got := b.Read(nil, "docs/svärd.md"); !strings.HasPrefix(string(got), "# Svärd") {
		t.Fatalf("batch stream desynchronized: %q", got)
	}
}
func TestSourceInitialCommitAndUnbornWorktree(t *testing.T) {
	root := t.TempDir()
	sourceGit(t, root, "init", "-q", "-b", "main")
	sourceGit(t, root, "config", "user.name", "Test")
	sourceGit(t, root, "config", "user.email", "test@example.invalid")
	sourceGit(t, root, "config", "commit.gpgsign", "false")
	sourceWrite(t, root, "hello.txt", "hello\n")
	a := sourceArgs(root)
	a.Worktree = true
	s, files := sourceLoad(t, a)
	if s.Base != EmptyTree || len(files) != 1 {
		t.Fatal("unborn worktree mismatch")
	}
	sourceGit(t, root, "add", "hello.txt")
	a.Worktree = false
	a.Staged = true
	_, files = sourceLoad(t, a)
	if len(files) != 1 {
		t.Fatal("unborn index mismatch")
	}
	sourceGit(t, root, "commit", "-qm", "Initial")
	a.Staged = false
	a.Sources = []string{sourceGit(t, root, "rev-parse", "HEAD")}
	s, files = sourceLoad(t, a)
	if s.Base != EmptyTree || len(files) != 1 || s.Title != "Initial" {
		t.Fatal("initial commit mismatch")
	}
}

func TestTrackedBlobIDsAndContentBudget(t *testing.T) {
	root := sourceFixture(t)
	path := "docs/tab\tand svärd.svg"
	sourceWrite(t, root, path, "<svg>new image</svg>\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Add unusual image path")
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	s := &Source{Repo: repo, Base: "main", Head: "feature", HeadMode: "commit"}
	paths, blobs, err := trackedFiles(s)
	if err != nil || !stringIn(path, paths) || blobs[path] == "" {
		t.Fatalf("tracked paths/IDs: %v, found path %v, ID %q", err, stringIn(path, paths), blobs[path])
	}
	if want := sourceGit(t, root, "rev-parse", "feature:"+path); blobs[path] != want {
		t.Fatalf("blob ID %q want %q", blobs[path], want)
	}
	image := &FileDiff{Path: path, Ext: "svg", Status: "M", Hunks: []*Hunk{{Lines: []*Line{{T: 1}}}}}
	doc := &FileDiff{Path: "docs/svärd.md", Status: "M", Hunks: []*Hunk{{Lines: []*Line{{T: 1}}}}}
	loadContents(s, []*FileDiff{image, doc}, &Args{EmbedLimit: 0.000001}, blobs)
	if image.Content == nil || *image.Content != "<svg>new image</svg>\n" || len(image.Images) != 1 {
		t.Fatalf("image content/preview mismatch: %+v", image)
	}
	if doc.Content != nil {
		t.Fatal("equally-sized changes must retain input order when spending the content budget")
	}
}

func TestUntrackedDiffKeepsOrderAndSizeLimits(t *testing.T) {
	root := sourceFixture(t)
	for i := 0; i < 20; i++ {
		sourceWrite(t, root, fmt.Sprintf("untracked/%02d.txt", i), fmt.Sprintf("file %d\n", i))
	}
	sourceWrite(t, root, "untracked/empty.txt", "")
	sourceWrite(t, root, "untracked/large.txt", strings.Repeat("x", 1500001))
	a := sourceArgs(root)
	a.Worktree = true
	s, err := ResolveSource(a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := GitDiff(s, a.Context, a)
	if err != nil {
		t.Fatal(err)
	}
	var want strings.Builder
	for _, path := range s.Untracked {
		want.WriteByte('\n')
		if path == "untracked/large.txt" {
			want.WriteString("diff --git a/untracked/large.txt b/untracked/large.txt\nnew file mode 100644\nBinary files /dev/null and b/untracked/large.txt differ\n")
			continue
		}
		want.Write(s.Repo.GitUnchecked("diff", "--no-index", "--no-color", "--full-index", "--src-prefix=a/", "--dst-prefix=b/", "-U3", "--", "/dev/null", path))
	}
	if got != want.String() {
		t.Fatal("parallel untracked diff differs from ordered sequential diffs")
	}
}

func TestAttributionCacheReusesBlameForSameHistory(t *testing.T) {
	root := sourceFixture(t)
	path := "app/src/main/kotlin/a/Repo.kt"
	sourceWrite(t, root, path, "package a\n\nclass Repo {\n    fun load(id: String): Item? {\n        if (id.isEmpty()) return null\n        log(id)\n        return cache[id]\n    }\n}\n")
	sourceGit(t, root, "commit", "-qam", "Log loads")
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	a := sourceArgs(root)
	a.Sources = []string{"main...feature"}
	s, first := sourceLoad(t, a)
	if len(readAttributionCache(s)[path]) == 0 {
		t.Fatal("blame results were not cached")
	}
	seen := map[int]bool{}
	for _, line := range first[path].Changed() {
		if line.T == 1 && line.Commit != nil {
			seen[*line.Commit] = true
		}
	}
	if !seen[0] || !seen[2] {
		t.Fatalf("fixture needs lines from two commits, got %v", seen)
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	gitWrapper := "#!/bin/sh\nfor arg in \"$@\"; do\n  if [ \"$arg\" = blame ]; then exit 91; fi\ndone\nexec \"$REVIEW_LENS_TEST_REAL_GIT\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(gitWrapper), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("REVIEW_LENS_TEST_REAL_GIT", gitPath)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, second := sourceLoad(t, a)
	commits := func(f *FileDiff) map[int]int {
		result := map[int]int{}
		for _, line := range f.Changed() {
			if line.T == 1 {
				c := -1
				if line.Commit != nil {
					c = *line.Commit
				}
				result[line.N] = c
			}
		}
		return result
	}
	if got, want := commits(second[path]), commits(first[path]); !reflect.DeepEqual(got, want) {
		t.Fatalf("cached attribution %v want %v", got, want)
	}
	changed := *s
	changed.Head = s.Base
	if attributionCachePath(&changed) == attributionCachePath(s) {
		t.Fatal("different head commits must use different cache keys")
	}
}

func TestSingleCommitShortcutChecksHeadBlobAfterMerge(t *testing.T) {
	root := sourceFixture(t)
	path := "app/src/main/kotlin/a/Repo.kt"
	sourceGit(t, root, "checkout", "-qb", "side", "main")
	sourceWrite(t, root, "side.txt", "side branch\n")
	sourceGit(t, root, "add", "side.txt")
	sourceGit(t, root, "commit", "-qm", "Add side branch")
	sourceGit(t, root, "checkout", "-q", "feature")
	sourceGit(t, root, "merge", "--no-ff", "--no-commit", "side")
	sourceWrite(t, root, path, "package a\n\nclass Repo {\n    fun load(id: String): Item? {\n        if (id.isEmpty()) return null\n        log(id)\n        return cache[id]\n    }\n}\n")
	sourceGit(t, root, "add", path)
	sourceGit(t, root, "commit", "-qm", "Merge with logging")
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	a := sourceArgs(root)
	a.Sources = []string{"main...feature"}
	s, files := sourceLoad(t, a)
	history, err := loadAttributionHistory(s)
	if err != nil {
		t.Fatal(err)
	}
	if history.linear || len(history.paths[path]) != 1 {
		t.Fatalf("fixture needs a merge with one recorded file commit, got %+v", history.paths[path])
	}
	_, blobs, err := trackedFiles(s)
	if err != nil {
		t.Fatal(err)
	}
	all := make([]*FileDiff, 0, len(files))
	for _, f := range files {
		all = append(all, f)
	}
	unchanged := unchangedSingleCommitFiles(s, all, blobs, history)
	if unchanged[path] || !unchanged["docs/svärd.md"] {
		t.Fatalf("merge blob check: changed file %v, unchanged file %v", unchanged[path], unchanged["docs/svärd.md"])
	}
	mergeSHA := sourceGit(t, root, "rev-parse", "HEAD")
	mergeIndex := -1
	for i, commit := range s.Commits {
		if commit.SHA == mergeSHA {
			mergeIndex = i
		}
	}
	if mergeIndex < 0 {
		t.Fatal("merge commit missing from source")
	}
	for _, line := range files[path].Changed() {
		if strings.Contains(line.Text, "log(id)") && (line.Commit == nil || *line.Commit != mergeIndex) {
			t.Fatalf("merge line attributed to %v, want %d", line.Commit, mergeIndex)
		}
	}
	if len(readAttributionCache(s)["docs/svärd.md"]) == 0 {
		t.Fatal("single-commit shortcut was not cached")
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	gitWrapper := "#!/bin/sh\nfor arg in \"$@\"; do\n  case \"$arg\" in blame|--batch-check=*) exit 91;; esac\ndone\nexec \"$REVIEW_LENS_TEST_REAL_GIT\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(gitWrapper), 0755); err != nil {
		t.Fatal(err)
	}
	originalPath := os.Getenv("PATH")
	t.Setenv("REVIEW_LENS_TEST_REAL_GIT", gitPath)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+originalPath)
	_, cachedFiles := sourceLoad(t, a)
	for _, name := range []string{path, "docs/svärd.md"} {
		for i, line := range files[name].Changed() {
			if line.T == 1 && !reflect.DeepEqual(line.Commit, cachedFiles[name].Changed()[i].Commit) {
				t.Fatalf("cached attribution changed for %s line %d", name, line.N)
			}
		}
	}
	t.Setenv("PATH", originalPath)
	// A later merge restores the sole recorded commit's exact file contents.
	// The intervening merge must still prevent the shortcut.
	sourceGit(t, root, "checkout", "-qb", "side2", "main")
	sourceWrite(t, root, "side2.txt", "another side branch\n")
	sourceGit(t, root, "add", "side2.txt")
	sourceGit(t, root, "commit", "-qm", "Add another side branch")
	sourceGit(t, root, "checkout", "-q", "feature")
	sourceGit(t, root, "merge", "--no-ff", "--no-commit", "side2")
	sourceWrite(t, root, path, "package a\n\nclass Repo {\n    fun load(id: String): Item? {\n        if (id.isEmpty()) return null\n        return cache[id]\n    }\n}\n")
	sourceGit(t, root, "add", path)
	sourceGit(t, root, "commit", "-qm", "Restore file during merge")
	s, files = sourceLoad(t, a)
	history, err = loadAttributionHistory(s)
	if err != nil {
		t.Fatal(err)
	}
	_, blobs, err = trackedFiles(s)
	if err != nil {
		t.Fatal(err)
	}
	all = all[:0]
	for _, f := range files {
		all = append(all, f)
	}
	if unchangedSingleCommitFiles(s, all, blobs, history)[path] {
		t.Fatal("an intervening merge changed the file, so blame is still required")
	}
}

func TestBlameMergedHistoryMatchesPorcelain(t *testing.T) {
	root := sourceFixture(t)
	lines := make([]string, 100)
	for i := range lines {
		lines[i] = fmt.Sprintf("baseline line %d", i)
	}
	sourceWrite(t, root, "history.txt", strings.Join(lines, "\n")+"\n")
	sourceGit(t, root, "add", "history.txt")
	sourceGit(t, root, "commit", "-qm", "History baseline")
	sourceGit(t, root, "branch", "review-base")
	sourceGit(t, root, "checkout", "-qb", "side")
	lines[10], lines[11] = "side change one", "side change two"
	sourceWrite(t, root, "history.txt", strings.Join(lines, "\n")+"\n")
	sourceGit(t, root, "commit", "-qam", "Side changes")
	sourceGit(t, root, "checkout", "-q", "feature")
	lines[10], lines[11], lines[80] = "baseline line 10", "baseline line 11", "feature change"
	sourceWrite(t, root, "history.txt", strings.Join(lines, "\n")+"\n")
	sourceGit(t, root, "commit", "-qam", "Feature change")
	sourceGit(t, root, "merge", "--no-ff", "-qm", "Merge changes", "side")
	a := sourceArgs(root)
	a.Sources = []string{"review-base..feature"}
	s, files := sourceLoad(t, a)
	f := files["history.txt"]
	indices := map[string]int{}
	for i, commit := range s.Commits {
		indices[commit.SHA] = i
	}
	want := map[int]int{}
	for _, row := range strings.Split(sourceGit(t, root, "blame", "--porcelain", s.Base+".."+s.Head, "--", f.Path), "\n") {
		var sha string
		var original, current int
		if _, err := fmt.Sscanf(row, "%s %d %d", &sha, &original, &current); err == nil {
			if commit, ok := indices[sha]; ok {
				want[current] = commit
			}
		}
	}
	got := map[int]int{}
	for _, line := range f.Changed() {
		if line.T == 1 && line.Commit != nil {
			got[line.N] = *line.Commit
		}
	}
	if len(got) != 3 || !reflect.DeepEqual(got, want) {
		t.Fatalf("merged attribution %v want %v", got, want)
	}
}

func TestBlameRangesMatchRepeatedMovedAndRenamedHistory(t *testing.T) {
	root := sourceFixture(t)
	path := "repeated.txt"
	lines := make([]string, 500)
	for i := range lines {
		lines[i] = fmt.Sprintf("repeated value %d", i%23)
	}
	sourceWrite(t, root, path, strings.Join(lines, "\n")+"\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Repeated baseline")
	sourceGit(t, root, "branch", "review-base")
	random := rand.New(rand.NewSource(42))
	for commit := 0; commit < 8; commit++ {
		for change := 0; change < 5; change++ {
			at := random.Intn(len(lines)-20) + 10
			switch change % 3 {
			case 0:
				lines[at] = fmt.Sprintf("repeated value %d", random.Intn(23))
			case 1:
				lines = append(lines[:at], append([]string{"new line", "repeated value 1"}, lines[at:]...)...)
			case 2:
				lines = append(lines[:at], lines[at+2:]...)
			}
		}
		if commit == 3 {
			moved := append([]string(nil), lines[30:60]...)
			lines = append(lines[:30], lines[60:]...)
			lines = append(lines[:300], append(moved, lines[300:]...)...)
			sourceGit(t, root, "mv", path, "renamed.txt")
			path = "renamed.txt"
		}
		sourceWrite(t, root, path, strings.Join(lines, "\n")+"\n")
		sourceGit(t, root, "add", "-A")
		sourceGit(t, root, "commit", "-qm", fmt.Sprintf("Repeated history %d", commit))
	}
	a := sourceArgs(root)
	a.Sources = []string{"review-base..feature"}
	s, files := sourceLoad(t, a)
	f := files[path]
	indices := map[string]int{}
	for i, commit := range s.Commits {
		indices[commit.SHA] = i
	}
	want := map[int]int{}
	for _, row := range strings.Split(sourceGit(t, root, "blame", "--porcelain", s.Base+".."+s.Head, "--", path), "\n") {
		var sha string
		var original, current int
		if _, err := fmt.Sscanf(row, "%s %d %d", &sha, &original, &current); err == nil {
			if commit, ok := indices[sha]; ok {
				want[current] = commit
			}
		}
	}
	added := 0
	for _, line := range f.Changed() {
		if line.T != 1 {
			continue
		}
		added++
		commit, exists := want[line.N]
		if (line.Commit != nil) != exists || (exists && *line.Commit != commit) {
			t.Errorf("line %d %q: commit %v want %d (present %v)", line.N, line.Text, line.Commit, commit, exists)
		}
	}
	if added < 20 {
		t.Fatalf("fixture needs scattered changes; got %d", added)
	}
}

func TestBlobsPipelinedMissingLargeAndEmptyObjects(t *testing.T) {
	root := sourceFixture(t)
	sourceWrite(t, root, "large.txt", strings.Repeat("x", 2000001))
	sourceWrite(t, root, "empty.txt", "")
	sourceGit(t, root, "add", "-A")
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	s := &Source{Repo: repo, HeadMode: "index"}
	requests := []blobRequest{{nil, "docs/svärd.md"}, {nil, "missing.txt"}, {nil, "large.txt"}, {nil, "app"}, {nil, "empty.txt"}, {nil, "docs/svärd.md"}}
	sequential, pipelined := NewBlobs(s), NewBlobs(s)
	defer sequential.Close()
	defer pipelined.Close()
	want := make([][]byte, len(requests))
	for i, request := range requests {
		want[i] = sequential.Read(request.rev, request.path)
	}
	if got := pipelined.readMany(requests); !reflect.DeepEqual(got, want) {
		t.Fatal("pipelined responses differ from sequential reads")
	}
	if got := pipelined.Read(nil, "docs/svärd.md"); string(got) != string(want[0]) {
		t.Fatal("batch pipe was not left at a response boundary")
	}
	if err := pipelined.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = pipelined.cmd.Wait()
	for _, data := range pipelined.readMany(requests) {
		if data != nil {
			t.Fatal("dead batch process should produce no content")
		}
	}
}

func TestLoadContentsPipelinedBudgetAndImageOrder(t *testing.T) {
	root := sourceFixture(t)
	var files []*FileDiff
	for i := 0; i < 12; i++ {
		path := fmt.Sprintf("preview-%02d.svg", i)
		sourceWrite(t, root, path, "<svg>"+strings.Repeat("x", 1000000)+"</svg>\n")
		files = append(files, &FileDiff{Path: path, Ext: "svg", Status: "M", Hunks: []*Hunk{{Lines: []*Line{{T: 1}}}}})
	}
	sourceGit(t, root, "add", "-A")
	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	LoadContents(&Source{Repo: repo, Base: "main", HeadMode: "index"}, files, &Args{EmbedLimit: 0.2})
	for i, file := range files {
		if (file.Content != nil) != (i == 0) {
			t.Errorf("file %d content budget was applied out of order", i)
		}
		// Seven encoded 1 MB images fit; an eighth must not overspend the 10 MB budget.
		if (len(file.Images) == 1) != (i < 7) {
			t.Errorf("file %d image budget was applied out of order", i)
		}
	}
}

func TestUntrackedLinksAndUnreadableFiles(t *testing.T) {
	root := sourceFixture(t)
	outside := t.TempDir()
	sourceWrite(t, outside, "secret.txt", "not part of the change\n")
	link := func(target, name string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	link("docs", "current")
	sourceGit(t, root, "add", "current")
	sourceGit(t, root, "commit", "-qm", "Link the docs")
	if err := os.Remove(filepath.Join(root, "current")); err != nil {
		t.Fatal(err)
	}
	link(filepath.Join(outside, "secret.txt"), "current")
	link("docs", "to a folder")
	link("nowhere", "dangling \"link\"")
	sourceWrite(t, root, "locked.txt", "text\n")
	if err := os.Chmod(filepath.Join(root, "locked.txt"), 0); err != nil {
		t.Fatal(err)
	}
	sourceGit(t, root, "init", "-q", "nested")
	sourceWrite(t, root, "nested/file.txt", "another repository's\n")
	a := sourceArgs(root)
	a.Worktree = true
	_, files := sourceLoad(t, a)
	if len(files) != 4 {
		t.Fatalf("untracked links and files: %v", files)
	}
	for name, target := range map[string]string{"to a folder": "docs", "dangling \"link\"": "nowhere"} {
		f := files[name]
		if f == nil || f.Status != "A" || f.Count(1) != 1 || f.Changed()[0].Text != target || !f.Changed()[0].Detail.NoNewline {
			t.Fatalf("%s should show the path it holds: %+v", name, f)
		}
	}
	if f := files["current"]; f.Content == nil || *f.Content != filepath.Join(outside, "secret.txt") {
		t.Fatalf("a link's content is the path it holds: %+v", f)
	}
	if os.Geteuid() == 0 {
		return // root reads it all the same
	}
	if f := files["locked.txt"]; f == nil || f.Status != "A" || !f.Binary || f.PreviewIssues["new"] == "" {
		t.Fatalf("a file that can't be read should be listed: %+v", f)
	}
}

func TestDiffIgnoresReadersGitSettings(t *testing.T) {
	root := sourceFixture(t)
	sourceWrite(t, root, ".gitattributes", "*.up diff=upper\n")
	sourceWrite(t, root, "a.up", "one\ntwo\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("a", 40)+",lib")
	sourceGit(t, root, "commit", "-qm", "Add a submodule")
	sourceWrite(t, root, "a.up", "one\nsecond\n")
	sourceWrite(t, root, "new.up", "fresh\n")
	script := filepath.Join(t.TempDir(), "upper")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntr a-z A-Z < \"$1\"\n"), 0755); err != nil {
		t.Fatal(err)
	}
	sourceGit(t, root, "update-index", "--cacheinfo", "160000,"+strings.Repeat("b", 40)+",lib")
	for _, setting := range [][2]string{{"diff.external", script}, {"diff.upper.textconv", script}, {"diff.submodule", "log"}, {"diff.submodule", "diff"}} {
		sourceGit(t, root, "config", setting[0], setting[1])
		a := sourceArgs(root)
		a.Worktree = true
		s, err := ResolveSource(a)
		if err != nil {
			t.Fatal(err)
		}
		// Compare with the index, where the submodule has moved without being checked out.
		s.DiffArgs = []string{"--cached", s.Base}
		staged, err := GitDiff(s, 3, a)
		if err != nil {
			t.Fatal(err)
		}
		lib := ParseDiff(staged, nil)
		if len(lib) != 2 || lib[0].Path != "lib" || lib[0].Changed()[1].Text != "Subproject commit "+strings.Repeat("b", 40) || lib[1].Changed()[0].Text != "fresh" {
			t.Fatalf("%s: %q", setting[0], staged)
		}
		_, files := sourceLoad(t, a)
		if f := files["a.up"]; f == nil || f.Changed()[1].Text != "second" {
			t.Fatalf("%s changed the diff: %+v", setting[0], f)
		}
		sourceGit(t, root, "config", "--unset", setting[0])
	}
}

func TestAttributionWithIgnoredRevisions(t *testing.T) {
	root := sourceFixture(t)
	path := "app/src/main/kotlin/a/Repo.kt"
	sourceWrite(t, root, path, "package a\n\nclass Repo {\n    fun load(id: String): Item? {\n        if (id.isBlank()) return null\n        return cache[id]\n    }\n}\n")
	sourceGit(t, root, "commit", "-qam", "Skip blank ids too")
	settings := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(settings, []byte("[blame]\n\tignoreRevsFile = .git-blame-ignore-revs\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", settings)
	a := sourceArgs(root)
	a.Sources = []string{"main...feature"}
	for _, state := range []string{"missing", "naming the commit"} {
		if state != "missing" {
			sourceWrite(t, root, ".git-blame-ignore-revs", sourceGit(t, root, "rev-parse", "feature")+"\n")
		}
		t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
		_, files := sourceLoad(t, a)
		for _, line := range files[path].Changed() {
			if line.T == 1 && (line.Commit == nil || *line.Commit != 2) {
				t.Fatalf("with the file %s, %q is attributed to %v", state, line.Text, line.Commit)
			}
		}
	}
}

func TestAttributionOfQuotedNames(t *testing.T) {
	root := sourceFixture(t)
	sourceWrite(t, root, "say \"hi\".txt", "hi\n")
	sourceWrite(t, root, "tab\there.txt", "here\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Add odd names")
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	a := sourceArgs(root)
	a.Sources = []string{"main...feature"}
	_, files := sourceLoad(t, a)
	for _, name := range []string{"say \"hi\".txt", "tab\there.txt"} {
		if f := files[name]; f == nil || !f.Commits[2] {
			t.Fatalf("%q lost its commit: %+v", name, f)
		}
	}
}
