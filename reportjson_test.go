package main

import (
	"bytes"
	"testing"
)

func TestReportRowsMatchEncoder(t *testing.T) {
	texts := []string{"ordinary source", "Åtgärd 🎉 </script><!-- __DATA__", "\x00\x01\b\f\n\r\t\x1f\\\"\u2028\u2029", "invalid\xff\xc0\xaf"}
	var lines reportLines
	var rows []any
	for _, text := range texts {
		for mask := 0; mask < 64; mask++ {
			line := &Line{T: mask % 3, O: -mask, N: mask + 100, Text: text}
			if mask&1 != 0 {
				line.H = intPtr(0)
			}
			if mask&2 != 0 {
				line.A = intPtr(100)
			}
			if mask&4 != 0 {
				line.Reasons = []int{0, 3, 21}
			}
			if mask&8 != 0 {
				line.Commit = intPtr(0)
			}
			if mask&16 != 0 {
				line.WD = [][2]int{{0, 4}, {9, 19}}
			}
			if mask&32 != 0 {
				line.Why = text
			}
			lines = append(lines, line)
			rows = append(rows, line.Row())
		}
	}
	for _, line := range []*Line{{Reasons: []int{}}, {WD: [][2]int{}}, {Reasons: []int{}, WD: [][2]int{}, Why: "why"}} {
		lines = append(lines, line)
		rows = append(rows, line.Row())
	}
	got, err := compactJSON(lines)
	if err != nil {
		t.Fatal(err)
	}
	want, err := compactJSON(rows)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatal("direct row serialization changed the report JSON")
	}
	for _, empty := range []reportLines{nil, {}} {
		got, err := compactJSON(empty)
		if err != nil || string(got) != "[]" {
			t.Fatalf("empty row list = %s, %v; want []", got, err)
		}
	}
}

func FuzzReportJSONString(f *testing.F) {
	for _, text := range []string{"", "Åtgärd 🎉 </script><!-- __DATA__", "\x00\x01\b\f\n\r\t\x1f\\\"\u2028\u2029", "invalid\xff\xc0\xaf"} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		want, err := compactJSON(text)
		if err != nil {
			t.Fatal(err)
		}
		if got := appendJSONText(nil, text); !bytes.Equal(got, want) {
			t.Fatalf("JSON string differs: got %q; want %q", got, want)
		}
	})
}
