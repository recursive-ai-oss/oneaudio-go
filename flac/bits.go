package flac

import (
	"encoding/binary"
	"math/bits"
)

// bitReader reads bits from b, most significant first. Reading past the end
// gives zeros and sets short, which the caller checks.
type bitReader struct {
	b     []byte
	pos   int    // next byte to load
	cache uint64 // unread bits, left aligned; bits below the top n may be set
	n     uint   // valid bits in cache
	short bool
}

func (r *bitReader) refill() {
	if r.pos+8 <= len(r.b) {
		r.cache |= binary.BigEndian.Uint64(r.b[r.pos:]) >> r.n
		r.pos += int((63 - r.n) >> 3)
		r.n |= 56
		return
	}
	for r.n <= 56 && r.pos < len(r.b) {
		r.cache |= uint64(r.b[r.pos]) << (56 - r.n)
		r.pos++
		r.n += 8
	}
}

// read returns the next k bits, k at most 56.
func (r *bitReader) read(k uint) uint64 {
	if r.n < k {
		r.refill()
		if r.n < k {
			r.short = true
			r.n, r.cache = 0, 0
			return 0
		}
	}
	v := r.cache >> (64 - k) // k == 0 gives 0: shifts of 64 are defined in Go
	r.cache <<= k
	r.n -= k
	return v
}

// skip consumes k bits, any number.
func (r *bitReader) skip(k int) {
	if k <= int(r.n) {
		r.cache <<= uint(k)
		r.n -= uint(k)
		return
	}
	bit := r.pos*8 - int(r.n) + k
	if bit > len(r.b)*8 {
		r.short, r.pos, r.n, r.cache = true, len(r.b), 0, 0
		return
	}
	r.pos, r.n, r.cache = bit/8, 0, 0
	r.read(uint(bit % 8))
}

// signed returns the next k bits as a two's complement number.
func (r *bitReader) signed(k uint) int64 {
	if k == 0 {
		return 0
	}
	return int64(r.read(k)<<(64-k)) >> (64 - k)
}

// unary returns the number of zero bits before the next one bit, and consumes
// them all.
func (r *bitReader) unary() uint64 {
	var total uint64
	for {
		if z := uint(bits.LeadingZeros64(r.cache)); z < r.n {
			r.cache <<= z + 1
			r.n -= z + 1
			return total + uint64(z)
		}
		total += uint64(r.n)
		r.n, r.cache = 0, 0
		r.refill()
		if r.n == 0 {
			r.short = true
			return total
		}
	}
}

// offset is the number of bytes consumed, a partly read byte included.
func (r *bitReader) offset() int { return r.pos - int(r.n>>3) }
