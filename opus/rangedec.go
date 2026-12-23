package opus

import "math/bits"

// The range decoder of RFC 6716 4.1. Range coded symbols are read from the
// front of the frame and raw bits from its end; reading past either end gives
// zeros, so no input can take it out of bounds.

const (
	codeBottom = 1 << 23
	bitRes     = 3 // fractional bits of tellFrac
)

type rangeDecoder struct {
	buf    []byte
	off    int // next byte from the front
	endOff int // bytes taken from the back
	window uint32
	nbits  int // raw bits held in window
	total  int // bits used so far, for tell
	rng    uint32
	val    uint32
	ext    uint32
	rem    int
}

func (d *rangeDecoder) init(buf []byte) {
	*d = rangeDecoder{buf: buf, total: 9, rng: 128}
	d.rem = d.readByte()
	d.val = d.rng - 1 - uint32(d.rem>>1)
	d.normalize()
}

func (d *rangeDecoder) readByte() int {
	if d.off < len(d.buf) {
		d.off++
		return int(d.buf[d.off-1])
	}
	return 0
}

func (d *rangeDecoder) normalize() {
	for d.rng <= codeBottom {
		d.total += 8
		d.rng <<= 8
		prev := d.rem
		d.rem = d.readByte()
		sym := (prev<<8 | d.rem) >> 1
		d.val = ((d.val << 8) + uint32(255&^sym)) & (1<<31 - 1)
	}
}

// decode returns the cumulative frequency of the next symbol out of ft. It must
// be followed by update.
func (d *rangeDecoder) decode(ft uint32) uint32 {
	d.ext = d.rng / ft
	s := d.val / d.ext
	return ft - min(s+1, ft)
}

func (d *rangeDecoder) decodeBin(n uint) uint32 {
	d.ext = d.rng >> n
	s := d.val / d.ext
	return 1<<n - min(s+1, 1<<n)
}

func (d *rangeDecoder) update(fl, fh, ft uint32) {
	s := d.ext * (ft - fh)
	d.val -= s
	if fl > 0 {
		d.rng = d.ext * (fh - fl)
	} else {
		d.rng -= s
	}
	d.normalize()
}

// bitLogp decodes a bit that is one with probability 1/2^logp.
func (d *rangeDecoder) bitLogp(logp uint) bool {
	s := d.rng >> logp
	one := d.val < s
	if one {
		d.rng = s
	} else {
		d.val -= s
		d.rng -= s
	}
	d.normalize()
	return one
}

// icdf decodes a symbol from an inverse cumulative distribution scaled to
// 2^ftb, which ends in zero.
func (d *rangeDecoder) icdf(icdf []uint8, ftb uint) int {
	s, val := d.rng, d.val
	r := s >> ftb
	// The zero at the end of the table stops the search, as no value is below
	// zero.
	for i, f := range icdf {
		t := s
		s = r * uint32(f)
		if val >= s {
			d.val = val - s
			d.rng = t - s
			d.normalize()
			return i
		}
	}
	return len(icdf) - 1
}

// binary is icdf for a table of two symbols, f and zero, scaled to 2^8. It
// reports whether the symbol is the second.
func (d *rangeDecoder) binary(f uint8) bool {
	s := (d.rng >> 8) * uint32(f)
	one := d.val < s
	if one {
		d.rng = s
	} else {
		d.val -= s
		d.rng -= s
	}
	d.normalize()
	return one
}

// second decodes a symbol as binary does and returns 1 when it is the first
// and 0 when it is the second, without a branch on it.
func (d *rangeDecoder) second(f uint8) int {
	s := (d.rng >> 8) * uint32(f)
	rest, below := bits.Sub32(d.val, s, 0)
	one := -below // all ones for the second symbol
	d.val = rest + s&one
	other := d.rng - s
	d.rng = other ^ (other^s)&one
	d.normalize()
	return int(1 - below)
}

