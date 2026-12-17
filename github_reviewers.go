package main

import (
	"slices"
	"strings"
)

// Who reviews the pull request, read through gh: those who have, each with their verdict, and the people and teams
// still asked to. What they wrote is in the conversation. Naming a team takes a permission of its own, so this is read
// on its own: a token without it still reads the conversation.

const reviewersQuery = `query($owner: String!, $name: String!, $number: Int!) {
  repository(owner: $owner, name: $name) {
    pullRequest(number: $number) {
      state
      author { login }
      headRefOid
      reviewDecision
      reviewRequests(first: 100) { nodes { requestedReviewer {
        ... on User { login } ... on Bot { login } ... on Mannequin { login } ... on Team { login: combinedSlug } ... on EnterpriseTeam { login: name }
      } } }
      latestOpinionatedReviews(first: 100) { nodes { ...review } }
      latestReviews(first: 100) { nodes { ...review } }
    }
  }
}
fragment review on PullRequestReview { id author { login } state submittedAt commit { oid } }`

// Review is where a reviewer stands: their newest verdict, which a later comment leaves as it is, or their newest
// review without one.
type Review struct {
	ID    string  `json:"id"`
	By    string  `json:"by"`
	State string  `json:"state"` // APPROVED, CHANGES_REQUESTED, DISMISSED or COMMENTED
	At    float64 `json:"at"`
	Older bool    `json:"older,omitempty"` // the pull request has had commits since
}

type Reviewers struct {
	Reviews []*Review `json:"reviews"` // one for each reviewer, those who ask for changes first
	// Whose review an open pull request waits for, by login or team, and how many teams GitHub doesn't name to the reader.
	Waiting  []string `json:"waiting,omitempty"`
	Unnamed  int      `json:"unnamed,omitempty"`
	Decision string   `json:"decision,omitempty"` // of an open one whose branch asks for reviews: APPROVED, CHANGES_REQUESTED or REVIEW_REQUIRED
	Error    string   `json:"error,omitempty"`
}

func FetchReviewers(cwd string, vars map[string]any) *Reviewers {
	all := &Reviewers{Reviews: []*Review{}}
	data, err := GitHubGraphQL(cwd, reviewersQuery, vars)
	if err != nil {
		all.Error = err.Error()
		return all
	}
	pr := asMap(asMap(data["repository"])["pullRequest"])
	seen := map[string]bool{ghLogin(pr["author"]): true}
	for _, latest := range []string{"latestOpinionatedReviews", "latestReviews"} {
		for _, node := range asSlice(asMap(pr[latest])["nodes"]) {
			n := asMap(node)
			by, state, commit := ghLogin(n["author"]), asString(n["state"]), asString(asMap(n["commit"])["oid"])
			if seen[by] || state == "PENDING" {
				continue
			}
			seen[by] = true
			all.Reviews = append(all.Reviews, &Review{ID: asString(n["id"]), By: by, State: state, At: ghTime(n["submittedAt"]),
				Older: commit != "" && commit != asString(pr["headRefOid"])})
		}
	}
	rank := func(r *Review) int {
		return slices.Index([]string{"COMMENTED", "DISMISSED", "APPROVED", "CHANGES_REQUESTED"}, r.State)
	}
	slices.SortFunc(all.Reviews, func(a, b *Review) int {
		if by := rank(b) - rank(a); by != 0 {
			return by
		}
		return strings.Compare(strings.ToLower(a.By), strings.ToLower(b.By))
	})
	if asString(pr["state"]) != "OPEN" {
		return all
	}
	all.Decision = asString(pr["reviewDecision"])
	for _, node := range asSlice(asMap(pr["reviewRequests"])["nodes"]) {
		if who := asString(asMap(asMap(node)["requestedReviewer"])["login"]); who != "" {
			all.Waiting = append(all.Waiting, who)
		} else {
			all.Unnamed++
		}
	}
	slices.SortFunc(all.Waiting, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	return all
}
