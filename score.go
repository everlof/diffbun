package main

import (
	"math"
	"regexp"
	"regexp/syntax"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

type signalPattern struct {
	regexp       *regexp.Regexp
	needles      []string
	singleChars  string
	folded       bool
	bit          uint32
	alternatives []*signalPattern
}

// Expand finite literal runs before choosing a required substring. regexp/syntax
// factors alternatives such as on(Create|Destroy), which would otherwise leave
// only the common and frequently occurring fragment "on" as a prefilter.
func finiteLiterals(expr *syntax.Regexp, folded bool) []string {
	const limit = 64
	switch expr.Op {
	case syntax.OpEmptyMatch, syntax.OpBeginLine, syntax.OpEndLine, syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return []string{""}
	case syntax.OpLiteral:
		if expr.Flags&syntax.FoldCase != 0 && !folded {
			return nil
		}
		return []string{string(expr.Rune)}
	case syntax.OpCapture:
		return finiteLiterals(expr.Sub[0], folded)
	case syntax.OpCharClass:
		var literals []string
		for i := 0; i < len(expr.Rune); i += 2 {
			if expr.Rune[i] < 32 || expr.Rune[i+1]-expr.Rune[i]+1 > 16-rune(len(literals)) {
				return nil
			}
			for r := expr.Rune[i]; r <= expr.Rune[i+1]; r++ {
				literals = append(literals, string(r))
			}
		}
		return literals
	case syntax.OpQuest:
		if literals := finiteLiterals(expr.Sub[0], folded); literals != nil && len(literals) < limit {
			return append(literals, "")
		}
	case syntax.OpAlternate:
		var literals []string
		for _, sub := range expr.Sub {
			part := finiteLiterals(sub, folded)
			if part == nil || len(literals)+len(part) > limit {
				return nil
			}
			literals = append(literals, part...)
		}
		return literals
	case syntax.OpConcat:
		literals := []string{""}
		for _, sub := range expr.Sub {
			part := finiteLiterals(sub, folded)
			if part == nil || len(literals)*len(part) > limit {
				return nil
			}
			joined := make([]string, 0, len(literals)*len(part))
			for _, prefix := range literals {
				for _, suffix := range part {
					joined = append(joined, prefix+suffix)
				}
			}
			literals = joined
		}
		return literals
	}
	return nil
}

// Every possible match must contain one of these literals. A cheap substring
// rejection avoids running the regexp VM over ordinary lines for every rule.
func requiredLiterals(expr *syntax.Regexp, folded bool) []string {
	if literals := finiteLiterals(expr, folded); literals != nil {
		for _, literal := range literals {
			if literal == "" {
				return nil
			}
		}
		return literals
	}
	switch expr.Op {
	case syntax.OpLiteral:
		if len(expr.Rune) > 0 && (folded || expr.Flags&syntax.FoldCase == 0) {
			return []string{string(expr.Rune)}
		}
	case syntax.OpCapture, syntax.OpPlus:
		return requiredLiterals(expr.Sub[0], folded)
	case syntax.OpRepeat:
		if expr.Min > 0 {
			return requiredLiterals(expr.Sub[0], folded)
		}
	case syntax.OpConcat:
		var best []string
		bestQuality := float64(0)
		for i := 0; i < len(expr.Sub); i++ {
			sub := expr.Sub[i]
			if finiteLiterals(sub, folded) != nil {
				end := i + 1
				for end < len(expr.Sub) && finiteLiterals(expr.Sub[end], folded) != nil {
					end++
				}
				if end > i+1 {
					combined := &syntax.Regexp{Op: syntax.OpConcat, Sub: expr.Sub[i:end]}
					if finiteLiterals(combined, folded) != nil {
						sub = combined
						i = end - 1
					}
				}
			}
			candidate := requiredLiterals(sub, folded)
			if len(candidate) == 0 {
				continue
			}
			length := 0
			for _, literal := range candidate {
				length += len(literal)
			}
			quality := float64(length) / float64(len(candidate)*len(candidate))
			if quality > bestQuality {
				best, bestQuality = candidate, quality
			}
		}
		return best
	case syntax.OpAlternate:
		var literals []string
		for _, sub := range expr.Sub {
			candidate := requiredLiterals(sub, folded)
			if len(candidate) == 0 {
				return nil
			}
			literals = append(literals, candidate...)
		}
		return literals
	}
	return nil
}

func compileSignalPattern(pattern string) *signalPattern {
	expr, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		panic(err)
	}
	folded := strings.Contains(pattern, "(?i)")
	result := signalBranch(pattern, expr, folded)
	// Most large unanchored rules are lists of independent alternatives.
	// Run only branches whose own required literals are present.
	for expr.Op == syntax.OpCapture {
		expr = expr.Sub[0]
	}
	if expr.Op == syntax.OpAlternate {
		for _, sub := range expr.Sub {
			result.alternatives = append(result.alternatives, signalBranch(sub.String(), sub, folded))
		}
	}
	return result
}

