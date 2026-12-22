package opus

// resampler brings SILK's 8, 12 or 16 kHz to 48 kHz: a doubling with all-pass
// sections followed by polyphase interpolation (RFC 6716 4.2.9), with the
// buffer correction of RFC 8251 section 5.
type resampler struct {
	fsKHz int
	delay int
	step  int32
	iir   [6]int32
	fir   [8]int16
	first [16]int16 // the delayed input
}

func (r *resampler) init(fsKHz int) {
	*r = resampler{fsKHz: fsKHz}
	switch fsKHz {
	case 12:
		r.delay = 4
	case 16:
		r.delay = 7
	}
	in := int32(fsKHz * 1000)
	r.step = (in << 15) / 48000 << 2
	for smulww(r.step, 48000) < in<<1 {
		r.step++
	}
}

// process converts in, which holds at least 1 ms, giving 48/fsKHz samples of
// out for each.
func (r *resampler) process(out, in []int16) {
	n := r.fsKHz - r.delay
	copy(r.first[r.delay:], in[:n])
	r.run(out[:48], r.first[:r.fsKHz])
	r.run(out[48:], in[n:len(in)-r.delay])
	copy(r.first[:r.delay], in[len(in)-r.delay:])
}

func (r *resampler) run(out, in []int16) {
	var buf [2*160 + 8]int16
	copy(buf[:8], r.fir[:])
	batch := r.fsKHz * 10
	for len(in) > 0 {
		n := min(len(in), batch)
		r.double(buf[8:8+2*n], in[:n])
		for at := int32(0); at < int32(n)<<17; at += r.step {
			t := smulwb(at&0xffff, 12)
			p := buf[at>>16 : at>>16+8]
			a, b := &silkResamplerFracFIR12[t], &silkResamplerFracFIR12[11-t]
			v := int32(p[0])*int32(a[0]) + int32(p[1])*int32(a[1]) + int32(p[2])*int32(a[2]) + int32(p[3])*int32(a[3]) +
				int32(p[4])*int32(b[3]) + int32(p[5])*int32(b[2]) + int32(p[6])*int32(b[1]) + int32(p[7])*int32(b[0])
			out[0] = sat16(rshiftRound(v, 15))
			out = out[1:]
		}
		in = in[n:]
		copy(buf[:8], buf[2*n:2*n+8])
	}
	copy(r.fir[:], buf[:8])
}

// double upsamples in by two into out.
func (r *resampler) double(out, in []int16) {
	s := &r.iir
	allpass := func(in32 int32, s []int32, c *[3]int16) int16 {
		x := smulwb(in32-s[0], int32(c[0]))
		one := s[0] + x
		s[0] = in32 + x
		x = smulwb(one-s[1], int32(c[1]))
		two := s[1] + x
		s[1] = one + x
		y := two - s[2]
		x = smlawb(y, y, int32(c[2]))
		one = s[2] + x
		s[2] = two + x
		return sat16(rshiftRound(one, 10))
	}
	for k, v := range in {
		in32 := int32(v) << 10
		out[2*k] = allpass(in32, s[0:3], &silkResamplerUp2Hq0)
		out[2*k+1] = allpass(in32, s[3:6], &silkResamplerUp2Hq1)
	}
}

// silkDecoder turns the SILK part of Opus frames into 48 kHz samples.
type silkDecoder struct {
	ch [2]silkChannel

	predPrev    [2]int16
	midHist     [2]int16
	sideHist    [2]int16
	outChannels int
	inChannels  int
	midOnlyPrev bool

	tmp [2][maxFrameLength + 2]int16
	res [2][maxSILKSamples]int16
}

func (s *silkDecoder) reset() {
	s.ch[0].init()
	s.ch[1].init()
	s.predPrev, s.midHist, s.sideHist = [2]int16{}, [2]int16{}, [2]int16{}
	s.midOnlyPrev = false // RFC 8251 3
}

// silkParams describes the SILK data of one Opus frame.
type silkParams struct {
	outChannels int
	channels    int // coded channels
	fsKHz       int
	ms          int // duration of the Opus frame
}

