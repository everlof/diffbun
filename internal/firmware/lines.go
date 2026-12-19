package firmware

import (
	"bytes"
	"context"
	"encoding/binary"
	"path"
)

// Line tables are optional evidence. Decode only uncompressed DWARF 2–4,
// 32-bit unit lengths, and targets with a single operation per instruction.
// A symbol needs an exact address match; never borrow a nearby line.
type sourceLine struct {
	path   string
	number int
}
type lineReader struct {
	b   []byte
	bad bool
}

func (r *lineReader) take(n int) []byte {
	if n < 0 || n > len(r.b) {
		r.bad = true
		r.b = nil
		return nil
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v
}
func (r *lineReader) byte() byte {
	v := r.take(1)
	if r.bad {
		return 0
	}
	return v[0]
}
func (r *lineReader) leb(signed bool) int64 {
	var n int64
	for shift := 0; shift < 63; shift += 7 {
		b := r.byte()
		n |= int64(b&127) << shift
		if b&128 == 0 {
			if signed && b&64 != 0 {
				n |= -1 << (shift + 7)
			}
			return n
		}
	}
	r.bad = true
	return 0
}
func (r *lineReader) name() string {
	n := bytes.IndexByte(r.b[:min(1025, len(r.b))], 0)
	if n < 0 {
		r.bad = true
		return ""
	}
	return string(r.take(n + 1)[:n])
}

func (r *Record) sourceLines(ctx context.Context, data []byte, addresses map[uint64][]int) {
	if len(data) == 0 || len(data) > 8<<20 || len(addresses) == 0 {
		return
	}
	hits := map[uint64]sourceLine{}
	budget := 2_000_000
	for units := 0; units < 4096 && len(data) >= 4 && budget > 0; units++ {
		if ctx.Err() != nil {
			return
		}
		n := int(binary.LittleEndian.Uint32(data))
		data = data[4:]
		if n > len(data) {
			break
		}
		lines, ok := lineUnit(data[:n], addresses, &budget)
		data = data[n:]
		if !ok {
			continue
		}
		for pc, line := range lines {
			if prev, seen := hits[pc]; seen && prev != line {
				line = sourceLine{}
			}
			hits[pc] = line
		}
	}
	for pc, v := range hits {
		if v.path == "" {
			continue
		}
		for _, i := range addresses[pc] {
			r.Symbols[i].Path = v.path
			r.Symbols[i].Line = v.number
		}
	}
}

func lineUnit(data []byte, wanted map[uint64][]int, budget *int) (map[uint64]sourceLine, bool) {
	le := binary.LittleEndian
	if len(data) < 6 {
		return nil, false
	}
	version, n := le.Uint16(data), int(le.Uint32(data[2:]))
	if version < 2 || version > 4 || n > len(data)-6 {
		return nil, false
	}
	h := lineReader{b: data[6 : 6+n]}
	step := uint64(h.byte())
	if version == 4 && h.byte() != 1 {
		return nil, false
	}
	h.byte()
	base, span, first := int64(int8(h.byte())), int64(h.byte()), int(h.byte())
	if h.bad || step == 0 || span == 0 || first < 10 {
		return nil, false
	}
	operands := h.take(first - 1)
	dirs, files := []string{"."}, []string{""}
	for !h.bad {
		dir := h.name()
		if dir == "" {
			break
		}
		if len(dirs) >= 2048 {
			return nil, false
		}
		dirs = append(dirs, dir)
	}
	for !h.bad {
		name := h.name()
		if name == "" {
			break
		}
		dir := h.leb(false)
		h.leb(false)
		h.leb(false)
		if dir >= int64(len(dirs)) || len(files) >= 8192 {
			return nil, false
		}
		p := path.Join(dirs[dir], name)
		if path.IsAbs(name) || !Path(p) || len(p) > 1024 {
			p = ""
		}
		files = append(files, p)
	}
	if h.bad || len(h.b) != 0 {
		return nil, false
	}
	hits := map[uint64]sourceLine{}
	r := lineReader{b: data[6+n:]}
	pc, file, line := uint64(0), int64(1), int64(1)
	for len(r.b) > 0 && !r.bad {
		*budget--
		if *budget <= 0 {
			return nil, false
		}
		op := int(r.byte())
		prev := pc
		emit := false
		switch op {
		case 0:
			ext := r.take(int(r.leb(false)))
			if len(ext) == 0 {
				return nil, false
			}
			switch ext[0] {
			case 1:
				pc, file, line = 0, 1, 1
			case 2:
				switch len(ext) {
				case 5:
					pc = uint64(le.Uint32(ext[1:]))
				case 9:
					pc = le.Uint64(ext[1:])
				default:
					return nil, false
				}
			case 3:
				return nil, false // dynamically appended file table
			}
		case 1:
			emit = true
		case 2:
			delta := uint64(r.leb(false))
			if delta > ^uint64(0)/step {
				return nil, false
			}
			pc += step * delta
		case 3:
			line += r.leb(true)
		case 4:
			file = r.leb(false)
		case 8:
			pc += step * uint64((255-first)/int(span))
		case 9:
			v := r.take(2)
			if r.bad {
				return nil, false
			}
			pc += uint64(le.Uint16(v))
		default:
			if op < first {
				for range operands[op-1] {
					r.leb(false)
				}
			} else {
				adjusted := int64(op - first)
				pc += step * uint64(adjusted/span)
				line += base + adjusted%span
				emit = true
			}
		}
		if op != 0 && pc < prev || line < -100000000 || line > 100000000 {
			return nil, false
		}
		if emit && wanted[pc] != nil && line > 0 && file > 0 && file < int64(len(files)) && files[file] != "" {
			// The first row at a PC records the entry point, before inlined code.
			if _, ok := hits[pc]; !ok {
				hits[pc] = sourceLine{files[file], int(line)}
			}
		}
	}
	return hits, !r.bad
}
