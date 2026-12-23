package permissions

import (
	"strings"
	"testing"
)

func TestPatternSets(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		want     delta
	}{
		{"a*b", "a**b", 0},
		{"a?b", "a*b", added},
		{"a*", "a?*", removed},
		{"α/😀", "α/?", added},
		{"a*,b*", "b*,a*,abc", 0},
		{"svc:Get*,svc:Put*", "svc:*Object", added | removed},
		{"*/images/*", "*images*", added},
		{"*/images*", "*logs*", added | removed},
		{"aa*b*c", "a*b*c", added},
		{strings.Repeat("x", 63) + "*a", strings.Repeat("x", 63) + "*?", added},
		{strings.Repeat("a", 260) + "?", "b?", uncertain},
	} {
		a, b := strings.Split(tc.from, ","), strings.Split(tc.to, ",")
		if got, rev := patternDelta(a, b), patternDelta(b, a); got != tc.want || rev != tc.want.reverse() {
			t.Errorf("%s to %s: got %d and %d, want %d and %d", tc.from, tc.to, got, rev, tc.want, tc.want.reverse())
		}
	}
}

func TestConditionDirections(t *testing.T) {
	for _, tc := range []struct {
		before, after string
		want          delta
	}{
		{`{"StringEquals":{"key":"team*"}}`, `{"StringLike":{"key":"team*"}}`, added},
		{`{"StringEquals":{"key":"a"}}`, `{"StringEquals":{"KEY":["a","b"]}}`, added},
		{`{"StringNotLike":{"key":"a*"}}`, `{"StringNotLike":{"key":"ab*"}}`, added},
		{`{"StringEquals":{"x":"exact"}}`, `{"StringEqualsIfExists":{"x":"exact"}}`, added},
		{`{"StringNotEquals":{"x":"exact"}}`, `{"StringNotEqualsIfExists":{"x":"exact"}}`, 0},
		{`{"NotIpAddress":{"x":"192.0.2.0/28"}}`, `{"NotIpAddressIfExists":{"x":"192.0.2.0/24"}}`, removed},
		{`{"IpAddress":{"source":"192.0.2.0/28"}}`, `{"IpAddress":{"source":"192.0.2.0/24"}}`, added},
		{`{"NotIpAddress":{"source":"192.0.2.0/28"}}`, `{"NotIpAddress":{"source":"192.0.2.0/24"}}`, removed},
		{`{"IpAddress":{"source":"192.0.2.1"}}`, `{"IpAddress":{"source":"192.0.2.1/32"}}`, 0},
		{`{"IpAddress":{"source":"192.0.2.1"}}`, `{"IpAddress":{"source":"192.0.2.0/24"}}`, added},
		{`{"NumericLessThan":{"n":3}}`, `{"NumericLessThan":{"n":4}}`, added},
		{`{"Bool":{"secure":true}}`, `{"Bool":{"secure":false}}`, added | removed},
		{`{"ArnEquals":{"k":"arn:aws:s3:::example"}}`, `{"ArnLike":{"k":"arn:aws:s3:::example*"}}`, added},
		{`{"StringEquals":{"k":"a"},"StringLike":{"k":"ab*"}}`, `{"StringLike":{"k":"a*"}}`, added},
		{`{"StringEquals":{"k":"a"},"StringLike":{"k":"a*"}}`, `{"StringNotLike":{"k":"abc*"}}`, uncertain},
		{`{"Unknown":{"k":"a"}}`, `{"Unknown":{"k":"b"}}`, uncertain},
	} {
		d, why := conditionDelta(tc.before, tc.after)
		rev, _ := conditionDelta(tc.after, tc.before)
		if d != tc.want || rev != tc.want.reverse() {
			t.Errorf("%s to %s: got %d (%s) and %d, want %d", tc.before, tc.after, d, why, rev, tc.want)
		}
	}
}

func TestIAMDenialScope(t *testing.T) {
	a := `{"Statement":{"Effect":"Deny","Action":"s3:*","Resource":"arn:aws:s3:::example/*"}}`
	for _, b := range []string{
		strings.Replace(a, "s3:*", "s3:Get*", 1),
		strings.Replace(a, "example/*", "example/images/*", 1),
		strings.Replace(a, `"Resource"`, `"Condition":{"Bool":{"aws:SecureTransport":"false"}},"Resource"`, 1),
	} {
		fwd, rev := compare(t, "p.json", a, b), compare(t, "p.json", b, a)
		if len(fwd) != 1 || !fwd[0].High || len(rev) != 1 || rev[0].High {
			t.Error(fwd, rev)
		}
	}
}

