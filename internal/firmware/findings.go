package firmware

import (
	"fmt"
	"strings"
)

// Finding keeps the original location, even when only the baseline has
// evidence. Missing coverage cannot establish a fix or a new regression.
// InChanges marks a finding that Changes also lists, so a page shows it once.
type Finding struct {
	Issue
	Status       string
	BaselineOnly bool `json:",omitempty"`
	InChanges    bool `json:",omitempty"`
}

func Uncompared(after Record, budgets []Budget) Comparison {
	c := Comparison{Limits: []string{"No comparison baseline selected"}}
	c.allocations(Record{}, after)
	if len(budgets) > 0 {
		b := after.Metrics()
		c.budgetFindings(nil, b, nil, after, budgets)
		c.Changes = checkBudgets(nil, b, nil, after, budgets)
	}
	for _, x := range after.Issues {
		c.Findings = append(c.Findings, Finding{Issue: x, Status: "Uncompared"})
	}
	return c
}

func (c *Comparison) findings(before, after Record, renames map[string]string) {
	if len(before.Issues)+len(after.Issues) == 0 {
		return
	}
	type key struct{ tool, id string }
	// UBSan log IDs include the line and column. Fall back to the same
	// diagnostic in the same file only when unique in both builds.
	type diagnostic struct{ path, text string }
	locations := func(r Record, moves map[string]string) map[diagnostic]int {
		index := map[diagnostic]int{}
		for i, x := range r.Issues {
			if x.Tool != "UBSan" || !strings.HasPrefix(x.ID, "ubsan-") || x.Path == "" {
				continue
			}
			p := x.Path
			if moves[p] != "" {
				p = moves[p]
			}
			d := diagnostic{p, x.Text}
			if _, exists := index[d]; exists {
				index[d] = -1
			} else {
				index[d] = i
			}
		}
		return index
	}
	old, newer := locations(before, renames), locations(after, nil)
	left := make(map[key]int, len(before.Issues))
	for i, x := range before.Issues {
		left[key{x.Tool, x.ID}] = i
	}
	matched := make([]bool, len(before.Issues))
	// Do not call a missing task fixed if its entry symbol disappeared.
	roots := func(r Record) map[string]bool {
		known := map[string]bool{}
		if r.Has("elf-stack") {
			for _, s := range r.Stacks {
				if s.Native && len(s.Frames) > 0 {
					known[stackKey(s)] = true
				}
			}
		}
		return known
	}
	prevRoots, nextRoots := roots(before), roots(after)
	limited := map[string]bool{}
	add := func(x, y Issue) {
		issue := y
		if y.ID == "" {
			issue = x
		}
		coverage, kind, name := "issues", "Finding", issue.ID
		switch issue.Tool {
		case "UBSan":
			coverage, kind, name = "ubsan", "Runtime report", "UBSan"
		case "ELF stack":
			coverage, name = "elf-stack", "ELF stack"
		}
		status := "Existing"
		switch {
		case x.ID == "" && (!before.Has(coverage) || issue.Root != "" && !prevRoots[issue.Root]) || y.ID == "" && (!after.Has(coverage) || issue.Root != "" && !nextRoots[issue.Root]):
			status = "Uncompared"
			if !limited[coverage] {
				c.Limits = append(c.Limits, "Incomplete "+coverage+" coverage. Unmatched records excluded.")
				limited[coverage] = true
			}
		case x.ID == "":
			status = "New"
		case y.ID == "":
			status = "Resolved"
		case y.Severity > x.Severity:
			status = "Worsened"
		case y.Severity < x.Severity:
			status = "Improved"
		}
		// Changes lists every compared finding that changed.
		listed := status != "Uncompared" && (status != "Existing" || x.Text != y.Text)
		c.Findings = append(c.Findings, Finding{issue, status, y.ID == "", listed})
		if !listed {
			return
		}
		value := func(i Issue) string {
			if i.ID == "" {
				return ""
			}
			return fmt.Sprintf("%d · %s", i.Severity, i.Text)
		}
		c.Changes = append(c.Changes, Delta{kind, name, value(x), value(y), issue.Path, issue.Line, y.ID == "", status == "New" || status == "Worsened"})
	}
	for i, y := range after.Issues {
		j, ok := left[key{y.Tool, y.ID}]
		if !ok && y.Tool == "UBSan" {
			d := diagnostic{y.Path, y.Text}
			if n, found := newer[d]; found && n == i {
				j, ok = old[d]
				ok = ok && j >= 0
			}
		}
		var x Issue
		if ok && !matched[j] {
			x = before.Issues[j]
			matched[j] = true
		}
		add(x, y)
	}
	for i, x := range before.Issues {
		if !matched[i] {
			add(x, Issue{})
		}
	}
}

// Classify excess bytes just like diagnostics. A missing measurement or a
// partial stack estimate never establishes that an overrun was fixed.
func excess(tool, name string, x usage, old bool, y usage, now bool) (Finding, bool) {
	a, b := x.used-x.capacity, y.used-y.capacity
	if a <= 0 && b <= 0 {
		return Finding{}, false
	}
	status := "Existing"
	switch {
	case !old || !now:
		status = "Uncompared"
	case a <= 0:
		status = "New"
	case b <= 0:
		status = "Resolved"
	case a < b:
		status = "Worsened"
	case a > b:
		status = "Improved"
	}
	value := y
	if b <= 0 {
		value = x
	}
	issue := Issue{Tool: tool, ID: Identity([]string{tool, name}), Severity: 2, Text: fmt.Sprintf("%s · %s / %s B · %s B over", name, Digits(value.used), Digits(value.capacity), Digits(value.used-value.capacity))}
	return Finding{Issue: issue, Status: status, BaselineOnly: b <= 0}, true
}

func (c *Comparison) budgetFindings(a, b map[string]int64, before *Record, after Record, budgets []Budget) {
	for _, rule := range budgets {
		if rule.Target != after.Build.Target || rule.Maximum == nil {
			continue
		}
		x, old := a[rule.Metric]
		y, now := b[rule.Metric]
		partial := before != nil && before.partialStack(rule.Metric)
		if partial {
			old = false
			x = 0
		}
		if after.partialStack(rule.Metric) {
			now = false
			y = 0
		}
		if f, over := excess("Budget", rule.Metric, usage{x, *rule.Maximum}, old, usage{y, *rule.Maximum}, now); over {
			// checkBudgets lists a current overrun unless either stack estimate is partial.
			f.InChanges = now && !partial && y > *rule.Maximum
			c.Findings = append(c.Findings, f)
		}
	}
}
