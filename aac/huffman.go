package aac

// The codebooks, as lookup tables: a root of rootBits bits whose longer codes
// continue in subtables. An entry is symbol<<8 | length, or for a subtable
// linkEntry | offset<<8 | bits.

const (
	rootBits  = 9
	linkEntry = 1 << 31
)

// The codebook numbers of section data (TS 26.410 and ISO/IEC 14496-3 use the
// same values).
const (
	zeroBook       = 0
	escapeBook     = 11
	reservedBook   = 12
	noiseBook      = 13
	intensityBook2 = 14 // out of phase
	intensityBook  = 15 // in phase
)

// bookShapes gives how a spectrum symbol unpacks: the number of values, the
// bits of each, and the offset subtracted. Books with no offset are followed by
// sign bits.
var bookShapes = [12]struct{ dim, bits, offset int }{
	1:  {4, 2, 1},
	2:  {4, 2, 1},
	3:  {4, 2, 0},
	4:  {4, 2, 0},
	5:  {2, 4, 4},
	6:  {2, 4, 4},
	7:  {2, 4, 0},
	8:  {2, 4, 0},
	9:  {2, 4, 0},
	10: {2, 4, 0},
	11: {2, 5, 0},
}

var huffman = func() (tables [12][]uint32) {
	for i := range codebooks {
		tables[i] = buildHuffman(codebooks[i].symbols, codebooks[i].lengths)
	}
	return tables
}()

// buildHuffman builds the table of a complete prefix code from its symbols and
// code lengths in codeword order.
func buildHuffman(symbols []uint16, lengths string) []uint32 {
	// The longest code under each root prefix sizes its subtable.
	var deepest [1 << rootBits]int
	code := uint64(0) // left-aligned in 32 bits
	for i := range symbols {
		n := int(lengths[i])
		if n > rootBits {
			p := code >> (32 - rootBits)
			deepest[p] = max(deepest[p], n-rootBits)
		}
		code += 1 << (32 - n)
	}
	t := make([]uint32, 1<<rootBits)
	for p, n := range deepest {
		if n > 0 {
			t[p] = linkEntry | uint32(len(t))<<8 | uint32(n)
			t = append(t, make([]uint32, 1<<n)...)
		}
	}
	code = 0
	for i, s := range symbols {
		n := int(lengths[i])
		entry := uint32(s)<<8 | uint32(n)
		p := code >> (32 - rootBits)
		var from, count int
		if n <= rootBits {
			from, count = int(p), 1<<(rootBits-n)
		} else {
			sub := int(t[p] & 0xff)
			from = int(t[p]&^linkEntry>>8) + int(uint32(code)<<rootBits>>(32-sub))
			count = 1 << (sub - (n - rootBits))
		}
		for k := from; k < from+count; k++ {
			t[k] = entry
		}
		code += 1 << (32 - n)
	}
	return t
}

// decodeSymbol reads one codeword.
func decodeSymbol(r *bitReader, t []uint32) int {
	v := r.peek(32)
	e := t[v>>(32-rootBits)]
	if e&linkEntry != 0 {
		e = t[int(e&^linkEntry>>8)+int(v<<rootBits>>(32-e&0xff))]
	}
	r.skip(int(e & 0xff))
	return int(e >> 8)
}

// scalefactorDelta reads one differentially coded scalefactor.
func scalefactorDelta(r *bitReader) int { return decodeSymbol(r, huffman[0]) - 60 }
