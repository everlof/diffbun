package permissions

import (
	"cmp"
	"slices"
	"strings"
)

func resourcePatterns(resources []iamResource) []string {
	values := make([]string, 0, len(resources))
	for _, r := range resources {
		values = append(values, r.Pattern)
	}
	slices.Sort(values)
	return slices.Compact(values)
}

func (c *Change) scopeChange() bool {
	a, b := c.Before.IAM, c.After.IAM
	var titles, details []string
	note := func(title string, d delta) {
		titles = append(titles, title)
		if d&uncertain != 0 {
			details = append(details, "Review this change manually. Its full effect is unknown.")
		}
		if c.After.Level == "Allow" && d&added != 0 || c.After.Level == "Deny" && d&removed != 0 {
			c.High = true
		}
	}
	if a.Identity != b.Identity {
		switch {
		case b.WildcardPrincipal && !a.WildcardPrincipal:
			note("Wildcard principal introduced", added)
		case !b.WildcardPrincipal && a.WildcardPrincipal:
			note("Wildcard principal removed", removed)
		default:
			if d := setChange(identities(a.Identity), identities(b.Identity)); d != 0 {
				note("Affected identities changed", d)
			}
		}
	}
	if a.Target != b.Target {
		note("Policy attachment changed", added|removed)
	}
	if !strings.EqualFold(a.Actions, b.Actions) || a.NotAction != b.NotAction {
		d := actionDelta(a, b)
		switch {
		case a.NotAction || b.NotAction:
			note("NotAction scope "+d.direction(), d)
			details = append(details, "NotAction lists exceptions within the applicable actions for these resources.")
		case d == added && !a.WildcardAction && b.WildcardAction && c.After.Level == "Allow":
			note("Wildcard allow introduced", d)
		case d != 0:
			note("Action patterns "+d.direction(), d)
		}
	}
	old, current := resourcePatterns(a.Resources), resourcePatterns(b.Resources)
	if !slices.Equal(old, current) {
		d := patternDelta(old, current)
		if d != 0 {
			note("Resource patterns "+d.direction(), d)
			c.Resources = &PatternComparison{Before: old, After: current}
			for _, r := range b.Resources {
				if _, found := slices.BinarySearch(old, r.Pattern); !found {
					c.After.Line = r.Line
					break
				}
			}
		}
	}
	if a.Condition != b.Condition {
		d, why := conditionDelta(a.Condition, b.Condition)
		if d != 0 {
			title := "Condition scope " + d.direction()
			if b.Condition == "" {
				title = c.After.Level + " condition removed"
			}
			note(title, d)
			if why != "" {
				details = append(details, why)
			}
		}
	}
	if len(titles) == 0 {
		return false
	}
	c.Title = strings.Join(titles, " · ") + " · " + c.After.Label
	details = append(details, "This compares one "+c.After.Level+" statement. Other policies and conditions can change effective access.")
	c.Detail = strings.Join(details, " ")
	return true
}

// A principal's type is written once, before the first of its names. Repeat it,
// so that a name stays the same when the one before it goes. Everyone and a
// whole account have two spellings each.
func identities(label string) []string {
	if label == "attachment unknown" {
		return nil
	}
	names, kind := strings.Split(label, ", "), ""
	for i, name := range names {
		if k, _, typed := strings.Cut(name, ": "); typed {
			kind = k + ": "
		} else {
			names[i] = kind + name
		}
		if p, ok := strings.CutPrefix(names[i], "AWS: "); ok {
			if id, whole := wholeAccount(p); whole || p == "*" {
				names[i] = id
			}
		}
	}
	return names
}

// Either side may list its exceptions instead. NotAction covers every string
// that no pattern matches, so it still compares exactly with an Action list.
func actionDelta(a, b iamScope) delta {
	before, after := actionPatterns(a.Actions), actionPatterns(b.Actions)
	if a.NotAction == b.NotAction {
		d := patternDelta(before, after)
		if a.NotAction {
			d = d.reverse()
		}
		return d
	}
	machine := globs{except: [2]bool{a.NotAction, b.NotAction}}
	for side, patterns := range [][]string{before, after} {
		for _, p := range patterns {
			if !machine.add(p, side, false) {
				return uncertain
			}
		}
	}
	return machine.compare()
}

func setChange(before, after []string) delta {
	d := delta(0)
	for _, x := range before {
		if !slices.Contains(after, x) {
			d |= removed
			break
		}
	}
	for _, x := range after {
		if !slices.Contains(before, x) {
			d |= added
			break
		}
	}
	return d
}

// These declarations affect a policy indirectly. They are never presented
// as complete expansions of an external policy or a live access decision.
func (c *Change) specialPolicyChange() bool {
	a, b := c.Before, c.After
	label := cmp.Or(b.Label, a.Label)
	switch cmp.Or(b.IAM.Kind, a.IAM.Kind) {
	case "boundary":
		c.Title = "Permissions boundary changed"
		c.High = a.Line != 0
		if b.Line == 0 {
			c.Title = "Permissions boundary removed"
		} else if a.Line == 0 {
			c.Title = "Permissions boundary added"
		}
		c.Detail = "A boundary caps identity-based permissions. Removing or replacing it may expose grants already attached to this identity."
	case "managed":
		c.Title = "Managed policy references changed"
		c.High = b.Line != 0 && setChange(strings.Split(a.Value, ", "), strings.Split(b.Value, ", "))&added != 0
		c.Detail = "Review the attached policies. Their definitions are outside this template."
	case "sam":
		c.Title = "SAM policy templates changed"
		c.High = b.Line != 0 && (a.Line == 0 || strings.Count(b.Value, "S3CrudPolicy ") > strings.Count(a.Value, "S3CrudPolicy "))
		if c.High && strings.Contains(b.Value, "S3CrudPolicy ") {
			c.Title = "SAM policy requests S3 writes and deletes"
		}
		c.Detail = "These are named policy templates on the function’s execution role. Generated policy documents are not expanded."
	default:
		return false
	}
	c.Title += " · " + label
	return true
}
