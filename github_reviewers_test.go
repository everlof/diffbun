package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// answerReviewers has GitHub answer who reviews the pull request with this until the test ends. It holds a conversation
// of one comment.
func answerReviewers(t *testing.T, answer func() (string, error)) {
	t.Helper()
	old := GitHubGraphQL
	t.Cleanup(func() { GitHubGraphQL = old })
	GitHubGraphQL = func(cwd, query string, vars map[string]any) (map[string]any, error) {
		raw := `"id":"PR_7","author":{"login":"bob"},"comments":{"nodes":[{"id":"IC_1","author":{"login":"dave"},"body":"Thanks!","createdAt":"2026-12-01T09:00:00Z"}]}`
		if strings.Contains(query, "latestOpinionatedReviews") {
			var err error
			if raw, err = answer(); err != nil {
				return nil, err
			}
		}
		var data map[string]any
		if err := json.Unmarshal([]byte(`{"viewer":{"login":"carol"},"repository":{"pullRequest":{`+raw+`}}}`), &data); err != nil {
			t.Error(err)
		}
		return data, nil
	}
}

func reviewNode(id, by, state, commit string) string {
	return fmt.Sprintf(`{"id":%q,"author":{"login":%q},"state":%q,"submittedAt":"2026-12-01T10:00:00Z","commit":{"oid":%q}}`, id, by, state, commit)
}

func reviewersStore(t *testing.T) *ThreadStore {
	t.Helper()
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	return NewThreadStore(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "patch", PR: map[string]any{"number": 7.0}, Github: []string{"acme", "app"}}, threadFiles())
}

func TestReviewersKeepTheirNewestVerdict(t *testing.T) {
	// Erin was asked again after a verdict, which leaves her out of GitHub's latest reviews. Alice commented after hers.
	reviews := `"author":{"login":"bob"},"headRefOid":"new","reviewDecision":"CHANGES_REQUESTED",
		"latestOpinionatedReviews":{"nodes":[` + strings.Join([]string{reviewNode("R1", "alice", "APPROVED", "old"), reviewNode("R2", "erin", "CHANGES_REQUESTED", "new"), reviewNode("R3", "frank", "DISMISSED", "old")}, ",") + `]},
		"latestReviews":{"nodes":[` + strings.Join([]string{reviewNode("R4", "alice", "COMMENTED", "new"), reviewNode("R5", "bob", "COMMENTED", "new"), reviewNode("R6", "carol", "PENDING", "new"), reviewNode("R7", "Copilot", "COMMENTED", "new")}, ",") + `]},
		"reviewRequests":{"nodes":[{"requestedReviewer":null},{"requestedReviewer":{"login":"erin"}},{"requestedReviewer":{"login":"acme/mobile"}},{"requestedReviewer":null},{"requestedReviewer":{"login":"Carol"}}]}`
	state := "OPEN"
	answerReviewers(t, func() (string, error) { return `"state":"` + state + `",` + reviews, nil })
	read := func() (*Reviewers, []string) {
		all := FetchReviewers("", map[string]any{})
		said := []string{}
		for _, r := range all.Reviews {
			said = append(said, fmt.Sprint(r.ID, " ", r.By, " ", r.State, " ", r.Older))
		}
		return all, said
	}
	all, said := read()
	if want := []string{"R2 erin CHANGES_REQUESTED false", "R1 alice APPROVED true", "R3 frank DISMISSED true", "R7 Copilot COMMENTED false"}; !slices.Equal(said, want) {
		t.Fatalf("got  %q\nwant %q", said, want)
	}
	if !slices.Equal(all.Waiting, []string{"acme/mobile", "Carol", "erin"}) || all.Unnamed != 2 || all.Decision != "CHANGES_REQUESTED" || all.Reviews[0].At == 0 {
		t.Fatalf("%+v", all)
	}
	// A merged pull request waits for nobody.
	state = "MERGED"
	if all, said = read(); len(said) != 4 || all.Waiting != nil || all.Unnamed != 0 || all.Decision != "" {
		t.Fatalf("%+v", all)
	}
}

