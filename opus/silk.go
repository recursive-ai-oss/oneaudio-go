package opus

// The SILK layer, the linear prediction half of Opus (RFC 6716 4.2). The RFC
// defines it in integer arithmetic, followed here bit for bit, so its output
// does not depend on the machine. Forward error correction data is parsed and
// skipped. The corrections of RFC 8251 sections 3, 6 and 7 are applied.

import "math/bits"

const (
	typeNoVoice = 0
	typeVoiced  = 2

	codeIndependently  = 0
	codeNoLTPScaling   = 1
	codeConditionally  = 2
	ltpOrder           = 5
	maxLPCOrder        = 16
	maxFrameLength     = 320 // 20 ms at 16 kHz
	maxSubframeLength  = 80
	maxSILKSamples     = 960 // one 20 ms SILK frame at 48 kHz
	nlsfQuantAmplitude = 4
)

// Fixed point helpers. int32 arithmetic wraps, as the reference code's
// overflow-tolerant operations require.

func smulwb(a, b int32) int32    { return int32(int64(a) * int64(int16(b)) >> 16) }
func smlawb(a, b, c int32) int32 { return a + smulwb(b, c) }
func smulww(a, b int32) int32    { return int32(int64(a) * int64(b) >> 16) }
func smulbb(a, b int32) int32    { return int32(int16(a)) * int32(int16(b)) }
func smmul(a, b int32) int32     { return int32(int64(a) * int64(b) >> 32) }
func clz32(a int32) int          { return bits.LeadingZeros32(uint32(a)) }
func sat16(a int32) int16        { return int16(max(-32768, min(a, 32767))) }
func silkRand(seed int32) int32  { return 907633515 + seed*196314165 }
func rshiftRound(a int32, s int) int32 {
	if s == 1 {
		return a>>1 + a&1
	}
	return (a>>(s-1) + 1) >> 1
}

func abs32(a int32) int32 {
	if a < 0 {
		return -a
	}
	return a
}

func satShl(a int32, s int) int32 {
	return max(-1<<31>>s, min(a, (1<<31-1)>>s)) << s
}

func clzFrac(x int32) (lz int, fracQ7 int32) {
	lz = clz32(x)
	return lz, int32(bits.RotateLeft32(uint32(x), -(24-lz))) & 0x7f
}

func sqrtApprox(x int32) int32 {
	if x <= 0 {
		return 0
	}
	lz, frac := clzFrac(x)
	y := int32(46214)
	if lz&1 != 0 {
		y = 32768
	}
	y >>= lz >> 1
	return smlawb(y, y, smulbb(213, frac))
}

// div32VarQ approximates (a << q) / b.
func div32VarQ(a, b int32, q int) int32 {
	aRoom := clz32(abs32(a)) - 1
	aNorm := a << aRoom
	bRoom := clz32(abs32(b)) - 1
	bNorm := b << bRoom
	bInv := int32((1<<31 - 1) >> 2 / (bNorm >> 16))
	result := smulwb(aNorm, bInv)
	aNorm -= smmul(bNorm, result) << 3
	result = smlawb(result, aNorm, bInv)
	shift := 29 + aRoom - bRoom - q
	switch {
	case shift < 0:
		return satShl(result, -shift)
	case shift < 32:
		return result >> shift
	}
	return 0
}

// inverse32VarQ approximates (1 << q) / b.
func inverse32VarQ(b int32, q int) int32 {
	room := clz32(abs32(b)) - 1
	norm := b << room
	inv := int32((1<<31 - 1) >> 2 / (norm >> 16))
	result := inv << 16
	err := (1<<29 - smulwb(norm, inv)) << 3
	result += smulww(err, inv)
	shift := 61 - room - q
	switch {
	case shift <= 0:
		return satShl(result, -shift)
	case shift < 32:
		return result >> shift
	}
	return 0
}

func log2lin(inLogQ7 int32) int32 {
	if inLogQ7 < 0 {
		return 0
	}
	out := int32(1) << (inLogQ7 >> 7)
	frac := inLogQ7 & 0x7f
	f := smlawb(frac, smulbb(frac, 128-frac), -174)
	if inLogQ7 < 2048 {
		return out + (out*f)>>7
	}
	return out + (out>>7)*f
}

// sumSqrShift returns the energy of x, shifted right far enough to fit with
// two bits of headroom.
func sumSqrShift(x []int16) (energy int32, shift int) {
	var nrg int64
	for _, v := range x {
		nrg += int64(v) * int64(v)
	}
	// Match the reference's stepwise scaling.
	var e int32
	i, n := 0, len(x)-1
	for ; i < n; i += 2 {
		e += smulbb(int32(x[i]), int32(x[i])) + smulbb(int32(x[i+1]), int32(x[i+1]))
		if e < 0 {
			e = int32(uint32(e) >> 2)
			shift = 2
			i += 2
			break
		}
	}
	for ; i < n; i += 2 {
		t := smulbb(int32(x[i]), int32(x[i])) + smulbb(int32(x[i+1]), int32(x[i+1]))
		e += int32(uint32(t) >> shift)
		if e < 0 {
			e = int32(uint32(e) >> 2)
			shift += 2
		}
	}
	if i == n {
		t := smulbb(int32(x[i]), int32(x[i]))
		e += int32(uint32(t) >> shift)
	}
	if uint32(e)&0xC0000000 != 0 {
		e = int32(uint32(e) >> 2)
		shift += 2
	}
	return e, shift
}

type nlsfCodebook struct {
	order    int
	stepQ16  int32
	cb1      []uint8
	cb1ICDF  []uint8
	predQ8   []uint8
	sel      []uint8
	icdf     []uint8
	deltaMin []int16
}

var (
	nlsfNarrow = nlsfCodebook{10, 11796, silkNLSFCB1NBMBQ8[:], silkNLSFCB1ICDFNBMB[:], silkNLSFPREDNBMBQ8[:],
		silkNLSFCB2SELECTNBMB[:], silkNLSFCB2ICDFNBMB[:], silkNLSFDELTAMINNBMBQ15[:]}
	nlsfWide = nlsfCodebook{16, 9830, silkNLSFCB1WBQ8[:], silkNLSFCB1ICDFWB[:], silkNLSFPREDWBQ8[:],
		silkNLSFCB2SELECTWB[:], silkNLSFCB2ICDFWB[:], silkNLSFDELTAMINWBQ15[:]}
)

