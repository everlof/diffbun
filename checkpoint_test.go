package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestCheckpointUsesOnlyThisServedHeadAndScope(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	server := testServer(t, "")
	args := sourceArgs(sourceFixture(t))
	args.Sources = []string{"main...feature"}
	src, _ := sourceLoad(t, args)
	h := server.Hub
	h.Jev = NewJevChat(src, nil, args)
	h.Review = ReviewID(src)
	auth := map[string]string{"X-Lens-Token": h.PageToken}
	save := func(head, build string, headers map[string]string) int {
		body, _ := json.Marshal(map[string]string{"head": head, "build": build})
		return serverRequest(t, server, "POST", "/api/checkpoint", string(body), headers).Code
	}
	compare := func() int { return serverRequest(t, server, "GET", "/api/since-review", "", auth).Code }
	if save(src.Head, h.Build, nil) != http.StatusForbidden || save(src.Base, h.Build, auth) != http.StatusConflict ||
		save(src.Head, "other", auth) != http.StatusConflict || compare() != http.StatusConflict {
		t.Fatal("only the served head may be recorded by the current page")
	}
	if save(src.Head, h.Build, auth) != http.StatusOK || compare() != http.StatusNoContent {
		t.Fatal("a review at the saved revision should have no changes")
	}
	args.OnlyTests = true
	if compare() != http.StatusConflict {
		t.Fatal("a different scope must not inherit the review point")
	}
	args.OnlyTests = false
	_, _, name := server.checkpointSource()
	if err := saveReviewFile(h.Review, name, "0000000000000000000000000000000000000000"); err != nil {
		t.Fatal(err)
	}
	if compare() != http.StatusConflict {
		t.Fatal("missing revisions must be reported, not silently replaced")
	}
	src.HeadMode = "patch"
	if save(src.Head, h.Build, auth) != http.StatusConflict {
		t.Fatal("a patch does not have a stable review point")
	}
}
