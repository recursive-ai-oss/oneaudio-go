package aac

// The syntax of a raw_data_block (TS 26.410 and ISO/IEC 14496-3, 4.4). Parsing
// fills the channels' side information and quantised spectra and changes no
// state that carries from one block to the next.

import (
	"errors"

	"recursiveai.org/go/oneaudio/internal/core"
)

// Syntactic element identifiers.
const (
	elementSCE = iota
	elementCPE
	elementCCE
	elementLFE
	elementDSE
	elementPCE
	elementFIL
	elementEND
)

// Window sequences.
const (
	onlyLong = iota
	longStart
	eightShort
	longStop
)

const (
	frameSize = 1024
	shortSize = 128
	maxBands  = 128 // groups times bands: at most 8 * 15, or 51
)

// ics is the ics_info of one channel.
type ics struct {
	sequence, shape int
	maxSfb          int
	groups          int
	groupLen        [8]int
	offsets         []uint16 // band offsets within one window
}

type pulses struct {
	n, start int
	offset   [4]int
	amp      [4]int32
}

type tnsFilter struct {
	length, order int
	downward      bool
	coef          [12]float32 // reflection coefficients
}

type tnsWindow struct {
	n       int
	filters [3]tnsFilter
}

// channel is one channel of the core.
type channel struct {
	// Parsed from the current block.
	info   ics
	book   [maxBands]uint8 // indexed by group*maxSfb + band
	scale  [maxBands]int16 // scalefactor, noise energy or intensity position
	pulse  pulses
	tns    bool
	filter [8]tnsWindow
	quant  [frameSize]int32 // window after window

	// Synthesis.
	spec [frameSize]float32
	time [frameSize]float32 // the output of the last block

	// State carried between blocks.
	overlap   [frameSize]float32
	prevShape int
}

var errTruncated = errors.New("data ends inside an element")

func (d *Decoder) damaged(format string, args ...any) error {
	return core.Errorf(ErrFormat, core.AAC, -1, format, args...)
}

func unsupported(format string, args ...any) error {
	return core.Errorf(errors.ErrUnsupported, core.AAC, -1, format, args...)
}

// parse reads one raw_data_block and returns how many bytes it takes.
func (d *Decoder) parse(data []byte) (int, error) {
	r := &d.bits
	*r = bitReader{data: data}
	d.commonWindow = false
	d.msPresent = 0
	channels, used := 0, 0
	d.fills, d.fillLen, d.singles = 0, 0, 0
	previous := elementEND
	for {
		id := r.read(3)
		if r.overrun() {
			return 0, d.damaged("%v", errTruncated)
		}
		var err error
		switch id {
		case elementSCE:
			if channels >= d.config.Channels {
				return 0, d.excess()
			}
			// Two single channel elements take the order the program
			// config element lists their tags in, whatever order they come in.
			n := channels
			if tag := r.read(4); d.config.pair.split {
				switch tag {
				case d.config.pair.tags[0]:
					n = 0
				case d.config.pair.tags[1]:
					n = 1
				}
			}
			if used&(1<<n) != 0 {
				return 0, d.damaged("two elements for one channel")
			}
			used |= 1 << n
			d.singles++
			err = d.channelStream(&d.ch[n], false)
			channels++
		case elementCPE:
			if channels+2 > d.config.Channels {
				return 0, d.excess()
			}
			if used != 0 {
				return 0, d.damaged("two elements for one channel")
			}
			used = 3
			err = d.channelPair()
			channels += 2
		case elementCCE:
			return 0, unsupported("coupling channel element")
		case elementLFE:
			return 0, unsupported("low frequency effects channel")
		case elementDSE:
			r.skip(4)
			aligned := r.bit()
			n := r.read(8)
			if n == 255 {
				n += r.read(8)
			}
			if aligned {
				r.align()
			}
			r.skip(8 * n)
		case elementPCE:
			n, _, ok := readProgramConfig(r)
			if !ok {
				return 0, d.damaged("bad program_config_element")
			}
			if n > 2 {
				return 0, unsupported("%d channels", n)
			}
		case elementFIL:
			n := r.read(4)
			if n == 15 {
				n += r.read(8) - 1
			}
			d.fill(n, previous)
		case elementEND:
			if r.overrun() {
				return 0, d.damaged("%v", errTruncated)
			}
			if channels != d.config.Channels {
				return 0, d.damaged("block holds %d channels of %d", channels, d.config.Channels)
			}
			// Two channels that are two single channel elements, each with
			// its own SBR data, are dual mono.
			if d.fills > 1 || d.fills == 1 && d.singles > 1 {
				if !d.config.SBRAbsent {
					return 0, unsupported("dual mono SBR")
				}
			}
			r.align()
			return r.pos >> 3, nil
		}
		if err != nil {
			return 0, err
		}
		if r.overrun() {
			return 0, d.damaged("%v", errTruncated)
		}
		previous = id
	}
}

