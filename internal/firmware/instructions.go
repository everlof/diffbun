package firmware

import (
	"encoding/binary"
	"math/bits"
)

// Decode only control flow and stack effects. Offsets are relative to the
// current instruction. The graph walk never uses the host's disassembler.
type transfer uint8

const (
	nextInstruction transfer = iota
	jump
	conditional
	call
	indirect
	indirectJump
	returnToCaller
	unsupported
)

type instruction struct {
	size      int
	op        transfer
	offset    int
	stack     int // positive values reserve bytes
	uncertain bool
}

func signExtend(v uint32, width uint) int {
	return int(int32(v<<(32-width)) >> (32 - width))
}

func riscv(code []byte, wide bool) instruction {
	h := binary.LittleEndian.Uint16(code)
	if h&3 != 3 {
		return compressed(h, wide)
	}
	if len(code) < 4 || h&31 == 31 {
		return instruction{op: unsupported}
	}
	w := binary.LittleEndian.Uint32(code)
	d := instruction{size: 4}
	rd, rs := (w>>7)&31, (w>>15)&31
	switch w & 127 {
	case 0x6f: // JAL
		d.op = call
		d.uncertain = rd == 2
		if rd == 0 {
			d.op = jump
		}
		d.offset = signExtend(w>>31<<20|w&0xff000|w>>20&1<<11|w>>21&0x3ff<<1, 21)
	case 0x63: // B-type
		d.op = conditional
		d.offset = signExtend(w>>31<<12|w>>7&1<<11|w>>25&63<<5|w>>8&15<<1, 13)
	case 0x17: // AUIPC + JALR, including unrelaxed calls and tail jumps
		if rd != 0 && rd != 2 && len(code) >= 8 {
			b := binary.LittleEndian.Uint32(code[4:])
			if b&0x707f == 0x67 && (b>>15)&31 == rd {
				d.size = 8
				d.op = call
				if b>>7&31 == 0 {
					d.op = jump
				}
				d.offset = (int(int32(w&0xfffff000)) + int(int32(b)>>20)) &^ 1
				d.uncertain = b>>7&31 == 2
				return d
			}
		}
		d.uncertain = rd == 2
	case 0x67: // JALR
		d.op = indirect
		d.uncertain = rd == 2
		if rd == 0 {
			d.op = indirectJump
			if rs == 1 && w>>20 == 0 {
				d.op = returnToCaller
			}
		}
	case 0x13: // ADDI sp,sp,imm
		if rd == 2 {
			if rs == 2 && w&0x7000 == 0 {
				d.stack = -int(int32(w) >> 20)
			} else {
				d.uncertain = true
			}
		}
	case 0x73:
		if w == 0x30200073 || w == 0x10200073 || w == 0x00200073 {
			d.op = returnToCaller
		} else if rd == 2 || w&0x7000 == 0 {
			d.uncertain = true
		}
	case 0x23, 0x27, 0x0f, 0x07, 0x43, 0x47, 0x4b, 0x4f: // stores, fences and FP destinations
	case 0x03, 0x37, 0x33, 0x3b, 0x1b, 0x2f, 0x53:
		d.uncertain = rd == 2
	default:
		d.uncertain = true
	}
	return d
}

func compressed(half uint16, wide bool) instruction {
	h := uint32(half)
	rd := (h >> 7) & 31
	d := instruction{size: 2}
	switch h & 0xe003 {
	case 0x0000:
		if h == 0 {
			d.op = unsupported
		}
	case 0x0001: // C.ADDI
		if rd == 2 {
			d.stack = -signExtend(h>>12&1<<5|h>>2&31, 6)
		}
	case 0x6001: // C.ADDI16SP
		if rd == 2 {
			d.stack = -signExtend(h>>12&1<<9|h>>6&1<<4|h>>5&1<<6|h>>3&3<<7|h>>2&1<<5, 10)
		}
	case 0x2001, 0xa001: // C.JAL (RV32) or C.J
		if h&0x8000 == 0 && wide {
			d.uncertain = rd == 2
			break
		}
		d.op = jump
		if h&0x8000 == 0 {
			d.op = call
		}
		d.offset = signExtend(h>>12&1<<11|h>>11&1<<4|h>>9&3<<8|h>>8&1<<10|h>>7&1<<6|h>>6&1<<7|h>>3&7<<1|h>>2&1<<5, 12)
	case 0xc001, 0xe001: // C.BEQZ / C.BNEZ
		d.op = conditional
		d.offset = signExtend(h>>12&1<<8|h>>10&3<<3|h>>5&3<<6|h>>3&3<<1|h>>2&1<<5, 9)
	case 0x8002:
		if h&0x7c != 0 {
			d.uncertain = rd == 2
			break
		}
		switch {
		case rd == 0:
			d.op = unsupported
		case h&0x1000 != 0:
			d.op = indirect
		case rd == 1:
			d.op = returnToCaller
		default:
			d.op = indirectJump
		}
	case 0x4001, 0x0002, 0x4002, 0x6002:
		d.uncertain = rd == 2
	case 0xa002: // May encode Zcmp push/pop.
		d.uncertain = true
	}
	return d
}

