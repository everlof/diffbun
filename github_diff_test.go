package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// gitHubListFixture stands in for gh where GitHub refuses the diff as too large. It lists the files as GitHub does: each
// with its part of the diff, except the ones in without, whose lines it leaves out.
func gitHubListFixture(t *testing.T, root string, without ...string) string {
	t.Helper()
	bin := sourceGHFixture(t, root)
	write := func(name string, value any) {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		sourceWrite(t, bin, name, string(raw))
	}
	base, head := sourceGit(t, root, "merge-base", "main", "feature"), sourceGit(t, root, "rev-parse", "feature")
	shown := sourceGit(t, root, "diff", "-M", "--full-index", base, head) + "\n"
	files := []any{}
	for _, part := range strings.Split("\n"+shown, "\ndiff --git ")[1:] {
		f := ParseDiff("diff --git "+part, nil)[0]
		file := map[string]any{"sha": f.NewOID, "filename": f.Path, "status": map[string]string{"A": "added", "D": "removed", "M": "modified", "R": "renamed"}[f.Status], "additions": f.Count(1), "deletions": f.Count(2)}
		if f.Status == "D" {
			file["sha"] = f.OldOID
		}
		if f.OldPath != "" {
			file["previous_filename"] = f.OldPath
		}
		if _, hunks, ok := strings.Cut(part, "\n@@ "); ok && !slices.Contains(without, f.Path) {
			file["patch"] = "@@ " + strings.TrimSuffix(hunks, "\n")
		}
		files = append(files, file)
	}
	write("files.json", files)
	write("compare.json", map[string]any{"merge_base_commit": map[string]any{"sha": base}})
	commits := []any{}
	for _, sha := range strings.Fields(sourceGit(t, root, "rev-list", "--reverse", base+".."+head)) {
		commits = append(commits, map[string]any{"sha": sha, "commit": map[string]any{"message": sourceGit(t, root, "log", "-1", "--format=%B", sha), "author": map[string]any{"name": "Test Author", "date": "2026-01-02T03:04:05Z"}}})
	}
	write("commits.json", commits)
	var pr map[string]any
	raw, _ := os.ReadFile(filepath.Join(bin, "pr.json"))
	if err := json.Unmarshal(raw, &pr); err != nil {
		t.Fatal(err)
	}
	pr["changedFiles"] = len(files)
	write("pr.json", pr)
	script := `#!/bin/sh
for last; do :; done
case "$1 $last" in
 pr*--json*|"pr "*changedFiles*) cat "$SOURCE_GH_FIXTURE/pr.json" ;;
 "pr "*) echo 'could not find pull request diff: HTTP 406: Sorry, the diff exceeded the maximum number of files (300).' >&2; exit 1 ;;
 *'/files?per_page=100&page=1') cat "$SOURCE_GH_FIXTURE/files.json" ;;
 *'/commits?per_page=100&page=1') cat "$SOURCE_GH_FIXTURE/commits.json" ;;
 *'...'*) cat "$SOURCE_GH_FIXTURE/compare.json" ;;
 */contents/gone*) echo 'HTTP 404' >&2; exit 1 ;;
 */contents/*) path=${last#*/contents/}; git -C "$SOURCE_ROOT" show "${last##*ref=}:${path%%\?*}" ;;
 *) exit 2 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOURCE_ROOT", root)
	return shown
}

func largeChange(t *testing.T) string {
	root := sourceFixture(t)
	sourceGit(t, root, "checkout", "-q", "main")
	long := strings.Repeat("a line of it\n", 60)
	sourceWrite(t, root, "long.txt", long)
	sourceWrite(t, root, "gone.txt", long)
	sourceWrite(t, root, "removed.txt", "It was here\n")
	sourceWrite(t, root, "docs/a b/moved.txt", long)
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "More to start with")
	sourceGit(t, root, "checkout", "-q", "feature")
	sourceGit(t, root, "rebase", "-q", "main")
	sourceWrite(t, root, "long.txt", "A new first line\n"+long+"and a last one, without a line end")
	sourceWrite(t, root, "gone.txt", "Another\n"+long)
	sourceWrite(t, root, "empty.txt", "")
	sourceWrite(t, root, "say \"hi\".txt", "Hi\n")
	sourceGit(t, root, "rm", "-q", "removed.txt")
	sourceGit(t, root, "mv", "docs/a b/moved.txt", "docs/moved here.txt")
	sourceWrite(t, root, "docs/moved here.txt", long+"One more\n")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Everything else", "-m", "With a word on why.")
	return root
}

func TestLargePullRequestIsReadFromItsListOfFiles(t *testing.T) {
	root := largeChange(t)
	want := map[string]*FileDiff{}
	for _, f := range ParseDiff(gitHubListFixture(t, root, "long.txt"), nil) {
		want[f.Path] = f
	}
	s, err := RemotePRSource("acme", "mobile-app", "1")
	if err != nil {
		t.Fatal(err)
	}
	files, err := LoadFiles(s, sourceArgs(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(want) || len(files) < 10 {
		t.Fatalf("%d files, want %d", len(files), len(want))
	}
	for _, f := range files {
		w := want[f.Path]
		if w == nil {
			t.Errorf("%q isn't in the change", f.Path)
			continue
		}
		if f.Status != w.Status || f.OldPath != w.OldPath || f.Binary != w.Binary || len(f.Hunks) != len(w.Hunks) {
			t.Errorf("%s: %s %q binary=%t %d hunks, want %s %q binary=%t %d hunks", f.Path, f.Status, f.OldPath, f.Binary, len(f.Hunks), w.Status, w.OldPath, w.Binary, len(w.Hunks))
			continue
		}
		for i, h := range f.Hunks {
			for k, l := range h.Lines {
				if o := w.Hunks[i].Lines[k]; l.T != o.T || l.O != o.O || l.N != o.N || l.Text != o.Text || l.Detail.NoNewline != o.Detail.NoNewline {
					t.Errorf("%s: line %+v, want %+v", f.Path, l, o)
				}
			}
		}
	}
	if len(s.Commits) != 3 || s.Commits[2].Subject != "Everything else" || s.Commits[2].Body != "With a word on why." || s.Commits[2].Author != "Test Author" {
		t.Errorf("commits: %+v", s.Commits)
	}
	// The files' earlier versions are the ones the branch left from.
	logo := map[string]*FileDiff{}
	for _, f := range files {
		logo[f.Path] = f
	}
	if name := gitHubBlobName(s, logo["logo.png"], true); name != sourceGit(t, root, "merge-base", "main", "feature")+":logo.png" {
		t.Errorf("the image before the change is %q", name)
	}
	if name := gitHubBlobName(s, logo["docs/moved here.txt"], true); !strings.HasSuffix(name, ":docs/a b/moved.txt") {
		t.Errorf("the moved file before the change is %q", name)
	}
}

func TestLargePullRequestSaysWhichLinesItIsWithout(t *testing.T) {
	root := largeChange(t)
	gitHubListFixture(t, root, "gone.txt")
	s, err := RemotePRSource("acme", "mobile-app", "1")
	if err != nil {
		t.Fatal(err)
	}
	s.Unlisted = 7
	files, err := LoadFiles(s, sourceArgs(root))
	if err != nil {
		t.Fatal(err)
	}
	told := map[string]string{}
	for _, f := range files {
		if why := f.PreviewIssues["lines"]; why != "" {
			told[f.Path] = why
		}
	}
	if want := map[string]string{"gone.txt": "GitHub leaves out this file's lines: 1 added and 0 removed. A clone of the repository has them."}; !reflect.DeepEqual(told, want) {
		t.Errorf("told %v", told)
	}
	if sub := asString(asMap(BuildPageData(s, files, sourceArgs(root), nil)["meta"])["subtitle"]); !strings.HasSuffix(sub, "3 commits · without 7 files that GitHub doesn't list") {
		t.Errorf("subtitle %q", sub)
	}
}

func TestOtherRefusalsOfADiffAreErrors(t *testing.T) {
	root := sourceFixture(t)
	bin := sourceGHFixture(t, root)
	script := "#!/bin/sh\ncase \"$1 $2\" in\n 'pr view') cat \"$SOURCE_GH_FIXTURE/pr.json\" ;;\n *) echo 'HTTP 404: Not Found' >&2; exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := RemotePRSource("acme", "mobile-app", "1"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("got %v", err)
	}
}
