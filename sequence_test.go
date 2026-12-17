package main

import (
	"reflect"
	"testing"
)

func TestWordRanges(t *testing.T) {
	for _, tc := range []struct {
		a, b   string
		ar, br [][2]int
	}{
		{"val retries = 3", "val retries = 5", [][2]int{{14, 15}}, [][2]int{{14, 15}}},
		{"one thing", "something else entirely", nil, nil},
		{"val färg = blå", "val färg = grön", [][2]int{{11, 14}}, [][2]int{{11, 15}}},
		{"same line", "same line", [][2]int{}, [][2]int{}},
		{"let x = old(a, b)", "let x = new(c, b)", [][2]int{{8, 11}, {12, 13}}, [][2]int{{8, 11}, {12, 13}}},
	} {
		t.Run(tc.a, func(t *testing.T) {
			ar, br := WordRanges(tc.a, tc.b)
			if !reflect.DeepEqual(ar, tc.ar) || !reflect.DeepEqual(br, tc.br) {
				t.Fatalf("got %v/%v, want %v/%v", ar, br, tc.ar, tc.br)
			}
		})
	}
}

func TestSequenceMatcherEarliestTie(t *testing.T) {
	got := matchingBlocks([]string{"a", "b", "a", "c"}, []string{"b", "a", "b", "c"})
	want := []sequenceMatch{{0, 1, 2}, {3, 3, 1}, {4, 4, 0}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v", got)
	}
}
