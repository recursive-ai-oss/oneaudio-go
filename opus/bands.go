package opus

// The CELT band shapes: pulse vectors, splitting, folding and stereo
// (RFC 6716 4.3.4), with the folding correction of RFC 8251 section 9.

import (
	"math"
	"math/bits"
)

const (
	celtBands    = 21
	celtShort    = 120           // samples of a short block, 2.5 ms at 48 kHz
	celtMaxFrame = 8 * celtShort // 20 ms
	maxBandWidth = 22 * 8        // bins of the widest band
	maxPulses    = 128           // the most a band codes

	aggressive = 3 // the strongest spreading

	allocSteps  = 6
	fineOffset  = 21
	maxFineBits = 8
	thetaOffset = 4
	thetaTwoN   = 16
)

// pvqU counts pulse vectors: V(n,k) = pvqU[k][n] + pvqU[k+1][n] vectors have
// n dimensions and k pulses (RFC 6716 4.3.4.2). Entries past 32 bits
// saturate; no valid band reaches them.
//
// The count is symmetric in its arguments, U(n,k) = U(k,n), and the table holds
// both, so that each search of decodeVector can walk along a row: over the
// dimensions in the rows of one or two pulse numbers, and down the pulses in
// the row of one dimension.
var pvqU = func() *[256][256]uint32 {
	// Rows and columns of 256 entries, so that a masked index needs no bounds
	// check.
	u := new([256][256]uint32)
	u[0][0] = 1
	for k := 1; k <= maxPulses+1; k++ {
		for n := 1; n <= maxBandWidth; n++ {
			v := uint64(u[k][n-1]) + uint64(u[k-1][n]) + uint64(u[k-1][n-1])
			u[k][n] = uint32(min(v, math.MaxUint32))
			u[n][k] = u[k][n]
		}
	}
	return u
}()

// decodeVector reads the k pulses of a band, of at least two bins, into y as
// whole numbers and returns the sum of their squares.
func decodeVector(d *rangeDecoder, y []float32, k int) (yy int32) {
	n := len(y)
	clear(y)
	total := uint64(pvqU[k&0xff][n&0xff]) + uint64(pvqU[(k+1)&0xff][n&0xff])
	i := d.uint(uint32(min(total, math.MaxUint32)))
	j := 0
scan:
	for k > 1 && j < n-2 {
		fewer, more := &pvqU[k&0xff], &pvqU[(k+1)&0xff]
		var p, q uint32
		for {
			p, q = fewer[(n-j)&0xff], more[(n-j)&0xff]
			// Whether i lies outside [p, q), in one comparison.
			if i-p >= q-p {
				break
			}
			// No pulse here, the most common case in a wide band.
			i -= p
			if j++; j >= n-2 {
				break scan
			}
		}
		// All ones when the value lies in the negative half.
		var sign int32
		if i >= q {
			sign = -1
			i -= q
		}
		from := k
		if p > i && n-j == 3 {
			// U(3,k) is 2k(k-1)+1.
			if k, p = 0, 0; i > 0 {
				k = (1 + int(math.Sqrt(float64(2*i-1)))) >> 1
				p = uint32(2*k*(k-1) + 1)
			}
		}
		row := &pvqU[(n-j)&0xff]
		for p > i && k > 0 {
			k--
			p = row[k&0xff]
		}
		i -= min(p, i)
		v := int32(from - k)
		yy += v * v
		y[j] = float32((v + sign) ^ sign)
		j++
	}
	if j < n-2 {
		// At most one pulse is left. Its position is counted from the start of
		// the index range if positive, from the end if not.
		if k == 1 {
			// The index is in range for every codebook that fits 32 bits; the
			// limit keeps it so for any other.
			m := uint32(n - j)
			i = min(i, 2*m-1)
			if i < m {
				y[j+int(i)] = 1
			} else {
				y[j+int(2*m-1-i)] = -1
			}
		}
		return yy + int32(k)
	}
	// The last two bins in closed form: U(2,k) is 2k-1 and U(1,k) is 1.
	var sign int32
	if p := uint32(2*k + 1); i >= p {
		sign = -1
		i -= p
	}
	left := min(k, int(i+1)/2)
	if left > 0 {
		i -= uint32(2*left - 1)
	}
	v := int32(k - left)
	yy += v*v + int32(left*left)
	y[n-2] = float32((v + sign) ^ sign)
	sign = 0
	if left > 0 && i >= 1 {
		sign = -1
	}
	y[n-1] = float32((int32(left) + sign) ^ sign)
	return yy
}

