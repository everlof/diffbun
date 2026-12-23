package main

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

// MessagePack, decoded into the values the JSON summary walks: maps by their keys' text, slices, json.Number for
// integers, strings, bools and nil. Floats, binary data, extensions and timestamps are values of their own, so a row
// can tell them apart. assets/formatted-diff.js decodes the same way for the tree.

type mpFloat struct {
	v    float64
	bits int
}
type mpBin []byte
type mpExt struct {
	kind int8
	data []byte
}
type mpTime struct {
	sec  int64
	nsec uint32
}

// The bytes that give a value's length, or an integer, after its first byte.
var mpWidths = map[byte]int{0xc4: 1, 0xc5: 2, 0xc6: 4, 0xc7: 1, 0xc8: 2, 0xc9: 4, 0xcc: 1, 0xcd: 2, 0xce: 4, 0xcf: 8,
	0xd0: 1, 0xd1: 2, 0xd2: 4, 0xd3: 8, 0xd9: 1, 0xda: 2, 0xdb: 4, 0xdc: 2, 0xdd: 4, 0xde: 2, 0xdf: 4}

type mpReader struct {
	data []byte
	at   int
}

func decodeMsgpack(data []byte) (any, error) {
	if data == nil {
		return nil, nil
	}
	if len(data) == 0 {
		return nil, errors.New("the file is empty")
	}
	r := &mpReader{data: data}
	value, err := r.value(0)
	if err != nil {
		return nil, err
	}
	if rest := len(data) - r.at; rest > 0 {
		return nil, fmt.Errorf("%s %s after the value, which ends at byte %d", groupDigits(rest), plural(rest, "byte"), r.at)
	}
	return value, nil
}

func (r *mpReader) take(n uint64) ([]byte, error) {
	if n > uint64(len(r.data)-r.at) {
		return nil, fmt.Errorf("the data ends inside a value, at byte %d", len(r.data))
	}
	b := r.data[r.at : r.at+int(n)]
	r.at += int(n)
	return b, nil
}

func (r *mpReader) size(n int) (uint64, error) {
	b, err := r.take(uint64(n))
	if err != nil {
		return 0, err
	}
	switch n {
	case 1:
		return uint64(b[0]), nil
	case 2:
		return uint64(binary.BigEndian.Uint16(b)), nil
	case 4:
		return uint64(binary.BigEndian.Uint32(b)), nil
	}
	return binary.BigEndian.Uint64(b), nil
}

func (r *mpReader) value(depth int) (any, error) {
	if depth > 1000 {
		return nil, errors.New("values are nested too deeply")
	}
	head, err := r.take(1)
	if err != nil {
		return nil, err
	}
	c := head[0]
	switch {
	case c <= 0x7f:
		return json.Number(strconv.Itoa(int(c))), nil
	case c >= 0xe0:
		return json.Number(strconv.Itoa(int(int8(c)))), nil
	case c >= 0xa0 && c <= 0xbf:
		return r.str(uint64(c & 0x1f))
	case c >= 0x90 && c <= 0x9f:
		return r.array(uint64(c&0x0f), depth)
	case c >= 0x80 && c <= 0x8f:
		return r.object(uint64(c&0x0f), depth)
	}
	switch c {
	case 0xc0:
		return nil, nil
	case 0xc2:
		return false, nil
	case 0xc3:
		return true, nil
	case 0xca:
		b, err := r.take(4)
		if err != nil {
			return nil, err
		}
		return mpFloat{float64(math.Float32frombits(binary.BigEndian.Uint32(b))), 32}, nil
	case 0xcb:
		b, err := r.take(8)
		if err != nil {
			return nil, err
		}
		return mpFloat{math.Float64frombits(binary.BigEndian.Uint64(b)), 64}, nil
	case 0xd4, 0xd5, 0xd6, 0xd7, 0xd8:
		return r.ext(uint64(1) << (c - 0xd4))
	}
	width, ok := mpWidths[c]
	if !ok {
		return nil, fmt.Errorf("byte %d is 0xc1, which MessagePack never uses", r.at-1)
	}
	n, err := r.size(width)
	if err != nil {
		return nil, err
	}
	switch c {
	case 0xc4, 0xc5, 0xc6:
		b, err := r.take(n)
		return mpBin(b), err
	case 0xc7, 0xc8, 0xc9:
		return r.ext(n)
	case 0xcc, 0xcd, 0xce, 0xcf:
		return json.Number(strconv.FormatUint(n, 10)), nil
	case 0xd0, 0xd1, 0xd2, 0xd3:
		// The unsigned bits of a signed integer of that width.
		shift := 64 - 8*width
		return json.Number(strconv.FormatInt(int64(n<<shift)>>shift, 10)), nil
	case 0xd9, 0xda, 0xdb:
		return r.str(n)
	case 0xdc, 0xdd:
		return r.array(n, depth)
	}
	return r.object(n, depth)
}

func (r *mpReader) str(n uint64) (any, error) {
	b, err := r.take(n)
	return string(b), err
}

func (r *mpReader) ext(n uint64) (any, error) {
	kind, err := r.take(1)
	if err != nil {
		return nil, err
	}
	data, err := r.take(n)
	if err != nil {
		return nil, err
	}
	// Extension -1 is MessagePack's timestamp, in one of three sizes.
	if int8(kind[0]) == -1 {
		switch len(data) {
		case 4:
			return mpTime{int64(binary.BigEndian.Uint32(data)), 0}, nil
		case 8:
			v := binary.BigEndian.Uint64(data)
			return mpTime{int64(v & 0x3ffffffff), uint32(v >> 34)}, nil
		case 12:
			return mpTime{int64(binary.BigEndian.Uint64(data[4:])), binary.BigEndian.Uint32(data)}, nil
		}
	}
	return mpExt{int8(kind[0]), data}, nil
}

