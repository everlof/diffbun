package permissions

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func doc(t *testing.T, file, a, b string) Document {
	t.Helper()
	read := func(value string) Snapshot {
		if value == "" {
			return Snapshot{}
		}
		s, ok := Detect(file).Read([]byte(value))
		if !ok {
			t.Fatalf("cannot parse %s", file)
		}
		return s
	}
	return Document{Path: file, Before: read(a), After: read(b)}
}

func TestAccessCombinedDecisions(t *testing.T) {
	before := `{"Statement":[
 {"Sid":"Grant","Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::example/*"},
 {"Sid":"Protect","Effect":"Deny","Action":"s3:DeleteObject","Resource":"arn:aws:s3:::example/*"},
 {"Sid":"Block","Effect":"Deny","Action":"s3:PutObject","Resource":"arn:aws:s3:::example/private/*","Condition":{"Bool":{"aws:SecureTransport":"false"}}}
 ]}`
	after := strings.Replace(before, "s3:GetObject", "s3:*", 1)
	scopes := BuildScopes([]Document{doc(t, "policy.json", before, after)})
	if len(scopes) != 1 {
		t.Fatal(scopes)
	}
	s := scopes[0]
	if !slices.Contains(s.Keys, "aws:securetransport") || len(s.Examples) == 0 || s.Examples[0].Change != "Gained" {
		t.Fatal(s)
	}
	for _, test := range []struct{ op, target, secure, old, new string }{
		{"S3:GetObject", "item", "", "Allowed", "Allowed"},
		{"s3:PutObject", "item", "", "No grant", "Allowed"},
		{"s3:DeleteObject", "item", "", "Denied", "Denied"},
		{"s3:PutObject", "private/item", "", "Unknown", "Unknown"},
		{"s3:PutObject", "private/item", "false", "Denied", "Denied"},
		{"s3:PutObject", "private/item", "true", "No grant", "Allowed"},
	} {
		q := Request{Identity: "attached identity", Action: test.op, Resource: "arn:aws:s3:::example/" + test.target}
		if test.secure != "" {
			q.Context = map[string]string{"AWS:SecureTransport": test.secure}
		}
		got := s.Evaluate(q)
		if got.Before.Result != test.old || got.After.Result != test.new {
			t.Errorf("%+v => %+v", q, got)
		}
		if test.op == "s3:DeleteObject" && (len(got.After.Evidence) == 0 || got.After.Evidence[0].Line != 3) {
			t.Fatal("missing deny evidence", got)
		}
	}
}

func TestAccessOpaqueAndOverlapping(t *testing.T) {
	allow := `{"Effect":"Allow","Action":"s3:*","Resource":"*"}`
	one := `{"Statement":[` + allow + `]}`
	two := `{"Statement":[` + allow + `,{"Effect":"Allow","Action":"s3:GetObject","Resource":"*"}]}`
	query := Request{"attached identity", "s3:GetObject", "arn:aws:s3:::example/file", nil}
	s := BuildScopes([]Document{doc(t, "policy.json", one, two)})[0]
	if result := s.Evaluate(query); result.Change() != "Unchanged" || result.Before.Result != "Allowed" {
		t.Fatal(result)
	}
	partial := strings.Replace(two, `"Resource":"*"`, `"NotResource":"restricted"`, 1)
	s = BuildScopes([]Document{doc(t, "policy.json", two, partial)})[0]
	if result := s.Evaluate(query); result.After.Result != "Unknown" || result.Change() != "Unknown" {
		t.Fatal(result)
	}
}

