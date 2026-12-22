package aac

// The SBR tool as a whole: one frame of core output and the payload that
// applies to it give one frame at twice the rate (TS 26.410).

const (
	sbrOff        = iota // nothing decoded yet
	sbrUpsampling        // no usable data: the core is only resampled
	sbrRunning
)

type sbrChannel struct {
	analysis  analysisBank
	synthesis synthesisBank
	hf        hfState
	env       envelopeState
	data      sbrData // of the frame being processed
}

type sbrDecoder struct {
	rate   int  // of the SBR tool, twice the core's
	down   bool // the output is at the core's rate
	parser sbrParser
	// The payload of each block applies to the next one: TS 26.410 delays the
	// data by a frame.
	frames  [2]sbrFrame
	pending int

	state            int
	header           sbrHeader
	bands            bandTables
	patches          patching
	lowest           int // the first band the last tables made
	bad, previousBad bool

	ch      [2]sbrChannel
	ps      psDecoder
	stereo  bool // parametric stereo has begun
	levels  levels
	scratch qmfScratch
}

func newSBR(rate int, down bool) *sbrDecoder {
	s := &sbrDecoder{rate: rate, down: down}
	s.reset()
	return s
}

// reset forgets the signal. The parser keeps the last header, so that a seek
// into a stream that sends it rarely does not lose the high band.
func (s *sbrDecoder) reset() {
	s.frames[0].present, s.frames[1].present = false, false
	s.state, s.lowest = sbrOff, analysisBands
	s.bad, s.previousBad, s.stereo = false, false, false
	for i := range s.ch {
		s.ch[i] = sbrChannel{env: envelopeState{stopPos: timeSlots}}
	}
	s.ps.reset()
}

// next is the frame to parse the current block's payload into.
func (s *sbrDecoder) next() *sbrFrame { return &s.frames[s.pending^1] }

// restart adopts the frequency tables of a frame.
func (s *sbrDecoder) restart(f *sbrFrame) {
	s.header, s.bands = f.header, f.bands
	if !s.patches.build(&s.bands, &s.header, s.rate) {
		s.upsample()
		return
	}
	lowest := s.bands.crossover()
	for i := range s.ch {
		c := &s.ch[i]
		c.hf.started, c.hf.noise = false, 0
		for l := max(2*(c.env.stopPos-timeSlots), 0); l < overlapSlots; l++ {
			for k := s.lowest; k < lowest; k++ {
				c.hf.x[l][k] = 0
			}
		}
		for k := min(s.lowest, lowest); k < min(max(s.lowest, lowest), analysisBands); k++ {
			c.hf.history[0][k], c.hf.history[1][k] = 0, 0
		}
	}
	s.lowest, s.state = lowest, sbrRunning
}

func (s *sbrDecoder) upsample() { s.state, s.lowest = sbrUpsampling, analysisBands }

// prepare takes in the header of the pending frame and decodes its values.
func (s *sbrDecoder) prepare(f *sbrFrame, channels int) {
	if !f.present {
		if s.state == sbrRunning {
			s.upsample()
		}
		return
	}
	s.previousBad = s.bad
	if f.badHeader {
		s.upsample()
		return
	}
	// A header starts processing. After a reset, the one the parser remembers
	// will do.
	if f.hasData && (s.state == sbrOff || f.hasHeader && s.state == sbrUpsampling ||
		s.state == sbrRunning && !f.header.sameBands(&s.header)) {
		s.restart(f)
	} else if f.hasHeader && s.state == sbrRunning {
		s.header = f.header
	}
	if s.state != sbrRunning {
		return
	}
	usable := f.hasData && f.ok && f.pair == (channels == 2) && f.header.sameBands(&s.header)
	for i := range channels {
		if usable {
			s.ch[i].data = f.ch[i]
		} else {
			s.ch[i].data = sbrData{}
		}
	}
	switch {
	case !usable:
		s.bad = true
	case !f.ch[0].envTime[0] && (channels == 1 || !f.ch[1].envTime[0]):
		s.bad = false
	}
	left, right := &s.ch[0], &s.ch[1]
	wasBad := s.bad
	left.env.decodeEnvelope(&left.data, &s.bands, &right.env, &s.bad, &s.previousBad)
	left.env.decodeNoise(&left.data, &s.bands)
	if channels == 2 {
		wasBad = s.bad
		right.env.decodeEnvelope(&right.data, &s.bands, &left.env, &s.bad, &s.previousBad)
		right.env.decodeNoise(&right.data, &s.bands)
		if !wasBad && s.bad {
			// Both channels of a damaged frame are concealed.
			left.env.decodeEnvelope(&left.data, &s.bands, &right.env, &s.bad, &s.previousBad)
		}
		if left.data.coupling != uncoupled {
			unmap(&left.data, &right.data, &s.bands)
		}
	}
}

// synthesise writes the samples of slot n.
func (s *sbrDecoder) synthesise(c *sbrChannel, out []float32, n int, in *slot) {
	if s.down {
		c.synthesis.synthesiseHalf(out[32*n:], in, &s.scratch)
	} else {
		c.synthesis.synthesise(out[64*n:], in, &s.scratch)
	}
}

// process makes 2048 samples per channel from 1024 of each core channel.
// outputs is 2 for a mono core with stereo output.
func (s *sbrDecoder) process(core []*channel, out *[2][2 * frameSize]float32, outputs int) {
	f := &s.frames[s.pending]
	channels := len(core)
	s.prepare(f, channels)

	usb := analysisBands
	if s.state == sbrRunning {
		usb = s.bands.top()
	}
	parametric := false
	if channels == 1 && outputs == 2 {
		var data *psData
		if f.present && f.hasPS {
			data = &f.ps
			if !s.stereo {
				s.stereo = true
				s.ch[1].synthesis = s.ch[0].synthesis
			}
		}
		if parametric = s.stereo; parametric {
			s.ps.decode(data)
		}
	}

	for i := range channels {
		c := &s.ch[i]
		x := &c.hf.x
		for n := range qmfSlots {
			c.analysis.analyse(&x[overlapSlots+n], core[i].time[32*n:], &s.scratch)
		}
		if s.state == sbrRunning {
			d := &c.data
			c.hf.transpose(d, &s.bands, &s.patches, &c.env.invf)
			c.hf.adjust(d, &s.bands, &s.patches, &s.header, &s.levels)
			c.env.invf, c.env.coupling, c.env.ampRes = d.invf, d.coupling, d.ampRes
			c.env.stopPos = d.grid.borders[d.grid.nEnv]
		} else {
			c.hf.history = [2][analysisBands]complex64{}
		}
		for n := range qmfSlots {
			if parametric {
				s.ps.process(x, n, usb)
				s.synthesise(&s.ch[1], out[1][:], n, &s.ps.other)
			}
			s.synthesise(c, out[i][:], n, &x[n])
		}
		copy(x[:overlapSlots], x[qmfSlots:])
	}
	if outputs == 2 && channels == 1 && !parametric {
		out[1] = out[0]
	}
	s.pending ^= 1
}
