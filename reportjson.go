package main

import (
	"encoding/json"
	"math"
	"strconv"
	"unicode/utf8"
)

// Keep the scored lines until serialization instead of boxing every field into
// another array. The wire format remains the same compact positional rows.
type reportLines []*Line

func (lines reportLines) MarshalJSON() ([]byte, error) {
	size := 2
	for _, line := range lines {
		size += len(line.Text) + len(line.Why) + 48
	}
	out := make([]byte, 0, size)
	return appendReportLines(out, lines), nil
}

func appendReportLines(out []byte, lines reportLines) []byte {
	out = append(out, '[')
	for i, line := range lines {
		if i > 0 {
			out = append(out, ',')
		}
		out = appendReportLine(out, line)
	}
	return append(out, ']')
}

// Write the report's common shapes directly into its final JSON buffer. Other
// values retain the standard encoder's semantics (including custom marshalers).
func appendReportValue(out []byte, value any, depth int) ([]byte, error) {
	// Let encoding/json detect cycles and excessive nesting instead of recursing
	// without a bound when callers supply data outside the report schema.
	if depth < 1000 {
		switch value := value.(type) {
		case nil:
			return append(out, "null"...), nil
		case string:
			return appendJSONText(out, value), nil
		case int:
			return strconv.AppendInt(out, int64(value), 10), nil
		case float64:
			// The render command decodes row integers as float64. Preserve the
			// encoder's formatting for other floats, including negative zero.
			if value >= -1<<53 && value <= 1<<53 && value == float64(int64(value)) && (value != 0 || !math.Signbit(value)) {
				return strconv.AppendInt(out, int64(value), 10), nil
			}
		case bool:
			return strconv.AppendBool(out, value), nil
		case reportLines:
			return appendReportLines(out, value), nil
		case []any:
			if value == nil {
				return append(out, "null"...), nil
			}
			out = append(out, '[')
			for i, item := range value {
				if i > 0 {
					out = append(out, ',')
				}
				var err error
				out, err = appendReportValue(out, item, depth+1)
				if err != nil {
					return nil, err
				}
			}
			return append(out, ']'), nil
		case map[string]any:
			if value == nil {
				return append(out, "null"...), nil
			}
			out = append(out, '{')
			for i, key := range sortedReportKeys(value) {
				if i > 0 {
					out = append(out, ',')
				}
				out = appendJSONText(out, key)
				out = append(out, ':')
				var err error
				out, err = appendReportValue(out, value[key], depth+1)
				if err != nil {
					return nil, err
				}
			}
			return append(out, '}'), nil
		}
	}
	raw, err := compactJSON(value)
	if err != nil {
		return nil, err
	}
	return append(out, raw...), nil
}

func appendReportLine(out []byte, line *Line) []byte {
	out = append(out, '[')
	out = strconv.AppendInt(out, int64(line.T), 10)
	out = append(out, ',')
	out = strconv.AppendInt(out, int64(line.O), 10)
	out = append(out, ',')
	out = strconv.AppendInt(out, int64(line.N), 10)
	out = append(out, ',')
	out = appendJSONText(out, line.Text)
	for field, size := 4, line.rowSize(); field < size; field++ {
		out = append(out, ',')
		switch field {
		case 4:
			out = appendOptionalInt(out, line.H)
		case 5:
			out = appendOptionalInt(out, line.A)
		case 6:
			if line.Reasons == nil {
				out = append(out, "null"...)
				continue
			}
			out = append(out, '[')
			for i, reason := range line.Reasons {
				if i > 0 {
					out = append(out, ',')
				}
				out = strconv.AppendInt(out, int64(reason), 10)
			}
			out = append(out, ']')
		case 7:
			out = appendOptionalInt(out, line.Commit)
		case 8:
			if line.WD == nil {
				out = append(out, "null"...)
				continue
			}
			out = append(out, '[')
			for i, span := range line.WD {
				if i > 0 {
					out = append(out, ',')
				}
				out = append(out, '[')
				out = strconv.AppendInt(out, int64(span[0]), 10)
				out = append(out, ',')
				out = strconv.AppendInt(out, int64(span[1]), 10)
				out = append(out, ']')
			}
			out = append(out, ']')
		case 9:
			out = appendJSONText(out, line.Why)
		}
	}
	return append(out, ']')
}

func appendOptionalInt(out []byte, value *int) []byte {
	if value == nil {
		return append(out, "null"...)
	}
	return strconv.AppendInt(out, int64(*value), 10)
}

// The standard encoder's replacement spelling varies with the Go version.
var invalidJSONByte = func() []byte {
	data, _ := json.Marshal(string([]byte{0xff}))
	return data[1 : len(data)-1]
}()

// Match encoding/json with EscapeHTML(false), including invalid UTF-8 and the
// JavaScript line separators, without allocating an encoded string per line.
func appendJSONText(out []byte, text string) []byte {
	const hex = "0123456789abcdef"
	out = append(out, '"')
	start := 0
	for i := 0; i < len(text); {
		c := text[i]
		if c >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(text[i:])
			switch {
			case size == 1:
				out = append(out, text[start:i]...)
				out = append(out, invalidJSONByte...)
				start = i + size
			case r == '\u2028' || r == '\u2029':
				out = append(out, text[start:i]...)
				out = append(out, '\\', 'u', '2', '0', '2', hex[r&15])
				start = i + size
			}
			i += size
			continue
		}
		if c >= 32 && c != '"' && c != '\\' {
			i++
			continue
		}
		out = append(out, text[start:i]...)
		switch c {
		case '"', '\\':
			out = append(out, '\\', c)
		case '\b':
			out = append(out, '\\', 'b')
		case '\f':
			out = append(out, '\\', 'f')
		case '\n':
			out = append(out, '\\', 'n')
		case '\r':
			out = append(out, '\\', 'r')
		case '\t':
			out = append(out, '\\', 't')
		default:
			out = append(out, '\\', 'u', '0', '0', hex[c>>4], hex[c&15])
		}
		i++
		start = i
	}
	out = append(out, text[start:]...)
	return append(out, '"')
}