// An account's ID and the ARN of its root both stand for the whole account. A
// role in it also needs a grant from the account's own policies.
func TestAccountPrincipals(t *testing.T) {
	policy := func(principal string) string {
		return `{"Statement":{"Effect":"Allow","Principal":` + principal + `,"Action":"sts:AssumeRole"}}`
	}
	const account, role = "arn:aws:iam::111111111111:root", "arn:aws:iam::111111111111:role/deploy"
	all, one := policy(`{"AWS":"`+account+`"}`), policy(`{"AWS":"`+role+`"}`)
	for _, same := range [][2]string{{all, policy(`{"AWS":"111111111111"}`)}, {policy(`"*"`), policy(`{"AWS":"*"}`)}} {
		if c := compare(t, "p.json", same[0], same[1]); slices.ContainsFunc(c, func(c Change) bool { return c.High }) {
			t.Error(c)
		}
		if s := BuildScopes([]Document{doc(t, "p.json", same[0], same[1])})[0]; s.Examples[0].Change != "Unchanged" {
			t.Error(s.Examples)
		}
	}
	narrowed := BuildScopes([]Document{doc(t, "p.json", all, one)})[0]
	added := BuildScopes([]Document{doc(t, "p.json", one, policy(`{"AWS":["`+account+`","`+role+`"]}`))})[0]
	for _, tc := range []struct {
		scope         Scope
		who           string
		before, after string
	}{
		{narrowed, role, "Unknown", "Allowed"},
		{narrowed, "arn:aws:sts::111111111111:assumed-role/deploy/ci", "Unknown", "No grant"},
		{narrowed, "111111111111", "Allowed", "No grant"},
		{narrowed, "arn:aws:iam::222222222222:role/deploy", "No grant", "No grant"},
		{added, role, "Allowed", "Allowed"},
	} {
		got := tc.scope.Evaluate(Request{Identity: tc.who, Action: "sts:AssumeRole", Resource: "attached resource"})
		if got.Before.Result != tc.before || got.After.Result != tc.after {
			t.Errorf("%s: %+v", tc.who, got)
		}
	}
}

// A policy variable or a template's reference stands for text that isn't known.
func TestAccessResourceVariables(t *testing.T) {
	own := `{"Statement":{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::home/${aws:username}/*"}}`
	s := BuildScopes([]Document{doc(t, "p.json", own, strings.Replace(own, "${aws:username}/", "", 1))})[0]
	for target, want := range map[string][2]string{
		"home/ann/file":             {"Unknown", "Allowed"},
		"home/${aws:username}/file": {"Allowed", "Allowed"},
		"logs/ann/file":             {"No grant", "No grant"},
	} {
		got := s.Evaluate(Request{Identity: "attached identity", Action: "s3:GetObject", Resource: "arn:aws:s3:::" + target})
		if got.Before.Result != want[0] || got.After.Result != want[1] {
			t.Errorf("%s: %+v", target, got)
		}
	}
}

const roleYAML = `apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: reader, namespace: demo}
rules:
  - apiGroups: [""]
    resources: [pods]
    verbs: [get]
`
const bindingYAML = `apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: readers, namespace: demo}
subjects: [{kind: ServiceAccount, name: worker, namespace: demo}]
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: reader}
`

func TestAccessCrossFileRBAC(t *testing.T) {
	role := doc(t, "deploy/role.yaml", roleYAML, strings.Replace(roleYAML, "[get]", "[get, delete]", 1))
	bindings := doc(t, "deploy/bind.yaml", bindingYAML, bindingYAML)
	q := Request{"ServiceAccount demo/worker", "delete", "demo/core/pods", nil}
	s := BuildScopes([]Document{role, bindings})
	if len(s) != 1 {
		t.Fatal(s)
	}
	result := s[0].Evaluate(q)
	if result.Change() != "Gained" || len(result.After.Evidence) != 2 || result.After.Evidence[0].Path != bindings.Path || result.After.Evidence[1].Path != role.Path {
		t.Fatal(result)
	}
	q.Resource = "other/core/pods"
	if res := s[0].Evaluate(q); res.After.Result != "No grant" {
		t.Fatal(res)
	}
	bindings.Path = "other/bind.yaml"
	if scopes := BuildScopes([]Document{role, bindings}); len(scopes) != 1 || scopes[0].Evaluate(q).After.Result != "Unknown" {
		t.Fatal(scopes)
	}
	file := roleYAML + "---\n" + bindingYAML
	if d := doc(t, "stack.yml", "", file); len(d.After.Rules) != 2 {
		t.Fatal(d)
	}
}

