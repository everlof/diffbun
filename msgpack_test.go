package main

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"math"
	"runtime"
	"strings"
	"testing"
)

func mpHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestMsgpackValuesReadAsText(t *testing.T) {
	for _, tc := range []struct{ name, data, want string }{
		{"fixint and negative fixint", "92 7f e0", "[127,-32]"},
		{"widths of the same integer", "93 01 cd 00 01 d2 00 00 00 01", "[1,1,1]"},
		{"signed and unsigned limits", "93 d0 80 d3 ff ff ff ff ff ff ff fe cf ff ff ff ff ff ff ff ff", "[-128,-2,18446744073709551615]"},
		{"floats keep a point", "93 cb 3f f0 00 00 00 00 00 00 ca 3d cc cc cd cb 7f f8 00 00 00 00 00 00", "[1.0,0.1,NaN]"},
		{"literals", "93 c0 c2 c3", "[null,false,true]"},
		{"strings", "92 a3 41 6e 6e d9 03 3c 26 3e", `["Ann","<&>"]`},
		{"keys sorted, any type", "83 a1 62 01 a1 61 02 01 a1 78", `{"1":"x","a":2,"b":1}`},
		{"binary", "c4 05 01 02 03 04 05", "<01020304 05>"},
		{"extension", "d4 05 aa", "ext 5 <aa>"},
		{"timestamp 32", "d6 ff 00 00 00 00", "1970-01-01T00:00:00Z"},
		{"timestamp 64", "d7 ff 00 00 00 04 00 00 00 01", "1970-01-01T00:00:01.000000001Z"},
		{"timestamp 96", "c7 0c ff 00 00 00 00 ff ff ff ff ff ff ff ff", "1969-12-31T23:59:59Z"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v, err := decodeMsgpack(mpHex(t, tc.data))
			if err != nil {
				t.Fatal(err)
			}
			if got := mpText(v, false); got != tc.want {
				t.Fatalf("got %s, want %s", got, tc.want)
			}
		})
	}
	long := append(mpHex(t, "c4 28"), make([]byte, 40)...)
	v, _ := decodeMsgpack(long)
	if got := mpText(v, true); got != "<00000000 00000000 00000000 00000000 00000000 00000000 00000000 00000000 …> 40 bytes" {
		t.Fatalf("a long binary value is shown short: %s", got)
	}
	// A change past the first bytes shows where it is.
	a := make([]byte, 64)
	for i := range a {
		a[i] = byte(i)
	}
	b := append([]byte(nil), a...)
	b[50] = 0xff
	if got := mpShow(mpBin(b), mpBin(a)); got != "<… 20212223 24252627 28292a2b 2c2d2e2f 3031ff33 34353637 38393a3b 3c3d3e3f> 64 bytes" {
		t.Fatalf("a changed binary value shows where it changed: %s", got)
	}
	for f, want := range map[float64]string{1e21: "1e+21", 1e-7: "1e-7", 1.5e-7: "1.5e-7", 123456: "123456.0", math.Copysign(0, -1): "-0.0", math.Inf(-1): "-Infinity"} {
		if got := mpFloatText(f, 64); got != want {
			t.Errorf("%v reads %s, want %s", f, got, want)
		}
	}
}

func TestMsgpackThatDoesNotDecodeSaysWhere(t *testing.T) {
	for data, want := range map[string]string{
		"":                  "the file is empty",
		"a5 61 62":          "the data ends inside a value, at byte 3",
		"82 a1 61":          "a map of 2 keys doesn't fit in the 2 bytes after byte 1",
		"c1":                "byte 0 is 0xc1",
		"01 02":             "1 byte after the value, which ends at byte 1",
		"dd ff ff ff ff":    "an array of 4294967295 values doesn't fit in the 0 bytes after byte 5",
		"df 00 01 00 00 00": "a map of 65536 keys",
	} {
		_, err := decodeMsgpack(mpHex(t, data))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", data, err, want)
		}
	}
}

