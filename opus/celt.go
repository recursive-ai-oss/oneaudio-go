package opus

// The CELT layer, the transform half of Opus (RFC 6716 4.3), and its loss
// concealment (4.4), with the energy cap of RFC 8251 section 8.

import "math"

const (
	celtHistory   = 2048
	celtOverlap   = celtShort
	lpcOrder      = 24
	combMinPeriod = 15
	maxPeriod     = 1024
	preemphasis   = 0.85000610
)

// celtDecoder holds the state of one CELT decoder. Samples are on a 16-bit
// scale until de-emphasis.
type celtDecoder struct {
	channels       int
	streamChannels int
	start, end     int // coded bands

	seed              uint32
	period, periodOld int
	gain, gainOld     float32
	tapset, tapsetOld int
	deemph            [2]float32
	// Each channel's history is the window of ring that starts at at, so that
	// most frames move it forward instead of moving the samples down.
	ring                [2][2*celtHistory + celtOverlap]float32
	at                  int
	lpc                 [2][lpcOrder]float32
	energy, logE, logE2 bandEnergy
	background          bandEnergy
	lost                int
	lastPitch           int

	// Scratch.
	x, freq [2 * celtMaxFrame]float32
	norm    [2 * celtMaxFrame]float32
	scratch [maxBandWidth]float32
	work    [2][fftRoom]cpx
	folded  [celtMaxFrame]float32
	exc     [maxPeriod]float32
	e       [celtMaxFrame + 2*celtOverlap]float32
	fir     [lpcOrder + maxPeriod]float32 // a filter's input behind its history
	pitch   [celtHistory / 2]float32
	bands   bandDecoder
}

func (s *celtDecoder) reset() {
	channels, stream, start, end := s.channels, s.streamChannels, s.start, s.end
	*s = celtDecoder{channels: channels, streamChannels: stream, start: start, end: end}
	for i := range s.logE {
		s.logE[i], s.logE2[i] = -28, -28
	}
}

// history is channel c's last celtHistory samples and the tail that overlaps
// the next frame.
func (s *celtDecoder) history(c int) *[celtHistory + celtOverlap]float32 {
	return (*[celtHistory + celtOverlap]float32)(s.ring[c][s.at:])
}

// advance drops the oldest n samples of both channels' history. The tail of
// the last frame, which followed the history, is then its newest part, where
// the next frame's transform overlaps it; the samples after it are to be
// written.
func (s *celtDecoder) advance(n int) {
	if s.at+n <= celtHistory {
		s.at += n
		return
	}
	for c := range s.channels {
		copy(s.ring[c][:], s.history(c)[n:])
	}
	s.at = 0
}

// inverse runs the inverse MDCT of a channel's spectrum into out, which starts
// with the tail of the last frame and ends with the tail for the next.
func (s *celtDecoder) inverse(freq []float32, out []float32, transient bool, lm int) {
	n := celtShort << lm
	blocks, t, size := 1, mdcts[lm], n
	if transient {
		blocks, t, size = 1<<lm, mdcts[0], celtShort
	}
	out = out[:n+celtOverlap]
	for b := range blocks {
		t.backward(out[size*b:], freq[b:], blocks, &s.work, &s.folded)
	}
}

var combGains = [3][3]float32{
	{0.3066406250, 0.2170410156, 0.1296386719},
	{0.4638671875, 0.2680664062, 0},
	{0.7998046875, 0.1000976562, 0},
}

