package permissions

import (
	"maps"
	"slices"
	"strings"
)

// Added and removed describe matching strings, independent of Allow/Deny.
// A change may do both. Unknown means the computation exceeded its budget.
type delta uint8

const (
	added delta = 1 << iota
	removed
	uncertain
)

func (d delta) reverse() delta {
	return (d&added)<<1 | (d&removed)>>1 | d&uncertain
}

func (d delta) direction() string {
	switch d {
	case added:
		return "widened"
	case removed:
		return "narrowed"
	default:
		return "changed"
	}
}

// Compare the union on each side, including redundant and reordered patterns.
// An IAM '*' consumes zero or more characters, '?' consumes exactly one.
// Every other character is literal. This is deliberately not a path glob.
func patternDelta(before, after []string) delta {
	return matchDelta(before, after, false, false)
}

// StringEquals treats asterisks and question marks as literal characters,
// even when the other revision uses StringLike for the same key.
func matchDelta(before, after []string, literalBefore, literalAfter bool) delta {
	if len(before)+len(after) > 128 {
		return uncertain
	}
	if (literalBefore || literalSet(before)) && (literalAfter || literalSet(after)) {
		return setChange(before, after)
	}
	// Single trailing wildcards cover most reviews.
	if !literalBefore && !literalAfter && len(before) == 1 && len(after) == 1 {
		a, b := before[0], after[0]
		if a == b {
			return 0
		}
		if x, ok := strings.CutSuffix(a, "*"); ok && !strings.ContainsAny(x, "*?") && strings.HasPrefix(b, x) && !strings.HasPrefix(b[len(x):], "*") {
			return removed
		}
		if x, ok := strings.CutSuffix(b, "*"); ok && !strings.ContainsAny(x, "*?") && strings.HasPrefix(a, x) && !strings.HasPrefix(a[len(x):], "*") {
			return added
		}
	}
	var machine globs
	for side, patterns := range [][]string{before, after} {
		literal := [2]bool{literalBefore, literalAfter}[side]
		for _, p := range patterns {
			if !machine.add(p, side, literal) {
				return uncertain
			}
		}
	}
	return machine.compare()
}

func literalSet(patterns []string) bool {
	for _, p := range patterns {
		if strings.ContainsAny(p, "*?") {
			return false
		}
	}
	return true
}

// Each bit is a cursor in a pattern. Both sides advance together. For any
// input character only its literal matches matter, so one extra class covers
// all unseen characters. Explore reachable states once, with a fixed cutoff.
type cursors [4]uint64

func (s *cursors) set(index int) { s[index/64] |= 1 << (index % 64) }
func (s cursors) intersects(other cursors) bool {
	for i, w := range s {
		if w&other[i] != 0 {
			return true
		}
	}
	return false
}

type globs struct {
	next              int
	start, stars, any cursors
	end               [2]cursors
	except            [2]bool // the side covers what its patterns don't match
	literals          map[rune]cursors
}

func (g *globs) add(pattern string, side int, literal bool) bool {
	if g.literals == nil {
		g.literals = make(map[rune]cursors)
	}
	if len(pattern)+g.next >= 256 {
		return false
	}
	g.start.set(g.next)
	previousStar := false
	for _, ch := range pattern {
		switch {
		case !literal && ch == '*':
			if previousStar {
				continue
			}
			g.stars.set(g.next)
		case !literal && ch == '?':
			g.any.set(g.next)
		default:
			matches := g.literals[ch]
			matches.set(g.next)
			g.literals[ch] = matches
		}
		previousStar = !literal && ch == '*'
		g.next++
	}
	g.end[side].set(g.next)
	g.next++
	return true
}

// Adjacent stars have been collapsed. A single shift therefore includes
// every cursor reachable without consuming another character.
func (g *globs) skipStars(s cursors) cursors {
	var carry uint64
	for i, w := range s {
		stars := w & g.stars[i]
		s[i] |= stars<<1 | carry
		carry = stars >> 63
	}
	return s
}

func (g *globs) step(s, match cursors) cursors {
	var carry uint64
	for i, w := range s {
		move := w & (match[i] | g.any[i])
		s[i] = w&g.stars[i] | move<<1 | carry
		carry = move >> 63
	}
	return g.skipStars(s)
}

func (g *globs) compare() delta {
	classes := make([]cursors, 1, len(g.literals)+1)
	// Stable traversal keeps results deterministic near the search limit.
	for _, ch := range slices.Sorted(maps.Keys(g.literals)) {
		classes = append(classes, g.literals[ch])
	}
	start := g.skipStars(g.start)
	queue := []cursors{start}
	seen := map[cursors]bool{start: true}
	var d delta
	for i := 0; i < len(queue); i++ {
		state := queue[i]
		old, newMatch := state.intersects(g.end[0]) != g.except[0], state.intersects(g.end[1]) != g.except[1]
		if old && !newMatch {
			d |= removed
		}
		if !old && newMatch {
			d |= added
		}
		if d == added|removed {
			return d
		}
		if (i+1)*len(classes) > 16384 || len(queue) > 1024 {
			return uncertain
		}
		for _, mask := range classes {
			next := g.step(state, mask)
			// Without cursors no pattern can match any more. That only tells
			// the sides apart when one of them covers what is left.
			if (next != (cursors{}) || g.except[0] != g.except[1]) && !seen[next] {
				queue = append(queue, next)
				seen[next] = true
			}
		}
	}
	return d
}