// unpack expands the second stage selection of first stage vector index
// (RFC 6716 4.2.7.5.2).
func (cb *nlsfCodebook) unpack(index int, ecIx *[maxLPCOrder]int, pred *[maxLPCOrder]uint8) {
	sel := cb.sel[index*cb.order/2:]
	for i := 0; i < cb.order; i += 2 {
		e := int(sel[i/2])
		ecIx[i] = (e >> 1 & 7) * (2*nlsfQuantAmplitude + 1)
		pred[i] = cb.predQ8[i+(e&1)*(cb.order-1)]
		ecIx[i+1] = (e >> 5 & 7) * (2*nlsfQuantAmplitude + 1)
		pred[i+1] = cb.predQ8[i+(e>>4&1)*(cb.order-1)+1]
	}
}

// decode reconstructs normalized line spectral frequencies from their indices.
func (cb *nlsfCodebook) decode(nlsf []int16, indices *[maxLPCOrder + 1]int8) {
	order := cb.order
	first := int(indices[0])
	base := cb.cb1[first*order : (first+1)*order]
	for i, v := range base {
		nlsf[i] = int16(v) << 7
	}
	var ecIx [maxLPCOrder]int
	var pred [maxLPCOrder]uint8
	cb.unpack(first, &ecIx, &pred)

	var res [maxLPCOrder]int16
	var out int32
	for i := order - 1; i >= 0; i-- {
		p := smulbb(out, int32(pred[i])) >> 8
		out = int32(indices[i+1]) << 10
		if out > 0 {
			out = int32(int16(out - 102))
		} else if out < 0 {
			out = int32(int16(out + 102))
		}
		out = smlawb(p, out, cb.stepQ16)
		res[i] = int16(out)
	}

	// Weights of Laroia et al.
	var w [maxLPCOrder]int16
	inv := func(d int32) int32 { return (1 << 17) / max(d, 1) }
	weight := func(a, b int32) int16 { return int16(min(a+b, 32767)) }
	t1, t2 := inv(int32(nlsf[0])), inv(int32(nlsf[1])-int32(nlsf[0]))
	w[0] = weight(t1, t2)
	for k := 1; k < order-1; k += 2 {
		t1 = inv(int32(nlsf[k+1]) - int32(nlsf[k]))
		w[k] = weight(t1, t2)
		t2 = inv(int32(nlsf[k+2]) - int32(nlsf[k+1]))
		w[k+1] = weight(t1, t2)
	}
	t1 = inv(1<<15 - int32(nlsf[order-1]))
	w[order-1] = weight(t1, t2)

	for i := range order {
		root := sqrtApprox(int32(w[i]) << 16)
		v := int32(nlsf[i]) + (int32(res[i])<<14)/int32(int16(root))
		nlsf[i] = int16(max(0, min(v, 32767)))
	}
	cb.stabilize(nlsf[:order])
}

// stabilize keeps the frequencies apart by the codebook's minimum distances
// (RFC 6716 4.2.7.5.4).
func (cb *nlsfCodebook) stabilize(x []int16) {
	l := len(x)
	d := cb.deltaMin
	for range 20 {
		least := int32(x[0]) - int32(d[0])
		at := 0
		for i := 1; i < l; i++ {
			if diff := int32(x[i]) - (int32(x[i-1]) + int32(d[i])); diff < least {
				least, at = diff, i
			}
		}
		if diff := 1<<15 - (int32(x[l-1]) + int32(d[l])); diff < least {
			least, at = diff, l
		}
		if least >= 0 {
			return
		}
		switch at {
		case 0:
			x[0] = d[0]
		case l:
			x[l-1] = int16(1<<15 - int32(d[l]))
		default:
			low := int32(0)
			for k := range at {
				low += int32(d[k])
			}
			low += int32(d[at]) >> 1
			high := int32(1 << 15)
			for k := l; k > at; k-- {
				high -= int32(d[k])
			}
			high -= int32(d[at]) >> 1
			c := rshiftRound(int32(x[at-1])+int32(x[at]), 1)
			if low > high {
				c = max(high, min(c, low))
			} else {
				c = max(low, min(c, high))
			}
			x[at-1] = int16(int32(int16(c)) - int32(d[at])>>1)
			x[at] = x[at-1] + d[at]
		}
	}
	// The fallback: sort, then push apart from both ends.
	for i := 1; i < l; i++ {
		for j := i; j > 0 && x[j] < x[j-1]; j-- {
			x[j], x[j-1] = x[j-1], x[j]
		}
	}
	x[0] = max(x[0], d[0])
	for i := 1; i < l; i++ {
		x[i] = max(x[i], sat16(int32(x[i-1])+int32(d[i]))) // RFC 8251 7
	}
	x[l-1] = int16(min(int32(x[l-1]), 1<<15-int32(d[l])))
	for i := l - 2; i >= 0; i-- {
		x[i] = int16(min(int32(x[i]), int32(x[i+1])-int32(d[i+1])))
	}
}

// inversePredGain returns the inverse of the prediction gain of the filter a,
// in Q30, or 0 when it is unstable (RFC 6716 4.2.7.5.8, RFC 8251 6).
func inversePredGain(a []int16) int32 {
	const qa = 24
	const limit = 16773022 // 0.99975 in Q24
	order := len(a)
	var tmp [2][maxLPCOrder]int32
	cur := &tmp[order&1]
	dc := int32(0)
	for k, v := range a {
		dc += int32(v)
		cur[k] = int32(v) << (qa - 12)
	}
	if dc >= 4096 {
		return 0
	}
	invGain := int32(1 << 30)
	for k := order - 1; k >= 0; k-- {
		if cur[k] > limit || cur[k] < -limit {
			return 0
		}
		rc := -(cur[k] << (31 - qa))
		mult1 := int32(1<<30) - smmul(rc, rc)
		invGain = smmul(invGain, mult1) << 2
		if k == 0 {
			break
		}
		q := 32 - clz32(abs32(mult1))
		mult2 := inverse32VarQ(mult1, q+30)
		old := cur
		cur = &tmp[k&1]
		for n := range k {
			mul := int32((int64(old[k-n-1])*int64(rc) + 1<<30) >> 31)
			t := int32(max(-1<<31, min(int64(old[n])-int64(mul), 1<<31-1)))
			p := int64(t) * int64(mult2)
			if q == 1 {
				p = p>>1 + p&1
			} else {
				p = (p>>(q-1) + 1) >> 1
			}
			if p > 1<<31-1 || p < -1<<31 {
				return 0
			}
			cur[n] = int32(p)
		}
	}
	return invGain
}

