package main

import (
	"math/rand"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// Reference retained to check matching and Unicode offsets after allocation optimizations.

// referencematchingBlocks follows difflib's longest contiguous match, including its earliest-match tie breaking.
// Junk filtering is deliberately disabled so repeated words participate in matches.
func referencematchingBlocks(a, b []string) []sequenceMatch {
	positions := make(map[string][]int, len(b))
	for i, token := range b {
		positions[token] = append(positions[token], i)
	}
	type span struct{ alo, ahi, blo, bhi int }
	queue := []span{{0, len(a), 0, len(b)}}
	var matches []sequenceMatch
	for len(queue) > 0 {
		r := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		best := sequenceMatch{a: r.alo, b: r.blo}
		previous, current := make([]int, len(b)+1), make([]int, len(b)+1)
		for i := r.alo; i < r.ahi; i++ {
			clear(current)
			for _, j := range positions[a[i]] {
				if j < r.blo {
					continue
				}
				if j >= r.bhi {
					break
				}
				size := previous[j] + 1
				current[j+1] = size
				if size > best.size {
					best = sequenceMatch{i - size + 1, j - size + 1, size}
				}
			}
			previous, current = current, previous
		}
		if best.size == 0 {
			continue
		}
		matches = append(matches, best)
		if r.alo < best.a && r.blo < best.b {
			queue = append(queue, span{r.alo, best.a, r.blo, best.b})
		}
		aend, bend := best.a+best.size, best.b+best.size
		if aend < r.ahi && bend < r.bhi {
			queue = append(queue, span{aend, r.ahi, bend, r.bhi})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].a == matches[j].a {
			return matches[i].b < matches[j].b
		}
		return matches[i].a < matches[j].a
	})
	merged := make([]sequenceMatch, 0, len(matches)+1)
	for _, match := range matches {
		if len(merged) > 0 {
			last := &merged[len(merged)-1]
			if last.a+last.size == match.a && last.b+last.size == match.b {
				last.size += match.size
				continue
			}
		}
		merged = append(merged, match)
	}
	return append(merged, sequenceMatch{len(a), len(b), 0})
}

func referencewordTokens(text string) ([]string, []int) {
	runes := []rune(text)
	tokens, offsets := []string{}, []int{0}
	for i := 0; i < len(runes); {
		j := i + 1
		if isWordRune(runes[i]) {
			for j < len(runes) && isWordRune(runes[j]) {
				j++
			}
		} else if isTextSpace(runes[i]) {
			for j < len(runes) && isTextSpace(runes[j]) {
				j++
			}
		}
		tokens = append(tokens, string(runes[i:j]))
		offsets = append(offsets, j)
		i = j
	}
	return tokens, offsets
}

func referencemergereferenceWordRanges(ranges [][2]int, text string) [][2]int {
	runes := []rune(text)
	result := make([][2]int, 0, len(ranges))
	for _, r := range ranges {
		if len(result) > 0 && strings.TrimFunc(string(runes[result[len(result)-1][1]:r[0]]), isTextSpace) == "" {
			result[len(result)-1][1] = r[1]
		} else {
			result = append(result, r)
		}
	}
	count := 0
	for _, r := range result {
		count += r[1] - r[0]
	}
	if float64(count) >= 0.85*float64(max(1, len(runes))) {
		return nil
	}
	return result
}

func referenceWordRanges(a, b string) ([][2]int, [][2]int) {
	ta, pa := referencewordTokens(a)
	tb, pb := referencewordTokens(b)
	blocks := referencematchingBlocks(ta, tb)
	matched := 0
	for _, block := range blocks {
		matched += block.size
	}
	if len(ta)+len(tb) > 0 && float64(2*matched)/float64(len(ta)+len(tb)) < 0.4 {
		return nil, nil
	}
	ra, rb := [][2]int{}, [][2]int{}
	i, j := 0, 0
	for _, block := range blocks {
		if i < block.a {
			ra = append(ra, [2]int{pa[i], pa[block.a]})
		}
		if j < block.b {
			rb = append(rb, [2]int{pb[j], pb[block.b]})
		}
		i, j = block.a+block.size, block.b+block.size
	}
	return referencemergereferenceWordRanges(ra, a), referencemergereferenceWordRanges(rb, b)
}

func TestWordRangesReferenceParity(t *testing.T) {
	random := rand.New(rand.NewSource(406))
	pieces := []string{"alpha", "beta", "åäö", "变量", "१२", "_", " ", "\t", "\n", "\x1c", "\u00a0", "\u2003", "=", ":", "{", "}", "(", ")", "\"", "'", "😀", "\xff", "\xfe"}
	for trial := 0; trial < 5000; trial++ {
		var a, b strings.Builder
		for n := random.Intn(80); n > 0; n-- {
			piece := pieces[random.Intn(len(pieces))]
			a.WriteString(piece)
			if random.Intn(5) == 0 {
				piece = pieces[random.Intn(len(pieces))]
			}
			if random.Intn(8) != 0 {
				b.WriteString(piece)
			}
		}
		gotA, gotB := WordRanges(a.String(), b.String())
		wantA, wantB := referenceWordRanges(a.String(), b.String())
		if !reflect.DeepEqual(gotA, wantA) || !reflect.DeepEqual(gotB, wantB) {
			t.Fatalf("trial %d: %q → %q: got %v/%v, want %v/%v", trial, a.String(), b.String(), gotA, gotB, wantA, wantB)
		}
	}
}
