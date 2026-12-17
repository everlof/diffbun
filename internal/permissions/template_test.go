package permissions

import (
	"strings"
	"testing"
)

const imageTemplate = `Resources:
  Resize:
    Type: AWS::Serverless::Function
  Rotate:
    Type: AWS::Lambda::Function
  Editor:
    Type: AWS::IAM::Role
  Printer:
    Type: AWS::IAM::Role
  ImageAccess:
    Properties:
      Roles: [!Ref Editor, !Ref Printer]
      PolicyDocument:
        Statement:
          - Action: [lambda:InvokeFunction]
            Effect: Allow
            Resource:
              - !Sub '${Resize.Arn}*'
              - !Sub '${Rotate.Arn}*'
    Type: 'AWS::IAM::Policy'
  Updates:
    Type: AWS::SNS::Subscription
    Properties:
      Endpoint: !GetAtt
        - Resize
        - Arn
`

func TestTemplateLambdaQualifier(t *testing.T) {
	endpoint := strings.Replace(imageTemplate, "!GetAtt\n        - Resize\n        - Arn", "!Sub '${Resize.Arn}'", 1)
	if c := compare(t, "example.yaml", imageTemplate, endpoint); len(c) != 0 {
		t.Fatal(c)
	}
	qualified := strings.ReplaceAll(endpoint, ".Arn}*", ".Arn}:*")
	for _, test := range []struct {
		before, after, title string
		high                 bool
	}{
		{imageTemplate, qualified, "narrowed", false},
		{qualified, imageTemplate, "widened", true},
		{strings.ReplaceAll(imageTemplate, "Allow", "Deny"), strings.ReplaceAll(qualified, "Allow", "Deny"), "deny scope narrowed", true},
	} {
		edits := compare(t, "stacks/pictures.yml", test.before, test.after)
		if len(edits) != 1 {
			t.Fatal(edits)
		}
		c := edits[0]
		if c.Lambda == nil || !strings.Contains(c.Title, test.title) || c.High != test.high || c.Before.Line != 18 || c.After.Line != 18 || len(c.Cases) != 4 {
			t.Fatal(c)
		}
		if len(c.Lambda.Targets) != 2 || c.Lambda.Wider != (test.title == "widened") {
			t.Fatal(c.Lambda)
		}
		for _, label := range []string{"role ${Editor}", "role ${Printer}", "${Resize.Arn}", "${Rotate.Arn}"} {
			if !strings.Contains(c.After.Value, label) {
				t.Error("missing attachment or function", label)
			}
		}
		for i, sample := range c.Cases {
			before, after := "Matches", "Matches"
			if i == 0 || i == 3 {
				if test.title == "widened" {
					before = "No match"
				} else {
					after = "No match"
				}
			}
			if sample.Before != before || sample.After != after {
				t.Error(sample)
			}
		}
	}
}

func TestTemplateReferenceEquivalenceAndOrder(t *testing.T) {
	a := strings.Replace(imageTemplate, "!Sub '${Resize.Arn}*'", "!GetAtt [Resize, Arn]", 1)
	b := strings.Replace(a, "!GetAtt [Resize, Arn]", "!Sub '${Resize.Arn}'", 1)
	b = strings.Replace(b, "[!Ref Editor, !Ref Printer]", "[!Ref Printer, {Ref: Editor}]", 1)
	b = strings.Replace(b, "!Sub '${Resize.Arn}'\n              - !Sub '${Rotate.Arn}*'", "!Sub '${Rotate.Arn}*'\n              - Fn::GetAtt: [Resize, Arn]", 1)
	if c := compare(t, "stack.template", a, b); len(c) != 0 {
		t.Fatal(c)
	}
	removed := strings.Replace(b, "!Ref Printer, ", "", 1)
	c := compare(t, "stack.template", b, removed)
	if len(c) != 1 || !strings.Contains(c[0].Before.Value, "Printer") || strings.Contains(c[0].After.Value, "Printer") {
		t.Fatal(c)
	}
}

func TestTemplateIdentityScopeAndManagedAttachments(t *testing.T) {
	document := `{"Statement":[{"Sid":"Access","Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::example/*"}]}`
	stack := `{"Resources":{
  "Reader":{"Type":"AWS::IAM::Role","Properties":{"ManagedPolicyArns":[{"Ref":"Shared"}],"Policies":[{"PolicyName":"Embedded","PolicyDocument":` + document + `}]}},
  "Shared":{"Type":"AWS::IAM::ManagedPolicy","Properties":{"PolicyDocument":` + document + `}},
  "Convert":{"Type":"AWS::Serverless::Function","Properties":{"Policies":[` + document + `,{"Ref":"Shared"}]}}
 }}`
	c := compare(t, "stack.json", stack, strings.ReplaceAll(stack, "s3:GetObject", "s3:*"))
	if len(c) != 3 {
		t.Fatal(c)
	}
	scopes := map[string]string{}
	for _, change := range c {
		if !change.High {
			t.Error(change)
		}
		scopes[change.After.IAM.Owner] = change.After.IAM.Identity
	}
	if scopes["Reader/Embedded"] != "role ${Reader}" || scopes["Shared"] != "execution role of Convert, role ${Reader}" || scopes["Convert"] != "execution role of Convert" {
		t.Fatal(scopes)
	}
}

func TestTemplateRejectsAmbiguousChanges(t *testing.T) {
	partial := strings.ReplaceAll(imageTemplate, ".Arn}*", ".Arn}:*")
	for _, other := range []string{
		strings.Replace(partial, "Effect: Allow", "Effect: Deny", 1),
		strings.Replace(partial, "!Ref Printer", "!Ref Other", 1),
		strings.Replace(partial, "Rotate.Arn", "Other.Arn", 1),
		strings.Replace(partial, "AWS::Lambda::Function", "AWS::S3::Bucket", 1),
	} {
		c := compare(t, "stack.yaml", imageTemplate, other)
		if len(c) != 1 || c[0].Lambda != nil || len(c[0].Cases) > 0 {
			t.Fatal(c)
		}
	}
	for _, source := range []string{
		strings.Replace(imageTemplate, "!Ref Printer", "!If [Enabled, A, B]", 1),
		strings.Replace(imageTemplate, "Effect: Allow", "Effect: Allow\n            Effect: Deny", 1),
		imageTemplate + "---\nResources: {}",
		"Resources:\n  Invalid: [",
		"Resources: &loop [*loop]",
	} {
		if _, ok := Detect("stack.yml").Read([]byte(source)); ok {
			t.Error("expected incomplete comparison")
		}
	}
}

func TestIAMLiteralLambdaResource(t *testing.T) {
	a := `{"Statement":{"Action":"lambda:InvokeFunction","Effect":"Allow","Resource":"arn:aws:lambda:us-east-1:000000000000:function:Draw*"}}`
	b := strings.Replace(a, "Draw*", "Draw:*", 1)
	if c := compare(t, "policy.json", a, b); len(c) != 1 || c[0].Lambda == nil || c[0].High {
		t.Fatal(c)
	}
}

func BenchmarkTemplatePermissions(b *testing.B) {
	format := Detect("app.yaml")
	before := []byte(imageTemplate)
	after := []byte(strings.ReplaceAll(imageTemplate, ".Arn}*", ".Arn}:*"))
	b.ReportAllocs()
	for b.Loop() {
		a, okA := format.Read(before)
		z, okB := format.Read(after)
		if !okA || !okB || len(Compare(a, z)) != 1 {
			b.Fatal("comparison failed")
		}
	}
}
