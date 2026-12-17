package analysis

import (
	"cmp"
	"maps"
	"slices"
)

// Compare the two sets of changes against one common base. Line numbers are
// navigation anchors only. A hunk can move or disappear on the next push.
type Evolution struct {
	State      string `json:"state"`
	Confidence string `json:"confidence"`
	Kind       string `json:"kind"`
	Owner      string `json:"owner"`
	Before     string `json:"before"`
	After      string `json:"after"`
}

func (e Engine) Evolution(base, saved, head Snapshot, test bool) []Evolution {
	original, current := collect(base, nil), collect(head, nil)
	changes := func(side scopeFacts) map[string]Finding {
		result := map[string]Finding{}
		for _, f := range e.compareFacts(original, side, nil, nil, test) {
			if f.Owner == "" {
				continue
			}
			key := f.Owner + "\x00" + f.Kind + "\x00" + f.Subject
			// A later push may bind the result again without restoring its
			// check. Track the same call through that partial repair.
			if f.checkedCall != "" {
				key = f.Owner + "\x00Error result discarded\x00" + f.checkedCall
			}
			result[key] = f
		}
		return result
	}
	previous := collect(saved, nil)
	old, now := changes(previous), changes(current)
	for k := range old {
		if _, ok := now[k]; !ok {
			now[k] = Finding{}
		}
	}
	var result []Evolution
	// A vanished or ambiguous declaration isn't proof that an old check is back.
	restored := map[string]string{}
	for k, v := range original.edits {
		if v.line == 0 {
			continue
		}
		if k.kind == "guard" && retainedGuard(original, current, k, v) {
			restored[callOwner(k.owner)+"\x00"+k.kind+"\x00"+k.subject] = "The check is present in a different form."
			continue
		}
		if got, ok := current.edits[k]; ok && got.line > 0 && got.fact == v.fact {
			restored[callOwner(k.owner)+"\x00"+k.kind+"\x00"+k.subject] = ""
		}
	}
	// Additions have no corresponding fact in the base revision.
	for key := range previous.edits {
		if key.kind != "input" && key.kind != "webProperty" || current.owners[key.owner] == 0 {
			continue
		}
		if _, present := original.edits[key]; present {
			continue
		}
		if key.kind == "webProperty" && current.edits[factKey{key.owner, "webContract", key.owner.name}].line == 0 {
			continue
		}
		if _, present := current.edits[key]; !present {
			restored[callOwner(key.owner)+"\x00"+key.kind+"\x00"+key.subject] = ""
		}
	}
	for _, k := range slices.Sorted(maps.Keys(now)) {
		a, b := old[k], now[k]
		state := "Changed"
		before, after := a.After, b.After
		switch {
		case a.Kind == "":
			state = "Introduced"
			before = b.Before
		case b.Kind == "":
			state = "Needs review"
			after = "No matching finding"
			if detail, ok := restored[a.Owner+"\x00"+a.FactKind+"\x00"+a.Subject]; ok {
				state = "Resolved"
				after = cmp.Or(detail, a.Before)
			}
		case a.Before == b.Before && a.After == b.After:
			if a.Confidence == b.Confidence && a.Evidence == b.Evidence {
				state = "Unchanged"
			} else {
				before, after = cmp.Or(a.Evidence, a.After), cmp.Or(b.Evidence, b.After)
			}
		case expanded(a.Cases, b.Cases):
			state = "Expanded"
		}
		result = append(result, Evolution{state, cmp.Or(b.Confidence, a.Confidence), cmp.Or(b.Kind, a.Kind), cmp.Or(b.Owner, a.Owner), before, after})
	}
	return result
}

// The predicate is constant between successive threshold samples. A strict
// superset means that additional integer inputs now differ from the base.
func expanded(a, b []Case) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	changed := func(cases []Case, n int64) bool {
		i, found := slices.BinarySearchFunc(cases, n, func(c Case, v int64) int { return cmp.Compare(c.Input, v) })
		if !found && i > 0 {
			i--
		}
		return cases[i].Before != cases[i].After
	}
	more := false
	for _, xs := range [][]Case{a, b} {
		for _, c := range xs {
			prev, next := changed(a, c.Input), changed(b, c.Input)
			if prev && !next {
				return false
			}
			if next && !prev {
				more = true
			}
		}
	}
	return more
}