func signalBranch(pattern string, expr *syntax.Regexp, folded bool) *signalPattern {
	result := &signalPattern{regexp: regexp.MustCompile(pattern), needles: requiredLiterals(expr, folded), folded: folded}
	seen := make(map[string]bool, len(result.needles))
	unique := result.needles[:0]
	var singleChars strings.Builder
	for _, needle := range result.needles {
		if result.folded {
			needle = strings.ToLower(needle)
		}
		if !seen[needle] {
			seen[needle] = true
			if len(needle) == 1 && needle[0] < utf8.RuneSelf {
				singleChars.WriteByte(needle[0])
			} else {
				unique = append(unique, needle)
			}
		}
	}
	result.needles = unique
	result.singleChars = singleChars.String()
	return result
}

type signalState struct {
	next [128]uint16
	bits uint32
}

type signalScanner struct{ states []signalState }

func newSignalScanner(patterns []*signalPattern) signalScanner {
	capacity := 1
	for _, pattern := range patterns {
		capacity += len(pattern.singleChars)
		for _, needle := range pattern.needles {
			capacity += len(needle)
		}
	}
	// Larger future rule sets retain the individual prefilters instead.
	if len(patterns) > 32 || capacity > 1<<16 {
		return signalScanner{}
	}
	scanner := signalScanner{states: make([]signalState, 1, capacity)}
	bits := make([]uint32, len(patterns))
	for i, pattern := range patterns {
		if len(pattern.needles) == 0 && pattern.singleChars == "" {
			continue
		}
		bits[i] = uint32(1) << i
		needles := append([]string(nil), pattern.needles...)
		for _, c := range pattern.singleChars {
			needles = append(needles, string(c))
		}
		for _, needle := range needles {
			state := uint16(0)
			for j := 0; j < len(needle); j++ {
				c := needle[j]
				if c >= utf8.RuneSelf {
					// The current vocabulary is ASCII; fall back if that changes.
					return signalScanner{}
				}
				if c >= 'A' && c <= 'Z' {
					c += 'a' - 'A'
				}
				next := scanner.states[state].next[c]
				if next == 0 {
					next = uint16(len(scanner.states))
					scanner.states = append(scanner.states, signalState{})
					scanner.states[state].next[c] = next
				}
				state = next
			}
			scanner.states[state].bits |= bits[i]
		}
	}
	failure := make([]uint16, len(scanner.states))
	queue := make([]uint16, 0, len(scanner.states))
	for _, state := range scanner.states[0].next {
		if state != 0 {
			queue = append(queue, state)
		}
	}
	for head := 0; head < len(queue); head++ {
		state := queue[head]
		for c := range scanner.states[state].next {
			child := scanner.states[state].next[c]
			fallback := scanner.states[failure[state]].next[c]
			if child == 0 {
				scanner.states[state].next[c] = fallback
			} else {
				failure[child] = fallback
				scanner.states[child].bits |= scanner.states[fallback].bits
				queue = append(queue, child)
			}
		}
	}
	for i, pattern := range patterns {
		pattern.bit = bits[i]
	}
	return scanner
}

// A single pass finds possible rules. Folding is deliberately conservative;
// each rule's regexp still decides case sensitivity and word boundaries.
func (scanner signalScanner) candidates(text string) uint32 {
	var state uint16
	var bits uint32
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c >= utf8.RuneSelf {
			state = 0
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		state = scanner.states[state].next[c]
		bits |= scanner.states[state].bits
	}
	return bits
}

type signalInput struct {
	text, folded  string
	hasFolded     bool
	scan, scanned bool
	possible      uint32
}

func (pattern *signalPattern) MatchString(s string) bool {
	input := signalInput{text: s}
	return input.matches(pattern)
}

func (input *signalInput) matches(pattern *signalPattern) bool {
	if input.scan && pattern.bit != 0 {
		if !input.scanned {
			input.possible = sourceSignals().scanner.candidates(input.text)
			input.scanned = true
		}
		if input.possible&pattern.bit == 0 {
			return false
		}
		if len(pattern.alternatives) == 0 {
			return pattern.regexp.MatchString(input.text)
		}
		for _, branch := range pattern.alternatives {
			if input.matches(branch) {
				return true
			}
		}
		return false
	}
	if len(pattern.needles) > 0 || pattern.singleChars != "" {
		text := input.text
		if pattern.folded {
			if !input.hasFolded {
				input.folded = strings.ToLower(text)
				input.hasFolded = true
			}
			text = input.folded
		}
		found := pattern.singleChars != "" && strings.IndexAny(text, pattern.singleChars) >= 0
		if !found {
			for _, needle := range pattern.needles {
				if strings.Contains(text, needle) {
					found = true
					break
				}
			}
		}
		if !found {
			return false
		}
	}
	return pattern.regexp.MatchString(input.text)
}