// signed decodes a sign as binary does, and returns v when it is the second
// symbol and -v when it is the first. Signs are coin tosses, so this takes no
// branch on them.
func (d *rangeDecoder) signed(v int32, f uint8) int32 {
	s := (d.rng >> 8) * uint32(f)
	rest, below := bits.Sub32(d.val, s, 0)
	one := -below // all ones for the second symbol
	d.val = rest + s&one
	other := d.rng - s
	d.rng = other ^ (other^s)&one
	d.normalize()
	neg := int32(^one)
	return (v ^ neg) - neg
}

// uint decodes a number below ft, which is at least 2 (RFC 6716 4.1.5).
func (d *rangeDecoder) uint(ft uint32) uint32 {
	ft--
	ftb := bits.Len32(ft)
	if ftb > 8 {
		ftb -= 8
		top := ft>>ftb + 1
		s := d.decode(top)
		d.update(s, s+1, top)
		t := s<<ftb | d.bits(uint(ftb))
		return min(t, ft)
	}
	ft++
	s := d.decode(ft)
	d.update(s, s+1, ft)
	return s
}

// bits reads n raw bits, at most 25, from the end of the frame.
func (d *rangeDecoder) bits(n uint) uint32 {
	if d.nbits < int(n) {
		for d.nbits <= 24 {
			var b byte
			if d.endOff < len(d.buf) {
				d.endOff++
				b = d.buf[len(d.buf)-d.endOff]
			}
			d.window |= uint32(b) << d.nbits
			d.nbits += 8
		}
	}
	v := d.window & (1<<n - 1)
	d.window >>= n
	d.nbits -= int(n)
	d.total += int(n)
	return v
}

// tell is the number of bits used, rounded up.
func (d *rangeDecoder) tell() int { return d.total - bits.Len32(d.rng) }

// tellFrac is the number of bits used, in eighths.
func (d *rangeDecoder) tellFrac() int {
	l := bits.Len32(d.rng)
	r := d.rng >> (l - 16)
	// The top bits of r give the eighth, or the one before it.
	b := r>>12 - 8
	if r >= fracBounds[b&7] {
		b++
	}
	return d.total<<bitRes - (l<<bitRes + int(b))
}

// log2Eighths is the three bits of fraction that RFC 6716 4.1.6 takes from a
// 16-bit r by squaring it three times.
func log2Eighths(r uint32) (l int) {
	for range bitRes {
		r = r * r >> 15
		b := r >> 16
		l = l<<1 | int(b)
		r >>= b
	}
	return l
}

// fracBounds holds, for each eighth of the range of r, the value from which
// log2Eighths is the next one up.
var fracBounds = func() (t [8]uint32) {
	for i := range t {
		r := uint32(8+i) << 12
		for r < uint32(9+i)<<12 && log2Eighths(r) <= i {
			r++
		}
		t[i] = r
	}
	return t
}()

// laplace decodes a value with the two-sided geometric model of the CELT coarse
// energy (RFC 6716 4.3.2.1); fs is the frequency of zero and decay the ratio of
// successive values, both scaled to 2^15.
func (d *rangeDecoder) laplace(fs uint32, decay int) int {
	const minProb, guaranteed = 1, 16
	val := 0
	fm := d.decodeBin(15)
	var fl uint32
	if fm >= fs {
		val++
		fl = fs
		free := 32768 - minProb*2*guaranteed - int(fs)
		fs = uint32(free*(16384-decay)>>15) + minProb
		for fs > minProb && fm >= fl+2*fs {
			fs *= 2
			fl += fs
			fs = uint32((int(fs)-2*minProb)*decay>>15) + minProb
			val++
		}
		if fs <= minProb {
			di := (fm - fl) >> 1
			val += int(di)
			fl += 2 * di * minProb
		}
		if fm < fl+fs {
			val = -val
		} else {
			fl += fs
		}
	}
	d.update(fl, min(fl+fs, 32768), 32768)
	return val
}
