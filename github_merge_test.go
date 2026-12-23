package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// pullStandIn answers for GitHub until the test ends: a pull request that the test changes as it goes. It's merged only
// here.
type pullStandIn struct {
	mu              sync.Mutex
	repo, pr, rules map[string]any
	rest            map[string]any // of the rules' threads and checks, past the first answer
	reads           int
	merges          []map[string]any
	lost, fail      error // what the answer to a merge, or to any question, is instead
}

func standInPull(t *testing.T) *pullStandIn {
	t.Helper()
	g := &pullStandIn{
		repo: map[string]any{"viewerPermission": "WRITE", "viewerDefaultMergeMethod": "SQUASH", "mergeCommitAllowed": true, "squashMergeAllowed": true, "rebaseMergeAllowed": true},
		pr: map[string]any{"id": "PR_7", "state": "OPEN", "updatedAt": "t", "headRefOid": "abc", "baseRefName": "main", "baseRef": map[string]any{"target": map[string]any{"oid": "tip"}},
			"mergeable": "MERGEABLE", "mergeStateStatus": "CLEAN", "mergeTitle": "Merge pull request #7", "mergeBody": "Retry", "squashTitle": "Retry (#7)", "squashBody": "* one\n* two"},
	}
	old := GitHubGraphQL
	t.Cleanup(func() { GitHubGraphQL = old })
	GitHubGraphQL = func(cwd, query string, vars map[string]any) (map[string]any, error) {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.fail != nil {
			return nil, g.fail
		}
		repo, pr := map[string]any{}, map[string]any{"id": "PR_7"}
		switch {
		case strings.HasPrefix(query, "mutation"):
			g.merges = append(g.merges, asMap(vars["input"]))
			if g.lost == nil || g.lost.Error() != "refused" {
				g.pr["state"], g.pr["mergedBy"], g.pr["mergedAt"] = "MERGED", map[string]any{"login": "carol"}, "2026-12-03T10:00:00Z"
			}
			return map[string]any{"mergePullRequest": map[string]any{"pullRequest": g.pr}}, g.lost
		case strings.Contains(query, "mergeStateStatus"):
			g.reads++
			repo, pr = maps.Clone(g.repo), maps.Clone(g.pr)
		case strings.Contains(query, "requiresConversationResolution"):
			pr = g.rules
			if vars["threads"] == "t1" && vars["checks"] == "c1" {
				pr = g.rest
			}
		}
		repo["pullRequest"] = pr
		return map[string]any{"repository": repo}, nil
	}
	return g
}

func (g *pullStandIn) set(values map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	maps.Copy(g.pr, values)
}

func (g *pullStandIn) merged() []map[string]any { g.mu.Lock(); defer g.mu.Unlock(); return g.merges }

