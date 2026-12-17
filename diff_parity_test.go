package main

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func referenceParseHunk(f *FileDiff, m, lines []string, i int) int {
	oldStart, _ := strconv.Atoi(m[1])
	newStart, _ := strconv.Atoi(m[3])
	oldLen, newLen := 1, 1
	if m[2] != "" {
		oldLen, _ = strconv.Atoi(m[2])
	}
	if m[4] != "" {
		newLen, _ = strconv.Atoi(m[4])
	}
	h := &Hunk{OS: oldStart, OL: oldLen, NS: newStart, NL: newLen, Section: strings.TrimSpace(m[5]), Lines: []*Line{}}
	o, n, oldLeft, newLeft := oldStart, newStart, oldLen, newLen
	for i < len(lines) && (oldLeft > 0 || newLeft > 0) {
		raw := lines[i]
		tag := byte(0)
		body := ""
		if len(raw) > 0 {
			tag, body = raw[0], strings.TrimSuffix(raw[1:], "\r")
		}
		switch tag {
		case '+':
			h.Lines = append(h.Lines, &Line{T: 1, N: n, Text: body})
			n++
			newLeft--
		case '-':
			h.Lines = append(h.Lines, &Line{T: 2, O: o, Text: body})
			o++
			oldLeft--
		case ' ', 0:
			h.Lines = append(h.Lines, &Line{O: o, N: n, Text: body})
			o++
			n++
			oldLeft--
			newLeft--
		case '\\':
			if len(h.Lines) > 0 {
				h.Lines[len(h.Lines)-1].Detail.NoNewline = true
			}
		default:
			goto done
		}
		i++
	}
done:
	for i < len(lines) && strings.HasPrefix(lines[i], `\`) {
		if len(h.Lines) > 0 {
			h.Lines[len(h.Lines)-1].Detail.NoNewline = true
		}
		i++
	}
	f.Hunks = append(f.Hunks, h)
	return i
}

func TestParseHunkStorageParity(t *testing.T) {
	cases := []struct{ header, rows string }{
		{"@@ -1,0 +1,0 @@", ""},
		{"@@ -1 +1 @@", "-old\r\n\\ No newline at end of file\n+new\r\n\\ No newline at end of file\nnext"},
		{"@@ -1,4 +1,4 @@ section", " context\n-old\n+new\n"},
		{"@@ -10,2 +20,2 @@", "-first\n-second\n+new\n+last\n+outside"},
		{"@@ -1,3 +1,3 @@", " context\n?malformed\n-rest"},
		{"@@ -1,2 +1,1 @@", "-old\n\nnext"},
		{"@@ -1 +1 @@", "\\ No newline at end of file\n-old\n+new\n"},
		{"@@ -1 +1 @@", "unexpected"},
	}
	for _, tc := range cases {
		m := hunkPattern.FindStringSubmatch(tc.header)
		lines := strings.Split(tc.rows, "\n")
		got, want := &FileDiff{}, &FileDiff{}
		gotIndex, wantIndex := parseHunk(got, m, lines, 0), referenceParseHunk(want, m, lines, 0)
		if gotIndex != wantIndex || !reflect.DeepEqual(got, want) {
			t.Fatalf("%q / %q: consumed %d vs %d or changed parsed rows", tc.header, tc.rows, gotIndex, wantIndex)
		}
	}
}
