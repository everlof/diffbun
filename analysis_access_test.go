package main

import (
	"encoding/json"
	"strings"
	"testing"

	"review-lens/internal/permissions"
)

func TestAccessLocalPinnedGraph(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	const role = `apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: sample, namespace: demo}
rules:
  - apiGroups: [""]
    resources: [pods]
    verbs: [get]
`
	const binding = `apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: readers, namespace: demo}
subjects: [{kind: User, name: reviewer}]
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: sample}
`
	sourceWrite(t, root, "deploy/role.yaml", role)
	sourceWrite(t, root, "deploy/bind.yaml", binding)
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Before")
	sourceWrite(t, root, "deploy/role.yaml", strings.Replace(role, "[get]", "[get, delete]", 1))
	sourceGit(t, root, "commit", "-qam", "After")
	args := sourceArgs(root)
	args.Sources = []string{"HEAD^..HEAD"}
	src, paths := sourceLoad(t, args)
	files := []*FileDiff{paths["deploy/role.yaml"]}
	ScoreHeuristics(files)
	s := testServer(t, "")
	s.Hub.Jev = NewJevChat(src, files, args)
	sourceWrite(t, root, "deploy/bind.yaml", strings.Replace(binding, "reviewer", "different", 1))
	url := "/api/analysis/access?build=" + s.Hub.Build
	post := func(body string, headers map[string]string) (int, string) {
		r := serverRequest(t, s, "POST", url, body, headers)
		return r.Code, r.Body.String()
	}
	if code, _ := post("{}", nil); code != 403 {
		t.Fatal(code)
	}
	if code, _ := post("{}", map[string]string{"X-Lens-Token": s.Hub.PageToken, "Tailscale-User-Login": "external"}); code != 403 {
		t.Fatal(code)
	}
	headers := map[string]string{"X-Lens-Token": s.Hub.PageToken}
	code, body := post("{}", headers)
	if code != 200 || !strings.Contains(body, "User reviewer") || strings.Contains(body, "different") {
		t.Fatal(code, body)
	}
	query := `{"scope":0,"query":{"identity":"User reviewer","action":"delete","resource":"demo/core/pods"}}`
	code, body = post(query, headers)
	var result permissions.Answer
	if code != 200 || json.Unmarshal([]byte(body), &result) != nil || result.Change() != "Gained" || len(result.After.Evidence) != 2 || result.After.Evidence[0].Path != "deploy/bind.yaml" {
		t.Fatal(code, body)
	}
	for _, bad := range []string{strings.Replace(query, "delete", "*", 1), strings.Replace(query, "reviewer", "unknown", 1), strings.Replace(query, "0", "999", 1), query + "{}"} {
		if code, _ := post(bad, headers); code != 400 {
			t.Error(code)
		}
	}
	if code, _ := post(query, headers); code != 200 {
		t.Fatal(code)
	}
}

func TestAccessSinceReverted(t *testing.T) {
	t.Setenv("REVIEW_LENS_CACHE", t.TempDir())
	root := sourceFixture(t)
	file := "role.json"
	sourceWrite(t, root, file, `{"Statement":{"Effect":"Allow","Action":"*","Resource":"*"}}`)
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Role")
	saved := sourceGit(t, root, "rev-parse", "HEAD")
	sourceGit(t, root, "rm", file)
	sourceGit(t, root, "commit", "-qm", "Restore")
	args := sourceArgs(root)
	args.Sources = []string{"main...feature"}
	src, _ := sourceLoad(t, args)
	s := testServer(t, "")
	s.Hub.Jev = NewJevChat(src, nil, args)
	if _, err := s.comparisonPage(src, args, saved); err != nil {
		t.Fatal(err)
	}
	res := serverRequest(t, s, "POST", "/api/analysis/access?build="+s.Hub.Build+"&since="+saved, "{}", map[string]string{"X-Lens-Token": s.Hub.PageToken})
	if res.Code != 200 || !strings.Contains(res.Body.String(), `"state":"Resolved"`) || !strings.Contains(res.Body.String(), `"change":"Lost"`) {
		t.Fatal(res.Code, res.Body.String())
	}
}

func BenchmarkAccessOverview(b *testing.B) {
	var docs []permissions.Document
	for i := range 120 {
		old, ok := permissions.Detect("policy.json").Read([]byte(`{"Statement":{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::example/*"}}`))
		head, valid := permissions.Detect("policy.json").Read([]byte(`{"Statement":{"Effect":"Allow","Action":"s3:*","Resource":"arn:aws:s3:::example/*"}}`))
		if !ok || !valid {
			b.Fatal("fixture")
		}
		docs = append(docs, permissions.Document{Path: string(rune(256+i)) + ".json", Before: old, After: head})
	}
	b.ReportAllocs()
	for b.Loop() {
		if scopes := permissions.BuildScopes(docs); len(scopes) != 120 || len(scopes[119].Examples) == 0 {
			b.Fatal(len(scopes))
		}
	}
}
