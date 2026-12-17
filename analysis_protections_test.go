package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProtectedRequestsAcrossReviews(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	const initial = `{"Statement":{"Effect":"Allow","Action":"s3:GetObject","Resource":"*"}}`
	const name = "access.json"
	commit := func(path, text string) {
		sourceWrite(t, root, path, text)
		sourceGit(t, root, "add", path)
		sourceGit(t, root, "commit", "-qm", "Update")
	}
	commit(name, initial)
	commit(name, strings.Replace(initial, "GetObject", "*", 1))
	serve := func() *LensServer {
		args := sourceArgs(root)
		args.Sources = []string{"HEAD^..HEAD"}
		src, files := sourceLoad(t, args)
		var list []*FileDiff
		for _, f := range files {
			list = append(list, f)
		}
		ScoreHeuristics(list)
		s := testServer(t, "")
		s.Hub.Jev = NewJevChat(src, list, args)
		return s
	}
	post := func(s *LensServer, body string, status int) []protectionResult {
		res := serverRequest(t, s, "POST", "/api/analysis/access?build="+s.Hub.Build, body, map[string]string{"X-Lens-Token": s.Hub.PageToken})
		if res.Code != status {
			t.Fatalf("expected %d, got %d", status, res.Code)
		}
		var results []protectionResult
		if status == 200 && json.Unmarshal(res.Body.Bytes(), &results) != nil {
			t.Fatal("bad check response")
		}
		return results
	}
	s := serve()
	const pin = `{"scope":0,"protect":"before","query":{"identity":"attached identity","action":"s3:PutObject","resource":"arn:aws:s3:::example/file","context":{"aws:SecureTransport":"true"}}}`
	const list = `{"checks":true}`
	if protected := post(s, pin, 200); len(protected) != 1 || protected[0].Status != "Changed" || protected[0].Expected != "No grant" {
		t.Fatal(protected)
	}
	again := post(s, pin, 200)
	if len(again) != 1 || again[0].Context["aws:SecureTransport"] != "true" {
		t.Fatal("duplicate check or lost context")
	}
	home := protectionsHome(s.Hub.Jev.Source)
	if info, err := os.Stat(filepath.Join(reviewHome(home), again[0].ID+".json")); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("private storage", err)
	}
	post(s, `{"forget":"../outside"}`, 400)
	// A later review may not contain any permission edits. It must still
	// recheck the committed policy and ignore newer editor changes.
	commit("readme.txt", "Updated\n")
	other := serve()
	if !hasAnalysis(other.Hub.Jev, true) || hasAnalysis(other.Hub.Jev, false) {
		t.Fatal("check was missing or shared")
	}
	sourceWrite(t, root, name, initial)
	if got := post(other, list, 200); len(got) != 1 || got[0].Status != "Changed" {
		t.Fatal(got)
	}
	commit(name, initial)
	restored := serve()
	if got := post(restored, list, 200); len(got) != 1 || got[0].Status != "Passed" {
		t.Fatal(got)
	}
	commit(name, `{"Statement":[`)
	broken := serve()
	if got := post(broken, list, 200); len(got) != 1 || got[0].Status != "Needs review" {
		t.Fatal(got)
	}
	if got := post(s, `{"forget":"`+again[0].ID+`"}`, 200); len(got) != 0 {
		t.Fatal(got)
	}
	if got := post(restored, list, 200); len(got) != 0 {
		t.Fatal("removed check reappeared")
	}
	if hasAnalysis(other.Hub.Jev, true) {
		t.Fatal("empty check directory enabled analysis")
	}
}
