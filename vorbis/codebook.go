package vorbis

import (
	"cmp"
	"math"
	"math/bits"
	"slices"
)

const (
	codebookSync = 0x564342
	fastBits     = 10
)

// codebook is a Huffman code with an optional vector for each entry (Vorbis I
// 3). Only the used entries are kept; "index" below counts those.
type codebook struct {
	dim   int
	count int // declared entries, used or not
	// entries is the entry number of each index, or nil where the two are
	// the same, as in a book with ordered lengths.
	entries []int32
	// The vector of an entry comes from vectors, dim values for each index, or
	// where those would be large for the header's size is worked out from
	// lattice. Both are nil for lookup type 0.
	vectors []float32
	lattice *lattice

	// fast is addressed by the next fastBits bits of the packet, as read. It
	// holds index<<5 | length, or 0 where the codeword is longer.
	fast []uint32
	long []codeword // the longer codewords, in ascending order
	// runs stands for long, and for all of fast, in a book with ordered
	// lengths, whose codewords of one length are consecutive.
	runs []codeRun
}

// codeRun is count codewords of one length, counting up from code, for the
// indexes from index.
type codeRun struct {
	code         uint32 // the first, its first bit highest
	index, count int32
	length       uint8
}

// lattice is a lookup table of type 1 (Vorbis I 3.2.1), from which the values
// of an entry are the digits of its number in base len(mults).
type lattice struct {
	mults          []uint16
	minimum, delta float64
	sequence       bool
}

// fill writes the first len(out) values of the vector of entry.
func (l *lattice) fill(out []float32, entry int) {
	last, divisor := 0.0, 1
	n := len(l.mults)
	for j := range out {
		x := float64(l.mults[entry/divisor%n])*l.delta + l.minimum + last
		// Beyond the entry number every digit is zero, so the divisor
		// need not grow (and cannot overflow).
		if divisor <= entry {
			divisor *= n
		}
		if l.sequence {
			last = x
		}
		out[j] = clampFloat(x)
	}
}

// value is the value at j of the vector of entry, at a cost that does not grow
// with j.
func (l *lattice) value(entry, j int) float32 {
	n := len(l.mults)
	last, divisor := 0.0, 1
	i := 0
	for ; n > 1 && i <= j && divisor <= entry; i++ {
		if l.sequence {
			last += float64(l.mults[entry/divisor%n])*l.delta + l.minimum
		}
		divisor *= n
	}
	if i > j {
		// The loop passed j.
		if !l.sequence {
			for range j {
				entry /= n
			}
			last = float64(l.mults[entry%n])*l.delta + l.minimum
		}
		return clampFloat(last)
	}
	// Every digit from here on is zero.
	step := float64(l.mults[0])*l.delta + l.minimum
	if l.sequence {
		return clampFloat(last + float64(j-i+1)*step)
	}
	return clampFloat(step)
}

func clampFloat(x float64) float32 {
	return float32(max(-math.MaxFloat32, min(x, math.MaxFloat32)))
}

// codeword is a codeword with its first bit highest.
type codeword struct {
	code   uint32
	index  int32
	length uint8
}