// stereoWeights reads the stereo prediction weights (RFC 6716 4.2.7.1).
func stereoWeights(d *rangeDecoder) (pred [2]int32) {
	n := d.icdf(silkStereoPredJointICDF[:], 8)
	var ix [2][3]int
	ix[0][2] = n / 5
	ix[1][2] = n - 5*ix[0][2]
	for i := range ix {
		ix[i][0] = d.icdf(silkUniform3ICDF[:], 8)
		ix[i][1] = d.icdf(silkUniform5ICDF[:], 8)
	}
	for i := range ix {
		j := ix[i][0] + 3*ix[i][2]
		low := int32(silkStereoPredQuantQ13[j])
		step := smulwb(int32(silkStereoPredQuantQ13[j+1])-low, 6554)
		pred[i] = low + smulbb(step, int32(2*ix[i][1]+1))
	}
	pred[0] -= pred[1]
	return pred
}

// decode writes the interleaved 48 kHz samples of one Opus frame's SILK layer
// to out and returns their number per channel. A nil d conceals a loss.
func (s *silkDecoder) decode(d *rangeDecoder, p silkParams, out []int16) int {
	frames, nbSubfr := 1, 4
	switch p.ms {
	case 10:
		nbSubfr = 2
	case 40:
		frames = 2
	case 60:
		frames = 3
	}
	if p.channels > s.inChannels {
		s.ch[1].init()
	}
	toMono := p.channels == 1 && s.inChannels == 2 && p.fsKHz == s.ch[0].fsKHz

	for n := range p.channels {
		c := &s.ch[n]
		c.framesDecoded = 0
		c.framesPerPacket, c.nbSubfr = frames, nbSubfr
		c.setRate(p.fsKHz)
	}
	if p.outChannels == 2 && p.channels == 2 && (s.outChannels == 1 || s.inChannels == 1) {
		s.predPrev, s.sideHist = [2]int16{}, [2]int16{}
		s.ch[1].rs = s.ch[0].rs
	}
	s.outChannels, s.inChannels = p.outChannels, p.channels

	if d != nil {
		s.readHeader(d, p.channels)
	}
	total := 0
	for range frames {
		total += s.decodeOne(d, p, toMono, out[total*p.outChannels:])
	}
	return total
}

// readHeader reads the voice activity and redundancy flags (RFC 6716 4.2.3 and
// 4.2.4) and passes over the redundant frames (4.2.5).
func (s *silkDecoder) readHeader(d *rangeDecoder, channels int) {
	var redundant [2][3]bool
	for n := range channels {
		c := &s.ch[n]
		for i := range c.framesPerPacket {
			c.vad[i] = d.bitLogp(1)
		}
		c.lbrr = [3]bool{}
		c.lbrr[0] = d.bitLogp(1)
	}
	for n := range channels {
		c := &s.ch[n]
		if !c.lbrr[0] {
			continue
		}
		switch c.framesPerPacket {
		case 1:
			redundant[n][0] = true
		default:
			icdf := silkLBRRFlags2ICDF[:]
			if c.framesPerPacket == 3 {
				icdf = silkLBRRFlags3ICDF[:]
			}
			flags := d.icdf(icdf, 8) + 1
			for i := range c.framesPerPacket {
				redundant[n][i] = flags>>i&1 != 0
			}
		}
	}
	for i := range s.ch[0].framesPerPacket {
		for n := range channels {
			if !redundant[n][i] {
				continue
			}
			c := &s.ch[n]
			if channels == 2 && n == 0 {
				stereoWeights(d)
				if !redundant[1][i] {
					d.icdf(silkStereoOnlyCodeMidICDF[:], 8)
				}
			}
			coding := codeIndependently
			if i > 0 && redundant[n][i-1] {
				coding = codeConditionally
			}
			c.decodeIndices(d, true, coding)
			var pulses [maxFrameLength]int32
			decodePulses(d, &pulses, c.ix.signalType, c.ix.quantOffset, c.frameLength)
		}
	}
}