// The type of a principal is written once, before the first of its names.
func TestPrincipalsKeepTheirType(t *testing.T) {
	policy := func(effect, names string) string {
		return `{"Statement":{"Effect":"` + effect + `","Principal":{"AWS":[` + names + `],"Service":"example.amazonaws.com"},"Action":"s3:GetObject","Resource":"*"}}`
	}
	for _, effect := range []string{"Allow", "Deny"} {
		both, one := policy(effect, `"000000000000","111111111111"`), policy(effect, `"111111111111"`)
		fewer, more := compare(t, "p.json", both, one), compare(t, "p.json", one, both)
		if len(fewer) != 1 || len(more) != 1 || fewer[0].High != (effect == "Deny") || more[0].High != (effect == "Allow") {
			t.Errorf("%s: %+v, %+v", effect, fewer, more)
		}
	}
}

func TestActionsAgainstExceptions(t *testing.T) {
	for _, tc := range []struct {
		before, after string
		want          delta
	}{
		{`"Action":"*"`, `"NotAction":"iam:*"`, removed},
		{`"Action":"s3:GetObject"`, `"NotAction":"iam:*"`, added},
		{`"Action":["s3:Get*","sqs:*"]`, `"NotAction":["iam:*","S3:Put*"]`, added},
		{`"Action":"iam:GetRole"`, `"NotAction":"iam:*"`, added | removed},
	} {
		read := func(actions string) iamScope {
			s, ok := Detect("p.json").Read([]byte(`{"Statement":{"Sid":"A","Effect":"Allow",` + actions + `,"Resource":"*"}}`))
			if !ok {
				t.Fatal(actions)
			}
			return s.Rules["sid:\x00A"].IAM
		}
		a, b := read(tc.before), read(tc.after)
		if got, back := actionDelta(a, b), actionDelta(b, a); got != tc.want || back != tc.want.reverse() {
			t.Errorf("%s to %s: got %d and %d, want %d", tc.before, tc.after, got, back, tc.want)
		}
	}
	all := `{"Statement":{"Effect":"Allow","Action":"s3:GetObject","Resource":"*"}}`
	if c := compare(t, "p.json", all, strings.Replace(all, `"Action":"s3:GetObject"`, `"NotAction":"iam:*"`, 1)); len(c) != 1 || !c[0].High || !strings.Contains(c[0].Title, "widened") {
		t.Fatal(c)
	}
}

func TestPartialAnonymousPolicy(t *testing.T) {
	stable := `{"Sid":"Stable","Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::example/*"}`
	opaque := `{"Effect":"Deny","Action":"s3:*","NotResource":"a"}`
	first := `{"Effect":"Deny","Action":"s3:*","Resource":"a"}`
	second := `{"Effect":"Deny","Action":"s3:*","Resource":"b"}`
	policy := func(items ...string) string { return `{"Statement":[` + stable + "," + strings.Join(items, ",") + "]}" }
	if c := compare(t, "p.json", policy(first, second), policy(opaque)); len(c) != 0 {
		t.Fatal("invented a removal", c)
	}
	if c := compare(t, "p.json", policy(first, opaque), policy(opaque)); len(c) != 1 || !c[0].High {
		t.Fatal("unchanged opaque neighbor masked a deletion", c)
	}
}

func TestFirebaseHelperResolution(t *testing.T) {
	a := `service cloud.firestore {
 match /databases/{database}/documents {
  match /users/{uid} { allow read: if owner(uid); }
  match /private/{uid} {
   function owner(id) { return false; }
   allow write: if owner(uid);
  }
  function owner(id) { return check(id); }
  function check(user) { return request.auth != null && request.auth.uid == user; }
  function unused() { return false; }
 }
}`
	b := strings.Replace(a, " && request.auth.uid == user", "", 1)
	c := compare(t, "db.rules", a, b)
	if len(c) != 1 || !c[0].High || c[0].After.Line != 9 || len(c[0].Cases) != 3 || c[0].Cases[1].After != "Allows" || !strings.Contains(c[0].Title, "/users/") {
		t.Fatal(c)
	}
	if c := compare(t, "db.rules", a, strings.Replace(a, "unused() { return false", "unused() { return true", 1)); len(c) > 0 {
		t.Fatal(c)
	}
	cyclic := strings.Replace(a, "return check(id)", "return owner(id)", 1)
	if s, ok := Detect("db.rules").Read([]byte(cyclic)); !ok || len(s.Unknown) != 1 || len(s.Rules) != 1 {
		t.Fatal(s)
	}
}

