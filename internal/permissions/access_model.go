package permissions

import (
	"cmp"
	"maps"
	"path"
	"slices"
	"strings"
)

// Both sides come from the frozen review. Related manifests may be loaded
// from pinned commits on demand, but never from a later working directory.
type Document struct {
	Path          string
	Before, After Snapshot
	Related       bool
	Incomplete    bool
}

type Scope struct {
	Label         string    `json:"label"`
	Platform      string    `json:"platform"`
	Identities    []string  `json:"identities"`
	Keys          []string  `json:"keys,omitempty"`
	Partial       bool      `json:"partial,omitempty"`
	Examples      []Example `json:"examples,omitempty"`
	before, after model
}

type Example struct {
	Request
	Change string `json:"change"`
	Before string `json:"before"`
	After  string `json:"after"`
}

type locatedRule struct {
	rule  Rule
	site  Evidence
	edges map[string]int
}

func (d Document) Platform() string { return cmp.Or(d.After.Platform, d.Before.Platform) }
func (d Document) RBAC() bool       { return d.Platform() == kubernetes }
func (d Document) Simulatable() bool {
	switch d.Platform() {
	case iam, kubernetes, googleIAM, azureRBAC, infrastructure, firestore, storage, realtime, actions:
		return true
	}
	return false
}

func BuildScopes(documents []Document) []Scope {
	return buildScopes(documents, true)
}

// CurrentScopes evaluates saved requests against captured heads. No earlier
// revision, identity listing or search for example requests is needed here.
func CurrentScopes(documents []Document) []Scope {
	return buildScopes(documents, false)
}

func buildScopes(documents []Document, compare bool) []Scope {
	groups := map[string][]Document{}
	for _, d := range documents {
		if !d.Simulatable() {
			continue
		}
		name := d.Path
		if d.RBAC() {
			name = path.Dir(name) + "/"
		}
		groups[name] = append(groups[name], d)
	}
	var scopes []Scope
	budget := 300000
	for _, label := range slices.Sorted(maps.Keys(groups)) {
		docs := groups[label]
		platform := docs[0].Platform()
		s := Scope{Label: label, Platform: platform}
		s.after = compileModel(platform, docs, true)
		if !compare {
			s.Partial = s.after.partial
			scopes = append(scopes, s)
			continue
		}
		s.before = compileModel(platform, docs, false)
		s.Partial = s.before.partial || s.after.partial
		s.examples(&budget)
		if len(s.Identities) > 0 {
			scopes = append(scopes, s)
		}
	}
	return scopes
}

func compileModel(platform string, docs []Document, head bool) model {
	var m model
	var entries []locatedRule
	for _, d := range docs {
		side := d.Before
		if head {
			side = d.After
		}
		if d.Incomplete || len(side.Unknown) > 0 || side.Platform != "" && side.Platform != platform {
			m.partial = true
		}
		if side.Platform != platform {
			continue
		}
		if platform == actions {
			m.workflow(d.Path, side)
			continue
		}
		for _, r := range side.Rules {
			if len(entries) >= 4096 {
				m.partial = true
				break
			}
			entries = append(entries, locatedRule{r, Evidence{d.Path, r.Line, r.Label}, side.Edges})
		}
	}
	slices.SortFunc(entries, func(a, b locatedRule) int { return sortEvidence(a.site, b.site) })
	if platform == kubernetes {
		m.bind(entries)
		return m
	}
	for _, entry := range entries {
		r := entry.rule
		switch platform {
		case iam:
			m.iam(entry)
		case firestore, storage, realtime:
			op, target, _ := strings.Cut(r.Label, " ")
			for i, who := range []string{"Signed out", "Different UID", "Matching UID"} {
				if r.Level != "unknown" && matchResult(r.Level, i) != "Allows" {
					continue
				}
				site := entry.site
				var trace []Evidence
				if r.HelperLine != 0 {
					trace = append(trace, Evidence{site.Path, r.HelperLine, r.Definition})
				}
				trace = append(trace, site)
				m.add(accessRule{identities: []string{who}, actions: []string{op}, resources: []string{target}, unresolved: r.Level == "unknown", evidence: trace})
			}
		default:
			if g := r.Grant; g != nil {
				targets := g.Resources
				if len(targets) == 0 {
					targets = []string{"declared scope"}
				}
				m.add(accessRule{identities: g.Subjects, actions: []string{g.Role}, resources: targets, evidence: []Evidence{entry.site}, unresolved: g.Conditional})
			}
		}
	}
	return m
}