func sqrt32(x float32) float32 { return float32(math.Sqrt(float64(x))) }

// renormalize scales x to the norm gain.
func renormalize(x []float32, gain float32) {
	// Four sums side by side, so that an addition does not wait for the one
	// before it.
	a, b, c, d := float32(1e-15), float32(0), float32(0), float32(0)
	rest := x
	for len(rest) >= 4 {
		v := (*[4]float32)(rest)
		a += v[0] * v[0]
		b += v[1] * v[1]
		c += v[2] * v[2]
		d += v[3] * v[3]
		rest = rest[4:]
	}
	for _, v := range rest {
		a += v * v
	}
	scale(x, x, gain/sqrt32((a+b)+(c+d)))
}

// rotate is one pass of the spreading rotation: forwards over every pair of
// values stride apart, then backwards.
func rotate(x []float32, stride int, c, s float32) {
	n := len(x)
	if stride == 1 && n >= 3 {
		// Each step takes over a value from the one before it. Two steps are
		// taken at once: the value the second hands on is s*s times the one
		// taken over plus a part that needs only the input, so that a pair of
		// samples waits for one multiplication and one addition of the pair
		// before it, not two of each.
		ss, cs := s*s, c*s
		a := x[0]
		i := 1
		for ; i+1 < n; i += 2 {
			p := (*[3]float32)(x[i-1:])
			b1, b2 := p[1], p[2]
			p[0] = c*a - s*b1
			p[1] = c*(c*b1+s*a) - s*b2
			a = (c*b2 + cs*b1) + ss*a
		}
		if i < n {
			b := x[i]
			x[i-1] = c*a - s*b
			a = c*b + s*a
		}
		x[n-1] = a
		b := x[n-2]
		for i = n - 3; i >= 1; i -= 2 {
			p := (*[3]float32)(x[i-1:])
			a1, a2 := p[1], p[0]
			p[2] = c*b + s*a1
			p[1] = c*(c*a1-s*b) + s*a2
			b = (c*a2 - cs*a1) + ss*b
		}
		if i == 0 {
			a := x[0]
			x[1] = c*b + s*a
			b = c*a - s*b
		}
		x[0] = b
		return
	}
	if stride >= n {
		return
	}
	// lo[i] and hi[i] are stride apart.
	lo, hi := x[:n-stride], x[stride:]
	hi = hi[:len(lo)]
	for i, a := range lo {
		b := hi[i]
		hi[i] = c*b + s*a
		lo[i] = c*a - s*b
	}
	for i := n - 2*stride - 1; i >= 0; i-- {
		a, b := lo[i], hi[i]
		hi[i] = c*b + s*a
		lo[i] = c*a - s*b
	}
}

// cosSin is the cosine and sine of x, from 0 to pi/4, to about 1e-10, which is
// far finer than the float32 they become: their Taylor series, without the
// range reduction of math.Cos.
func cosSin(x float64) (c, s float32) {
	z := x * x
	c = float32(1 + z*(-1.0/2+z*(1.0/24+z*(-1.0/720+z*(1.0/40320+z*(-1.0/3628800))))))
	s = float32(x * (1 + z*(-1.0/6+z*(1.0/120+z*(-1.0/5040+z*(1.0/362880+z*(-1.0/39916800)))))))
	return c, s
}

// unspread undoes the encoder's spreading (RFC 6716 4.3.4.3).
func unspread(x []float32, stride, k, spread int) {
	n := len(x)
	if 2*k >= n || spread == 0 {
		return
	}
	factor := [3]int{15, 10, 5}[spread-1]
	gain := float32(n) / float32(n+factor*k)
	theta := 0.5 * gain * gain
	c, s := cosSin(0.5 * math.Pi * float64(theta))
	stride2 := 0
	if n >= 8*stride {
		stride2 = 1
		for (stride2*stride2+stride2)*stride+(stride>>2) < n {
			stride2++
		}
	}
	n /= stride
	for i := range stride {
		part := x[i*n : (i+1)*n]
		if stride2 != 0 {
			rotate(part, stride2, s, c)
		}
		rotate(part, 1, c, s)
	}
}