func parsed(t *testing.T, raw string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestPullTellsHowItStands(t *testing.T) {
	g := standInPull(t)
	g.set(parsed(t, `{"labels":{"nodes":[{"name":"bug","color":"d73a4a","description":"Something isn't working"},{"name":"ui","color":"0075ca","description":null}]},
		"assignedActors":{"nodes":[{"login":"bob"},{"login":"copilot"}]},"autoMergeRequest":{"enabledAt":"2026-12-01T10:00:00Z"},"reviewDecision":"APPROVED"}`))
	ways := func(p *Pull) string {
		said := []string{}
		for _, way := range p.Ways {
			said = append(said, fmt.Sprintf("%s %q %q", way.Method, way.Title, way.Body))
		}
		return strings.Join(said, ", ")
	}
	p := readPull("", nil)
	if p.State != "OPEN" || p.Base != "main" || p.Status != "CLEAN" || p.Decision != "APPROVED" || !p.Auto || p.Queue || p.Anyway || p.Error != "" {
		t.Fatalf("%+v", p)
	}
	if !slices.Equal(p.Labels, []Label{{"bug", "d73a4a", "Something isn't working"}, {"ui", "0075ca", ""}}) || !slices.Equal(p.Assigned, []string{"bob", "copilot"}) {
		t.Fatalf("labels and whom it's assigned to: %+v %v", p.Labels, p.Assigned)
	}
	if got := ways(p); got != `SQUASH "Retry (#7)" "* one\n* two", MERGE "Merge pull request #7" "Retry", REBASE "" ""` {
		t.Fatalf("the repository's own way comes first: %s", got)
	}
	for _, tc := range []struct {
		name      string
		repo, pr  map[string]any
		ways      int
		status    string
		mergeable string
	}{
		{"one way only", map[string]any{"mergeCommitAllowed": false, "rebaseMergeAllowed": false}, nil, 1, "CLEAN", "MERGEABLE"},
		{"a reader who can't write", map[string]any{"viewerPermission": "TRIAGE"}, nil, 0, "CLEAN", "MERGEABLE"},
		{"conflicts behind a rule", nil, map[string]any{"mergeStateStatus": "BLOCKED"}, 3, "DIRTY", "CONFLICTING"},
		{"not worked out yet", nil, map[string]any{"mergeStateStatus": "BLOCKED"}, 3, "UNKNOWN", "UNKNOWN"},
		{"the server's hooks", nil, map[string]any{"mergeStateStatus": "HAS_HOOKS"}, 3, "CLEAN", "MERGEABLE"},
		{"closed", nil, map[string]any{"state": "CLOSED"}, 0, "", "MERGEABLE"},
	} {
		g := standInPull(t)
		maps.Copy(g.repo, tc.repo)
		g.set(tc.pr)
		g.set(map[string]any{"mergeable": tc.mergeable})
		if p := readPull("", nil); len(p.Ways) != tc.ways || p.Status != tc.status {
			t.Errorf("%s: %+v", tc.name, p)
		}
	}
}

func TestPullNamesWhatTheRulesAskFor(t *testing.T) {
	g := standInPull(t)
	g.set(map[string]any{"mergeStateStatus": "BLOCKED"})
	threads := `"reviewThreads":{"nodes":[{"isResolved":true},{"isResolved":false}]}`
	check := func(id int, name, state string, required bool) string {
		return fmt.Sprintf(`{"databaseId":%d,"name":%q,"state":%s,"isRequired":%t}`, id, name, state, required)
	}
	// The unit tests failed and ran again; nobody waits for lint.
	checks := strings.Join([]string{check(1, "unit", `"FAILURE"`, true), check(4, "unit", `"SUCCESS"`, true), check(3, "unit", `"FAILURE"`, true), check(2, "ui", `null`, true),
		check(5, "lint", `"FAILURE"`, false), `{"name":"deploy/preview","state":"PENDING","isRequired":true}`, check(6, "docs", `"SKIPPED"`, true)}, ",")
	for _, tc := range []struct {
		name, rules string
		threads     bool
		checks      []string
	}{
		{"nothing to read", `{}`, false, nil},
		{"threads that nobody has to resolve", `{` + threads + `}`, false, nil},
		{"a protected branch", `{"baseRef":{"branchProtectionRule":{"requiresConversationResolution":true}},` + threads + `}`, true, nil},
		{"as someone who can't read its settings", `{"baseRef":{"branchProtectionRule":null,"refUpdateRule":{"requiresConversationResolution":true}},` + threads + `}`, true, nil},
		{"a ruleset", `{"baseRef":{"rules":{"nodes":[{"parameters":{}},{"parameters":{"requiredReviewThreadResolution":true}}]}},` + threads + `}`, true, nil},
		{"all resolved", `{"baseRef":{"refUpdateRule":{"requiresConversationResolution":true}},"reviewThreads":{"nodes":[{"isResolved":true}]}}`, false, nil},
		{"checks", `{"commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"nodes":[` + checks + `]}}}}]}}`, false, []string{"ui", "deploy/preview"}},
	} {
		g.rules = parsed(t, tc.rules)
		if p := readPull("", nil); p.Threads != tc.threads || !slices.Equal(p.Checks, tc.checks) {
			t.Errorf("%s: %v %v", tc.name, p.Threads, p.Checks)
		}
	}
	g.set(map[string]any{"mergeable": "CONFLICTING"})
	if p := readPull("", nil); len(p.Checks) != 2 {
		t.Errorf("the rules hold for one with conflicts too: %v", p.Checks)
	}
	// With more than GitHub gives at once, a check's newest run and the open thread can be in the rest.
	contexts := func(page, nodes string) string {
		return `"commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{` + page + `"nodes":[` + nodes + `]}}}}]}`
	}
	g.rules = parsed(t, `{"baseRef":{"refUpdateRule":{"requiresConversationResolution":true}},"reviewThreads":{"pageInfo":{"hasNextPage":true,"endCursor":"t1"},"nodes":[{"isResolved":true}]},`+
		contexts(`"pageInfo":{"hasNextPage":true,"endCursor":"c1"},`, check(1, "unit", `"FAILURE"`, true))+`}`)
	g.rest = parsed(t, `{"reviewThreads":{"nodes":[{"isResolved":false}]},`+contexts("", check(4, "unit", `"SUCCESS"`, true)+","+check(2, "ui", `null`, true))+`}`)
	if p := readPull("", nil); !p.Threads || !slices.Equal(p.Checks, []string{"ui"}) {
		t.Errorf("past the first hundred: %v %v", p.Threads, p.Checks)
	}
	g.set(map[string]any{"mergeable": "MERGEABLE", "mergeStateStatus": "UNSTABLE"})
	if p := readPull("", nil); len(p.Checks) != 0 {
		t.Errorf("nothing is required of one that isn't blocked: %v", p.Checks)
	}
}

func TestPullKeepsTheNewestAnswer(t *testing.T) {
	g := standInPull(t)
	ts := reviewersStore(t)
	ts.source.PR["headRefOid"] = "abc"
	early := readPull("", nil)
	g.set(map[string]any{"mergeStateStatus": "BLOCKED"})
	ts.FetchPull()
	ts.MergeGitHub(&GHConversation{Pull: early})
	if p := ts.Pull(); p.Status != "BLOCKED" || p.Moved {
		t.Fatalf("an answer to an earlier question came later: %+v", p)
	}
	g.fail = errors.New("GitHub: something went wrong")
	if p := ts.FetchPull(); p.Status != "BLOCKED" || p.Error != g.fail.Error() {
		t.Fatalf("what is known stays, with why it's old: %+v", p)
	}
	g.fail = nil
	g.set(map[string]any{"headRefOid": "def"})
	if p := ts.FetchPull(); !p.Moved || p.Error != "" {
		t.Fatalf("it has commits that the page doesn't show: %+v", p)
	}
}

// The files a pull request conflicts in come from the clone, which fetches the commits it lacks and is left as it was.
func TestConflictsComeFromTheClone(t *testing.T) {
	origin := sourceFixture(t)
	write := func(message string, files map[string]string) string {
		for path, text := range files {
			sourceWrite(t, origin, path, text)
		}
		sourceGit(t, origin, "add", "-A")
		sourceGit(t, origin, "commit", "-q", "-m", message)
		return sourceGit(t, origin, "rev-parse", "HEAD")
	}
	sourceGit(t, origin, "checkout", "-q", "main")
	write("Both", map[string]string{"å b.txt": "one\n", "src/c.txt": "one\n", "quiet.txt": "one\n"})
	root := t.TempDir()
	sourceGit(t, root, "clone", "-q", origin, ".")
	sourceGit(t, origin, "checkout", "-q", "-b", "change")
	head := write("Change", map[string]string{"å b.txt": "two\n", "src/c.txt": "two\n", "quiet.txt": "two\n"})
	sourceGit(t, origin, "update-ref", "refs/pull/7/head", head)
	sourceGit(t, origin, "checkout", "-q", "main")
	tip := write("Main", map[string]string{"å b.txt": "three\n", "src/c.txt": "three\n"})

	repo, err := NewRepo(root)
	if err != nil {
		t.Fatal(err)
	}
	g := standInPull(t)
	g.set(map[string]any{"mergeable": "CONFLICTING", "headRefOid": head, "baseRef": map[string]any{"target": map[string]any{"oid": tip}}})
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	wait := ConflictWait
	defer func() { ConflictWait = wait }()
	ConflictWait = time.Minute
	ts := NewThreadStore(&Source{Key: "pr:7", HeadMode: "patch", Repo: repo, PR: map[string]any{"number": 7.0, "headRefOid": head}, Github: []string{"acme", "app"}}, threadFiles())
	left := func() string {
		heads, _ := filepath.Glob(filepath.Join(root, ".git", "*_HEAD"))
		return sourceGit(t, root, "for-each-ref") + sourceGit(t, root, "status", "--porcelain") + strings.Join(heads, "\n")
	}
	before := left()
	if ts.FetchPull(); !slices.Equal(ts.Pull().Conflicts, []string{"src/c.txt", "å b.txt"}) {
		t.Fatalf("%q", ts.Pull().Conflicts)
	}
	if after := left(); after != before {
		t.Fatalf("the clone's branches and files stay as they are:\n%s\n%s", before, after)
	}
	ts.trying.Lock() // asking the clone again would take until the wait is over
	asked := time.Now()
	if ts.FetchPull(); len(ts.Pull().Conflicts) != 2 || time.Since(asked) >= ConflictWait {
		t.Fatal("the files stay known while both sides stay the same")
	}
	ts.trying.Unlock()
	// Another clone, which has both commits from the start, so all that could add to it is the trial merge.
	other := t.TempDir()
	sourceGit(t, other, "clone", "-q", origin, ".")
	sourceGit(t, other, "fetch", "-q", "origin", "refs/pull/7/head")
	clone, err := NewRepo(other)
	if err != nil {
		t.Fatal(err)
	}
	objects := sourceGit(t, other, "count-objects", "-v")
	if files := clone.conflicts(tip, head); len(files) != 2 || sourceGit(t, other, "count-objects", "-v") != objects {
		t.Fatalf("the trial merge leaves nothing in the clone: %q", files)
	}
	// Pages hear them with the rest of what GitHub said, also one that opens just then, so the line that names them
	// doesn't grow. With a slow clone the rest shows first.
	for wait, files := range map[time.Duration]int{time.Minute: 2, 0: 0} {
		ConflictWait = wait
		late := NewThreadStore(&Source{Key: "pr:7", HeadMode: "patch", Repo: clone, PR: ts.source.PR, Github: ts.source.Github}, threadFiles())
		if err := late.FetchGitHub(); err != nil || len(late.Pull().Conflicts) != files {
			t.Fatalf("waiting %v: %q, %v", wait, late.Pull().Conflicts, err)
		}
		if news := late.FindConflicts(); news != (files == 0) || len(late.Pull().Conflicts) != 2 {
			t.Fatalf("waiting %v: %v, %q", wait, news, late.Pull().Conflicts)
		}
	}
	ConflictWait = time.Minute
	// The author pushes while the clone is at it: what it finds is about the commits before.
	pushed := &ThreadStore{source: &Source{Repo: clone, PR: ts.source.PR, Github: ts.source.Github}, pull: &Pull{Status: "DIRTY", Base: "main", tip: tip, head: head}}
	pushed.trying.Lock()
	news := make(chan bool)
	go func() { news <- pushed.FindConflicts() }()
	time.Sleep(50 * time.Millisecond)
	pushed.mu.Lock()
	pushed.pull = &Pull{Status: "DIRTY", Base: "main", tip: tip, head: "newer"}
	pushed.mu.Unlock()
	pushed.trying.Unlock()
	if <-news || pushed.Pull().Conflicts != nil {
		t.Fatalf("the files of other commits: %q", pushed.Pull().Conflicts)
	}
	merged := write("Take theirs", map[string]string{"å b.txt": "two\n", "src/c.txt": "two\n"})
	g.set(map[string]any{"baseRef": map[string]any{"target": map[string]any{"oid": merged}}})
	if ts.FetchPull(); ts.Pull().Conflicts != nil || ts.FindConflicts() {
		t.Fatalf("main moved on and nothing conflicts any more: %q", ts.Pull().Conflicts)
	}
}

// pullHub is a page of the stand-in's pull request.
func pullHub(t *testing.T) *Hub {
	t.Helper()
	old := PullWait
	PullWait = 5 * time.Millisecond
	h := checksHub(t)
	t.Cleanup(func() {
		h.Close()
		for !h.following.CompareAndSwap(false, true) {
			time.Sleep(time.Millisecond)
		}
		PullWait = old
	})
	return h
}

func TestPagesHearWhetherItMergesOnceGitHubKnows(t *testing.T) {
	g := standInPull(t)
	g.set(map[string]any{"mergeable": "UNKNOWN", "mergeStateStatus": "UNKNOWN"})
	h := pullHub(t)
	q, hello := h.Subscribe()
	defer h.Unsubscribe(q)
	if p, ok := hello["pull"].(*Pull); !ok || p != nil {
		t.Fatalf("nothing is known yet: %v", hello["pull"])
	}
	if err := h.RefreshGitHub(); err != nil {
		t.Fatal(err)
	}
	deadline, said := time.After(5*time.Second), []string{}
	for !slices.Contains(said, "CLEAN") {
		select {
		case raw := <-q:
			if ev := parsed(t, string(raw)); ev["type"] == "pull" {
				said = append(said, asString(asMap(ev["pull"])["status"]))
				if len(said) == 2 {
					g.set(map[string]any{"mergeable": "MERGEABLE", "mergeStateStatus": "CLEAN"})
				}
			}
		case <-deadline:
			t.Fatalf("it's asked again until GitHub knows: %v", said)
		}
	}
	if said[0] != "UNKNOWN" {
		t.Fatal(said)
	}
	if _, hello := h.Subscribe(); hello["pull"].(*Pull).Status != "CLEAN" {
		t.Fatalf("a page that opens later has it at once: %+v", hello["pull"])
	}
}

func TestReaderMerges(t *testing.T) {
	g := standInPull(t)
	g.set(parsed(t, `{"labels":{"nodes":[{"name":"bug","color":"d73a4a"}]}}`))
	h := pullHub(t)
	if err := h.Merge(Merging{Method: "SQUASH", Title: "Retry once (#7)", Body: "Because.", Seen: Pull{Status: "CLEAN"}}); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"pullRequestId": "PR_7", "expectedHeadOid": "abc", "mergeMethod": "SQUASH", "commitHeadline": "Retry once (#7)", "commitBody": "Because."}
	if got := g.merged(); len(got) != 1 || !maps.Equal(got[0], want) {
		t.Fatalf("%v", got)
	}
	if p := h.Threads.Pull(); p.State != "MERGED" || p.MergedBy != "carol" || p.MergedAt == 0 || p.Ways != nil || p.Base != "main" || len(p.Labels) != 1 || p.Moved {
		t.Fatalf("the page hears that it's merged: %+v", p)
	}
	if said := h.History(1); len(said) != 1 || !strings.Contains(asString(said[0]["text"]), "You merged the pull request into main") {
		t.Fatalf("and so does the chat: %v", said)
	}
	if err := h.Merge(Merging{Method: "SQUASH"}); err == nil || err.Error() != "@carol has merged it already" || len(g.merged()) != 1 {
		t.Fatal("once only:", err)
	}
}