// bwExpand chirps the filter a by chirpQ16.
func bwExpand(a []int16, chirp int32) {
	minus := chirp - 65536
	for i := range len(a) - 1 {
		a[i] = int16(rshiftRound(chirp*int32(a[i]), 16))
		chirp += rshiftRound(chirp*minus, 16)
	}
	a[len(a)-1] = int16(rshiftRound(chirp*int32(a[len(a)-1]), 16))
}

func bwExpand32(a []int32, chirp int32) {
	minus := chirp - 65536
	for i := range len(a) - 1 {
		a[i] = smulww(chirp, a[i])
		chirp += rshiftRound(chirp*minus, 16)
	}
	a[len(a)-1] = smulww(chirp, a[len(a)-1])
}

// nlsfToLPC converts line spectral frequencies to prediction coefficients in
// Q12 (RFC 6716 4.2.7.5.6 and 4.2.7.5.7).
func nlsfToLPC(a []int16, nlsf []int16) {
	const qa = 16
	d := len(a)
	ordering := []uint8{0, 9, 6, 3, 4, 5, 8, 1, 2, 7}
	if d == 16 {
		ordering = []uint8{0, 15, 8, 7, 4, 11, 12, 3, 2, 13, 10, 5, 6, 9, 14, 1}
	}
	var cos [maxLPCOrder]int32
	for k := range d {
		i := int32(nlsf[k]) >> 8
		frac := int32(nlsf[k]) - i<<8
		v := int32(silkLSFCosTabFIXQ12[i])
		delta := int32(silkLSFCosTabFIXQ12[i+1]) - v
		cos[ordering[k]] = rshiftRound(v<<8+delta*frac, 20-qa)
	}
	half := d / 2
	var p, q [maxLPCOrder/2 + 1]int32
	findPoly := func(out *[maxLPCOrder/2 + 1]int32, c []int32) {
		mul := func(a, b int32) int32 { return int32((int64(a)*int64(b)>>(qa-1) + 1) >> 1) }
		out[0] = 1 << qa
		out[1] = -c[0]
		for k := 1; k < half; k++ {
			f := c[2*k]
			out[k+1] = out[k-1]<<1 - mul(f, out[k])
			for n := k; n > 1; n-- {
				out[n] += out[n-2] - mul(f, out[n-1])
			}
			out[1] -= f
		}
	}
	findPoly(&p, cos[:])
	findPoly(&q, cos[1:])
	var a32 [maxLPCOrder]int32
	for k := range half {
		ps, qs := p[k+1]+p[k], q[k+1]-q[k]
		a32[k] = -qs - ps
		a32[d-k-1] = qs - ps
	}

	round := func() {
		for k := range d {
			a[k] = int16(rshiftRound(a32[k], qa+1-12))
		}
	}
	i := 0
	for idx := 0; i < 10; i++ {
		most := int32(0)
		for k := range d {
			if v := abs32(a32[k]); v > most {
				most, idx = v, k
			}
		}
		most = rshiftRound(most, qa+1-12)
		if most <= 32767 {
			break
		}
		most = min(most, 163838)
		sc := int32(65470) - (most-32767)<<14/((most*int32(idx+1))>>2)
		bwExpand32(a32[:d], sc)
	}
	if i == 10 {
		for k := range d {
			a[k] = sat16(rshiftRound(a32[k], qa+1-12))
			a32[k] = int32(a[k]) << (qa + 1 - 12)
		}
	} else {
		round()
	}
	for i := range 16 {
		if inversePredGain(a) >= 107374 { // 1/10^4 in Q30
			break
		}
		bwExpand32(a32[:d], 65536-2<<i)
		round()
	}
}

// lpcAnalysis filters in with the prediction filter b, giving the residual. The
// first len(b) outputs are zero.
func lpcAnalysis(out, in []int16, b []int16) {
	d := len(b)
	in = in[:len(out)]
	if d == maxLPCOrder {
		c := (*[maxLPCOrder]int16)(b)
		for i := d; i < len(out) && len(in) >= 17; i++ {
			p := (*[17]int16)(in)
			in = in[1:]
			pred := int32(p[15])*int32(c[0]) +
				int32(p[14])*int32(c[1]) +
				int32(p[13])*int32(c[2]) +
				int32(p[12])*int32(c[3]) +
				int32(p[11])*int32(c[4]) +
				int32(p[10])*int32(c[5]) +
				int32(p[9])*int32(c[6]) +
				int32(p[8])*int32(c[7]) +
				int32(p[7])*int32(c[8]) +
				int32(p[6])*int32(c[9]) +
				int32(p[5])*int32(c[10]) +
				int32(p[4])*int32(c[11]) +
				int32(p[3])*int32(c[12]) +
				int32(p[2])*int32(c[13]) +
				int32(p[1])*int32(c[14]) +
				int32(p[0])*int32(c[15])
			out[i] = sat16(rshiftRound(int32(p[16])<<12-pred, 12))
		}
	} else {
		c := (*[10]int16)(b)
		for i := d; i < len(out) && len(in) >= 11; i++ {
			p := (*[11]int16)(in)
			in = in[1:]
			pred := int32(p[9])*int32(c[0]) +
				int32(p[8])*int32(c[1]) +
				int32(p[7])*int32(c[2]) +
				int32(p[6])*int32(c[3]) +
				int32(p[5])*int32(c[4]) +
				int32(p[4])*int32(c[5]) +
				int32(p[3])*int32(c[6]) +
				int32(p[2])*int32(c[7]) +
				int32(p[1])*int32(c[8]) +
				int32(p[0])*int32(c[9])
			out[i] = sat16(rshiftRound(int32(p[10])<<12-pred, 12))
		}
	}
	clear(out[:d])
}

type silkIndices struct {
	signalType, quantOffset int
	gains                   [4]int8
	nlsf                    [maxLPCOrder + 1]int8
	interp                  int
	lag                     int16
	contour, per            int
	ltp                     [4]int
	ltpScale                int
	seed                    int32
}

type silkControl struct {
	pitch    [4]int
	gains    [4]int32
	pred     [2][maxLPCOrder]int16
	ltp      [4][ltpOrder]int16
	ltpScale int32
}

