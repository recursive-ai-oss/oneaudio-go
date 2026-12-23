package aac

// High frequency generation and envelope adjustment (TS 26.410; ISO/IEC
// 14496-3, 4.6.18.6 and 4.6.18.7).

import "math"

var smoothFilter = [4]float32{0.66666666666666, 0.36516383427084, 0.14699433520835, 0.03183050093751}

var limiterGains = [4]float64{0.5011932025, 1, 1.9952692516, 1e20}

// The constants that keep the gains of ISO/IEC 14496-3, 4.6.18.7.5 finite. Its
// epsilon of 1, added to the energy of a subband, is stated for subband values
// twice the size of these, so it is a quarter here; TS 26.410 adds 1 on its own
// half scale, which is audible where a gain made for a near silent band is
// smoothed into a loud one. Its epsilon_0, in the sums over a limiter band, is
// too small for the scale to matter.
const (
	epsilon  = 0.25
	epsilon0 = 1e-12
)

type hfState struct {
	x       [slotCount]slot             // subband samples, the first six from the last frame
	history [2][analysisBands]complex64 // the two samples before them
	chirp   [maxNoiseBands]float32

	harmonics  [maxBandsSBR]bool // sinusoids of the last frame, from the top band down
	noise      int               // the position in the noise table
	started    bool
	transient0 bool // the last frame's transient is at this frame's first envelope
	gain       [maxBandsSBR]float32
	level      [maxBandsSBR]float32
}

// chirpFactor is the bandwidth expansion of an inverse filtering mode, given
// the mode before it.
func chirpFactor(mode, previous int) float32 {
	switch {
	case mode == 1 && previous == 0:
		return 0.6
	case mode == 1:
		return 0.75
	case mode == 2:
		return 0.9
	case mode == 3:
		return 0.98
	case previous == 1:
		return 0.6
	}
	return 0
}

// predictor finds the second order linear predictor of a band from 40 samples,
// the covariance method over the last 38.
func predictor(x *[slotCount + 2]complex64) (a0, a1 complex64) {
	var r11, r22 float64
	var r01, r02, r12 complex128
	for n := 2; n < len(x); n++ {
		c0, c1, c2 := complex128(x[n]), complex128(x[n-1]), complex128(x[n-2])
		conj1, conj2 := complex(real(c1), -imag(c1)), complex(real(c2), -imag(c2))
		r11 += real(c1)*real(c1) + imag(c1)*imag(c1)
		r22 += real(c2)*real(c2) + imag(c2)*imag(c2)
		r01 += c0 * conj1
		r02 += c0 * conj2
		r12 += c1 * conj2
	}
	det := r11*r22 - (real(r12)*real(r12)+imag(r12)*imag(r12))/(1+1e-6)
	var p, q complex128
	if det != 0 {
		p = (r01*r12 - r02*complex(r11, 0)) * complex(1/det, 0)
	}
	if r11 != 0 {
		q = -(r01 + p*complex(real(r12), -imag(r12))) * complex(1/r11, 0)
	}
	big := func(c complex128) bool { return !(real(c)*real(c)+imag(c)*imag(c) < 16) }
	if big(p) || big(q) {
		return 0, 0
	}
	return complex64(q), complex64(p)
}

// transpose makes the high bands of the slots of one frame from the low ones.
func (s *hfState) transpose(d *sbrData, t *bandTables, p *patching, previousModes *[maxNoiseBands]int) {
	var chirp [maxNoiseBands]float32
	for i := range t.nNoise {
		w := chirpFactor(d.invf[i], previousModes[i])
		if w < s.chirp[i] {
			w = 0.75*w + 0.25*s.chirp[i]
		} else {
			w = 0.90625*w + 0.09375*s.chirp[i]
		}
		if w < 0.015625 {
			w = 0
		}
		chirp[i] = min(w, 0.99609375)
	}
	s.chirp = chirp

	start, stop := 2*d.grid.borders[0], 2*d.grid.borders[d.grid.nEnv]
	kx := t.crossover()
	for i := start; i < stop; i++ {
		clear(s.x[i][kx:])
	}

	var low [slotCount + 2]complex64
	for k := range kx {
		used := false
		for _, q := range p.patches[:p.n] {
			used = used || k >= q.source && k < q.source+q.n
		}
		if !used {
			continue
		}
		low[0], low[1] = 0, 0
		if k < analysisBands {
			low[0], low[1] = s.history[0][k], s.history[1][k]
		}
		for i := range slotCount {
			low[i+2] = s.x[i][k]
		}
		a0, a1 := predictor(&low)
		for _, q := range p.patches[:p.n] {
			if k < q.source || k >= q.source+q.n {
				continue
			}
			high := k + q.target - q.source
			band := 0
			for band < t.nNoise-1 && high >= t.noiseEdges[band+1] {
				band++
			}
			bw := chirp[band]
			c0, c1 := a0*complex(bw, 0), a1*complex(bw*bw, 0)
			for i := start; i < stop; i++ {
				v := low[i+2]
				if bw > 0 {
					v += times(c0, low[i+1]) + times(c1, low[i])
				}
				s.x[i][high] = v
			}
		}
	}
	for j := range s.history {
		for k := range min(kx, analysisBands) {
			s.history[j][k] = s.x[qmfSlots-2+j][k]
		}
	}
}

// levels are the factors of one envelope, per band above the crossover.
type levels struct {
	reference, estimate [maxBandsSBR]float32
	gain, noise, sine   [maxBandsSBR]float32
}

func energy(v complex64) float32 { return real(v)*real(v) + imag(v)*imag(v) }

