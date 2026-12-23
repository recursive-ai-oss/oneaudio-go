package opus

// The decoder of one Opus stream: the two layers, their combination and the
// transitions between modes (RFC 6716 4.5).

const (
	ms2_5 = 120
	ms5   = 240
	ms10  = 480
	ms20  = 960
	ms60  = 2880
)

// streamDecoder decodes to one or two channels.
type streamDecoder struct {
	index    int  // of the stream within the packet
	dirty    bool // silk and celt hold history, to be cleared by reset
	channels int
	silk     silkDecoder
	celt     celtDecoder
	rd       rangeDecoder

	toc            toc // of the last packet
	prevMode       int
	prevRedundancy bool
	finalRange     uint32 // of the range decoder, to check against an encoder
	silkParams     silkParams

	pcmSILK    [2 * ms60]int16
	transition [2 * ms5]float32
	redundant  [2 * ms5]float32
}

func (s *streamDecoder) init(channels int) {
	s.channels = channels
	s.celt.channels, s.celt.streamChannels, s.celt.end = channels, channels, celtBands
	s.reset()
}

// reset forgets the stream so far. It costs little when nothing has been
// decoded since the last time, which keeps a chain of empty links cheap.
func (s *streamDecoder) reset() {
	s.celt.streamChannels, s.celt.start, s.celt.end = s.channels, 0, celtBands
	if s.dirty {
		s.silk.reset()
		s.silk.outChannels, s.silk.inChannels = 0, 0
		s.celt.reset()
		s.dirty = false
	}
	s.toc = toc{samples: ms20, channels: s.channels}
	s.prevMode, s.prevRedundancy = 0, false
	s.silkParams = silkParams{outChannels: s.channels, channels: s.channels, fsKHz: 16}
}

// fade cross-fades from a to b over 2.5 ms with the squared CELT window.
func (s *streamDecoder) fade(out, a, b []float32) {
	for c := range s.channels {
		for i := range ms2_5 {
			j := i*s.channels + c
			w := celtWindow[i] * celtWindow[i]
			out[j] = w*b[j] + (1-w)*a[j]
		}
	}
}