type silkPLC struct {
	pitchQ8      int32
	ltp          [ltpOrder]int16
	prevLPC      [maxLPCOrder]int16
	lastLost     bool
	seed         int32
	randScale    int16
	concEnergy   int32
	concShift    int
	prevLTPScale int32
	prevGain     [2]int32
	fsKHz        int
	nbSubfr      int
	subfrLength  int
}

type silkCNG struct {
	exc   [maxFrameLength]int32
	nlsf  [maxLPCOrder]int16
	synth [maxLPCOrder]int32
	gain  int32
	seed  int32
	fsKHz int
}

// silkChannel is the state of one of the two SILK channels.
type silkChannel struct {
	fsKHz           int
	frameLength     int
	subfrLength     int
	nbSubfr         int
	ltpMem          int
	order           int
	framesPerPacket int
	framesDecoded   int
	vad, lbrr       [3]bool

	prevGain        int32
	lastGainIndex   int8
	prevSignalType  int
	firstAfterReset bool
	lagPrev         int
	prevNLSF        [maxLPCOrder]int16
	ecPrevType      int
	ecPrevLag       int16
	lossCnt         int

	ix     silkIndices
	exc    [maxFrameLength]int32
	lpcMem [maxLPCOrder]int32
	outBuf [maxFrameLength + 2*maxSubframeLength]int16
	plc    silkPLC
	cng    silkCNG
	rs     resampler
}

func (c *silkChannel) init() {
	*c = silkChannel{firstAfterReset: true, prevGain: 65536}
	c.cngReset()
	c.plcReset()
}

func (c *silkChannel) codebook() *nlsfCodebook {
	if c.order == 16 {
		return &nlsfWide
	}
	return &nlsfNarrow
}

func (c *silkChannel) setRate(fsKHz int) {
	c.subfrLength = 5 * fsKHz
	frameLength := c.nbSubfr * c.subfrLength
	if c.fsKHz != fsKHz {
		c.rs.init(fsKHz)
		c.ltpMem = 20 * fsKHz
		c.order = 10
		if fsKHz == 16 {
			c.order = 16
		}
		c.firstAfterReset = true
		c.lagPrev = 100
		c.lastGainIndex = 10
		c.prevSignalType = typeNoVoice
		clear(c.outBuf[:])
		clear(c.lpcMem[:])
	}
	c.fsKHz, c.frameLength = fsKHz, frameLength
}

func (c *silkChannel) pitchICDF() []uint8 {
	switch {
	case c.fsKHz == 8 && c.nbSubfr == 4:
		return silkPitchContourNBICDF[:]
	case c.fsKHz == 8:
		return silkPitchContour10MsNBICDF[:]
	case c.nbSubfr == 4:
		return silkPitchContourICDF[:]
	}
	return silkPitchContour10MsICDF[:]
}

// decodeIndices reads the side information of a frame (RFC 6716 4.2.7.1 to
// 4.2.7.7). active says that the frame has voice activity or is a redundant
// copy.
func (c *silkChannel) decodeIndices(d *rangeDecoder, active bool, coding int) {
	var t int
	if active {
		t = d.icdf(silkTypeOffsetVADICDF[:], 8) + 2
	} else {
		t = d.icdf(silkTypeOffsetNoVADICDF[:], 8)
	}
	x := &c.ix
	x.signalType, x.quantOffset = t>>1, t&1

	if coding == codeConditionally {
		x.gains[0] = int8(d.icdf(silkDeltaGainICDF[:], 8))
	} else {
		x.gains[0] = int8(d.icdf(silkGainICDF[x.signalType][:], 8) << 3)
		x.gains[0] += int8(d.icdf(silkUniform8ICDF[:], 8))
	}
	for i := 1; i < c.nbSubfr; i++ {
		x.gains[i] = int8(d.icdf(silkDeltaGainICDF[:], 8))
	}

	cb := c.codebook()
	x.nlsf[0] = int8(d.icdf(cb.cb1ICDF[(x.signalType>>1)*32:], 8))
	var ecIx [maxLPCOrder]int
	var pred [maxLPCOrder]uint8
	cb.unpack(int(x.nlsf[0]), &ecIx, &pred)
	for i := range cb.order {
		v := d.icdf(cb.icdf[ecIx[i]:], 8)
		if v == 0 {
			v -= d.icdf(silkNLSFEXTICDF[:], 8)
		} else if v == 2*nlsfQuantAmplitude {
			v += d.icdf(silkNLSFEXTICDF[:], 8)
		}
		x.nlsf[i+1] = int8(v - nlsfQuantAmplitude)
	}
	x.interp = 4
	if c.nbSubfr == 4 {
		x.interp = d.icdf(silkNLSFInterpolationFactorICDF[:], 8)
	}

	if x.signalType == typeVoiced {
		absolute := true
		if coding == codeConditionally && c.ecPrevType == typeVoiced {
			if delta := d.icdf(silkPitchDeltaICDF[:], 8); delta > 0 {
				x.lag = c.ecPrevLag + int16(delta-9)
				absolute = false
			}
		}
		if absolute {
			low := silkUniform8ICDF[:]
			switch c.fsKHz {
			case 8:
				low = silkUniform4ICDF[:]
			case 12:
				low = silkUniform6ICDF[:]
			}
			x.lag = int16(d.icdf(silkPitchLagICDF[:], 8) * (c.fsKHz >> 1))
			x.lag += int16(d.icdf(low, 8))
		}
		c.ecPrevLag = x.lag
		x.contour = d.icdf(c.pitchICDF(), 8)
		x.per = d.icdf(silkLTPPerIndexICDF[:], 8)
		gains := [3][]uint8{silkLTPGainICDF0[:], silkLTPGainICDF1[:], silkLTPGainICDF2[:]}[x.per]
		for k := range c.nbSubfr {
			x.ltp[k] = d.icdf(gains, 8)
		}
		x.ltpScale = 0
		if coding == codeIndependently {
			x.ltpScale = d.icdf(silkLTPscaleICDF[:], 8)
		}
	}
	c.ecPrevType = x.signalType
	x.seed = int32(d.icdf(silkUniform4ICDF[:], 8))
}

