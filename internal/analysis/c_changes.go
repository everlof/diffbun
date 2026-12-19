package analysis

import "slices"

// CChange describes source declarations, never binary layout or compatibility.
type CChange struct {
	Name   string       `json:"name"`
	Before *CDefinition `json:"before,omitempty"`
	After  *CDefinition `json:"after,omitempty"`
}

func CPublic(d CDefinition, header bool) bool {
	if d.ScopeStart != 0 || d.Kind == "parameter" || d.Owner != "" && d.Kind != "field" && d.Kind != "enumerator" {
		return false
	}
	if header {
		return true
	}
	return !d.Local && d.Owner == "" && (d.Kind == "function" || d.Kind == "variable")
}

// Ambiguous conditional declarations and incomplete parses cannot establish
// additions or removals. Compare unique declarations from complete snapshots.
func CChanges(before, after *CDocument, header bool) []CChange {
	if before == nil || after == nil || before.Partial || after.Partial {
		return nil
	}
	index := func(doc *CDocument) map[string]*CDefinition {
		out := map[string]*CDefinition{}
		for i := range doc.Definitions {
			d := &doc.Definitions[i]
			if !CPublic(*d, header) {
				continue
			}
			key := d.Kind + "\x00" + d.Owner + "\x00" + d.Name
			if _, exists := out[key]; exists {
				out[key] = nil
			} else {
				out[key] = d
			}
		}
		return out
	}
	left, right := index(before), index(after)
	keys := make([]string, 0, len(left)+len(right))
	for key := range left {
		keys = append(keys, key)
	}
	for key := range right {
		if _, found := left[key]; !found {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	var changes []CChange
	for _, key := range keys {
		a, old := left[key]
		b, now := right[key]
		if old && a == nil || now && b == nil || a != nil && b != nil && a.Key == b.Key {
			continue
		}
		d := b
		if d == nil {
			d = a
		}
		name := d.Name
		if d.Owner != "" {
			name = d.Owner + "." + name
		}
		changes = append(changes, CChange{name, a, b})
	}
	return changes
}