// A role's rules have no names. Their place in the list means nothing.
func TestRoleRulesByContent(t *testing.T) {
	deploy := `  - apiGroups: [apps]
    resources: [deployments]
    verbs: [get, patch]
`
	named := `  - apiGroups: [""]
    resources: [secrets]
    resourceNames: [example]
    verbs: [get]
`
	two := roleYAML + deploy
	last := strings.Replace(roleYAML, "rules:\n", "rules:\n"+deploy, 1)
	if c := compare(t, "role.yaml", two, last); len(c) > 0 {
		t.Fatal("moved", c)
	}
	only := strings.Replace(last, strings.Split(roleYAML, "rules:\n")[1], "", 1)
	if c := compare(t, "role.yaml", two, only); len(c) != 1 || c[0].High || !strings.Contains(c[0].Before.Value, "pods") {
		t.Fatal("the first one deleted", c)
	}
	if c := compare(t, "role.yaml", only, last); len(c) != 1 || !c[0].High || !strings.Contains(c[0].After.Value, "pods") {
		t.Fatal("one added", c)
	}
	if c := compare(t, "role.yaml", two, strings.Replace(last, "patch", "patch, delete", 1)); len(c) != 1 || !c[0].High || !strings.Contains(c[0].Title, "widened") {
		t.Fatal("moved and widened", c)
	}
	if c := compare(t, "role.yaml", roleYAML+named, two+named); len(c) != 1 || !c[0].High {
		t.Fatal("an unreadable neighbor hides an addition", c)
	}
	if c := compare(t, "role.yaml", two, roleYAML+named); len(c) > 0 {
		t.Fatal("an unreadable rule may be the one that is missing", c)
	}
	aggregated := strings.Replace(two, "rules:\n", "aggregationRule: {}\nrules:\n", 1)
	if c := compare(t, "role.yaml", two, aggregated); len(c) > 0 {
		t.Fatal("aggregated", c)
	}
}

func TestAccessFirebasePaths(t *testing.T) {
	rules := func(match string) string {
		return "service cloud.firestore { match /databases/{database}/documents { match " + match + " } }"
	}
	node := func(name, children string) string {
		return `{"rules":{"` + name + `":{` + children + `}}}`
	}
	for _, tc := range []struct{ file, narrow, wide, target string }{
		{"db.rules", rules("/users/{uid} { allow read; }"), rules("/{document=**} { allow read; }"), "/databases/{database}/documents/example/item"},
		{"db.rules", rules("/users/{uid} { allow read; }"), rules("/{group}/{uid} { allow read; }"), "/databases/{database}/documents/{group}/{uid}"},
		{"db.rules", rules("/{path=**}/songs/{song} { allow read; }"), rules("/{path=**}/{kind}/{song} { allow read; }"), "/databases/{database}/documents/example/item/{kind}/{song}"},
		{"database.rules.json", node("rooms", `"public":{".read":true}`), node("rooms", `".read":true`), "/rooms"},
		{"database.rules.json", node("rooms", `"$room":{"title":{".read":true}}`), node("rooms", `"$room":{".read":true}`), "/rooms/$room"},
	} {
		for change, sides := range map[string][2]string{"Gained": {tc.narrow, tc.wide}, "Lost": {tc.wide, tc.narrow}} {
			s := BuildScopes([]Document{doc(t, tc.file, sides[0], sides[1])})[0]
			if len(s.Examples) != 3 {
				t.Errorf("%s: %+v", change, s.Examples)
			}
			for _, e := range s.Examples {
				if e.Change != change || e.Resource != tc.target {
					t.Errorf("%s: %+v", change, e)
				}
			}
		}
	}
	s := BuildScopes([]Document{doc(t, "db.rules", rules("/{a} { allow write; allow get; }"), rules("/{a} { allow create, update; allow read: if isMember(); }"))})[0]
	for _, tc := range []struct{ action, before, after string }{
		{"write", "Allowed", "No grant"}, {"delete", "Allowed", "No grant"}, {"create", "Allowed", "Allowed"},
		{"read", "No grant", "Unknown"}, {"get", "Allowed", "Unknown"},
	} {
		got := s.Evaluate(Request{"Signed out", tc.action, "/databases/(default)/documents/item", nil})
		if got.Before.Result != tc.before || got.After.Result != tc.after {
			t.Errorf("%s: %+v", tc.action, got)
		}
	}
}

