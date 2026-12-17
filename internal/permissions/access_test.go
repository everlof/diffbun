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
