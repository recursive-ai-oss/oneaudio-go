package aac

// From quantised values to time samples: inverse quantisation, the joint stereo
// tools, perceptual noise substitution, temporal noise shaping and the
// filterbank (TS 26.410 and ISO/IEC 14496-3, 4.6).

import (
	"math"

	"recursiveai.org/go/oneaudio/internal/dsp"
)

// pow43 holds n^(4/3).
var pow43 = func() (t [8192]float32) {
	for i := range t {
		t[i] = float32(math.Pow(float64(i), 4.0/3))
	}
	return t
}()

// power2 returns 2^(e/4).
func power2(e int) float32 {
	return float32(math.Ldexp(quarter[e&3], e>>2))
}

var quarter = [4]float64{1, math.Pow(2, 0.25), math.Sqrt2, math.Pow(2, 0.75)}

// The reflection coefficients of TNS, sin(i*pi/(2^res - 1)) for i >= 0 and
// sin(i*pi/(2^res + 1)) for i < 0, indexed by i + 2^(res-1).
var tnsCoefficients = func() (t [2][]float32) {
	for r := range t {
		res := r + 3
		for i := -1 << (res - 1); i < 1<<(res-1); i++ {
			d := float64(int(1)<<res - 1)
			if i < 0 {
				d += 2
			}
			t[r] = append(t[r], float32(math.Sin(float64(i)*math.Pi/d)))
		}
	}
	return t
}()

// The number of bands TNS may reach, by sampling frequency index from 48 kHz,
// for long and short windows.
var tnsMaxBands = [13][2]int{
	3: {40, 14}, 4: {42, 14}, 5: {51, 14}, 6: {46, 14}, 7: {46, 14},
	8: {42, 14}, 9: {42, 14}, 10: {42, 14}, 11: {39, 14},
}

var sfbBands = [13]struct{ long, short []uint16 }{
	3:  {sfb48_1024, sfb48_128},
	4:  {sfb48_1024, sfb48_128},
	5:  {sfb32_1024, sfb48_128},
	6:  {sfb24_1024, sfb24_128},
	7:  {sfb24_1024, sfb24_128},
	8:  {sfb16_1024, sfb16_128},
	9:  {sfb16_1024, sfb16_128},
	10: {sfb16_1024, sfb16_128},
	11: {sfb8_1024, sfb8_128},
}

var (
	longTransform  = dsp.NewIMDCT(frameSize, 1.0/frameSize)
	longCosine     = dsp.NewDCT4(frameSize, 1.0/frameSize)
	shortTransform = dsp.NewIMDCT(shortSize, 1.0/shortSize)

	// The rising halves of the windows, by window_shape: sine, then
	// Kaiser-Bessel derived.
	longWindows  = [2][]float32{sineWindow(frameSize), kbdWindow(frameSize, 4)}
	shortWindows = [2][]float32{sineWindow(shortSize), kbdWindow(shortSize, 6)}
)

func sineWindow(n int) []float32 {
	w := make([]float32, n)
	for i := range w {
		w[i] = float32(math.Sin(math.Pi / float64(2*n) * (float64(i) + 0.5)))
	}
	return w
}

func kbdWindow(n int, alpha float64) []float32 {
	bessel := func(x float64) float64 {
		sum, term := 1.0, 1.0
		for k := 1; term > sum*1e-18; k++ {
			term *= x * x / float64(4*k*k)
			sum += term
		}
		return sum
	}
	kaiser := make([]float64, n+1)
	total := 0.0
	for i := range kaiser {
		x := float64(2*i)/float64(n) - 1
		kaiser[i] = bessel(math.Pi * alpha * math.Sqrt(1-x*x))
		total += kaiser[i]
	}
	w := make([]float32, n)
	sum := 0.0
	for i := range w {
		sum += kaiser[i]
		w[i] = float32(math.Sqrt(sum / total))
	}
	return w
}

// dequantize turns the quantised values into the spectrum.
func (c *channel) dequantize() {
	clear(c.spec[:])
	info := &c.info
	window := 0
	for g := range info.groups {
		for b := range info.maxSfb {
			i := g*info.maxSfb + b
			if book := c.book[i]; book == zeroBook || book > escapeBook {
				continue
			}
			gain := power2(int(c.scale[i]) - 100)
			from, to := int(info.offsets[b]), int(info.offsets[b+1])
			for w := window; w < window+info.groupLen[g]; w++ {
				scaleBand(c.spec[w*shortSize+from:w*shortSize+to], c.quant[w*shortSize+from:w*shortSize+to], gain)
			}
		}
		window += info.groupLen[g]
	}
	// Pulses can land above max_sfb, where no scalefactor applies; those values
	// stay zero.
}

