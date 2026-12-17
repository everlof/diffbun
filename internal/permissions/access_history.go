package permissions

import (
	"cmp"
	"maps"
	"slices"
)

type RiskUpdate struct {
	Path  string `json:"path"`
	Label string `json:"label"`
	State string `json:"state"`
}

// Compare both pushes to the same review base. A file missing from the
// checkpoint diff is unchanged. A file missing from the full diff reverted.
// Never use a missing or incomplete scan as evidence of remediation.
func RiskUpdates(full, since []Document) []RiskUpdate {
	type versions struct{ base, saved, head Snapshot }
	files := map[string]versions{}
	for _, d := range full {
		files[d.Path] = versions{d.Before, d.After, d.After}
	}
	for _, d := range since {
		v, ok := files[d.Path]
		if !ok {
			v.base = d.After
		}
		v.saved = d.Before
		v.head = d.After
		files[d.Path] = v
	}
	var result []RiskUpdate
	for _, file := range slices.Sorted(maps.Keys(files)) {
		v := files[file]
		old, now := risks(v.base, v.saved), risks(v.base, v.head)
		for key := range old {
			if _, exists := now[key]; !exists {
				now[key] = nil
			}
		}
		for _, key := range slices.Sorted(maps.Keys(now)) {
			a, b := old[key], now[key]
			state := "Changed"
			switch {
			case len(v.base.Unknown)+len(v.saved.Unknown)+len(v.head.Unknown) > 0 || len(a) > 1 || len(b) > 1:
				state = "Unknown"
			case len(a) == 0:
				state = "Introduced"
			case len(b) == 0:
				state = "Resolved"
			case a[0].After.Value == b[0].After.Value && a[0].Before.Value == b[0].Before.Value:
				state = "Unchanged"
			case a[0].Platform == iam && a[0].After.Level == b[0].After.Level && a[0].After.Level != "":
				change := Change{Platform: iam, Before: a[0].After, After: b[0].After}
				change.iamChange()
				if change.High && strictlyWider(change) {
					state = "Expanded"
				}
			}
			label := key
			if len(b) > 0 {
				label = b[0].Title
			} else if len(a) > 0 {
				label = a[0].Title
			}
			result = append(result, RiskUpdate{file, label, state})
			if len(result) >= 256 {
				return result
			}
		}
	}
	return result
}

func strictlyWider(c Change) bool {
	a, b := c.Before.IAM, c.After.IAM
	if a.Target != b.Target || a.Identity != b.Identity || a.NotAction != b.NotAction || a.Kind != "" || b.Kind != "" {
		return false
	}
	d := patternDelta(actionPatterns(a.Actions), actionPatterns(b.Actions))
	if a.NotAction {
		d = d.reverse()
	}
	d |= patternDelta(resourcePatterns(a.Resources), resourcePatterns(b.Resources))
	cond, _ := conditionDelta(a.Condition, b.Condition)
	d |= cond
	if c.After.Level == "Deny" {
		d = d.reverse()
	}
	return d == added
}

func risks(base, head Snapshot) map[string][]Change {
	result := map[string][]Change{}
	for _, c := range Compare(base, head) {
		if !c.High {
			continue
		}
		label := cmp.Or(c.Before.Label, c.After.Label)
		key := c.Platform + " · " + cmp.Or(c.Before.IAM.Owner, c.After.IAM.Owner) + " · " + label
		result[key] = append(result[key], c)
	}
	return result
}