func isComment(s, lang string) bool {
	if cLanguage(lang) {
		return strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/*")
	}
	if slashComments[lang] && (strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/*") || strings.HasPrefix(s, "*")) {
		return !strings.HasPrefix(s, "*=") && !starCodePattern.MatchString(s)
	}
	if (lang == "js" || lang == "ts") && strings.HasPrefix(s, "{/*") {
		return !strings.Contains(s, "*/") || strings.HasSuffix(s, "*/}")
	}
	if lang == "html" && (strings.HasPrefix(s, "//") || strings.HasPrefix(s, "/*")) {
		return true // in a component's script or styles
	}
	if hashComments[lang] && strings.HasPrefix(s, "#") {
		return true
	}
	if (lang == "xml" || lang == "html" || lang == "markdown") && strings.HasPrefix(s, "<!--") {
		return true
	}
	mark := lineComments[lang]
	return mark != "" && strings.HasPrefix(s, mark)
}

// The rule vocabulary is ASCII. Normalize other word/space characters so RE2's
// ASCII boundaries follow Unicode word boundaries without changing rule keywords.
func signalText(s string) string {
	needsNormalization := false
	for _, r := range s {
		if r > 127 || r >= '\x1c' && r <= '\x1f' || r == '\v' {
			needsNormalization = true
			break
		}
	}
	if !needsNormalization {
		return s
	}
	return strings.Map(func(r rune) rune {
		if isTextSpace(r) {
			return ' '
		}
		if r > 127 && unicode.Is(unicode.Nd, r) {
			return '2'
		}
		if r > 127 && isWordRune(r) {
			return '_'
		}
		return r
	}, s)
}

type textSignal struct {
	gain    float64
	reasons [32]uint8
	count   uint8
	fixed   int8 // -1 means the file's base and weight determine the score.
	capped  bool
}

func (signal *textSignal) addReason(reason int) {
	if int(signal.count) < len(signal.reasons) {
		signal.reasons[signal.count] = uint8(reason)
		signal.count++
	}
}

type signalClass struct{ kind, lang string }
type signalCache struct {
	classes map[signalClass]map[string]textSignal
	count   int
}

func newSignalCache() *signalCache {
	return &signalCache{classes: make(map[signalClass]map[string]textSignal)}
}

func signalsForText(s, kind, lang string) textSignal {
	fixed := func(value int, reasons ...int) textSignal {
		result := textSignal{fixed: int8(value)}
		for _, reason := range reasons {
			result.addReason(reason)
		}
		return result
	}
	s = signalText(s)
	input := signalInput{text: s}
	switch kind {
	case "gen":
		return fixed(2, 22)
	case "asset":
		return fixed(4)
	case "docs":
		if input.matches(todoPattern) {
			return fixed(20, 13)
		}
		return fixed(6)
	case "strings":
		return fixed(10, 21)
	}
	if lang == "pbxproj" {
		if input.matches(pbxSettingPattern) {
			return fixed(38, 14)
		}
		return fixed(6)
	}
	if isComment(s, lang) {
		if input.matches(todoPattern) {
			return fixed(26, 13)
		}
		return fixed(4, 17)
	}
	if input.matches(importPattern) && !(lang == "csharp" && usingResourcePattern.MatchString(s)) {
		return fixed(3, 18)
	}
	if input.matches(closerPattern) {
		return fixed(2)
	}
	if strings.Contains(s, "R.string") || strings.Contains(s, "Res.string") || strings.Contains(s, ".plurals.") {
		input = signalInput{text: stringResourcePattern.ReplaceAllLiteralString(s, "R.string._")}
	}
	rules := sourceSignals()
	input.scan = true
	if input.matches(rules.log) || cLanguage(lang) && input.matches(cLogPattern) {
		return fixed(10, 19)
	}
	var top [3]int
	total, points := 0, 0
	result := textSignal{fixed: -1}
	apply := func(rules []scoreRule) {
		for _, rule := range rules {
			if input.matches(rule.pattern) {
				points++
				total += rule.points
				p := rule.points
				for i := range top {
					if p > top[i] {
						p, top[i] = top[i], p
					}
				}
				result.addReason(rule.reason)
			}
		}
	}
	if kind == "build" || kind == "ci" {
		apply(rules.config)
		apply(rules.code[:3])
		if firmwareScoring(lang) {
			apply(firmwareRules)
		}
	} else {
		apply(rules.code)
		if cLanguage(lang) {
			apply(cRules)
			if !input.matches(rules.code[0].pattern) && !input.matches(rules.code[1].pattern) && input.matches(cSignaturePattern) {
				apply([]scoreRule{{cSignaturePattern, 18, 9}})
			}
		}
	}
	topSum := top[0] + top[1] + top[2]
	result.gain = float64(topSum) + 0.3*float64(total-topSum)
	for _, rule := range rules.low {
		if input.matches(rule.pattern) {
			result.gain += float64(rule.points)
			result.addReason(rule.reason)
		}
	}
	if input.matches(rules.stringOnly) {
		result.gain -= 8
		result.addReason(21)
	}
	result.capped = points == 0 && input.matches(rules.annotation)
	return result
}

