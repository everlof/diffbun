package permissions

import (
	"cmp"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
)

func concrete(pattern string) string {
	if !strings.ContainsAny(pattern, "*?") {
		return pattern
	}
	fill := "item"
	if strings.HasSuffix(pattern, ":*") {
		fill = "live"
	}
	if strings.HasSuffix(pattern, "*") && !strings.HasSuffix(pattern, "/*") && !strings.HasSuffix(pattern, ":*") {
		fill = "-example"
	}
	return strings.ReplaceAll(strings.ReplaceAll(pattern, "*", fill), "?", "x")
}

// Any number of segments. A request needs a path of its own.
var recursivePath = regexp.MustCompile(`\{\w+=\*\*\}`)

func sampleActions(rule accessRule, platform string) []string {
	var choices []string
	for _, op := range rule.actions {
		if len(choices) >= 8 {
			break
		}
		if !strings.ContainsAny(op, "*?") {
			choices = append(choices, op)
			continue
		}
		switch platform {
		case iam:
			for _, candidate := range []string{"s3:putobject", "s3:getobject", "s3:deleteobject", "lambda:invokefunction", "sts:assumerole", "kms:decrypt", "sqs:sendmessage", "sns:publish"} {
				budget := 4096
				if glob(op, candidate, &budget) == yes {
					choices = append(choices, candidate)
				}
			}
		case kubernetes:
			choices = append(choices, "get", "create", "delete")
		}
	}
	return choices
}

// Try a matching context and a counterexample. Always run both through the
// complete model; a second statement may make the apparent change irrelevant.
func sampleContexts(guard filters) []map[string]string {
	if len(guard) == 0 {
		return []map[string]string{nil}
	}
	if len(guard) > 32 {
		return nil
	}
	ctx, alternative := map[string]string{}, map[string]string{}
	for k, raw := range guard {
		vals := stringValues(raw)
		if len(vals) == 0 {
			continue
		}
		v, other := concrete(vals[0]), "other-example"
		if p, err := network(vals[0]); err == nil && strings.Contains(k.operator, "IpAddress") {
			first := p.Masked().Addr()
			v, other = first.String(), first.Prev().String()
		}
		if old, ok := ctx[k.key]; ok && old <= v {
			continue
		}
		ctx[k.key] = v
		switch v {
		case "true":
			alternative[k.key] = "false"
		case "false":
			alternative[k.key] = "true"
		default:
			alternative[k.key] = other
		}
	}
	return []map[string]string{ctx, alternative}
}

func (s *Scope) examples(budget *int) {
	actors, keys := map[string]bool{}, map[string]bool{}
	var first *Example
	seen := map[[4]string]bool{}
	for _, side := range []model{s.after, s.before} {
		for _, r := range side.rules {
			for k := range r.guard {
				if len(keys) < 32 {
					keys[k.key] = true
				}
			}
			for _, who := range r.identities {
				if who == "*" {
					who = "Other principal"
				}
				if len(actors) < 128 {
					actors[who] = true
				} else {
					s.Partial = true
				}
			}
			if r.unresolved || len(s.Examples) >= 24 || *budget <= 0 || len(seen) >= 256 {
				continue
			}
			contexts := sampleContexts(r.guard)
			operations := sampleActions(r, s.Platform)
			for _, id := range r.identities[:min(8, len(r.identities))] {
				if id == "*" {
					id = "Other principal"
				}
				if !actors[id] {
					continue
				}
				for _, op := range operations {
					for _, pattern := range r.resources[:min(8, len(r.resources))] {
						if *budget <= 0 || len(s.Examples) >= 24 || len(seen) >= 256 {
							break
						}
						target := concrete(pattern)
						if s.Platform == firestore || s.Platform == storage {
							target = recursivePath.ReplaceAllString(pattern, "example/item")
						}
						if pattern == "*" {
							target = "example"
							if s.Platform == iam && strings.HasPrefix(op, "s3:") {
								target = "arn:aws:s3:::example/item"
							}
							if s.Platform == actions {
								target = "contents"
							}
						}

						for _, ctx := range contexts {
							if *budget <= 0 || len(s.Examples) >= 24 || len(seen) >= 256 {
								break
							}
							q := Request{id, op, target, ctx}
							var signature string
							if len(ctx) > 0 {
								b, _ := json.Marshal(ctx)
								signature = string(b)
							}
							k := [4]string{id, op, target, signature}
							if seen[k] || !q.Valid() {
								continue
							}
							seen[k] = true
							result := s.evaluate(q, budget)
							if *budget < 0 {
								break
							}
							example := Example{q, result.Change(), result.Before.Result, result.After.Result}
							if first == nil {
								first = &example
							}
							if example.Change == "Gained" || example.Change == "Lost" {
								s.Examples = append(s.Examples, example)
								break
							}
						}
					}
				}
			}
		}
	}
	s.Identities = slices.Sorted(maps.Keys(actors))
	s.Keys = slices.Sorted(maps.Keys(keys))
	if *budget <= 0 || len(seen) >= 256 || len(s.Examples) >= 24 {
		s.Partial = true
	}
	s.findWitnesses(budget)
	if len(s.Examples) == 0 && first != nil {
		s.Examples = []Example{*first}
	}
	slices.SortFunc(s.Examples, func(a, b Example) int {
		return cmp.Or(strings.Compare(a.Change, b.Change), strings.Compare(a.Identity, b.Identity), strings.Compare(a.Action, b.Action), strings.Compare(a.Resource, b.Resource))
	})
}
