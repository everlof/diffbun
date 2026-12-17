package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func FuzzCanonicalJSONString(f *testing.F) {
	for _, value := range []string{"", "Åtgärd 🎉 <&>\u2028\u2029", "\x00\x01\b\f\n\r\t\x1f", "a\xffb\xc0\xafc", "\\\"hello"} {
		f.Add(value)
	}
	f.Fuzz(func(t *testing.T, value string) {
		got := canonicalJSON(value)
		var roundTrip string
		if err := json.Unmarshal([]byte(got), &roundTrip); err != nil {
			t.Fatal(err)
		}
		if roundTrip != string([]rune(value)) {
			t.Fatal("canonical encoding changed the string")
		}
		// Existing cache keys keep Unicode and HTML characters unescaped.
		if strings.Contains(got, `\u2028`) || strings.Contains(got, `\u2029`) || strings.Contains(got, `\u003c`) {
			// These sequences may themselves be literal user input.
			if !strings.Contains(value, `\u`) {
				t.Fatal("canonical encoding changed Unicode escaping")
			}
		}
	})
}

func BenchmarkCacheKey(b *testing.B) {
	lines := make(map[string]any, 1000)
	for i := 0; i < 1000; i++ {
		lines[fmt.Sprint(i)] = map[string]any{"line": i + 1, "text": fmt.Sprintf("if item%d != nil { return repository.load(\"Åtgärd 🎉\") }\n", i), "attention": map[string]any{"type": "score", "instructions": "How carefully must a reviewer read this changed line in the file and change context?"}}
	}
	body := map[string]any{"model": "jev", "input": map[string]any{"lines": lines}, "context": strings.Repeat("Review a change with Unicode text.\n", 200)}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CacheKey(body)
	}
}
