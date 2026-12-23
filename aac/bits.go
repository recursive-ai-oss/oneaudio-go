package aac

import "encoding/binary"

// bitReader reads bits, most significant first. Reads past the end give zeros
// and are detected with overrun.
type bitReader struct {
	data []byte
	pos  int // in bits
}

// window returns the bits from the position on, the next one highest. At least
// 57 of them are the data's, or zeros past its end.
func (r *bitReader) window() uint64 {
	var v uint64
	if i := r.pos >> 3; i+8 <= len(r.data) {
		v = binary.BigEndian.Uint64(r.data[i:])
	} else {
		for k := i; k < i+8; k++ {
			v <<= 8
			if k < len(r.data) {
				v |= uint64(r.data[k])
			}
		}
	}
	return v << (r.pos & 7)
}

// peek returns the next n bits, n at most 32, without consuming them.
func (r *bitReader) peek(n int) uint32 { return uint32(r.window() >> (64 - n)) }

func (r *bitReader) read(n int) int {
	v := r.peek(n)
	r.pos += n
	return int(v)
}

func (r *bitReader) bit() bool { return r.read(1) != 0 }

func (r *bitReader) skip(n int) { r.pos += n }

// left is the number of bits not yet read; it is negative after an overrun.
func (r *bitReader) left() int { return 8*len(r.data) - r.pos }

func (r *bitReader) overrun() bool { return r.left() < 0 }

// align moves to the next multiple of eight bits from the start of the data.
func (r *bitReader) align() { r.pos = (r.pos + 7) &^ 7 }
