package aac

import "math/bits"

// The codewords of spectral_data (ISO/IEC 14496-3, 4.6.3). A symbol holds the
// values of its codeword, the first in the lowest bits: four of two bits in
// books 1 to 4, two of four bits in books 5 to 10 and two of five in the escape
// book. Books 1, 2, 5 and 6 store signed values with an offset; the others
// store magnitudes, and a sign bit follows the codeword for every one that is
// not zero.
//
// Every codeword and its sign bits fit in one window of the bit reader, so each
// is one read of the data. A function here fills one band of one window, whose
// width is a multiple of the number of values.

// lookup returns the symbol of the codeword at the top of v and its length.
func lookup(t []uint32, v uint64) (symbol, length uint32) {
	e := t[v>>(64-rootBits)]
	if e&linkEntry != 0 {
		e = t[int(e&^linkEntry>>8)+int(v<<rootBits>>((64-e)&63))]
	}
	return e >> 8, e & 0xff
}

func signedQuads(r *bitReader, t []uint32, q []int32) {
	for ; len(q) >= 4; q = q[4:] {
		s, n := lookup(t, r.window())
		r.pos += int(n)
		v := (*[4]int32)(q)
		v[0] = int32(s&3) - 1
		v[1] = int32(s>>2&3) - 1
		v[2] = int32(s>>4&3) - 1
		v[3] = int32(s>>6&3) - 1
	}
}

func signedPairs(r *bitReader, t []uint32, q []int32) {
	for ; len(q) >= 2; q = q[2:] {
		s, n := lookup(t, r.window())
		r.pos += int(n)
		v := (*[2]int32)(q)
		v[0] = int32(s&15) - 4
		v[1] = int32(s>>4&15) - 4
	}
}

// signed gives the magnitude m the sign that the top bit of v holds, and passes
// that bit if there is one: a zero has none. It has no branches, as signs are
// as good as random.
func signed(m int32, v uint64) (value int32, rest uint64, used int) {
	negative := int32(int64(v) >> 63)
	used = int(uint32(-m) >> 31)
	return (m ^ negative) - negative, v << (used & 1), used
}

func unsignedQuads(r *bitReader, t []uint32, q []int32) {
	for ; len(q) >= 4; q = q[4:] {
		w := r.window()
		s, n := lookup(t, w)
		w <<= n & 63
		v := (*[4]int32)(q)
		x0, w, n0 := signed(int32(s&3), w)
		x1, w, n1 := signed(int32(s>>2&3), w)
		x2, w, n2 := signed(int32(s>>4&3), w)
		x3, _, n3 := signed(int32(s>>6&3), w)
		v[0], v[1], v[2], v[3] = x0, x1, x2, x3
		r.pos += int(n) + n0 + n1 + n2 + n3
	}
}

func unsignedPairs(r *bitReader, t []uint32, q []int32) {
	for ; len(q) >= 2; q = q[2:] {
		w := r.window()
		s, n := lookup(t, w)
		w <<= n & 63
		v := (*[2]int32)(q)
		x0, w, n0 := signed(int32(s&15), w)
		x1, _, n1 := signed(int32(s>>4&15), w)
		v[0], v[1] = x0, x1
		r.pos += int(n) + n0 + n1
	}
}

// escapePairs reads the escape book, where a magnitude of 16 stands for a
// longer one that follows the signs. It reports whether the escapes are valid.
func escapePairs(r *bitReader, t []uint32, q []int32) bool {
	for ; len(q) >= 2; q = q[2:] {
		w := r.window()
		s, n := lookup(t, w)
		w <<= n & 63
		v := (*[2]int32)(q)
		m0, m1 := int32(s&31), int32(s>>5&31)
		x0, w, n0 := signed(m0, w)
		x1, _, n1 := signed(m1, w)
		r.pos += int(n) + n0 + n1
		if m0 == 16 && !escape(r, &x0) || m1 == 16 && !escape(r, &x1) {
			return false
		}
		v[0], v[1] = x0, x1
	}
	return true
}

// escape replaces x, 16 or -16, with the value of the escape sequence that
// comes next: up to eight ones, a zero, and four bits more than there were
// ones.
func escape(r *bitReader, x *int32) bool {
	w := r.window()
	ones := bits.LeadingZeros64(^w)
	if ones > 8 {
		return false
	}
	n := ones + 4
	r.pos += ones + 1 + n
	e := int32(1<<n | w<<(ones+1)>>(64-n))
	if *x < 0 {
		e = -e
	}
	*x = e
	return true
}
