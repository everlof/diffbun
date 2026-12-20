package main

import (
	"encoding/json"
	"math/rand"
	"os"
	"regexp/syntax"
	"strings"
	"testing"
)

func scoringPatterns() []*signalPattern {
	rules := sourceSignals()
	patterns := []*signalPattern{todoPattern, importPattern, closerPattern, rules.log, rules.stringOnly, rules.annotation, pbxSettingPattern, riskyPathPattern, statefulPathPattern, quietPathPattern}
	patterns = append(patterns, cSignaturePattern, cLogPattern)
	for _, rules := range [][]scoreRule{rules.code, rules.config, rules.low, cRules, firmwareRules} {
		for _, rule := range rules {
			patterns = append(patterns, rule.pattern)
		}
	}
	return patterns
}

// Draw positive candidates from the regexp grammar, including every alternative.
// Zero-width assertions may reject a candidate; the direct regexp is the oracle.
func signalExamples(expr *syntax.Regexp, random *rand.Rand) []string {
	switch expr.Op {
	case syntax.OpLiteral:
		return []string{string(expr.Rune)}
	case syntax.OpCharClass:
		result := []string{}
		for i := 0; i < len(expr.Rune); i += 2 {
			lo, hi := expr.Rune[i], expr.Rune[i+1]
			result = append(result, string(lo), string(hi), string(lo+rune(random.Intn(int(hi-lo+1)))))
		}
		return result
	case syntax.OpAnyCharNotNL, syntax.OpAnyChar:
		return []string{"x", " ", "0", "λ", "😀"}
	case syntax.OpCapture:
		return signalExamples(expr.Sub[0], random)
	case syntax.OpAlternate:
		var result []string
		for _, sub := range expr.Sub {
			result = append(result, signalExamples(sub, random)...)
		}
		return result
	case syntax.OpConcat:
		parts := make([][]string, len(expr.Sub))
		for i, sub := range expr.Sub {
			parts[i] = signalExamples(sub, random)
		}
		var result []string
		for i, choices := range parts {
			for _, choice := range choices {
				var example strings.Builder
				for j, other := range parts {
					if i == j {
						example.WriteString(choice)
					} else {
						example.WriteString(other[random.Intn(len(other))])
					}
				}
				result = append(result, example.String())
			}
		}
		return result
	case syntax.OpQuest, syntax.OpStar:
		return append(signalExamples(expr.Sub[0], random), "")
	case syntax.OpPlus, syntax.OpRepeat:
		repeat := 1
		if expr.Op == syntax.OpRepeat {
			repeat = expr.Min
		}
		result := signalExamples(expr.Sub[0], random)
		for i, value := range result {
			result[i] = strings.Repeat(value, repeat)
		}
		return result
	}
	return []string{""}
}

var signalCorpusFiles = []string{"assets/report.js", "main.go", "diff.go", "README.md"}

func signalGoldenLines(t testing.TB) []string {
	t.Helper()
	var goldens []struct{ Text string }
	if err := json.Unmarshal([]byte(scoreGolden), &goldens); err != nil {
		t.Fatal(err)
	}
	lines := make([]string, 0, len(goldens))
	for _, example := range goldens {
		lines = append(lines, example.Text)
	}
	return lines
}

func signalFileLines(t testing.TB, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(string(data), "\n")
}

func signalCorpus(t testing.TB) []string {
	t.Helper()
	lines := signalGoldenLines(t)
	for _, path := range signalCorpusFiles {
		lines = append(lines, signalFileLines(t, path)...)
	}
	return lines
}

func signalVariants(lines []string) []string {
	result := make([]string, 0, 7*len(lines))
	for _, line := range lines {
		for _, variant := range []string{line, strings.ToLower(line), strings.ToUpper(line), "pre" + line + "post", "é" + line + "λ", "\u2003" + line + "\x1c", strings.ReplaceAll(line, " ", "\u00a0")} {
			result = append(result, signalText(variant))
		}
	}
	return result
}