// decode decodes one Opus frame, or conceals size samples when data holds no
// frame, into pcm. It returns the number of samples per channel.
func (s *streamDecoder) decode(data []byte, pcm []float32, size int) int {
	s.dirty = true
	ch := s.channels
	if len(data) <= 1 {
		if data != nil {
			size = min(size, s.toc.samples)
		}
		data = nil
	}
	audio, mode := s.toc.samples, s.toc.mode
	if data != nil {
		s.rd.init(data)
	} else {
		audio = size
		if s.prevMode == 0 {
			clear(pcm[:audio*ch])
			return audio
		}
		mode = s.prevMode
		// CELT conceals at most 20 ms at a time.
		if mode != modeSILK && audio > ms20 {
			for done := 0; done < audio; {
				done += s.decode(nil, pcm[done*ch:], min(ms20, audio-done))
			}
			return audio
		}
	}

	transition := data != nil && s.prevMode > 0 &&
		(mode == modeCELT && s.prevMode != modeCELT && !s.prevRedundancy ||
			mode != modeCELT && s.prevMode == modeCELT)
	if transition && mode == modeCELT {
		s.decode(nil, s.transition[:], min(ms5, audio))
	}

	if mode != modeCELT {
		if s.prevMode == modeCELT {
			s.silk.reset()
		}
		if data != nil {
			rate := 16
			if mode == modeSILK {
				switch s.toc.bandwidth {
				case bandNarrow:
					rate = 8
				case bandMedium:
					rate = 12
				}
			}
			s.silkParams.channels, s.silkParams.fsKHz = s.toc.channels, rate
		}
		p := s.silkParams
		// A SILK frame lasts at least 10 ms and at most 60.
		p.ms = max(10, min(audio/48, 60))
		rd := &s.rd
		if data == nil {
			rd = nil
		}
		s.silk.decode(rd, p, s.pcmSILK[:])
	}

	// The redundant CELT frame that smooths a change of mode (4.5.1).
	redundancy, celtToSILK := false, false
	var redundantData []byte
	var redundantRange uint32
	if data != nil && mode != modeCELT {
		need := 17
		if mode == modeHybrid {
			need = 37
		}
		if s.rd.tell()+need <= 8*len(data) {
			redundancy = mode != modeHybrid || s.rd.bitLogp(12)
		}
		if redundancy {
			celtToSILK = s.rd.bitLogp(1)
			var n int
			if mode == modeHybrid {
				n = int(s.rd.uint(256)) + 2
			} else {
				n = len(data) - (s.rd.tell()+7)>>3
			}
			rest := len(data) - n
			if n < 0 || rest*8 < s.rd.tell() {
				rest, n, redundancy = 0, 0, false
			}
			redundantData = data[rest : rest+n]
			data = data[:rest]
			s.rd.buf = s.rd.buf[:len(s.rd.buf)-n]
		}
	}

	start := 0
	if mode != modeCELT {
		start = 17
	}
	s.celt.end = [5]int{13, 17, 17, 19, 21}[s.toc.bandwidth]
	s.celt.streamChannels = s.toc.channels
	if redundancy {
		transition = false
	}
	if transition && mode != modeCELT {
		s.decode(nil, s.transition[:], min(ms5, audio))
	}

	if redundancy && celtToSILK {
		s.celt.start = 0
		redundantRange = s.redundantFrame(redundantData)
	}
	s.celt.start = start

	added := false // whether SILK is already in pcm
	if mode != modeSILK {
		if mode != s.prevMode && s.prevMode > 0 && !s.prevRedundancy {
			s.celt.reset()
		}
		var rd *rangeDecoder
		if data != nil {
			rd = &s.rd
		}
		s.celt.decodeFrame(rd, pcm[:audio*ch], min(ms20, audio))
	} else {
		// SILK alone is converted straight into pcm, unless CELT has a
		// hybrid frame to fade out under it.
		if s.prevMode != modeHybrid {
			for i, v := range s.pcmSILK[:audio*ch] {
				pcm[i] = float32(v) * (1.0 / 32768)
			}
			added = true
		} else {
			clear(pcm[:audio*ch])
		}
		// Let CELT fade out after hybrid frames.
		if s.prevMode == modeHybrid && !(redundancy && celtToSILK && s.prevRedundancy) {
			s.celt.start = 0
			var silence rangeDecoder
			silence.init(silentFrame)
			s.celt.decodeFrame(&silence, pcm[:ms2_5*ch], ms2_5)
		}
	}

	if mode != modeCELT && !added {
		for i, v := range s.pcmSILK[:audio*ch] {
			pcm[i] += float32(v) * (1.0 / 32768)
		}
	}

	if redundancy && !celtToSILK {
		s.celt.reset()
		s.celt.start = 0
		redundantRange = s.redundantFrame(redundantData)
		tail := pcm[(audio-ms2_5)*ch:]
		s.fade(tail, tail, s.redundant[ms2_5*ch:])
	}
	if redundancy && celtToSILK {
		copy(pcm[:ms2_5*ch], s.redundant[:])
		s.fade(pcm[ms2_5*ch:], s.redundant[ms2_5*ch:], pcm[ms2_5*ch:])
	}
	if transition {
		if audio >= ms5 {
			copy(pcm[:ms2_5*ch], s.transition[:])
			s.fade(pcm[ms2_5*ch:], s.transition[ms2_5*ch:], pcm[ms2_5*ch:])
		} else {
			s.fade(pcm, s.transition[:], pcm)
		}
	}
	s.finalRange = 0
	if data != nil && len(data) > 1 {
		s.finalRange = s.rd.rng ^ redundantRange
	}
	s.prevMode = mode
	s.prevRedundancy = redundancy && !celtToSILK
	return audio
}

var silentFrame = []byte{0xff, 0xff}

// redundantFrame decodes a 5 ms CELT frame into s.redundant.
func (s *streamDecoder) redundantFrame(data []byte) uint32 {
	var rd rangeDecoder
	rd.init(data)
	s.celt.decodeFrame(&rd, s.redundant[:ms5*s.channels], ms5)
	return s.celt.seed
}
