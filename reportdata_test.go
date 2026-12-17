package main

import (
	"bytes"
	"encoding/json"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func mergeEmbeddedContents(t testing.TB, page []byte, data map[string]any) {
	t.Helper()
	block := regexp.MustCompile(`(?s)<script id="contents" type="application/x-ndjson">(.*?)</script>`).FindSubmatch(page)
	if block == nil {
		return
	}
	contents := asMap(data["contents"])
	if contents == nil {
		contents = map[string]any{}
		data["contents"] = contents
	}
	for i, row := range strings.Split(string(block[1]), "\n") {
		var content *string
		if err := json.Unmarshal([]byte(row), &content); err != nil {
			t.Fatal(err)
		}
		if content != nil {
			contents[strconv.Itoa(i)] = *content
		}
	}
}

func TestReportPayloadMatchesEncoder(t *testing.T) {
	for _, contents := range []any{
		map[string]any{"0": "", "2": "</script>\n<!--\u2028\u2029Å\xff"},
		map[string]any{}, nil,
		map[string]any{"01": "leading zero", "-1": "negative"},
		map[string]any{"10": "outside files", "other": "not an index"},
		map[string]any{"0": nil, "1": 100},
	} {
		data := map[string]any{"meta": map[string]any{"title": "Review"}, "files": []any{map[string]any{}, map[string]any{}, map[string]any{}}, "contents": contents}
		payload, err := encodeReport(data)
		if err != nil {
			t.Fatal(err)
		}
		want, err := compactJSON(data)
		if err != nil || !bytes.Equal(payload.raw, want) {
			t.Fatalf("JSON export changed: %v", err)
		}
		page, err := renderPageJSON(data, payload)
		if err != nil {
			t.Fatal(err)
		}
		block := regexp.MustCompile(`(?s)<script id="data" type="application/json">(.*?)</script>`).FindSubmatch(page)
		var embedded, expected map[string]any
		if len(block) != 2 || json.Unmarshal(block[1], &embedded) != nil || json.Unmarshal(want, &expected) != nil {
			t.Fatal("invalid embedded data")
		}
		mergeEmbeddedContents(t, page, embedded)
		if !reflect.DeepEqual(embedded, expected) {
			t.Fatal("deferred contents changed HTML report data")
		}
	}
}

func TestReportPayloadRejectsInvalidJSON(t *testing.T) {
	cycle := map[string]any{}
	cycle["self"] = cycle
	list := make([]any, 1)
	list[0] = list
	for _, value := range []any{make(chan int), math.NaN(), math.Inf(1), cycle, list} {
		if _, err := encodeReport(map[string]any{"files": []any{}, "invalid": value}); err == nil {
			t.Fatal("invalid report data was accepted")
		}
	}
}

func TestReportValuesMatchEncoder(t *testing.T) {
	values := []any{nil, true, false, -123, int64(-456), 1.25, json.Number("1e12"), []int{1, 2}, []any(nil), map[string]any(nil), struct{ Text string }{"</script>"}, reportLines{{Text: "Å\n", A: intPtr(0)}}}
	for _, value := range values {
		data := map[string]any{"value": value, "\xff": "invalid key", "a": []any{nil, true, "\u2028"}}
		got, err := encodeReport(data)
		want, wantErr := compactJSON(data)
		if err != nil || wantErr != nil || !bytes.Equal(got.raw, want) {
			t.Fatalf("JSON differs for %T: %v / %v", value, err, wantErr)
		}
	}
	got, err := encodeReport(nil)
	if err != nil || string(got.raw) != "null" {
		t.Fatalf("nil report = %s, %v", got.raw, err)
	}
}

func FuzzReportPayload(f *testing.F) {
	for _, seed := range []string{`{}`, `{"contents":{"0":"\n</script>"},"files":[{}]}`, `{"nested":[null,true,false,1.25,{"Å":"\u2028"}]}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		var data map[string]any
		if json.Unmarshal([]byte(raw), &data) != nil {
			return
		}
		got, err := encodeReport(data)
		want, wantErr := compactJSON(data)
		if err != nil || wantErr != nil || !bytes.Equal(got.raw, want) {
			t.Fatalf("JSON differs: %v / %v", err, wantErr)
		}
	})
}