func TestAccessAssignments(t *testing.T) {
	for _, tc := range []struct{ file, source, actor, role, target string }{
		{"main.tf", `resource "aws_iam_role_policy_attachment" "example" {
  role = "reader"
  policy_arn = "example-policy"
 }`, "reader", "example-policy", "declared scope"},
		{"main.tofu", `resource "google_project_iam_member" "test" {
 project = "sample"
 role = "roles/viewer"
 member = "user:sample@example.invalid"
 }`, "user:sample@example.invalid", "roles/viewer", "sample"},
		{"example.tf.json", `{"resource":{"azurerm_role_assignment":{"example":{"principal_id":"reader","scope":"group","role_definition_name":"Reader"}}}}`, "reader", "Reader", "group"},
		{"example.json", `{"bindings":[{"role":"roles/viewer","members":["user:sample@example.invalid"]}]}`, "user:sample@example.invalid", "roles/viewer", "declared scope"},
		{"arm.json", `{"resources":[{"name":"example","type":"Microsoft.Authorization/roleAssignments","scope":"sample","properties":{"principalId":"user","roleDefinitionId":"view"}}]}`, "user", "view", "sample"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			d := doc(t, tc.file, "", tc.source)
			c := Compare(d.Before, d.After)
			scopes := BuildScopes([]Document{d})
			if len(c) != 1 || !c[0].High || len(scopes) != 1 {
				t.Fatal(c, scopes)
			}
			result := scopes[0].Evaluate(Request{tc.actor, tc.role, tc.target, nil})
			if result.After.Result != "Assigned" || result.Change() != "Gained" {
				t.Fatal(result)
			}
		})
	}
}

func TestAccessSQL(t *testing.T) {
	base := "-- GRANT ALL ON photos TO public;\nGRANT SELECT ON photos TO reader;\nALTER TABLE photos ENABLE ROW LEVEL SECURITY;"
	head := strings.NewReplacer("GRANT SELECT", "GRANT SELECT, DELETE", "ENABLE", "DISABLE").Replace(base)
	c := compare(t, "change.sql", base, head)
	if len(c) != 2 || !c[0].High || !c[1].High || c[1].After.Line != 3 {
		t.Fatal(c)
	}
	if c := compare(t, "example.sql", "", "SELECT 'GRANT ALL ON example TO public;';"); len(c) > 0 {
		t.Fatal(c)
	}
}

