package main

import (
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

type MoveRef struct {
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Side   string `json:"side"`
	Hunk   int    `json:"hunk"`
	Row    int    `json:"row"`
	Edited bool   `json:"edited,omitempty"`
}

type LineDetail struct {
	Pair           *int     `json:"pair,omitempty"`
	Whitespace     bool     `json:"whitespace,omitempty"`
	NoNewline      bool     `json:"noNewline,omitempty"`
	Move           *MoveRef `json:"move,omitempty"`
	cCode          string
	cContext       uint64
	contextChanged bool
}

// Keep quoted contents and token boundaries: spacing inside literals, between
// identifiers, and between operators must never disappear as cosmetic edits.
func spacingKey(text string) string {
	var out strings.Builder
	out.Grow(len(text) + len(text)/2)
	const word, operator = 1, 2
	var group int
	var quote rune
	var escaped bool
	for _, c := range text {
		if quote != 0 {
			out.WriteRune(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		if isTextSpace(c) {
			group = 0
			continue
		}
		// Adjacent word characters or adjacent operators form one token.
		var next int
		switch {
		case c == '\'' || c == '"' || c == '`':
			quote = c
		case isWordRune(c):
			next = word
		case strings.ContainsRune("+-=!&|<>*/%^~?", c):
			next = operator
		}
		if out.Len() != 0 && (next == 0 || next != group) {
			out.WriteByte(0)
		}
		out.WriteRune(c)
		group = next
	}
	if out.Len() != 0 {
		out.WriteByte(0)
	}
	return out.String()
}

type lineShape struct {
	text, key string
	count     int
}

func shape(text string) lineShape {
	s := lineShape{text: strings.TrimSpace(text), key: spacingKey(text)}
	// Long lines participate only in exact matches.
	if n := utf8.RuneCountInString(s.text); n > 1 && n <= 800 {
		s.count = n - 1
	}
	return s
}

type bigram [2]rune

func (s lineShape) grams(yield func(bigram) bool) {
	if s.count == 0 {
		return
	}
	var prev rune
	for i, r := range s.text {
		if i > 0 && !yield(bigram{prev, r}) {
			return
		}
		prev = r
	}
}

// Intern bigrams on the smaller side of the block. Each row then needs
// one histogram, and comparing it with a column takes only array lookups.
// Both callers bound the number of pairs before building this table.
func similarities(a, b []lineShape) []float64 {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	rows, cols := a, b
	rowStep, colStep := len(b), 1
	if len(a) < len(b) {
		rows, cols = b, a
		rowStep, colStep = 1, len(b)
	}
	ids := make(map[bigram]int, cols[0].count)
	columns := make([][]int, len(cols))
	for j, col := range cols {
		values := make([]int, 0, col.count)
		for g := range col.grams {
			id, ok := ids[g]
			if !ok {
				id = len(ids)
				ids[g] = id
			}
			values = append(values, id)
		}
		columns[j] = values
	}
	result := make([]float64, len(a)*len(b))
	counts := make([]int16, len(ids))
	for i, row := range rows {
		clear(counts)
		for g := range row.grams {
			if id, ok := ids[g]; ok {
				counts[id]++
			}
		}
		for j, col := range cols {
			at := i*rowStep + j*colStep
			if row.text == col.text || row.key == col.key {
				result[at] = 1
			} else if row.count != 0 && col.count != 0 {
				common := countShared(counts, columns[j])
				result[at] = float64(2*common) / float64(row.count+col.count)
			}
		}
	}
	return result
}

// Consume and restore each occurrence so repetitions contribute min(a, b).
// A line has at most 799 bigrams, including duplicates.
func countShared(counts []int16, column []int) int {
	common := 0
	for _, id := range column {
		if counts[id] > 0 {
			common++
		}
		counts[id]--
	}
	for _, id := range column {
		counts[id]++
	}
	return common
}

// Weighted, monotonic alignment leaves unmatched lines on their own side.
// Large replacement blocks use exact anchors, keeping work and memory bounded.
func alignLines(a, b []lineShape) [][2]int {
	if len(a) == 0 || len(b) == 0 {
		return nil
	}
	var pairs [][2]int
	if len(a)*len(b) > 60000 {
		positions := map[string][]int{}
		for j, s := range b {
			positions[s.key] = append(positions[s.key], j)
		}
		next := 0
		for i, s := range a {
			candidates := positions[s.key]
			at := sort.SearchInts(candidates, next)
			if at < len(candidates) {
				j := candidates[at]
				pairs = append(pairs, [2]int{i, j})
				next = j + 1
			}
		}
		return pairs
	}
	similar := similarities(a, b)
	width := len(b) + 1
	previous, scores := make([]float64, width), make([]float64, width)
	steps := make([]byte, (len(a)+1)*width)
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			at := i*width + j
			scores[j], steps[at] = previous[j], 1
			if scores[j-1] > scores[j] {
				scores[j], steps[at] = scores[j-1], 2
			}
			same := similar[(i-1)*len(b)+j-1]
			if same >= 0.58 {
				matched := previous[j-1] + same - 0.5
				if matched > scores[j] {
					scores[j], steps[at] = matched, 3
				}
			}
		}
		previous, scores = scores, previous
	}
	for i, j := len(a), len(b); i > 0 && j > 0; {
		switch steps[i*width+j] {
		case 3:
			pairs = append(pairs, [2]int{i - 1, j - 1})
			i--
			j--
		case 2:
			j--
		default:
			i--
		}
	}
	for i, j := 0, len(pairs)-1; i < j; i, j = i+1, j-1 {
		pairs[i], pairs[j] = pairs[j], pairs[i]
	}
	return pairs
}

func alignHunk(h *Hunk, shapes []lineShape, c bool) {
	for i := 0; i < len(h.Lines); {
		if h.Lines[i].T == 0 {
			i++
			continue
		}
		start := i
		for i < len(h.Lines) && h.Lines[i].T == 2 {
			i++
		}
		middle := i
		for i < len(h.Lines) && h.Lines[i].T == 1 {
			i++
		}
		quiet := c && cQuietBlock(h.Lines[start:middle], h.Lines[middle:i])
		for _, pair := range alignLines(shapes[start:middle], shapes[middle:i]) {
			oi, ni := start+pair[0], middle+pair[1]
			old, current := h.Lines[oi], h.Lines[ni]
			old.Detail.Pair, current.Detail.Pair = intPtr(ni), intPtr(oi)
			whitespace := shapes[oi].key == shapes[ni].key && old.Detail.NoNewline == current.Detail.NoNewline
			if c && !quiet && old.Detail.cContext != current.Detail.cContext {
				old.Detail.contextChanged, current.Detail.contextChanged = true, true
				whitespace = false
			}
			old.Detail.Whitespace, current.Detail.Whitespace = whitespace, whitespace
			if !whitespace && utf8.RuneCountInString(old.Text) <= 400 && utf8.RuneCountInString(current.Text) <= 400 {
				old.WD, current.WD = WordRanges(old.Text, current.Text)
			}
		}
		if quiet {
			for _, line := range h.Lines[start:i] {
				line.Detail.Whitespace = true
				line.WD = nil
			}
		}
	}
}

type moveLine struct {
	file   *FileDiff
	hi, li int
	line   *Line
	shape  lineShape
}

func differentLocation(a, b *moveLine) bool {
	return a.file != b.file || a.hi != b.hi || a.line.Detail.Pair == nil || *a.line.Detail.Pair != b.li
}
func linkMove(a, b *moveLine) {
	edited := a.shape.key != b.shape.key || a.line.Detail.NoNewline != b.line.Detail.NoNewline
	a.line.Detail.Move = &MoveRef{b.file.Path, b.line.N, "n", b.hi, b.li, edited}
	b.line.Detail.Move = &MoveRef{a.file.Path, a.line.O, "o", a.hi, a.li, edited}
	if cLanguage(a.file.Lang) || cLanguage(b.file.Lang) {
		if a.file != b.file || a.hi != b.hi || a.line.Detail.cContext != b.line.Detail.cContext {
			a.line.Detail.contextChanged, b.line.Detail.contextChanged = true, true
		}
	}
	if edited && len(a.line.Text) <= 800 && len(b.line.Text) <= 800 {
		a.line.WD, b.line.WD = WordRanges(a.line.Text, b.line.Text)
	}
}

func alignFile(f *FileDiff, changed int) []moveLine {
	moves := make([]moveLine, 0, changed)
	for hi, h := range f.Hunks {
		shapes := make([]lineShape, len(h.Lines))
		for i, l := range h.Lines {
			if l.T != 0 {
				shapes[i] = shape(l.Text)
				if cLanguage(f.Lang) {
					shapes[i].key = cSpacingKey(l.Text)
				}
			}
		}
		alignHunk(h, shapes, cLanguage(f.Lang))
		for li, l := range h.Lines {
			if l.T != 0 && !l.Detail.Whitespace && len(shapes[li].text) >= 15 {
				moves = append(moves, moveLine{f, hi, li, l, shapes[li]})
			}
		}
	}
	return moves
}

// Reset any previous analysis and count changed rows once for both passes.
func analyzeReview(files []*FileDiff) ([]scoringFile, int) {
	work := make([]scoringFile, len(files))
	var deleted, added int
	for i, f := range files {
		start := deleted + added
		for _, h := range f.Hunks {
			for _, l := range h.Lines {
				l.WD = nil
				l.Detail = LineDetail{NoNewline: l.Detail.NoNewline}
				switch l.T {
				case 1:
					added++
				case 2:
					deleted++
				}
			}
		}
		work[i] = scoringFile{file: f, changed: deleted + added - start}
		if cLanguage(f.Lang) {
			prepareCReview(f)
		}
	}
	if deleted != 0 && added != 0 {
		alignReview(work, deleted, added)
	}
	return work, deleted + added
}

func alignReview(work []scoringFile, deleted, added int) {
	// Alignment is local to each file. Collect candidates in diff order
	// before deciding whether a move is unique across the whole review.
	candidates := make([][]moveLine, len(work))
	align := func(i int) {
		candidates[i] = alignFile(work[i].file, work[i].changed)
	}
	if added+deleted < parallelScoreThreshold {
		for i := range work {
			align(i)
		}
	} else {
		runFileJobs(len(work), align)
	}
	old, current := make([]*moveLine, 0, deleted), make([]*moveLine, 0, added)
	for _, moves := range candidates {
		for i := range moves {
			if moves[i].line.T == 2 {
				old = append(old, &moves[i])
			} else {
				current = append(current, &moves[i])
			}
		}
	}
	if len(old) == 0 || len(current) == 0 {
		return
	}
	// An unambiguous exact match is a strong anchor, including across files.
	before, after := uniqueMoves(old), uniqueMoves(current)
	for key, left := range before {
		if right := after[key]; left != nil && right != nil && differentLocation(left, right) {
			linkMove(left, right)
		}
	}
	// Keep the original bound even when most candidates already have matches.
	if len(old)*len(current) <= 100000 {
		linkEditedMoves(old, current)
	}
}

func uniqueMoves(lines []*moveLine) map[string]*moveLine {
	unique := make(map[string]*moveLine, len(lines))
	for _, l := range lines {
		key := l.shape.key
		if _, seen := unique[key]; seen {
			unique[key] = nil
		} else {
			unique[key] = l
		}
	}
	return unique
}

// In-place edits and exact moves are never candidates for an edited move.
func unmatchedMoves(lines []*moveLine) ([]*moveLine, []lineShape) {
	unmatched := lines[:0]
	var shapes []lineShape
	for _, l := range lines {
		if l.line.Detail.Move == nil && l.line.Detail.Pair == nil {
			unmatched = append(unmatched, l)
			shapes = append(shapes, l.shape)
		}
	}
	return unmatched, shapes
}

// Edited moves must be mutual best matches, clearly better than the runner-up.
func linkEditedMoves(old, current []*moveLine) {
	old, a := unmatchedMoves(old)
	current, b := unmatchedMoves(current)
	if len(a) == 0 || len(b) == 0 {
		return
	}
	similar := similarities(a, b)
	type choice struct {
		index        int
		best, second float64
	}
	consider := func(c *choice, index int, s float64) {
		if s > c.best {
			c.second, c.best, c.index = c.best, s, index
		} else if s > c.second {
			c.second = s
		}
	}
	left, right := make([]choice, len(a)), make([]choice, len(b))
	for i := range a {
		for j := range b {
			s := similar[i*len(b)+j]
			consider(&left[i], j, s)
			consider(&right[j], i, s)
		}
	}
	for i, c := range left {
		if c.best < 0.82 || c.best-c.second < 0.08 {
			continue
		}
		back := right[c.index]
		if back.index == i && back.best-back.second >= 0.08 {
			linkMove(old[i], current[c.index])
		}
	}
}

func lineDetails(f *FileDiff) map[string]LineDetail {
	details := map[string]LineDetail{}
	for hi, h := range f.Hunks {
		for li, l := range h.Lines {
			d := l.Detail
			if d.Pair != nil || d.Whitespace || d.NoNewline || d.Move != nil {
				details[strconv.Itoa(hi)+":"+strconv.Itoa(li)] = d
			}
		}
	}
	return details
}
