package vorbis

import (
	"encoding/binary"
	"math/bits"
)

// bitReader reads a packet least significant bit first (Vorbis I 2). A read
// past the end sets eop, which stays set, and gives zero.
type bitReader struct {
	data  []byte
	pos   int    // the next byte to load
	cache uint64 // loaded bits, the next one lowest
	n     uint   // how many of them there are
	eop   bool
}

func (r *bitReader) init(data []byte) { *r = bitReader{data: data} }

// fill loads at least 56 bits, or all that are left.
func (r *bitReader) fill() {
	if r.pos+8 <= len(r.data) {
		r.cache |= binary.LittleEndian.Uint64(r.data[r.pos:]) << r.n
		r.pos += int((63 - r.n) >> 3)
		r.n |= 56
		return
	}
	for r.n <= 56 && r.pos < len(r.data) {
		r.cache |= uint64(r.data[r.pos]) << r.n
		r.pos++
		r.n += 8
	}
}

// left is the number of bits not yet read.
func (r *bitReader) left() int64 {
	if r.eop {
		return 0
	}
	return 8*int64(len(r.data)-r.pos) + int64(r.n)
}

func (r *bitReader) drop(n uint) {
	r.cache >>= n
	r.n -= n
}

func (r *bitReader) end() {
	r.eop = true
	r.cache, r.n, r.pos = 0, 0, len(r.data)
}

// read returns the next n bits, n at most 32.
func (r *bitReader) read(n int) uint32 {
	if r.n < uint(n) {
		r.fill()
		if r.n < uint(n) {
			r.end()
			return 0
		}
	}
	if r.eop {
		return 0
	}
	v := uint32(r.cache & (1<<uint(n) - 1))
	r.drop(uint(n))
	return v
}

func (r *bitReader) flag() bool { return r.read(1) != 0 }

// ilog is Vorbis I 9.2.1 for values that are not negative.
func ilog(v int) int { return bits.Len(uint(v)) }
