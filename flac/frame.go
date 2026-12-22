package flac

const maxBlockSize = 65535

// frameDecoder decodes frames into buffers sized once from the stream's
// largest block.
type frameDecoder struct {
	channels, bps int
	maxBlock      int
	out           []int32    // interleaved samples of the last frame
	work          [2][]int64 // one subframe each; a side channel needs 33 bits
	br            bitReader
}

func (d *frameDecoder) init(channels, bps, maxBlock int) {
	d.channels, d.bps, d.maxBlock = channels, bps, maxBlock
	d.out = make([]int32, maxBlock*channels)
	d.work[0] = make([]int64, maxBlock)
	d.work[1] = make([]int64, maxBlock)
}

// bufferBytes is what init allocates.
func bufferBytes(channels, maxBlock int) int { return maxBlock * (4*channels + 16) }

// decode decodes the subframes and footer of the frame at the start of b, whose
// header is h and has d's channel count and bit depth and at most maxBlock
// samples. It returns the length of the frame, or, when it fails, the number of
// bytes it looked at.
func (d *frameDecoder) decode(b []byte, h *header) (int, status) {
	br := &d.br
	*br = bitReader{b: b, pos: h.size}
	n := h.blockSize
	for c := range d.channels {
		width := d.bps
		w := d.work[0][:n]
		switch {
		case h.assignment == 8 && c == 1, h.assignment == 9 && c == 0, h.assignment == 10 && c == 1:
			width++ // the side channel (RFC 9639 9.2.3)
		}
		if h.assignment >= 8 && c == 1 {
			w = d.work[1][:n]
		}
		if st := d.subframe(w, width); st != ok {
			return br.offset(), st
		}
		if h.assignment < 8 {
			for i, v := range w {
				d.out[i*d.channels+c] = int32(v)
			}
		}
	}

	// Zero bits pad to a byte, then the CRC-16 of the whole frame.
	br.read(br.n & 7)
	end := br.offset()
	if br.short || end+2 > len(b) {
		return len(b), shortData
	}
	if crc16(b[:end]) != uint16(b[end])<<8|uint16(b[end+1]) {
		return end + 2, corrupt
	}
	if h.assignment >= 8 && !d.decorrelate(h.assignment, n) {
		return end + 2, corrupt
	}
	return end + 2, ok
}

// decorrelate turns the two stereo subframes into left and right (RFC 9639 4.2)
// and reports whether both fit the bit depth.
func (d *frameDecoder) decorrelate(assignment, n int) bool {
	a, b := d.work[0][:n], d.work[1][:n]
	out := d.out[:2*n]
	limit := int64(1) << (d.bps - 1)
	var over uint64
	for i := range a {
		var l, r int64
		switch assignment {
		case 8: // left, side
			l, r = a[i], a[i]-b[i]
		case 9: // side, right
			l, r = a[i]+b[i], b[i]
		default: // mid, side
			mid, side := a[i]<<1|b[i]&1, b[i]
			l, r = (mid+side)>>1, (mid-side)>>1
		}
		over |= uint64(l+limit) | uint64(r+limit)
		out[2*i], out[2*i+1] = int32(l), int32(r)
	}
	// 2*limit is a power of two, so any value out of range sets a higher bit.
	return over < uint64(2*limit)
}

// subframe decodes one channel of width bits per sample into s (RFC 9639 9.2).
func (d *frameDecoder) subframe(s []int64, width int) status {
	br := &d.br
	head := br.read(8)
	if head&0x80 != 0 {
		return d.fail()
	}
	kind := int(head >> 1)
	wasted := 0
	if head&1 != 0 {
		k := br.unary()
		if k >= uint64(width-1) {
			return d.fail()
		}
		wasted = int(k) + 1
		width -= wasted
	}
	switch {
	case kind == 0: // constant
		v := br.signed(uint(width))
		for i := range s {
			s[i] = v
		}
	case kind == 1: // verbatim
		for i := range s {
			s[i] = br.signed(uint(width))
		}
	case kind >= 8 && kind <= 12: // fixed predictor
		if st := d.fixed(s, width, kind-8); st != ok {
			return st
		}
	case kind >= 32: // linear predictor
		if st := d.lpc(s, width, kind-31); st != ok {
			return st
		}
	default:
		return d.fail()
	}
	if br.short {
		return shortData
	}
	if wasted > 0 {
		for i := range s {
			s[i] <<= wasted
		}
	}
	return ok
}