// comb is the pitch post-filter (RFC 6716 4.3.7.1) over buf[at:at+n], which
// cross-fades from the old to the new parameters over the first overlap
// samples.
func comb(y []float32, buf []float32, at, t0, t1, n int, g0, g1 float32, tap0, tap1, overlap int) {
	t0, t1 = max(t0, combMinPeriod), max(t1, combMinPeriod)
	g00, g01, g02 := g0*combGains[tap0][0], g0*combGains[tap0][1], g0*combGains[tap0][2]
	g10, g11, g12 := g1*combGains[tap1][0], g1*combGains[tap1][1], g1*combGains[tap1][2]
	y = y[:n]
	if g0 == 0 && g1 == 0 {
		// No post-filter, as in most frames of many streams.
		if in := buf[at:][:n]; n > 0 && &y[0] != &in[0] {
			copy(y, in)
		}
		return
	}
	overlap = max(0, min(overlap, n))
	if t0 == t1 && g0 == g1 && tap0 == tap1 {
		overlap = 0 // nothing to fade between
	}
	if overlap > 0 {
		// The taps around both periods move along in registers, as below.
		in := buf[at:][:overlap]
		old := buf[at-t0+2:][:len(in)]
		new := buf[at-t1+2:][:len(in)]
		window := celtWindow[:len(in)]
		out := y[:len(in)]
		a1, a2, a3, a4 := buf[at-t0+1], buf[at-t0], buf[at-t0-1], buf[at-t0-2]
		b1, b2, b3, b4 := buf[at-t1+1], buf[at-t1], buf[at-t1-1], buf[at-t1-2]
		for i, v := range in {
			a0, b0 := old[i], new[i]
			f := window[i] * window[i]
			from := g00*a2 + g01*(a1+a3) + g02*(a0+a4)
			to := g10*b2 + g11*(b1+b3) + g12*(b0+b4)
			out[i] = v + ((1-f)*from + f*to)
			a1, a2, a3, a4 = a0, a1, a2, a3
			b1, b2, b3, b4 = b0, b1, b2, b3
		}
	}
	rest := n - overlap
	if rest <= 0 {
		return
	}
	in := buf[at+overlap:][:rest]
	y = y[overlap:][:len(in)]
	if g1 == 0 {
		if &y[0] != &in[0] {
			copy(y, in)
		}
		return
	}
	// Four samples at a time: the five taps around one period back may include
	// values this loop has written, but none of these four, as the period is at
	// least combMinPeriod. Nothing then passes from one sample to the next.
	from := at + overlap - t1
	taps := buf[from-2:][:len(in)+4]
	y = y[:len(in)]
	for len(in) >= 4 && len(y) >= 4 && len(taps) >= 8 {
		x, v, out := (*[8]float32)(taps), (*[4]float32)(in), (*[4]float32)(y)
		out[0] = v[0] + (g10*x[2] + g11*(x[3]+x[1]) + g12*(x[4]+x[0]))
		out[1] = v[1] + (g10*x[3] + g11*(x[4]+x[2]) + g12*(x[5]+x[1]))
		out[2] = v[2] + (g10*x[4] + g11*(x[5]+x[3]) + g12*(x[6]+x[2]))
		out[3] = v[3] + (g10*x[5] + g11*(x[6]+x[4]) + g12*(x[7]+x[3]))
		taps, in, y = taps[4:], in[4:], y[4:]
	}
	for i, v := range in {
		x := (*[5]float32)(taps[i:])
		y[i] = v + (g10*x[2] + g11*(x[3]+x[1]) + g12*(x[4]+x[0]))
	}
}

// emit de-emphasises the newest n samples of each channel, an even number,
// into pcm.
//
// The filter is y[i] = x[i] + p*y[i-1], with the state m = p*y[i-1] taken two
// samples at a time: the next state is p*p*m plus a part that needs only the
// input, so that each pair of samples waits for one multiplication and one
// addition of the pair before it, not two of each.
func (s *celtDecoder) emit(pcm []float32, n int) {
	const scale = 1.0 / 32768
	const p, pp = preemphasis, preemphasis * preemphasis
	left := s.history(0)[celtHistory-n : celtHistory]
	if s.channels == 2 {
		right := s.history(1)[celtHistory-n:][:len(left)]
		pcm = pcm[:2*len(left)]
		l, r := s.deemph[0], s.deemph[1]
		for len(left) >= 2 && len(right) >= 2 && len(pcm) >= 4 {
			x0, x1, y0, y1 := left[0], left[1], right[0], right[1]
			a, c := x0+l, y0+r
			out := (*[4]float32)(pcm)
			out[0], out[1] = a*scale, c*scale
			out[2], out[3] = (x1+p*a)*scale, (y1+p*c)*scale
			l = pp*l + (pp*x0 + p*x1)
			r = pp*r + (pp*y0 + p*y1)
			left, right, pcm = left[2:], right[2:], pcm[4:]
		}
		s.deemph = [2]float32{flush(l), flush(r)}
		return
	}
	pcm = pcm[:len(left)]
	m := s.deemph[0]
	for len(left) >= 2 && len(pcm) >= 2 {
		x0, x1 := left[0], left[1]
		a := x0 + m
		pcm[0], pcm[1] = a*scale, (x1+p*a)*scale
		m = pp*m + (pp*x0 + p*x1)
		left, pcm = left[2:], pcm[2:]
	}
	s.deemph[0] = flush(m)
}