// haar is the Haar transform over pairs of blocks used to change the
// time-frequency resolution (RFC 6716 4.3.4.5).
func haar(x []float32, n0, stride int) {
	n0 >>= 1
	const h = 0.70710678
	if stride == 1 {
		x = x[:2*n0]
		for len(x) >= 2 {
			p := (*[2]float32)(x)
			a, b := h*p[0], h*p[1]
			p[0], p[1] = a+b, a-b
			x = x[2:]
		}
		return
	}
	for i := range stride {
		for j := range n0 {
			a := h * x[stride*2*j+i]
			b := h * x[stride*(2*j+1)+i]
			x[stride*2*j+i] = a + b
			x[stride*(2*j+1)+i] = a - b
		}
	}
}

// reorder moves between the interleaved and the per-block order of a band.
func reorder(tmp *[256]float32, x []float32, n0, stride int, hadamard, interleave bool) {
	n := n0 * stride
	for i := range stride {
		row := i
		if hadamard {
			row = celtOrdery[stride-2+i]
		}
		// A band holds at most maxBandWidth values, so the masks change
		// no index.
		if interleave {
			at := i
			for _, v := range x[row*n0:][:n0] {
				tmp[at&0xff] = v
				at += stride
			}
		} else {
			at := i
			for j := range n0 {
				tmp[(row*n0+j)&0xff] = x[at]
				at += stride
			}
		}
	}
	copy(x[:n], tmp[:n])
}

func lcgRand(seed uint32) uint32 { return 1664525*seed + 1013904223 }

func fracMul16(a, b int) int { return (16384 + int(int16(a))*int(int16(b))) >> 15 }

func bitexactCos(x int) int {
	x2 := int(int16((4096 + x*x) >> 13))
	x2 = int(int16((32767 - x2) + fracMul16(x2, -7651+fracMul16(x2, 8277+fracMul16(-626, x2)))))
	return 1 + x2
}

func bitexactLog2Tan(isin, icos int) int {
	lc, ls := ilog(uint32(icos)), ilog(uint32(isin))
	icos <<= 15 - lc
	isin <<= 15 - ls
	return (ls-lc)<<11 + fracMul16(isin, fracMul16(isin, -2597)+7932) - fracMul16(icos, fracMul16(icos, -2597)+7932)
}

func isqrt(v uint32) int {
	r := int(math.Sqrt(float64(v)))
	for r*r > int(v) {
		r--
	}
	for (r+1)*(r+1) <= int(v) {
		r++
	}
	return r
}

// pulseCount is the number of pulses of pseudo-pulse index i.
func pulseCount(i int) int {
	if i < 8 {
		return i
	}
	return (8 + i&7) << (i>>3 - 1)
}

func bitsCache(band, lm int) []uint8 {
	return celtCacheBits[celtCacheIndex[(lm+1)*celtBands+band]:]
}

// pulseSearch is bitsToPulses for every band, block size and budget, as a
// budget past the last entry gives the same as the last one.
var pulseSearch = func() *[5][celtBands][maxCachedBits]uint8 {
	t := new([5][celtBands][maxCachedBits]uint8)
	for lm := -1; lm <= 3; lm++ {
		for band := range celtBands {
			if celtCacheIndex[(lm+1)*celtBands+band] < 0 {
				continue
			}
			for b := range maxCachedBits {
				t[lm+1][band][b] = uint8(searchPulses(band, lm, b))
			}
		}
	}
	return t
}()

const maxCachedBits = 384

func bitsToPulses(band, lm, bits int) int {
	return int(pulseSearch[lm+1][band][max(0, min(bits, maxCachedBits-1))])
}

