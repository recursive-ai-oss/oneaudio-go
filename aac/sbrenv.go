package aac

// From the delta coded values of a payload to the energies of the envelopes and
// noise floors (ISO/IEC 14496-3, 4.6.18.3), with the concealment of TS 26.410
// for frames that cannot be read.

import "math"

const (
	energyPanOffset = 12
	noiseOffset     = 6
)

// envelopeState is what one channel's envelopes are coded against.
type envelopeState struct {
	energy   [maxBandsSBR]float32 // the last envelope, in the high resolution bands
	noise    [maxNoiseBands]float32
	stopPos  int // where the last grid ended, in time slots
	coupling int
	ampRes   int
	invf     [maxNoiseBands]int
}

// conceal replaces what a frame says with the last frame's envelope, decaying.
func (s *envelopeState) conceal(d *sbrData, t *bandTables) {
	d.ampRes, d.coupling, d.invf = s.ampRes, s.coupling, s.invf
	start := s.stopPos - timeSlots
	d.grid = sbrGrid{nEnv: 1, nNoise: 1, transient: -1}
	d.grid.borders[0], d.grid.borders[1] = start, timeSlots
	d.grid.freqRes[0] = 1
	d.grid.noiseBorders = [3]int{start, timeSlots}
	d.envTime[0], d.noiseTime[0] = true, true
	target, step := float32(0), float32(1)
	if d.coupling == couplingBalance {
		target = energyPanOffset
	}
	if d.ampRes == 0 {
		target, step = 2*target, 2*step
	}
	for i := range t.nHi {
		d.env[i] = step
		if s.energy[i] > target {
			d.env[i] = -step
		}
	}
	clear(d.noise[:])
	clear(d.harmonics[:])
}

// integrate undoes the delta coding of the envelopes.
func (s *envelopeState) integrate(d *sbrData, t *bandTables) {
	// A low resolution band i covers the high resolution bands from 2i-odd.
	odd := t.nHi & 1
	covers := func(i int) (int, int) {
		if odd == 0 {
			return 2 * i, 2*i + 2
		}
		return max(2*i-1, 0), 2*i + 1
	}
	values := d.env[:]
	for e := range d.grid.nEnv {
		res := d.grid.freqRes[e]
		n := t.n(res)
		for i := range n {
			from, to := i, i+1
			if res == 0 {
				from, to = covers(i)
			}
			switch {
			case d.envTime[e]:
				values[i] += s.energy[from]
			case i > 0:
				values[i] += values[i-1]
			}
			for k := from; k < to; k++ {
				s.energy[k] = values[i]
			}
		}
		values = values[n:]
	}
}

// decodeEnvelope turns the deltas of one channel into levels. bad is the
// element's error flag, previousBad that of the frame before.
func (s *envelopeState) decodeEnvelope(d *sbrData, t *bandTables, other *envelopeState, bad, previousBad *bool) {
	if !*previousBad && !*bad && d.grid.borders[0] != s.stopPos-timeSlots {
		if d.envTime[0] {
			*bad = true
		} else {
			*previousBad = true
		}
	}
	n := 0
	for e := range d.grid.nEnv {
		n += t.n(d.grid.freqRes[e])
	}
	if !*bad {
		if *previousBad {
			s.compensate(d, t)
			if d.coupling != s.coupling {
				for i := range t.nHi {
					switch {
					case s.coupling == couplingBalance:
						s.energy[i] = other.energy[i]
					case d.coupling == couplingLevel:
						s.energy[i] = 0.5 * (s.energy[i] + other.energy[i])
					case d.coupling == couplingBalance:
						s.energy[i] = energyPanOffset
					}
				}
			}
		}
		saved := s.energy
		s.integrate(d, t)
		// Levels outside the range of the format mean a damaged frame.
		highest := float32(35)
		if d.ampRes == 0 {
			highest = 70
		}
		for i, v := range d.env[:n] {
			if v > highest {
				*bad = true
			}
			d.env[i] = max(v, 0)
		}
		for i := range t.nHi {
			s.energy[i] = min(max(s.energy[i], 0), highest)
		}
		if !*bad {
			s.requantize(d, n)
			return
		}
		s.energy = saved
	}
	s.conceal(d, t)
	n = t.nHi
	s.integrate(d, t)
	s.requantize(d, n)
}

// requantize turns n levels, in steps of 1.5 or 3 dB, into energies.
func (s *envelopeState) requantize(d *sbrData, n int) {
	for i, v := range d.env[:n] {
		level := int(v)
		e := float32(16)
		if d.ampRes == 0 {
			if level&1 != 0 {
				e *= math.Sqrt2
			}
			level >>= 1
		}
		d.env[i] = float32(math.Ldexp(float64(e), min(max(level, -100), 100)))
	}
}

// compensate stretches the first envelope of a frame back to where the previous
// one ended, after damage, and lowers its energy to match.
func (s *envelopeState) compensate(d *sbrData, t *bandTables) {
	g := &d.grid
	start := s.stopPos - timeSlots
	old := g.borders[1] - g.borders[0]
	length := g.borders[1] - start
	if length <= 0 {
		length, start = old, g.borders[0]
	}
	shift := float32(math.Log2(float64(old) / float64(length)))
	if d.ampRes == 0 {
		shift *= 2
	}
	g.borders[0], g.noiseBorders[0] = start, start
	if d.coupling != couplingBalance {
		for i := range t.n(g.freqRes[0]) {
			d.env[i] += shift
		}
	}
}

// decodeNoise turns the deltas of the noise floors into levels, and into
// energies unless the channel is coupled.
func (s *envelopeState) decodeNoise(d *sbrData, t *bandTables) {
	n := t.nNoise
	first := d.noise[:n]
	for i := range first {
		switch {
		case d.noiseTime[0]:
			first[i] += s.noise[i]
		case i > 0:
			first[i] += first[i-1]
		}
	}
	if d.grid.nNoise > 1 {
		second := d.noise[n : 2*n]
		for i := range second {
			switch {
			case d.noiseTime[1]:
				second[i] += first[i]
			case i > 0:
				second[i] += second[i-1]
			}
		}
	}
	values := d.noise[:d.grid.nNoise*n]
	for i, v := range values {
		values[i] = min(max(v, 0), 35)
	}
	copy(s.noise[:n], values[len(values)-n:])
	if d.coupling == uncoupled {
		for i, v := range values {
			values[i] = power2(4 * (noiseOffset - int(v)))
		}
	}
}

// unmap turns the level and balance of a coupled pair into two channels.
func unmap(left, right *sbrData, t *bandTables) {
	n := 0
	for e := range left.grid.nEnv {
		n += t.n(left.grid.freqRes[e])
	}
	for i := range n {
		balance := right.env[i] * (1.0 / 65536)
		r := 2 * left.env[i] / (balance + 1)
		left.env[i], right.env[i] = balance*r, r
	}
	for i := range left.grid.nNoise * t.nNoise {
		level := float32(math.Pow(2, float64(noiseOffset-left.noise[i])))
		balance := float32(math.Pow(2, float64(right.noise[i]-energyPanOffset)))
		r := 2 * level / (1 + balance)
		left.noise[i], right.noise[i] = balance*r, r
	}
}
