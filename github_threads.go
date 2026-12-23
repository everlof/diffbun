package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

// A pull request's conversation on GitHub, read through gh: its review threads at lines, with whether they're
// resolved or outdated, and its description with the comments and reviews on the pull request as a whole. They become
// threads beside the ones the reader starts, so every comment can be asked about, answered and tested in the same place.

const ghThreadFields = `id isResolved isOutdated path line startLine originalLine originalStartLine diffSide startDiffSide subjectType
  viewerCanReply viewerCanResolve resolvedBy { login }
  comments(first: 100) { nodes { id databaseId author { login } body createdAt url outdated diffHunk originalCommit { oid } pullRequestReview { id state } } }`

const conversationQuery = `query($owner: String!, $name: String!, $number: Int!) {
  viewer { login }
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      id
      url
      body
      createdAt
      author { login }
      headRefOid
      pending: reviews(first: 1, states: PENDING) { nodes { id } }
      reviewThreads(first: 50) { pageInfo { hasNextPage endCursor } nodes { ` + ghThreadFields + ` } }
      comments(last: 100) { nodes { id databaseId author { login } body createdAt url } }
      reviews(last: 100) { nodes { id databaseId author { login } body state submittedAt url } }
    }
  }
}`

const threadsPageQuery = `query($owner: String!, $name: String!, $number: Int!, $after: String!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      reviewThreads(first: 50, after: $after) { pageInfo { hasNextPage endCursor } nodes { ` + ghThreadFields + ` } }
    }
  }
}`

var htmlCommentRE = regexp.MustCompile(`(?s)<!--.*?-->`)

// GitHubGraphQL asks GitHub through gh, with the query and its variables as JSON on gh's input, and gives back the
// response's data. Tests replace it.
var GitHubGraphQL = func(cwd, query string, vars map[string]any) (map[string]any, error) {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "gh", "api", "graphql", "--input", "-")
	cmd.Dir = cwd
	cmd.Env = ghEnv()
	cmd.Stdin = bytes.NewReader(body)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	var reply map[string]any
	_ = json.Unmarshal(out, &reply)
	if errs := asSlice(reply["errors"]); len(errs) > 0 {
		messages := []string{}
		for _, e := range errs {
			messages = append(messages, asString(asMap(e)["message"]))
		}
		return nil, errors.New("GitHub: " + strings.Join(messages, "; "))
	}
	if err != nil {
		var missing *exec.Error
		if errors.As(err, &missing) {
			return nil, &GhUnavailable{"gh isn't installed (brew install gh, then gh auth login)"}
		}
		detail := strings.TrimSpace(stderr.String())
		if strings.Contains(detail, "gh auth login") {
			return nil, &GhUnavailable{"gh isn't signed in to GitHub (gh auth login)"}
		}
		if detail == "" {
			detail = err.Error()
		}
		return nil, fmt.Errorf("gh failed: %s", detail)
	}
	data := asMap(reply["data"])
	if data == nil {
		return nil, errors.New("gh gave no data")
	}
	return data, nil
}

// GHConversation is what GitHub holds on a pull request.
type GHConversation struct {
	PRID, Author, Viewer, Pending, Head string
	Threads                             []*Thread
	General                             []*Entry
	Reviewers                           *Reviewers
	Pull                                *Pull
}

func ghLogin(v any) string {
	if login := asString(asMap(v)["login"]); login != "" {
		return login
	}
	return "ghost"
}

func ghTime(v any) float64 {
	t, err := time.Parse(time.RFC3339, asString(v))
	if err != nil {
		return 0
	}
	return float64(t.UnixMilli()) / 1000
}