// scaleBand sets x to sign(q) * |q|^(4/3) * gain.
func scaleBand(x []float32, q []int32, gain float32) {
	x = x[:len(q)]
	for k, v := range q {
		sign := v >> 31
		n := uint32((v ^ sign) - sign)
		var m float32
		if n < uint32(len(pow43)) {
			m = pow43[n&uint32(len(pow43)-1)]
		} else {
			m = float32(math.Pow(float64(n), 4.0/3))
		}
		x[k] = math.Float32frombits(math.Float32bits(m)^uint32(v)&(1<<31)) * gain
	}
}

// noise fills one band of one window with noise of energy 2^(e/2), advancing
// the generator.
func noise(x []float32, e int, state *uint32) {
	s := *state
	energy := 0.0
	for i := range x {
		// Marsaglia's 32-bit xorshift ("Xorshift RNGs", 2003).
		s ^= s << 13
		s ^= s >> 17
		s ^= s << 5
		v := float32(int32(s) >> 8)
		x[i] = v
		energy += float64(v) * float64(v)
	}
	*state = s
	if energy == 0 {
		return
	}
	g := power2(e) * float32(1/math.Sqrt(energy))
	for i := range x {
		x[i] *= g
	}
}

// substituteNoise applies PNS to the channels of the block. A band of a channel
// pair that uses noise in both channels and has its ms_used flag set gets the
// same noise in both.
func (d *Decoder) substituteNoise() {
	var seeds [8 * 16]uint32 // the generator's state for each window and band of the left channel
	for n := range d.config.Channels {
		c := &d.ch[n]
		info := &c.info
		window := 0
		for g := range info.groups {
			for w := window; w < window+info.groupLen[g]; w++ {
				for b := range info.maxSfb {
					i := g*info.maxSfb + b
					if c.book[i] != noiseBook {
						continue
					}
					x := c.spec[w*shortSize+int(info.offsets[b]) : w*shortSize+int(info.offsets[b+1])]
					correlated := d.commonWindow && d.msPresent != 0 && d.msUsed[i] && d.ch[0].book[i] == noiseBook
					// Long blocks have one window, so w*16+b stays in range.
					k := (w*16 + b) % len(seeds)
					if correlated && n == 1 {
						seed := seeds[k]
						noise(x, int(c.scale[i]), &seed)
						continue
					}
					if n == 0 {
						seeds[k] = d.random
					}
					noise(x, int(c.scale[i]), &d.random)
				}
			}
			window += info.groupLen[g]
		}
	}
}

// jointStereo applies M/S and intensity stereo to a channel pair with a common
// window.
func (d *Decoder) jointStereo() {
	left, right := &d.ch[0], &d.ch[1]
	info := &right.info
	window := 0
	for g := range info.groups {
		for b := range info.maxSfb {
			i := g*info.maxSfb + b
			ms := d.msPresent != 0 && d.msUsed[i]
			book := right.book[i]
			intensity := book == intensityBook || book == intensityBook2
			if !intensity && (!ms || book == noiseBook || left.book[i] == noiseBook) {
				continue
			}
			var gain float32
			if intensity {
				gain = power2(-int(right.scale[i]))
				if (book == intensityBook2) != (d.msPresent == 1 && d.msUsed[i]) {
					gain = -gain
				}
			}
			from, to := int(info.offsets[b]), int(info.offsets[b+1])
			for w := window; w < window+info.groupLen[g]; w++ {
				l := left.spec[w*shortSize+from : w*shortSize+to]
				r := right.spec[w*shortSize+from : w*shortSize+to]
				r = r[:len(l)]
				if intensity {
					for k, x := range l {
						r[k] = x * gain
					}
				} else {
					for k, x := range l {
						y := r[k]
						l[k], r[k] = x+y, x-y
					}
				}
			}
		}
		window += info.groupLen[g]
	}
}

// shapeNoise runs the TNS synthesis filters over the spectrum.
func (d *Decoder) shapeNoise(c *channel) {
	info := &c.info
	bands := len(info.offsets) - 1
	windows, limit := 1, tnsMaxBands[d.rateIndex][0]
	if info.sequence == eightShort {
		windows, limit = 8, tnsMaxBands[d.rateIndex][1]
	}
	limit = min(limit, info.maxSfb)
	for w := range windows {
		t := &c.filter[w]
		bottom := bands
		for i := range t.n {
			f := &t.filters[i]
			top := bottom
			bottom = max(top-f.length, 0)
			if f.order == 0 {
				continue
			}
			from, to := int(info.offsets[min(bottom, limit)]), int(info.offsets[min(top, limit)])
			if from >= to {
				continue
			}
			// Reflection coefficients to the direct form.
			var a, prev [12]float32
			for m := range f.order {
				k := f.coef[m]
				prev = a
				for j := range m {
					a[j] = prev[j] + k*prev[m-1-j]
				}
				a[m] = k
			}
			x := c.spec[w*shortSize+from : w*shortSize+to]
			var state [12]float32 // past outputs, the latest first
			for n := range x {
				j := n
				if f.downward {
					j = len(x) - 1 - n
				}
				y := x[j]
				for m := range f.order {
					y -= a[m] * state[m]
				}
				copy(state[1:f.order], state[:f.order-1])
				state[0] = y
				x[j] = y
			}
		}
	}
}