// decodeOne decodes the next SILK frame of each channel, unmixes and resamples.
func (s *silkDecoder) decodeOne(d *rangeDecoder, p silkParams, toMono bool, out []int16) int {
	lost := d == nil
	midOnly := false
	var pred [2]int32
	if p.channels == 2 {
		if !lost {
			pred = stereoWeights(d)
			if !s.ch[1].vad[s.ch[0].framesDecoded] {
				midOnly = d.icdf(silkStereoOnlyCodeMidICDF[:], 8) != 0
			}
		} else {
			pred = [2]int32{int32(s.predPrev[0]), int32(s.predPrev[1])}
		}
	}
	if p.channels == 2 && !midOnly && s.midOnlyPrev {
		// The side channel returns after being left out.
		c := &s.ch[1]
		clear(c.outBuf[:])
		clear(c.lpcMem[:])
		c.lagPrev = 100
		c.lastGainIndex = 10
		c.prevSignalType = typeNoVoice
		c.firstAfterReset = true
	}
	hasSide := !midOnly
	if lost {
		hasSide = !s.midOnlyPrev
	}

	length := s.ch[0].frameLength
	for n := range p.channels {
		c := &s.ch[n]
		if n == 0 || hasSide {
			frame := s.ch[0].framesDecoded - n
			coding := codeConditionally
			switch {
			case frame <= 0:
				coding = codeIndependently
			case n > 0 && s.midOnlyPrev:
				coding = codeNoLTPScaling
			}
			c.decodeFrame(d, s.tmp[n][2:], lost, coding)
		} else {
			clear(s.tmp[n][2 : 2+length])
		}
		c.framesDecoded++
	}

	mid := s.tmp[0][:length+2]
	if p.outChannels == 2 && p.channels == 2 {
		s.unmix(pred, s.ch[0].fsKHz, length)
	} else {
		copy(mid, s.midHist[:])
		copy(s.midHist[:], mid[length:])
	}

	n := length * 48 / s.ch[0].fsKHz
	och := p.outChannels
	for c := range min(och, p.channels) {
		s.ch[c].rs.process(s.res[c][:n], s.tmp[c][1:1+length])
		for i, v := range s.res[c][:n] {
			out[i*och+c] = v
		}
	}
	if och == 2 && p.channels == 1 {
		if toMono {
			// Keep the right channel's resampler going for one more frame.
			s.ch[1].rs.process(s.res[1][:n], mid[1:1+length])
			for i, v := range s.res[1][:n] {
				out[2*i+1] = v
			}
		} else {
			for i := range n {
				out[2*i+1] = out[2*i]
			}
		}
	}

	if lost {
		// Without this a run of losses would let the energy bounce back.
		for c := range p.channels {
			s.ch[c].lastGainIndex = 10
		}
	} else {
		s.midOnlyPrev = midOnly
	}
	return n
}

// unmix turns the mid and side signals in tmp into left and right (RFC 6716
// 4.2.8).
func (s *silkDecoder) unmix(pred [2]int32, fsKHz, length int) {
	mid, side := s.tmp[0][:length+2], s.tmp[1][:length+2]
	copy(mid, s.midHist[:])
	copy(side, s.sideHist[:])
	copy(s.midHist[:], mid[length:])
	copy(s.sideHist[:], side[length:])

	pred0, pred1 := int32(s.predPrev[0]), int32(s.predPrev[1])
	interp := 8 * fsKHz
	denom := int32((1 << 16) / interp)
	delta0 := rshiftRound(smulbb(pred[0]-pred0, denom), 16)
	delta1 := rshiftRound(smulbb(pred[1]-pred1, denom), 16)
	for n := range length {
		if n < interp {
			pred0 += delta0
			pred1 += delta1
		} else {
			pred0, pred1 = pred[0], pred[1]
		}
		sum := (int32(mid[n]) + int32(mid[n+2]) + int32(mid[n+1])<<1) << 9
		sum = smlawb(int32(side[n+1])<<8, sum, pred0)
		sum = smlawb(sum, int32(mid[n+1])<<11, pred1)
		side[n+1] = sat16(rshiftRound(sum, 8))
	}
	s.predPrev = [2]int16{int16(pred[0]), int16(pred[1])}
	for n := range length {
		m, d := int32(mid[n+1]), int32(side[n+1])
		mid[n+1], side[n+1] = sat16(m+d), sat16(m-d)
	}
}