// flush turns a filter state that has decayed far below audibility into zero,
// before it becomes a subnormal number, which many processors handle slowly.
func flush(v float32) float32 {
	if v < 1e-15 && v > -1e-15 {
		return 0
	}
	return v
}

func (s *celtDecoder) denormalize(freq, x []float32, amp []float32, m int) {
	n := m * celtShort
	i := 0
	for ; i < s.end; i++ {
		g := amp[i]
		band := x[m*int(celtEBands[i]) : m*int(celtEBands[i+1])]
		scale(freq[m*int(celtEBands[i]):], band, g)
	}
	clear(freq[m*int(celtEBands[i]) : n])
}

// amplitudes turns log energies into linear band gains (RFC 8251 8).
func (s *celtDecoder) amplitudes(amp *bandEnergy, e *bandEnergy, channels int) {
	for c := range channels {
		for i := range celtBands {
			var v float32
			if i >= s.start && i < s.end {
				lg := min(32, e[i+c*celtBands]+celtMeans[i])
				v = float32(exp2(float64(lg)))
			}
			amp[i+c*celtBands] = v
		}
	}
}

// conceal fills pcm with n = 120<<lm samples standing in for lost data.
func (s *celtDecoder) conceal(pcm []float32, lm int) {
	n := celtShort << lm
	cc := s.channels
	if s.lost >= 5 || s.start != 0 {
		// Noise at the background level, or decaying from the last energy.
		var amp bandEnergy
		if s.lost >= 5 {
			s.amplitudes(&amp, &s.background, cc)
		} else {
			decay := float32(0.5)
			if s.lost == 0 {
				decay = 1.5
			}
			for c := range cc {
				for i := s.start; i < s.end; i++ {
					s.energy[c*celtBands+i] -= decay
				}
			}
			s.amplitudes(&amp, &s.energy, cc)
		}
		seed := s.seed
		for c := range cc {
			x := s.x[c*n : (c+1)*n]
			clear(x)
			for i := s.start; i < celtBands; i++ {
				band := x[int(celtEBands[i])<<lm : int(celtEBands[i+1])<<lm]
				for j := range band {
					seed = lcgRand(seed)
					band[j] = float32(int32(seed) >> 20)
				}
				renormalize(band, 1)
			}
		}
		s.seed = seed
		for c := range cc {
			freq := s.freq[c*n : (c+1)*n]
			s.denormalize(freq, s.x[c*n:], amp[c*celtBands:], 1<<lm)
			clear(freq[:int(celtEBands[s.start])<<lm])
			// Nothing moves here: the tail is brought to where the frame
			// starts.
			h := s.history(c)
			copy(h[celtHistory-n:][:celtOverlap], h[celtHistory:])
			s.inverse(freq, h[celtHistory-n:], false, lm)
		}
	} else {
		s.concealPitch(n)
	}
	s.emit(pcm, n)
	s.lost++
}

// residual writes to out what is left of the signal after its prediction: x
// holds the signal behind lpcOrder samples of history, newest last. Four
// outputs are worked on at once, each a chain of additions that would
// otherwise wait for itself; each adds in the same order as alone.
func residual(out, x []float32, lpc *[lpcOrder]float32) {
	i := 0
	for ; i+4 <= len(out); i += 4 {
		w := (*[lpcOrder + 4]float32)(x[i:])
		s0, s1, s2, s3 := w[lpcOrder], w[lpcOrder+1], w[lpcOrder+2], w[lpcOrder+3]
		for j, a := range lpc {
			k := lpcOrder - 1 - j
			s0 += a * w[k]
			s1 += a * w[k+1]
			s2 += a * w[k+2]
			s3 += a * w[k+3]
		}
		out[i], out[i+1], out[i+2], out[i+3] = s0, s1, s2, s3
	}
	for ; i < len(out); i++ {
		sum := x[lpcOrder+i]
		for j, a := range lpc {
			sum += a * x[lpcOrder+i-1-j]
		}
		out[i] = sum
	}
}

