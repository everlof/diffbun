package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// GitHub gives no diff of a pull request with more than 300 files or 20,000 changed lines. It does list the files, each
// with its part of the diff, and from that list the diff is put together again here.

const (
	listedFilesLimit = 3000 // GitHub lists no more of them
	listedPage       = 100
	comparedFiles    = 40 // files whose lines the list leaves out, and that are compared here instead
	emptyBlob        = "e69de29bb2d1d6434b8b29ae775ad8c2e48c5391"
)

// refusedAsTooLarge tells a diff that GitHub doesn't give for its size from one that couldn't be read.
func refusedAsTooLarge(err error) bool {
	return err != nil && strings.Contains(err.Error(), "HTTP 406")
}

type listedFile struct {
	SHA, Filename, Status string
	Previous              string `json:"previous_filename"`
	Additions, Deletions  int
	Patch                 *string
}

func (f *listedFile) oldName() string {
	if f.Previous != "" {
		return f.Previous
	}
	return f.Filename
}

func gitHubAPI(cwd, path string, into any) error {
	raw, err := GH(cwd, "api", path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(raw), into); err != nil {
		return fmt.Errorf("GitHub's answer for %s can't be read: %w", path, err)
	}
	return nil
}

func gitHubPull(s *Source) (repo, pull string) {
	repo = "repos/" + strings.Join(s.Github, "/")
	return repo, repo + "/pulls/" + strconv.Itoa(asInt(s.PR["number"]))
}

// addListedCommits reads a pull request's commits, which are at most 250. The list doesn't say which files each changed.
func addListedCommits(s *Source, cwd string) error {
	_, pull := gitHubPull(s)
	for page := 1; ; page++ {
		var list []struct {
			SHA    string
			Commit struct {
				Message string
				Author  struct{ Name, Date string }
			}
		}
		if err := gitHubAPI(cwd, fmt.Sprintf("%s/commits?per_page=%d&page=%d", pull, listedPage, page), &list); err != nil {
			return err
		}
		for _, c := range list {
			subject, body, _ := strings.Cut(c.Commit.Message, "\n")
			s.Commits = append(s.Commits, Commit{SHA: c.SHA, Subject: subject, Body: strings.TrimSpace(body), Author: c.Commit.Author.Name, Date: c.Commit.Author.Date})
		}
		if len(list) < listedPage || page == 3 {
			return nil
		}
	}
}

// listedDiff is the change as a diff, made from GitHub's list of its files.
func listedDiff(s *Source, cwd string) (string, error) {
	repo, pull := gitHubPull(s)
	count, base, head := asInt(s.PR["changedFiles"]), asString(s.PR["baseRefOid"]), asString(s.PR["headRefOid"])
	pages := (min(max(count, 1), listedFilesLimit) + listedPage - 1) / listedPage
	lists, errs := make([][]listedFile, pages), make([]error, pages)
	runFileJobs(pages+1, func(i int) {
		if i < pages {
			errs[i] = gitHubAPI(cwd, fmt.Sprintf("%s/files?per_page=%d&page=%d", pull, listedPage, i+1), &lists[i])
			return
		}
		// The list doesn't name the files' earlier versions. They are in the commit where the branch left its base.
		var compared struct {
			From struct{ SHA string } `json:"merge_base_commit"`
		}
		if isObjectID(base) && isObjectID(head) && gitHubAPI(cwd, fmt.Sprintf("%s/compare/%s...%s?per_page=1&page=2", repo, base, head), &compared) == nil {
			s.MergeBase = compared.From.SHA
		}
	})
	for _, err := range errs {
		if err != nil {
			return "", err
		}
	}
	files := slices.Concat(lists...)
	s.Unlisted = max(0, count-len(files))
	var large []*listedFile
	for i := range files {
		if f := &files[i]; f.Patch == nil && f.Additions+f.Deletions > 0 {
			large = append(large, f)
		}
	}
	runFileJobs(min(len(large), comparedFiles), func(i int) { large[i].Patch = compareListed(s, cwd, large[i], head) })
	for _, f := range large {
		if f.Patch == nil {
			if s.LeftOut == nil {
				s.LeftOut = map[string]string{}
			}
			s.LeftOut[f.Filename] = fmt.Sprintf("GitHub leaves out this file's lines: %d added and %d removed. A clone of the repository has them.", f.Additions, f.Deletions)
		}
	}
	var out strings.Builder
	for i := range files {
		files[i].write(&out)
	}
	return out.String(), nil
}

