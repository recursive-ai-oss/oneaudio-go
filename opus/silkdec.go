package opus

// resampler brings SILK's 8, 12 or 16 kHz to 48 kHz: a doubling with all-pass
// sections followed by polyphase interpolation (RFC 6716 4.2.9), with the
// buffer correction of RFC 8251 section 5.
type resampler struct {
	fsKHz int
	delay int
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
		size := n * (48 / r.fsKHz)
		switch r.fsKHz {
		case 8:
			interpolate8(out[:size], buf[:2*n+8])
		case 12:
			interpolate12(out[:size], buf[:2*n+8])
		default:
			interpolate16(out[:n*3], buf[:2*n+8])
		}
		out = out[size:]
		in = in[n:]
		copy(buf[:8], buf[2*n:2*n+8])
	}
	copy(r.fir[:], buf[:8])
}

// The interpolation to 48 kHz steps through the doubled signal by a third, a
// half or two thirds of a sample. RFC 6716 gives the step in 16 bits of
// fraction, rounded up, which over the 10 ms of a batch never moves a position
// to another of the twelve phases, so the phases repeat.

func interpolate8(out, buf []int16) {
	k0, k4, k8 := &resamplerPairs[0], &resamplerPairs[4], &resamplerPairs[8]
	q0 := pair(buf[0], buf[1])
	q1 := pair(buf[1], buf[2])
	q2 := pair(buf[2], buf[3])
	q3 := pair(buf[3], buf[4])
	q4 := pair(buf[4], buf[5])
	q5 := pair(buf[5], buf[6])
	buf = buf[7:]
	for len(out) >= 3 && len(buf) >= 1 {
		next := (*[1]int16)(buf)
		q6 := pair(int16(q5), next[0])
		v0 := q0*k0[0] + q2*k0[1] + q4*k0[2] + q6*k0[3]
		v1 := q0*k4[0] + q2*k4[1] + q4*k4[2] + q6*k4[3]
		v2 := q0*k8[0] + q2*k8[1] + q4*k8[2] + q6*k8[3]
		o := (*[3]int16)(out)
		o[0] = fromPairs(v0)
		o[1] = fromPairs(v1)
		o[2] = fromPairs(v2)
		q0, q1, q2, q3, q4, q5 = q1, q2, q3, q4, q5, q6
		buf = buf[1:]
		out = out[3:]
	}
}

func interpolate12(out, buf []int16) {
	k0, k6 := &resamplerPairs[0], &resamplerPairs[6]
	q0 := pair(buf[0], buf[1])
	q1 := pair(buf[1], buf[2])
	q2 := pair(buf[2], buf[3])
	q3 := pair(buf[3], buf[4])
	q4 := pair(buf[4], buf[5])
	q5 := pair(buf[5], buf[6])
	buf = buf[7:]
	for len(out) >= 2 && len(buf) >= 1 {
		next := (*[1]int16)(buf)
		q6 := pair(int16(q5), next[0])
		v0 := q0*k0[0] + q2*k0[1] + q4*k0[2] + q6*k0[3]
		v1 := q0*k6[0] + q2*k6[1] + q4*k6[2] + q6*k6[3]
		o := (*[2]int16)(out)
		o[0] = fromPairs(v0)
		o[1] = fromPairs(v1)
		q0, q1, q2, q3, q4, q5 = q1, q2, q3, q4, q5, q6
		buf = buf[1:]
		out = out[2:]
	}
}