// concealPitch extends the signal periodically through a linear prediction
// model of the recent past (RFC 6716 4.4).
func (s *celtDecoder) concealPitch(n int) {
	fade := float32(1)
	var pitch int
	if s.lost == 0 {
		const poffset = 720
		s.downsample()
		pitch = poffset - pitchSearch(s.pitch[poffset/2:], s.pitch[:], celtHistory-poffset, poffset-100)
		s.lastPitch = pitch
	} else {
		pitch = s.lastPitch
		fade = 0.8
	}
	pitch = max(combMinPeriod, min(pitch, maxPeriod))
	const ov = celtOverlap
	for c := range s.channels {
		mem := s.history(c)
		out := mem[celtHistory-maxPeriod:]
		exc := s.exc[:]
		copy(exc, out[:maxPeriod])
		lpc := &s.lpc[c]
		if s.lost == 0 {
			var ac [lpcOrder + 1]float32
			autocorrelate(exc, ac[:], celtWindow[:], s.pitch[:])
			ac[0] *= 1.0001
			for i := 1; i <= lpcOrder; i++ {
				ac[i] -= ac[i] * (0.008 * float32(i)) * (0.008 * float32(i))
			}
			levinson(lpc[:], ac[:])
		}
		// The excitation is the residual of the prediction.
		copy(s.fir[:], out[maxPeriod-lpcOrder:maxPeriod])
		copy(s.fir[lpcOrder:], exc)
		residual(exc, s.fir[:], lpc)

		period := min(pitch, maxPeriod/2)
		e1, e2 := float32(1), float32(1)
		for i := range period {
			a, b := exc[maxPeriod-period+i], exc[maxPeriod-2*period+i]
			e1 += a * a
			e2 += b * b
		}
		e1 = min(e1, e2)
		decay := sqrt32(e1 / e2)

		length := n + 2*ov
		e := s.e[:length]
		offset := maxPeriod - pitch
		var s1 float32
		for i := range e {
			if offset+i >= maxPeriod {
				offset -= pitch
				decay *= decay
			}
			e[i] = decay * exc[offset+i]
			t := out[offset+i]
			s1 += t * t
		}
		// The prediction filter, run on the excitation from where the signal
		// stands. y holds its output behind its history, newest last.
		y := &s.fir
		copy(y[:], out[maxPeriod-lpcOrder:maxPeriod])
		for done := 0; done < length; {
			part := e[done:min(done+maxPeriod, length)]
			for i, v := range part {
				sum := fade * v
				w := (*[lpcOrder]float32)(y[i:])
				for j, a := range lpc {
					sum -= a * w[lpcOrder-1-j]
				}
				y[lpcOrder+i] = sum
				part[i] = sum
			}
			copy(y[:], y[len(part):len(part)+lpcOrder])
			done += len(part)
		}
		var s2 float32
		for _, v := range e {
			s2 += v * v
		}
		// An unstable prediction would blow up: check the energy.
		if !(s1 > 0.2*s2) {
			clear(e)
		} else if s1 < s2 {
			ratio := sqrt32((s1 + 1) / (s2 + 1))
			for i := range e {
				e[i] *= ratio
			}
		}

		// Pre-filter the overlap the post-filter will see again.
		comb(out[maxPeriod:], out, maxPeriod, s.period, s.period, ov, s.gain, s.gain, s.tapset, s.tapset, 0)
		copy(out[:maxPeriod+ov-n], out[n:])
		for i := range ov / 2 {
			t := celtWindow[i]*e[n+ov-1-i] + celtWindow[ov-i-1]*e[n+i]
			out[maxPeriod+i] = celtWindow[ov-i-1] * t
			out[maxPeriod+ov-i-1] = celtWindow[i] * t
		}
		copy(out[maxPeriod-n:maxPeriod], e)
		var tail [ov]float32
		comb(tail[:], out, maxPeriod, s.period, s.period, ov, -s.gain, -s.gain, s.tapset, s.tapset, 0)
		copy(out[maxPeriod:], tail[:])
	}
}