// fail tells truncation from corruption: a value read past the end is zero and
// may itself be what looked wrong.
func (d *frameDecoder) fail() status {
	if d.br.short {
		return shortData
	}
	return corrupt
}

func (d *frameDecoder) warmup(s []int64, width, order int) bool {
	if order > len(s) {
		return false
	}
	for i := range order {
		s[i] = d.br.signed(uint(width))
	}
	return true
}

func (d *frameDecoder) fixed(s []int64, width, order int) status {
	if !d.warmup(s, width, order) {
		return d.fail()
	}
	if st := d.residual(s, order); st != ok {
		return st
	}
	limit := int64(1) << (width - 1)
	var over uint64
	// Each sample is checked before it predicts another, so no sum overflows.
	for i := order; i < len(s); i++ {
		v := s[i]
		switch order {
		case 1:
			v += s[i-1]
		case 2:
			v += 2*s[i-1] - s[i-2]
		case 3:
			v += 3*s[i-1] - 3*s[i-2] + s[i-3]
		case 4:
			v += 4*s[i-1] - 6*s[i-2] + 4*s[i-3] - s[i-4]
		}
		s[i] = v
		if over |= uint64(v + limit); over >= uint64(2*limit) {
			return d.fail()
		}
	}
	return ok
}

func (d *frameDecoder) lpc(s []int64, width, order int) status {
	if !d.warmup(s, width, order) {
		return d.fail()
	}
	br := &d.br
	precision := uint(br.read(4)) + 1
	shift := br.signed(5)
	if precision == 16 || shift < 0 {
		return d.fail()
	}
	var coefs [32]int64
	for i := range order {
		coefs[order-1-i] = br.signed(precision) // oldest sample first
	}
	if st := d.residual(s, order); st != ok {
		return st
	}
	limit := int64(1) << (width - 1)
	c := coefs[:order]
	// With samples in range the sum fits: 32 terms of at most 2^32 * 2^14.
	for i := order; i < len(s); i++ {
		past := s[i-order : i][:len(c)]
		var sum int64
		for j, coef := range c {
			sum += coef * past[j]
		}
		v := s[i] + sum>>uint(shift)
		s[i] = v
		if uint64(v+limit) >= uint64(2*limit) {
			return d.fail()
		}
	}
	return ok
}

// residual reads the Rice coded residual into s[order:] (RFC 9639 9.2.7).
func (d *frameDecoder) residual(s []int64, order int) status {
	br := &d.br
	method := br.read(2)
	if method > 1 {
		return d.fail()
	}
	paramBits := 4 + uint(method)
	escape := uint64(1)<<paramBits - 1
	partitionOrder := uint(br.read(4))
	size := len(s) >> partitionOrder
	if size<<partitionOrder != len(s) || size < order {
		return d.fail()
	}
	i := order
	for p := range 1 << partitionOrder {
		part := s[i : (p+1)*size]
		i = (p + 1) * size
		param := br.read(paramBits)
		if param == escape {
			width := uint(br.read(5))
			for j := range part {
				part[j] = br.signed(width)
			}
		} else {
			k := uint(param)
			// A residual is a 32-bit number other than the most negative one.
			maxQuotient := uint64(0xfffffffe) >> k
			for j := range part {
				q := br.unary()
				folded := q<<k | br.read(k)
				if q > maxQuotient || folded > 0xfffffffe {
					return d.fail()
				}
				part[j] = int64(folded>>1) ^ -int64(folded&1)
			}
		}
		if br.short {
			return shortData
		}
	}
	return ok
}
