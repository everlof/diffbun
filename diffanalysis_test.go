package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestReviewAlignmentLeavesInsertedLinesUnpaired(t *testing.T) {
	h := &Hunk{Lines: []*Line{
		{T: 2, Text: "    val greeting = hello(user)"}, {T: 2, Text: "    return save(result)"},
		{T: 1, Text: "    audit(user)"}, {T: 1, Text: "    val greeting = hello(account)"}, {T: 1, Text: "    return save(updated)"},
	}}
	analyzeReview([]*FileDiff{{Hunks: []*Hunk{h}}})
	if h.Lines[0].Detail.Pair == nil || *h.Lines[0].Detail.Pair != 3 || h.Lines[1].Detail.Pair == nil || *h.Lines[1].Detail.Pair != 4 || h.Lines[2].Detail.Pair != nil {
		t.Fatalf("incorrect alignment: %#v %#v", h.Lines[0].Detail, h.Lines[1].Detail)
	}
	if len(h.Lines[0].WD) == 0 || len(h.Lines[3].WD) == 0 {
		t.Fatal("aligned edits need word highlights")
	}
	unrelated := alignLines([]lineShape{shape("removeAllRecords()")}, []lineShape{shape("let green = 45")})
	if len(unrelated) != 0 {
		t.Fatal("unrelated lines should not be paired")
	}
}
func TestWhitespaceKeepsLiteralAndOperatorChanges(t *testing.T) {
	for _, tc := range []struct {
		old, new string
		cosmetic bool
	}{
		{"  val n  =  2", "val n=2", true},
		{`val name = "a b"`, `val name = "ab"`, false},
		{`val name = "a\" b"`, `val name = "a\"b"`, false},
		{"λ\u2003==\u2003λ", "λ==λ", true},
		{"foo bar", "foobar", false}, {"a + +b", "a++b", false},
	} {
		h := &Hunk{Lines: []*Line{{T: 2, Text: tc.old}, {T: 1, Text: tc.new}}}
		f := &FileDiff{Path: "f.kt", Kind: "source", Lang: "kotlin", Hunks: []*Hunk{h}}
		ScoreHeuristics([]*FileDiff{f})
		if h.Lines[0].Detail.Whitespace != tc.cosmetic {
			t.Errorf("%q -> %q cosmetic=%v", tc.old, tc.new, h.Lines[0].Detail.Whitespace)
		}
		if !tc.cosmetic && h.Lines[1].H != nil && *h.Lines[1].H == 1 {
			t.Error("meaningful edit received whitespace score")
		}
	}
}
func TestMovedEditsKeepHighScoresAndReciprocalLinks(t *testing.T) {
	old := &Line{T: 2, O: 12, Text: "val retryLimit = 200"}
	current := &Line{T: 1, N: 28, Text: "val retryLimit = 201"}
	a := &FileDiff{Path: "old.kt", Kind: "source", Lang: "kotlin", Hunks: []*Hunk{{Lines: []*Line{old}}}}
	b := &FileDiff{Path: "new.kt", Kind: "source", Lang: "kotlin", Hunks: []*Hunk{{Lines: []*Line{current}}}}
	ScoreHeuristics([]*FileDiff{a, b})
	for _, line := range []*Line{old, current} {
		if line.Detail.Move == nil || !line.Detail.Move.Edited || *line.H < 55 || len(line.WD) == 0 {
			t.Fatalf("edited move lost attention: %+v", line)
		}
	}
	if old.Detail.Move.Path != "new.kt" || old.Detail.Move.Line != 28 || current.Detail.Move.Side != "o" {
		t.Fatal("incorrect move target")
	}
	current.Text = old.Text
	ScoreHeuristics([]*FileDiff{a, b})
	if old.Detail.Move == nil || old.Detail.Move.Edited || *old.H > 10 || *current.H > 10 {
		t.Fatal("exact move should remain low noise")
	}
	duplicate := &FileDiff{Path: "other.kt", Kind: "source", Hunks: []*Hunk{{Lines: []*Line{{T: 1, Text: old.Text}}}}}
	ScoreHeuristics([]*FileDiff{a, b, duplicate})
	if old.Detail.Move != nil {
		t.Fatal("ambiguous copies must not be presented as a definite move")
	}
}
func TestNoFinalNewlineRemainsVisibleAndChangesFingerprint(t *testing.T) {
	files := ParseDiff("diff --git a/a b/a\n--- a/a\n+++ b/a\n@@ -1 +1 @@\n-same\n\\ No newline at end of file\n+same\n", nil)
	f := files[0]
	ScoreHeuristics(files)
	if !f.Hunks[0].Lines[0].Detail.NoNewline || f.Hunks[0].Lines[1].Detail.NoNewline || f.Hunks[0].Lines[0].Detail.Whitespace {
		t.Fatal("newline removal/addition must not be hidden as whitespace")
	}
	old := FileJSON(f, &Source{})["hash"]
	f.Hunks[0].Lines[0].Detail.NoNewline = false
	if FileJSON(f, &Source{})["hash"] == old {
		t.Fatal("newline state must affect the review fingerprint")
	}
}
func TestBinaryViewedFingerprintAndPreviewReasons(t *testing.T) {
	root := sourceFixture(t)
	sourceWrite(t, root, "asset.png", "\x00before")
	sourceGit(t, root, "add", "-A")
	sourceGit(t, root, "commit", "-qm", "Asset")
	a := sourceArgs(root)
	a.Worktree = true
	sourceWrite(t, root, "asset.png", "\x00first")
	source, files := sourceLoad(t, a)
	first := FileJSON(files["asset.png"], source)["hash"]
	sourceWrite(t, root, "asset.png", "\x00second")
	source, files = sourceLoad(t, a)
	if FileJSON(files["asset.png"], source)["hash"] == first {
		t.Fatal("new binary contents must invalidate Viewed")
	}
	large := append([]byte{0}, []byte(strings.Repeat("x", 2100000))...)
	if err := os.WriteFile(filepath.Join(root, "asset.png"), large, 0600); err != nil {
		t.Fatal(err)
	}
	source, files = sourceLoad(t, a)
	f := files["asset.png"]
	if !strings.Contains(f.PreviewIssues["new"], "2 MB") || FileJSON(f, source)["hash"] == first {
		t.Fatal("oversized binaries need a reason and a content fingerprint")
	}
}
func TestLargeAlignmentIsBoundedAndDeterministic(t *testing.T) {
	old, current := make([]lineShape, 300), make([]lineShape, 301)
	for i := range old {
		old[i] = shape("repeated line")
	}
	current[0] = shape("inserted")
	for i := 1; i < len(current); i++ {
		current[i] = shape("repeated line")
	}
	a := alignLines(old, current)
	b := alignLines(old, current)
	if len(a) != 300 || a[0] != [2]int{0, 1} || !reflect.DeepEqual(a, b) {
		t.Fatal("large replacement alignment changed")
	}
}