func TestMergeGoesByWhatTheReaderSaw(t *testing.T) {
	blocked := map[string]any{"mergeStateStatus": "BLOCKED", "reviewDecision": "REVIEW_REQUIRED", "viewerCanMergeAsAdmin": true}
	needs := Pull{Status: "BLOCKED", Decision: "REVIEW_REQUIRED"}
	talks := `{"baseRef":{"refUpdateRule":{"requiresConversationResolution":true}},"reviewThreads":{"nodes":[{"isResolved":false}]}}`
	waits := `{"commits":{"nodes":[{"commit":{"statusCheckRollup":{"contexts":{"nodes":[{"name":"ui","state":"PENDING","isRequired":true}]}}}}]}}`
	for _, tc := range []struct {
		name  string
		pr    map[string]any
		rules string
		m     Merging
		says  string // why not, or nothing when it's merged
	}{
		{"ready", nil, "", Merging{Method: "MERGE", Seen: Pull{Status: "CLEAN"}}, ""},
		{"ready by now", nil, "", Merging{Method: "MERGE", Seen: needs}, ""},
		{"around the rules", blocked, "", Merging{Method: "MERGE", Seen: needs}, ""},
		{"approved by now", map[string]any{"mergeStateStatus": "BLOCKED", "reviewDecision": "APPROVED", "viewerCanMergeAsAdmin": true}, "", Merging{Method: "MERGE", Seen: needs}, ""},
		{"a check failed", map[string]any{"mergeStateStatus": "UNSTABLE"}, "", Merging{Method: "MERGE", Seen: Pull{Status: "UNSTABLE"}}, ""},
		{"a check failed since", map[string]any{"mergeStateStatus": "UNSTABLE"}, "", Merging{Method: "MERGE", Seen: Pull{Status: "CLEAN"}}, "since you looked"},
		{"changes requested since", map[string]any{"mergeStateStatus": "BLOCKED", "reviewDecision": "CHANGES_REQUESTED", "viewerCanMergeAsAdmin": true}, "", Merging{Method: "MERGE", Seen: needs}, "since you looked"},
		{"a required check failed since", blocked, waits, Merging{Method: "MERGE", Seen: needs}, "since you looked"},
		{"a thread opened since", blocked, talks, Merging{Method: "MERGE", Seen: needs}, "since you looked"},
		{"an open thread as seen", blocked, talks, Merging{Method: "MERGE", Seen: Pull{Status: "BLOCKED", Decision: "REVIEW_REQUIRED", Threads: true}}, ""},
		{"a required check as seen", blocked, waits, Merging{Method: "MERGE", Seen: Pull{Status: "BLOCKED", Decision: "REVIEW_REQUIRED", Checks: []string{"ui", "unit"}}}, ""},
		{"the rules hold", map[string]any{"mergeStateStatus": "BLOCKED", "reviewDecision": "REVIEW_REQUIRED"}, "", Merging{Method: "MERGE", Seen: needs}, "the rules of main aren't met"},
		{"behind", map[string]any{"mergeStateStatus": "BEHIND"}, "", Merging{Method: "MERGE", Seen: Pull{Status: "BEHIND"}}, "the rules of main aren't met"},
		{"new commits", map[string]any{"headRefOid": "def"}, "", Merging{Method: "MERGE", Seen: Pull{Status: "CLEAN"}}, "new commits"},
		{"a draft", map[string]any{"isDraft": true}, "", Merging{Method: "MERGE", Seen: Pull{Status: "CLEAN"}}, "draft"},
		{"closed", map[string]any{"state": "CLOSED"}, "", Merging{Method: "MERGE", Seen: Pull{Status: "CLEAN"}}, "closed"},
		{"conflicts", map[string]any{"mergeable": "CONFLICTING"}, "", Merging{Method: "MERGE", Seen: Pull{Status: "DIRTY"}}, "conflicts with main"},
		{"not known yet", map[string]any{"mergeable": "UNKNOWN"}, "", Merging{Method: "MERGE", Seen: Pull{Status: "UNKNOWN"}}, "working out"},
		{"a merge queue", map[string]any{"isMergeQueueEnabled": true}, "", Merging{Method: "MERGE", Seen: Pull{Status: "CLEAN"}}, "merge queue"},
		{"no such way", nil, "", Merging{Method: "FAST", Seen: Pull{Status: "CLEAN"}}, "doesn't let you"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := standInPull(t)
			g.set(tc.pr)
			if tc.rules != "" {
				g.rules = parsed(t, tc.rules)
			}
			err := pullHub(t).Merge(tc.m)
			if tc.says == "" && (err != nil || len(g.merged()) != 1) {
				t.Fatalf("%v, merged %v", err, g.merged())
			}
			if tc.says != "" && (err == nil || !strings.Contains(err.Error(), tc.says) || len(g.merged()) != 0) {
				t.Fatalf("%v, merged %v", err, g.merged())
			}
		})
	}
	g := standInPull(t)
	g.fail = errors.New("gh isn't signed in to GitHub (gh auth login)")
	if err := pullHub(t).Merge(Merging{Method: "MERGE"}); !errors.Is(err, g.fail) && (err == nil || err.Error() != g.fail.Error()) {
		t.Fatalf("nothing is merged unseen: %v", err)
	}
}

