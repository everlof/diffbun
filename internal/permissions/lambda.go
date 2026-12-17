package permissions

import (
	"slices"
	"strings"
)

type LambdaChange struct {
	Operation        string   `json:"operation"`
	Identity         string   `json:"identity"`
	Condition        string   `json:"condition,omitempty"`
	Targets          []string `json:"targets"`
	Wider            bool     `json:"wider"`
	oldLine, newLine int
}

type iamResource struct {
	Pattern string
	Line    int
	Lambda  bool
}

// A symbolic Arn may belong to any AWS resource. Only assign Lambda
// semantics when the referenced resource is a function in this template
// or the literal ARN has a Lambda function resource segment.
func lambdaPattern(pattern string, functions map[string]bool) bool {
	base, ok := strings.CutSuffix(pattern, "*")
	if !ok {
		return false
	}
	base = strings.TrimSuffix(base, ":")
	if ref, ok := strings.CutPrefix(base, "${"); ok {
		if name, ok := strings.CutSuffix(ref, ".Arn}"); ok {
			return functions[name]
		}
	}
	parts := strings.Split(base, ":")
	return len(parts) == 7 && parts[0] == "arn" && parts[2] == "lambda" && parts[5] == "function" && parts[6] != "" && !strings.ContainsAny(parts[6], "*?")
}

func invokesLambda(actions string) bool {
	for _, op := range actionPatterns(actions) {
		switch op {
		case "*", "lambda:*", "lambda:invoke*", "lambda:invokefunction", "lambda:invokeasync":
			return true
		}
	}
	return false
}

// Compare sets, not list positions. A single direction is safe only when
// every removed pattern has the corresponding replacement on the same ARN.
// Other simultaneous edits fall back to ordinary statement evidence.
func qualifierChange(before, after []iamResource) *LambdaChange {
	previous := map[string]iamResource{}
	current := map[string]iamResource{}
	for _, r := range before {
		previous[r.Pattern] = r
	}
	for _, r := range after {
		current[r.Pattern] = r
	}
	if len(previous) != len(current) {
		return nil
	}
	change := &LambdaChange{}
	for pattern, r := range previous {
		if _, same := current[pattern]; same {
			continue
		}
		if !r.Lambda {
			return nil
		}
		wider := strings.HasSuffix(pattern, ":*")
		if len(change.Targets) > 0 && change.Wider != wider {
			return nil
		}
		base := strings.TrimSuffix(strings.TrimSuffix(pattern, "*"), ":")
		replacement := base + ":*"
		if wider {
			replacement = base + "*"
		}
		target, found := current[replacement]
		if _, already := previous[replacement]; !found || already || !target.Lambda {
			return nil
		}
		if change.newLine == 0 || target.Line < change.newLine {
			change.oldLine, change.newLine = r.Line, target.Line
		}
		change.Wider = wider
		change.Targets = append(change.Targets, base)
	}
	if len(change.Targets) == 0 {
		return nil
	}
	slices.Sort(change.Targets)
	return change
}

func (c *Change) lambdaChange() bool {
	a, b := c.Before.IAM, c.After.IAM
	if c.Before.Level != c.After.Level || a.Actions != b.Actions || !invokesLambda(b.Actions) || a.Identity != b.Identity || a.Condition != b.Condition {
		return false
	}
	change := qualifierChange(a.Resources, b.Resources)
	if change == nil {
		return false
	}
	change.Operation = c.After.Level + " " + b.Actions
	change.Identity = b.Identity
	change.Condition = b.Condition
	c.Lambda = change
	c.Before.Line, c.After.Line = change.oldLine, change.newLine
	c.High = change.Wider
	title := "Lambda invocation scope"
	if c.After.Level == "Deny" {
		title = "Lambda deny scope"
		c.High = !change.Wider
	}
	direction := " narrowed"
	previous, current := "Matches", "No match"
	if change.Wider {
		direction = " widened"
		previous, current = current, previous
	}
	c.Title = title + direction + " · " + c.After.Label
	c.Detail = "The :* pattern matches aliases and versions. A trailing * without the colon also matches the unqualified function ARN and other names with the same prefix."
	c.Cases = []Case{
		{"Unqualified function ARN", previous, current},
		{"Alias (:live)", "Matches", "Matches"},
		{"Version (:1)", "Matches", "Matches"},
		{"Different function with the same prefix", previous, current},
	}
	return true
}
