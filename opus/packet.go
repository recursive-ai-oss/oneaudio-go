package opus

// Packet framing (RFC 6716 3) and the self-delimiting framing that
// multistream packets use (RFC 6716 appendix B).

const (
	modeSILK = iota + 1
	modeHybrid
	modeCELT
)

const (
	bandNarrow = iota
	bandMedium
	bandWide
	bandSuperWide
	bandFull
)

const (
	maxFrameBytes   = 1275
	maxPacketFrames = 48
	maxPacketLength = 5760 // 120 ms at 48 kHz
)

// toc is what the first byte of a packet says (RFC 6716 3.1).
type toc struct {
	mode      int
	bandwidth int
	samples   int // per frame, at 48 kHz
	channels  int
}

func parseTOC(b byte) toc {
	t := toc{channels: 1}
	if b&0x04 != 0 {
		t.channels = 2
	}
	config := int(b >> 3)
	switch {
	case config < 12:
		t.mode, t.bandwidth = modeSILK, config/4
		t.samples = [4]int{480, 960, 1920, 2880}[config%4]
	case config < 16:
		t.mode, t.bandwidth = modeHybrid, bandSuperWide+(config-12)/2
		t.samples = 480 << (config & 1)
	default:
		t.mode = modeCELT
		t.bandwidth = [4]int{bandNarrow, bandWide, bandSuperWide, bandFull}[(config-16)/4]
		t.samples = 120 << (config % 4)
	}
	return t
}

// packet is one parsed Opus packet; its frames alias the input.
type packet struct {
	toc
	count  int
	frames [maxPacketFrames][]byte
}

// frameLength reads a frame length (RFC 6716 3.2.1) and returns it with the
// bytes it took, or 0 bytes when data is too short.
func frameLength(data []byte) (size, n int) {
	switch {
	case len(data) < 1:
		return 0, 0
	case data[0] < 252:
		return int(data[0]), 1
	case len(data) < 2:
		return 0, 0
	}
	return 4*int(data[1]) + int(data[0]), 2
}

// parse splits data into frames and returns the bytes the packet occupies,
// which with selfDelimited may be fewer than len(data). ok is false for a
// packet that breaks a rule of RFC 6716 3.4.
func (p *packet) parse(data []byte, selfDelimited bool) (used int, ok bool) {
	if len(data) < 1 {
		return 0, false
	}
	p.toc = parseTOC(data[0])
	code := data[0] & 3
	at := 1
	padding := 0
	var sizes [maxPacketFrames]int
	vbr := false
	switch code {
	case 0:
		p.count = 1
	case 1:
		p.count = 2
	case 2:
		p.count, vbr = 2, true
	case 3:
		if len(data) < 2 {
			return 0, false
		}
		c := data[1]
		at = 2
		p.count, vbr = int(c&0x3f), c&0x80 != 0
		if p.count == 0 || p.count*p.samples > maxPacketLength {
			return 0, false
		}
		if c&0x40 != 0 {
			for {
				if at >= len(data) {
					return 0, false
				}
				v := int(data[at])
				at++
				if v < 255 {
					padding += v
					break
				}
				padding += 254
				if padding > len(data) { // RFC 8251 4
					return 0, false
				}
			}
		}
	}

	// The lengths that are written out.
	sum := 0
	if vbr {
		for i := range p.count - 1 {
			size, n := frameLength(data[at:])
			if n == 0 {
				return 0, false
			}
			at += n
			sizes[i] = size
			sum += size
		}
	}
	if selfDelimited {
		size, n := frameLength(data[at:])
		if n == 0 {
			return 0, false
		}
		at += n
		if vbr {
			sizes[p.count-1] = size
			sum += size
		} else {
			for i := range p.count {
				sizes[i] = size
			}
			sum = size * p.count
		}
		if sum > len(data)-at-padding {
			return 0, false
		}
	} else {
		rest := len(data) - at - padding - sum
		if rest < 0 {
			return 0, false
		}
		if vbr {
			sizes[p.count-1] = rest
		} else {
			if rest%p.count != 0 {
				return 0, false
			}
			for i := range p.count {
				sizes[i] = rest / p.count
			}
		}
	}
	for i := range p.count {
		if sizes[i] > maxFrameBytes {
			return 0, false
		}
		p.frames[i] = data[at : at+sizes[i]]
		at += sizes[i]
	}
	return at + padding, true
}
