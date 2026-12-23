package main

import (
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

func blobID(data string) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(data), data)))
	return hex.EncodeToString(sum[:])
}

// gitHubHolds answers for GitHub with these blobs, and says what was asked: every expression, and every blob that was
// read as bytes. Text is what GitHub's GraphQL gives for a blob, or nil when it holds something else.
func gitHubHolds(t *testing.T, blobs map[string]string, text func(string) any) (asked, raw *[]string) {
	t.Helper()
	asked, raw = &[]string{}, &[]string{}
	var mu sync.Mutex
	graph, blob := GitHubGraphQL, gitHubBlob
	t.Cleanup(func() { GitHubGraphQL, gitHubBlob = graph, blob })
	GitHubGraphQL = func(cwd, query string, vars map[string]any) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		if vars["owner"] != "acme" || vars["name"] != "app" {
			t.Errorf("asked %v/%v", vars["owner"], vars["name"])
		}
		found := map[string]any{}
		for key, value := range vars {
			name, _ := value.(string)
			if !strings.HasPrefix(key, "b") {
				continue
			}
			*asked = append(*asked, name)
			for id, data := range blobs {
				if strings.HasPrefix(id, name) {
					found[key] = map[string]any{"oid": blobID(data), "byteSize": float64(len(data)), "isBinary": text(data) == nil, "isTruncated": false, "text": text(data)}
				}
			}
		}
		return map[string]any{"repository": found}, nil
	}
	gitHubBlob = func(cwd string, slug []string, oid string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		*raw = append(*raw, oid)
		if data, ok := blobs[oid]; ok {
			return []byte(data), nil
		}
		return nil, errors.New("not found")
	}
	return asked, raw
}

func patchPR(text string) *Source {
	return &Source{Key: "pr:7", Label: "PR #7", HeadMode: "patch", PR: map[string]any{"number": 7.0, "headRefOid": strings.Repeat("a", 40)}, Github: []string{"acme", "app"}, Patches: []Patch{{Text: text}}}
}

func TestPullRequestWithoutACloneHasItsFiles(t *testing.T) {
	before := "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"
	after := strings.Replace(before, "five", "5", 1)
	latin, latinNew := "caf\xe9\nold\n", "caf\xe9\nnew\n"
	png, pngNew := "\x89PNG\r\n\x1a\nold", "\x89PNG\r\n\x1a\nnew"
	notes := "# Notes\n"
	blobs := map[string]string{blobID(after): after, blobID(latinNew): latinNew, blobID(png): png, blobID(pngNew): pngNew, strings.Repeat("a", 40) + ":docs/new.md": notes}
	asked, raw := gitHubHolds(t, blobs, func(data string) any {
		if strings.HasPrefix(data, "\x89PNG") {
			return nil
		}
		return strings.ToValidUTF8(data, string(utf8.RuneError))
	})
	index := func(old, new string) string {
		return "index " + blobID(old)[:14] + ".." + blobID(new)[:14] + " 100644\n"
	}
	files, err := LoadFiles(patchPR("diff --git a/lib/a.txt b/lib/a.txt\n"+index(before, after)+"--- a/lib/a.txt\n+++ b/lib/a.txt\n@@ -5 +5 @@\n-five\n+5\n"+
		"diff --git a/lib/latin.txt b/lib/latin.txt\n"+index(latin, latinNew)+"--- a/lib/latin.txt\n+++ b/lib/latin.txt\n@@ -2 +2 @@\n-old\n+new\n"+
		"diff --git a/logo.png b/logo.png\n"+index(png, pngNew)+"Binary files a/logo.png and b/logo.png differ\n"+
		"diff --git a/docs/old.md b/docs/new.md\nsimilarity index 100%\nrename from docs/old.md\nrename to docs/new.md\n"+
		"diff --git a/gone.txt b/gone.txt\ndeleted file mode 100644\nindex "+blobID("x\n")[:14]+"..00000000000000\n--- a/gone.txt\n+++ /dev/null\n@@ -1 +0,0 @@\n-x\n"), &Args{Context: 3, EmbedLimit: 8})
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]*FileDiff{}
	for _, f := range files {
		byPath[f.Path] = f
	}
	if f := byPath["lib/a.txt"]; f.Content == nil || *f.Content != after {
		t.Fatalf("the lines around a change come from GitHub: %v", f.Content)
	}
	if f := byPath["lib/latin.txt"]; f.Content == nil || *f.Content != decodeBytes([]byte(latinNew)) {
		t.Fatalf("text that GitHub had to repair is read as bytes, like a clone's: %v", f.Content)
	}
	if f := byPath["logo.png"]; f.Images["old"] != DataURI([]byte(png), "image/png") || f.Images["new"] != DataURI([]byte(pngNew), "image/png") {
		t.Fatalf("a picture has both versions: %v %v", f.Images, f.PreviewIssues)
	}
	if p := byPath["docs/new.md"].Formatted; p == nil || p.Old == nil || p.New == nil || *p.Old != notes || *p.New != notes {
		t.Fatalf("a file that only moved is read where it is now: %+v", p)
	}
	if f := byPath["gone.txt"]; f.Content != nil {
		t.Fatal("a deleted file has nothing around its change")
	}
	for _, name := range *asked {
		if strings.Trim(name, "0") == "" || strings.HasPrefix(blobID("x\n"), name) || strings.HasPrefix(blobID(before), name) {
			t.Errorf("asked for %s, which the page doesn't need", name)
		}
	}
	if want := 3; len(*raw) != want {
		t.Fatalf("read %d blobs as bytes, want %d: %v", len(*raw), want, *raw)
	}
}

