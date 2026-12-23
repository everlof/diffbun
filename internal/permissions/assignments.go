package permissions

import (
	"cmp"
	"slices"
	"strings"
)

const (
	kubernetes     = "Kubernetes RBAC"
	googleIAM      = "Google Cloud IAM"
	azureRBAC      = "Azure RBAC"
	infrastructure = "Terraform / OpenTofu"
	postgres       = "PostgreSQL"
)

// A role assignment is distinct from the permissions inside the role. Never
// treat an opaque role name as proof of individual API operations.
type Assignment struct {
	Subjects, Operations, Resources []string
	Role, Namespace, Kind           string
	Conditional                     bool
}

func (s Snapshot) assignment(key, label string, line int, g Assignment) {
	set := func(list ...string) []string {
		slices.Sort(list)
		return slices.Compact(list)
	}
	g.Subjects, g.Operations, g.Resources = set(g.Subjects...), set(g.Operations...), set(g.Resources...)
	// Two bindings of a role add up, and so do two grants on a table. Others
	// with the same name can't be told apart.
	if old, exists := s.Rules[key]; exists {
		delete(s.Rules, key)
		o := old.Grant
		if o == nil || g.Role != o.Role || g.Namespace != o.Namespace || g.Kind != o.Kind || g.Conditional != o.Conditional || !slices.Equal(g.Resources, o.Resources) ||
			!slices.Equal(g.Subjects, o.Subjects) && !slices.Equal(g.Operations, o.Operations) {
			s.Unknown[key] = true
			return
		}
		g.Subjects, g.Operations = set(slices.Concat(g.Subjects, o.Subjects)...), set(slices.Concat(g.Operations, o.Operations)...)
		line = old.Line
	}
	value := strings.Join(g.Subjects, ", ") + " → " + strings.Join(g.Operations, ", ") + " on " + strings.Join(g.Resources, ", ")
	if g.Role != "" {
		if len(g.Subjects) == 0 {
			value = g.Role + " → " + strings.Join(g.Operations, ", ") + " on " + strings.Join(g.Resources, ", ")
		} else {
			value = strings.Join(g.Subjects, ", ") + " → " + g.Role
			if len(g.Resources) > 0 {
				value += " on " + strings.Join(g.Resources, ", ")
			}
		}
	}
	if g.Namespace != "" {
		value += " in " + g.Namespace
	}
	if g.Conditional {
		value += " (conditional)"
	}
	if len(g.Subjects)+len(g.Operations)+len(g.Resources) > 256 || !s.add(key, Rule{Label: label, Line: line, Value: value, Grant: &g}) {
		s.Unknown[key] = true
	}
}

func (c *Change) assignmentChange() {
	a, b := c.Before, c.After
	title := "Permission changed"
	switch {
	case b.Line == 0:
		title = "Permission removed"
	case a.Line == 0:
		title = "Permission added"
		c.High = true
	default:
		x, y := a.Grant, b.Grant
		if x != nil && y != nil {
			d := setChange(x.Subjects, y.Subjects)
			if c.Platform == kubernetes {
				d |= patternDelta(x.Operations, y.Operations) | patternDelta(x.Resources, y.Resources)
			} else {
				d |= setChange(x.Operations, y.Operations) | setChange(x.Resources, y.Resources)
			}
			if x.Role != y.Role || x.Namespace != y.Namespace {
				d |= added | removed
			}
			if x.Conditional && !y.Conditional {
				d |= added
			}
			if !x.Conditional && y.Conditional {
				d |= removed
			}
			c.High = d&added != 0
			if d == added || d == removed {
				title = "Permission " + d.direction()
			}
		}
	}
	if (a.Grant != nil && a.Grant.Kind == "revoke") || (b.Grant != nil && b.Grant.Kind == "revoke") {
		title = "Revoke declaration changed"
		c.High = b.Line == 0 || a.Line != 0 && b.Line != 0
	}
	c.Title = title + " · " + cmp.Or(b.Label, a.Label)
	c.Detail = "This compares declared assignments. External role definitions and runtime restrictions are not evaluated."
	if c.Platform == kubernetes {
		c.Detail = "Roles grant operations through bindings. Check the namespace and the subjects that use this role."
	}
	if c.Platform == postgres {
		c.Detail = "SQL changes are compared as declarations. Migration order, role membership, ownership and row predicates require database context."
	}
	if a.Grant == nil && b.Grant == nil {
		c.Title = "Row security changed · " + cmp.Or(b.Label, a.Label)
		// A restrictive policy only takes rows away.
		opened := strings.Contains(a.Value, " as restrictive") && !strings.Contains(b.Value, " as restrictive")
		c.High = b.Broad || opened || (a.Level == "enable" || a.Level == "force") && b.Line == 0
	}
}

func stringsOf(n node) ([]string, bool) {
	var out []string
	for _, item := range n.list() {
		if item.text() == "" || len(item.text()) > 1024 {
			return nil, false
		}
		out = append(out, item.text())
	}
	return out, len(out) > 0
}

func readProvider(fields object) (Snapshot, bool) {
	if strings.HasPrefix(fields["apiVersion"].text(), "rbac.authorization.k8s.io/") {
		return readRBAC([]object{fields})
	}
	if fields["bindings"].line != 0 {
		s := snapshot(googleIAM)
		for _, item := range fields["bindings"].list() {
			binding := item.fields()
			role := binding["role"].text()
			if !strings.HasPrefix(role, "roles/") && !strings.Contains(role, "/roles/") {
				continue
			}
			members, ok := stringsOf(binding["members"])
			if !ok || binding["condition"].line != 0 {
				s.Unknown[role] = true
				continue
			}
			s.assignment(role, role, item.line, Assignment{Subjects: members, Role: role, Kind: "role"})
		}
		if len(s.Rules)+len(s.Unknown) > 0 {
			return s, true
		}
	}
	if fields["resources"].line != 0 || strings.EqualFold(fields["type"].text(), "Microsoft.Authorization/roleAssignments") {
		s := snapshot(azureRBAC)
		items := fields["resources"].list()
		if len(items) == 0 {
			items = []node{{1, fields}}
		}
		for _, item := range items {
			r := item.fields()
			if !strings.EqualFold(r["type"].text(), "Microsoft.Authorization/roleAssignments") {
				continue
			}
			props := r["properties"].fields()
			name := r["name"].text()
			id, role := props["principalId"].text(), props["roleDefinitionId"].text()
			scope := cmp.Or(r["scope"].text(), "deployment scope")
			if name == "" || id == "" || role == "" || props["condition"].line != 0 || strings.ContainsAny(name+id+role+scope, "[]") {
				s.Unknown[name] = true
				continue
			}
			s.assignment(name, name, item.line, Assignment{Subjects: []string{id}, Role: role, Resources: []string{scope}, Kind: "role"})
		}
		if len(s.Rules)+len(s.Unknown) > 0 {
			return s, true
		}
	}
	return Snapshot{}, true
}
