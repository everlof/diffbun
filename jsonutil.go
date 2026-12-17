package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asSlice(v any) []any {
	if a, ok := v.([]any); ok {
		return a
	}
	if a, ok := v.([]string); ok {
		r := make([]any, len(a))
		for i, s := range a {
			r[i] = s
		}
		return r
	}
	return nil
}
func asString(v any) string { s, _ := v.(string); return s }
func asInt(v any) int       { return int(asFloat(v)) }
func asFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	case string:
		f, _ := strconv.ParseFloat(x, 64)
		return f
	}
	return 0
}
func asBool(v any) bool { b, _ := v.(bool); return b }
func compactJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte{'\n'}), nil
}
func cloneMap(m map[string]any) map[string]any {
	r := make(map[string]any, len(m))
	for k, v := range m {
		r[k] = v
	}
	return r
}

// Python's sorted, Unicode-preserving JSON format keeps existing AI cache keys valid.
func canonicalJSON(v any) string {
	var out strings.Builder
	writeCanonicalJSON(&out, v)
	return out.String()
}

func writeCanonicalJSON(out *strings.Builder, v any) {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				out.WriteString(", ")
			}
			writeCanonicalString(out, k)
			out.WriteString(": ")
			writeCanonicalJSON(out, x[k])
		}
		out.WriteByte('}')
	case []any:
		out.WriteByte('[')
		for i, y := range x {
			if i > 0 {
				out.WriteString(", ")
			}
			writeCanonicalJSON(out, y)
		}
		out.WriteByte(']')
	case string:
		writeCanonicalString(out, x)
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(x))
	case float64:
		out.WriteString(strconv.FormatFloat(x, 'f', -1, 64))
	case int:
		out.WriteString(strconv.Itoa(x))
	default:
		b, err := compactJSON(x)
		if err != nil {
			fmt.Fprint(out, x)
			return
		}
		var normalized any
		if json.Unmarshal(b, &normalized) != nil {
			out.Write(b)
			return
		}
		writeCanonicalJSON(out, normalized)
	}
}

func writeCanonicalString(out *strings.Builder, text string) {
	out.WriteByte('"')
	start := 0
	for i := 0; i < len(text); {
		c := text[i]
		if c >= utf8.RuneSelf {
			_, size := utf8.DecodeRuneInString(text[i:])
			if size == 1 {
				out.WriteString(text[start:i])
				out.WriteRune(utf8.RuneError)
				start = i + 1
			}
			i += size
			continue
		}
		if c >= 32 && c != '"' && c != '\\' {
			i++
			continue
		}
		out.WriteString(text[start:i])
		switch c {
		case '"', '\\':
			out.WriteByte('\\')
			out.WriteByte(c)
		case '\b':
			out.WriteString(`\b`)
		case '\f':
			out.WriteString(`\f`)
		case '\n':
			out.WriteString(`\n`)
		case '\r':
			out.WriteString(`\r`)
		case '\t':
			out.WriteString(`\t`)
		default:
			const hex = "0123456789abcdef"
			out.WriteString(`\u00`)
			out.WriteByte(hex[c>>4])
			out.WriteByte(hex[c&15])
		}
		i++
		start = i
	}
	out.WriteString(text[start:])
	out.WriteByte('"')
}