// decodeFrame decodes one CELT frame of n = 120<<lm samples into pcm,
// interleaved for s.channels. d is positioned at the start of CELT's data,
// whose end is the end of d's buffer; with d nil the frame is concealed.
func (s *celtDecoder) decodeFrame(d *rangeDecoder, pcm []float32, n int) {
	lm := 0
	for celtShort<<lm < n {
		lm++
	}
	m := 1 << lm
	if d == nil || len(d.buf) <= 1 {
		s.conceal(pcm, lm)
		return
	}
	cc, c := s.channels, s.streamChannels
	start, end := s.start, s.end
	if c == 1 {
		for i := range celtBands {
			s.energy[i] = max(s.energy[i], s.energy[celtBands+i])
		}
	}

	length := len(d.buf)
	total := length * 8
	tell := d.tell()
	silence := tell >= total || tell == 1 && d.bitLogp(15)
	if silence {
		tell = total
		d.total += tell - d.tell()
	}
	var postGain float32
	postPitch, postTapset := 0, 0
	if start == 0 && tell+16 <= total {
		if d.bitLogp(1) {
			octave := int(d.uint(6))
			postPitch = 16<<octave + int(d.bits(uint(4+octave))) - 1
			qg := d.bits(3)
			if d.tell()+2 <= total {
				postTapset = d.icdf(celtTapsetICDF[:], 2)
			}
			postGain = 0.09375 * float32(qg+1)
		}
		tell = d.tell()
	}
	transient := 0
	if lm > 0 && tell+3 <= total {
		if d.bitLogp(3) {
			transient = 1
		}
		tell = d.tell()
	}
	intra := 0
	if tell+3 <= total && d.bitLogp(3) {
		intra = 1
	}
	coarseEnergy(d, &s.energy, start, end, intra, c, lm)

	var tfRes, caps, offsets bandInts
	timeFrequency(d, &tfRes, start, end, transient, lm)

	spread := 2
	if d.tell()+4 <= total {
		spread = d.icdf(celtSpreadICDF[:], 5)
	}

	for i := range celtBands {
		caps[i] = (int(celtCacheCaps[celtBands*(2*lm+c-1)+i]) + 64) * c * (width(i) << lm) >> 2
	}
	dynLogp := 6
	total8 := total << bitRes
	tell = d.tellFrac()
	for i := start; i < end; i++ {
		w := c * width(i) << lm
		quanta := min(w<<bitRes, max(6<<bitRes, w))
		logp := dynLogp
		boost := 0
		for tell+logp<<bitRes < total8 && boost < caps[i] {
			flag := d.bitLogp(uint(logp))
			tell = d.tellFrac()
			if !flag {
				break
			}
			boost += quanta
			total8 -= quanta
			logp = 1
		}
		offsets[i] = boost
		if boost > 0 {
			dynLogp = max(2, dynLogp-1)
		}
	}
	trim := 5
	if tell+6<<bitRes <= total8 {
		trim = d.icdf(celtTrimICDF[:], 7)
	}
	avail := length*8<<bitRes - d.tellFrac() - 1
	antiRsv := 0
	if transient != 0 && lm >= 2 && avail >= (lm+2)<<bitRes {
		antiRsv = 1 << bitRes
	}
	avail -= antiRsv
	var a allocation
	allocate(&a, d, start, end, &offsets, &caps, trim, avail, c, lm)
	fineEnergy(d, &s.energy, &a, start, end, c)

	var masks [2 * celtBands]uint8
	clear(s.x[:c*n])
	s.allBands(d, &a, &tfRes, &masks, transient != 0, spread, length*(8<<bitRes)-antiRsv, lm, c)

	antiOn := false
	if antiRsv > 0 {
		antiOn = d.bits(1) != 0
	}
	finalEnergy(d, &s.energy, &a, start, end, length*8-d.tell(), c)
	if antiOn {
		s.antiCollapse(&masks, &a.pulses, lm, c)
	}
	var amp bandEnergy
	s.amplitudes(&amp, &s.energy, c)
	if silence {
		clear(amp[:])
		for i := range c * celtBands {
			s.energy[i] = -28
		}
	}
	for ch := range c {
		s.denormalize(s.freq[ch*n:(ch+1)*n], s.x[ch*n:], amp[ch*celtBands:], m)
	}
	s.advance(n)
	for ch := range c {
		clear(s.freq[ch*n : ch*n+m*int(celtEBands[start])])
	}
	if cc == 2 && c == 1 {
		copy(s.freq[n:2*n], s.freq[:n])
	}
	if cc == 1 && c == 2 {
		for i := range n {
			s.freq[i] = 0.5 * (s.freq[i] + s.freq[n+i])
		}
	}
	// The tail of the last frame overlaps the start of this one.
	for ch := range cc {
		s.inverse(s.freq[ch*n:(ch+1)*n], s.history(ch)[celtHistory-n:], transient != 0, lm)
	}

	for ch := range cc {
		s.period = max(s.period, combMinPeriod)
		s.periodOld = max(s.periodOld, combMinPeriod)
		buf := s.history(ch)[:]
		at := celtHistory - n
		// The filter is recursive, so it runs in place.
		comb(buf[at:], buf, at, s.periodOld, s.period, celtShort, s.gainOld, s.gain, s.tapsetOld, s.tapset, celtOverlap)
		if lm != 0 {
			at += celtShort
			comb(buf[at:], buf, at, s.period, postPitch, n-celtShort, s.gain, postGain, s.tapset, postTapset, celtOverlap)
		}
	}
	s.periodOld, s.gainOld, s.tapsetOld = s.period, s.gain, s.tapset
	s.period, s.gain, s.tapset = postPitch, postGain, postTapset
	if lm != 0 {
		s.periodOld, s.gainOld, s.tapsetOld = s.period, s.gain, s.tapset
	}

	if c == 1 {
		copy(s.energy[celtBands:], s.energy[:celtBands])
	}
	if transient == 0 {
		s.logE2 = s.logE
		s.logE = s.energy
		for i := range s.background {
			s.background[i] = min(s.background[i]+float32(m)*0.001, s.energy[i])
		}
	} else {
		for i := range s.logE {
			s.logE[i] = min(s.logE[i], s.energy[i])
		}
	}
	for ch := range 2 {
		for i := range celtBands {
			if i >= start && i < end {
				continue
			}
			j := ch*celtBands + i
			s.energy[j] = 0
			s.logE[j], s.logE2[j] = -28, -28
		}
	}
	s.seed = d.rng
	s.emit(pcm, n)
	s.lost = 0
}