func (m *model) iam(entry locatedRule) {
	r, scope := entry.rule, entry.rule.IAM
	if scope.Kind != "" {
		// A named template, managed ARN or boundary may restrict or extend
		// grants on the same actor. Its contents cannot be assumed here.
		m.partial = true
		return
	}
	identities := strings.Split(scope.Identity, ", ")
	targets := resourcePatterns(scope.Resources)
	if len(targets) == 0 {
		targets = []string{cmp.Or(scope.Target, "attached resource")}
	}
	guard, valid := parseFilters(scope.Condition)
	site := entry.site
	site.Label = cmp.Or(scope.Owner, site.Label) + " · " + r.Level + " " + scope.Actions
	if scope.NotAction {
		site.Label = cmp.Or(scope.Owner, r.Label) + " · " + r.Level + " except " + scope.Actions
	}
	ops := actionPatterns(scope.Actions)
	for _, actor := range identities {
		if len(m.rules) >= 2048 {
			m.partial = true
			return
		}
		name, via, _ := strings.Cut(actor, " via ")
		for _, prefix := range []string{"AWS: ", "Service: ", "Federated: ", "CanonicalUser: "} {
			name = strings.TrimPrefix(name, prefix)
		}
		var evidence []Evidence
		if line := entry.edges[actor]; via != "" && line > 0 {
			evidence = append(evidence, Evidence{site.Path, line, actor})
		}
		parent := cmp.Or(via, name)
		if line := entry.edges[scope.Owner+"\x00"+parent]; line > 0 {
			evidence = append(evidence, Evidence{site.Path, line, parent + " → " + scope.Owner})
		} else if scope.PrincipalLine > 0 {
			evidence = append(evidence, Evidence{site.Path, scope.PrincipalLine, "Principal " + actor})
		}
		evidence = append(evidence, site)
		m.add(accessRule{identities: []string{name}, actions: ops, resources: targets, except: scope.NotAction, deny: r.Level == "Deny", guard: guard, evidence: evidence, unresolved: !valid || scope.Identity == "attachment unknown"})
	}
}

func (m *model) workflow(file string, s Snapshot) {
	for _, name := range slices.Sorted(maps.Keys(s.Jobs)) {
		rule := s.Rules[name]
		var trace []Evidence
		if rule.Line == 0 {
			rule = s.Rules["Workflow"]
			trace = append(trace, Evidence{file, s.Jobs[name], name + " inherits workflow permissions"})
		}
		if rule.Line == 0 || s.Unknown[name] {
			m.add(accessRule{identities: []string{name}, unresolved: true, evidence: trace})
			continue
		}
		trace = append(trace, Evidence{file, rule.Line, rule.Label + " · " + rule.Value})
		for _, permission := range strings.Split(rule.Value, ", ") {
			key, level, _ := strings.Cut(permission, ": ")
			if strings.HasSuffix(key, "-all") {
				level = strings.TrimSuffix(key, "-all")
				key = "*"
			}
			if level != "read" && level != "write" {
				continue
			}
			ops := []string{level}
			if level == "write" && key != "id-token" {
				ops = append(ops, "read")
			}
			m.add(accessRule{identities: []string{name}, actions: ops, resources: []string{key}, evidence: trace})
		}
	}
}

func (m *model) bind(entries []locatedRule) {
	roles := map[string][]locatedRule{}
	for _, e := range entries {
		if g := e.rule.Grant; g != nil && g.Kind == "rules" {
			roles[g.Role] = append(roles[g.Role], e)
		}
	}
	for _, e := range entries {
		g := e.rule.Grant
		if g == nil || g.Kind != "binding" {
			continue
		}
		matched := roles[g.Role]
		if len(matched) == 0 {
			m.add(accessRule{identities: g.Subjects, unresolved: true, evidence: []Evidence{e.site}})
			continue
		}
		for _, role := range matched {
			if len(m.rules) >= 2048 {
				m.partial = true
				return
			}
			if role.site.Path != matched[0].site.Path {
				m.partial = true
				continue
			}
			var targets []string
			for _, resource := range role.rule.Grant.Resources {
				targets = append(targets, g.Namespace+"/"+resource)
			}
			m.add(accessRule{identities: g.Subjects, actions: role.rule.Grant.Operations, resources: targets, evidence: []Evidence{e.site, role.site}})
		}
	}
}
