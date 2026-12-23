package mp3

import (
	"math"
	"math/bits"
)

// A huffTable decodes in two steps: rootBits bits select an entry, which either
// holds a symbol or points to a second table for the longer codes.
//
//	symbol:  length<<16 | symbol
//	pointer: 1<<31 | bits<<24 | offset
type huffTable []uint32

const rootBits = 8

// newHuffTable builds the table of a complete prefix code. codes[i] is
// length<<24 | code and symbol(i) its meaning.
func newHuffTable(codes []uint32, symbol func(int) uint32) huffTable {
	var longest [1 << rootBits]int
	for _, c := range codes {
		if n, code := int(c>>24), c&0xffffff; n > rootBits {
			p := code >> (n - rootBits)
			longest[p] = max(longest[p], n-rootBits)
		}
	}
	t := make(huffTable, 1<<rootBits)
	for p, n := range longest {
		if n > 0 {
			t[p] = 1<<31 | uint32(n)<<24 | uint32(len(t))
			t = append(t, make(huffTable, 1<<n)...)
		}
	}
	for i, c := range codes {
		n, code := int(c>>24), c&0xffffff
		entry := uint32(n)<<16 | symbol(i)
		base, width, rest := 0, rootBits, n
		if n > rootBits {
			p := t[code>>(n-rootBits)]
			base, width, rest = int(p&0xffffff), int(p>>24&0x7f), n-rootBits
			code &= 1<<rest - 1
		}
		first := base + int(code)<<(width-rest)
		for k := range 1 << (width - rest) {
			t[first+k] = entry
		}
	}
	return t
}

// lookup returns the symbol of the code at the top of w and its length.
func (t huffTable) lookup(w uint64) (symbol, length uint32) {
	e := t[w>>(64-rootBits)]
	if e&(1<<31) != 0 {
		n := e >> 24 & 0x7f
		e = t[int(e&0xffffff)+int(w<<rootBits>>((64-n)&63))]
	}
	return e & 0xffff, e >> 16
}

// signed is the value of a Huffman symbol of magnitude m: m^(4/3), negated if
// the top bit of w, the sign bit, is set, and times gain. It passes that bit if
// there is one: a zero has none, and takes nothing but a sign of its own from
// the next field. There are no branches, as signs are as good as random.
func signed(m uint32, w uint64, gain float32) (value float32, rest uint64, used uint32) {
	value = math.Float32frombits(math.Float32bits(pow43[m&(1<<14-1)])^uint32(w>>32)&(1<<31)) * gain
	used = -m >> 31
	return value, w << (used & 1), used
}

// pairs decodes big_values into xr, whose length is even, and requantises them
// with the gain of their scalefactor band. A code, the two linbits fields and
// the sign bits are at most 47 bits and, without linbits, 21, so one read of
// the data serves a pair, or several.
func (t *bigTable) pairs(r *bitReader, xr []float32, gain float32) {
	table, linbits := t.table, t.linbits
	need := 21 + 2*linbits
	// w holds the next bits, the first highest; valid of them are the data's.
	var w uint64
	valid, pos := 0, r.pos
	for ; len(xr) >= 2; xr = xr[2:] {
		if valid < need {
			r.pos = pos
			w, valid = r.window(), 57
		}
		v, n := table.lookup(w)
		w <<= n & 63
		used := int(n)
		x, y := v>>8, v&0xff
		if x == 15 && linbits > 0 {
			x += uint32(w >> ((64 - linbits) & 63))
			w <<= linbits & 63
			used += linbits
		}
		a, w2, na := signed(x, w, gain)
		if y == 15 && linbits > 0 {
			y += uint32(w2 >> ((64 - linbits) & 63))
			w2 <<= linbits & 63
			used += linbits
		}
		b, w3, nb := signed(y, w2, gain)
		xr[0], xr[1] = a, b
		w = w3
		used += int(na + nb)
		pos += used
		valid -= used
	}
	r.pos = pos
}

// four decodes one quadruple of count1, whose values are 0, 1 and -1.
func (t huffTable) four(r *bitReader, xr *[4]float32) {
	w := r.window()
	v, n := t.lookup(w)
	w <<= n & 63
	a, w, na := signed(v>>3&1, w, 1)
	b, w, nb := signed(v>>2&1, w, 1)
	c, w, nc := signed(v>>1&1, w, 1)
	d, _, nd := signed(v&1, w, 1)
	xr[0], xr[1], xr[2], xr[3] = a, b, c, d
	r.pos += int(n + na + nb + nc + nd)
}

// bigTable is one value of table_select: a code table and its linbits.
type bigTable struct {
	table   huffTable // nil for table 0, which holds only zeros and uses no bits
	linbits int
}

var (
	bigTables   [32]bigTable
	countTables [2]huffTable
	unusedTable = [32]bool{4: true, 14: true}
)

func init() {
	pairs := func(codes []uint32) huffTable {
		n := 1 << (bits.Len(uint(len(codes)-1)) / 2) // the side of a square table
		for n*n < len(codes) {
			n++
		}
		for n*n > len(codes) {
			n--
		}
		return newHuffTable(codes, func(i int) uint32 { return uint32(i/n)<<8 | uint32(i%n) })
	}
	for i, c := range map[int][]uint32{
		1: huffCodes1[:], 2: huffCodes2[:], 3: huffCodes3[:], 5: huffCodes5[:], 6: huffCodes6[:],
		7: huffCodes7[:], 8: huffCodes8[:], 9: huffCodes9[:], 10: huffCodes10[:], 11: huffCodes11[:],
		12: huffCodes12[:], 13: huffCodes13[:], 15: huffCodes15[:],
	} {
		bigTables[i].table = pairs(c)
	}
	t16, t24 := pairs(huffCodes16[:]), pairs(huffCodes24[:])
	for i, n := range [8]int{1, 2, 3, 4, 6, 8, 10, 13} {
		bigTables[16+i] = bigTable{t16, n}
	}
	for i, n := range [8]int{4, 5, 6, 7, 8, 9, 11, 13} {
		bigTables[24+i] = bigTable{t24, n}
	}
	for i, c := range [2][]uint32{huffCodesA[:], huffCodesB[:]} {
		countTables[i] = newHuffTable(c, func(i int) uint32 { return uint32(i) })
	}
}