type scoringFile struct {
	file    *FileDiff
	changed int
}

// Smaller reviews run both alignment and scoring on the calling goroutine.
const parallelScoreThreshold = 1000

// ScoreHeuristics scores the complete change together so moved lines can cross file boundaries.
func ScoreHeuristics(files []*FileDiff) {
	work, changed := analyzeReview(files)
	workers := min(runtime.GOMAXPROCS(0), 8, len(files))
	if changed < parallelScoreThreshold || workers < 2 {
		cache := newSignalCache()
		for i := range work {
			scoreFile(&work[i], cache)
		}
		return
	}
	jobs := make(chan *scoringFile)
	var finished sync.WaitGroup
	for worker := 0; worker < workers; worker++ {
		finished.Add(1)
		go func() {
			defer finished.Done()
			cache := newSignalCache()
			for job := range jobs {
				scoreFile(job, cache)
			}
		}()
	}
	for i := range work {
		jobs <- &work[i]
	}
	close(jobs)
	finished.Wait()
}

func scoreFile(job *scoringFile, cache *signalCache) {
	f := job.file
	base, ok := kindBase[f.Kind]
	if !ok {
		base = 14
	}
	if f.Kind == "source" || f.Kind == "build" || f.Kind == "script" {
		path := signalInput{text: signalText(f.Path)}
		if path.matches(riskyPathPattern) {
			base += 6
		}
		if path.matches(statefulPathPattern) {
			base += 4
		}
		if path.matches(quietPathPattern) {
			base -= 8
		}
	}
	weight, ok := kindWeight[f.Kind]
	if !ok {
		weight = 0.5
	}
	fixedScore, fixedReason := -1, -1
	switch f.Kind {
	case "gen":
		fixedScore, fixedReason = 2, 22
	case "asset":
		fixedScore = 4
	case "strings":
		fixedScore, fixedReason = 10, 21
	}
	var signals map[string]textSignal
	if fixedScore < 0 {
		class := signalClass{f.Kind, f.Lang}
		signals = cache.classes[class]
		if signals == nil {
			signals = make(map[string]textSignal)
			cache.classes[class] = signals
		}
	}
	values := make([]int, job.changed)
	reasonStorage := make([]int, 0, job.changed*3)
	valueIndex := 0
	for _, h := range f.Hunks {
		for _, line := range h.Lines {
			if line.T == 0 {
				continue
			}
			value := &values[valueIndex]
			line.H = value
			valueIndex++
			if line.Detail.Whitespace {
				*value = 1
				reasonStorage = append(reasonStorage, 16)
				end := len(reasonStorage)
				line.Reasons = reasonStorage[end-1 : end : end]
				continue
			}
			s := strings.TrimFunc(line.Text, isTextSpace)
			if cLanguage(f.Lang) && s != "" {
				s = line.Detail.cCode
				if s == "" {
					s = "/* " + line.Text
				}
			}
			score := float64(0)
			var reasons [32]uint8
			reasonCount := 0
			if s == "" {
				reasons[0], reasonCount = 16, 1
			} else if fixedScore >= 0 {
				score = float64(fixedScore)
				if fixedReason >= 0 {
					reasons[0], reasonCount = uint8(fixedReason), 1
				}
			} else {
				signal, ok := signals[s]
				if !ok {
					signal = signalsForText(s, f.Kind, f.Lang)
					if cache.count < 1<<16 {
						signals[s] = signal
						cache.count++
					}
				}
				reasonCount = int(signal.count)
				copy(reasons[:], signal.reasons[:reasonCount])
				if signal.fixed >= 0 {
					score = float64(signal.fixed)
				} else {
					score = base + weight*signal.gain
					if signal.capped {
						score = min(score, 12)
					}
					if f.Kind == "test" {
						reasons[reasonCount] = 23
						reasonCount++
					}
				}
			}
			if move := line.Detail.Move; move != nil && !move.Edited && !line.Detail.contextChanged && f.Kind != "gen" && f.Kind != "asset" {
				score, reasons[0], reasonCount = min(score, 10), 15, 1
			} else if line.T == 2 && score >= 25 {
				score += 6
				reasons[reasonCount] = 12
				reasonCount++
			}
			// An import that moved with edits is just another import (reason 18).
			if move := line.Detail.Move; move != nil && move.Edited && f.Kind != "gen" && f.Kind != "asset" && reasons[0] != 18 {
				score = max(score, 55)
				reasons[reasonCount] = 24
				reasonCount++
			}
			if line.Detail.contextChanged && score > 10 && f.Kind != "gen" && f.Kind != "asset" && reasons[0] != 18 {
				score = max(score, 55)
				reasons[reasonCount] = 25
				reasonCount++
			}
			*value = max(0, min(100, int(math.RoundToEven(score))))
			line.Reasons = nil
			start := len(reasonStorage)
			seen := uint32(0)
			for _, reason := range reasons[:reasonCount] {
				bit := uint32(1) << reason
				if seen&bit == 0 {
					reasonStorage = append(reasonStorage, int(reason))
					seen |= bit
				}
			}
			if len(reasonStorage) > start {
				end := len(reasonStorage)
				line.Reasons = reasonStorage[start:end:end]
			}
		}
	}
	FileRisk(f)
}