func TestMsgpackNestedLengthsTakeLittleMemory(t *testing.T) {
	// Arrays in arrays, each as long as the bytes after it allow.
	data := make([]byte, 0, 500000)
	for range 99 {
		data = append(data, 0xdd)
		data = binary.BigEndian.AppendUint32(data, uint32(cap(data)-len(data)-4))
	}
	data = data[:cap(data)]
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := decodeMsgpack(data)
	runtime.ReadMemStats(&after)
	if used := (after.TotalAlloc - before.TotalAlloc) >> 20; err == nil || used > 200 {
		t.Fatalf("a file of 0.5 MB took %d MB: %v", used, err)
	}
}

func TestMsgpackSummaryComparesValuesNotEncodings(t *testing.T) {
	// {"name":"Ann","n":1,"tags":["x"],"blob":<0102>}
	before := "84 a4 6e 61 6d 65 a3 41 6e 6e a1 6e 01 a4 74 61 67 73 91 a1 78 a4 62 6c 6f 62 c4 02 01 02"
	// The same keys in another order, n written as a 16-bit integer, a tag and a timestamp added, one byte changed.
	after := "85 a1 6e cd 00 01 a4 6e 61 6d 65 a3 41 6e 6e a4 74 61 67 73 92 a1 78 a1 79 a4 62 6c 6f 62 c4 02 01 03 a2 61 74 d6 ff 00 00 00 00"
	f := &FileDiff{Path: "fixtures/profile.msgpack", Ext: "msgpack", Status: "M", Binary: true}
	if formattedKind(f) != "msgpack" {
		t.Fatalf("kind %q", formattedKind(f))
	}
	budget := 100000
	old, current := mpHex(t, before), mpHex(t, after)
	loadFormattedPreview(f, old, current, &budget)
	p := f.Formatted
	if p.Note != "" || p.Invalid != "" || p.Title != "MessagePack changes" {
		t.Fatalf("unexpected preview: %+v", p)
	}
	var got []string
	for _, r := range p.Rows {
		got = append(got, r.Path+" "+deref(r.Before)+" → "+deref(r.After))
	}
	want := []string{"/at  → 1970-01-01T00:00:00Z", "/blob <0102> → <0103>", `/tags/1  → "y"`}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("rows:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if p.Bytes["old"] != base64.StdEncoding.EncodeToString(old) || p.Bytes["new"] != base64.StdEncoding.EncodeToString(current) {
		t.Fatal("the page needs both versions' bytes for the tree and the hex view")
	}
	if budget != 100000-base64.StdEncoding.EncodedLen(len(old))-base64.StdEncoding.EncodedLen(len(current)) {
		t.Fatalf("the bytes count against the preview budget as base64, left %d", budget)
	}

	budget = 100000
	loadFormattedPreview(f, old, mpHex(t, "84 a4 6e 61 6d 65"), &budget)
	if !strings.HasPrefix(f.Formatted.Invalid, "After: not MessagePack: a map of 4 keys doesn't fit") || f.Formatted.Bytes["new"] == "" {
		t.Fatalf("MessagePack that doesn't decode still shows its bytes: %+v", f.Formatted)
	}
}

func TestBinaryFilesWithoutAPictureShowTheirBytes(t *testing.T) {
	f := &FileDiff{Path: "firmware/boot.bin", Ext: "bin", Status: "A", Binary: true}
	if formattedKind(f) != "bytes" {
		t.Fatalf("kind %q", formattedKind(f))
	}
	if formattedKind(&FileDiff{Path: "icon.png", Ext: "png", Binary: true}) != "" {
		t.Fatal("an image keeps its picture comparison")
	}
	if formattedKind(&FileDiff{Path: "strings.json", Ext: "json", Binary: true}) != "bytes" {
		t.Fatal("JSON that git finds binary, as in UTF-16, shows its bytes")
	}
	budget := 100000
	loadFormattedPreview(f, nil, []byte{0, 1, 2}, &budget)
	if p := f.Formatted; p.Title != "Bytes" || p.Bytes["new"] != "AAEC" || p.Bytes["old"] != "" || len(p.Rows) != 0 || p.Note != "" {
		t.Fatalf("unexpected preview: %+v", p)
	}
	f.Status = "M"
	loadFormattedPreview(f, make([]byte, 10), make([]byte, hexLimit+1), &budget)
	if !strings.Contains(f.Formatted.Note, "512 KB") || f.Formatted.Bytes != nil {
		t.Fatalf("a version over the limit says so: %+v", f.Formatted)
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