func searchPulses(band, lm, bits int) int {
	cache := bitsCache(band, lm)
	lo, hi := 0, int(cache[0])
	bits--
	for range 6 {
		mid := (lo + hi + 1) >> 1
		if int(cache[mid]) >= bits {
			hi = mid
		} else {
			lo = mid
		}
	}
	low := -1
	if lo != 0 {
		low = int(cache[lo])
	}
	if bits-low <= int(cache[hi])-bits {
		return lo
	}
	return hi
}

func pulsesToBits(band, lm, pulses int) int {
	if pulses == 0 {
		return 0
	}
	return int(bitsCache(band, lm)[pulses]) + 1
}

// bandDecoder holds what the bands of one frame share.
type bandDecoder struct {
	d         *rangeDecoder
	band      int
	spread    int
	intensity int
	tfChange  int
	remaining int // bits left, in eighths
	seed      uint32
	order     [256]float32 // scratch of reorder
}

// quant decodes one band into x (and y for stereo), and returns which blocks
// received pulses. b is the bit budget in eighths, blocks the number of short
// blocks, lowband the earlier spectrum to fold from (nil for noise) and
// lowbandOut where to leave this band for later folding (nil if none will).
func (q *bandDecoder) quant(x, y []float32, b, blocks int, lowband []float32, lm int,
	lowbandOut []float32, gain float32, scratch []float32, fill int) int {
	if len(x) == 1 {
		q.sign(x, b)
		if y != nil {
			q.sign(y, b)
		}
		if lowbandOut != nil {
			lowbandOut[0] = x[0]
		}
		return 1
	}
	if y != nil {
		return q.stereo(x, y, b, blocks, lowband, lm, lowbandOut, gain, scratch, fill)
	}

	// Change the time and frequency resolution as tfChange asks.
	n := len(x)
	long := blocks == 1
	// blocks is a power of two, and a shift takes a fraction of the time of a
	// division.
	nb := n >> (bits.TrailingZeros(uint(blocks)) & 31)
	recombine, timeDivide := 0, 0
	tfChange := q.tfChange
	if tfChange > 0 {
		recombine = tfChange
	}
	if lowband != nil && (recombine != 0 || nb&1 == 0 && tfChange < 0 || blocks > 1) {
		scratch = scratch[:n]
		copy(scratch, lowband)
		lowband = scratch
	}
	for k := range recombine {
		table := [16]uint8{0, 1, 1, 1, 2, 3, 3, 3, 2, 3, 3, 3, 2, 3, 3, 3}
		if lowband != nil {
			haar(lowband, n>>k, 1<<k)
		}
		fill = int(table[fill&0xf]) | int(table[fill>>4&0xf])<<2
	}
	blocks >>= recombine
	nb <<= recombine
	for nb&1 == 0 && tfChange < 0 {
		if lowband != nil {
			haar(lowband, nb, blocks)
		}
		fill |= fill << blocks
		blocks <<= 1
		nb >>= 1
		timeDivide++
		tfChange++
	}
	if blocks > 1 && lowband != nil {
		reorder(&q.order, lowband, nb>>recombine, blocks<<recombine, long, false)
	}

	cm := q.partition(x, b, blocks, lowband, lm, gain, fill)

	// Undo the transforms.
	if blocks > 1 {
		reorder(&q.order, x, nb>>recombine, blocks<<recombine, long, true)
	}
	for range timeDivide {
		blocks >>= 1
		nb <<= 1
		cm |= cm >> blocks
		haar(x, nb, blocks)
	}
	for k := range recombine {
		table := [16]uint8{0x00, 0x03, 0x0c, 0x0f, 0x30, 0x33, 0x3c, 0x3f, 0xc0, 0xc3, 0xcc, 0xcf, 0xf0, 0xf3, 0xfc, 0xff}
		cm = int(table[cm&0xf])
		haar(x, n>>k, 1<<k)
	}
	blocks <<= recombine
	if lowbandOut != nil {
		scale(lowbandOut, x, sqrt32(float32(n)))
	}
	return cm & (1<<blocks - 1)
}

// sign decodes a band of one bin, which is a sign if the budget has a bit left.
func (q *bandDecoder) sign(x []float32, b int) {
	x[0] = 1
	if q.remaining >= 1<<bitRes {
		if q.d.bits(1) != 0 {
			x[0] = -1
		}
		q.remaining -= 1 << bitRes
	}
}