// A statement that can't be read may be the one that seems to be missing, but
// only if it names the same things.
func TestUnreadableSQL(t *testing.T) {
	grant, policy := "GRANT SELECT ON public.photos TO reader;", "CREATE POLICY own ON photos USING (owner = me());"
	state := strings.Replace(policy, "me()", "me() AND state = 'open'", 1)
	for _, tc := range []struct{ a, b, want string }{
		{grant, `GRANT SELECT ON TABLE "public"."photos" TO "reader";`, ""},
		{grant, "GRANT SELECT ON public.photos, albums TO reader;", ""},
		{grant, "GRANT SELECT ON ALL TABLES IN SCHEMA public TO reader;", ""},
		{grant, `GRANT SELECT ON public.photos TO "Reader";`, "Permission removed"},
		{grant, "GRANT EXECUTE ON FUNCTION show() TO reader;", "Permission removed"},
		{"GRANT USAGE ON SCHEMA a TO reader;", "GRANT USAGE ON SCHEMA b TO reader;" + grant, "Permission added"},
		{policy, state, ""},
		{policy, "DROP POLICY IF EXISTS own ON photos; " + state, ""},
		{"DROP POLICY own ON photos; " + state, state, ""},
		{policy, strings.Replace(state, "open", "own", 1) + grant, "Permission added"},
		{state + grant, state, "Permission removed"},
		{state + strings.Replace(policy, "own", "all", 1), state, "Row security changed"},
	} {
		c := compare(t, "p.sql", tc.a, tc.b)
		if tc.want == "" && len(c) > 0 || tc.want != "" && (len(c) != 1 || !strings.Contains(c[0].Title, tc.want)) {
			t.Errorf("%s to %s: %+v", tc.a, tc.b, c)
		}
	}
	restrictive := strings.Replace(policy, "photos", "photos AS RESTRICTIVE", 1)
	for _, tc := range []struct {
		a, b string
		high bool
	}{{restrictive, policy, true}, {restrictive + grant, grant, true}, {policy, restrictive, false}, {grant, restrictive + grant, false}} {
		if c := compare(t, "p.sql", tc.a, tc.b); len(c) != 1 || c[0].High != tc.high {
			t.Errorf("%s to %s: %+v", tc.a, tc.b, c)
		}
	}
}

// Declarations for one role or one table add up, however they are written.
func TestAssignmentsAddUp(t *testing.T) {
	google := func(bindings ...string) string {
		return `{"bindings":[{"role":"roles/viewer","members":["` + strings.Join(bindings, `"]},{"role":"roles/viewer","members":["`) + `"]}]}`
	}
	for _, tc := range []struct{ file, a, b string }{
		{"policy.json", google(`user:a","user:b`), google("user:b", "user:a")},
		{"grant.sql", "GRANT SELECT, INSERT ON photos TO a, b;", "GRANT INSERT ON photos TO b, a; GRANT SELECT ON photos TO a, b;"},
		{"grant.sql", "CREATE POLICY own ON photos USING (a = b);", "DROP POLICY IF EXISTS own ON photos; CREATE POLICY own ON photos USING (a = b);"},
	} {
		if c := compare(t, tc.file, tc.a, tc.b); len(c) > 0 {
			t.Error(tc.b, c)
		}
	}
	if c := compare(t, "policy.json", google("user:a"), google("user:a", "user:b")); len(c) != 1 || !c[0].High {
		t.Fatal(c)
	}
	option := "GRANT SELECT ON photos TO a WITH GRANT OPTION; GRANT INSERT ON photos TO a;"
	if c := compare(t, "grant.sql", option, "GRANT SELECT, INSERT ON photos TO a WITH GRANT OPTION;"); len(c) != 1 || !c[0].High {
		t.Fatal(c)
	}
	secure := "ALTER TABLE photos ENABLE ROW LEVEL SECURITY; ALTER TABLE photos FORCE ROW LEVEL SECURITY;"
	if c := compare(t, "secure.sql", secure, strings.Split(secure, ";")[0]+";"); len(c) != 1 || !c[0].High {
		t.Fatal(c)
	}
	policy := "CREATE POLICY own ON photos USING (a = b);"
	if c := compare(t, "policy.sql", policy, policy+" ALTER POLICY own ON photos USING (true);"); len(c) != 1 || !c[0].High {
		t.Fatal(c)
	}
}