func thumb(code []byte) instruction {
	a := binary.LittleEndian.Uint16(code)
	if a >= 0xe800 {
		if len(code) < 4 {
			return instruction{op: unsupported}
		}
		return thumbWide(a, binary.LittleEndian.Uint16(code[2:]))
	}
	d := instruction{size: 2}
	switch {
	case a&0xfe00 == 0xb400: // PUSH
		d.stack = 4 * bits.OnesCount16(a&0x1ff)
	case a&0xfe00 == 0xbc00: // POP
		d.stack = -4 * bits.OnesCount16(a&0x1ff)
		if a&0x100 != 0 {
			d.op = returnToCaller
		}
	case a&0xff00 == 0xb000:
		d.stack = -4 * int(a&127)
		if a&128 != 0 {
			d.stack = -d.stack
		}
	case a&0xff00 == 0x4700: // BX / BLX
		d.op = indirectJump
		if a&128 != 0 {
			d.op = indirect
		} else if a>>3&15 == 14 {
			d.op = returnToCaller
		}
	case a&0xf800 == 0xe000:
		d.op = jump
		d.offset = 4 + signExtend(uint32(a&2047)<<1, 12)
	case a&0xf000 == 0xd000 && a&0xf00 < 0xe00:
		d.op = conditional
		d.offset = 4 + signExtend(uint32(a&255)<<1, 9)
	case a&0xf500 == 0xb100: // CBZ / CBNZ
		d.op = conditional
		d.offset = 4 + int(a>>9&1<<6|a>>3&31<<1)
	case a&0xfc00 == 0x4400 && a&0x300 != 0x100:
		rd := a&7 | a>>4&8
		if rd == 13 {
			d.uncertain = true
		}
		if rd == 15 {
			d.op = indirectJump
		}
	case a&0xff00 == 0xbf00 && a&15 != 0: // predicated block
		d.uncertain = true
	case a&0xfe00 == 0xde00 || a&0xff00 == 0xbe00:
		d.uncertain = true
	}
	return d
}

func thumbWide(a, b uint16) instruction {
	d := instruction{size: 4}
	switch {
	case a&0xf800 == 0xf000 && b&0x8000 != 0:
		s, j1, j2 := uint32(a>>10&1), uint32(b>>13&1), uint32(b>>11&1)
		if b&0x5000 == 0 {
			if a&0x380 == 0x380 {
				d.uncertain = true
				break
			}
			d.op = conditional
			d.offset = 4 + signExtend(s<<20|j2<<19|j1<<18|uint32(a&63)<<12|uint32(b&2047)<<1, 21)
		} else if b&0x1000 != 0 {
			d.op = jump
			if b&0x4000 != 0 {
				d.op = call
			}
			d.offset = 4 + signExtend(s<<24|(1^j1^s)<<23|(1^j2^s)<<22|uint32(a&1023)<<12|uint32(b&2047)<<1, 25)
		} else {
			d.op = indirect
		} // BLX into ARM state
	case a == 0xe92d:
		d.stack = 4 * bits.OnesCount16(b)
	case a == 0xe8bd:
		d.stack = -4 * bits.OnesCount16(b)
		if b&0x8000 != 0 {
			d.op = returnToCaller
		}
	case a&0xffbf == 0xed2d && b&0xe00 == 0xa00: // the masked bit is part of the first register
		d.stack = 4 * int(b&255) // VPUSH
	case a&0xffbf == 0xecbd && b&0xe00 == 0xa00:
		d.stack = -4 * int(b&255)
	case a == 0xf84d && b&0xf00 == 0xd00:
		d.stack = int(b & 255) // STR pre-index
	case a == 0xf85d && b&0xf00 == 0xb00:
		d.stack = -int(b & 255)
		if b>>12 == 15 {
			d.op = returnToCaller
		}
	case (a&0xfbef == 0xf1ad || a&0xfbef == 0xf10d || a&0xfbff == 0xf2ad || a&0xfbff == 0xf20d) && b>>8&15 == 13:
		imm := int(a>>10&1<<11 | b>>12&7<<8 | b&255)
		if a&0x200 == 0 && imm > 255 {
			if imm < 1024 {
				d.uncertain = true
				break
			}
			imm = int(bits.RotateLeft32(uint32(128|imm&127), -(imm >> 7)))
		}
		d.stack = imm
		if a&128 == 0 {
			d.stack = -imm
		}
	case a&0xfff0 == 0xe8d0 && b&0xffe0 == 0xf000:
		d.op = indirectJump // TBB/TBH
	case a&0xfe00 == 0xf800:
		if a&0x70 == 0x50 && b>>12 == 15 { // a byte or a halfword is a prefetch hint
			d.op = indirectJump
		}
		if a&16 != 0 && b>>12 == 13 || a&15 == 13 && a&128 == 0 && b&0x900 == 0x900 {
			d.uncertain = true
		}
	default:
		d.uncertain = b>>8&15 == 13 || a&0xfff0 == 0xebad || a&0xfe00 == 0xe800 && a&0x20 != 0 && a&15 == 13
	}
	return d
}