// FetchConversation reads the pull request's review threads, all of them, with its latest comments and reviews, who
// reviews it and how it stands.
func FetchConversation(cwd, owner, name string, number int) (*GHConversation, error) {
	vars := map[string]any{"owner": owner, "name": name, "number": number}
	reviewers, pull := make(chan *Reviewers, 1), make(chan *Pull, 1)
	go func() { reviewers <- FetchReviewers(cwd, vars) }()
	go func() { pull <- readPull(cwd, vars) }()
	data, err := GitHubGraphQL(cwd, conversationQuery, vars)
	if err != nil {
		return nil, err
	}
	pr := asMap(asMap(data["repository"])["pullRequest"])
	if pr == nil {
		return nil, fmt.Errorf("GitHub has no pull request %s/%s#%d", owner, name, number)
	}
	c := &GHConversation{PRID: asString(pr["id"]), Author: ghLogin(pr["author"]), Viewer: ghLogin(data["viewer"]), Head: asString(pr["headRefOid"])}
	if pending := asSlice(asMap(pr["pending"])["nodes"]); len(pending) > 0 {
		c.Pending = asString(asMap(pending[0])["id"])
	}
	page := asMap(pr["reviewThreads"])
	for pages := 0; page != nil; pages++ {
		for _, node := range asSlice(page["nodes"]) {
			c.Threads = append(c.Threads, ghThread(asMap(node)))
		}
		info := asMap(page["pageInfo"])
		if !asBool(info["hasNextPage"]) || pages >= 40 {
			break
		}
		next := map[string]any{"owner": owner, "name": name, "number": number, "after": asString(info["endCursor"])}
		data, err := GitHubGraphQL(cwd, threadsPageQuery, next)
		if err != nil {
			return nil, err
		}
		page = asMap(asMap(asMap(data["repository"])["pullRequest"])["reviewThreads"])
	}
	// The description opens the conversation, as on GitHub, where one without words still tells who opened it and when.
	// A template's comments aren't words.
	body := asString(pr["body"])
	if strings.TrimSpace(htmlCommentRE.ReplaceAllString(body, "")) == "" {
		body = ""
	}
	c.General = append(c.General, &Entry{Kind: "comment", Author: c.Author, Body: body, At: ghTime(pr["createdAt"]),
		GitHub: &GHComment{ID: c.PRID, URL: asString(pr["url"]), Kind: "description"}})
	for _, node := range asSlice(asMap(pr["comments"])["nodes"]) {
		n := asMap(node)
		c.General = append(c.General, &Entry{Kind: "comment", Author: ghLogin(n["author"]), Body: asString(n["body"]), At: ghTime(n["createdAt"]),
			GitHub: &GHComment{ID: asString(n["id"]), DBID: int64(asFloat(n["databaseId"])), URL: asString(n["url"]), Kind: "issue-comment"}})
	}
	for _, node := range asSlice(asMap(pr["reviews"])["nodes"]) {
		n := asMap(node)
		state := asString(n["state"])
		// A review says something of its own when it has words, or approves or asks for changes.
		if strings.TrimSpace(asString(n["body"])) == "" && state != "APPROVED" && state != "CHANGES_REQUESTED" || state == "PENDING" {
			continue
		}
		c.General = append(c.General, &Entry{Kind: "comment", Author: ghLogin(n["author"]), Body: asString(n["body"]), At: ghTime(n["submittedAt"]),
			GitHub: &GHComment{ID: asString(n["id"]), DBID: int64(asFloat(n["databaseId"])), URL: asString(n["url"]), Kind: "review", Review: state}})
	}
	sort.SliceStable(c.General, func(i, j int) bool { return c.General[i].At < c.General[j].At })
	c.Reviewers, c.Pull = <-reviewers, <-pull
	return c, nil
}

