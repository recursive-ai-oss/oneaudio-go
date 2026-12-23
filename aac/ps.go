package aac

// Parametric stereo, the baseline tools: interchannel intensity and coherence
// in 20 bands, without the phase parameters (TS 26.410; ISO/IEC 14496-3,
// 8.6.4).

import "math"

const (
	hybridBands = 10 // the sub-bands the three lowest QMF bands split into
	hybridQMF   = 3
	psGroups    = 22
	psBins      = 20
	allpassTop  = 23 // QMF bands below this are all-pass filtered, the rest delayed
	longDelays  = 12 // delayed bands with the long delay
	longDelay   = 14
	links       = 3
)

var (
	// The first hybridBands+1 entries index sub-bands, the rest are QMF band
	// edges.
	psEdges = [psGroups + 1]int{4, 5, 0, 1, 2, 3, 7, 6, 8, 9, 3, 4, 5, 6, 7, 8, 9, 11, 14, 18, 23, 35, 64}
	psBin   = [psGroups]int{1, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19}

	linkDelay = [links]int{3, 4, 5}
	linkGain  = [links]float32{0.651439057531056, 0.564718122007759, 0.489541659556953}

	// The complex filters of the eight-band split.
	eightBand = func() (f [8][13]complex64) {
		for q := range f {
			for m := range f[q] {
				s, c := math.Sincos(2 * math.Pi / 8 * (float64(q) + 0.5) * float64(6-m))
				g := math.Abs(float64(psEightBandFilter[m]))
				f[q][m] = complex(float32(g*c), float32(g*s))
			}
		}
		return f
	}()
)

// The phase rotations of the all-pass chains, as complex numbers: per QMF band
// and per sub-band, the delay's and then each link's.
var (
	psBandPhase, psBandLinks       = phaseTables(psPhaseRe[:], psPhaseIm[:], [links][]float32{psLinkRe[0][:], psLinkRe[1][:], psLinkRe[2][:]}, [links][]float32{psLinkIm[0][:], psLinkIm[1][:], psLinkIm[2][:]})
	psSubBandPhase, psSubBandLinks = phaseTables(psSubPhaseRe[:], psSubPhaseIm[:], [links][]float32{psSubLinkRe[0][:], psSubLinkRe[1][:], psSubLinkRe[2][:]}, [links][]float32{psSubLinkIm[0][:], psSubLinkIm[1][:], psSubLinkIm[2][:]})
)

func phaseTables(re, im []float32, linkRe, linkIm [links][]float32) (delay []complex64, chain [][links]complex64) {
	delay, chain = make([]complex64, len(re)), make([][links]complex64, len(re))
	for k := range re {
		delay[k] = complex(re[k], im[k])
		for m := range links {
			chain[k][m] = complex(linkRe[m][k], linkIm[m][k])
		}
	}
	return delay, chain
}

// decorrelator is the all-pass chain of one band.
type decorrelator struct {
	pre    [2]complex64 // a delay of two slots
	serial [links][5]complex64
}

func (a *decorrelator) filter(v, phase complex64, linkPhase *[links]complex64, decay float32, at *[links]int, pre int) complex64 {
	a.pre[pre], v = v, times(a.pre[pre], phase)
	for m := range links {
		held := a.serial[m][at[m]]
		g := decay * linkGain[m]
		out := times(held, linkPhase[m]) - scaled(v, g)
		a.serial[m][at[m]] = v + scaled(out, g)
		v = out
	}
	return v
}

type psDecoder struct {
	// The frame's parameters.
	prevIID, prevICC [34]int8
	iid, icc         [maxPSEnvelopes + 1][34]int8
	nEnv             int
	borders          [maxPSEnvelopes + 2]int
	fine             bool
	iidMode, iccMode int
	env              int // the next envelope to start

	// Filter states.
	hybrid  [hybridQMF][13]complex64 // the last inputs of the split bands
	sub     [hybridBands]decorrelator
	qmf     [allpassTop - hybridQMF]decorrelator
	delay   [synthesisBands - allpassTop][longDelay]complex64
	delayAt [synthesisBands - allpassTop]int
	preAt   int
	linkAt  [links]int

	peak, smoothed, difference [psBins]float32

	// The rotation: its value, step and target per group.
	h, step, next [psGroups][4]float32

	usb, lastUsb int
	left, right  [hybridBands]complex64
	other        slot // the right channel of the slot in work
}

func (p *psDecoder) reset() {
	*p = psDecoder{}
	for g := range p.next {
		p.next[g] = [4]float32{1, 1, 0, 0}
	}
}