// write adds the file as git shows it in a diff.
func (f *listedFile) write(out *strings.Builder) {
	old, new := quotePath("a/"+f.oldName()), quotePath("b/"+f.Filename)
	edited := f.Additions+f.Deletions > 0
	out.WriteString("diff --git " + old + " " + new + "\n")
	switch f.Status {
	case "added":
		out.WriteString("new file mode 100644\nindex 0000000.." + f.SHA + "\n")
		old = "/dev/null"
	case "removed":
		out.WriteString("deleted file mode 100644\nindex " + f.SHA + "..0000000\n")
		new = "/dev/null"
	case "renamed", "copied":
		// Without changed lines it's the same file, or one that has no lines and can have changed all the same.
		if lang, ext := LangOf(f.Filename); !edited && KindOf(f.Filename, lang, ext) != "asset" {
			out.WriteString("similarity index 100%\n")
		}
		what := map[string]string{"renamed": "rename", "copied": "copy"}[f.Status]
		out.WriteString(what + " from " + quotePath(f.oldName()) + "\n" + what + " to " + quotePath(f.Filename) + "\n")
		if edited {
			out.WriteString("index .." + f.SHA + "\n")
		}
	default:
		out.WriteString("index .." + f.SHA + "\n")
	}
	switch {
	case f.Patch != nil:
		out.WriteString("--- " + old + "\n+++ " + new + "\n" + *f.Patch + "\n")
	case !edited && slices.Contains([]string{"added", "removed", "modified"}, f.Status) && f.SHA != emptyBlob:
		out.WriteString("Binary files " + old + " and " + new + " differ\n")
	}
}

// compareListed makes the part of the diff that GitHub leaves out for a large file, from both versions of the file.
func compareListed(s *Source, cwd string, f *listedFile, head string) *string {
	dir, err := os.MkdirTemp("", "review-lens-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(dir)
	for _, v := range []struct{ name, unless, commit, path string }{{"old", "added", s.MergeBase, f.oldName()}, {"new", "removed", head, f.Filename}} {
		var data []byte
		if f.Status != v.unless {
			if v.commit == "" {
				return nil
			}
			if data, err = gitHubFileAt(cwd, s.Github, v.commit, v.path); err != nil {
				return nil
			}
		}
		if os.WriteFile(filepath.Join(dir, v.name), data, 0600) != nil {
			return nil
		}
	}
	raw, _ := RunProcess([]string{"git", "diff", "--no-index", "--no-color", "--no-ext-diff", "--no-textconv", "-U3", "old", "new"}, dir, false, 30*time.Second)
	text := decodeBytes(raw)
	at := strings.Index(text, "\n@@ ")
	if at < 0 {
		return nil
	}
	hunks := strings.TrimSuffix(text[at+1:], "\n")
	return &hunks
}

// gitHubFileAt reads a file as it is in a commit.
func gitHubFileAt(cwd string, slug []string, commit, path string) ([]byte, error) {
	parts := strings.Split(path, "/")
	for i, part := range parts {
		parts[i] = url.PathEscape(part)
	}
	return RunProcess([]string{"gh", "api", "-H", "Accept: application/vnd.github.raw+json", "repos/" + strings.Join(slug, "/") + "/contents/" + strings.Join(parts, "/") + "?ref=" + commit}, cwd, true, 30*time.Second)
}