// fill reads a fill element of n bytes, keeping the SBR data it may hold for
// the channel element before it.
func (d *Decoder) fill(n, previous int) {
	r := &d.bits
	if n > 0 && (previous == elementSCE || previous == elementCPE) && 8*n <= r.left() {
		if t := r.peek(4); t == sbrExtension || t == sbrExtensionCR {
			if d.fills++; d.fills == 1 {
				for i := range n {
					d.payload[i] = byte(r.read(8))
				}
				d.fillLen, d.fillPair = n, previous == elementCPE
				return
			}
		}
	}
	r.skip(8 * n)
}

func (d *Decoder) excess() error {
	return d.damaged("block holds more than the %d channels configured", d.config.Channels)
}

func (d *Decoder) channelPair() error {
	r := &d.bits
	r.skip(4) // element tag
	left, right := &d.ch[0], &d.ch[1]
	d.commonWindow = r.bit()
	if d.commonWindow {
		if err := d.windowInfo(&left.info); err != nil {
			return err
		}
		right.info = left.info
		d.msPresent = r.read(2)
		n := left.info.groups * left.info.maxSfb
		switch d.msPresent {
		case 1:
			for i := range n {
				d.msUsed[i] = r.bit()
			}
		case 2:
			for i := range n {
				d.msUsed[i] = true
			}
		case 3:
			return d.damaged("reserved ms_mask_present")
		}
	}
	if err := d.channelStream(left, d.commonWindow); err != nil {
		return err
	}
	return d.channelStream(right, d.commonWindow)
}

func (d *Decoder) windowInfo(c *ics) error {
	r := &d.bits
	r.skip(1) // ics_reserved_bit
	c.sequence = r.read(2)
	c.shape = r.read(1)
	bands := &sfbBands[d.rateIndex]
	if c.sequence == eightShort {
		c.maxSfb = r.read(4)
		grouping := r.read(7)
		c.groups = 1
		c.groupLen[0] = 1
		for bit := 6; bit >= 0; bit-- {
			if grouping>>bit&1 != 0 {
				c.groupLen[c.groups-1]++
			} else {
				c.groupLen[c.groups] = 1
				c.groups++
			}
		}
		c.offsets = bands.short
	} else {
		c.maxSfb = r.read(6)
		if r.bit() {
			return d.damaged("prediction is not part of AAC LC")
		}
		c.groups = 1
		c.groupLen[0] = 1
		c.offsets = bands.long
	}
	if c.maxSfb >= len(c.offsets) {
		return d.damaged("max_sfb of %d is beyond the %d bands", c.maxSfb, len(c.offsets)-1)
	}
	return nil
}

// channelStream reads an individual_channel_stream.
func (d *Decoder) channelStream(c *channel, commonWindow bool) error {
	r := &d.bits
	gain := r.read(8)
	if !commonWindow {
		if err := d.windowInfo(&c.info); err != nil {
			return err
		}
	}
	if err := d.sections(c); err != nil {
		return err
	}
	if err := d.scalefactors(c, gain); err != nil {
		return err
	}
	short := c.info.sequence == eightShort
	c.pulse.n = 0
	if r.bit() {
		if short {
			return d.damaged("pulse data in a short block")
		}
		p := &c.pulse
		p.n = r.read(2) + 1
		if p.start = r.read(6); p.start >= len(c.info.offsets)-1 {
			return d.damaged("pulse_start_sfb of %d", p.start)
		}
		for i := range p.n {
			p.offset[i] = r.read(5)
			p.amp[i] = int32(r.read(4))
		}
	}
	if c.tns = r.bit(); c.tns {
		if err := d.tnsData(c); err != nil {
			return err
		}
	}
	if r.bit() {
		return d.damaged("gain control is not part of AAC LC")
	}
	return d.spectrum(c)
}

