package firmware

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/binary"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const ELFAnalyzer = "elf/3"

// ReadELF accepts an unwrapped local executable. Its content hash identifies
// the image, never a Git checkout or CI run.
func ReadELF(ctx context.Context, image []byte, target Target, roots []StackRoot) (Record, error) {
	return readImage(ctx, image, target, roots, false)
}

// ReadELFOverview scans the same instructions but skips DWARF attribution,
// per-symbol digests and serialization of the complete graph.
func ReadELFOverview(ctx context.Context, image []byte, target Target, roots []StackRoot) (Record, error) {
	return readImage(ctx, image, target, roots, true)
}

func readImage(ctx context.Context, image []byte, target Target, roots []StackRoot, compact bool) (Record, error) {
	if ctx.Err() != nil {
		return Record{}, ctx.Err()
	}
	if len(image) == 0 || len(image) > MaxArchive {
		return Record{}, errors.New("empty or oversized ELF")
	}
	digest := Digest(image)
	b := Build{Target: target, Origin: "elf", Kind: "commit", Digest: digest, Time: time.Now().UTC(),
		Toolchain: "unknown", Optimization: "unknown", Workflow: "Local ELF", Artifact: "firmware.elf",
		Analyzer: ELFAnalyzer, Adapter: "elf/1", RevisionHint: digest[:12]}
	r := Record{Summary: Summary{Schema: Schema, Build: b, Roots: roots}}
	if err := r.Validate(); err != nil {
		return Record{}, err
	}
	if err := r.inspectImage(ctx, image, compact); err != nil {
		return Record{}, err
	}
	if compact && r.Graph != nil {
		r.Graph.Nodes = nil
	}
	return finishNative(r, digest, Options{Repository: target.Repository})
}

// Read only ordinary little-endian executable section and symbol tables.
// No segment is mapped, executed or decompressed. A companion analyzer can
// supply source and debug identities that the ELF symbol table lacks.
func (r *Record) inspectELF(ctx context.Context, b []byte) error {
	return r.inspectImage(ctx, b, false)
}