func ghThread(n map[string]any) *Thread {
	t := &Thread{Path: asString(n["path"]), Side: "new", Line: asInt(n["line"]), Start: asInt(n["startLine"]), Entries: []*Entry{}}
	if asString(n["diffSide"]) == "LEFT" {
		t.Side = "old"
	}
	g := &GHThread{ID: asString(n["id"]), Resolved: asBool(n["isResolved"]), Outdated: asBool(n["isOutdated"]), ResolvedBy: asString(asMap(n["resolvedBy"])["login"]),
		CanReply: asBool(n["viewerCanReply"]), CanResolve: asBool(n["viewerCanResolve"]), OriginalLine: asInt(n["originalLine"]), OriginalStart: asInt(n["originalStartLine"])}
	t.GitHub = g
	if t.Line == 0 {
		// An outdated thread's lines are gone from the head: it keeps the lines of the version it was written on.
		t.Line, t.Start = g.OriginalLine, g.OriginalStart
	}
	if asString(n["subjectType"]) == "FILE" {
		t.Line, t.Start = 0, 0
	}
	if start := asString(n["startDiffSide"]); t.Start == t.Line || start != "" && start != asString(n["diffSide"]) {
		// A comment that starts at a removed line and ends at an added one has its lines in two versions, so it's shown
		// at the last.
		t.Start = 0
	}
	for i, node := range asSlice(asMap(n["comments"])["nodes"]) {
		c := asMap(node)
		e := &Entry{Kind: "comment", Author: ghLogin(c["author"]), Body: asString(c["body"]), At: ghTime(c["createdAt"]),
			GitHub: &GHComment{ID: asString(c["id"]), DBID: int64(asFloat(c["databaseId"])), URL: asString(c["url"]), Kind: "review-comment",
				Outdated: asBool(c["outdated"]), Commit: asString(asMap(c["originalCommit"])["oid"]), Review: asString(asMap(c["pullRequestReview"])["state"])}}
		if i == 0 {
			t.Code = asString(c["diffHunk"])
			t.Created = e.At
		}
		t.Entries = append(t.Entries, e)
	}
	return t
}

// CanFetchGitHub says whether the change is a pull request whose conversation gh can read.
func (ts *ThreadStore) CanFetchGitHub() bool {
	s := ts.source
	return s != nil && s.PR != nil && len(s.Github) == 2 && asInt(s.PR["number"]) > 0
}

// FetchGitHub reads the pull request's conversation and merges it into the threads. The first time, it takes the one
// that was read ahead.
func (ts *ThreadStore) FetchGitHub() error {
	ts.mu.Lock()
	read := ts.ahead
	ts.ahead = nil
	ts.mu.Unlock()
	if read == nil {
		s := ts.source
		read = conversationReader(s.Repo, s.Github, asInt(s.PR["number"]))
	}
	c, err := read()
	if err != nil {
		return err
	}
	ts.nameConflicts(c.Pull)
	ts.MergeGitHub(c)
	return nil
}

// conversationReader reads a pull request's conversation once, however often it's asked for it.
func conversationReader(repo *Repo, slug []string, number int) func() (*GHConversation, error) {
	return sync.OnceValues(func() (*GHConversation, error) {
		cwd := ""
		if repo != nil {
			cwd = repo.Root
		}
		return FetchConversation(cwd, slug[0], slug[1], number)
	})
}

// conversationID names the thread that holds the pull request's description and the comments on it as a whole.
const conversationID = "conversation"

// MergeGitHub brings GitHub's threads and comments into the store. A thread or comment seen before keeps its id, so
// what the reader asked about it and what the agent ran for it stay with it; GitHub's side is replaced.
func (ts *ThreadStore) MergeGitHub(c *GHConversation) {
	ts.mu.Lock()
	if c.Author != "" {
		ts.author = c.Author
	}
	if c.Reviewers != nil && c.Reviewers.Error != "" && ts.github != nil && ts.github.Reviewers != nil {
		known := *ts.github.Reviewers
		known.Error = c.Reviewers.Error
		c.Reviewers = &known
	}
	ts.github = c
	ts.keepPullLocked(c.Pull)
	fresh := append([]*Thread{}, c.Threads...)
	if len(c.General) > 0 {
		fresh = append(fresh, &Thread{GitHub: &GHThread{ID: conversationID, CanReply: true}, Entries: c.General, Created: c.General[0].At})
	}
	seen := map[string]bool{}
	for _, g := range fresh {
		seen[g.GitHub.ID] = true
		t := ts.findGitHubLocked(g.GitHub.ID)
		if t == nil {
			t = &Thread{ID: ts.nextIDLocked("t"), Created: g.Created}
			ts.threads = append(ts.threads, t)
		}
		t.Path, t.Side, t.Line, t.Start, t.GitHub, t.Code = g.Path, g.Side, g.Line, g.Start, g.GitHub, g.Code
		if t.Path == "" {
			t.Side = ""
		}
		if t.Commit == "" && t.Path != "" && !g.GitHub.Outdated {
			t.Commit = ts.commitFor(t.Side)
		}
		ts.mergeCommentsLocked(t, g.Entries)
	}
	kept := ts.threads[:0]
	for _, t := range ts.threads {
		if t.GitHub != nil && !seen[t.GitHub.ID] {
			// Gone from GitHub: what review-lens holds of it stays, as a thread of its own.
			ts.mergeCommentsLocked(t, nil)
			t.GitHub = nil
			if !t.local() {
				continue
			}
		}
		kept = append(kept, t)
	}
	ts.threads = kept
	ts.fetched = now()
	err := ts.saveLocked()
	ts.mu.Unlock()
	if err != nil {
		fmt.Fprintln(os.Stderr, "review-lens: couldn't save the threads:", err)
	}
}