// decode reads one codeword and returns its index, or -1 at the end of the
// packet and for bits that are no codeword.
func (c *codebook) decode(r *bitReader) int {
	if r.n < 32 {
		r.fill()
	}
	if len(c.fast) > 0 {
		if e := c.fast[r.cache&uint64(len(c.fast)-1)]; e != 0 {
			if n := uint(e & 31); n <= r.n {
				r.drop(n)
				return int(e >> 5)
			}
			r.end()
			return -1
		}
	}
	if len(c.runs) > 0 {
		return c.decodeRuns(r)
	}
	// The bits past the end of the packet read as zero here; the length of a
	// match is checked afterwards.
	peek := uint32(r.cache)
	if r.n < 32 {
		peek &= 1<<r.n - 1
	}
	code := bits.Reverse32(peek)
	// The codeword is the last that is not above the bits ahead.
	lo, hi := 0, len(c.long)
	for lo < hi {
		if mid := int(uint(lo+hi) >> 1); c.long[mid].code <= code {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo > 0 {
		w := c.long[lo-1]
		if code>>(32-w.length) == w.code>>(32-w.length) && uint(w.length) <= r.n {
			r.drop(uint(w.length))
			return int(w.index)
		}
	}
	r.end()
	return -1
}

// decodeRuns is decode for a book of runs: the codeword is in the last run that
// starts at or below the bits ahead.
func (c *codebook) decodeRuns(r *bitReader) int {
	peek := uint32(r.cache)
	if r.n < 32 {
		peek &= 1<<r.n - 1
	}
	code := bits.Reverse32(peek)
	for i := len(c.runs) - 1; i >= 0; i-- {
		run := &c.runs[i]
		if code < run.code {
			continue
		}
		at := (code - run.code) >> (32 - run.length)
		if at < uint32(run.count) && uint(run.length) <= r.n {
			r.drop(uint(run.length))
			return int(run.index) + int(at)
		}
		break
	}
	r.end()
	return -1
}

// entry is the entry number of an index.
func (c *codebook) entry(i int) int {
	if c.entries == nil {
		return i
	}
	return int(c.entries[i])
}

// scalar reads one codeword and returns its entry number, or -1.
func (c *codebook) scalar(r *bitReader) int {
	i := c.decode(r)
	if i < 0 {
		return -1
	}
	return c.entry(i)
}

// vector reads one codeword and returns the first n of its values, all dim of
// them if n is more, or nil at the end of the packet. The book must have a
// lookup table, and scratch room for the values.
func (c *codebook) vector(r *bitReader, n int, scratch []float32) []float32 {
	i := c.decode(r)
	if i < 0 {
		return nil
	}
	return c.values(i, n, scratch)
}

// values is the first n values of the vector at index i.
func (c *codebook) values(i, n int, scratch []float32) []float32 {
	n = min(n, c.dim)
	if c.lattice == nil {
		return c.vectors[i*c.dim : i*c.dim+n]
	}
	c.lattice.fill(scratch[:n], c.entry(i))
	return scratch[:n]
}

// lastValue is the last value of the vector at index i.
func (c *codebook) lastValue(i int) float32 {
	if c.lattice == nil {
		return c.vectors[(i+1)*c.dim-1]
	}
	return c.lattice.value(c.entry(i), c.dim-1)
}

// float32Unpack is Vorbis I 9.2.2.
func float32Unpack(x uint32) float64 {
	v := float64(x & 0x1fffff)
	if x&0x80000000 != 0 {
		v = -v
	}
	return math.Ldexp(v, int(x>>21&0x3ff)-788)
}

// lookup1Values is Vorbis I 9.2.3: the largest r with r^dim <= entries.
func lookup1Values(entries, dim int) int {
	if entries < 1 || dim < 1 {
		return 0
	}
	fits := func(r int) bool {
		p := 1
		for range min(dim, 64) {
			if r > 0 && p > entries/r {
				return false
			}
			p *= r
		}
		return dim <= 64 || r <= 1
	}
	r := max(1, int(math.Pow(float64(entries), 1/float64(dim))))
	for r > 1 && !fits(r) {
		r--
	}
	for fits(r + 1) {
		r++
	}
	return r
}

// codebook reads one codebook (Vorbis I 3.2.1).
func (p *setupParser) codebook(c *codebook) error {
	r := &p.r
	if r.read(24) != codebookSync {
		return p.bad("no codebook sync pattern")
	}
	c.dim = int(r.read(16))
	entries := int(r.read(24))
	ordered := r.flag()
	c.count = entries

	if ordered {
		// Ordered lengths take a few bits for any number of entries, so the
		// total is held to what the header could plausibly need.
		if p.orderedEntries += entries; p.orderedEntries > 1<<18+8*p.size {
			return p.limit("codebooks with %d entries in a setup header of %d bytes", p.orderedEntries, p.size)
		}
		if err := p.ordered(c, entries); err != nil {
			return err
		}
	} else {
		// used and lengths list the entries that have a codeword.
		p.used, p.lengths = p.used[:0], p.lengths[:0]
		sparse := r.flag()
		need := int64(entries)
		if !sparse {
			need *= 5
		}
		if need > r.left() {
			return p.bad("codebook is cut short")
		}
		for i := range entries {
			if sparse && !r.flag() {
				continue
			}
			p.used = append(p.used, int32(i))
			p.lengths = append(p.lengths, uint8(r.read(5)+1))
		}
		if r.eop {
			return p.bad("codebook is cut short")
		}
		if err := p.huffman(c); err != nil {
			return err
		}
	}

	switch lookup := r.read(4); lookup {
	case 0:
	case 1, 2:
		minimum := float32Unpack(r.read(32))
		delta := float32Unpack(r.read(32))
		valueBits := int(r.read(4)) + 1
		sequence := r.flag()
		values := int64(entries) * int64(c.dim)
		if lookup == 1 {
			values = int64(lookup1Values(entries, c.dim))
		}
		if r.eop || values*int64(valueBits) > r.left() {
			return p.bad("codebook lookup table is cut short")
		}
		if err := p.grow(int(values) * 2); err != nil {
			return err
		}
		p.values = p.values[:0]
		for range values {
			p.values = append(p.values, uint16(r.read(valueBits)))
		}
		used := c.count
		if !ordered {
			used = len(c.entries)
		}
		size := int64(used) * int64(c.dim)
		if size > 0 && values == 0 {
			return p.bad("empty codebook lookup table")
		}
		if lookup == 1 && size > int64(p.spare) {
			c.lattice = &lattice{slices.Clone(p.values), minimum, delta, sequence}
			break
		}
		// A table of type 2 is in the header value by value, so its vectors
		// are in proportion to it and take nothing from the spare.
		if size > int64(p.o.Limits.MaxDecoderBytes)/4 {
			return p.limit("codebook vectors of %d values", size)
		}
		if err := p.grow(int(size) * 4); err != nil {
			return err
		}
		c.vectors = make([]float32, size)
		if lookup == 1 {
			p.spare -= int(size)
			l := lattice{p.values, minimum, delta, sequence}
			for i := range used {
				l.fill(c.vectors[i*c.dim:(i+1)*c.dim], c.entry(i))
			}
			break
		}
		for i := range used {
			v := c.vectors[i*c.dim : (i+1)*c.dim]
			last := 0.0
			offset := c.entry(i) * c.dim
			for j := range v {
				x := float64(p.values[offset+j])*delta + minimum + last
				if sequence {
					last = x
				}
				v[j] = clampFloat(x)
			}
		}
	default:
		return p.bad("reserved codebook lookup type %d", lookup)
	}
	if r.eop {
		return p.bad("codebook is cut short")
	}
	return nil
}

// ordered reads the lengths of a book that lists them in rising order, as the
// number of entries of each, and assigns its codewords: each entry in turn
// takes the lowest free one of its length, so those of a length are
// consecutive. Nothing is kept for each entry, because a few bytes can name
// millions of them.
func (p *setupParser) ordered(c *codebook, entries int) error {
	r := &p.r
	length := int(r.read(5)) + 1
	var runs [32]codeRun
	n := 0
	next := uint64(0) // the next free codeword of this length
	for i := 0; i < entries; length++ {
		count := int(r.read(ilog(entries - i)))
		if r.eop || length > 32 || count > entries-i {
			return p.bad("bad ordered codeword lengths")
		}
		if next+uint64(count) > 1<<length {
			return p.bad("overspecified codebook")
		}
		if count > 0 {
			runs[n] = codeRun{uint32(next << (32 - length)), int32(i), int32(count), uint8(length)}
			n++
		}
		i += count
		next += uint64(count)
		if i < entries {
			next <<= 1
		}
	}
	if entries == 0 {
		return nil
	}
	// A single used entry has a codeword of one bit, and either value of the
	// bit selects it (Vorbis I 3.2.1, erratum 20150226).
	if entries == 1 {
		if runs[0].length != 1 {
			return p.bad("a codebook with one entry of length %d", runs[0].length)
		}
		c.fast = []uint32{1, 1}
		return p.grow(8)
	}
	if next != 1<<runs[n-1].length {
		return p.bad("underspecified codebook")
	}
	fast := p.fastSize(int(runs[n-1].length), entries)
	if err := p.grow(16*n + 4*fast); err != nil {
		return err
	}
	c.runs = slices.Clone(runs[:n])
	c.fast = make([]uint32, fast)
	for _, run := range c.runs {
		for k := range int(run.count) {
			if 1<<run.length > fast {
				break
			}
			code := run.code + uint32(k)<<(32-run.length)
			for at := int(bits.Reverse32(code)); at < fast; at += 1 << run.length {
				c.fast[at] = uint32(int(run.index)+k)<<5 | uint32(run.length)
			}
		}
	}
	return nil
}

// fastSize is the size of the table that decodes short codewords in one step,
// or 0 for none: no larger than the codewords fill, and within the spare.
func (p *setupParser) fastSize(longest, used int) int {
	b := min(longest, fastBits, ilog(used)+1)
	for b > 0 && 1<<b > p.spare {
		b--
	}
	if b == 0 {
		return 0
	}
	p.spare -= 1 << b
	return 1 << b
}

// huffman assigns the codewords: each used entry in turn takes the lowest free
// one of its length (Vorbis I 3.2.1).
func (p *setupParser) huffman(c *codebook) error {
	n := len(p.used)
	longest := 0
	for _, l := range p.lengths {
		longest = max(longest, int(l))
	}
	fast := 0
	switch {
	case n == 1:
		fast = 2
	case n > 1:
		fast = p.fastSize(longest, n)
	}
	tableBits, long := max(0, ilog(fast)-1), 0
	for _, l := range p.lengths {
		if int(l) > tableBits {
			long++
		}
	}
	if err := p.grow(4*n + 4*fast + 12*long); err != nil {
		return err
	}
	c.entries = append(make([]int32, 0, n), p.used...)
	c.fast = make([]uint32, fast)
	c.long = make([]codeword, 0, long)
	if n == 0 {
		return nil
	}
	// A single used entry has a codeword of one bit, and either value of the
	// bit selects it (Vorbis I 3.2.1, erratum 20150226).
	if n == 1 {
		if p.lengths[0] != 1 {
			return p.bad("a codebook with one entry of length %d", p.lengths[0])
		}
		c.fast[0], c.fast[1] = 1, 1
		return nil
	}
	// free[l] is the free node at depth l, as a left-aligned codeword, if
	// has[l]. There is never more than one per depth.
	var free [33]uint32
	var has [33]bool
	for i, l := range p.lengths {
		length := int(l)
		var code uint32
		if i == 0 {
			for d := 1; d <= length; d++ {
				free[d], has[d] = 1<<(32-d), true
			}
		} else {
			d := length
			for d > 0 && !has[d] {
				d--
			}
			if d == 0 {
				return p.bad("overspecified codebook")
			}
			code, has[d] = free[d], false
			for e := d + 1; e <= length; e++ {
				free[e], has[e] = code+1<<(32-e), true
			}
		}
		if length > tableBits {
			c.long = append(c.long, codeword{code: code, index: int32(i), length: l})
			continue
		}
		for k := int(bits.Reverse32(code)); k < fast; k += 1 << length {
			c.fast[k] = uint32(i)<<5 | uint32(length)
		}
	}
	if slices.Contains(has[:], true) {
		return p.bad("underspecified codebook")
	}
	slices.SortFunc(c.long, func(a, b codeword) int { return cmp.Compare(a.code, b.code) })
	return nil
}