// Right after its branch moved, GitHub has to work out again whether the pull request merges cleanly.
func TestMergeWaitsUntilGitHubKnows(t *testing.T) {
	g := standInPull(t)
	g.set(map[string]any{"mergeable": "UNKNOWN", "mergeStateStatus": "UNKNOWN"})
	h := pullHub(t)
	PullWait = 100 * time.Millisecond
	done := make(chan error, 1)
	go func() { done <- h.Merge(Merging{Method: "MERGE", Seen: Pull{Status: "CLEAN"}}) }()
	for p := h.Threads.Pull(); p == nil || p.Status != "UNKNOWN"; p = h.Threads.Pull() {
		time.Sleep(time.Millisecond)
	}
	g.set(map[string]any{"mergeable": "MERGEABLE", "mergeStateStatus": "CLEAN"})
	if err := <-done; err != nil || len(g.merged()) != 1 {
		t.Fatal(err, g.merged())
	}
}

func TestMergeThatFails(t *testing.T) {
	t.Run("only the answer got lost", func(t *testing.T) {
		g := standInPull(t)
		g.lost = errors.New("gh failed: connection reset")
		if err := pullHub(t).Merge(Merging{Method: "REBASE", Title: "Unused", Seen: Pull{Status: "CLEAN"}}); err != nil {
			t.Fatal("GitHub has it merged all the same:", err)
		}
		if got := g.merged(); len(got) != 1 || got[0]["commitHeadline"] != nil || got[0]["mergeMethod"] != "REBASE" {
			t.Fatalf("a rebase writes no commit of its own: %v", got)
		}
	})
	t.Run("GitHub refuses", func(t *testing.T) {
		g := standInPull(t)
		g.lost = errors.New("refused")
		if err := pullHub(t).Merge(Merging{Method: "MERGE", Seen: Pull{Status: "CLEAN"}}); err == nil || err.Error() != "refused" {
			t.Fatal(err)
		}
	})
}

