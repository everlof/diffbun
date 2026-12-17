package permissions

import (
	"maps"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

// Find one short concrete resource for each reachable combination of
// matching globs. A deny can mask the obvious sample of a wider allow.
// All candidates must still distinguish the two complete policy models.
func resourceWitnesses(patterns []string, budget *int) []string {
	if len(patterns) < 2 || literalSet(patterns) || len(patterns) > 32 {
		return nil
	}
	var g globs
	for _, p := range patterns {
		if !g.add(p, 0, false) {
			return nil
		}
	}
	chars := slices.Sorted(maps.Keys(g.literals))
	for _, ch := range "x0a-_qz9y123456789" {
		if _, ok := g.literals[ch]; !ok {
			chars = append([]rune{ch}, chars...)
			break
		}
	}
	type step struct {
		state cursors
		word  string
	}
	start := g.skipStars(g.start)
	queue := []step{{state: start}}
	seen := map[cursors]bool{start: true}
	covered := map[cursors]bool{}
	var words []string
	for i := 0; i < len(queue) && len(queue) < 512 && len(words) < 16; i++ {
		v := queue[i]
		var matched cursors
		for j, w := range v.state {
			matched[j] = w & g.end[0][j]
		}
		if matched != (cursors{}) && !covered[matched] && v.word != "" && !strings.HasSuffix(v.word, ":") {
			covered[matched] = true
			words = append(words, v.word)
		}
		*budget -= len(chars)
		if *budget <= 0 {
			break
		}
		for _, ch := range chars {
			next := g.step(v.state, g.literals[ch])
			if next != (cursors{}) && !seen[next] {
				seen[next] = true
				queue = append(queue, step{next, v.word + string(ch)})
			}
		}
	}
	return words
}

// Enumerate combinations of keys, including neighboring numeric thresholds,
// prefix endpoints, and the values from both versions of each condition.
// The bounded Cartesian product avoids treating a partial context as proof.
func combinedContexts(rules []accessRule) []map[string]string {
	choices := map[string][]string{}
	add := func(key, v string) {
		if len(choices[key]) < 8 && v != "" && !slices.Contains(choices[key], v) {
			choices[key] = append(choices[key], v)
		}
	}
	for _, r := range rules {
		for k, raw := range r.guard {
			if len(choices) > 8 {
				return nil
			}
			op := strings.TrimSuffix(k.operator, "IfExists")
			for _, v := range stringValues(raw) {
				switch {
				case op == "Bool":
					add(k.key, "true")
					add(k.key, "false")
				case strings.Contains(op, "IpAddress"):
					p, err := netip.ParsePrefix(v)
					if err != nil {
						continue
					}
					addr := p.Masked().Addr()
					for _, ip := range []netip.Addr{addr, addr.Next(), addr.Prev()} {
						if ip.IsValid() {
							add(k.key, ip.String())
						}
					}
				case strings.HasPrefix(op, "Numeric"):
					n, err := strconv.ParseInt(v, 10, 32)
					if err == nil {
						for _, x := range []int64{n, n - 1, n + 1} {
							add(k.key, strconv.FormatInt(x, 10))
						}
					}
				default:
					add(k.key, concrete(v))
					add(k.key, "other-example")
				}
			}
		}
	}
	contexts := []map[string]string{{}}
	for _, key := range slices.Sorted(maps.Keys(choices)) {
		var next []map[string]string
		values := choices[key]
		slices.Sort(values)
		for _, ctx := range contexts {
			for _, v := range values {
				item := maps.Clone(ctx)
				item[key] = v
				next = append(next, item)
				if len(next) >= 32 {
					break
				}
			}
			if len(next) >= 32 {
				break
			}
		}
		contexts = next
	}
	return contexts
}

func (s *Scope) findWitnesses(budget *int) {
	if s.Platform != iam || s.Partial || len(s.Examples) >= 12 || len(s.before.rules)+len(s.after.rules) > 64 || *budget <= 0 {
		return
	}
	rules := slices.Concat(s.after.rules, s.before.rules)
	var resources, ops []string
	for _, r := range rules {
		if r.unresolved {
			continue
		}
		resources = append(resources, r.resources...)
		ops = append(ops, sampleActions(r, iam)...)
	}
	slices.Sort(resources)
	resources = slices.Compact(resources)
	// A simple change may coexist with a second one hidden by another
	// statement. Only search beyond the obvious requests for overlaps
	// or compound conditions.
	if len(s.Examples) > 0 && len(s.Keys) < 2 && len(resources) < 2 {
		return
	}
	slices.Sort(ops)
	ops = slices.Compact(ops)
	targets := resourceWitnesses(resources, budget)
	for _, p := range resources {
		target := concrete(p)
		if p == "*" {
			target = "example"
		}
		if !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
		if len(targets) >= 32 {
			break
		}
	}
	contexts := combinedContexts(rules)
	attempts := 0
	for _, who := range s.Identities {
		for _, action := range ops {
			for _, target := range targets {
				for _, ctx := range contexts {
					attempts++
					if attempts > 256 || *budget <= 0 {
						s.Partial = true
						return
					}
					q := Request{who, action, target, ctx}
					if !q.Valid() {
						continue
					}
					a := s.evaluate(q, budget)
					change := a.Change()
					if change == "Gained" || change == "Lost" {
						if slices.ContainsFunc(s.Examples, func(e Example) bool {
							return e.Identity == who && e.Action == action && e.Resource == target && maps.Equal(e.Context, ctx)
						}) {
							continue
						}
						s.Examples = append(s.Examples, Example{q, change, a.Before.Result, a.After.Result})
						break
					}
				}
				if len(s.Examples) >= 12 {
					return
				}
			}
		}
	}
}