func (r *Record) inspectImage(ctx context.Context, b []byte, compact bool) error {
	r.ELFVersion = ELFAnalyzer
	bad := errors.New("unsupported or malformed firmware ELF")
	le := binary.LittleEndian
	if len(b) < 64 || string(b[:4]) != "\x7fELF" || b[5] != 1 || b[6] != 1 || le.Uint16(b[16:]) != uint16(elf.ET_EXEC) {
		return bad
	}
	wide := b[4] == 2
	word := func(b []byte) uint64 {
		if wide {
			return le.Uint64(b)
		}
		return uint64(le.Uint32(b))
	}
	off, n, step, sym := 32, 46, 40, 16
	if wide {
		off, n, step, sym = 40, 58, 64, 24
	} else if b[4] != 1 {
		return bad
	}
	count, names := int(le.Uint16(b[n+2:])), int(le.Uint16(b[n+4:]))
	base := word(b[off:])
	if count < 1 || count > 4096 || names >= count || int(le.Uint16(b[n:])) != step || base > uint64(len(b)) || int(base)+count*step > len(b) {
		return bad
	}
	type section struct {
		name, link        int
		kind              elf.SectionType
		flags, addr, size uint64
		data              []byte
		category          string
	}
	sections := make([]section, count)
	for i := range sections {
		row := b[int(base)+i*step:]
		s := &sections[i]
		w := 4
		if wide {
			w = 8
		}
		s.name = int(le.Uint32(row))
		s.kind = elf.SectionType(le.Uint32(row[4:]))
		s.flags = word(row[8:])
		s.addr = word(row[8+w:])
		pos := word(row[8+2*w:])
		s.size = word(row[8+3*w:])
		s.link = int(le.Uint32(row[8+4*w:]))
		if s.size > 1<<40 || s.flags&uint64(elf.SHF_COMPRESSED) != 0 {
			return bad
		}
		if s.kind != elf.SHT_NOBITS {
			if pos > uint64(len(b)) || s.size > uint64(len(b))-pos {
				return bad
			}
			s.data = b[pos : pos+s.size]
		}
	}
	str := func(table []byte, i int) string {
		if i >= len(table) {
			return ""
		}
		buf := table[i:min(i+512, len(table))]
		if end := bytes.IndexByte(buf, 0); end >= 0 && utf8.Valid(buf[:end]) {
			return string(buf[:end])
		}
		return ""
	}
	if sections[names].kind != elf.SHT_STRTAB {
		return bad
	}
	var lines []byte
	totals := map[string]int64{}
	for i := range sections {
		s := &sections[i]
		if str(sections[names].data, s.name) == ".debug_line" && s.kind == elf.SHT_PROGBITS {
			lines = s.data
		}
		if s.flags&uint64(elf.SHF_ALLOC) == 0 || s.size == 0 {
			continue
		}
		name := str(sections[names].data, s.name)
		switch {
		case strings.HasPrefix(name, ".noinit"), strings.HasPrefix(name, ".retained"):
			s.category = "retained"
		case strings.HasPrefix(name, ".assets"):
			s.category = "assets"
		case s.kind == elf.SHT_NOBITS:
			s.category = "bss"
		case s.flags&uint64(elf.SHF_EXECINSTR) != 0:
			s.category = "code"
		case s.flags&uint64(elf.SHF_WRITE) != 0:
			s.category = "data"
		default:
			s.category = "rodata"
		}
		totals[s.category] += int64(s.size)
	}
	if len(totals) == 0 {
		return bad
	}
	if len(r.Sections) == 0 {
		r.Sections = totals
		r.Coverage = append(r.Coverage, "sections")
	}
	provided := compact || len(r.Symbols) > 0
	machine := elf.Machine(le.Uint16(b[18:]))
	native := machine == elf.EM_RISCV || machine == elf.EM_ARM && !wide
	if provided && !native {
		if compact {
			r.Limits = append(r.Limits, "No supported Thumb or RISC-V function bodies for stack analysis")
		}
		return nil
	}
	var code []elfFunction
	var ranges []tableRange
	markers := make(map[string]uint64)
	for _, s := range sections {
		if !native || len(s.data) == 0 || s.category == "" {
			continue
		}
		name := str(sections[names].data, s.name)
		if kind := tableKind(name); kind != "" {
			ranges = append(ranges, tableRange{name, kind, s.data})
		}
	}
	addresses := map[uint64][]int{}
	remaining := 150000
	budget := 64 << 20
	for _, s := range sections {
		if s.kind != elf.SHT_SYMTAB {
			continue
		}
		if s.link >= count || sections[s.link].kind != elf.SHT_STRTAB || len(s.data)%sym != 0 || len(s.data)/sym > remaining {
			return bad
		}
		remaining -= len(s.data) / sym
		file := ""
		for data := s.data; len(data) > 0; data = data[sym:] {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			info, idx, at, sz := 12, 14, 4, 8
			if wide {
				info, idx, at, sz = 4, 6, 8, 16
			}
			typ := elf.SymType(data[info] & 15)
			if typ != elf.STT_FUNC && typ != elf.STT_OBJECT && typ != elf.STT_FILE && !(native && typ == elf.STT_NOTYPE) {
				continue
			}
			name := str(sections[s.link].data, int(le.Uint32(data)))
			if typ == elf.STT_FILE {
				file = ""
				if Path(name) {
					file = name
				}
				continue
			}
			j := int(le.Uint16(data[idx:]))
			size := word(data[sz:])
			addr := word(data[at:])
			if native && len(markers) < 512 && (strings.HasPrefix(name, "__start_") || strings.HasPrefix(name, "__stop_")) {
				markers[name] = addr
			}
			if j >= count || size == 0 || name == "" || typ != elf.STT_FUNC && typ != elf.STT_OBJECT {
				continue
			}
			sec := sections[j]
			if sec.category == "" {
				continue
			}
			isThumb := machine == elf.EM_ARM && addr&1 != 0
			if typ == elf.STT_FUNC && machine == elf.EM_ARM {
				addr &^= 1
			}
			if addr < sec.addr || addr-sec.addr > sec.size || size > sec.size-(addr-sec.addr) {
				return bad
			}
			if !clean(name) || strings.ContainsAny(name, "\x1b\x07\x08") {
				return bad
			}
			if native && typ == elf.STT_FUNC && sec.category == "code" && len(sec.data) > 0 && (machine != elf.EM_ARM || isThumb) {
				if len(code) >= 16000 {
					return errors.New("too many firmware functions")
				}
				start := addr - sec.addr
				code = append(code, elfFunction{name, addr, sec.data[start : start+size], data[info]>>4 == uint8(elf.STB_WEAK)})
			}
			if provided {
				continue
			}
			x := Symbol{Name: name, Bytes: int64(size), Section: sec.category, Scope: "global"}
			if data[info]>>4 == 0 {
				x.Scope = "static"
				x.Path = file
			}
			if len(sec.data) > 0 && budget >= int(size) {
				start := addr - sec.addr
				x.Hash = Digest(sec.data[start : start+size])
				budget -= int(size)
			}
			if len(r.Symbols) >= 16000 {
				return errors.New("too many firmware symbols")
			}
			if typ == elf.STT_FUNC {
				addresses[addr] = append(addresses[addr], len(r.Symbols))
			}
			r.Symbols = append(r.Symbols, x)
		}
	}
	if len(r.Symbols) > 0 && !provided {
		r.sourceLines(ctx, lines, addresses)
		r.Coverage = append(r.Coverage, "symbols")
	}
	if len(code) > 0 {
		for name, start := range markers {
			group, ok := strings.CutPrefix(name, "__start_")
			end, found := markers["__stop_"+group]
			if !ok || !found || end <= start || group == "" {
				continue
			}
			for _, s := range sections {
				if s.category != "" && start >= s.addr && end-s.addr <= uint64(len(s.data)) {
					ranges = append(ranges, tableRange{group, "registry", s.data[start-s.addr : end-s.addr]})
					break
				}
			}
		}
		return r.scanCalls(ctx, code, ranges, machine == elf.EM_ARM, wide)
	}
	r.Limits = append(r.Limits, "No supported Thumb or RISC-V function bodies for stack analysis")
	return nil
}