func (d *Decoder) sections(c *channel) error {
	r := &d.bits
	width := 5
	if c.info.sequence == eightShort {
		width = 3
	}
	escape := 1<<width - 1
	for g := range c.info.groups {
		books := c.book[g*c.info.maxSfb:][:c.info.maxSfb]
		for k := 0; k < len(books); {
			book := r.read(4)
			n := 0
			for {
				inc := r.read(width)
				n += inc
				if r.overrun() {
					return d.damaged("%v", errTruncated)
				}
				if n > len(books)-k {
					return d.damaged("section is beyond max_sfb")
				}
				if inc != escape {
					break
				}
			}
			if book == reservedBook {
				return d.damaged("reserved codebook")
			}
			for range n {
				books[k] = uint8(book)
				k++
			}
		}
	}
	return nil
}

func (d *Decoder) scalefactors(c *channel, gain int) error {
	r := &d.bits
	scale, position, noise := gain, 0, gain-90
	firstNoise := true
	for i := range c.info.groups * c.info.maxSfb {
		var v int
		switch c.book[i] {
		case zeroBook:
		case intensityBook, intensityBook2:
			position += scalefactorDelta(r)
			v = position
		case noiseBook:
			if firstNoise {
				noise += r.read(9) - 256
				firstNoise = false
			} else {
				noise += scalefactorDelta(r)
			}
			v = noise
		default:
			scale += scalefactorDelta(r)
			if scale < 0 || scale > 255 {
				return d.damaged("scalefactor of %d", scale)
			}
			v = scale
		}
		if v < -256 || v > 511 {
			return d.damaged("scalefactor data out of range")
		}
		c.scale[i] = int16(v)
	}
	return nil
}

func (d *Decoder) tnsData(c *channel) error {
	r := &d.bits
	windows, countBits, lengthBits, orderBits, maxOrder := 1, 2, 6, 5, 12
	if c.info.sequence == eightShort {
		windows, countBits, lengthBits, orderBits, maxOrder = 8, 1, 4, 3, 7
	}
	for w := range windows {
		t := &c.filter[w]
		t.n = r.read(countBits)
		if t.n == 0 {
			continue
		}
		resolution := r.read(1) + 3
		for i := range t.n {
			f := &t.filters[i]
			f.length = r.read(lengthBits)
			f.order = r.read(orderBits)
			if f.order > maxOrder {
				return d.damaged("TNS order of %d", f.order)
			}
			if f.order == 0 {
				continue
			}
			f.downward = r.bit()
			width := resolution - r.read(1) // coef_compress
			for k := range f.order {
				v := r.read(width)
				v -= v >> (width - 1) << width // sign extension
				f.coef[k] = tnsCoefficients[resolution-3][v+1<<(resolution-1)]
			}
		}
	}
	return nil
}

// spectrum reads spectral_data into the quantised values, placing the values of
// grouped short windows where they belong.
func (d *Decoder) spectrum(c *channel) error {
	r := &d.bits
	clear(c.quant[:])
	info := &c.info
	window := 0
	for g := range info.groups {
		for b := range info.maxSfb {
			book := int(c.book[g*info.maxSfb+b])
			if book == zeroBook || book > escapeBook {
				continue
			}
			shape := bookShapes[book]
			table := huffman[book]
			mask := 1<<shape.bits - 1
			from, to := int(info.offsets[b]), int(info.offsets[b+1])
			for w := window; w < window+info.groupLen[g]; w++ {
				q := c.quant[w*shortSize+from : w*shortSize+to]
				for k := 0; k < len(q); k += shape.dim {
					s := decodeSymbol(r, table)
					v := q[k : k+shape.dim]
					for i := range v {
						v[i] = int32(s&mask - shape.offset)
						s >>= shape.bits
					}
					if shape.offset != 0 {
						continue
					}
					for i, x := range v {
						if x != 0 && r.bit() {
							v[i] = -x
						}
					}
					if book != escapeBook {
						continue
					}
					for i, x := range v {
						if x != 16 && x != -16 {
							continue
						}
						n := 4
						for r.bit() {
							if n++; n > 12 {
								return d.damaged("escape sequence is too long")
							}
						}
						e := int32(1<<n + r.read(n))
						if x < 0 {
							e = -e
						}
						v[i] = e
					}
				}
				if r.overrun() {
					return d.damaged("%v", errTruncated)
				}
			}
		}
		window += info.groupLen[g]
	}
	if p := &c.pulse; p.n > 0 {
		k := int(info.offsets[p.start])
		for i := range p.n {
			if k += p.offset[i]; k >= frameSize {
				return d.damaged("pulse is beyond the spectrum")
			}
			if c.quant[k] > 0 {
				c.quant[k] += p.amp[i]
			} else {
				c.quant[k] -= p.amp[i]
			}
		}
	}
	return nil
}
