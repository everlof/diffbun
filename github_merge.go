package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

// How the pull request stands, read through gh: its labels, whom it's assigned to, and whether it can be merged, with
// what stands in the way. Its branch's checks end and the branch it goes into moves without the pull request changing,
// so this is read with the checks as well as with the conversation. The reader can merge it from the page.

const pullQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    viewerPermission viewerDefaultMergeMethod mergeCommitAllowed squashMergeAllowed rebaseMergeAllowed
    pullRequest(number: $number) {
      id state isDraft updatedAt headRefOid baseRefName baseRef { target { oid } } mergedAt mergedBy { login }
      labels(first: 100) { nodes { name color description } }
      assignedActors(first: 100) { nodes { ... on User { login } ... on Bot { login } ... on Mannequin { login } ... on Organization { login } } }
      mergeable mergeStateStatus reviewDecision isMergeQueueEnabled viewerCanMergeAsAdmin autoMergeRequest { enabledAt }
      mergeTitle: viewerMergeHeadlineText(mergeType: MERGE) mergeBody: viewerMergeBodyText(mergeType: MERGE)
      squashTitle: viewerMergeHeadlineText(mergeType: SQUASH) squashBody: viewerMergeBodyText(mergeType: SQUASH)
    }
  }
}`

// What the rules of the branch ask for besides reviews. GitHub tells who may read which of them differently, so this is
// asked on its own, and an error leaves the reason out.
const rulesQuery = `query($owner: String!, $name: String!, $number: Int!, $threads: String, $checks: String) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      baseRef {
        branchProtectionRule { requiresConversationResolution }
        refUpdateRule { requiresConversationResolution }
        rules(first: 100) { nodes { parameters { ... on PullRequestParameters { requiredReviewThreadResolution } } } }
      }
      reviewThreads(first: 100, after: $threads) { pageInfo { hasNextPage endCursor } nodes { isResolved } }
      commits(last: 1) { nodes { commit { statusCheckRollup { contexts(first: 100, after: $checks) { pageInfo { hasNextPage endCursor } nodes {
        ... on CheckRun { databaseId name state: conclusion isRequired(pullRequestNumber: $number) }
        ... on StatusContext { name: context state isRequired(pullRequestNumber: $number) }
      } } } } } }
    }
  }
}`

const mergeMutation = `mutation($input: MergePullRequestInput!) { mergePullRequest(input: $input) { pullRequest { mergedAt mergedBy { login } } } }`

// PullWait is how long GitHub gets to work out whether a pull request merges cleanly before it's asked again, at first.
// Tests shorten it.
var PullWait = 2 * time.Second

// ConflictWait is how long GitHub's answer waits for the clone to name the files that conflict.
var ConflictWait = time.Second

type Label struct {
	Name  string `json:"name"`
	Color string `json:"color"`
	Note  string `json:"note,omitempty"`
}

// MergeWay is a way to merge, with the words GitHub proposes for its commit.
type MergeWay struct {
	Method string `json:"method"` // MERGE, SQUASH or REBASE
	Title  string `json:"title,omitempty"`
	Body   string `json:"body,omitempty"`
}

// Pull is how a pull request stands.
type Pull struct {
	State    string   `json:"state"` // OPEN, CLOSED or MERGED
	Draft    bool     `json:"draft,omitempty"`
	Base     string   `json:"base"` // the branch it goes into
	Labels   []Label  `json:"labels,omitempty"`
	Assigned []string `json:"assigned,omitempty"`
	MergedBy string   `json:"mergedBy,omitempty"`
	MergedAt float64  `json:"mergedAt,omitempty"`
	Moved    bool     `json:"moved,omitempty"` // it has commits that the page doesn't show

	// Whether an open one can be merged, in GitHub's words: CLEAN, UNSTABLE when a check that isn't required hasn't
	// passed, BLOCKED or BEHIND by the rules of the branch, DIRTY when it conflicts, UNKNOWN while GitHub works it out.
	Status    string     `json:"status,omitempty"`
	Decision  string     `json:"decision,omitempty"`  // of its reviews, where the rules ask for them
	Threads   bool       `json:"threads,omitempty"`   // the rules want every thread resolved, and some aren't
	Checks    []string   `json:"checks,omitempty"`    // that the rules want passed, and haven't
	Conflicts []string   `json:"conflicts,omitempty"` // the files it conflicts in, once the clone has told
	Queue     bool       `json:"queue,omitempty"`     // the branch takes changes through a merge queue
	Auto      bool       `json:"auto,omitempty"`      // GitHub merges it once it can
	Ways      []MergeWay `json:"ways,omitempty"`      // how the reader may merge it, the repository's own way first
	Anyway    bool       `json:"anyway,omitempty"`    // the reader may merge it although the rules aren't met

	Error string `json:"error,omitempty"` // why GitHub couldn't be read the last time

	id, updated, head, tip string    // when it last changed, its newest commit, and that of the branch it goes into
	asked                  time.Time // an answer to an earlier question doesn't replace a later one
}

// readPull asks GitHub how the pull request stands, and what the rules of its branch still ask for.
func readPull(cwd string, vars map[string]any) *Pull {
	p := &Pull{asked: time.Now()}
	rules := make(chan map[string]any, 1)
	go func() {
		data, _ := GitHubGraphQL(cwd, rulesQuery, vars)
		rules <- asMap(asMap(data["repository"])["pullRequest"])
	}()
	data, err := GitHubGraphQL(cwd, pullQuery, vars)
	missing := <-rules
	if err != nil {
		p.Error = err.Error()
		return p
	}
	repo := asMap(data["repository"])
	pr := asMap(repo["pullRequest"])
	p.id, p.updated, p.head, p.tip = asString(pr["id"]), asString(pr["updatedAt"]), asString(pr["headRefOid"]), asString(asMap(asMap(pr["baseRef"])["target"])["oid"])
	p.State, p.Draft, p.Base = asString(pr["state"]), asBool(pr["isDraft"]), asString(pr["baseRefName"])
	for _, node := range asSlice(asMap(pr["labels"])["nodes"]) {
		n := asMap(node)
		p.Labels = append(p.Labels, Label{Name: asString(n["name"]), Color: asString(n["color"]), Note: asString(n["description"])})
	}
	for _, node := range asSlice(asMap(pr["assignedActors"])["nodes"]) {
		p.Assigned = append(p.Assigned, ghLogin(node))
	}
	if p.State == "MERGED" {
		p.MergedBy, p.MergedAt = ghLogin(pr["mergedBy"]), ghTime(pr["mergedAt"])
	}
	if p.State != "OPEN" {
		return p
	}
	p.Status, p.Decision = asString(pr["mergeStateStatus"]), asString(pr["reviewDecision"])
	switch asString(pr["mergeable"]) {
	case "CONFLICTING":
		p.Status = "DIRTY"
	case "UNKNOWN":
		p.Status = "UNKNOWN"
	}
	if p.Status == "HAS_HOOKS" {
		p.Status = "CLEAN" // the server's own hooks have their say when it's merged
	}
	p.Queue, p.Auto = asBool(pr["isMergeQueueEnabled"]), pr["autoMergeRequest"] != nil
	p.Anyway = asBool(pr["viewerCanMergeAsAdmin"])
	if may := asString(repo["viewerPermission"]); may == "ADMIN" || may == "MAINTAIN" || may == "WRITE" {
		for _, way := range []struct {
			allowed string
			MergeWay
		}{
			{"mergeCommitAllowed", MergeWay{"MERGE", asString(pr["mergeTitle"]), asString(pr["mergeBody"])}},
			{"squashMergeAllowed", MergeWay{"SQUASH", asString(pr["squashTitle"]), asString(pr["squashBody"])}},
			{"rebaseMergeAllowed", MergeWay{Method: "REBASE"}},
		} {
			if !asBool(repo[way.allowed]) {
				continue
			}
			if way.Method == asString(repo["viewerDefaultMergeMethod"]) {
				p.Ways = slices.Insert(p.Ways, 0, way.MergeWay)
			} else {
				p.Ways = append(p.Ways, way.MergeWay)
			}
		}
	}
	if p.Status == "BLOCKED" || p.Status == "DIRTY" {
		p.rules(restOfRules(cwd, vars, missing))
	}
	return p
}

// restOfRules reads on from the first answer where there are more threads or checks than GitHub gives at once.
func restOfRules(cwd string, vars, first map[string]any) []map[string]any {
	pages, next := []map[string]any{first}, map[string]any{}
	maps.Copy(next, vars)
	for len(pages) < 10 {
		last, more := pages[len(pages)-1], false
		for name, list := range map[string]map[string]any{"threads": asMap(last["reviewThreads"]), "checks": checksOf(last)} {
			if info := asMap(list["pageInfo"]); asBool(info["hasNextPage"]) {
				next[name], more = asString(info["endCursor"]), true
			}
		}
		if !more {
			break
		}
		data, err := GitHubGraphQL(cwd, rulesQuery, next)
		if err != nil {
			break
		}
		pages = append(pages, asMap(asMap(data["repository"])["pullRequest"]))
	}
	return pages
}

// checksOf are those on the pull request's newest commit, as rulesQuery has them.
func checksOf(pr map[string]any) map[string]any {
	commits := asSlice(asMap(pr["commits"])["nodes"])
	if len(commits) == 0 {
		return nil
	}
	return asMap(asMap(asMap(asMap(commits[0])["commit"])["statusCheckRollup"])["contexts"])
}

// rules are what keeps the branch closed besides the reviews: threads that aren't resolved, and checks that haven't
// passed. A check that ran again counts by its newest run.
func (p *Pull) rules(pages []map[string]any) {
	base := asMap(pages[0]["baseRef"])
	resolve := asBool(asMap(base["branchProtectionRule"])["requiresConversationResolution"]) || asBool(asMap(base["refUpdateRule"])["requiresConversationResolution"])
	for _, node := range asSlice(asMap(base["rules"])["nodes"]) {
		resolve = resolve || asBool(asMap(asMap(node)["parameters"])["requiredReviewThreadResolution"])
	}
	newest, passed := map[string]float64{}, map[string]bool{}
	for _, pr := range pages {
		p.Threads = p.Threads || resolve && slices.ContainsFunc(asSlice(asMap(pr["reviewThreads"])["nodes"]), func(node any) bool { return !asBool(asMap(node)["isResolved"]) })
		for _, node := range asSlice(checksOf(pr)["nodes"]) {
			n := asMap(node)
			name, run := asString(n["name"]), asFloat(n["databaseId"])
			if _, again := newest[name]; !asBool(n["isRequired"]) || again && run < newest[name] {
				continue
			} else if !again {
				p.Checks = append(p.Checks, name)
			}
			newest[name], passed[name] = run, slices.Contains([]string{"SUCCESS", "NEUTRAL", "SKIPPED"}, asString(n["state"]))
		}
	}
	p.Checks = slices.DeleteFunc(p.Checks, func(name string) bool { return passed[name] })
}

// pageHead is the pull request's newest commit that the page shows.
func (ts *ThreadStore) pageHead() string {
	if ts.source.Head != "" {
		return ts.source.Head
	}
	return asString(ts.source.PR["headRefOid"]) // read as patches, without a clone
}

// Pull is how the pull request stood when GitHub was last read, nil before that.
func (ts *ThreadStore) Pull() *Pull { ts.mu.Lock(); defer ts.mu.Unlock(); return ts.pull }

// FetchPull asks GitHub again how the pull request stands.
func (ts *ThreadStore) FetchPull() *Pull {
	s, cwd := ts.source, ""
	if s.Repo != nil {
		cwd = s.Repo.Root
	}
	p := readPull(cwd, map[string]any{"owner": s.Github[0], "name": s.Github[1], "number": asInt(s.PR["number"])})
	ts.nameConflicts(p)
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return ts.keepPullLocked(p)
}

// keepPullLocked keeps the newest answer. When GitHub couldn't be read, what it said before stays, with the reason.
func (ts *ThreadStore) keepPullLocked(p *Pull) *Pull {
	old := ts.pull
	if p == nil || old != nil && p.asked.Before(old.asked) {
		return old
	}
	if p.Error != "" && old != nil {
		kept := *old
		kept.Error, kept.asked = p.Error, p.asked
		p = &kept
	}
	if p.Conflicts == nil && p.sameCommits(old) {
		p.Conflicts = old.Conflicts
	}
	p.Moved = p.head != "" && p.head != ts.pageHead()
	ts.pull = p
	return p
}

// sameCommits says whether the pull request would merge the same commits as when it was read before.
func (p *Pull) sameCommits(old *Pull) bool {
	return old != nil && old.tip == p.tip && old.head == p.head
}

// nameConflicts gives GitHub's answer the files that conflict before anyone sees it, when the clone can tell soon: the
// line that names them is longer, and would push the page down later. When it takes longer, FindConflicts has them.
func (ts *ThreadStore) nameConflicts(p *Pull) {
	if old := ts.Pull(); p == nil || p.Status != "DIRTY" || ts.source.Repo == nil || p.sameCommits(old) && old.Conflicts != nil {
		return
	}
	files := make(chan []string, 1)
	go func() { files <- ts.conflictsOf(p) }()
	select {
	case p.Conflicts = <-files:
	case <-time.After(ConflictWait):
	}
}

// FindConflicts finds the files the pull request conflicts in, when they aren't known yet. It says whether that is news.
func (ts *ThreadStore) FindConflicts() bool {
	p := ts.Pull()
	if p == nil || p.Status != "DIRTY" || p.Conflicts != nil || ts.source.Repo == nil {
		return false
	}
	files := ts.conflictsOf(p)
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if len(files) == 0 || !ts.pull.sameCommits(p) {
		return false
	}
	known := *ts.pull
	known.Conflicts = files
	ts.pull = &known
	return true
}

// conflictsOf asks the clone which files the pull request conflicts in. It fetches the commits that the clone lacks.
func (ts *ThreadStore) conflictsOf(p *Pull) []string {
	ts.trying.Lock()
	defer ts.trying.Unlock()
	s, missing := ts.source, []string{}
	if s.Repo.Commit(p.tip) == "" {
		missing = append(missing, "refs/heads/"+p.Base)
	}
	if s.Repo.Commit(p.head) == "" {
		missing = append(missing, fmt.Sprintf("refs/pull/%d/head", asInt(s.PR["number"])))
	}
	if len(missing) > 0 {
		// Only the commits: the clone's own branches and what it last fetched stay as they are.
		fetch := append([]string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--refmap=", s.Repo.RemoteFor(s.Github)}, missing...)
		_, _ = RunProcess(s.Repo.command(fetch), "", false, time.Minute)
	}
	return s.Repo.conflicts(p.tip, p.head)
}

// conflicts are the files that a merge of two commits leaves to a person, by merging them in the clone without touching
// its branches or its files. What git writes for it goes to a folder of its own.
func (r *Repo) conflicts(base, head string) []string {
	scratch, err := os.MkdirTemp("", "review-lens-merge-")
	if err != nil {
		return nil
	}
	defer os.RemoveAll(scratch)
	args := r.command([]string{"merge-tree", "--write-tree", "--name-only", "--no-messages", "-z", base, head})
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = append(os.Environ(), "GIT_OBJECT_DIRECTORY="+scratch, "GIT_ALTERNATE_OBJECT_DIRECTORIES="+r.OutUnchecked("rev-parse", "--path-format=absolute", "--git-path", "objects"))
	out, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 { // 0 for a clean merge
		return nil
	}
	// The merged tree, then the files.
	return strings.Split(strings.TrimRight(string(out), "\x00"), "\x00")[1:]
}

func (h *Hub) showPull() {
	p := h.Threads.Pull()
	h.Publish(map[string]any{"type": "pull", "pull": p})
	if p != nil {
		h.noticeHead(p.head, h.Threads.source.Head)
	}
}

// RefreshPull reads how the pull request stands and tells the pages.
func (h *Hub) RefreshPull() *Pull {
	p := h.Threads.FetchPull()
	h.showPull()
	go h.followPull()
	return p
}

// settled asks again, a few times, whether the pull request merges cleanly: GitHub only starts to work that out when
// it's asked.
func (h *Hub) settled(p *Pull, tries int) *Pull {
	for wait := PullWait; tries > 0 && p != nil && p.Status == "UNKNOWN"; wait, tries = 2*wait, tries-1 {
		select {
		case <-h.done:
			return p
		case <-time.After(wait):
		}
		p = h.Threads.FetchPull()
		h.showPull()
	}
	return p
}

// followPull finds out what takes longer: whether the pull request merges cleanly, and the files it conflicts in.
func (h *Hub) followPull() {
	if !h.following.CompareAndSwap(false, true) {
		return
	}
	defer h.following.Store(false)
	h.settled(h.Threads.Pull(), 5)
	if h.Threads.FindConflicts() {
		h.showPull()
	}
}

// Merging is a merge as the reader chose it, with how they saw the pull request stand.
type Merging struct {
	Method, Title, Body string
	Seen                Pull
}

// news says whether something stands in the way of merging that wasn't there when the reader looked.
func (p *Pull) news(seen Pull) bool {
	return p.Status != "CLEAN" && (p.Status != seen.Status || p.Decision != seen.Decision && p.Decision != "APPROVED" || p.Threads && !seen.Threads ||
		slices.ContainsFunc(p.Checks, func(name string) bool { return !slices.Contains(seen.Checks, name) }))
}

// refuses says why the pull request can't be merged as the reader chose, or shouldn't be before they look again.
func (p *Pull) refuses(m Merging) error {
	switch {
	case p.Error != "":
		return errors.New(p.Error)
	case p.State == "MERGED":
		return fmt.Errorf("@%s has merged it already", p.MergedBy)
	case p.State != "OPEN":
		return errors.New("the pull request is closed")
	case p.Moved:
		return errors.New("the pull request has new commits that this page doesn't show: update the page, and look at them first")
	case p.Draft:
		return errors.New("the pull request is a draft")
	case p.Status == "DIRTY":
		return fmt.Errorf("it conflicts with %s", p.Base)
	case p.Status == "UNKNOWN":
		return errors.New("GitHub is still working out whether it merges cleanly; try again in a moment")
	case p.Queue:
		return fmt.Errorf("changes to %s go through its merge queue, on GitHub", p.Base)
	case !slices.ContainsFunc(p.Ways, func(way MergeWay) bool { return way.Method == m.Method }):
		return errors.New("GitHub doesn't let you merge it this way")
	case (p.Status == "BLOCKED" || p.Status == "BEHIND") && !p.Anyway:
		return fmt.Errorf("the rules of %s aren't met", p.Base)
	case p.news(m.Seen):
		return errors.New("something new stands in the way since you looked")
	}
	return nil
}

// Merge merges the pull request on GitHub as the reader chose. GitHub merges without a word for someone who may go
// around the rules of the branch, so how it stands is read first: it has to be as the reader saw it, with the commits
// they saw. Only the reader merges; an agent has no way to.
func (h *Hub) Merge(m Merging) error {
	ts := h.Threads
	if !ts.CanFetchGitHub() {
		return errors.New("this page isn't a pull request on GitHub")
	}
	h.Publish(map[string]any{"type": "busy", "text": "Merging on GitHub"})
	defer h.Publish(map[string]any{"type": "busy", "text": ""})
	p := h.settled(h.RefreshPull(), 2)
	if err := p.refuses(m); err != nil {
		return err
	}
	input := map[string]any{"pullRequestId": p.id, "expectedHeadOid": p.head, "mergeMethod": m.Method}
	if m.Method != "REBASE" {
		input["commitHeadline"], input["commitBody"] = m.Title, m.Body
	}
	cwd := ""
	if ts.source.Repo != nil {
		cwd = ts.source.Repo.Root
	}
	done, err := GitHubGraphQL(cwd, mergeMutation, map[string]any{"input": input})
	if err == nil {
		pr := asMap(asMap(done["mergePullRequest"])["pullRequest"])
		ts.mu.Lock()
		ts.keepPullLocked(&Pull{State: "MERGED", Base: p.Base, Labels: p.Labels, Assigned: p.Assigned, MergedBy: ghLogin(pr["mergedBy"]), MergedAt: ghTime(pr["mergedAt"]), head: p.head, tip: p.tip, asked: time.Now()})
		ts.mu.Unlock()
		h.showPull()
	} else if h.RefreshPull().State != "MERGED" { // when only the answer got lost, it's merged all the same
		return err
	}
	h.Post("lens", fmt.Sprintf("You merged the pull request into %s on GitHub: %s", p.Base, asString(ts.source.PR["url"])), nil)
	return nil
}