func TestConversationIsReadWithoutTheReviewers(t *testing.T) {
	var failure error
	answerReviewers(t, func() (string, error) {
		return `"state":"OPEN","headRefOid":"new","latestReviews":{"nodes":[` + reviewNode("R1", "alice", "APPROVED", "new") + `]}`, failure
	})
	ts := reviewersStore(t)
	read := func() *Reviewers {
		t.Helper()
		if err := ts.FetchGitHub(); err != nil || len(ts.All()) != 1 {
			t.Fatal(err, ts.All())
		}
		return ts.GitHubInfo()["reviewers"].(*Reviewers)
	}
	failure = errors.New("GitHub: your token has not been granted the required scopes")
	if got := read(); len(got.Reviews) != 0 || got.Error != failure.Error() {
		t.Fatalf("%+v", got)
	}
	failure = nil
	if got := read(); len(got.Reviews) != 1 || got.Error != "" {
		t.Fatalf("%+v", got)
	}
	failure = errors.New("GitHub: something went wrong")
	if got := read(); len(got.Reviews) != 1 || got.Error != failure.Error() {
		t.Fatalf("the ones already known stay: %+v", got)
	}
}

// The staged page asks GitHub while its change is read. It can look in the wrong place: a number alone, in a fork's clone,
// names a pull request of the repository it was forked from.
func TestStagedPageOpensWithTheConversation(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	old := GitHubGraphQL
	t.Cleanup(func() { GitHubGraphQL = old })
	GitHubGraphQL = func(cwd, query string, vars map[string]any) (map[string]any, error) {
		if query == conversationQuery {
			mu.Lock()
			asked = append(asked, asString(vars["owner"]))
			mu.Unlock()
		}
		return map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"id": "PR_7", "author": map[string]any{"login": "author at " + asString(vars["owner"])}}}}, nil
	}
	for _, tc := range []struct {
		name, owner string
		noGH        bool
		want        []string
	}{
		{"read once", "Acme", false, []string{"acme"}},
		{"read again elsewhere", "upstream", false, []string{"acme", "upstream"}},
		{"not read", "acme", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked = nil
			t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
			a, err := ParseArgs([]string{"--port", "0", "--top", "0", "-o", filepath.Join(t.TempDir(), "page.html")})
			if err != nil {
				t.Fatal(err)
			}
			a.NoGH = tc.noGH
			early := &Source{Key: "pr:7", Label: "PR #7", Github: []string{"acme", "app"}}
			s, err := newStagedServer(early, a)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			err = s.loadStages(early, a, func() (*Source, error) {
				return &Source{Key: "pr:7", Label: "PR #7", HeadMode: "patch", PR: map[string]any{"number": 7.0, "headRefOid": "abc"}, Github: []string{tc.owner, "app"},
					Patches: []Patch{{Text: "diff --git a/a.txt b/a.txt\n--- a/a.txt\n+++ b/a.txt\n@@ -1 +1 @@\n-old\n+new\n"}}}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			read := func() bool {
				s.Hub.mu.Lock()
				checks := s.Hub.checks
				s.Hub.mu.Unlock()
				mu.Lock()
				defer mu.Unlock()
				return checks != nil && s.Hub.Threads.GitHubInfo() != nil && len(asked) >= len(tc.want)
			}
			for deadline := time.Now().Add(5 * time.Second); !tc.noGH && !read(); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("GitHub wasn't read")
				}
			}
			// Either question can reach GitHub first. Below, the page shows the answer about the right repository.
			mu.Lock()
			got := slices.Sorted(slices.Values(asked))
			mu.Unlock()
			if !slices.Equal(got, tc.want) {
				t.Fatalf("asked %v, not %v", got, tc.want)
			}
			if tc.noGH {
				return
			}
			if info := s.Hub.Threads.GitHubInfo(); info["author"] != "author at "+tc.want[len(tc.want)-1] {
				t.Fatalf("the page shows %v", info)
			}
		})
	}
}