// decode undoes the delta coding of a frame's parameters and lays out its
// envelopes. d is nil if the frame has none, which keeps the last ones.
func (p *psDecoder) decode(d *psData) {
	p.env = 0
	p.other = slot{}
	bins := [3]int{10, 20, 34}
	nEnv := 0
	if d != nil {
		p.fine, p.iidMode, p.iccMode = d.fine, d.iidMode, d.iccMode
		nEnv = d.nEnv
		steps := int8(7)
		if d.fine {
			steps = 15
		}
		previousIID, previousICC := &p.prevIID, &p.prevICC
		for e := range nEnv {
			integrate(&p.iid[e], &d.iid[e], previousIID, d.enableIID, d.iidTime[e], bins[d.iidMode], -steps, steps)
			integrate(&p.icc[e], &d.icc[e], previousICC, d.enableICC, d.iccTime[e], bins[d.iccMode], 0, 7)
			previousIID, previousICC = &p.iid[e], &p.icc[e]
		}
	}
	// A change of quantisation can leave values of the other range behind.
	limit := int8(7)
	if p.fine {
		limit = 15
	}
	if nEnv == 0 {
		nEnv = 1
		p.iid[0], p.icc[0] = p.prevIID, p.prevICC
		if d != nil && !d.enableIID {
			p.iid[0] = [34]int8{}
		}
		if d != nil && !d.enableICC {
			p.icc[0] = [34]int8{}
		}
	}
	p.prevIID, p.prevICC = p.iid[nEnv-1], p.icc[nEnv-1]

	p.borders = [maxPSEnvelopes + 2]int{}
	if d == nil || !d.varBorders {
		for e := 1; e <= nEnv; e++ {
			p.borders[e] = e * qmfSlots / nEnv
		}
	} else {
		copy(p.borders[1:], d.borders[1:nEnv+1])
		if p.borders[nEnv] < qmfSlots {
			p.iid[nEnv], p.icc[nEnv] = p.iid[nEnv-1], p.icc[nEnv-1]
			nEnv++
			p.borders[nEnv] = qmfSlots
		}
		for e := 1; e < nEnv; e++ {
			p.borders[e] = max(min(p.borders[e], qmfSlots-nEnv+e), p.borders[e-1]+1)
		}
	}
	p.nEnv = nEnv
	for e := range nEnv {
		if p.iidMode == 2 {
			to20(&p.iid[e])
		}
		if p.iccMode == 2 {
			to20(&p.icc[e])
		}
		for b := range psBins {
			p.iid[e][b] = min(max(p.iid[e][b], -limit), limit)
			p.icc[e][b] = min(max(p.icc[e][b], 0), 7)
		}
	}
}

// integrate decodes n delta coded parameters. Ten parameters spread over twice
// as many.
func integrate(out, delta, previous *[34]int8, enabled, inTime bool, n int, lowest, highest int8) {
	stride := 1
	if n == 10 {
		stride = 2
	}
	var v [34]int8
	if enabled {
		sum := 0
		for i := range n {
			switch {
			case inTime:
				sum = int(previous[i*stride]) + int(delta[i])
			default:
				sum += int(delta[i])
			}
			sum = min(max(sum, int(lowest)), int(highest))
			v[i] = int8(sum)
		}
	}
	if stride == 2 {
		for i := 2*n - 1; i > 0; i-- {
			v[i] = v[i/2]
		}
	}
	*out = v
}

// to20 maps 34 parameters to 20.
func to20(v *[34]int8) {
	a := func(i int) int { return int(v[i]) }
	m := [20]int{
		(2*a(0) + a(1)) / 3, (a(1) + 2*a(2)) / 3, (2*a(3) + a(4)) / 3, (a(4) + 2*a(5)) / 3,
		(a(6) + a(7)) / 2, (a(8) + a(9)) / 2, a(10), a(11),
		(a(12) + a(13)) / 2, (a(14) + a(15)) / 2, a(16), a(17), a(18), a(19),
		(a(20) + a(21)) / 2, (a(22) + a(23)) / 2, (a(24) + a(25)) / 2, (a(26) + a(27)) / 2,
		(a(28) + a(29) + a(30) + a(31)) / 4, (a(32) + a(33)) / 2,
	}
	for i, x := range m {
		v[i] = int8(x)
	}
}

// startEnvelope sets the rotation towards the envelope's parameters.
func (p *psDecoder) startEnvelope(e, usb int) {
	if e == 0 {
		p.lastUsb, p.usb = p.usb, usb
		// Bands that come into use start from silence.
		if p.lastUsb != 0 {
			for band := max(p.lastUsb, hybridQMF); band < p.usb; band++ {
				if band < allpassTop {
					p.qmf[band-hybridQMF] = decorrelator{}
				} else {
					p.delay[band-allpassTop] = [longDelay]complex64{}
				}
			}
		}
	}
	scales, steps := psScales[:], 7
	if p.fine {
		scales, steps = psScalesFine[:], 15
	}
	length := float32(p.borders[e+1] - p.borders[e])
	for g := range psGroups {
		bin := psBin[g]
		iid := int(p.iid[e][bin])
		right, left := float64(scales[steps+iid]), float64(scales[steps-iid])
		alpha := float64(psAlphas[p.icc[e][bin]])
		beta := alpha * (right - left) / math.Sqrt2
		target := [4]float32{
			float32(left * math.Cos(beta+alpha)), float32(right * math.Cos(beta-alpha)),
			float32(left * math.Sin(beta+alpha)), float32(right * math.Sin(beta-alpha)),
		}
		p.h[g] = p.next[g]
		for i := range target {
			p.step[g][i] = (target[i] - p.h[g][i]) / length
		}
		p.next[g] = target
	}
}