// partition decodes a mono band, or one half of a split one, splitting it
// further while its budget is more than one pulse vector can spend.
func (q *bandDecoder) partition(x []float32, b, blocks int, lowband []float32, lm int, gain float32, fill int) int {
	n := len(x)
	if n == 1 {
		q.sign(x, b)
		return 1
	}
	i := q.band
	if lm != -1 && n > 2 {
		if cache := bitsCache(i, lm); b > int(cache[cache[0]])+12 {
			return q.split(x, b, blocks, lowband, lm, gain, fill)
		}
	}

	k := bitsToPulses(i, lm, b)
	curr := pulsesToBits(i, lm, k)
	q.remaining -= curr
	for q.remaining < 0 && k > 0 {
		q.remaining += curr
		k--
		curr = pulsesToBits(i, lm, k)
		q.remaining -= curr
	}
	if k != 0 {
		return q.pulses(x, pulseCount(k), blocks, gain)
	}
	mask := 1<<blocks - 1
	fill &= mask
	switch {
	case fill == 0:
		clear(x)
		return 0
	case lowband == nil:
		// Noise.
		for j := range x {
			q.seed = lcgRand(q.seed)
			x[j] = float32(int32(q.seed) >> 20)
		}
		renormalize(x, gain)
		return mask
	}
	// Folded spectrum, with a little noise.
	for j := range x {
		q.seed = lcgRand(q.seed)
		// A bit of the seed gives the noise its sign: a branch on it would be
		// mispredicted half of the time.
		t := math.Float32frombits(math.Float32bits(-1.0/256) ^ q.seed&0x8000<<16)
		x[j] = lowband[j] + t
	}
	renormalize(x, gain)
	return fill
}

// theta is a split angle and what follows from it.
type theta struct {
	itheta     int // 0 is all of the first part, 16384 all of the second
	mid, side  float32
	delta      int // how much more of the bits the second part takes
	fill, bits int // the blocks that can be folded into, the bits used
}

func (t *theta) set(n, blocks, fill int) {
	var imid, iside int
	switch t.itheta {
	case 0:
		imid = 32767
		fill &= 1<<blocks - 1
		t.delta = -16384
	case 16384:
		iside = 32767
		fill &= (1<<blocks - 1) << blocks
		t.delta = 16384
	default:
		imid = bitexactCos(t.itheta)
		iside = bitexactCos(16384 - t.itheta)
		t.delta = fracMul16((n-1)<<7, bitexactLog2Tan(iside, imid))
	}
	t.fill = fill
	t.mid = float32(imid) / 32768
	t.side = float32(iside) / 32768
}

// split decodes the two halves of a mono band and the angle between them
// (RFC 6716 4.3.4.4).
func (q *bandDecoder) split(x []float32, b, blocks int, lowband []float32, lm int, gain float32, fill int) int {
	i := q.band
	n := len(x) >> 1
	y := x[n : 2*n]
	x = x[:n]
	lm--
	b0 := blocks
	if blocks == 1 {
		fill = fill&1 | fill<<1
	}
	blocks = (blocks + 1) >> 1

	pulseCap := int(celtLogN[i]) + lm<<bitRes
	qn := resolution(n, b, pulseCap>>1-thetaOffset, pulseCap, false)
	var t theta
	tell := q.d.tellFrac()
	if qn != 1 {
		t.itheta = q.angle(qn, n, b0, false) * 16384 / qn
	}
	qalloc := q.d.tellFrac() - tell
	b -= qalloc
	t.set(n, blocks, fill)

	delta := t.delta
	if b0 > 1 && t.itheta&0x3fff != 0 {
		if t.itheta > 8192 {
			delta -= delta >> (4 - lm)
		} else {
			delta = min(0, delta+(n<<bitRes>>(5-lm)))
		}
	}
	mbits := max(0, min(b, (b-delta)/2))
	sbits := b - mbits
	q.remaining -= qalloc
	var lowband2 []float32
	if lowband != nil {
		lowband2 = lowband[n:]
	}
	midGain, sideGain := gain*t.mid, gain*t.side
	shift := b0 >> 1
	rebalance := q.remaining
	var cm int
	if mbits >= sbits {
		cm = q.partition(x, mbits, blocks, lowband, lm, midGain, t.fill)
		rebalance = mbits - (rebalance - q.remaining)
		if rebalance > 3<<bitRes && t.itheta != 0 {
			sbits += rebalance - 3<<bitRes
		}
		cm |= q.partition(y, sbits, blocks, lowband2, lm, sideGain, t.fill>>blocks) << shift
	} else {
		cm = q.partition(y, sbits, blocks, lowband2, lm, sideGain, t.fill>>blocks) << shift
		rebalance = sbits - (rebalance - q.remaining)
		if rebalance > 3<<bitRes && t.itheta != 16384 {
			mbits += rebalance - 3<<bitRes
		}
		cm |= q.partition(x, mbits, blocks, lowband, lm, midGain, t.fill)
	}
	return cm
}

