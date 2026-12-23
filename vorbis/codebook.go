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
	dim     int
	count   int       // declared entries, used or not
	entries []int32   // the entry number of each index
	vectors []float32 // dim values for each index; nil for lookup type 0

	// fast is addressed by the next fastBits bits of the packet, as read. It
	// holds index<<5 | length, or 0 where the codeword is longer.
	fast []uint32
	long []codeword // the longer codewords, in ascending order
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
	// The bits past the end of the packet read as zero here; the length of a
	// match is checked afterwards.
	peek := uint32(r.cache)
	if r.n < 32 {
		peek &= 1<<r.n - 1
	}
	code := bits.Reverse32(peek)
	i, found := slices.BinarySearchFunc(c.long, code, func(w codeword, v uint32) int { return cmp.Compare(w.code, v) })
	if !found {
		i--
	}
	if i >= 0 {
		w := c.long[i]
		if code>>(32-w.length) == w.code>>(32-w.length) && uint(w.length) <= r.n {
			r.drop(uint(w.length))
			return int(w.index)
		}
	}
	r.end()
	return -1
}

// scalar reads one codeword and returns its entry number, or -1.
func (c *codebook) scalar(r *bitReader) int {
	i := c.decode(r)
	if i < 0 {
		return -1
	}
	return int(c.entries[i])
}

// vector reads one codeword and returns its values, or nil at the end of the
// packet. The book must have a lookup table.
func (c *codebook) vector(r *bitReader) []float32 {
	i := c.decode(r)
	if i < 0 {
		return nil
	}
	return c.vectors[i*c.dim : (i+1)*c.dim]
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

	// used and lengths list the entries that have a codeword.
	p.used, p.lengths = p.used[:0], p.lengths[:0]
	if !ordered {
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
	} else {
		// Ordered lengths take a few bits for any number of entries, so the
		// total is held to what the header could plausibly need.
		if p.ordered += entries; p.ordered > 1<<18+8*p.size {
			return p.limit("codebooks with %d entries in a setup header of %d bytes", p.ordered, p.size)
		}
		if err := p.grow(entries * 5); err != nil {
			return err
		}
		length := int(r.read(5)) + 1
		for i := 0; i < entries; length++ {
			n := int(r.read(ilog(entries - i)))
			if r.eop || length > 32 || n > entries-i {
				return p.bad("bad ordered codeword lengths")
			}
			for range n {
				p.used = append(p.used, int32(i))
				p.lengths = append(p.lengths, uint8(length))
				i++
			}
		}
	}
	if err := p.huffman(c); err != nil {
		return err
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
		size := int64(len(c.entries)) * int64(c.dim)
		if size > int64(p.o.Limits.MaxDecoderBytes)/4 {
			return p.limit("codebook vectors of %d values", size)
		}
		if err := p.grow(int(size) * 4); err != nil {
			return err
		}
		if size > 0 && values == 0 {
			return p.bad("empty codebook lookup table")
		}
		c.vectors = make([]float32, size)
		for i, entry := range c.entries {
			v := c.vectors[i*c.dim : (i+1)*c.dim]
			last, divisor := 0.0, 1
			offset := int(entry) * c.dim
			for j := range v {
				var m uint16
				if lookup == 1 {
					m = p.values[int(entry)/divisor%int(values)]
					// Beyond the entry number every digit is zero, so the
					// divisor need not grow (and cannot overflow).
					if divisor <= int(entry) {
						divisor *= int(values)
					}
				} else {
					m = p.values[offset+j]
				}
				x := float64(m)*delta + minimum + last
				if sequence {
					last = x
				}
				v[j] = float32(max(-math.MaxFloat32, min(x, math.MaxFloat32)))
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

// huffman assigns the codewords: each used entry in turn takes the lowest free
// one of its length (Vorbis I 3.2.1).
func (p *setupParser) huffman(c *codebook) error {
	n := len(p.used)
	longest, short := 0, 0
	for _, l := range p.lengths {
		longest = max(longest, int(l))
		if l > fastBits {
			short++
		}
	}
	fast := 0
	if n > 0 {
		fast = 1 << min(longest, fastBits)
	}
	if err := p.grow(4*n + 4*fast + 12*short); err != nil {
		return err
	}
	c.entries = slices.Clone(p.used)
	c.fast = make([]uint32, fast)
	c.long = make([]codeword, 0, short)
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
		if length > fastBits {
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