// decodePulses reads the excitation (RFC 6716 4.2.7.8). pulses has room for
// whole shell blocks of 16.
func decodePulses(d *rangeDecoder, pulses *[maxFrameLength]int32, signalType, quantOffset, frameLength int) {
	rate := d.icdf(silkRateLevelsICDF[signalType>>1][:], 8)
	blocks := (frameLength + 15) / 16
	var count, shifts [maxFrameLength / 16]int
	for i := range blocks {
		count[i] = d.icdf(silkPulsesPerBlockICDF[rate][:], 8)
		for count[i] == 17 {
			shifts[i]++
			skip := 0
			if shifts[i] == 10 {
				skip = 1
			}
			count[i] = d.icdf(silkPulsesPerBlockICDF[9][skip:], 8)
		}
	}

	// The positions of each block that hold a pulse, so that the signs are read
	// without looking at the others.
	var used [maxFrameLength / 16]uint32
	for i := range blocks {
		out := (*[16]int32)(pulses[16*i:])
		*out = [16]int32{}
		if count[i] != 0 {
			used[i] = decodeShell(d, out, count[i])
		}
	}

	for i := range blocks {
		if shifts[i] == 0 {
			continue
		}
		out := pulses[16*i : 16*i+16]
		for k := range out {
			v := out[k]
			for range shifts[i] {
				v = v<<1 + int32(d.icdf(silkLsbICDF[:], 8))
			}
			out[k] = v
			if v != 0 {
				used[i] |= 1 << k
			}
		}
	}

	// Signs.
	base := silkSignICDF[7*(quantOffset+signalType<<1):]
	for i := range (frameLength + 8) / 16 {
		m := used[i]
		if m == 0 {
			continue
		}
		sign := base[min((count[i]|shifts[i]<<5)&0x1f, 6)]
		out := (*[16]int32)(pulses[16*i:])
		for ; m != 0; m &= m - 1 {
			j := bits.TrailingZeros32(m) & 15
			out[j] = d.signed(out[j], sign)
		}
	}
}

// decodeShell splits the total pulses of a block of 16 samples, at least one,
// in halves down to single samples of out, which holds zeros (RFC 6716
// 4.2.7.8.3). It returns the samples that got pulses, one bit each.
func decodeShell(d *rangeDecoder, out *[16]int32, total int) (used uint32) {
	// The parts still to split, the next one last: each takes the one before
	// the other halves of those it came from, so five hold them all.
	type part struct{ at, level, total int }
	var stack [8]part
	stack[0] = part{0, 3, total}
	for n := 1; n > 0; {
		n--
		p := stack[n&7]
		table := shellTables[p.level&3]
		if p.total == 1 {
			// One pulse only goes one way at each level, and the parts without
			// it code nothing.
			at := p.at
			for level := p.level; level >= 0; level-- {
				at += d.second(shellTables[level&3][0]) << (level & 3)
			}
			out[at&15] = 1
			used |= 1 << (at & 15)
			continue
		}
		first := d.icdf(table[silkShellCodeTableOffsets[p.total]:], 8)
		rest := p.total - first
		if p.level == 0 {
			if first != 0 {
				out[p.at&15] = int32(first)
				used |= 1 << (p.at & 15)
			}
			if rest != 0 {
				out[(p.at+1)&15] = int32(rest)
				used |= 1 << ((p.at + 1) & 15)
			}
			continue
		}
		if rest != 0 {
			stack[n&7] = part{p.at + 1<<p.level, p.level - 1, rest}
			n++
		}
		if first != 0 {
			stack[n&7] = part{p.at, p.level - 1, first}
			n++
		}
	}
	return used
}

// shellTables are the split tables of parts of 2, 4, 8 and 16 samples.
var shellTables = [4][]uint8{
	silkShellCodeTable0[:], silkShellCodeTable1[:], silkShellCodeTable2[:], silkShellCodeTable3[:],
}

// lpcStep is the short term prediction of one sample, in Q10, from the order
// samples before hist[n].
// decodeParameters turns the indices into filter coefficients, gains and pitch.
func (c *silkChannel) decodeParameters(ctl *silkControl, coding int) {
	x := &c.ix
	// Gains (RFC 6716 4.2.7.4).
	for k := range c.nbSubfr {
		prev := int(c.lastGainIndex)
		if k == 0 && coding != codeConditionally {
			prev = max(int(x.gains[k]), prev-16)
		} else {
			t := int(x.gains[k]) - 4
			if threshold := 2*36 - 64 + prev; t > threshold {
				prev += t<<1 - threshold
			} else {
				prev += t
			}
		}
		prev = max(0, min(prev, 63))
		c.lastGainIndex = int8(prev)
		ctl.gains[k] = log2lin(min(smulwb(1907825, int32(prev))+2090, 3967))
	}

	cb := c.codebook()
	order := c.order
	var nlsf, nlsf0 [maxLPCOrder]int16
	cb.decode(nlsf[:], &x.nlsf)
	nlsfToLPC(ctl.pred[1][:order], nlsf[:order])
	if c.firstAfterReset {
		x.interp = 4
	}
	if x.interp < 4 {
		for i := range order {
			nlsf0[i] = int16(int32(c.prevNLSF[i]) + (int32(x.interp)*(int32(nlsf[i])-int32(c.prevNLSF[i])))>>2)
		}
		nlsfToLPC(ctl.pred[0][:order], nlsf0[:order])
	} else {
		ctl.pred[0] = ctl.pred[1]
	}
	c.prevNLSF = nlsf
	if c.lossCnt != 0 {
		bwExpand(ctl.pred[0][:order], 63570)
		bwExpand(ctl.pred[1][:order], 63570)
	}

	if x.signalType != typeVoiced {
		ctl.pitch = [4]int{}
		ctl.ltp = [4][ltpOrder]int16{}
		x.per = 0
		ctl.ltpScale = 0
		return
	}
	// Pitch lags (RFC 6716 4.2.7.6.1).
	minLag, maxLag := 2*c.fsKHz, 18*c.fsKHz
	lag := minLag + int(x.lag)
	for k := range c.nbSubfr {
		var off int8
		switch {
		case c.fsKHz == 8 && c.nbSubfr == 4:
			off = silkCBLagsStage2[k][x.contour]
		case c.fsKHz == 8:
			off = silkCBLagsStage210Ms[k][x.contour]
		case c.nbSubfr == 4:
			off = silkCBLagsStage3[k][x.contour]
		default:
			off = silkCBLagsStage310Ms[k][x.contour]
		}
		ctl.pitch[k] = max(minLag, min(lag+int(off), maxLag))
	}
	book := [3][]int8{silkLTPGainVq0[:], silkLTPGainVq1[:], silkLTPGainVq2[:]}[x.per]
	for k := range c.nbSubfr {
		for i := range ltpOrder {
			ctl.ltp[k][i] = int16(book[x.ltp[k]*ltpOrder+i]) << 7
		}
	}
	ctl.ltpScale = int32(silkLTPScalesTableQ14[x.ltpScale])
}

