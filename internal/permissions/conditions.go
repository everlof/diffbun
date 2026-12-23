package permissions

import (
	"encoding/json"
	"math"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

type testKey struct{ operator, key string }
type filters map[testKey]json.RawMessage

func parseFilters(raw string) (filters, bool) {
	result := filters{}
	if raw == "" {
		return result, true
	}
	var groups map[string]map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &groups) != nil || len(groups) == 0 {
		return nil, false
	}
	for op, entries := range groups {
		if len(entries) == 0 {
			return nil, false
		}
		for name, v := range entries {
			key := testKey{op, strings.ToLower(name)}
			if result[key] != nil {
				return nil, false
			}
			result[key] = v
		}
	}
	return result, true
}

// Compare each conjunct separately. Changing the operator on one key is
// not equivalent to deleting that key and adding an unrelated constraint.
func conditionDelta(a, b string) (delta, string) {
	old, ok := parseFilters(a)
	current, valid := parseFilters(b)
	if !ok || !valid {
		return uncertain, ""
	}
	var result delta
	var reasons []string
	compare := func(key, next testKey) {
		x, y := old[key], current[next]
		delete(old, key)
		delete(current, next)
		if key == next && string(x) == string(y) {
			return
		}
		d := compareFilter(key.operator, next.operator, x, y)
		result |= d
		if d != 0 {
			reasons = append(reasons, "The test on "+key.key+" "+d.direction()+".")
		}
	}
	// Pair exact operators first. Only pair switched operators if the
	// remaining correspondence for that key is unambiguous in both revisions.
	for key := range old {
		if current[key] != nil {
			compare(key, key)
		}
	}
	byName := map[string][]testKey{}
	count := map[string]int{}
	for k := range current {
		byName[k.key] = append(byName[k.key], k)
	}
	for k := range old {
		count[k.key]++
	}
	for key := range old {
		candidates := byName[key.key]
		if len(candidates) == 0 {
			result |= added
			reasons = append(reasons, "Removed "+key.operator+" on "+key.key+".")
			continue
		}
		if len(candidates) != 1 || count[key.key] != 1 {
			result |= uncertain
			for _, k := range candidates {
				delete(current, k)
			}
			continue
		}
		compare(key, candidates[0])
	}
	for key := range current {
		result |= removed
		reasons = append(reasons, "Added "+key.operator+" on "+key.key+".")
	}
	slices.Sort(reasons)
	return result, strings.Join(reasons, " ")
}

func stringValues(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	switch raw[0] {
	case '[':
		var values []string
		if json.Unmarshal(raw, &values) == nil {
			return values
		}
	case '"':
		var value string
		if json.Unmarshal(raw, &value) == nil {
			return []string{value}
		}
	case '{':
		return nil
	default:
		// JSON numeric and boolean scalars have already been validated.
		return []string{string(raw)}
	}
	return nil
}

// An address without a prefix length stands for itself.
func network(s string) (netip.Prefix, error) {
	if ip, err := netip.ParseAddr(s); err == nil {
		return ip.Prefix(ip.BitLen())
	}
	return netip.ParsePrefix(s)
}

func compareFilter(a, b string, x, y json.RawMessage) delta {
	opA, optionalA := strings.CutSuffix(a, "IfExists")
	opB, optionalB := strings.CutSuffix(b, "IfExists")
	// A negated test holds without the key, so IfExists adds nothing to it.
	var optional delta
	if optionalB && !optionalA && !strings.Contains(opA, "Not") {
		optional = added
	}
	if optionalA && !optionalB && !strings.Contains(opA, "Not") {
		optional = removed
	}
	if opA == opB && string(x) == string(y) {
		return optional
	}
	left, right := stringValues(x), stringValues(y)
	if len(left) == 0 || len(right) == 0 {
		return uncertain
	}
	// Negation complements the union of matching values. IfExists tests
	// absence separately, so only reverse the value comparison.
	switch opA {
	case "StringEquals", "StringLike":
		if opB == "StringEquals" || opB == "StringLike" {
			return optional | matchDelta(left, right, opA == "StringEquals", opB == "StringEquals")
		}
	case "StringNotEquals", "StringNotLike":
		if opB == "StringNotEquals" || opB == "StringNotLike" {
			return optional | matchDelta(left, right, opA == "StringNotEquals", opB == "StringNotEquals").reverse()
		}
	case "ArnEquals", "ArnLike":
		if opB == "ArnEquals" || opB == "ArnLike" {
			return optional | patternDelta(left, right)
		}
	case "ArnNotEquals", "ArnNotLike":
		if opB == "ArnNotEquals" || opB == "ArnNotLike" {
			return optional | patternDelta(left, right).reverse()
		}
	}
	if opA != opB {
		return uncertain
	}
	switch opA {
	case "Bool", "StringEqualsIgnoreCase":
		var d delta
		for _, v := range left {
			if !slices.ContainsFunc(right, func(s string) bool { return strings.EqualFold(s, v) }) {
				d |= removed
			}
		}
		for _, v := range right {
			if !slices.ContainsFunc(left, func(s string) bool { return strings.EqualFold(s, v) }) {
				d |= added
			}
		}
		return optional | d
	}
	if len(left) != 1 || len(right) != 1 {
		return uncertain
	}
	switch opA {
	case "IpAddress", "NotIpAddress":
		p, err := network(left[0])
		q, err2 := network(right[0])
		if err != nil || err2 != nil {
			return uncertain
		}
		var d delta
		if !p.Contains(q.Addr()) || p.Bits() > q.Bits() {
			d |= added
		}
		if !q.Contains(p.Addr()) || q.Bits() > p.Bits() {
			d |= removed
		}
		if opA == "NotIpAddress" {
			d = d.reverse()
		}
		return optional | d
	case "NumericLessThan", "NumericLessThanEquals", "NumericGreaterThan", "NumericGreaterThanEquals":
		p, err := strconv.ParseFloat(left[0], 64)
		q, err2 := strconv.ParseFloat(right[0], 64)
		if err != nil || err2 != nil || math.IsNaN(p) || math.IsNaN(q) || math.IsInf(p, 0) || math.IsInf(q, 0) {
			return uncertain
		}
		if p == q {
			return optional
		}
		if (q > p) == strings.HasPrefix(opA, "NumericLess") {
			return optional | added
		}
		return optional | removed
	}
	return uncertain
}