func riskValue(maximum, topSum, p90, length int, kind string) int {
	top5 := float64(topSum) / float64(min(5, length))
	size := float64(0)
	if kind == "source" || kind == "build" || kind == "script" {
		size = min(10, math.Log2(float64(1+length))*1.3)
	}
	return max(0, min(100, int(math.RoundToEven(0.45*float64(maximum)+0.3*top5+0.15*float64(p90)+size))))
}

func histogramRisk(counts *[101]int, length int, kind string) int {
	if length == 0 {
		return 0
	}
	maximum, p90, topSum, seen := -1, -1, 0, 0
	for score := 100; score >= 0; score-- {
		count := counts[score]
		if count == 0 {
			continue
		}
		if maximum < 0 {
			maximum = score
		}
		if seen < 5 {
			topSum += score * min(count, 5-seen)
		}
		seen += count
		if p90 < 0 && seen > length/10 {
			p90 = score
		}
		if seen >= 5 && p90 >= 0 {
			break
		}
	}
	return riskValue(maximum, topSum, p90, length, kind)
}

func RiskOf(scores []int, kind string) int {
	if len(scores) == 0 {
		return 0
	}
	var counts [101]int
	for _, score := range scores {
		if score < 0 || score > 100 {
			// Keep the helper's behavior for callers with unbounded custom scores.
			sorted := append([]int(nil), scores...)
			sort.Sort(sort.Reverse(sort.IntSlice(sorted)))
			sum := 0
			for _, value := range sorted[:min(5, len(sorted))] {
				sum += value
			}
			return riskValue(sorted[0], sum, sorted[min(len(sorted)-1, len(sorted)/10)], len(sorted), kind)
		}
		counts[score]++
	}
	return histogramRisk(&counts, len(scores), kind)
}

func FileRisk(f *FileDiff) {
	var histogram [101]int
	var counts, first [32]int
	for i := range first {
		first[i] = -1
	}
	next, length, unbounded := 0, 0, false
	for _, h := range f.Hunks {
		for _, line := range h.Lines {
			if line.T == 0 || line.H == nil {
				continue
			}
			score := *line.H
			length++
			if score >= 0 && score <= 100 {
				histogram[score]++
			} else {
				unbounded = true
			}
			if score >= 35 {
				for _, reason := range line.Reasons {
					counts[reason]++
					if first[reason] < 0 {
						first[reason] = next
						next++
					}
				}
			}
		}
	}
	f.HSum = ""
	if length == 0 {
		switch f.Kind {
		case "gen":
			f.HRisk = 2
		case "asset":
			f.HRisk = 8
		case "docs":
			f.HRisk = 4
		default:
			if f.Binary {
				f.HRisk = 10
			} else {
				f.HRisk = 6
			}
		}
		return
	}
	f.HRisk = histogramRisk(&histogram, length, f.Kind)
	if unbounded {
		scores := make([]int, 0, length)
		for _, h := range f.Hunks {
			for _, line := range h.Lines {
				if line.T != 0 && line.H != nil {
					scores = append(scores, *line.H)
				}
			}
		}
		f.HRisk = RiskOf(scores, f.Kind)
	}
	for _, reason := range [...]int{23, 16, 15, 17, 18, 19, 21, 20} {
		counts[reason] = 0
	}
	var top [4]int
	used := 0
	for reason, count := range counts[:len(Reasons)] {
		if count == 0 {
			continue
		}
		position := min(used, len(top))
		for position > 0 {
			previous := top[position-1]
			if counts[previous] > count || counts[previous] == count && first[previous] < first[reason] {
				break
			}
			position--
		}
		if position < len(top) {
			copy(top[position+1:], top[position:])
			top[position] = reason
			used = min(used+1, len(top))
		}
	}
	var summary strings.Builder
	for i, reason := range top[:used] {
		if i > 0 {
			summary.WriteString(" · ")
		}
		summary.WriteString(Reasons[reason])
		summary.WriteString(" ×")
		summary.WriteString(strconv.Itoa(counts[reason]))
	}
	f.HSum = summary.String()
}

