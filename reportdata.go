package main

import (
	"bytes"
	"sort"
	"strconv"
)

type reportPayload struct {
	raw          []byte
	contentStart int
	contentEnd   int
	contentRows  [][2]int
}

// Serialize each top-level section into one buffer. Content offsets let HTML
// defer decoding whole files while the JSON export keeps its existing format.
func encodeReport(data map[string]any) (reportPayload, error) {
	if data == nil {
		return reportPayload{raw: []byte("null")}, nil
	}
	out := make([]byte, 0, reportSizeHint(data))
	payload := reportPayload{contentRows: lazyContentRows(data)}
	out = append(out, '{')
	for i, key := range sortedReportKeys(data) {
		if i > 0 {
			out = append(out, ',')
		}
		out = appendJSONText(out, key)
		out = append(out, ':')
		if key != "contents" || payload.contentRows == nil {
			var err error
			out, err = appendReportValue(out, data[key], 0)
			if err != nil {
				return reportPayload{}, err
			}
			continue
		}
		payload.contentStart = len(out)
		contents := asMap(data[key])
		out = append(out, '{')
		for i, key := range sortedReportKeys(contents) {
			if i > 0 {
				out = append(out, ',')
			}
			out = appendJSONText(out, key)
			out = append(out, ':')
			start := len(out)
			out = appendJSONText(out, contents[key].(string))
			index, _ := strconv.Atoi(key)
			payload.contentRows[index] = [2]int{start, len(out)}
		}
		out = append(out, '}')
		payload.contentEnd = len(out)
	}
	payload.raw = append(out, '}')
	return payload, nil
}

// Source text dominates report size. Reserve room for it and the small row
// fields so large reports rarely need to copy a growing output buffer.
func reportSizeHint(data map[string]any) int {
	size := 4096
	for _, value := range asMap(data["contents"]) {
		size += len(asString(value)) + 16
	}
	for _, value := range asSlice(data["files"]) {
		size += 512
		for _, value := range asSlice(asMap(value)["hunks"]) {
			hunk := asSlice(value)
			if len(hunk) < 6 {
				continue
			}
			lines, _ := hunk[5].(reportLines)
			for _, line := range lines {
				size += len(line.Text) + len(line.Why) + 64
			}
		}
	}
	return size
}

func sortedReportKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func lazyContentRows(data map[string]any) [][2]int {
	contents := asMap(data["contents"])
	count := len(asSlice(data["files"]))
	if len(contents) == 0 || count == 0 {
		return nil
	}
	for key, value := range contents {
		index, err := strconv.Atoi(key)
		if err != nil || index < 0 || index >= count || strconv.Itoa(index) != key {
			return nil
		}
		if _, ok := value.(string); !ok {
			return nil
		}
	}
	return make([][2]int, count)
}

func (payload reportPayload) writeData(out *bytes.Buffer) {
	if payload.contentRows == nil {
		writeScriptJSON(out, payload.raw)
		return
	}
	writeScriptJSON(out, payload.raw[:payload.contentStart])
	out.WriteString("{}")
	writeScriptJSON(out, payload.raw[payload.contentEnd:])
}

func (payload reportPayload) writeContents(out *bytes.Buffer) {
	if payload.contentRows == nil {
		return
	}
	out.WriteString(`<script id="contents" type="application/x-ndjson">`)
	for i, span := range payload.contentRows {
		if i > 0 {
			out.WriteByte('\n')
		}
		if span[1] == 0 {
			out.WriteString("null")
		} else {
			writeScriptJSON(out, payload.raw[span[0]:span[1]])
		}
	}
	out.WriteString("</script>")
}