func TestSignalPrefilterMatchesRegexp(t *testing.T) {
	patterns := scoringPatterns()
	random := rand.New(rand.NewSource(83047))
	corpus := signalCorpus(t)
	for i, line := range corpus {
		corpus[i] = signalText(line)
	}
	// Keep all real-code lines, but vary only goldens and a bounded sample.
	// Generated positives need checking against their own pattern, not every rule.
	variantLines := signalGoldenLines(t)
	for _, path := range signalCorpusFiles {
		lines := signalFileLines(t, path)
		for i := 0; i < 16; i++ {
			variantLines = append(variantLines, lines[i*(len(lines)-1)/15])
		}
	}
	sharedVariants := signalVariants(variantLines)
	checks, generated := 0, 0
	check := func(pattern *signalPattern, line string) {
		t.Helper()
		checks++
		input := signalInput{text: line, scan: true}
		got, combined, want := pattern.MatchString(line), input.matches(pattern), pattern.regexp.MatchString(line)
		if got != want || combined != want {
			t.Fatalf("prefilter changed regexp %q on normalized text %q: got individual %t / combined %t, want %t", pattern.regexp, line, got, combined, want)
		}
	}
	for _, pattern := range patterns {
		for _, line := range corpus {
			check(pattern, line)
		}
		for _, line := range sharedVariants {
			check(pattern, line)
		}
		expr, err := syntax.Parse(pattern.regexp.String(), syntax.Perl)
		if err != nil {
			t.Fatal(err)
		}
		examples := signalExamples(expr, random)
		generated += len(examples)
		for _, line := range signalVariants(examples) {
			check(pattern, line)
		}
	}
	t.Logf("checked %d comparisons across %d patterns: %d real/golden lines, %d shared variant lines, %d generated positives with variants", checks, len(patterns), len(corpus), len(sharedVariants), generated)
}

func TestSignalPrefilterRecoversFactoredLiterals(t *testing.T) {
	pattern := compileSignalPattern(`(onCreate|onDestroy|onAppear|onDisappear|onStart|onStop)`)
	for _, needle := range pattern.needles {
		if len(needle) <= 2 {
			t.Fatalf("weak factored prefix %q", needle)
		}
	}
	// A large finite product must fall back safely without recursive expansion.
	pattern = compileSignalPattern(`[abcdefghij][klmnopqrst][uvwxyz]`)
	if !pattern.MatchString("akw") {
		t.Fatal("bounded expansion lost a valid match")
	}
}

func BenchmarkScoringSignals(b *testing.B) {
	lines := signalCorpus(b)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, line := range lines {
			signalsForText(strings.TrimFunc(line, isTextSpace), "source", "go")
		}
	}
}

func TestSharedSignalScannerOverlaps(t *testing.T) {
	patterns := []*signalPattern{compileSignalPattern("he"), compileSignalPattern("she"), compileSignalPattern("hers"), compileSignalPattern("his")}
	scanner := newSignalScanner(patterns)
	for _, tc := range []struct {
		text string
		bits uint32
	}{
		{"ushers", 1 | 2 | 4},
		{"HIS SHE", 1 | 2 | 8},
		{"heλrs", 1},
		{"nothing", 0},
	} {
		if got := scanner.candidates(tc.text); got != tc.bits {
			t.Fatalf("%q: candidate bits %b, want %b", tc.text, got, tc.bits)
		}
	}
}

func TestSharedSignalScannerFallback(t *testing.T) {
	patterns := []*signalPattern{compileSignalPattern("plain"), compileSignalPattern("åäö")}
	if scanner := newSignalScanner(patterns); len(scanner.states) != 0 {
		t.Fatal("non-ASCII rule vocabulary must retain individual prefilters")
	}
	for _, pattern := range patterns {
		if pattern.bit != 0 {
			t.Fatal("an incomplete scanner registered a pattern")
		}
	}
}

func BenchmarkSharedSignalScoring(b *testing.B) {
	lines := signalCorpus(b)
	patterns := scoringPatterns()
	bits := make([]uint32, len(patterns))
	for i, pattern := range patterns {
		bits[i] = pattern.bit
	}
	defer func() {
		for i, pattern := range patterns {
			pattern.bit = bits[i]
		}
	}()
	for _, shared := range []bool{false, true} {
		name := "individual"
		if shared {
			name = "shared"
		}
		b.Run(name, func(b *testing.B) {
			for i, pattern := range patterns {
				pattern.bit = 0
				if shared {
					pattern.bit = bits[i]
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				for _, line := range lines {
					signalsForText(strings.TrimFunc(line, isTextSpace), "source", "go")
				}
			}
		})
	}
}
