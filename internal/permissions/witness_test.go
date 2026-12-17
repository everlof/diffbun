package permissions

import (
	"strings"
	"testing"
)

func TestWitnessEscapesOverlappingDeny(t *testing.T) {
	a := `{"Statement":[
 {"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::example/doc/item*"},
 {"Effect":"Deny","Action":"s3:GetObject","Resource":"arn:aws:s3:::example/doc/item*"}
 ]}`
	b := strings.Replace(a, "doc/item*", "doc/*", 1)
	s := BuildScopes([]Document{doc(t, "policy.json", a, b)})[0]
	if len(s.Examples) == 0 || s.Examples[0].Change != "Gained" || strings.Contains(s.Examples[0].Resource, "doc/item") {
		t.Fatal(s.Examples)
	}
	for _, example := range s.Examples {
		if got := s.Evaluate(example.Request); got.Change() != example.Change {
			t.Fatal(got)
		}
	}
}

func TestWitnessAlongsideSimpleGains(t *testing.T) {
	before := `{"Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"arn:aws:s3:::example/item*"},{"Effect":"Deny","Action":"s3:GetObject","Resource":"arn:aws:s3:::example/item*"}]}`
	after := strings.Replace(before, "example/item*", "example/*", 1)
	after = strings.Replace(after, "]}", `,{"Effect":"Allow","Action":"s3:PutObject","Resource":"arn:aws:s3:::example/item1"}]}`, 1)
	s := BuildScopes([]Document{doc(t, "policy.json", before, after)})[0]
	found := map[string]bool{}
	for _, e := range s.Examples {
		if e.Change == "Gained" {
			found[strings.ToLower(e.Action)] = true
		}
	}
	if !found["s3:putobject"] || !found["s3:getobject"] {
		t.Fatal(s.Examples)
	}
}

func TestWitnessMixedConditionValues(t *testing.T) {
	a := `{"Statement":{"Effect":"Allow","Action":"s3:PutObject","Resource":"*","Condition":{"Bool":{"aws:SecureTransport":"true","aws:MultiFactorAuthPresent":"true"}}}}`
	b := strings.Replace(a, `,"aws:MultiFactorAuthPresent":"true"`, "", 1)
	s := BuildScopes([]Document{doc(t, "policy.json", a, b)})[0]
	if len(s.Examples) == 0 {
		t.Fatal("no examples")
	}
	e := s.Examples[0]
	if e.Change != "Gained" || e.Context["aws:securetransport"] != "true" || e.Context["aws:multifactorauthpresent"] != "false" {
		t.Fatal(e)
	}
}