func TestAccessRiskHistory(t *testing.T) {
	policy := func(action string) string {
		return fmt.Sprintf(`{"Statement":{"Sid":"Read","Effect":"Allow","Action":%q,"Resource":"*"}}`, action)
	}
	a, b, c := policy("s3:GetObject"), policy("s3:Get*"), policy("s3:*")
	for _, row := range []struct{ saved, head, state string }{{a, b, "Introduced"}, {b, c, "Expanded"}, {b, a, "Resolved"}, {b, b, "Unchanged"}} {
		var full, since []Document
		if row.head != a {
			full = []Document{doc(t, "policy.json", a, row.head)}
		}
		if row.saved != row.head {
			since = []Document{doc(t, "policy.json", row.saved, row.head)}
		}
		updates := RiskUpdates(full, since)
		if len(updates) != 1 || updates[0].State != row.state {
			t.Error(row.state, updates)
		}
	}
}

func TestAccessIAMTrace(t *testing.T) {
	a := `Resources:
  Shared:
    Type: AWS::IAM::ManagedPolicy
    Properties:
      PolicyDocument:
        Statement: {Effect: Allow, Action: s3:GetObject, Resource: '*'}
  Worker:
    Type: AWS::IAM::Role
    Properties:
      ManagedPolicyArns: [!Ref Shared]
  Render:
    Type: AWS::Lambda::Function
    Properties:
      Role: !GetAtt Worker.Arn
`
	b := strings.Replace(a, "s3:GetObject", "'s3:*'", 1)
	s := BuildScopes([]Document{doc(t, "stack.yml", a, b)})[0]
	result := s.Evaluate(Request{"function Render", "s3:PutObject", "arn:aws:s3:::example/item", nil})
	trace := result.After.Evidence
	if result.Change() != "Gained" || len(trace) != 3 || trace[0].Line != 14 || trace[1].Line != 10 || trace[2].Line != 6 {
		t.Fatal(result)
	}
}

func TestAccessConditionSamplesAndJobOverrides(t *testing.T) {
	a := `{"Statement":{"Effect":"Allow","Action":"s3:GetObject","Resource":"*","Condition":{"Bool":{"aws:SecureTransport":"true"}}}}`
	b := strings.Split(a, `,"Condition"`)[0] + "}}"
	s := BuildScopes([]Document{doc(t, "policy.json", a, b)})[0]
	if len(s.Examples) == 0 || s.Examples[0].Change != "Gained" || s.Examples[0].Context["aws:securetransport"] != "false" {
		t.Fatal(s.Examples)
	}
	workflow := `permissions: {contents: write}
jobs:
  test:
    permissions: {contents: read}
    runs-on: ubuntu-latest
`
	s = BuildScopes([]Document{doc(t, ".github/workflows/test.yml", workflow, strings.Replace(workflow, "    permissions: {contents: read}\n", "", 1))})[0]
	result := s.Evaluate(Request{"Job test", "write", "contents", nil})
	if result.Change() != "Gained" || len(result.After.Evidence) != 2 {
		t.Fatal(result)
	}
}

func TestAccessDeclarationLimits(t *testing.T) {
	if d := doc(t, "main.tf", "", `resource "azurerm_role_assignment" "sample" {
 scope = var.scope
 role_definition_name = "Reader"
 principal_id = "sample"
}`); len(d.After.Unknown) == 0 || len(d.After.Rules) != 0 {
		t.Fatal(d)
	}
	if d := doc(t, "main.tf", "", `# resource "google_project_iam_member" "test" {}
`); len(d.After.Rules) != 0 {
		t.Fatal(d)
	}
	if c := compare(t, "grant.sql", "GRANT SELECT ON photos TO reader;", "GRANT SELECT ON photos TO reader WITH GRANT OPTION;"); len(c) != 1 || !c[0].High {
		t.Fatal(c)
	}
	if c := compare(t, "role.yml", strings.Replace(roleYAML, "[get]", "['*']", 1), roleYAML); len(c) != 1 || c[0].High {
		t.Fatal(c)
	}
	if c := compare(t, "project.json", `{"bindings":[{"role":"roles/viewer","members":["viewer"]}]}`, `{"bindings":[{"role":"roles/viewer","members":["viewer"],"condition":{"expression":"unknown"}}]}`); len(c) > 0 {
		t.Fatal(c)
	}
}
