package vorbis

import (
	"cmp"
	"math"
	"math/bits"
	"slices"
)

// floor is the configuration of a spectral envelope curve: exactly one of the
// two types is set.
type floor struct {
	zero *floor0
	one  *floor1
}

// curve is what a packet says about the floor of one channel.
type curve struct {
	used bool
	// Floor 1: the amplitude at each point, and which points are drawn.
	y    [maxPoints]int16
	draw [maxPoints]bool
	// Floor 0: the amplitude and the cosines of the line spectral pairs.
	amplitude float64
	cosines   [256]float64
}

// floor0 is line spectral pairs on a Bark scale (Vorbis I 6).
type floor0 struct {
	order, mapSize, bits, offset int

	books []uint8
	rate  int
	scale float64 // from the Bark scale to bins
	// maps holds, for each block size, the Bark bin of each line of the
	// spectrum, made when a block of that size first uses the floor.
	maps [2][]int32
}

// bins is the map for a spectrum of n lines of block size b.
func (f *floor0) bins(b, n int) []int32 {
	if f.maps[b] == nil {
		m := make([]int32, n)
		for i := range m {
			bin := int(math.Floor(bark(float64(f.rate)*float64(i)/float64(2*n)) * f.scale))
			m[i] = int32(min(bin, f.mapSize-1))
		}
		f.maps[b] = m
	}
	return f.maps[b]
}

const maxPoints = 65

// floor1 is straight lines on a decibel scale (Vorbis I 7).
type floor1 struct {
	partitions []uint8 // the class of each
	classes    []floorClass
	multiplier int

	x         []int // where the points lie, in list order
	order     []uint8
	low, high []uint8 // the neighbours of each point among those before it
}

type floorClass struct {
	dim, subclasses int
	master          int
	books           [8]int // -1 for none
}

var floorRanges = [4]int{256, 128, 86, 64}

func (p *setupParser) floor(f *floor) error {
	switch t := p.r.read(16); t {
	case 0:
		return p.floor0(f)
	case 1:
		return p.floor1(f)
	default:
		return p.bad("unknown floor type %d", t)
	}
}

// vectorBook reports whether a book can be read as vectors.
func (p *setupParser) vectorBook(i int) bool {
	if i >= len(p.s.books) || p.s.books[i].dim == 0 {
		return false
	}
	b := &p.s.books[i]
	return b.vectors != nil || b.lattice != nil
}

func bark(x float64) float64 {
	return 13.1*math.Atan(0.00074*x) + 2.24*math.Atan(0.0000000185*x*x) + 0.0001*x
}

func (p *setupParser) floor0(out *floor) error {
	r := &p.r
	f := &floor0{order: int(r.read(8))}
	rate := int(r.read(16))
	f.mapSize = int(r.read(16))
	f.bits = int(r.read(6))
	f.offset = int(r.read(8))
	f.books = make([]uint8, r.read(4)+1)
	for i := range f.books {
		f.books[i] = uint8(r.read(8))
		if !p.vectorBook(int(f.books[i])) {
			return p.bad("floor 0 needs a codebook with vectors")
		}
	}
	if r.eop || f.order == 0 || rate == 0 || f.mapSize == 0 {
		return p.bad("bad floor 0")
	}
	f.rate, f.scale = rate, float64(f.mapSize)/bark(0.5*float64(rate))
	for _, size := range [2]int{p.s.info.ShortBlock, p.s.info.LongBlock} {
		if err := p.grow(4 * size / 2); err != nil {
			return err
		}
	}
	out.zero = f
	return nil
}