func TestTemplateTransitiveAttachments(t *testing.T) {
	a := `Resources:
  Shared:
    Type: AWS::IAM::ManagedPolicy
    Properties:
      PolicyDocument:
        Statement: {Effect: Allow, Action: 's3:GetObject', Resource: '*'}
  Readers:
    Type: AWS::IAM::Group
    Properties:
      ManagedPolicyArns: [!Ref Shared]
  Member:
    Type: AWS::IAM::User
    Properties:
      Groups: [!Ref Readers]
  Worker:
    Type: AWS::IAM::Role
    Properties:
      ManagedPolicyArns: [!Sub '${Shared}']
  Render:
    Type: AWS::Lambda::Function
    Properties:
      Role: !GetAtt Worker.Arn
`
	b := strings.Replace(a, "s3:GetObject", "s3:*", 1)
	c := compare(t, "stack.yml", a, b)
	if len(c) != 1 || !c[0].High || !strings.Contains(c[0].After.Value, "user ${Member} via group ${Readers}") || !strings.Contains(c[0].After.Value, "function Render via role ${Worker}") {
		t.Fatal(c)
	}
	b = strings.Replace(a, "Groups: [!Ref Readers]", "Groups: []", 1)
	if c := compare(t, "stack.yml", a, b); len(c) != 1 || c[0].High {
		t.Fatal("removing a member", c)
	}
	if c := compare(t, "stack.yml", b, a); len(c) != 1 || !c[0].High {
		t.Fatal("adding a member", c)
	}
}

func TestTemplateBoundaryLifetime(t *testing.T) {
	a := `Resources:
  Reader:
    Type: AWS::IAM::Role
    Properties:
      PermissionsBoundary: !Ref Limit
`
	if c := compare(t, "stack.yml", a, "Resources: {}"); len(c) > 0 {
		t.Fatal("removal of whole identity", c)
	}
	if c := compare(t, "stack.yml", a, strings.Replace(a, "PermissionsBoundary: !Ref Limit", "RoleName: Reader", 1)); len(c) != 1 || !c[0].High {
		t.Fatal("uncapped role", c)
	}
}

func TestDenyGoesWithItsIdentity(t *testing.T) {
	bucket := `Resources:
  Images:
    Type: AWS::S3::Bucket
`
	a := bucket + `  Reader:
    Type: AWS::IAM::Role
    Properties:
      AssumeRolePolicyDocument:
        Statement: {Effect: Deny, Action: sts:AssumeRole, Principal: '*'}
      Policies:
        - PolicyName: Protect
          PolicyDocument:
            Statement: {Effect: Deny, Action: s3:DeleteObject, Resource: '*'}
`
	if c := compare(t, "stack.yml", a, bucket); len(c) > 0 {
		t.Fatal("nobody is left to gain access", c)
	}
	if c := compare(t, "stack.yml", a, strings.Split(a, "      Policies:")[0]); len(c) != 1 || !c[0].High {
		t.Fatal("the role stays", c)
	}
}

func TestWorkflowInheritance(t *testing.T) {
	a := `permissions: read-all
jobs:
  build:
    runs-on: ubuntu-latest
  release:
    permissions: {contents: read}
    runs-on: ubuntu-latest
`
	path := ".github/workflows/check.yml"
	b := strings.Replace(a, "read-all", "write-all", 1)
	if c := compare(t, path, a, b); len(c) != 1 || !c[0].High || !strings.Contains(c[0].Detail, "build") || strings.Contains(c[0].Detail, "release") {
		t.Fatal(c)
	}
	a = strings.TrimPrefix(a, "permissions: read-all\n")
	b = strings.Replace(a, "    permissions: {contents: read}\n", "", 1)
	if c := compare(t, path, a, b); len(c) != 1 || c[0].High || !strings.Contains(c[0].After.Value, "unknown") || c[0].After.Line != 0 {
		t.Fatal(c)
	}
	if c := compare(t, path, a, strings.Split(a, "  release:")[0]); len(c) != 1 || c[0].High || c[0].After.Inherited {
		t.Fatal(c)
	}
}

func TestIAMMultipleAnonymousEdits(t *testing.T) {
	a := `{"Statement":[
 {"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::example/images/*"},
 {"Effect":"Allow","Action":"s3:PutObject","Resource":"arn:aws:s3:::example/logs/*"}
 ]}`
	b := `{"Statement":[
 {"Effect":"Allow","Action":"s3:PutObject","Resource":"arn:aws:s3:::example/logs*"},
 {"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::example/images*"}
 ]}`
	for _, test := range []struct {
		from, to string
		high     bool
	}{{a, b, true}, {b, a, false}} {
		changes := compare(t, "policy.json", test.from, test.to)
		if len(changes) != 2 {
			t.Fatal(changes)
		}
		for _, c := range changes {
			if c.Resources == nil || c.High != test.high || c.Before.IAM.Actions != c.After.IAM.Actions {
				t.Fatal(c)
			}
		}
	}
}
