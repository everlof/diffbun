package permissions

import (
	"fmt"
	"strings"
	"testing"
)

// Every row has a known direction. Test the reverse as well so a reader
// cannot satisfy the suite by marking every edit as risky.
func TestPermissionWidening(t *testing.T) {
	aws := func(kind, props string) string {
		return fmt.Sprintf(`{"Resources":{"Example":{"Type":"AWS::%s","Properties":%s}}}`, kind, props)
	}
	policy := func(statement string) string { return `{"Statement":[` + statement + `]}` }
	reader := `{"Action":"s3:GetObject","Effect":"Allow","Resource":"arn:aws:s3:::example/images/*"}`
	trust := `{"Action":"sts:AssumeRole","Effect":"Allow","Principal":{"AWS":"arn:aws:iam::000000000000:role/Example"}}`
	role := `{"AssumeRolePolicyDocument":` + policy(trust) + `}`
	invoke := `{"Action":"lambda:InvokeFunction","Effect":"Allow","Resource":"arn:aws:lambda:us-east-1:000000000000:function:Editor:blue"}`
	where := `{"Bool":{"aws:SecureTransport":"true"},"StringEquals":{"aws:SourceVpce":"vpce-example"}}`
	filtered := policy(strings.TrimSuffix(reader, "}") + `,"Condition":` + where + `}`)
	inline := func(extra string) string {
		return aws("IAM::Policy", `{"Roles":["Editor"],"PolicyDocument":`+policy(reader+extra)+`}`)
	}
	workflow := `on: push
permissions: {contents: write}
jobs:
  build:
    permissions:
      contents: read
    runs-on: ubuntu-latest
    steps: [{run: echo}]
`
	cases := []struct{ name, path, base, from, to, title string }{
		{"lambda source", "stack.yaml", aws("Lambda::Permission", `{"Action":"lambda:InvokeFunction","FunctionName":"Editor","Principal":"s3.amazonaws.com","SourceAccount":"000000000000","SourceArn":"arn:aws:s3:::example"}`), `,"SourceArn":"arn:aws:s3:::example"`, "", "Condition scope widened"},
		{"role trust", "stack.json", aws("IAM::Role", role), "arn:aws:iam::000000000000:role/Example", "*", "Wildcard principal"},
		{"boundary", "stack.yaml", aws("IAM::Role", strings.TrimSuffix(role, "}")+`,"PermissionsBoundary":"arn:aws:iam::000000000000:policy/Limit"}`), `,"PermissionsBoundary":"arn:aws:iam::000000000000:policy/Limit"`, "", "boundary removed"},
		{"bucket principal", "stack.yaml", aws("S3::BucketPolicy", `{"Bucket":"example","PolicyDocument":`+policy(strings.TrimSuffix(reader, "}")+`,"Principal":{"AWS":"limited"}}`)+`}`), `{"AWS":"limited"}`, `"*"`, "Wildcard principal"},
		{"SAM named template", "stack.yaml", aws("Serverless::Function", `{"Policies":[{"S3ReadPolicy":{"BucketName":"example"}}]}`), "S3ReadPolicy", "S3CrudPolicy", "writes and deletes"},
		{"s3 prefix", "policy.json", policy(reader), "images/*", "images*", "Resource patterns widened"},
		{"alias to all", "policy.json", policy(invoke), ":blue", ":*", "Resource patterns widened"},
		{"qualifier", "policy.json", policy(strings.Replace(invoke, ":blue", ":*", 1)), ":*", "*", "invocation scope widened"},
		{"action prefix", "policy.json", policy(strings.Replace(reader, "GetObject", "Get*", 1)), "s3:Get*", "s3:*", "Action patterns widened"},
		{"one condition", "policy.json", filtered, `,"StringEquals":{"aws:SourceVpce":"vpce-example"}`, "", "Condition scope widened"},
		{"entire condition", "policy.json", filtered, `,"Condition":` + where, "", "Allow condition removed"},
		{"standalone trust", "policy.json", policy(trust), "arn:aws:iam::000000000000:role/Example", "*", "Wildcard principal"},
		{"exclusions", "policy.json", policy(`{"Effect":"Allow","NotAction":["s3:DeleteObject","s3:PutObject"],"Resource":"*"}`), `,"s3:PutObject"`, "", "NotAction scope widened"},
		{"helper", "images.rules", `service cloud.firestore { match /databases/{database}/documents {
 function mayRead() { return request.auth != null; }
 match /images/{id} { allow read: if mayRead(); }
} }`, "request.auth != null", "true", "Unconditional allow"},
		{"job override", ".github/workflows/test.yml", workflow, "    permissions:\n      contents: read\n", "", "inherits contents: write"},
		{"simple wildcard", "stack.yaml", inline(""), "s3:GetObject", "s3:*", "Wildcard allow introduced"},
		{"conditional neighbor", "stack.yaml", inline(`,{"Effect":"Allow","Action":"s3:GetObject","Resource":{"Fn::If":["Enabled","A","B"]}}`), "s3:GetObject", "s3:*", "Wildcard allow introduced"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			head := strings.Replace(tc.base, tc.from, tc.to, 1)
			edits := compare(t, tc.path, tc.base, head)
			if len(edits) != 1 || !edits[0].High || !strings.Contains(edits[0].Title, tc.title) {
				t.Fatalf("widening: %+v", edits)
			}
			reverse := compare(t, tc.path, head, tc.base)
			if len(reverse) != 1 || reverse[0].High {
				t.Errorf("narrowing: %+v", reverse)
			}
		})
	}
}

func TestResourcePolicyKinds(t *testing.T) {
	for _, tc := range []struct{ kind, field, binding string }{
		{"SNS::TopicPolicy", "PolicyDocument", "Topics: [!Ref Alerts]"},
		{"SQS::QueuePolicy", "PolicyDocument", "Queues: [!Ref Messages]"},
		{"KMS::Key", "KeyPolicy", "Enabled: true"},
	} {
		body := fmt.Sprintf(`Resources:
  Example:
    Type: AWS::%s
    Properties:
      %s
      %s:
        Statement:
          - Principal: {AWS: !GetAtt Reader.Arn}
            Action: '*'
            Resource: '*'
            Effect: Allow
`, tc.kind, tc.binding, tc.field)
		changes := compare(t, "example.yaml", body, strings.Replace(body, "{AWS: !GetAtt Reader.Arn}", "'*'", 1))
		if len(changes) != 1 || !changes[0].High || changes[0].After.IAM.Target == "" {
			t.Error(tc.kind, changes)
		}
	}
}

func TestPartialStatementIsNotARemoval(t *testing.T) {
	a := `{"Statement":[{"Sid":"Unknown","Effect":"Deny","Action":"s3:*","Resource":"bucket"},{"Effect":"Allow","Action":"s3:GetObject","Resource":"bucket"}]}`
	b := strings.Replace(strings.Replace(a, `"Resource":"bucket"`, `"NotResource":"bucket"`, 1), "GetObject", "*", 1)
	partial, ok := Detect("policy.json").Read([]byte(b))
	if !ok || len(partial.Unknown) != 1 {
		t.Fatal(partial)
	}
	changes := compare(t, "policy.json", a, b)
	if len(changes) != 1 || !changes[0].High || strings.Contains(changes[0].Title, "deny removed") {
		t.Fatal(changes)
	}
}