type scoreRule struct {
	pattern *signalPattern
	points  int
	reason  int
}

var Reasons = []string{"control flow", "condition", "error handling", "concurrency", "state & persistence", "null safety", "timing & numbers", "security & privacy", "API surface", "signature", "wiring", "lifecycle", "removed logic", "TODO", "config", "moved", "whitespace", "comment", "import", "logging", "layout & style", "copy text", "generated", "test", "moved with edits", "review context", "memory access", "preprocessor"}

// Commands such as elf do not score source lines. Compile the rule set
// and build its shared scanner together on first use, then publish both
// to concurrent review workers only once all pattern bits are assigned.
type reviewSignals struct {
	code, config, low           []scoreRule
	log, stringOnly, annotation *signalPattern
	scanner                     signalScanner
}

var sourceSignals = sync.OnceValue(func() *reviewSignals {
	codeRules := []scoreRule{
		{compileSignalPattern("\\b(if|else|when|switch|case|guard|match|elif|unless|default)\\b"), 14, 0},
		{compileSignalPattern("\\b(for|while|repeat|loop|forEach|break|continue|return|yield|fallthrough)\\b"), 9, 0},
		{compileSignalPattern("(==|!=|<=|>=|&&|\\|\\||\\s<\\s|\\s>\\s|\\?:|\\?\\?|\\bis\\b|\\bnot\\b|\\band\\b|\\bor\\b|\\bin\\b\\s+\\w)"), 10, 1},
		{compileSignalPattern("(\\btry\\b|\\bcatch\\b|\\bthrows?\\b|\\brethrows\\b|\\bfinally\\b|\\braise\\b|\\bexcept\\b|runCatching|Result<|\\bfatalError\\b|\\bprecondition|\\bassert|\\brequire\\(|\\bcheck\\(|\\berror\\(|CancellationException|\\bpanic!|\\.unwrap\\(\\)|\\.expect\\()"), 14, 2},
		{compileSignalPattern("(\\basync\\b|\\bawait\\b|\\blaunch\\b|\\bTask\\s*[{(]|Dispatch|\\bQueue\\b|\\bMutex\\b|\\block\\(|synchronized|@MainActor|\\bactor\\b|nonisolated|withContext|coroutineScope|supervisorScope|\\bJob\\b|\\bcancel\\w*\\(|\\bdelay\\(|\\bThread\\b|[Aa]tomic|@Volatile|\\bvolatile\\b|\\bFlow\\b|StateFlow|SharedFlow|\\.collect\\w*|stateIn|shareIn|flatMapLatest|transformLatest|\\bcombine\\w*\\(|debounce|throttle|Semaphore|runBlocking|\\bsuspend\\b|\\bChannel\\b|channelFlow|callbackFlow|\\bPublisher\\b|\\.sink\\b|receive\\(on|\\bPromise\\b|setTimeout|setInterval)"), 18, 3},
		{compileSignalPattern("(\\bsave\\w*\\(|\\bstore\\w*\\(|[Pp]ersist|\\bwrite\\w*\\(|\\bdelete\\w*\\(|\\bremove\\w*\\(|\\bclear\\w*\\(|\\binsert\\w*\\(|\\bupsert|[Mm]igrat|UserDefaults|[Pp]references|DataStore|[Dd]atabase|\\bDao\\b|\\bSQL|\\bquery\\(|[Tt]ransaction|CoreData|\\bRealm\\b|\\bcache\\b|Keychain|FileManager|\\.edit\\s*\\{|putString|putValue|\\bcommit\\(\\))"), 14, 4},
		{compileSignalPattern("(!!|\\bas!|\\btry!|[\\w)\\]]!(?:[.)\\s,\\]]|$)|\\blateinit\\b|requireNotNull|checkNotNull|\\bunsafe\\w*\\b)"), 14, 5},
		{compileSignalPattern("(\\b\\d+(\\.\\d+)?\\.(milliseconds|seconds|minutes|hours|days)\\b|\\b\\d+\\s*(ms|sec|min)\\b|[Tt]imeout|[Ii]nterval|[Rr]etr(y|ies)|[Dd]elay|[Dd]uration|(?:^|[^\\w.#])\\d{2,}(\\.\\d+)?\\b)"), 10, 6},
		{compileSignalPattern("(?i)(password|passwd|secret|\\btoken|credential|api[_-]?key|\\bauth|oauth|encrypt|decrypt|cipher|crypto|signature|certificate|\\bssl\\b|\\btls\\b|permission|privacy|consent|biometric|keychain|sanitiz|\\binject|\\beval\\(|\\bexec\\(|innerHTML|dangerously|cookie|\\bsession)"), 18, 7},
		{compileSignalPattern("^\\s*(public|open|export|protected|@objc|@JvmStatic|@JsExport|@Serializable|interface\\b|protocol\\b|abstract\\b|sealed\\b|enum\\b|data class|struct\\b|typealias\\b|extension\\b|fun interface)"), 10, 8},
		{compileSignalPattern("^\\s*((private|internal|public|protected|open|override|suspend|static|final|inline|async|@\\w+(\\([^)]*\\))?)\\s+)*(fun|func|def|function|fn)\\b"), 8, 9},
		{compileSignalPattern("(\\bsingle(Of)?\\s*[({]|\\bfactory(Of)?\\s*[({]|viewModelOf|\\bbind\\b|\\bregister\\w*\\(|@Inject|@Provides|@Binds|\\bmodule\\s*\\{|\\bKoin|\\.addObserver|NotificationCenter|addTarget|\\bdelegate\\s*=|subscribe\\w*\\()"), 8, 10},
		{compileSignalPattern("(\\binit\\b|deinit|onCreate|onDestroy|onAppear|onDisappear|viewDidLoad|viewWill\\w+|viewDid\\w+|onStart\\b|onStop\\b|onResume|onPause|dispose|\\bclose\\(\\)|\\[weak self\\]|\\bunowned\\b|DisposableEffect|LaunchedEffect|\\bremember\\w*\\s*\\{|onCleared)"), 10, 11},
		// Asking for access, checking it or opening the settings that grant it, beyond naming a permission.
		{compileSignalPattern("([Rr]equest\\w*(Permission|Authori[sz]ation|Access(\\b|[A-Z]))|check\\w*Permission|PERMISSION_(GRANTED|DENIED)|\\b([Hh]as|[Ii]s|[Cc]an)\\w*(Access|Granted|Authori[sz]ed)\\b|[Aa]uthorizationStatus|Manifest\\.permission\\.|android\\.permission\\.|ACTION_(NOTIFICATION_LISTENER|NOTIFICATION_POLICY_ACCESS|USAGE_ACCESS|ACCESSIBILITY|APPLICATION_DETAILS|APP_NOTIFICATION|MANAGE_WRITE|MANAGE_UNKNOWN_APP)|getEnabledListenerPackages|areNotificationsEnabled|open\\w*SettingsURLString)"), 20, 7},
	}

	configRules := []scoreRule{
		{compileSignalPattern("(?i)(version|implementation|\\bapi\\(|kapt|ksp|classpath|dependenc|plugin|alias\\(libs|libs\\.)"), 14, 14},
		{compileSignalPattern("(?i)(compileSdk|minSdk|targetSdk|deploymentTarget|IPHONEOS_DEPLOYMENT_TARGET|swift-tools-version|jvmTarget|sourceCompatibility|kotlinOptions|-Xopt-in|freeCompilerArgs)"), 18, 14},
		{compileSignalPattern("(?i)(uses-permission|android:exported|android:permission|NS\\w+UsageDescription|entitlement|com\\.apple\\.developer|keychain-access|aps-environment|NSAllowsArbitraryLoads|usesCleartextTraffic|networkSecurityConfig)"), 26, 7},
		{compileSignalPattern("(?i)(-keep|-dontwarn|minifyEnabled|isMinifyEnabled|shrinkResources|proguard)"), 20, 14},
		{compileSignalPattern("(?i)(signing|keystore|provisioning|CODE_SIGN|DEVELOPMENT_TEAM|PRODUCT_BUNDLE_IDENTIFIER|applicationId|versionCode|versionName|MARKETING_VERSION|CURRENT_PROJECT_VERSION)"), 18, 14},
		{compileSignalPattern("(?i)(secrets\\.|\\$\\{\\{|runs-on|branches|\\bif:\\s|needs:|permissions:|GITHUB_TOKEN|matrix)"), 12, 14},
	}

	lowRules := []scoreRule{
		{compileSignalPattern("(\\.padding\\(|\\.frame\\(|\\.font\\(|\\.foreground(Color|Style)\\(|\\.background\\(|\\.opacity\\(|cornerRadius|\\.offset\\(|Spacer\\(|\\.spacing|Modifier\\.|\\.size\\(|\\d+\\.dp\\b|\\d+\\.sp\\b|CGFloat\\(|UIEdgeInsets|alignment:|\\.shadow\\(|lineHeight|letterSpacing)"), -8, 20},
	}

	logPattern := compileSignalPattern("(\\bLog\\.[dviwe]\\(|\\blog(ger)?\\.\\w+\\(|\\bLogger\\.|\\bprint(ln)?\\(|\\bNSLog\\(|\\bos_log\\(|\\bconsole\\.\\w+\\(|\\bdebugPrint\\(|\\bTimber\\.|^\\s*(warn|info|debug|verbose|trace)\\s*[({])")

	stringOnlyPattern := compileSignalPattern("^\\s*(?:[\\w.]+\\s*[:=]\\s*)?(\\\"[^\\\"]*\\\"|'[^']*')\\s*,?\\s*\\)?$")

	annotationPattern := compileSignalPattern("^@[\\w.]+(\\(.*\\))?$")

	patterns := []*signalPattern{logPattern, stringOnlyPattern, annotationPattern}
	for _, rules := range [][]scoreRule{codeRules, configRules, lowRules} {
		for _, rule := range rules {
			patterns = append(patterns, rule.pattern)
		}
	}
	return &reviewSignals{codeRules, configRules, lowRules, logPattern, stringOnlyPattern, annotationPattern, newSignalScanner(patterns)}
})

