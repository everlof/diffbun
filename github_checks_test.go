package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// checkRun is a job of a workflow as GitHub's GraphQL gives it. One without a conclusion is still in status.
func checkRun(id int, workflow, name, event, status, conclusion string) string {
	end := "null"
	if conclusion != "" {
		conclusion, end = `"`+conclusion+`"`, `"2026-12-01T10:08:00Z"`
	} else {
		conclusion = "null"
	}
	return fmt.Sprintf(`{"databaseId":%d,"name":%q,"title":null,"status":%q,"conclusion":%s,"startedAt":"2026-12-01T10:00:00Z","completedAt":%s,"detailsUrl":"https://github.com/acme/app/actions/runs/%d",
		"checkSuite":{"app":{"name":"GitHub Actions"},"workflowRun":{"event":%q,"workflow":{"id":"W_%s","name":"Build"}}}}`, id, name, status, conclusion, end, id, event, workflow)
}

func checksPage(next string, nodes ...string) map[string]any {
	var data map[string]any
	raw := fmt.Sprintf(`{"repository":{"object":{"statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":%t,"endCursor":%q},"nodes":[%s]}}}}}`, next != "", next, strings.Join(nodes, ","))
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		panic(err)
	}
	return data
}

// answerChecks has GitHub answer about the checks with this until the test ends.
func answerChecks(t *testing.T, answer func(vars map[string]any) (map[string]any, error)) {
	t.Helper()
	old := GitHubGraphQL
	t.Cleanup(func() { GitHubGraphQL = old })
	GitHubGraphQL = func(cwd, query string, vars map[string]any) (map[string]any, error) {
		if query == checksQuery {
			return answer(vars)
		}
		return map[string]any{"repository": map[string]any{"pullRequest": map[string]any{"headRefOid": "abc", "updatedAt": "t"}}}, nil
	}
}

func checksHub(t *testing.T) *Hub {
	t.Helper()
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	h, err := NewHub(nil, 1, "A change", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	h.Threads = NewThreadStore(&Source{Label: "PR #7", Key: "pr:7", HeadMode: "patch", PR: map[string]any{"number": 7.0, "headRefOid": "abc"}, Github: []string{"acme", "app"}}, threadFiles())
	return h
}

// watchChecks follows GitHub until the test ends, and waits for the last read.
func watchChecks(t *testing.T, h *Hub, every time.Duration) {
	t.Helper()
	done := make(chan struct{})
	go func() { h.WatchGitHub(every, "abc"); close(done) }()
	t.Cleanup(func() { h.Close(); <-done })
}

func TestChecksCountEachJobByItsNewestRun(t *testing.T) {
	var asked []map[string]any
	answerChecks(t, func(vars map[string]any) (map[string]any, error) {
		asked = append(asked, vars)
		if vars["after"] == nil {
			return checksPage("next",
				checkRun(1, "1", "android", "pull_request", "COMPLETED", "CANCELLED"),
				checkRun(4, "1", "ios", "pull_request", "COMPLETED", "SUCCESS"),
				`{"context":"ci/lint","description":"2 errors","state":"FAILURE","targetUrl":"javascript:alert(1)"}`), nil
		}
		return checksPage("",
			checkRun(5, "1", "android", "pull_request", "IN_PROGRESS", ""),
			checkRun(2, "1", "ios", "pull_request", "COMPLETED", "FAILURE"),
			checkRun(3, "1", "ios", "push", "COMPLETED", "FAILURE"),
			checkRun(6, "2", "ios", "pull_request", "COMPLETED", "SKIPPED")), nil
	})
	checks, err := checksHub(t).Threads.FetchChecks()
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, c := range checks {
		got = append(got, strings.Join([]string{c.Name, c.Event, c.State}, " "))
	}
	// The cancelled run and the older failure give way; the same name in another workflow, or for another event, doesn't.
	want := []string{"android pull_request in_progress", "ios pull_request success", "ci/lint  failure", "ios push failure", "ios pull_request skipped"}
	if !slices.Equal(got, want) {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	if ios, lint := checks[1], checks[2]; ios.Workflow != "Build" || ios.Ended-ios.Started != 480 || ios.URL != "https://github.com/acme/app/actions/runs/4" || lint.Note != "2 errors" || lint.URL != "" {
		t.Fatalf("%+v %+v", ios, lint)
	}
	if len(asked) != 2 || asked[0]["head"] != "abc" || asked[1]["after"] != "next" {
		t.Fatalf("a pull request without a clone has its head from GitHub, and the second page follows the first: %v", asked)
	}
}

func TestPagesHearOfTheChecks(t *testing.T) {
	var mu sync.Mutex
	reads, answer := 0, func(n int) (map[string]any, error) {
		switch {
		case n < 3:
			return checksPage("", checkRun(1, "1", "ios", "pull_request", "IN_PROGRESS", "")), nil
		case n == 3:
			return nil, errors.New("offline")
		}
		return checksPage("", checkRun(1, "1", "ios", "pull_request", "COMPLETED", "SUCCESS")), nil
	}
	answerChecks(t, func(map[string]any) (map[string]any, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		return answer(reads)
	})
	h := checksHub(t)
	if _, hello := h.Subscribe(); hello["checks"] != nil {
		t.Fatal("nothing was read yet")
	}
	q, _ := h.Subscribe()
	defer h.Unsubscribe(q)
	watchChecks(t, h, 30*time.Millisecond)
	heard := []string{}
	for deadline := time.After(10 * time.Second); ; {
		select {
		case raw := <-q:
			var ev struct {
				Type   string
				Checks Checks
			}
			if err := json.Unmarshal(raw, &ev); err != nil {
				t.Fatal(err)
			}
			if ev.Type != "checks" {
				continue
			}
			said := ev.Checks.List[0].State + " " + ev.Checks.Error
			if len(heard) == 0 || heard[len(heard)-1] != said {
				heard = append(heard, said)
			}
			if ev.Checks.List[0].State != "success" {
				continue
			}
		case <-deadline:
			t.Fatalf("the watch reads them until they are done: %q", heard)
		}
		break
	}
	if want := []string{"in_progress ", "in_progress offline", "success "}; !slices.Equal(heard, want) {
		t.Fatalf("a read that fails keeps the checks and says why: %q", heard)
	}
	if h.checksRunning() {
		t.Fatal("nothing runs any more")
	}
	if _, hello := h.Subscribe(); hello["checks"].(*Checks).List[0].State != "success" {
		t.Fatal("a page that opens later has them at once")
	}
}

func TestChecksWaitForAPage(t *testing.T) {
	reads := make(chan bool, 100)
	answerChecks(t, func(map[string]any) (map[string]any, error) {
		reads <- true
		return checksPage("", checkRun(1, "1", "ios", "pull_request", "IN_PROGRESS", "")), nil
	})
	h := checksHub(t)
	watchChecks(t, h, 3*time.Millisecond)
	<-reads
	time.Sleep(60 * time.Millisecond)
	if len(reads) != 0 {
		t.Fatal("GitHub isn't asked again while no page is open")
	}
	q, _ := h.Subscribe()
	defer h.Unsubscribe(q)
	select {
	case <-reads:
	case <-time.After(10 * time.Second):
		t.Fatal("a page that opens has them read again")
	}
}