// allBands decodes the shape of every coded band (RFC 6716 4.3.4).
func (s *celtDecoder) allBands(d *rangeDecoder, a *allocation, tfRes *bandInts,
	masks *[2 * celtBands]uint8, transient bool, spread, total, lm, channels int) {
	m := 1 << lm
	n := m * celtShort
	blocks := 1
	if transient {
		blocks = m
	}
	start, end := s.start, s.end
	clear(s.norm[:])
	norm := s.norm[:celtMaxFrame]
	norm2 := s.norm[celtMaxFrame:]
	q := &s.bands
	q.d, q.spread, q.intensity, q.seed = d, spread, a.intensity, s.seed
	balance := a.balance
	dual := a.dual
	lowbandAt := 0
	update := true
	for i := start; i < end; i++ {
		first := m * int(celtEBands[i])
		size := m * width(i)
		x := s.x[first : first+size]
		var y []float32
		if channels == 2 {
			y = s.x[n+first : n+first+size]
		}
		tell := d.tellFrac()
		if i != start {
			balance -= tell
		}
		q.remaining = total - tell - 1
		b := 0
		if i < a.coded {
			share := balance / min(3, a.coded-i)
			b = max(0, min(16383, min(q.remaining+1, a.pulses[i]+share)))
		}
		if (first-size >= m*int(celtEBands[start]) || i == start+1) && (update || lowbandAt == 0) {
			lowbandAt = i
		}
		if i == start+1 {
			// Repeat part of the first band so the second can fold
			// onto it (RFC 8251 9).
			n1, n2 := m*width(start), m*width(start+1)
			off := m * int(celtEBands[start])
			if n2 > n1 {
				copy(norm[off+n1:off+n2], norm[off+2*n1-n2:off+n1])
				if channels == 2 {
					copy(norm2[off+n1:off+n2], norm2[off+2*n1-n2:off+n1])
				}
			}
		}
		q.band, q.tfChange = i, tfRes[i]

		effective := -1
		xm, ym := 1<<blocks-1, 1<<blocks-1
		if lowbandAt != 0 && (spread != aggressive || blocks > 1 || q.tfChange < 0) {
			effective = max(m*int(celtEBands[start]), m*int(celtEBands[lowbandAt])-size)
			from := lowbandAt - 1
			for m*int(celtEBands[from]) > effective {
				from--
			}
			to := lowbandAt
			for to < i && m*int(celtEBands[to]) < effective+size {
				to++
			}
			xm, ym = 0, 0
			for f := from; ; {
				xm |= int(masks[f*channels])
				ym |= int(masks[f*channels+channels-1])
				if f++; f >= to {
					break
				}
			}
		}
		if dual && i == a.intensity {
			dual = false
			for j := m * int(celtEBands[start]); j < first; j++ {
				norm[j] = 0.5 * (norm[j] + norm2[j])
			}
		}
		var low, low2 []float32
		if effective >= 0 {
			low, low2 = norm[effective:effective+size], norm2[effective:effective+size]
		}
		// No band folds from the last one, so it is not kept.
		var out, out2 []float32
		if i < end-1 {
			out, out2 = norm[first:first+size], norm2[first:first+size]
		}
		if dual {
			xm = q.quant(x, nil, b/2, blocks, low, lm, out, 1, s.scratch[:], xm)
			ym = q.quant(y, nil, b/2, blocks, low2, lm, out2, 1, s.scratch[:], ym)
		} else {
			xm = q.quant(x, y, b, blocks, low, lm, out, 1, s.scratch[:], xm|ym)
			ym = xm
		}
		masks[i*channels] = uint8(xm)
		masks[i*channels+channels-1] = uint8(ym)
		balance += a.pulses[i] + tell
		update = b > size<<bitRes
	}
	s.seed = q.seed
	q.d = nil
}

