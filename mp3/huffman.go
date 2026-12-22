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

func (t huffTable) decode(r *bitReader) uint32 {
	w := r.peek(24)
	e := t[w>>(24-rootBits)]
	if e&(1<<31) != 0 {
		n := int(e >> 24 & 0x7f)
		e = t[int(e&0xffffff)+int(w>>(24-rootBits-n))&(1<<n-1)]
	}
	r.pos += int(e >> 16)
	return e & 0xffff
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