// stereo decodes the two channels of a band from the angle between their sum
// and difference (RFC 6716 4.3.4.4).
func (q *bandDecoder) stereo(x, y []float32, b, blocks int, lowband []float32, lm int,
	lowbandOut []float32, gain float32, scratch []float32, fill int) int {
	i, n := q.band, len(x)
	pulseCap := int(celtLogN[i]) + lm<<bitRes
	offset := pulseCap>>1 - thetaOffset
	if n == 2 {
		offset = pulseCap>>1 - thetaTwoN
	}
	qn := resolution(n, b, offset, pulseCap, true)
	if i >= q.intensity {
		qn = 1
	}
	var t theta
	inv := false
	tell := q.d.tellFrac()
	if qn != 1 {
		t.itheta = q.angle(qn, n, blocks, true) * 16384 / qn
	} else if b > 2<<bitRes && q.remaining > 2<<bitRes {
		inv = q.d.bitLogp(2)
	}
	qalloc := q.d.tellFrac() - tell
	b -= qalloc
	t.set(n, blocks, fill)

	var cm int
	if n == 2 {
		sbits := 0
		if t.itheta != 0 && t.itheta != 16384 {
			sbits = 1 << bitRes
		}
		mbits := b - sbits
		q.remaining -= qalloc + sbits
		x2, y2 := x, y
		if t.itheta > 8192 {
			x2, y2 = y, x
		}
		sign := 0
		if sbits != 0 {
			sign = int(q.d.bits(1))
		}
		s := float32(1 - 2*sign)
		cm = q.quant(x2, nil, mbits, blocks, lowband, lm, lowbandOut, gain, scratch, fill)
		y2[0] = -s * x2[1]
		y2[1] = s * x2[0]
		x[0] *= t.mid
		x[1] *= t.mid
		y[0] *= t.side
		y[1] *= t.side
		for j := range 2 {
			v := x[j]
			x[j] = v - y[j]
			y[j] = v + y[j]
		}
	} else {
		mbits := max(0, min(b, (b-t.delta)/2))
		sbits := b - mbits
		q.remaining -= qalloc
		sideGain := gain * t.side
		rebalance := q.remaining
		if mbits >= sbits {
			cm = q.quant(x, nil, mbits, blocks, lowband, lm, lowbandOut, 1, scratch, t.fill)
			rebalance = mbits - (rebalance - q.remaining)
			if rebalance > 3<<bitRes && t.itheta != 0 {
				sbits += rebalance - 3<<bitRes
			}
			cm |= q.quant(y, nil, sbits, blocks, nil, lm, nil, sideGain, nil, t.fill>>blocks)
		} else {
			cm = q.quant(y, nil, sbits, blocks, nil, lm, nil, sideGain, nil, t.fill>>blocks)
			rebalance = sbits - (rebalance - q.remaining)
			if rebalance > 3<<bitRes && t.itheta != 16384 {
				mbits += rebalance - 3<<bitRes
			}
			cm |= q.quant(x, nil, mbits, blocks, lowband, lm, lowbandOut, 1, scratch, t.fill)
		}
		stereoMerge(x, y, t.mid)
	}
	if inv {
		for j := range y {
			y[j] = -y[j]
		}
	}
	return cm
}