func TestSimilarityMatchesBigramCounts(t *testing.T) {
	// Compare with independent per-line frequency maps. Use both matrix
	// orientations and enough duplicates to exercise restoring the counts.
	counts := func(text string) map[[2]rune]int {
		runes := []rune(text)
		result := make(map[[2]rune]int)
		if len(runes) <= 800 {
			for i := 1; i < len(runes); i++ {
				result[[2]rune{runes[i-1], runes[i]}]++
			}
		}
		return result
	}
	reference := func(a, b lineShape) float64 {
		if a.text == b.text || a.key == b.key {
			return 1
		}
		left, right := counts(a.text), counts(b.text)
		total, common := 0, 0
		for g, n := range left {
			total += n
			common += min(n, right[g])
		}
		for _, n := range right {
			total += n
		}
		if total == 0 {
			return 0
		}
		return float64(2*common) / float64(total)
	}
	long := strings.Repeat("λ", 799)
	a := []lineShape{shape(""), shape("x"), shape("aaaaaa"), shape("Å🌍Å🌍λ"), shape("a == b"), shape(long + "a"), shape(long + "aa")}
	b := []lineShape{shape("aaaa"), shape("aaaaab"), shape("Å🌍λ"), shape("a==b"), shape(long + "b"), shape(long + "aa")}
	for range 2 {
		got := similarities(a, b)
		for i, left := range a {
			for j, right := range b {
				if want := reference(left, right); got[i*len(b)+j] != want {
					t.Fatalf("%dx%d at (%d,%d) got %g, want %g", len(a), len(b), i, j, got[i*len(b)+j], want)
				}
			}
		}
		a, b = b, a
	}
}

func TestOneSidedReviewClearsEarlierMatches(t *testing.T) {
	line := &Line{T: 1, Text: "val retryLimit = 200", Detail: LineDetail{NoNewline: true}}
	f := &FileDiff{Hunks: []*Hunk{{Lines: []*Line{line}}}}
	other := &FileDiff{Hunks: []*Hunk{{Lines: []*Line{{T: 2, Text: "val retryLimit = 201"}}}}}
	analyzeReview([]*FileDiff{other, f})
	if line.Detail.Move == nil || len(line.WD) == 0 {
		t.Fatal("expected an edited move")
	}
	analyzeReview([]*FileDiff{f})
	if line.Detail != (LineDetail{NoNewline: true}) || line.WD != nil {
		t.Fatal("one-sided review retained previous matches or lost the newline marker")
	}
}

func TestEditedMoveNeedsClearWinnerOnBothSides(t *testing.T) {
	for _, kind := range []int{1, 2} {
		a := &Line{T: kind, Text: "val retryLimit = 200"}
		b := &Line{T: 3 - kind, Text: "val retryLimit = 201"}
		c := &Line{T: 3 - kind, Text: "val retryLimit = 202"}
		f := &FileDiff{Hunks: []*Hunk{{Lines: []*Line{a}}, {Lines: []*Line{b, c}}}}
		analyzeReview([]*FileDiff{f})
		if a.Detail.Move != nil || b.Detail.Move != nil || c.Detail.Move != nil {
			t.Fatalf("kind %d: equally similar moves must remain unlinked", kind)
		}
	}
}