// lpcStep is the short term prediction of one sample, in Q10, from the order
// samples before hist[n].
func lpcStep(hist []int32, n int, a []int16) int32 {
	pred := int32(len(a) >> 1)
	past := hist[n-len(a) : n]
	for j, c := range a {
		pred = smlawb(pred, past[len(past)-1-j], int32(c))
	}
	return pred
}

// lpcSynthesis10 adds the prediction of order 10 to the residual res: h
// holds 10 past values in Q10 followed by room for one new value for each of
// res. Every product is truncated on its own.
//
// The sum runs from the oldest value to the newest, which is kept in a
// register, so that each sample waits as little as possible for the last one.
func lpcSynthesis10(h, res []int32, a []int16) {
	c := (*[10]int16)(a)
	h = h[:len(res)+10]
	last := h[9]
	for _, r := range res {
		if len(h) <= 10 {
			break // never taken: h is 10 longer than res
		}
		p := (*[11]int32)(h)
		pred := 5 +
			int32(int64(p[0])*int64(c[9])>>16) +
			int32(int64(p[1])*int64(c[8])>>16) +
			int32(int64(p[2])*int64(c[7])>>16) +
			int32(int64(p[3])*int64(c[6])>>16) +
			int32(int64(p[4])*int64(c[5])>>16) +
			int32(int64(p[5])*int64(c[4])>>16) +
			int32(int64(p[6])*int64(c[3])>>16) +
			int32(int64(p[7])*int64(c[2])>>16) +
			int32(int64(p[8])*int64(c[1])>>16) +
			int32(int64(last)*int64(c[0])>>16)
		last = r + pred<<4
		p[10] = last
		h = h[1:]
	}
}

// lpcSynthesis16 adds the prediction of order 16 to the residual res: h
// holds 16 past values in Q10 followed by room for one new value for each of
// res. Every product is truncated on its own.
//
// The sum runs from the oldest value to the newest, which is kept in a
// register, so that each sample waits as little as possible for the last one.
func lpcSynthesis16(h, res []int32, a []int16) {
	c := (*[16]int16)(a)
	h = h[:len(res)+16]
	last := h[15]
	for _, r := range res {
		if len(h) <= 16 {
			break // never taken: h is 16 longer than res
		}
		p := (*[17]int32)(h)
		pred := 8 +
			int32(int64(p[0])*int64(c[15])>>16) +
			int32(int64(p[1])*int64(c[14])>>16) +
			int32(int64(p[2])*int64(c[13])>>16) +
			int32(int64(p[3])*int64(c[12])>>16) +
			int32(int64(p[4])*int64(c[11])>>16) +
			int32(int64(p[5])*int64(c[10])>>16) +
			int32(int64(p[6])*int64(c[9])>>16) +
			int32(int64(p[7])*int64(c[8])>>16) +
			int32(int64(p[8])*int64(c[7])>>16) +
			int32(int64(p[9])*int64(c[6])>>16) +
			int32(int64(p[10])*int64(c[5])>>16) +
			int32(int64(p[11])*int64(c[4])>>16) +
			int32(int64(p[12])*int64(c[3])>>16) +
			int32(int64(p[13])*int64(c[2])>>16) +
			int32(int64(p[14])*int64(c[1])>>16) +
			int32(int64(last)*int64(c[0])>>16)
		last = r + pred<<4
		p[16] = last
		h = h[1:]
	}
}

// synthesize runs the long and short term synthesis filters over the
// excitation (RFC 6716 4.2.7.8.6 and 4.2.7.9).
func (c *silkChannel) synthesize(ctl *silkControl, out []int16, pulses *[maxFrameLength]int32) {
	x := &c.ix
	offset := int32(silkQuantizationOffsetsQ10[x.signalType>>1][x.quantOffset])
	seed := x.seed
	for i := range c.frameLength {
		seed = silkRand(seed)
		e := pulses[i] << 14
		// Move a pulse towards zero by 80, and negate by the random sign,
		// without branches, which would be hard to predict.
		towards := e>>31 | int32(uint32(-e)>>31)
		e += offset<<4 - towards*(80<<4)
		flip := seed >> 31
		e = e ^ flip - flip
		c.exc[i] = e
		seed += pulses[i]
	}

	var sLTP [maxFrameLength]int16
	var sLTPQ15 [2 * maxFrameLength]int32
	var res [maxSubframeLength]int32
	var lpc [maxSubframeLength + maxLPCOrder]int32
	copy(lpc[:], c.lpcMem[:])
	bufIdx := c.ltpMem
	lag := 0
	n := c.subfrLength
	order := c.order

	for k := range c.nbSubfr {
		a := ctl.pred[k>>1][:order]
		b := &ctl.ltp[k]
		signalType := x.signalType
		gainQ10 := ctl.gains[k] >> 6
		invGain := inverse32VarQ(ctl.gains[k], 47)
		gainAdj := int32(1 << 16)
		if ctl.gains[k] != c.prevGain {
			gainAdj = div32VarQ(c.prevGain, ctl.gains[k], 16)
			for i := range maxLPCOrder {
				lpc[i] = smulww(gainAdj, lpc[i])
			}
		}
		c.prevGain = ctl.gains[k]

		if c.lossCnt != 0 && c.prevSignalType == typeVoiced && x.signalType != typeVoiced && k < 2 {
			*b = [ltpOrder]int16{ltpOrder / 2: 4096}
			signalType = typeVoiced
			ctl.pitch[k] = c.lagPrev
		}

		if signalType == typeVoiced {
			lag = ctl.pitch[k]
			if k == 0 || k == 2 && x.interp < 4 {
				start := c.ltpMem - lag - order - ltpOrder/2
				if k == 2 {
					copy(c.outBuf[c.ltpMem:], out[:2*n])
				}
				m := c.ltpMem - start
				lpcAnalysis(sLTP[start:c.ltpMem], c.outBuf[start+k*n:start+k*n+m], a)
				if k == 0 {
					invGain = smulwb(invGain, ctl.ltpScale) << 2
				}
				for i := range lag + ltpOrder/2 {
					sLTPQ15[bufIdx-i-1] = smulwb(invGain, int32(sLTP[c.ltpMem-i-1]))
				}
			} else if gainAdj != 1<<16 {
				for i := range lag + ltpOrder/2 {
					sLTPQ15[bufIdx-i-1] = smulww(gainAdj, sLTPQ15[bufIdx-i-1])
				}
			}
		}

		exc := c.exc[k*n : k*n+n]
		if signalType == typeVoiced {
			// The five taps may include values this loop has written.
			from := bufIdx - lag - ltpOrder/2
			win := sLTPQ15[from : from+len(exc)+ltpOrder-1]
			for i, e := range exc {
				if len(win) < ltpOrder {
					break // never taken: win is ltpOrder-1 longer than exc
				}
				p := (*[ltpOrder]int32)(win)
				win = win[1:]
				pred := 2 + smulwb(p[4], int32(b[0])) + smulwb(p[3], int32(b[1])) + smulwb(p[2], int32(b[2])) +
					smulwb(p[1], int32(b[3])) + smulwb(p[0], int32(b[4]))
				res[i] = e + pred<<1
				sLTPQ15[bufIdx] = res[i] << 1
				bufIdx++
			}
		} else {
			copy(res[:n], exc)
		}

		if order == maxLPCOrder {
			lpcSynthesis16(lpc[:], res[:n], a)
		} else {
			lpcSynthesis10(lpc[maxLPCOrder-10:], res[:n], a)
		}
		xq := out[k*n:][:n]
		for i, v := range lpc[maxLPCOrder:][:len(xq)] {
			xq[i] = sat16(rshiftRound(smulww(v, gainQ10), 8))
		}
		copy(lpc[:maxLPCOrder], lpc[n:n+maxLPCOrder])
	}
	copy(c.lpcMem[:], lpc[:maxLPCOrder])
}

