package permissions

import (
	"cmp"
	"maps"
	"slices"
	"strings"
)

// Only two paths can set the token permissions. Script strings and nested
// action inputs have no effect, even when they contain YAML-like text.
func readWorkflow(data []byte) (Snapshot, bool) {
	fields, ok := yamlDocument(data)
	if !ok {
		return Snapshot{}, false
	}
	s := snapshot(actions)
	s.Jobs = map[string]int{}
	s.readToken("Workflow", fields["permissions"])
	jobs := fields["jobs"]
	if jobs.line != 0 && jobs.fields() == nil {
		return Snapshot{}, false
	}
	for name, job := range jobs.fields() {
		label := "Job " + name
		s.Jobs[label] = job.line
		if job.fields() == nil {
			s.Unknown[label] = true
			continue
		}
		s.readToken(label, job.fields()["permissions"])
	}
	return s, len(s.Rules) > 0 || len(s.Unknown) == 0
}

func (s Snapshot) readToken(label string, n node) {
	if n.line == 0 {
		return
	}
	r := Rule{Label: label, Line: n.line}
	switch n.text() {
	case "read-all", "write-all":
		r.Value = n.text()
		r.Broad = r.Value == "write-all"
	default:
		if n.fields() == nil {
			s.Unknown[label] = true
			return
		}
		var levels []string
		for key, level := range n.fields() {
			switch level.text() {
			case "write", "read":
				levels = append(levels, key+": "+level.text())
				if level.text() == "write" {
					r.Broad = true
				}
			case "none":
			default:
				s.Unknown[label] = true
				return
			}
		}
		r.Value = cmp.Or(sorted(levels), "No permissions")
	}
	if !s.add(label, r) {
		s.Unknown[label] = true
	}
}

// Synthesize the inherited side only for a job whose override changed.
// Otherwise a workflow edit would produce a duplicate for every job.
func withInheritedJobs(side, other Snapshot) Snapshot {
	cloned := false
	for label, line := range side.Jobs {
		if side.Unknown[label] || side.Rules[label].Line != 0 || other.Rules[label].Line == 0 {
			continue
		}
		if !cloned {
			side.Rules = maps.Clone(side.Rules)
			cloned = true
		}
		inherited := side.Rules["Workflow"]
		inherited.Label, inherited.Line, inherited.Inherited = label, line, true
		if inherited.Value == "" {
			inherited.Value = "Default permissions unknown"
		}
		side.Rules[label] = inherited
	}
	return side
}

func (c *Change) tokenChange(before, after Snapshot) {
	a, b := c.Before, c.After
	title := "token permissions changed"
	switch {
	case b.Line == 0:
		title = "token settings removed"
	case b.Value == "write-all":
		title = "requests write-all"
		c.High = true
	case b.Broad && a.Value != "write-all":
		old := strings.Split(a.Value, ", ")
		for _, level := range strings.Split(b.Value, ", ") {
			if strings.HasSuffix(level, ": write") && !slices.Contains(old, level) {
				title = "requests " + level
				c.High = true
				break
			}
		}
	case a.Broad && !b.Broad && !b.Inherited:
		title = "drops explicit write access"
	}
	label := cmp.Or(b.Label, a.Label)
	// A job that stayed without a block of its own inherits the workflow's
	// setting instead (withInheritedJobs), so a missing side means the job itself.
	if _, kept := after.Jobs[label]; b.Line == 0 && label != "Workflow" && !kept {
		title = "removed"
	} else if _, existed := before.Jobs[label]; a.Line == 0 && label != "Workflow" && !existed {
		title = strings.TrimSuffix("added, "+title, ", token permissions changed")
	}
	if b.Inherited {
		if c.High {
			title = strings.Replace(title, "requests", "inherits", 1)
		} else {
			title = "now inherits token permissions"
		}
		c.After.Value = "Inherited · " + b.Value
		// The declaration that explains the transition is on the deleted side.
		c.After.Line = 0
	}
	if a.Inherited {
		c.Before.Value = "Inherited · " + a.Value
	}
	c.Title = label + " " + title
	c.Detail = "This compares GITHUB_TOKEN requests. Repository and event restrictions can affect the final token."
	if label == "Workflow" {
		scope := after
		if b.Line == 0 {
			scope = before
		}
		var jobs []string
		for name := range scope.Jobs {
			if !scope.Unknown[name] && scope.Rules[name].Line == 0 {
				jobs = append(jobs, strings.TrimPrefix(name, "Job "))
			}
		}
		if len(jobs) > 0 {
			slices.Sort(jobs)
			c.Detail = "Jobs using this setting include " + strings.Join(jobs[:min(8, len(jobs))], ", ") + ". " + c.Detail
		}
	}
}