// scale sets out to s times x, four values at a time.
func scale(out, x []float32, s float32) {
	out = out[:len(x)]
	for len(x) >= 4 && len(out) >= 4 {
		in, to := (*[4]float32)(x), (*[4]float32)(out)
		to[0], to[1], to[2], to[3] = s*in[0], s*in[1], s*in[2], s*in[3]
		x, out = x[4:], out[4:]
	}
	out = out[:len(x)]
	for i, v := range x {
		out[i] = s * v
	}
}

// pulses decodes a band's pulse vector (RFC 6716 4.3.4.2).
func (q *bandDecoder) pulses(x []float32, k, blocks int, gain float32) int {
	g := gain / sqrt32(float32(decodeVector(q.d, x, k)))
	mask := 1
	if blocks > 1 {
		// Which blocks have a pulse, before the spreading moves them.
		n0 := len(x) / blocks
		mask = 0
		for i := range blocks {
			for _, v := range x[i*n0 : (i+1)*n0] {
				if v != 0 {
					mask |= 1 << i
					break
				}
			}
		}
	}
	scale(x, x, g)
	unspread(x, blocks, k, q.spread)
	return mask
}

// resolution is the number of steps of a split angle (RFC 6716 4.3.4.4).
func resolution(n, b, offset, pulseCap int, stereo bool) int {
	steps := [8]int{16384, 17866, 19483, 21247, 23170, 25267, 27554, 30048}
	n2 := 2*n - 1
	if stereo && n == 2 {
		n2--
	}
	qb := min(b-pulseCap-4<<bitRes, (b+n2*offset)/n2)
	qb = min(8<<bitRes, qb)
	if qb < 1<<bitRes>>1 {
		return 1
	}
	qn := steps[qb&7] >> (14 - qb>>bitRes)
	return (qn + 1) >> 1 << 1
}

// angle decodes the split angle, from 0 to qn.
func (q *bandDecoder) angle(qn, n, blocks int, stereo bool) int {
	d := q.d
	switch {
	case stereo && n > 2:
		// A step distribution.
		const p0 = 3
		x0 := qn / 2
		ft := uint32(p0*(x0+1) + x0)
		fs := int(d.decode(ft))
		var x int
		if fs < (x0+1)*p0 {
			x = fs / p0
		} else {
			x = x0 + 1 + (fs - (x0+1)*p0)
		}
		if x <= x0 {
			d.update(uint32(p0*x), uint32(p0*(x+1)), ft)
		} else {
			d.update(uint32(x-1-x0+(x0+1)*p0), uint32(x-x0+(x0+1)*p0), ft)
		}
		return x
	case blocks > 1 || stereo:
		return int(d.uint(uint32(qn + 1)))
	}
	// A triangular distribution.
	half := qn >> 1
	ft := (half + 1) * (half + 1)
	fm := int(d.decode(uint32(ft)))
	var theta, fs, fl int
	if fm < half*(half+1)>>1 {
		theta = (isqrt(uint32(8*fm+1)) - 1) >> 1
		fs = theta + 1
		fl = theta * (theta + 1) >> 1
	} else {
		theta = (2*(qn+1) - isqrt(uint32(8*(ft-fm-1)+1))) >> 1
		fs = qn + 1 - theta
		fl = ft - ((qn+1-theta)*(qn+2-theta))>>1
	}
	d.update(uint32(fl), uint32(fl+fs), uint32(ft))
	return theta
}

// stereoMerge turns a mid and a side shape into left and right.
func stereoMerge(x, y []float32, mid float32) {
	var xp, side float32
	for j := range x {
		xp += x[j] * y[j]
		side += y[j] * y[j]
	}
	xp *= mid
	el := mid*mid + side - 2*xp
	er := mid*mid + side + 2*xp
	if er < 6e-4 || el < 6e-4 {
		copy(y, x)
		return
	}
	lg, rg := 1/sqrt32(el), 1/sqrt32(er)
	for j := range x {
		l, r := mid*x[j], y[j]
		x[j] = lg * (l - r)
		y[j] = rg * (l + r)
	}
}