// Only the reader merges, on the computer that serves the page: not who sees it through a proxy, and no agent.
func TestOnlyTheReaderMerges(t *testing.T) {
	g := standInPull(t)
	old := PullWait
	PullWait = time.Millisecond
	t.Cleanup(func() { PullWait = old })
	body := `{"op":"merge","method":"SQUASH","title":"Retry (#7)","body":"","seen":{"status":"CLEAN"}}`
	served := func(origin string) *LensServer {
		s := testServer(t, origin)
		s.Hub.Threads = NewThreadStore(&Source{Key: "pr:7", HeadMode: "patch", PR: map[string]any{"number": 7.0, "headRefOid": "abc"}, Github: []string{"acme", "app"}}, threadFiles())
		return s
	}
	shared := served("https://review.example.ts.net")
	if w := serverRequest(t, shared, "POST", "/api/thread", body, map[string]string{"Host": "review.example.ts.net", "X-Lens-Token": shared.Hub.PageToken}); w.Code != 403 {
		t.Fatal("a shared page:", w.Code, w.Body)
	}
	s := served("")
	for name, headers := range map[string]map[string]string{
		"a guest": {"X-Lens-Token": s.Hub.PageToken, "Tailscale-User-Login": "person@example.com"},
		"nobody":  {},
		"agent":   {"Authorization": "Bearer " + s.Hub.AgentToken},
	} {
		if w := serverRequest(t, s, "POST", "/api/thread", body, headers); w.Code != 403 {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	for _, path := range []string{"/agent/merge", "/agent/post"} {
		if w := serverRequest(t, s, "POST", path, body, map[string]string{"Authorization": "Bearer " + s.Hub.AgentToken}); w.Code == 200 {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if len(g.merged()) != 0 {
		t.Fatalf("%v", g.merged())
	}
	if w := serverRequest(t, s, "POST", "/api/thread", body, map[string]string{"X-Lens-Token": s.Hub.PageToken}); w.Code != 200 || len(g.merged()) != 1 {
		t.Fatal("the reader:", w.Code, w.Body)
	}
	if w := serverRequest(t, s, "POST", "/api/thread", body, map[string]string{"X-Lens-Token": s.Hub.PageToken}); w.Code != 409 || !strings.Contains(w.Body.String(), "merged it already") {
		t.Fatal(w.Code, w.Body)
	}
}