func TestPullRequestWithoutACloneAndWithoutItsFiles(t *testing.T) {
	diff := "diff --git a/logo.png b/logo.png\nindex " + strings.Repeat("1", 14) + ".." + strings.Repeat("2", 14) + " 100644\nBinary files a/logo.png and b/logo.png differ\n" +
		"diff --git a/a.txt b/a.txt\nindex " + strings.Repeat("3", 14) + ".." + strings.Repeat("4", 14) + " 100644\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-a\n+b\n"
	load := func(args *Args) map[string]*FileDiff {
		t.Helper()
		files, err := LoadFiles(patchPR(diff), args)
		if err != nil || len(files) != 2 {
			t.Fatalf("%v %v", files, err)
		}
		return map[string]*FileDiff{files[0].Path: files[0], files[1].Path: files[1]}
	}
	asked, _ := gitHubHolds(t, nil, func(string) any { return nil })
	if f := load(&Args{EmbedLimit: 8, NoGH: true}); len(*asked) != 0 || f["logo.png"].PreviewIssues["source"] == "" {
		t.Fatalf("--no-gh leaves the files out: %v %v", *asked, f["logo.png"].PreviewIssues)
	}
	if f := load(&Args{EmbedLimit: 8}); len(*asked) != 3 || f["a.txt"].Content != nil || f["logo.png"].PreviewIssues["new"] != "Source contents could not be loaded." {
		t.Fatalf("a blob that GitHub doesn't have is said to be missing: %v %v", *asked, f["logo.png"].PreviewIssues)
	}
	GitHubGraphQL = func(string, string, map[string]any) (map[string]any, error) { return nil, errors.New("offline") }
	if f := load(&Args{EmbedLimit: 8}); f["a.txt"].Content != nil || len(f["a.txt"].Hunks) != 1 {
		t.Fatal("without an answer the page has the diff alone")
	}
	huge := map[string]any{"oid": strings.Repeat("2", 40), "byteSize": 3e6, "isBinary": true, "isTruncated": true, "text": nil}
	answer := map[string]any{"repository": map[string]any{"b0": huge, "b1": huge, "b2": huge}}
	GitHubGraphQL = func(string, string, map[string]any) (map[string]any, error) { return answer, nil }
	if f := load(&Args{EmbedLimit: 8}); !strings.Contains(f["logo.png"].PreviewIssues["new"], "2 MB") {
		t.Fatalf("a file too large to show is not fetched, and the page says so: %v", f["logo.png"].PreviewIssues)
	}
	wait := gitHubFilesWait
	t.Cleanup(func() { gitHubFilesWait = wait })
	gitHubFilesWait = 20 * time.Millisecond
	release, ended := make(chan struct{}), make(chan struct{})
	GitHubGraphQL = func(string, string, map[string]any) (map[string]any, error) {
		<-release
		defer close(ended)
		return answer, nil
	}
	f := load(&Args{EmbedLimit: 8})
	issues := map[string]string{"old": "Source contents could not be loaded.", "new": "Source contents could not be loaded."}
	if f["a.txt"].Content != nil || !reflect.DeepEqual(f["logo.png"].PreviewIssues, issues) {
		t.Fatalf("a slow answer doesn't keep the page: %v", f["logo.png"].PreviewIssues)
	}
	close(release)
	<-ended
}

func TestGitHubBlobNames(t *testing.T) {
	s := patchPR("")
	head := strings.Repeat("a", 40)
	for _, tc := range []struct {
		file     *FileDiff
		old, new string
	}{
		{&FileDiff{Path: "a", OldOID: "1234567", NewOID: "89abcde"}, "1234567", "89abcde"},
		{&FileDiff{Path: "a", OldOID: "0000000", NewOID: "89abcde", Status: "A"}, "", "89abcde"},
		{&FileDiff{Path: "b", OldPath: "a", Status: "R"}, head + ":b", head + ":b"},
		{&FileDiff{Path: "a", OldOID: "HEAD:.env", NewOID: "main"}, "", ""},
		{&FileDiff{Path: "a", Hunks: []*Hunk{{}}}, "", ""},
	} {
		if old, new := gitHubBlobName(s, tc.file, true), gitHubBlobName(s, tc.file, false); old != tc.old || new != tc.new {
			t.Errorf("%+v: %q %q", tc.file, old, new)
		}
	}
}