func (c *silkChannel) plcReset() {
	p := &c.plc
	p.pitchQ8 = int32(c.frameLength) << 7
	p.prevGain = [2]int32{1 << 16, 1 << 16}
	p.subfrLength = 20
	p.nbSubfr = 2
}

// plcUpdate remembers what concealment needs from a good frame.
func (c *silkChannel) plcUpdate(ctl *silkControl) {
	p := &c.plc
	c.prevSignalType = c.ix.signalType
	best := int32(0)
	if c.ix.signalType == typeVoiced {
		for j := 0; j*c.subfrLength < ctl.pitch[c.nbSubfr-1] && j < c.nbSubfr; j++ {
			k := c.nbSubfr - 1 - j
			gain := int32(0)
			for _, v := range ctl.ltp[k] {
				gain += int32(v)
			}
			if gain > best {
				best = gain
				p.pitchQ8 = int32(ctl.pitch[k]) << 8
			}
		}
		p.ltp = [ltpOrder]int16{ltpOrder / 2: int16(best)}
		const least, most = 11469, 15565
		if best < least {
			scale := int32(least<<10) / max(best, 1)
			p.ltp[2] = int16(smulbb(int32(p.ltp[2]), scale) >> 10)
		} else if best > most {
			scale := int32(most<<14) / max(best, 1)
			p.ltp[2] = int16(smulbb(int32(p.ltp[2]), scale) >> 14)
		}
	} else {
		p.pitchQ8 = smulbb(int32(c.fsKHz), 18) << 8
		p.ltp = [ltpOrder]int16{}
	}
	copy(p.prevLPC[:c.order], ctl.pred[1][:c.order])
	p.prevLTPScale = ctl.ltpScale
	p.prevGain = [2]int32{ctl.gains[c.nbSubfr-2], ctl.gains[c.nbSubfr-1]}
	p.subfrLength, p.nbSubfr = c.subfrLength, c.nbSubfr
}

// conceal makes up a lost frame (RFC 6716 4.4).
func (c *silkChannel) conceal(ctl *silkControl, out []int16) {
	p := &c.plc
	if c.firstAfterReset {
		p.prevLPC = [maxLPCOrder]int16{}
	}
	var excBuf [2 * maxSubframeLength]int16
	for k := range 2 {
		gain := p.prevGain[k] >> 6
		for i := range p.subfrLength {
			excBuf[k*p.subfrLength+i] = sat16(smulww(c.exc[i+(k+p.nbSubfr-2)*p.subfrLength], gain) >> 8)
		}
	}
	e1, s1 := sumSqrShift(excBuf[:p.subfrLength])
	e2, s2 := sumSqrShift(excBuf[p.subfrLength : 2*p.subfrLength])
	var rnd []int32
	if e1>>s2 < e2>>s1 {
		rnd = c.exc[max(0, (p.nbSubfr-1)*p.subfrLength-128):]
	} else {
		rnd = c.exc[max(0, p.nbSubfr*p.subfrLength-128):]
	}

	b := &p.ltp
	randScale := p.randScale
	att := min(1, c.lossCnt)
	harmGain := [2]int32{32440, 31130}[att]
	randGain := [2]int32{32440, 29491}[att]
	if c.prevSignalType == typeVoiced {
		randGain = [2]int32{31130, 26214}[att]
	}
	order := c.order
	bwExpand(p.prevLPC[:order], 64881)
	a := p.prevLPC
	if c.lossCnt == 0 {
		randScale = 1 << 14
		if c.prevSignalType == typeVoiced {
			for _, v := range b {
				randScale -= v
			}
			randScale = max(3277, randScale)
			randScale = int16(smulbb(int32(randScale), p.prevLTPScale) >> 14)
		} else {
			down := min(int32(1<<30>>3), inversePredGain(p.prevLPC[:order]))
			down = max(int32(1<<30>>8), down) << 3
			randGain = smulwb(down, randGain) >> 14
		}
	}
	seed := p.seed
	lag := int(rshiftRound(p.pitchQ8, 8))
	bufIdx := c.ltpMem

	var sLTP [maxFrameLength]int16
	var sLTPQ14 [2 * maxFrameLength]int32
	idx := c.ltpMem - lag - order - ltpOrder/2
	if idx < 0 {
		idx = 0 // unreachable: the lag is at most 18 ms of the 20 kept
	}
	lpcAnalysis(sLTP[idx:c.ltpMem], c.outBuf[idx:c.ltpMem], a[:order])
	invGain := min(inverse32VarQ(p.prevGain[1], 46), (1<<31-1)>>1)
	for i := idx + order; i < c.ltpMem; i++ {
		sLTPQ14[i] = smulwb(invGain, int32(sLTP[i]))
	}
	for range c.nbSubfr {
		at := bufIdx - lag + ltpOrder/2
		for i := range c.subfrLength {
			pred := int32(2)
			for j := range ltpOrder {
				pred = smlawb(pred, sLTPQ14[at+i-j], int32(b[j]))
			}
			seed = silkRand(seed)
			r := int(seed>>25) & 127
			sLTPQ14[bufIdx] = smlawb(pred, rnd[r], int32(randScale)) << 2
			bufIdx++
		}
		for j := range b {
			b[j] = int16(smulbb(harmGain, int32(b[j])) >> 15)
		}
		randScale = int16(smulbb(int32(randScale), randGain) >> 15)
		p.pitchQ8 = smlawb(p.pitchQ8, p.pitchQ8, 655)
		p.pitchQ8 = min(p.pitchQ8, smulbb(18, int32(c.fsKHz))<<8)
		lag = int(rshiftRound(p.pitchQ8, 8))
	}

	lpc := sLTPQ14[c.ltpMem-maxLPCOrder:]
	copy(lpc, c.lpcMem[:])
	gain := p.prevGain[1] >> 6
	for i := range c.frameLength {
		pred := lpcStep(lpc, maxLPCOrder+i, a[:order])
		lpc[maxLPCOrder+i] += pred << 4
		out[i] = sat16(rshiftRound(smulww(lpc[maxLPCOrder+i], gain), 8))
	}
	copy(c.lpcMem[:], lpc[c.frameLength:c.frameLength+maxLPCOrder])
	p.seed = seed
	p.randScale = randScale
	for i := range ctl.pitch {
		ctl.pitch[i] = lag
	}
}