// antiCollapse puts noise into short blocks that got no pulses (RFC 6716
// 4.3.5).
func (s *celtDecoder) antiCollapse(masks *[2 * celtBands]uint8, pulses *bandInts, lm, channels int) {
	seed := s.seed
	size := celtShort << lm
	for i := s.start; i < s.end; i++ {
		n0 := width(i)
		depth := (1 + pulses[i]) / (n0 << lm)
		thresh := 0.5 * float32(math.Exp2(float64(-0.125*float32(depth))))
		scale := 1 / sqrt32(float32(n0<<lm))
		for c := range channels {
			prev1, prev2 := s.logE[c*celtBands+i], s.logE2[c*celtBands+i]
			if channels == 1 {
				prev1 = max(prev1, s.logE[celtBands+i])
				prev2 = max(prev2, s.logE2[celtBands+i])
			}
			diff := max(0, s.energy[c*celtBands+i]-min(prev1, prev2))
			r := 2 * float32(math.Exp2(float64(-diff)))
			if lm == 3 {
				r *= 1.41421356
			}
			r = min(thresh, r) * scale
			x := s.x[c*size+int(celtEBands[i])<<lm:][:n0<<lm]
			fill := false
			for k := range 1 << lm {
				if masks[i*channels+c]&(1<<k) != 0 {
					continue
				}
				for j := range n0 {
					seed = lcgRand(seed)
					v := -r
					if seed&0x8000 != 0 {
						v = r
					}
					x[j<<lm+k] = v
				}
				fill = true
			}
			if fill {
				renormalize(x, 1)
			}
		}
	}
}

// exp2Table holds 2^(i/64).
var exp2Table = func() (t [64]float64) {
	for i := range t {
		t[i] = math.Exp2(float64(i) / 64)
	}
	return t
}()

// exp2 is math.Exp2 for x of at most 32, to about 1e-13, which is far finer
// than the float32 it becomes: a table for the multiples of 1/64 and a short
// series for the rest.
func exp2(x float64) float64 {
	// Below this the float32 is zero.
	x = max(x, -200)
	n := int(x*64+16384.5) - 16384 // the nearest multiple
	r := (x - float64(n)*(1.0/64)) * math.Ln2
	p := 1 + r*(1+r*(1.0/2+r*(1.0/6+r*(1.0/24))))
	return math.Float64frombits(math.Float64bits(exp2Table[n&63])+uint64(n>>6)<<52) * p
}
