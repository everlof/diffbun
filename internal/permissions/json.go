package permissions

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// Keep the location of each value in the input, including repeated identical
// strings in different statements. Reject duplicates instead of silently using
// the last value. Advance the line counter only once over each byte.
type node struct {
	line  int
	value any
}
type object map[string]node

func (n node) fields() object { m, _ := n.value.(object); return m }
func (n node) text() string   { v, _ := n.value.(string); return v }
func (n node) list() []node {
	if a, ok := n.value.([]node); ok {
		return a
	}
	if n.line == 0 {
		return nil
	}
	return []node{n}
}

// MayContainJSON also accepts a single removed line. Escaped keys are
// possible in JSON and need the actual decoder.
func MayContainJSON(text string) bool {
	return providerHint(text) || strings.Contains(text, `"Statement"`) || strings.Contains(text, `"manifest_version"`) || strings.Contains(text, `"Resources"`) ||
		strings.Contains(text, `".read"`) || strings.Contains(text, `".write"`) || strings.Contains(text, `\u`)
}

func readJSON(data []byte) (Snapshot, bool) {
	if !json.Valid(data) {
		return Snapshot{}, false
	}
	if !MayContainJSON(string(data)) {
		return Snapshot{}, true
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	pos, line := 0, 1
	var next func(int) (node, bool)
	next = func(depth int) (node, bool) {
		if depth > 64 {
			return node{}, false
		}
		token, err := decoder.Token()
		if err != nil {
			return node{}, false
		}
		end := int(decoder.InputOffset())
		line += bytes.Count(data[pos:end], []byte{'\n'})
		pos = end
		n := node{line, token}
		switch token {
		case json.Delim('{'):
			m := object{}
			for decoder.More() {
				key, err := decoder.Token()
				name, ok := key.(string)
				if err != nil || !ok || m[name].line != 0 {
					return node{}, false
				}
				child, ok := next(depth + 1)
				if !ok {
					return node{}, false
				}
				m[name] = child
			}
			n.value = m
		case json.Delim('['):
			var a []node
			for decoder.More() {
				child, ok := next(depth + 1)
				if !ok {
					return node{}, false
				}
				a = append(a, child)
			}
			n.value = a
		default:
			return n, true
		}
		_, err = decoder.Token()
		return n, err == nil
	}
	root, ok := next(0)
	if !ok {
		return Snapshot{}, false
	}
	fields := root.fields()
	switch {
	case fields["resource"].fields() != nil:
		return terraformJSON(fields["resource"].fields())
	case fields["Resources"].fields() != nil:
		return templatePolicies(fields["Resources"].fields())
	case fields["Statement"].line != 0:
		return readIAM(fields["Statement"])
	case fields["manifest_version"].line != 0:
		return readExtension(fields)
	case fields["apiVersion"].line != 0 || fields["resources"].line != 0 || fields["bindings"].line != 0 || fields["type"].line != 0 && strings.EqualFold(fields["type"].text(), "Microsoft.Authorization/roleAssignments"):
		return readProvider(fields)
	case fields["rules"].fields() != nil:
		return readDatabase(fields["rules"].fields())
	}
	return Snapshot{}, true
}

func readExtension(fields object) (Snapshot, bool) {
	s := snapshot(extension)
	for _, key := range []string{"permissions", "host_permissions", "optional_permissions", "optional_host_permissions"} {
		if fields[key].line == 0 {
			continue
		}
		items, ok := fields[key].value.([]node)
		if !ok {
			return Snapshot{}, false
		}
		for _, item := range items {
			label := item.text()
			broad := label == "<all_urls>" || strings.Contains(label, "://*/*") || label == "debugger" || label == "nativeMessaging"
			if label == "" || !s.add(key+" "+label, Rule{Label: label, Value: key + " → " + label, Line: item.line, Broad: broad && !strings.HasPrefix(key, "optional")}) {
				return Snapshot{}, false
			}
		}
	}
	return s, true
}

// IAM accepts either a single string or a set. Array ordering, statement order
// and whitespace must not cause an access warning.
func iamSet(n node) (string, bool) {
	var names []string
	for _, item := range n.list() {
		if item.text() == "" {
			return "", false
		}
		names = append(names, item.text())
	}
	return sorted(names), len(names) > 0
}

func principal(n node, template bool) (string, bool) {
	set := func(value node) (string, bool) {
		if !template {
			return iamSet(value)
		}
		var values []string
		for _, item := range value.list() {
			name, ok := templateString(item)
			if !ok {
				return "", false
			}
			values = append(values, name)
		}
		return sorted(values), len(values) > 0
	}
	if n.fields() == nil || n.fields()["Ref"].line != 0 || n.fields()["Fn::GetAtt"].line != 0 || n.fields()["Fn::Sub"].line != 0 {
		return set(n)
	}
	var names []string
	for key, part := range n.fields() {
		set, ok := set(part)
		if !ok {
			return "", false
		}
		names = append(names, key+": "+set)
	}
	return sorted(names), len(names) > 0
}

func condition(n node) any {
	switch v := n.value.(type) {
	case object:
		fields := map[string]any{}
		for key, child := range v {
			fields[key] = condition(child)
		}
		return fields
	case []node:
		values := make([]any, len(v))
		for i, child := range v {
			values[i] = condition(child)
		}
		if len(values) > 0 && allStrings(values) {
			slices.SortFunc(values, func(a, b any) int { return cmp.Compare(a.(string), b.(string)) })
		}
		return values
	default:
		return v
	}
}

func allStrings(v []any) bool {
	for _, value := range v {
		if _, ok := value.(string); !ok {
			return false
		}
	}
	return true
}

type PatternComparison struct {
	Before       []string `json:"before"`
	After        []string `json:"after"`
	ExceptBefore bool     `json:"exceptBefore,omitempty"`
	ExceptAfter  bool     `json:"exceptAfter,omitempty"`
}

type iamScope struct {
	Kind, Target                                    string
	NotAction                                       bool
	Owner, Identity, Actions, Condition             string
	Resources                                       []iamResource
	PrincipalLine                                   int
	WildcardAction, WildcardPrincipal, AllResources bool
}

// First cancel identical statements, including a renamed Sid. Compare the
// remaining statements by Sid, or directly for a single anonymous pair.
// For multiple anonymous edits, pair only unique stable actions or resources.
func matchStatements(before, after Snapshot) (Snapshot, Snapshot) {
	unmatched := func(side, other Snapshot, prefix string) Snapshot {
		known := make(map[string]bool, len(other.Rules))
		for _, r := range other.Rules {
			known[r.IAM.Owner+"\x00"+r.Value] = true
		}
		result := side
		result.Rules = make(map[string]Rule)
		anonymous := map[string][]Rule{}
		for key, r := range side.Rules {
			if known[r.IAM.Owner+"\x00"+r.Value] {
				continue
			}
			if strings.HasPrefix(key, "anonymous:") {
				anonymous[r.IAM.Owner] = append(anonymous[r.IAM.Owner], r)
				continue
			}
			result.Rules[key] = r
		}
		for owner, items := range anonymous {
			if len(items) == 1 {
				result.Rules["anonymous:"+owner] = items[0]
				continue
			}
			for _, r := range items {
				result.Rules[prefix+owner+"\x00"+r.Value] = r
			}
		}
		return result
	}
	a, b := unmatched(before, after, "old:"), unmatched(after, before, "new:")
	if len(a.Rules) > 1 || len(b.Rules) > 1 {
		pairAnonymous(a.Rules, b.Rules)
	}
	return a, b
}

// Index each side once per pass. Do not zip by source order: moving a
// statement should never change the permission it is compared against.
func pairAnonymous(before, after map[string]Rule) {
	type signature struct {
		owner, effect, identity, value string
		except                         bool
	}
	index := func(rules map[string]Rule, byResource bool) map[signature]string {
		var keys map[signature]string
		for key, r := range rules {
			if !strings.HasPrefix(key, "old:") && !strings.HasPrefix(key, "new:") && !strings.HasPrefix(key, "anonymous:") {
				continue
			}
			if before[key].Line != 0 && after[key].Line != 0 {
				continue
			}
			if keys == nil {
				keys = make(map[signature]string)
			}
			sig := signature{r.IAM.Owner, r.Level, r.IAM.Identity, r.IAM.Actions, r.IAM.NotAction}
			if byResource {
				sig.value = strings.Join(resourcePatterns(r.IAM.Resources), "\x00")
			}
			if _, duplicate := keys[sig]; duplicate {
				keys[sig] = ""
			} else {
				keys[sig] = key
			}
		}
		return keys
	}
	for _, byResource := range []bool{false, true} {
		a, b := index(before, byResource), index(after, byResource)
		for sig, left := range a {
			right := b[sig]
			if left == "" || right == "" {
				continue
			}
			after[left] = after[right]
			delete(after, right)
		}
	}
}

func readIAM(statements node) (Snapshot, bool) {
	s := snapshot(iam)
	if !addIAM(s, statements, policyContext{}) || len(s.Rules) == 0 && len(s.Unknown) > 0 {
		return Snapshot{}, false
	}
	return s, true
}

func addIAM(s Snapshot, statements node, ctx policyContext) bool {
	if statements.line == 0 {
		return false
	}
	for _, item := range statements.list() {
		fields := item.fields()
		if addStatement(s, fields, ctx) {
			continue
		}
		// Keep the failure localized to its owner and identity. The opposite
		// revision must not turn a failed read into a removal or addition.
		if sid := fields["Sid"].text(); sid != "" {
			s.Unknown["sid:"+ctx.name+"\x00"+sid] = true
		} else {
			s.opaque(ctx.name, item)
		}
	}
	return true
}

func (s Snapshot) opaque(owner string, item node) {
	key := "anonymous:" + owner
	data, _ := json.Marshal(condition(item))
	sum := sha256.Sum256(data)
	s.Opaque[key] = append(s.Opaque[key], hex.EncodeToString(sum[:]))
	s.Unknown[key] = true
}

func addStatement(s Snapshot, fields object, ctx policyContext) bool {
	effect := fields["Effect"].text()
	if effect != "Allow" && effect != "Deny" {
		return false
	}
	action := fields["Action"]
	negative := fields["NotAction"].line != 0
	if negative {
		if action.line != 0 {
			return false
		}
		action = fields["NotAction"]
	}
	actions, ok := iamSet(action)
	if !ok || fields["NotPrincipal"].line != 0 || fields["NotResource"].line != 0 {
		return false
	}
	actor, resource := cmp.Or(ctx.identity, "attached identity"), cmp.Or(ctx.target, "attached resource")
	if fields["Principal"].line != 0 {
		actor, ok = principal(fields["Principal"], ctx.name != "")
		if !ok || ctx.identity != "" {
			return false
		}
	}
	var resources []iamResource
	if fields["Resource"].line != 0 {
		var patterns []string
		for _, n := range fields["Resource"].list() {
			pattern := n.text()
			if ctx.name != "" {
				pattern, ok = templateString(n)
				if !ok {
					return false
				}
			}
			if pattern == "" {
				return false
			}
			resources = append(resources, iamResource{pattern, n.line, lambdaPattern(pattern, ctx.functions)})
			patterns = append(patterns, pattern)
		}
		if len(patterns) == 0 {
			return false
		}
		resource = sorted(patterns)
	} else if fields["Principal"].line == 0 {
		return false
	}
	display := actions
	if negative {
		display = "all applicable actions except " + actions
	}
	value := effect + " " + actor + " → " + display + " on " + resource
	if ctx.target != "" && resource != ctx.target {
		value += " (attached to " + ctx.target + ")"
	}
	var guard string
	if cond := fields["Condition"]; cond.line != 0 {
		if cond.fields() == nil {
			return false
		}
		canonical, _ := json.Marshal(condition(cond))
		guard = string(canonical)
		value += " if " + guard
	}
	sid := fields["Sid"].text()
	label := cmp.Or(sid, ctx.name, actions)
	key := "sid:" + ctx.name + "\x00" + sid
	if sid == "" {
		key = "anonymous:" + strconv.Itoa(len(s.Rules))
	}
	scope := iamScope{
		Owner: ctx.name, Identity: actor, Target: ctx.target, Resources: resources, Condition: guard, NotAction: negative, Kind: ctx.kind,
		PrincipalLine:     fields["Principal"].line,
		Actions:           actions,
		WildcardAction:    strings.ContainsAny(actions, "*?"),
		WildcardPrincipal: strings.ContainsAny(actor, "*?"),
		AllResources:      slices.Contains(strings.Split(resource, ", "), "*"),
	}

	return s.add(key, Rule{Label: label, Value: value, Line: action.line, Level: effect, IAM: scope})
}

func actionPatterns(actions string) []string {
	if actions == "" {
		return nil
	}
	return strings.Split(strings.ToLower(actions), ", ")
}

func (c *Change) iamChange() {
	a, b := c.Before, c.After
	if c.specialPolicyChange() {
		return
	}
	if !a.IAM.NotAction && !b.IAM.NotAction && a.IAM.Target == b.IAM.Target && c.lambdaChange() {
		return
	}
	title := "Statement changed"
	if a.IAM.NotAction != b.IAM.NotAction || !strings.EqualFold(a.IAM.Actions, b.IAM.Actions) {
		c.Actions = &PatternComparison{
			Before: actionPatterns(a.IAM.Actions), After: actionPatterns(b.IAM.Actions),
			ExceptBefore: a.IAM.NotAction, ExceptAfter: b.IAM.NotAction,
		}
	}
	if a.Line > 0 && b.Line > 0 && a.Level == b.Level && c.scopeChange() {
		return
	}
	switch {
	case a.Level == "Deny" && b.Level != "Deny":
		title = "Explicit deny removed"
		c.High = true
	case b.Level == "Allow" && b.IAM.NotAction && a.Line == 0:
		title = "Allow with action exclusions added"
		c.High = true
	case b.Level == "Allow" && b.IAM.WildcardPrincipal && !a.IAM.WildcardPrincipal:
		title = "Wildcard principal introduced"
		c.High = true
	case b.Level == "Allow" && (b.IAM.WildcardAction && !a.IAM.WildcardAction || b.IAM.AllResources && !a.IAM.AllResources ||
		b.IAM.Actions == "*" && a.IAM.Actions != "*"):
		title = "Wildcard allow introduced"
		c.High = true
	case b.Level == "Allow" && a.IAM.Condition != "" && b.IAM.Condition == "":
		title = "Allow condition removed"
		c.High = true
	case a.Level == "":
		title = b.Level + " added"
	case b.Level == "":
		title = a.Level + " removed"
	case a.Level == "Allow" && b.Level == "Deny":
		title = "Allow changed to a deny"
	case b.Level == "Deny":
		title = "Explicit deny changed"
	case b.IAM.WildcardAction || b.IAM.WildcardPrincipal || b.IAM.AllResources:
		title = "Wildcard allow changed"
	}
	c.Title = title + " · " + cmp.Or(b.Label, a.Label)
	c.Detail = "This compares one statement. Other policies, conditions and explicit denies can change effective access."
}
