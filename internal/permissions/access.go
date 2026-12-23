package permissions

import (
	"cmp"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Requests are evaluated against the captured declarations, never a cloud API.
// No grant means this model found no matching allow. It is not a live denial.
type Request struct {
	Identity string            `json:"identity"`
	Action   string            `json:"action"`
	Resource string            `json:"resource"`
	Context  map[string]string `json:"context,omitempty"`
}

type Evidence struct {
	Path  string `json:"path"`
	Line  int    `json:"line"`
	Label string `json:"label"`
}

type Decision struct {
	Result   string     `json:"result"`
	Reason   string     `json:"reason"`
	Evidence []Evidence `json:"evidence,omitempty"`
}

type Answer struct {
	Before Decision `json:"before"`
	After  Decision `json:"after"`
}

type truth uint8

const (
	no truth = iota
	yes
	unknown
)

func known(v bool) truth {
	if v {
		return yes
	}
	return no
}

// Keep user input and untrusted patterns out of regular expressions. The
// search budget is shared by all comparisons for a single request.
func glob(pattern, value string, budget *int) truth {
	if !strings.ContainsAny(pattern, "*?") {
		return known(pattern == value)
	}
	if pattern == "*" {
		return yes
	}
	p, v := []rune(pattern), []rune(value)
	i, j, star, restart := 0, 0, -1, 0
	for j < len(v) {
		*budget--
		if *budget < 0 {
			return unknown
		}
		switch {
		case i < len(p) && p[i] == '*':
			star = i
			i++
			restart = j
		case i < len(p) && (p[i] == '?' || p[i] == v[j]):
			i++
			j++
		case star >= 0:
			i = star + 1
			restart++
			j = restart
		default:
			return no
		}
	}
	for i < len(p) && p[i] == '*' {
		i++
	}
	return known(i == len(p))
}

var reference = regexp.MustCompile(`\$\{[^{}]*\}`)

// A policy variable or a template's reference stands for text that isn't known
// here. The request may still name the reference itself.
func resourceMatch(patterns []string, value string, budget *int) truth {
	result := no
	for _, p := range patterns {
		m := glob(p, value, budget)
		if m == no && strings.Contains(p, "${") && glob(reference.ReplaceAllString(p, "*"), value, budget) != no {
			m = unknown
		}
		if m == yes {
			return yes
		}
		if m == unknown {
			result = unknown
		}
	}
	return result
}

// The ID of an account and the ARN of its root both stand for the whole
// account. It passes the grant on to its users and roles by its own policies.
func wholeAccount(principal string) (string, bool) {
	if _, id, ok := strings.Cut(principal, ":iam::"); ok {
		return strings.CutSuffix(id, ":root")
	}
	return principal, principal == "${AWS::AccountId}" || len(principal) == 12 && strings.Trim(principal, "0123456789") == ""
}

func principalMatch(principals []string, who string) truth {
	if slices.Contains(principals, who) || slices.Contains(principals, "*") {
		return yes
	}
	result := no
	asked, all := wholeAccount(who)
	_, member, _ := strings.Cut(strings.Replace(who, ":sts::", ":iam::", 1), ":iam::")
	for _, p := range principals {
		if id, ok := wholeAccount(p); ok && all && id == asked {
			return yes
		} else if ok && strings.HasPrefix(member, id+":") {
			result = unknown
		}
	}
	return result
}

func matches(patterns []string, value string, except bool, budget *int) truth {
	for _, p := range patterns {
		switch glob(p, value, budget) {
		case yes:
			return known(!except)
		case unknown:
			return unknown
		}
	}
	return known(except)
}

func filterMatch(op, value string, tests []string, budget *int) truth {
	if len(tests) == 0 {
		return unknown
	}
	negated := false
	switch op {
	case "StringNotEquals", "StringNotLike", "ArnNotLike", "ArnNotEquals", "NotIpAddress", "StringNotEqualsIgnoreCase":
		op = strings.Replace(op, "Not", "", 1)
		negated = true
	}
	for _, test := range tests {
		if strings.Contains(test, "${") {
			return unknown
		}
		var hit bool
		switch op {
		case "StringEquals":
			hit = test == value
		case "StringEqualsIgnoreCase":
			hit = strings.EqualFold(test, value)
		case "Bool":
			if !slices.Contains([]string{"true", "false"}, strings.ToLower(value)) || !slices.Contains([]string{"true", "false"}, strings.ToLower(test)) {
				return unknown
			}
			hit = strings.EqualFold(test, value)
		case "StringLike", "ArnLike", "ArnEquals":
			m := glob(test, value, budget)
			if m == unknown {
				return unknown
			}
			hit = m == yes
		case "IpAddress":
			prefix, err := network(test)
			ip, ipErr := netip.ParseAddr(value)
			if err != nil || ipErr != nil {
				return unknown
			}
			hit = prefix.Contains(ip)
		case "NumericLessThan", "NumericLessThanEquals", "NumericGreaterThan", "NumericGreaterThanEquals", "NumericEquals":
			x, err := strconv.ParseInt(value, 10, 64)
			y, other := strconv.ParseInt(test, 10, 64)
			if err != nil || other != nil {
				return unknown
			}
			hit = x == y && strings.HasSuffix(op, "Equals") || x < y && strings.HasPrefix(op, "NumericLess") || x > y && strings.HasPrefix(op, "NumericGreater")
		default:
			return unknown
		}
		if hit {
			return known(!negated)
		}
	}
	return known(negated)
}

func guardMatch(g filters, ctx map[string]string, budget *int) truth {
	result := yes
	for k, raw := range g {
		op, optional := strings.CutSuffix(k.operator, "IfExists")
		value, provided := ctx[k.key]
		if !provided {
			if !optional {
				result = unknown
			}
			continue
		}
		switch filterMatch(op, value, stringValues(raw), budget) {
		case no:
			return no
		case unknown:
			result = unknown
		}
	}
	return result
}

type accessRule struct {
	identities, actions, resources []string
	except, deny, unresolved       bool
	guard                          filters
	evidence                       []Evidence
}

type model struct {
	rules   []accessRule
	partial bool
}

func (m *model) add(rule accessRule) {
	if len(m.rules) >= 2048 {
		m.partial = true
		return
	}
	m.rules = append(m.rules, rule)
}

func (m model) decide(q Request, platform string, budget *int) Decision {
	if parts := operationParts[q.Action]; parts != nil && (platform == firestore || platform == storage) {
		return m.decideParts(q, parts, platform, budget)
	}
	outcome := Decision{Result: "No grant", Reason: "No matching grant in this scope."}
	var allow, missing []Evidence
	// What may deny always matters. What may allow matters while nothing else does.
	uncertain, possible := m.partial, false
	for _, r := range m.rules {
		*budget--
		if *budget < 0 {
			return Decision{Result: "Unknown", Reason: "Comparison limit reached."}
		}
		who := known(slices.Contains(r.identities, q.Identity) || slices.Contains(r.identities, "*"))
		if platform == iam {
			who = principalMatch(r.identities, q.Identity)
		}
		if who == no {
			continue
		}
		if r.unresolved && len(r.actions) == 0 {
			possible = true
			if missing == nil {
				missing = r.evidence
			}
			continue
		}
		am := known(slices.Contains(r.actions, q.Action) || slices.Contains(r.actions, "*"))
		switch platform {
		case iam:
			am = matches(r.actions, q.Action, r.except, budget)
		case firestore, storage:
			am = known(slices.ContainsFunc(r.actions, func(op string) bool { return op == q.Action || slices.Contains(operationParts[op], q.Action) }))
		}
		if am == no {
			continue
		}
		rm := known(slices.Contains(r.resources, q.Resource) || slices.Contains(r.resources, "*"))
		switch platform {
		case iam:
			rm = resourceMatch(r.resources, q.Resource, budget)
		case kubernetes:
			rm = kubeResource(r.resources, q.Resource)
		case firestore, storage, realtime:
			rm = known(slices.ContainsFunc(r.resources, func(rule string) bool { return rulePath(rule, q.Resource, platform == realtime) }))
		}
		if rm == no {
			continue
		}
		condition := guardMatch(r.guard, q.Context, budget)
		if r.unresolved {
			condition = unknown
		}
		if condition == no {
			continue
		}
		if condition == unknown || who == unknown || am == unknown || rm == unknown {
			if missing == nil || r.deny && !uncertain {
				missing = r.evidence
			}
			uncertain, possible = uncertain || r.deny, true
			continue
		}
		if r.deny {
			return Decision{Result: "Denied", Reason: "An explicit deny matches this request.", Evidence: r.evidence}
		}
		if allow == nil {
			allow = r.evidence
		}
	}
	// Firebase rules only add access, so one that allows settles the request.
	if allow == nil && (possible || uncertain) || uncertain && platform != firestore && platform != storage && platform != realtime {
		return Decision{Result: "Unknown", Reason: "A policy, binding or required context value could not be resolved.", Evidence: missing}
	}
	if allow != nil {
		outcome = Decision{Result: "Allowed", Reason: "A grant matches and no explicit deny matched in this scope.", Evidence: allow}
		if platform == googleIAM || platform == azureRBAC || platform == infrastructure {
			outcome.Result = "Assigned"
			outcome.Reason = "The captured declaration assigns this role. Operations inside the role are outside this model."
		}
	}
	return outcome
}

// A request for read or write asks for every operation that it stands for.
func (m model) decideParts(q Request, parts []string, platform string, budget *int) Decision {
	whole := q.Action
	var weakest Decision
	for _, part := range parts {
		q.Action = part
		d := m.decide(q, platform, budget)
		if d.Result == "No grant" {
			d.Reason = "No matching grant for " + part + ", which is part of " + whole + "."
			return d
		}
		if weakest.Result == "" || d.Result == "Unknown" {
			weakest = d
		}
	}
	return weakest
}

func (s *Scope) Evaluate(q Request) Answer {
	budget := 250000
	return s.evaluate(q, &budget)
}

func (s *Scope) evaluate(q Request, budget *int) Answer {
	if s.Platform == iam {
		q.Action = strings.ToLower(q.Action)
	}
	if len(q.Context) > 0 {
		normalized := make(map[string]string, len(q.Context))
		for k, v := range q.Context {
			normalized[strings.ToLower(k)] = v
		}
		q.Context = normalized
	}
	return Answer{Before: s.before.decide(q, s.Platform, budget), After: s.after.decide(q, s.Platform, budget)}
}

func (q Request) Valid() bool {
	if len(q.Context) > 32 || len(q.Identity) > 1024 || len(q.Action) > 1024 || len(q.Resource) > 2048 {
		return false
	}
	for _, v := range []string{q.Identity, q.Action, q.Resource} {
		if strings.TrimSpace(v) == "" || strings.ContainsAny(v, "*?\r\n\x00") {
			return false
		}
	}
	seen := map[string]bool{}
	for k, v := range q.Context {
		key := strings.ToLower(k)
		if k == "" || len(k) > 256 || len(v) > 2048 || seen[key] {
			return false
		}
		seen[key] = true
	}
	return true
}

func (a Answer) Change() string {
	if a.Before.Result == "Unknown" || a.After.Result == "Unknown" {
		return "Unknown"
	}
	grant := func(d Decision) bool { return d.Result == "Allowed" || d.Result == "Assigned" }
	if grant(a.Before) != grant(a.After) {
		if grant(a.After) {
			return "Gained"
		}
		return "Lost"
	}
	return "Unchanged"
}

func sortEvidence(a, b Evidence) int {
	return cmp.Or(strings.Compare(a.Path, b.Path), cmp.Compare(a.Line, b.Line), strings.Compare(a.Label, b.Label))
}