// glue fades in the first good frame after a loss, if it is louder than the
// concealment was.
func (c *silkChannel) glue(frame []int16) {
	p := &c.plc
	if c.lossCnt != 0 {
		p.concEnergy, p.concShift = sumSqrShift(frame)
		p.lastLost = true
		return
	}
	if !p.lastLost {
		return
	}
	p.lastLost = false
	energy, shift := sumSqrShift(frame)
	if shift > p.concShift {
		p.concEnergy >>= shift - p.concShift
	} else if shift < p.concShift {
		energy >>= p.concShift - shift
	}
	if energy <= p.concEnergy {
		return
	}
	lz := clz32(p.concEnergy) - 1
	p.concEnergy <<= lz
	energy >>= max(24-lz, 0)
	frac := p.concEnergy / max(energy, 1)
	gain := sqrtApprox(frac) << 4
	slope := ((1<<16 - gain) / int32(len(frame))) << 2
	for i, v := range frame {
		frame[i] = int16(smulwb(gain, int32(v)))
		gain += slope
		if gain > 1<<16 {
			break
		}
	}
}

func (c *silkChannel) cngReset() {
	n := &c.cng
	var acc int32
	if c.order > 0 {
		step := int32(32767 / (c.order + 1))
		for i := range c.order {
			acc += step
			n.nlsf[i] = int16(acc)
		}
	}
	n.gain = 0
	n.seed = 3176576
}

// comfortNoise tracks the background noise and adds it to concealed frames.
func (c *silkChannel) comfortNoise(ctl *silkControl, frame []int16) {
	n := &c.cng
	if c.fsKHz != n.fsKHz {
		c.cngReset()
		n.fsKHz = c.fsKHz
	}
	order := c.order
	if c.lossCnt == 0 && c.prevSignalType == typeNoVoice {
		for i := range order {
			n.nlsf[i] += int16(smulwb(int32(c.prevNLSF[i])-int32(n.nlsf[i]), 16348))
		}
		loudest, at := int32(0), 0
		for i := range c.nbSubfr {
			if ctl.gains[i] > loudest {
				loudest, at = ctl.gains[i], i
			}
		}
		l := c.subfrLength
		copy(n.exc[l:c.nbSubfr*l], n.exc[:(c.nbSubfr-1)*l])
		copy(n.exc[:l], c.exc[at*l:(at+1)*l])
		for i := range c.nbSubfr {
			n.gain += smulwb(ctl.gains[i]-n.gain, 4634)
		}
	}
	if c.lossCnt == 0 {
		clear(n.synth[:order])
		return
	}
	var sig [maxFrameLength + maxLPCOrder]int32
	length := len(frame)
	mask := 255
	for mask > length {
		mask >>= 1
	}
	seed := n.seed
	for i := range length {
		seed = silkRand(seed)
		sig[maxLPCOrder+i] = int32(sat16(smulww(n.exc[int(seed>>24)&mask], n.gain>>4)))
	}
	n.seed = seed
	var a [maxLPCOrder]int16
	nlsfToLPC(a[:order], n.nlsf[:order])
	copy(sig[:maxLPCOrder], n.synth[:])
	for i := range length {
		sum := lpcStep(sig[:], maxLPCOrder+i, a[:order])
		sig[maxLPCOrder+i] += sum << 4
		frame[i] = sat16(int32(frame[i]) + rshiftRound(sum, 6))
	}
	copy(n.synth[:], sig[length:length+maxLPCOrder])
}

// decodeFrame decodes, or conceals when lost, one SILK frame into out.
func (c *silkChannel) decodeFrame(d *rangeDecoder, out []int16, lost bool, coding int) int {
	n := c.frameLength
	out = out[:n]
	var ctl silkControl
	if c.fsKHz != c.plc.fsKHz {
		c.plcReset()
		c.plc.fsKHz = c.fsKHz
	}
	if !lost {
		var pulses [maxFrameLength]int32
		c.decodeIndices(d, c.vad[c.framesDecoded], coding)
		decodePulses(d, &pulses, c.ix.signalType, c.ix.quantOffset, n)
		c.decodeParameters(&ctl, coding)
		c.synthesize(&ctl, out, &pulses)
		c.plcUpdate(&ctl)
		c.lossCnt = 0
		c.prevSignalType = c.ix.signalType
		c.firstAfterReset = false
	} else {
		c.conceal(&ctl, out)
		c.lossCnt++
	}
	mv := c.ltpMem - n
	copy(c.outBuf[:mv], c.outBuf[n:n+mv])
	copy(c.outBuf[mv:c.ltpMem], out)
	c.glue(out)
	c.comfortNoise(&ctl, out)
	c.lagPrev = ctl.pitch[c.nbSubfr-1]
	return n
}