func interpolate16(out, buf []int16) {
	k0, k4, k8 := &resamplerPairs[0], &resamplerPairs[4], &resamplerPairs[8]
	q0 := pair(buf[0], buf[1])
	q1 := pair(buf[1], buf[2])
	q2 := pair(buf[2], buf[3])
	q3 := pair(buf[3], buf[4])
	q4 := pair(buf[4], buf[5])
	q5 := pair(buf[5], buf[6])
	buf = buf[7:]
	for len(out) >= 3 && len(buf) >= 2 {
		next := (*[2]int16)(buf)
		q6 := pair(int16(q5), next[0])
		q7 := pair(next[0], next[1])
		v0 := q0*k0[0] + q2*k0[1] + q4*k0[2] + q6*k0[3]
		v1 := q0*k8[0] + q2*k8[1] + q4*k8[2] + q6*k8[3]
		v2 := q1*k4[0] + q3*k4[1] + q5*k4[2] + q7*k4[3]
		o := (*[3]int16)(out)
		o[0] = fromPairs(v0)
		o[1] = fromPairs(v1)
		o[2] = fromPairs(v2)
		q0, q1, q2, q3, q4, q5 = q2, q3, q4, q5, q6, q7
		buf = buf[2:]
		out = out[3:]
	}
}

// The interpolation filter's dot product is taken two taps to a multiplication.
// A pair holds two neighbouring samples, the earlier 32 bits above the later,
// and a tap pair holds two taps the other way round, so that the middle of
// their product is the sum of the two products wanted. Below it lies one
// product of the later sample, which fromPairs rounds away: over the four
// pairs those stay within 31 bits.

// resamplerPairs is resamplerTaps with the taps of each phase paired.
var resamplerPairs = func() (k [12][4]int64) {
	for i := range k {
		for j := range k[i] {
			k[i][j] = int64(resamplerTaps[i][2*j+1])<<32 + int64(resamplerTaps[i][2*j])
		}
	}
	return k
}()

func pair(a, b int16) int64 { return int64(a)<<32 + int64(b) }

// fromPairs turns a sum of products of pairs into an output sample.
func fromPairs(v int64) int16 {
	return sat16(rshiftRound(int32((v+1<<31)>>32), 15))
}

// double upsamples in by two into out: each output of a pair comes from its
// own chain of three all-pass sections.
func (r *resampler) double(out, in []int16) {
	s0, s1, s2 := r.iir[0], r.iir[1], r.iir[2]
	s3, s4, s5 := r.iir[3], r.iir[4], r.iir[5]
	a0, a1, a2 := int64(silkResamplerUp2Hq0[0]), int64(silkResamplerUp2Hq0[1]), int64(silkResamplerUp2Hq0[2])
	b0, b1, b2 := int64(silkResamplerUp2Hq1[0]), int64(silkResamplerUp2Hq1[1]), int64(silkResamplerUp2Hq1[2])
	out = out[:2*len(in)]
	for k, v := range in {
		in32 := int32(v) << 10

		x := int32(int64(in32-s0) * a0 >> 16)
		one := s0 + x
		s0 = in32 + x
		x = int32(int64(one-s1) * a1 >> 16)
		two := s1 + x
		s1 = one + x
		y := two - s2
		x = y + int32(int64(y)*a2>>16)
		one = s2 + x
		s2 = two + x
		pair := (*[2]int16)(out[2*k:])
		pair[0] = sat16(rshiftRound(one, 10))

		x = int32(int64(in32-s3) * b0 >> 16)
		one = s3 + x
		s3 = in32 + x
		x = int32(int64(one-s4) * b1 >> 16)
		two = s4 + x
		s4 = one + x
		y = two - s5
		x = y + int32(int64(y)*b2>>16)
		one = s5 + x
		s5 = two + x
		pair[1] = sat16(rshiftRound(one, 10))
	}
	r.iir = [6]int32{s0, s1, s2, s3, s4, s5}
}

// resamplerTaps holds the eight taps of each of the twelve interpolation
// phases; the second half of a phase mirrors the first half of its opposite.
var resamplerTaps = func() (t [12][8]int32) {
	for i := range t {
		for j := range 4 {
			t[i][j] = int32(silkResamplerFracFIR12[i][j])
			t[i][7-j] = int32(silkResamplerFracFIR12[11-i][j])
		}
	}
	return t
}()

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
	if och == 1 {
		s.ch[0].rs.process(out[:n], s.tmp[0][1:1+length])
	}
	for c := range min(och, p.channels) {
		if och == 1 {
			break
		}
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