// process turns the mono slot i of x into the two channels: x[i] becomes the
// left one and p.other the right one. The slots after i give the split bands'
// filters their look-ahead. usb is the band after the last one in use.
func (p *psDecoder) process(x *[slotCount]slot, i, usb int) {
	if p.env < p.nEnv && i == p.borders[p.env] {
		p.startEnvelope(p.env, usb)
		p.env++
	}
	usb = p.usb
	mono, other := &x[i], &p.other

	// The hybrid analysis filters, centred six slots ahead.
	for b := range p.hybrid {
		w := &p.hybrid[b]
		copy(w[:], w[1:])
		w[12] = x[i+6][b]
	}
	var eight [8]complex64
	for q := range eight {
		var re, im float32
		for m, f := range &eightBand[q] {
			v := p.hybrid[0][m]
			re += real(v)*real(f) - imag(v)*imag(f)
			im += real(v)*imag(f) + imag(v)*real(f)
		}
		eight[q] = complex(re, im)
	}
	p.left = [hybridBands]complex64{eight[0], eight[1], eight[2] + eight[5], eight[3] + eight[4], eight[6], eight[7]}
	for b := 1; b < hybridQMF; b++ {
		w := &p.hybrid[b]
		centre := scaled(w[6], 0.5)
		var side complex64
		for n, c := range psTwoBandFilter {
			side += scaled(w[2*n+1], float32(c))
		}
		p.left[4+2*b], p.left[5+2*b] = centre+side, centre-side
	}

	// Transients are detected from the power in each parameter band, and damp
	// the decorrelated signal.
	var power [psBins]float32
	for g := range psGroups {
		if g < hybridBands {
			power[psBin[g]] += energy(p.left[psEdges[g]])
			continue
		}
		for band := psEdges[g]; band < min(usb, psEdges[g+1]); band++ {
			power[psBin[g]] += energy(mono[band])
		}
	}
	var damp [psBins]float32
	for b, v := range power {
		p.peak[b] = max(p.peak[b]*0.765928338364649, v)
		p.difference[b] += (p.peak[b] - v - p.difference[b]) * 0.25
		p.smoothed[b] += (v - p.smoothed[b]) * 0.25
		damp[b] = 1
		if d := 1.5 * p.difference[b]; d > p.smoothed[b] {
			damp[b] = p.smoothed[b] / d
		}
	}

	for g := range psGroups {
		ratio := damp[psBin[g]]
		if g < hybridBands {
			k := psEdges[g]
			v := p.sub[k].filter(p.left[k], psSubBandPhase[k], &psSubBandLinks[k], 1, &p.linkAt, p.preAt)
			p.right[k] = scaled(v, ratio)
			continue
		}
		for band := psEdges[g]; band < min(usb, psEdges[g+1]); band++ {
			var v complex64
			if band >= allpassTop {
				n := band - allpassTop
				length := 1
				if n < longDelays {
					length = longDelay
				}
				at := p.delayAt[n]
				v, p.delay[n][at] = p.delay[n][at], mono[band]
				p.delayAt[n] = (at + 1) % length
			} else {
				k := band - hybridQMF
				decay := float32(1)
				if band > hybridQMF {
					decay = 1.15 - 0.05*float32(band)
				}
				v = p.qmf[k].filter(mono[band], psBandPhase[k], &psBandLinks[k], decay, &p.linkAt, p.preAt)
			}
			other[band] = scaled(v, ratio)
		}
	}
	p.preAt ^= 1
	for m := range p.linkAt {
		p.linkAt[m] = (p.linkAt[m] + 1) % linkDelay[m]
	}

	// Mix the mono and decorrelated signals.
	for g := range psGroups {
		h := &p.h[g]
		for i := range h {
			h[i] += p.step[g][i]
		}
		h11, h12, h21, h22 := h[0], h[1], h[2], h[3]
		if g < hybridBands {
			k := psEdges[g]
			s, d := p.left[k], p.right[k]
			p.left[k], p.right[k] = scaled(s, h11)+scaled(d, h21), scaled(s, h12)+scaled(d, h22)
			continue
		}
		for band := psEdges[g]; band < min(usb, psEdges[g+1]); band++ {
			s, d := mono[band], other[band]
			mono[band], other[band] = scaled(s, h11)+scaled(d, h21), scaled(s, h12)+scaled(d, h22)
		}
	}

	// The hybrid synthesis is a sum.
	at := 0
	for b, n := range [hybridQMF]int{6, 2, 2} {
		var l, r complex64
		for k := at; k < at+n; k++ {
			l += p.left[k]
			r += p.right[k]
		}
		mono[b], other[b] = l, r
		at += n
	}
}
