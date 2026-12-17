package main

import (
	"errors"
	"strings"
)

// The checks on the commit the page shows, read through gh: the jobs GitHub's workflows ran on it, and what other
// services report. They change without the pull request changing, and a token may read the one without the other, so
// they are read on their own.

const checksQuery = `query($owner: String!, $name: String!, $head: GitObjectID!, $after: String) {
  repository(owner: $owner, name: $name) {
    object(oid: $head) {
      ... on Commit {
        statusCheckRollup {
          contexts(first: 100, after: $after) {
            pageInfo { hasNextPage endCursor }
            nodes {
              ... on CheckRun {
                databaseId name title status conclusion startedAt completedAt detailsUrl
                checkSuite { app { name } workflowRun { event workflow { id name } } }
              }
              ... on StatusContext { context description state targetUrl }
            }
          }
        }
      }
    }
  }
}`

// Check is one of them, as its newest run has it.
type Check struct {
	Workflow string  `json:"workflow,omitempty"`
	Name     string  `json:"name"`
	Event    string  `json:"event,omitempty"` // what set the workflow off, such as pull_request
	State    string  `json:"state"`           // in GitHub's words: queued, in_progress, success, failure, skipped, ...
	Note     string  `json:"note,omitempty"`
	URL      string  `json:"url,omitempty"`
	Started  float64 `json:"started,omitempty"`
	Ended    float64 `json:"ended,omitempty"`
}

// Checks are the latest that could be read, with why the newest try failed when it did.
type Checks struct {
	List    []*Check `json:"list"`
	Fetched float64  `json:"fetched,omitempty"`
	Error   string   `json:"error,omitempty"`
}

func (c *Checks) running() bool {
	if c == nil {
		return false
	}
	for _, check := range c.List {
		switch check.State {
		case "in_progress", "queued", "waiting", "pending", "requested", "expected":
			return true
		}
	}
	return false
}

// ghCheck reads a check, with what tells its job from the others and the number of its run, which grows with each.
func ghCheck(n map[string]any) (c *Check, job string, run float64) {
	if name := asString(n["context"]); name != "" {
		c = &Check{Name: name, State: strings.ToLower(asString(n["state"])), Note: asString(n["description"]), URL: asString(n["targetUrl"])}
	} else {
		suite := asMap(n["checkSuite"])
		ran := asMap(suite["workflowRun"])
		workflow := asMap(ran["workflow"])
		c = &Check{Workflow: asString(workflow["name"]), Name: asString(n["name"]), Event: asString(ran["event"]), State: strings.ToLower(asString(n["conclusion"])),
			Note: asString(n["title"]), URL: asString(n["detailsUrl"]), Started: ghTime(n["startedAt"]), Ended: ghTime(n["completedAt"])}
		if c.State == "" {
			c.State = strings.ToLower(asString(n["status"]))
		}
		job, run = asString(asMap(suite["app"])["name"])+"\n"+asString(workflow["id"])+"\n"+c.Event, asFloat(n["databaseId"])
	}
	if !strings.HasPrefix(c.URL, "https://") && !strings.HasPrefix(c.URL, "http://") {
		c.URL = ""
	}
	return c, job + "\n" + c.Name, run
}

// FetchChecks reads the checks on the page's commit. A job that ran again counts once, by its newest run, as on GitHub:
// a label or a push that sets a workflow off again leaves the cancelled runs on the commit.
func (ts *ThreadStore) FetchChecks() ([]*Check, error) {
	if !ts.CanFetchGitHub() {
		return nil, errors.New("this page isn't a pull request on GitHub")
	}
	s := ts.source
	cwd, head := "", s.Head
	if s.Repo != nil {
		cwd = s.Repo.Root
	}
	if head == "" {
		head = asString(s.PR["headRefOid"]) // read as patches, without a clone
	}
	checks, at, newest := []*Check{}, map[string]int{}, map[string]float64{}
	after := any(nil)
	for pages := 0; pages < 10; pages++ {
		data, err := GitHubGraphQL(cwd, checksQuery, map[string]any{"owner": s.Github[0], "name": s.Github[1], "head": head, "after": after})
		if err != nil {
			return nil, err
		}
		found := asMap(asMap(asMap(asMap(data["repository"])["object"])["statusCheckRollup"])["contexts"])
		for _, node := range asSlice(found["nodes"]) {
			c, job, run := ghCheck(asMap(node))
			if i, again := at[job]; !again {
				at[job] = len(checks)
				checks = append(checks, c)
			} else if run >= newest[job] {
				checks[i] = c
			} else {
				continue
			}
			newest[job] = run
		}
		info := asMap(found["pageInfo"])
		if !asBool(info["hasNextPage"]) {
			break
		}
		after = asString(info["endCursor"])
	}
	return checks, nil
}

// RefreshChecks reads the checks again and sends them to the pages. When GitHub can't be read, the pages keep the ones
// they have and say so.
func (h *Hub) RefreshChecks() {
	list, err := h.Threads.FetchChecks()
	next := &Checks{List: list, Fetched: now()}
	h.mu.Lock()
	defer h.mu.Unlock()
	if err != nil {
		next = &Checks{List: []*Check{}, Error: err.Error()}
		if h.checks != nil {
			next.List, next.Fetched = h.checks.List, h.checks.Fetched
		}
	}
	h.checks = next
	h.publishLocked(map[string]any{"type": "checks", "checks": next})
}

func (h *Hub) checksRunning() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.checks.running() }