var slashComments = stringSet("devicetree", "linker", "c", "cpp", "csharp", "css", "dart", "go", "groovy", "java", "js", "json", "kotlin", "objc", "pbxproj", "php", "proto", "rust", "scala", "solidity", "strings", "swift", "ts", "zig", "fsharp")

var hashComments = stringSet("kconfig", "cmake", "dockerfile", "elixir", "julia", "make", "perl", "powershell", "properties", "python", "r", "ruby", "shell", "toml", "yaml")

// Languages with a mark of their own.
var lineComments = map[string]string{"sql": "--", "lua": "--", "haskell": "--", "clojure": ";", "erlang": "%", "ocaml": "(*"}

// A comment's line has a space after its star. Right before a name or a bracket, a star is a pointer, a spread or a
// generator.
var starCodePattern = regexp.MustCompile(`^\*+[\w$(\[]`)

var todoPattern = compileSignalPattern("\\b(TODO|FIXME|HACK|XXX|BUG)\\b")

// A string resource's name says what its copy is about, not what the line does.
var stringResourcePattern = regexp.MustCompile(`\b(M?R|Res)\.(strings?|plurals)\.\w+`)

var importPattern = compileSignalPattern("^(import\\s|package\\s|from\\s+\\S+\\s+import\\s|using\\s|#include\\b|#import\\b|@import\\s|@use\\s|use\\s+(function\\s+|const\\s+)?[\\w:\\\\]+(\\{.*\\}|\\*)?(\\s+as\\s+\\w+)?;?$|require(_relative)?\\s+['\"]|(const|let|var)\\s+(\\w+|\\{[^}]*\\})\\s*=\\s*require\\()")