// adjust gives the high bands the energies the frame describes.
func (s *hfState) adjust(d *sbrData, t *bandTables, p *patching, h *sbrHeader, l *levels) {
	g := &d.grid
	kx := t.crossover()
	m := t.top() - kx

	// A sinusoid that was not there before starts at the transient.
	var first [maxBandsSBR]int
	for i := range first {
		first[i] = maxEnvelopes
	}
	var present [maxBandsSBR]bool
	for i := range t.nHi {
		j := t.nHi - 1 - i
		if !d.harmonics[i] {
			continue
		}
		present[j] = true
		band := (t.high[i+1] + t.high[i] - 2*kx) / 2
		if s.harmonics[j] {
			first[band] = 0
		} else {
			first[band] = g.transient
		}
	}
	s.harmonics = present

	values := d.env[:]
	floor := 0
	for e := range g.nEnv {
		start, stop := 2*g.borders[e], 2*g.borders[e+1]
		if floor+1 < g.nNoise && g.borders[e] == g.noiseBorders[floor+1] {
			floor++
		}
		noise := d.noise[floor*t.nNoise:][:t.nNoise]
		flat := e == g.transient || e == 0 && s.transient0

		res := g.freqRes[e]
		table := t.table(res)
		width := float32(stop - start)
		clear(l.sine[:])
		noiseBand := 0
		for j := range len(table) - 1 {
			from, to := table[j]-kx, table[j+1]-kx
			sinusoid := false
			var total float32
			for k := from; k < to; k++ {
				sinusoid = sinusoid || e >= first[k]
				var sum float32
				for i := start; i < stop; i++ {
					sum += energy(s.x[i][kx+k])
				}
				l.estimate[k] = sum / width
				total += sum
			}
			if h.interpolFreq == 0 {
				mean := total / width / float32(to-from)
				for k := from; k < to; k++ {
					l.estimate[k] = mean
				}
			}
			for k := from; k < to; k++ {
				for noiseBand < t.nNoise-1 && kx+k >= t.noiseEdges[noiseBand+1] {
					noiseBand++
				}
				reference, q := values[0], noise[noiseBand]
				estimate := l.estimate[k] + epsilon
				b := 1 + q
				l.reference[k] = reference
				l.noise[k] = reference * q / b
				switch {
				case sinusoid:
					l.gain[k] = reference * q / (b * estimate)
					if e >= first[k] {
						l.sine[k] = reference / b
					}
				case flat:
					l.gain[k] = reference / estimate
				default:
					l.gain[k] = reference / (b * estimate)
				}
			}
			values = values[1:]
		}
		l.limit(p, float32(limiterGains[h.limiterGains]), flat)
		for k := range m {
			l.gain[k] = sqrt32(l.gain[k])
			l.noise[k] = sqrt32(l.noise[k])
			l.sine[k] = sqrt32(l.sine[k])
		}
		if !s.started {
			s.gain, s.level = l.gain, l.noise
			s.started = true
		}
		smoothing := 0
		if !flat && h.smoothing == 0 {
			smoothing = len(smoothFilter)
		}
		for i := start; i < stop; i++ {
			ratio := float32(0)
			if i-start < smoothing {
				ratio = smoothFilter[i-start]
			}
			// Frames are a multiple of four slots, so the phase of the
			// sinusoids follows from the slot, also after a seek.
			s.apply(&s.x[i], i&3, kx, m, l, ratio, flat)
		}
		s.gain, s.level = l.gain, l.noise
	}
	s.transient0 = g.transient == g.nEnv
}

func sqrt32(v float32) float32 { return float32(math.Sqrt(float64(v))) }

// limit keeps each limiter band's gains near the average and then makes up the
// energy lost (4.6.18.7.3 and 4.6.18.7.4).
func (l *levels) limit(p *patching, choice float32, flat bool) {
	const highest, boost = 1e10, 2.51188643
	for c := range p.nLimiter {
		from, to := p.limiter[c], p.limiter[c+1]
		reference, estimate := float32(epsilon0), float32(epsilon0)
		for k := from; k < to; k++ {
			reference += l.reference[k]
			estimate += l.estimate[k]
		}
		most := min(reference/estimate*choice, highest)
		for k := from; k < to; k++ {
			if l.gain[k] > most {
				l.noise[k] *= most / l.gain[k]
				l.gain[k] = most
			}
		}
		made := float32(epsilon0)
		for k := from; k < to; k++ {
			made += l.gain[k] * l.estimate[k]
			switch {
			case l.sine[k] != 0:
				made += l.sine[k]
			case !flat:
				made += l.noise[k]
			}
		}
		f := min(reference/made, boost)
		for k := from; k < to; k++ {
			l.gain[k] *= f
			l.sine[k] *= f
			l.noise[k] *= f
		}
	}
}

// apply scales one slot's high bands and adds the sinusoids and noise.
func (s *hfState) apply(x *slot, phase, kx, m int, l *levels, ratio float32, flat bool) {
	odd := kx&1 != 0
	for k := range m {
		gain, level := l.gain[k], l.noise[k]
		if ratio > 0 {
			gain = ratio*s.gain[k] + (1-ratio)*gain
			level = ratio*s.level[k] + (1-ratio)*level
		}
		v := scaled(x[kx+k], gain)
		s.noise = (s.noise + 1) % (len(randomNoise) / 2)
		if sine := l.sine[k]; sine != 0 {
			if odd != (k&1 != 0) && phase&1 != 0 {
				sine = -sine
			}
			switch phase {
			case 0:
				v += complex(sine, 0)
			case 1:
				v += complex(0, sine)
			case 2:
				v -= complex(sine, 0)
			case 3:
				v -= complex(0, sine)
			}
		} else if !flat {
			v += complex(float32(randomNoise[2*s.noise])*level, float32(randomNoise[2*s.noise+1])*level)
		}
		x[kx+k] = v
	}
}