func (p *setupParser) floor1(out *floor) error {
	r := &p.r
	f := &floor1{partitions: make([]uint8, r.read(5))}
	classes := 0
	for i := range f.partitions {
		f.partitions[i] = uint8(r.read(4))
		classes = max(classes, int(f.partitions[i])+1)
	}
	f.classes = make([]floorClass, classes)
	for i := range f.classes {
		c := &f.classes[i]
		c.dim = int(r.read(3)) + 1
		c.subclasses = int(r.read(2))
		if c.subclasses > 0 {
			c.master = int(r.read(8))
			if c.master >= len(p.s.books) {
				return p.bad("floor 1 names a codebook that does not exist")
			}
		}
		for j := range 1 << c.subclasses {
			c.books[j] = int(r.read(8)) - 1
			if c.books[j] >= len(p.s.books) {
				return p.bad("floor 1 names a codebook that does not exist")
			}
		}
	}
	f.multiplier = int(r.read(2)) + 1
	rangeBits := int(r.read(4))
	f.x = append(f.x, 0, 1<<rangeBits)
	for _, class := range f.partitions {
		for range f.classes[class].dim {
			if len(f.x) == maxPoints {
				return p.bad("floor 1 has more than %d points", maxPoints)
			}
			f.x = append(f.x, int(r.read(rangeBits)))
		}
	}
	if r.eop {
		return p.bad("setup header is cut short")
	}
	if err := p.grow(16 * maxPoints); err != nil {
		return err
	}
	for i := range f.x {
		f.order = append(f.order, uint8(i))
	}
	slices.SortFunc(f.order, func(a, b uint8) int { return cmp.Compare(f.x[a], f.x[b]) })
	for i := 1; i < len(f.order); i++ {
		if f.x[f.order[i]] == f.x[f.order[i-1]] {
			return p.bad("floor 1 has two points at one place")
		}
	}
	f.low, f.high = make([]uint8, len(f.x)), make([]uint8, len(f.x))
	for i := 2; i < len(f.x); i++ {
		low, high := 0, 1 // the ends of the range
		for j := 2; j < i; j++ {
			if f.x[j] < f.x[i] && f.x[j] > f.x[low] {
				low = j
			}
			if f.x[j] > f.x[i] && f.x[j] < f.x[high] {
				high = j
			}
		}
		f.low[i], f.high[i] = uint8(low), uint8(high)
	}
	out.one = f
	return nil
}

// decode reads the floor of one channel from an audio packet. A packet that
// ends inside it leaves the channel unused (6.2.2, 7.2.3).
func (f *floor) decode(r *bitReader, books []codebook, c *curve, scratch []float32) {
	if f.zero != nil {
		c.used = f.zero.decode(r, books, c, scratch)
	} else {
		c.used = f.one.decode(r, books, c)
	}
}

func (f *floor0) decode(r *bitReader, books []codebook, c *curve, scratch []float32) bool {
	amplitude := uint64(r.read(min(f.bits, 32)))
	if f.bits > 32 {
		amplitude |= uint64(r.read(f.bits-32)) << 32
	}
	if amplitude == 0 || r.eop {
		return false
	}
	n := int(r.read(ilog(len(f.books))))
	if r.eop || n >= len(f.books) {
		return false
	}
	book := &books[f.books[n]]
	last := 0.0
	for i := 0; i < f.order; {
		at := book.decode(r)
		if at < 0 {
			return false
		}
		// Values past the order are not used.
		for _, x := range book.values(at, f.order-i, scratch) {
			c.cosines[i] = math.Cos(float64(x) + last)
			i++
		}
		last += float64(book.lastValue(at))
	}
	c.amplitude = float64(amplitude) * float64(f.offset) / float64(uint64(1)<<f.bits-1)
	return true
}

// apply multiplies the spectrum by the curve (6.2.3). b says which block size.
func (f *floor0) apply(c *curve, b int, spectrum []float32) {
	bins := f.bins(b, len(spectrum))
	cosines := c.cosines[:f.order]
	for i := 0; i < len(bins); {
		bin := bins[i]
		w := math.Cos(math.Pi * float64(bin) / float64(f.mapSize))
		p, q := 1.0, 1.0
		for j := 0; j+1 < len(cosines); j += 2 {
			q *= 4 * (cosines[j] - w) * (cosines[j] - w)
			p *= 4 * (cosines[j+1] - w) * (cosines[j+1] - w)
		}
		if f.order&1 != 0 {
			q *= 0.25 * 4 * (cosines[f.order-1] - w) * (cosines[f.order-1] - w)
			p *= 1 - w*w
		} else {
			p *= (1 - w) / 2
			q *= (1 + w) / 2
		}
		v := math.Exp(0.11512925 * (c.amplitude/math.Sqrt(p+q) - float64(f.offset)))
		// A pole gives an infinity; keep the product with the residue finite.
		if !(v < 1e30) {
			v = 1e30
		}
		for ; i < len(bins) && bins[i] == bin; i++ {
			spectrum[i] *= float32(v)
		}
	}
}

