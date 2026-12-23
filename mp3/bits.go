package mp3

import "encoding/binary"

// bitReader reads bits from data, most significant first. Past the end it reads
// zeros.
type bitReader struct {
	data []byte
	pos  int // in bits
}

// window returns the bits from the position on, the next one highest. At least
// 57 of them are the data's, or zeros past its end.
func (r *bitReader) window() uint64 {
	var w uint64
	if i := r.pos >> 3; i+8 <= len(r.data) {
		w = binary.BigEndian.Uint64(r.data[i:])
	} else {
		for k := i; k < i+8; k++ {
			w <<= 8
			if k < len(r.data) {
				w |= uint64(r.data[k])
			}
		}
	}
	return w << (r.pos & 7)
}

// peek returns the next n bits without consuming them, 1 <= n <= 32.
func (r *bitReader) peek(n int) uint32 { return uint32(r.window() >> (64 - n)) }

func (r *bitReader) read(n int) int {
	if n == 0 {
		return 0
	}
	v := r.peek(n)
	r.pos += n
	return int(v)
}