func (ts *ThreadStore) findGitHubLocked(id string) *Thread {
	for _, t := range ts.threads {
		if t.GitHub != nil && t.GitHub.ID == id {
			return t
		}
	}
	return nil
}

// mergeCommentsLocked replaces a thread's GitHub comments with these, keeping each one's id, and the reader's and
// the agent's entries, in the order they were written.
func (ts *ThreadStore) mergeCommentsLocked(t *Thread, comments []*Entry) {
	old := map[string]*Entry{}
	entries := []*Entry{}
	for _, e := range t.Entries {
		if e.Kind == "comment" && e.GitHub != nil {
			old[e.GitHub.ID] = e
		} else {
			entries = append(entries, e)
		}
	}
	for _, c := range comments {
		if e := old[c.GitHub.ID]; e != nil {
			c.ID = e.ID
		} else {
			c.ID = ts.nextIDLocked("e")
		}
		entries = append(entries, c)
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].At < entries[j].At })
	t.Entries = entries
}

// inDiffLocked says whether the diff shows a line, on its side, where GitHub can take a comment on it.
func (ts *ThreadStore) inDiffLocked(path, side string, line int) bool {
	f := ts.files[path]
	if f == nil {
		return false
	}
	for _, h := range f.Hunks {
		for _, l := range h.Lines {
			if side == "old" && l.T != 1 && l.O == line || side != "old" && l.T != 2 && l.N == line {
				return true
			}
		}
	}
	return false
}

// GitHubInfo is what the page shows about the conversation's source.
func (ts *ThreadStore) GitHubInfo() map[string]any {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.github == nil {
		return nil
	}
	return map[string]any{"viewer": ts.github.Viewer, "author": ts.github.Author, "pending": ts.github.Pending != "", "fetched": ts.fetched, "head": ts.github.Head, "reviewers": ts.github.Reviewers}
}

// PostItem is one draft the reader saw in the review they post, as they saw it.
type PostItem struct {
	Thread, Body string
	Resolve      bool
}

const pendingQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) { pullRequest(number: $number) { id pending: reviews(first: 1, states: PENDING) { nodes { id comments { totalCount } } } } }
}`

// PostReview posts the drafts the reader confirmed as one review on GitHub: new comments at lines, replies in GitHub's
// threads, and a summary from the drafts on the change as a whole and their own words, with their verdict. Each draft
// must still be what they saw. It adds to their pending review on GitHub when there is one, and takes back a review
// it started when a step fails. Only the reader posts; the agent drafts.
func (ts *ThreadStore) PostReview(event, summary string, items []PostItem) (string, error) {
	switch event {
	case "COMMENT", "APPROVE", "REQUEST_CHANGES":
	default:
		return "", errors.New(`event is COMMENT, APPROVE or REQUEST_CHANGES`)
	}
	if !ts.CanFetchGitHub() {
		return "", errors.New("this page isn't a pull request on GitHub")
	}
	type reply struct {
		thread, body string
		resolve      bool
	}
	type opening struct {
		thread string
		input  map[string]any
	}
	var replies []reply
	var threads []opening
	bodies := []string{}
	posted := []string{}
	ts.mu.Lock()
	for _, item := range items {
		t := ts.findLocked(item.Thread)
		if t == nil || t.Draft == nil || t.Draft.Body != item.Body || t.Draft.Resolve != item.Resolve {
			ts.mu.Unlock()
			return "", fmt.Errorf("the draft in thread %s changed since the review was shown; look at it again", item.Thread)
		}
		posted = append(posted, t.ID)
		switch {
		case t.GitHub != nil && t.GitHub.ID != conversationID:
			replies = append(replies, reply{t.GitHub.ID, t.Draft.Body, t.Draft.Resolve})
		case t.Path == "":
			bodies = append(bodies, t.Draft.Body)
		default:
			if t.Moved {
				ts.mu.Unlock()
				return "", fmt.Errorf("the code that the draft at %s is about has changed since it was written", t.Where())
			}
			if t.Line > 0 && !ts.inDiffLocked(t.Path, t.Side, t.Line) || t.Start > 0 && !ts.inDiffLocked(t.Path, t.Side, t.Start) {
				ts.mu.Unlock()
				return "", fmt.Errorf("%s isn't part of the diff, and GitHub takes comments only on lines it shows", t.Where())
			}
			side := "RIGHT"
			if t.Side == "old" {
				side = "LEFT"
			}
			input := map[string]any{"path": t.Path, "body": t.Draft.Body}
			if t.Line > 0 {
				input["subjectType"], input["line"], input["side"] = "LINE", t.Line, side
				if t.Start > 0 {
					input["startLine"], input["startSide"] = t.Start, side
				}
			} else {
				input["subjectType"] = "FILE"
			}
			threads = append(threads, opening{t.ID, input})
		}
	}
	s := ts.source
	head := ""
	if s.HeadMode == "commit" {
		head = s.Head
	}
	ts.mu.Unlock()
	if summary = strings.TrimSpace(summary); summary != "" {
		bodies = append(bodies, summary)
	}
	body := strings.Join(bodies, "\n\n")
	if len(threads) == 0 && len(replies) == 0 && body == "" && event != "APPROVE" {
		return "", errors.New("there's nothing to post: write a comment or a summary first")
	}
	cwd := ""
	if s.Repo != nil {
		cwd = s.Repo.Root
	}
	owner, name, number := s.Github[0], s.Github[1], asInt(s.PR["number"])
	data, err := GitHubGraphQL(cwd, pendingQuery, map[string]any{"owner": owner, "name": name, "number": number})
	if err != nil {
		return "", err
	}
	pr := asMap(asMap(data["repository"])["pullRequest"])
	review, started := "", false
	if pending := asSlice(asMap(pr["pending"])["nodes"]); len(pending) > 0 {
		review = asString(asMap(pending[0])["id"])
	} else {
		input := map[string]any{"pullRequestId": asString(pr["id"])}
		if head != "" {
			input["commitOID"] = head
		}
		got, err := GitHubGraphQL(cwd, `mutation($input: AddPullRequestReviewInput!) { addPullRequestReview(input: $input) { pullRequestReview { id } } }`, map[string]any{"input": input})
		if err != nil {
			return "", err
		}
		review, started = asString(asMap(asMap(got["addPullRequestReview"])["pullRequestReview"])["id"]), true
	}
	added, onGitHub := []string{}, map[string]string{}
	takeBack := func(err error) (string, error) {
		if started {
			_, _ = GitHubGraphQL(cwd, `mutation($input: DeletePullRequestReviewInput!) { deletePullRequestReview(input: $input) { clientMutationId } }`, map[string]any{"input": map[string]any{"pullRequestReviewId": review}})
			return "", err
		}
		// Their own pending review stays, without what this added to it.
		for _, id := range added {
			_, _ = GitHubGraphQL(cwd, `mutation($input: DeletePullRequestReviewCommentInput!) { deletePullRequestReviewComment(input: $input) { clientMutationId } }`, map[string]any{"input": map[string]any{"id": id}})
		}
		return "", err
	}
	for _, o := range threads {
		o.input["pullRequestReviewId"] = review
		got, err := GitHubGraphQL(cwd, `mutation($input: AddPullRequestReviewThreadInput!) { addPullRequestReviewThread(input: $input) { thread { id comments(first: 1) { nodes { id } } } } }`, map[string]any{"input": o.input})
		thread := asMap(asMap(got["addPullRequestReviewThread"])["thread"])
		if err == nil && thread == nil {
			// GitHub gives no error for a comment it leaves out, such as one at a line its own diff doesn't show.
			err = errors.New("GitHub didn't take it; its own diff may not show that line")
		}
		if err != nil {
			return takeBack(fmt.Errorf("the comment on %s couldn't be added: %w", asString(o.input["path"]), err))
		}
		onGitHub[o.thread] = asString(thread["id"])
		if first := asSlice(asMap(thread["comments"])["nodes"]); len(first) > 0 {
			added = append(added, asString(asMap(first[0])["id"]))
		}
	}
	for _, r := range replies {
		input := map[string]any{"pullRequestReviewId": review, "pullRequestReviewThreadId": r.thread, "body": r.body}
		got, err := GitHubGraphQL(cwd, `mutation($input: AddPullRequestReviewThreadReplyInput!) { addPullRequestReviewThreadReply(input: $input) { comment { id } } }`, map[string]any{"input": input})
		comment := asMap(asMap(got["addPullRequestReviewThreadReply"])["comment"])
		if err == nil && comment == nil {
			err = errors.New("GitHub didn't take it")
		}
		if err != nil {
			return takeBack(fmt.Errorf("a reply couldn't be added: %w", err))
		}
		added = append(added, asString(comment["id"]))
	}
	submit := map[string]any{"pullRequestReviewId": review, "event": event}
	if body != "" {
		submit["body"] = body
	}
	got, err := GitHubGraphQL(cwd, `mutation($input: SubmitPullRequestReviewInput!) { submitPullRequestReview(input: $input) { pullRequestReview { id url } } }`, map[string]any{"input": submit})
	if err != nil {
		return takeBack(err)
	}
	url := asString(asMap(asMap(got["submitPullRequestReview"])["pullRequestReview"])["url"])
	failed := 0
	for _, r := range replies {
		if r.resolve {
			if _, err := GitHubGraphQL(cwd, `mutation($input: ResolveReviewThreadInput!) { resolveReviewThread(input: $input) { thread { id } } }`, map[string]any{"input": map[string]any{"threadId": r.thread}}); err != nil {
				failed++
			}
		}
	}
	ts.mu.Lock()
	for _, id := range posted {
		if t := ts.findLocked(id); t != nil {
			t.Draft = nil
		}
	}
	ts.mu.Unlock()
	if err := ts.FetchGitHub(); err != nil {
		fmt.Fprintln(os.Stderr, "review-lens: posted, but GitHub couldn't be read again:", err)
	}
	ts.mu.Lock()
	// A thread the reader started, now posted, lives on as GitHub's: what review-lens held of it moves there.
	for _, id := range posted {
		t, g := ts.findLocked(id), ts.findGitHubLocked(onGitHub[id])
		if t != nil && t.GitHub == nil && g != nil {
			local := []*Entry{}
			for _, e := range t.Entries {
				if e.Kind != "comment" {
					local = append(local, e)
				}
			}
			g.Entries = append(g.Entries, local...)
			sort.SliceStable(g.Entries, func(i, j int) bool { return g.Entries[i].At < g.Entries[j].At })
			t.Entries = nil
		}
	}
	kept := ts.threads[:0]
	for _, t := range ts.threads {
		if t.GitHub != nil || t.local() {
			kept = append(kept, t)
		}
	}
	ts.threads = kept
	err = ts.saveLocked()
	ts.mu.Unlock()
	if err != nil {
		fmt.Fprintln(os.Stderr, "review-lens: couldn't save the threads:", err)
	}
	if failed > 0 {
		return url, fmt.Errorf("posted, but %d %s couldn't be resolved", failed, plural(failed, "thread"))
	}
	return url, nil
}
