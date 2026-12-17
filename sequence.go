package main

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

type sequenceMatch struct{ a, b, size int }

// matchingBlocks follows difflib's longest contiguous match, including its earliest-match tie breaking.
// Junk filtering is deliberately disabled so repeated words participate in matches.
func matchingBlocks(a, b []string) []sequenceMatch {
	// Linked occurrence lists avoid a separate allocation for every distinct token.
	positions := make(map[string]int, len(b))
	storage := make([]int, 3*len(b)+2)
	next := storage[:len(b)]
	previous, current := storage[len(b):2*len(b)+1], storage[2*len(b)+1:]
	for i := len(b) - 1; i >= 0; i-- {
		next[i] = positions[b[i]]
		positions[b[i]] = i + 1
	}
	type span struct{ alo, ahi, blo, bhi int }
	queue := []span{{0, len(a), 0, len(b)}}
	var matches []sequenceMatch
	for len(queue) > 0 {
		r := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		best := sequenceMatch{a: r.alo, b: r.blo}
		clear(previous[r.blo : r.bhi+1])
		for i := r.alo; i < r.ahi; i++ {
			clear(current[r.blo : r.bhi+1])
			for occurrence := positions[a[i]]; occurrence != 0; occurrence = next[occurrence-1] {
				j := occurrence - 1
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

func isTextSpace(r rune) bool { return unicode.IsSpace(r) || r >= '\x1c' && r <= '\x1f' }
func isWordRune(r rune) bool  { return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r) }

type wordOffset struct{ bytes, runes int }

type tokenizedWords struct {
	text    string
	tokens  []string
	offsets []wordOffset
}

func wordTokens(text string) tokenizedWords {
	// The previous rune-based tokenizer treated every invalid byte as U+FFFD.
	if !utf8.ValidString(text) {
		text = string([]rune(text))
	}
	capacity := len(text)/3 + 1
	words := tokenizedWords{text: text, tokens: make([]string, 0, capacity), offsets: make([]wordOffset, 1, capacity+1)}
	start, count, previous := 0, 0, byte(0)
	for i, r := range text {
		class := byte(0)
		if isWordRune(r) {
			class = 1
		} else if isTextSpace(r) {
			class = 2
		}
		if i > start && (class == 0 || class != previous) {
			words.tokens = append(words.tokens, text[start:i])
			words.offsets = append(words.offsets, wordOffset{i, count})
			start = i
		}
		previous = class
		count++
	}
	if start < len(text) {
		words.tokens = append(words.tokens, text[start:])
		words.offsets = append(words.offsets, wordOffset{len(text), count})
	}
	return words
}

// Ranges enter as token offsets and leave as Unicode code-point offsets.
func mergeWordRanges(ranges [][2]int, words tokenizedWords) [][2]int {
	result := make([][2]int, 0, len(ranges))
	previousEnd := 0
	for _, r := range ranges {
		start, end := words.offsets[r[0]], words.offsets[r[1]]
		if len(result) > 0 && strings.TrimFunc(words.text[previousEnd:start.bytes], isTextSpace) == "" {
			result[len(result)-1][1] = end.runes
		} else {
			result = append(result, [2]int{start.runes, end.runes})
		}
		previousEnd = end.bytes
	}
	count := 0
	for _, r := range result {
		count += r[1] - r[0]
	}
	length := words.offsets[len(words.offsets)-1].runes
	if float64(count) >= 0.85*float64(max(1, length)) {
		return nil
	}
	return result
}

func WordRanges(a, b string) ([][2]int, [][2]int) {
	if a == b {
		return [][2]int{}, [][2]int{}
	}
	wa, wb := wordTokens(a), wordTokens(b)
	ta, tb := wa.tokens, wb.tokens
	blocks := matchingBlocks(ta, tb)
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
			ra = append(ra, [2]int{i, block.a})
		}
		if j < block.b {
			rb = append(rb, [2]int{j, block.b})
		}
		i, j = block.a+block.size, block.b+block.size
	}
	return mergeWordRanges(ra, wa), mergeWordRanges(rb, wb)
}