// overlapAdd is the long window sequence, from the cosine transform u of the
// spectrum: of the 2M samples of the inverse MDCT, n < M/2 are u[n+M/2], the
// next M are -u[3M/2-1-n] and the rest -u[n-3M/2]. The first M, under the
// rising window, are added to what the last block left, and the others, under
// the falling one, are left for the next.
func overlapAdd(out, overlap, u *[frameSize]float32, rise, fall []float32) {
	const h = frameSize / 2
	u0, u1 := (*[h]float32)(u[:h]), (*[h]float32)(u[h:])
	o0, o1 := (*[h]float32)(out[:h]), (*[h]float32)(out[h:])
	v0, v1 := (*[h]float32)(overlap[:h]), (*[h]float32)(overlap[h:])
	r0, r1 := (*[h]float32)(rise[:h]), (*[h]float32)(rise[h:])
	f0, f1 := (*[h]float32)(fall[:h]), (*[h]float32)(fall[h:])
	for j := range h {
		k := (h - 1 - j) & (h - 1) // h-1-j, and no bounds check
		o0[j] = v0[j] + u1[j]*r0[j]
		o1[j] = v1[j] - u1[k]*r1[j]
		v0[j] = -u0[k] * f1[k]
		v1[j] = -u0[j] * f0[k]
	}
}

// filterbank turns the spectrum of c of c into its next frameSize time samples.
func (d *Decoder) filterbank(c *channel) {
	info := &c.info
	out := &c.time
	long, short := longWindows[info.shape], shortWindows[info.shape]
	const flat = (frameSize - shortSize) / 2 // 448

	if info.sequence == eightShort {
		z := &d.window
		clear(z[:])
		var y [2 * shortSize]float32
		rise := shortWindows[c.prevShape]
		for w := range 8 {
			shortTransform.Transform(y[:], c.spec[w*shortSize:], d.work[:])
			at := z[flat+w*shortSize:][:2*shortSize]
			for i := range shortSize {
				at[i] += y[i] * rise[i]
				at[shortSize+i] += y[shortSize+i] * short[shortSize-1-i]
			}
			rise = short
		}
		for i := range out {
			out[i] = c.overlap[i] + z[i]
		}
		copy(c.overlap[:], z[frameSize:])
	} else if info.sequence == onlyLong {
		u := (*[frameSize]float32)(d.window[:])
		longCosine.Transform(u[:], c.spec[:], d.work[:])
		overlapAdd(out, &c.overlap, u, longWindows[c.prevShape], long)
	} else {
		y := &d.window
		longTransform.Transform(y[:], c.spec[:], d.work[:])
		if info.sequence == longStop {
			rise := shortWindows[c.prevShape]
			copy(out[:flat], c.overlap[:flat])
			for i := range shortSize {
				out[flat+i] = c.overlap[flat+i] + y[flat+i]*rise[i]
			}
			for i := flat + shortSize; i < frameSize; i++ {
				out[i] = c.overlap[i] + y[i]
			}
		} else {
			rise := longWindows[c.prevShape]
			for i := range out {
				out[i] = c.overlap[i] + y[i]*rise[i]
			}
		}
		second := y[frameSize:]
		if info.sequence == longStart {
			copy(c.overlap[:flat], second)
			for i := range shortSize {
				c.overlap[flat+i] = second[flat+i] * short[shortSize-1-i]
			}
			clear(c.overlap[flat+shortSize:])
		} else {
			for i := range c.overlap {
				c.overlap[i] = second[i] * long[frameSize-1-i]
			}
		}
	}
	c.prevShape = info.shape

	// Damaged data can ask for any level. Holding it to 16 times full scale
	// keeps everything that follows finite.
	const limit = 16 * 32768
	hold(out, limit)
	hold(&c.overlap, limit)
}

// hold limits the values to within limit of zero and replaces NaNs with zero.
// Values almost never need it, so one pass over their bits, in which a NaN is
// above every number, comes first.
func hold(b *[frameSize]float32, limit float32) {
	var most uint32
	for i := 0; i < len(b); i += 4 {
		p := (*[4]float32)(b[i:])
		x := max(math.Float32bits(p[0])&^(1<<31), math.Float32bits(p[1])&^(1<<31))
		y := max(math.Float32bits(p[2])&^(1<<31), math.Float32bits(p[3])&^(1<<31))
		most = max(most, x, y)
	}
	if most <= math.Float32bits(limit) {
		return
	}
	for i, v := range b {
		if !(v >= -limit && v <= limit) {
			switch {
			case v > limit:
				b[i] = limit
			case v < -limit:
				b[i] = -limit
			default:
				b[i] = 0
			}
		}
	}
}
