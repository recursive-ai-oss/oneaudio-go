package mp3

import "math/bits"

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

// signed gives the magnitude m the sign that the top bit of w holds, and passes
// that bit if there is one: a zero has none. It has no branches, as signs are
// as good as random.
func signed(m int32, w uint64) (value int32, rest uint64, used int) {
	negative := int32(int64(w) >> 63)
	used = int(uint32(-m) >> 31)
	return (m ^ negative) - negative, w << (used & 1), used
}

// pairs decodes big_values into is, whose length is even. A code, the two
// linbits fields and the sign bits are at most 47 bits and, without linbits, 21,
// so one read of the data serves a pair, or several.
func (t *bigTable) pairs(r *bitReader, is []int32) {
	table, linbits := t.table, t.linbits
	need := 21 + 2*linbits
	// w holds the next bits, the first highest; valid of them are the data's.
	var w uint64
	valid, pos := 0, r.pos
	for ; len(is) >= 2; is = is[2:] {
		if valid < need {
			r.pos = pos
			w, valid = r.window(), 57
		}
		v, n := table.lookup(w)
		w <<= n & 63
		used := int(n)
		x, y := int32(v>>8), int32(v&0xff)
		if x == 15 && linbits > 0 {
			x += int32(w >> ((64 - linbits) & 63))
			w <<= linbits & 63
			used += linbits
		}
		x, w2, nx := signed(x, w)
		if y == 15 && linbits > 0 {
			y += int32(w2 >> ((64 - linbits) & 63))
			w2 <<= linbits & 63
			used += linbits
		}
		y, w3, ny := signed(y, w2)
		is[0], is[1] = x, y
		w = w3
		used += nx + ny
		pos += used
		valid -= used
	}
	r.pos = pos
}

// four decodes one quadruple of count1.
func (t huffTable) four(r *bitReader, is *[4]int32) {
	w := r.window()
	v, n := t.lookup(w)
	w <<= n & 63
	a, w, na := signed(int32(v>>3&1), w)
	b, w, nb := signed(int32(v>>2&1), w)
	c, w, nc := signed(int32(v>>1&1), w)
	d, _, nd := signed(int32(v&1), w)
	is[0], is[1], is[2], is[3] = a, b, c, d
	r.pos += int(n) + na + nb + nc + nd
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