// C#'s using also holds something until the end of a block, as "using var file = Open(path);" does.
var usingResourcePattern = regexp.MustCompile(`^using\s*\(|^using\s+[^=;]*[\w>\]?]\s+\w+\s*=`)

var closerPattern = compileSignalPattern("^[\\s)}\\]>;,]*$")

var pbxSettingPattern = compileSignalPattern("(_TARGET|SWIFT_|CODE_SIGN|DEVELOPMENT_TEAM|PRODUCT_BUNDLE_IDENTIFIER|INFOPLIST_KEY_|ENABLE_|OTHER_\\w+FLAGS|= (YES|NO);)")

var riskyPathPattern = compileSignalPattern("(?i)(auth|crypto|secur|keychain|token|password|payment|billing|permission|privacy)")

var statefulPathPattern = compileSignalPattern("(?i)(migrat|database|storage|repositor|preferences|schema|dao\\b|persist)")

var quietPathPattern = compileSignalPattern("(?i)(^|/)(debug|preview|previews|storybook|samples?|demo|fixtures?)(/|$)")

var kindBase = map[string]float64{"source": 26, "test": 16, "build": 30, "ci": 28, "script": 22, "data": 12, "strings": 10, "docs": 6, "asset": 4, "gen": 2, "other": 14}

var kindWeight = map[string]float64{"source": 1.0, "test": 0.45, "build": 0.6, "ci": 0.7, "script": 0.7, "data": 0.3, "strings": 0.2, "docs": 0.1, "asset": 0.0, "gen": 0.0, "other": 0.5}