func (f *floor1) decode(r *bitReader, books []codebook, c *curve) bool {
	if !r.flag() {
		return false
	}
	limit := floorRanges[f.multiplier-1]
	var y [maxPoints]int
	y[0] = int(r.read(ilog(limit - 1)))
	y[1] = int(r.read(ilog(limit - 1)))
	offset := 2
	for _, class := range f.partitions {
		cl := &f.classes[class]
		choice := 0
		if cl.subclasses > 0 {
			if choice = books[cl.master].scalar(r); choice < 0 {
				return false
			}
		}
		for j := range cl.dim {
			if book := cl.books[choice&(1<<cl.subclasses-1)]; book >= 0 {
				v := books[book].scalar(r)
				if v < 0 {
					return false
				}
				y[offset+j] = v
			}
			choice >>= cl.subclasses
		}
		offset += cl.dim
	}
	if r.eop {
		return false
	}

	// Step 1: each value is the difference from the line between its
	// neighbours (7.2.4).
	clamp := func(v int) int16 { return int16(max(0, min(v, limit-1))) }
	c.y[0], c.y[1] = clamp(y[0]), clamp(y[1])
	c.draw[0], c.draw[1] = true, true
	for i := 2; i < len(f.x); i++ {
		low, high := int(f.low[i]), int(f.high[i])
		predicted := renderPoint(f.x[low], int(c.y[low]), f.x[high], int(c.y[high]), f.x[i])
		val := y[i]
		above, below := limit-predicted, predicted
		room := 2 * min(above, below)
		v := predicted
		c.draw[i] = val != 0
		if val != 0 {
			c.draw[low], c.draw[high] = true, true
			switch {
			case val < room && val&1 != 0:
				v = predicted - (val+1)/2
			case val < room:
				v = predicted + val/2
			case above > below:
				v = val - below + predicted
			default:
				v = predicted - val + above - 1
			}
		}
		c.y[i] = clamp(v)
	}
	return true
}

// renderPoint is Vorbis I 9.2.6.
func renderPoint(x0, y0, x1, y1, x int) int {
	// Go's division truncates toward zero, which gives the sign rule.
	return y0 + (y1-y0)*(x-x0)/(x1-x0)
}

// apply multiplies the spectrum by the curve (7.2.4 step 2).
func (f *floor1) apply(c *curve, spectrum []float32) {
	lx, ly := 0, int(c.y[0])*f.multiplier
	for _, i := range f.order[1:] {
		if !c.draw[i] {
			continue
		}
		hx, hy := f.x[i], int(c.y[i])*f.multiplier
		renderLine(lx, ly, hx, hy, spectrum)
		lx, ly = hx, hy
	}
	for x := lx; x < len(spectrum); x++ {
		spectrum[x] *= inverseDB[ly]
	}
}

// renderLine is Vorbis I 9.2.7, multiplying as it draws and stopping at the end
// of the spectrum.
func renderLine(x0, y0, x1, y1 int, spectrum []float32) {
	if x0 >= len(spectrum) {
		return
	}
	dy, adx := y1-y0, x1-x0
	base := dy / adx
	step := base + 1
	if dy < 0 {
		step = base - 1
	}
	ady := max(dy, -dy) - max(base, -base)*adx
	out := spectrum[x0:min(x1, len(spectrum))]
	// Much of a curve is level.
	if dy == 0 {
		g := inverseDB[y0&255]
		for i := range out {
			out[i] *= g
		}
		return
	}
	y, e := y0, 0
	out[0] *= inverseDB[y&255]
	// Whether y takes the longer step follows no pattern a processor could
	// predict, so the choice is made without a branch: over is all ones where
	// the error has reached adx.
	for i := 1; i < len(out); i++ {
		e += ady
		over := (adx - 1 - e) >> (bits.UintSize - 1)
		e -= adx & over
		y += base + (step-base)&over
		out[i] *= inverseDB[y&255]
	}
}
