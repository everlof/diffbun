package main

import (
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
)

// The files of a pull request that is read without a clone. Its diff names each version of a file by the start of a
// blob's ID, and GitHub gives many blobs in one answer. So what needs a whole file works as it does with a clone: the
// lines around a change, previews, and what a C file defines.

const (
	gitHubBlobBatch = 20
	// Pictures and other files that aren't text come one at a time, up to this many bytes in all.
	gitHubRawBudget = 12 << 20
)

// The page opens without the files that GitHub hasn't given by then. Tests shorten it.
var gitHubFilesWait = 15 * time.Second

var blobIDPattern = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// fileVersion is a file as it was before the change, or as it is after it.
type fileVersion struct {
	old  bool
	path string
}

// gitHubFiles holds the versions GitHub gave, and why it didn't give the others.
type gitHubFiles struct {
	data   map[fileVersion][]byte
	issues map[fileVersion]string
}

func (g *gitHubFiles) readMany(requests []blobRequest) [][]byte {
	out := make([][]byte, len(requests))
	for i, r := range requests {
		out[i] = g.data[fileVersion{r.rev != nil, r.path}]
	}
	return out
}

func (g *gitHubFiles) issue(r blobRequest) string {
	v := fileVersion{r.rev != nil, r.path}
	if g.data[v] != nil {
		return ""
	}
	if why := g.issues[v]; why != "" {
		return why
	}
	return "Source contents could not be loaded."
}

func (g *gitHubFiles) Close() {}

// canReadGitHubFiles says whether the change is a pull request whose files GitHub can give.
func canReadGitHubFiles(s *Source, a *Args) bool {
	return s.HeadMode == "patch" && s.PR != nil && len(s.Github) == 2 && !a.NoGH
}

// gitHubBlobName is what GitHub knows a version of a file by. A diff has no IDs for a file that only moved or changed
// its mode: it is the same on both sides.
func gitHubBlobName(s *Source, f *FileDiff, old bool) string {
	id := f.NewOID
	if old {
		id = f.OldOID
	}
	if blobIDPattern.MatchString(id) && strings.Trim(id, "0") != "" {
		return id
	}
	if old && isObjectID(s.MergeBase) {
		return s.MergeBase + ":" + oldPath(f)
	}
	if head := asString(s.PR["headRefOid"]); id == "" && len(f.Hunks) == 0 && !f.Binary && isObjectID(head) {
		return head + ":" + f.Path
	}
	return ""
}

// gitHubBlob reads one blob's bytes as they are. Tests replace it.
var gitHubBlob = func(cwd string, slug []string, oid string) ([]byte, error) {
	return RunProcess([]string{"gh", "api", "-H", "Accept: application/vnd.github.raw+json", "repos/" + strings.Join(slug, "/") + "/git/blobs/" + oid}, cwd, true, 30*time.Second)
}

// isGitBlob checks that these are the bytes the ID stands for. GitHub's text of a file that isn't UTF-8 is not.
func isGitBlob(data []byte, oid string) bool {
	hash := sha1.New()
	if len(oid) == sha256.Size*2 {
		hash = sha256.New()
	}
	fmt.Fprintf(hash, "blob %d\x00", len(data))
	hash.Write(data)
	return hex.EncodeToString(hash.Sum(nil)) == oid
}

func readGitHubFiles(s *Source, files []*FileDiff, a *Args) *gitHubFiles {
	cwd := ""
	if s.Repo != nil {
		cwd = s.Repo.Root
	}
	wanted := map[string][]fileVersion{}
	var names []string
	want := func(f *FileDiff, old bool, path string) {
		name := gitHubBlobName(s, f, old)
		if name == "" {
			return
		}
		if wanted[name] == nil {
			names = append(names, name)
		}
		wanted[name] = append(wanted[name], fileVersion{old, path})
	}
	for _, f := range files {
		old, new := wantedVersions(f, true, a.EmbedLimit > 0, true)
		if old {
			want(f, true, oldPath(f))
		}
		if new {
			want(f, false, f.Path)
		}
	}
	got := &gitHubFiles{data: map[fileVersion][]byte{}, issues: map[fileVersion]string{}}
	if len(names) == 0 {
		return got
	}
	var mu sync.Mutex
	late := false
	give := func(name string, data []byte, issue string) {
		mu.Lock()
		defer mu.Unlock()
		if late {
			return
		}
		for _, v := range wanted[name] {
			if data != nil {
				got.data[v] = data
			} else {
				got.issues[v] = issue
			}
		}
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		type rawBlob struct {
			name, oid string
			size      int
		}
		raw := make([]*rawBlob, len(names))
		runFileJobs((len(names)+gitHubBlobBatch-1)/gitHubBlobBatch, func(batch int) {
			first := batch * gitHubBlobBatch
			part := names[first:min(first+gitHubBlobBatch, len(names))]
			declared, asked := "", ""
			vars := map[string]any{"owner": s.Github[0], "name": s.Github[1]}
			for i, name := range part {
				vars[fmt.Sprintf("b%d", i)] = name
				declared += fmt.Sprintf(", $b%d: String!", i)
				asked += fmt.Sprintf(" b%d: object(expression: $b%d) { ... on Blob { oid byteSize isBinary isTruncated text } }", i, i)
			}
			answer, err := GitHubGraphQL(cwd, "query($owner: String!, $name: String!"+declared+") { repository(owner: $owner, name: $name) {"+asked+" } }", vars)
			if err != nil {
				return
			}
			repository := asMap(answer["repository"])
			for i, name := range part {
				blob := asMap(repository[fmt.Sprintf("b%d", i)])
				oid, size := asString(blob["oid"]), asInt(blob["byteSize"])
				if !isObjectID(oid) {
					continue
				}
				if text, ok := blob["text"].(string); ok && blob["isTruncated"] != true && isGitBlob([]byte(text), oid) {
					give(name, []byte(text), "")
				} else if size > 2000000 {
					give(name, nil, "The source exceeds the 2 MB content read limit.")
				} else {
					raw[first+i] = &rawBlob{name, oid, size}
				}
			}
		})
		var rest []*rawBlob
		budget := gitHubRawBudget
		for _, blob := range raw {
			if blob != nil && blob.size <= budget {
				budget -= blob.size
				rest = append(rest, blob)
			}
		}
		runFileJobs(len(rest), func(i int) {
			if data, err := gitHubBlob(cwd, s.Github, rest[i].oid); err == nil && isGitBlob(data, rest[i].oid) {
				give(rest[i].name, data, "")
			}
		})
	}()
	select {
	case <-done:
	case <-time.After(gitHubFilesWait):
	}
	mu.Lock()
	defer mu.Unlock()
	late = true
	return got
}