func (r *mpReader) array(n uint64, depth int) (any, error) {
	// Every value takes a byte at least, which also bounds what a damaged length can ask for.
	if n > uint64(len(r.data)-r.at) {
		return nil, fmt.Errorf("an array of %d %s doesn't fit in the %d bytes after byte %d", n, plural(int(min(n, 2)), "value"), len(r.data)-r.at, r.at)
	}
	// Room for the length it claims, at every level of a file made for it, would be gigabytes.
	values := make([]any, 0, min(n, 1024))
	for range n {
		v, err := r.value(depth + 1)
		if err != nil {
			return nil, err
		}
		values = append(values, v)
	}
	return values, nil
}

func (r *mpReader) object(n uint64, depth int) (any, error) {
	if n > uint64(len(r.data)-r.at)/2 {
		return nil, fmt.Errorf("a map of %d %s doesn't fit in the %d bytes after byte %d", n, plural(int(min(n, 2)), "key"), len(r.data)-r.at, r.at)
	}
	values := make(map[string]any, min(n, 1024))
	for range n {
		key, err := r.value(depth + 1)
		if err != nil {
			return nil, err
		}
		v, err := r.value(depth + 1)
		if err != nil {
			return nil, err
		}
		values[mpKey(key)] = v
	}
	return values, nil
}

// A map key as a path names it: a string as it is, any other key as its value's text.
func mpKey(key any) string {
	if s, ok := key.(string); ok {
		return s
	}
	return mpText(key, false)
}

// A value's text: the same for the same value, whatever its encoding, with a map's keys sorted. Short shows 32
// bytes of longer binary data, for a row.
func mpText(v any, short bool) string {
	var out strings.Builder
	mpWrite(&out, v, short)
	return out.String()
}

// What a row shows of a value whose other version is other: binary data that changed shows from where it first
// differs, so the two never read the same.
func mpShow(v, other any) string {
	switch v := v.(type) {
	case mpBin:
		if o, ok := other.(mpBin); ok {
			return mpBytes(v, true, firstDifference(v, o))
		}
	case mpExt:
		if o, ok := other.(mpExt); ok && o.kind == v.kind {
			return fmt.Sprintf("ext %d %s", v.kind, mpBytes(v.data, true, firstDifference(v.data, o.data)))
		}
	}
	return mpText(v, true)
}

func firstDifference(a, b []byte) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

func mpWrite(out *strings.Builder, v any, short bool) {
	switch v := v.(type) {
	case nil:
		out.WriteString("null")
	case bool:
		out.WriteString(strconv.FormatBool(v))
	case json.Number:
		out.WriteString(string(v))
	case mpFloat:
		out.WriteString(mpFloatText(v.v, v.bits))
	case string:
		out.WriteString(jsonQuote(v))
	case mpBin:
		out.WriteString(mpBytes(v, short, 0))
	case mpExt:
		fmt.Fprintf(out, "ext %d %s", v.kind, mpBytes(v.data, short, 0))
	case mpTime:
		out.WriteString(time.Unix(v.sec, int64(v.nsec)).UTC().Format(time.RFC3339Nano))
	case []any:
		out.WriteByte('[')
		for i, x := range v {
			if i > 0 {
				out.WriteByte(',')
			}
			mpWrite(out, x, short)
		}
		out.WriteByte(']')
	case map[string]any:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				out.WriteByte(',')
			}
			out.WriteString(jsonQuote(k))
			out.WriteByte(':')
			mpWrite(out, v[k], short)
		}
		out.WriteByte('}')
	}
}

func jsonQuote(s string) string {
	// A row shows <, > and & as they are, where json.Marshal would write them as escapes for HTML.
	var out strings.Builder
	e := json.NewEncoder(&out)
	e.SetEscapeHTML(false)
	_ = e.Encode(s)
	return strings.TrimSuffix(out.String(), "\n")
}

// Binary data as <0a1b2c3d 4e5f>, in groups of four bytes. Short shows 32 bytes of longer data, and how many there
// are: the first, or those around at, the first byte that differs from the other version's, when that is further on.
// assets/formatted-diff.js writes the same.
func mpBytes(b []byte, short bool, at int) string {
	from, to := 0, len(b)
	if short && len(b) > 32 {
		if at >= 24 {
			from = max(0, min(at/4*4-8, len(b)-32))
		}
		to = from + 32
	}
	var out strings.Builder
	out.WriteByte('<')
	if from > 0 {
		out.WriteString("… ")
	}
	for i := from; i < to; i += 4 {
		if i > from {
			out.WriteByte(' ')
		}
		out.WriteString(hex.EncodeToString(b[i:min(i+4, to)]))
	}
	if to < len(b) {
		out.WriteString(" …")
	}
	out.WriteByte('>')
	if to-from < len(b) {
		fmt.Fprintf(&out, " %s bytes", groupDigits(len(b)))
	}
	return out.String()
}

func groupDigits(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// A float as JavaScript writes one, with a point when it is whole, so that 1.0 and the integer 1 read apart.
func mpFloatText(f float64, bits int) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	var s string
	if abs := math.Abs(f); abs == 0 || abs >= 1e-6 && abs < 1e21 {
		s = strconv.FormatFloat(f, 'f', -1, bits)
	} else {
		mantissa, exponent, _ := strings.Cut(strconv.FormatFloat(f, 'e', -1, bits), "e")
		s = mantissa + "e" + exponent[:1] + strings.TrimLeft(exponent[1:], "0")
	}
	if !strings.ContainsAny(s, ".e") {
		s += ".0"
	}
	return s
}
