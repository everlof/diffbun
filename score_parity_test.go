package main

import (
	"math"
	"math/rand"
	"reflect"
	"sort"
	"testing"
)

func referenceRiskOf(scores []int, kind string) int {
	if len(scores) == 0 {
		return 0
	}
	sorted := append([]int(nil), scores...)
	sort.Sort(sort.Reverse(sort.IntSlice(sorted)))
	n := min(5, len(sorted))
	sum := 0
	for _, score := range sorted[:n] {
		sum += score
	}
	top5 := float64(sum) / float64(n)
	p90 := sorted[min(len(sorted)-1, len(sorted)/10)]
	size := float64(0)
	if kind == "source" || kind == "build" || kind == "script" {
		size = min(10, math.Log2(float64(1+len(sorted)))*1.3)
	}
	return max(0, min(100, int(math.RoundToEven(0.45*float64(sorted[0])+0.3*top5+0.15*float64(p90)+size))))
}

func TestRiskHistogramParity(t *testing.T) {
	random := rand.New(rand.NewSource(406))
	kinds := []string{"source", "build", "script", "test", "asset"}
	for trial := 0; trial < 4000; trial++ {
		scores := make([]int, random.Intn(1000))
		for i := range scores {
			scores[i] = random.Intn(101)
			if trial%10 == 0 {
				scores[i] -= 50
			}
		}
		kind := kinds[trial%len(kinds)]
		if got, want := RiskOf(scores, kind), referenceRiskOf(scores, kind); got != want {
			t.Fatalf("trial %d (%s): got %d, want %d", trial, kind, got, want)
		}
	}
}

func TestFileRiskReasonOrder(t *testing.T) {
	f := &FileDiff{Kind: "source", Hunks: []*Hunk{{Lines: []*Line{
		{T: 1, H: intPtr(80), Reasons: []int{7, 2, 23}},
		{T: 2, H: intPtr(90), Reasons: []int{2, 7, 23}},
		{T: 1, H: intPtr(100), Reasons: []int{1, 23}},
		{T: 1, H: intPtr(99), Reasons: []int{3, 23}},
		{T: 0, H: intPtr(100), Reasons: []int{4}},
		{T: 1, H: intPtr(34), Reasons: []int{4}},
	}}}}
	FileRisk(f)
	want := "security & privacy ×2 · error handling ×2 · condition ×1 · concurrency ×1"
	if f.HSum != want || f.HRisk != referenceRiskOf([]int{80, 90, 100, 99, 34}, "source") {
		t.Fatalf("got risk %d / %q", f.HRisk, f.HSum)
	}
}

func TestScoringStorageDoesNotAlias(t *testing.T) {
	f := &FileDiff{Kind: "source", Lang: "kotlin", Hunks: []*Hunk{{Lines: []*Line{
		{T: 1, Text: "if (token == null) return secret"},
		{T: 1, Text: "if (token == null) return secret"},
	}}}}
	ScoreHeuristics([]*FileDiff{f})
	a, b := f.Hunks[0].Lines[0], f.Hunks[0].Lines[1]
	wantScore, wantReasons := *b.H, append([]int(nil), b.Reasons...)
	*a.H = 0
	a.Reasons[0] = 22
	a.Reasons = append(a.Reasons, 22)
	if *b.H != wantScore || !reflect.DeepEqual(b.Reasons, wantReasons) {
		t.Fatal("mutating one line affected another line")
	}
	ScoreHeuristics([]*FileDiff{f})
	if *a.H != wantScore || !reflect.DeepEqual(a.Reasons, wantReasons) {
		t.Fatal("rescoring did not replace previous scores and reasons")
	}
}

func TestFixedKindsKeepBlankWhitespaceAndMovedScores(t *testing.T) {
	for _, tc := range []struct {
		kind   string
		score  int
		reason []int
	}{
		{"gen", 2, []int{22}},
		{"asset", 4, nil},
		{"strings", 10, []int{21}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			plain := &Line{T: 1, Text: "if (secret == token) saveλ(200)"}
			blank := &Line{T: 1, Text: "\u2003 \x1c"}
			before := &Line{T: 2, Text: "  val ordinary = 200"}
			after := &Line{T: 1, Text: "val  ordinary = 200"}
			movedBefore := &Line{T: 2, Text: "moved value with enough characters"}
			movedAfter := &Line{T: 1, Text: movedBefore.Text}
			files := []*FileDiff{
				{Kind: tc.kind, Hunks: []*Hunk{{Lines: []*Line{plain, blank}}, {Lines: []*Line{before, after}}, {Lines: []*Line{movedBefore}}}},
				{Kind: tc.kind, Hunks: []*Hunk{{Lines: []*Line{movedAfter}}}},
			}
			ScoreHeuristics(files)
			check := func(line *Line, score int, reasons []int) {
				t.Helper()
				if line.H == nil || *line.H != score || !reflect.DeepEqual(line.Reasons, reasons) {
					t.Fatalf("%q: score %v/reasons %v, want %d/%v", line.Text, line.H, line.Reasons, score, reasons)
				}
			}
			check(plain, tc.score, tc.reason)
			check(blank, 0, []int{16})
			check(before, 1, []int{16})
			check(after, 1, []int{16})
			reason := tc.reason
			if tc.kind == "strings" {
				reason = []int{15}
			}
			check(movedBefore, tc.score, reason)
			check(movedAfter, tc.score, reason)
		})
	}
}
