package vorbis

import (
	"io"
	"math"

	"recursiveai.org/go/oneaudio/internal/core"
	"recursiveai.org/go/oneaudio/internal/dsp"
)

// waveOrder gives, for each channel count, the place in WAVE order of each
// channel in the order of the stream (Vorbis I 4.3.9).
var waveOrder = [maxChannels + 1][]int{
	1: {0},
	2: {0, 1},
	3: {0, 2, 1},
	4: {0, 1, 2, 3},
	5: {0, 2, 1, 3, 4},
	6: {0, 2, 1, 4, 5, 3},
	7: {0, 2, 1, 5, 6, 4, 3},
	8: {0, 2, 1, 6, 7, 4, 5, 3},
}

// Decoder decodes the audio packets of one Vorbis stream into interleaved
// float32 samples in WAVE channel order. It is for one goroutine at a time.
//
// A Decoder comes from NewDecoder; its zero value is not usable.
type Decoder struct {
	s         *setup
	modes     modeInfo
	format    core.Format
	limits    core.Limits
	maxFrames int

	previous int // block size of the last packet, 0 before the first

	reader   bitReader
	curves   []curve
	spectrum [][]float32 // of each channel
	tail     [][]float32 // the right half of each channel's last block
	block    []float32   // one transformed block
	work     []complex64
	imdct    [2]*dsp.IMDCT
	slope    [2][]float32 // the rising edge of the window for each block size
	vectors  [][]float32  // the channels of one submap
	skip     []bool
	classes  []uint8
	scratch  []float32 // the values of a vector that is not stored

	// sizes holds the tables of each block size met, by its bit length.
	sizes [15]struct {
		imdct *dsp.IMDCT
		slope []float32
	}
}

// NewDecoder returns a decoder for the stream that config describes: the
// identification, comment and setup headers in one Xiph-laced block, as
// Matroska's CodecPrivate holds them.
//
// Options may set Limits: MaxHeaderBytes bounds config, MaxDecoderBytes what
// the decoder builds from it and MaxPacketBytes each packet. A damaged header
// gives an error wrapping ErrFormat, and more than eight channels one wrapping
// errors.ErrUnsupported.
func NewDecoder(config []byte, opts ...Option) (*Decoder, error) {
	return newDecoder(config, core.Resolve(opts))
}

func newDecoder(config []byte, o core.Options) (*Decoder, error) {
	if len(config) > o.Limits.MaxHeaderBytes {
		return nil, core.Errorf(core.ErrLimit, core.Vorbis, -1, "configuration of %d bytes", len(config))
	}
	h, err := unlace(config)
	if err != nil {
		return nil, err
	}
	if err := checkComment(h[1]); err != nil {
		return nil, err
	}
	s, err := parseSetup(h[0], h[2], o)
	if err != nil {
		return nil, err
	}
	d := &Decoder{limits: o.Limits}
	d.configure(s)
	d.maxFrames = s.info.LongBlock / 2
	return d, nil
}

// checkComment checks the second header's signature. Its contents are tags,
// which the decoder does not use.
func checkComment(b []byte) error {
	if len(b) < 7 || string(b[:7]) != "\x03vorbis" {
		return core.Errorf(core.ErrFormat, core.Vorbis, -1, "not a comment header")
	}
	return nil
}

// configure prepares the decoder for the streams that s describes, keeping the
// buffers that are large enough: a chained file may change setup at every link.
// The buffers are counted against the limit by parseSetup.
func (d *Decoder) configure(s *setup) {
	ch, long := s.info.Channels, s.info.LongBlock
	d.s, d.modes = s, s.modeInfo()
	d.format = core.Format{SampleRate: s.info.SampleRate, Channels: ch, Codec: core.Vorbis,
		Layout: core.DefaultLayout(ch)}
	d.previous = 0
	d.curves = resize(d.curves, ch)
	d.spectrum, d.tail = resize(d.spectrum, ch), resize(d.tail, ch)
	for c := range ch {
		d.spectrum[c], d.tail[c] = resize(d.spectrum[c], long/2), resize(d.tail[c], long/2)
	}
	d.block = resize(d.block, long)
	d.work = resize(d.work, long/4)
	d.vectors, d.skip = resize(d.vectors, ch)[:0], resize(d.skip, ch)[:0]
	d.classes = resize(d.classes, ch*long/2)
	// A residue fills at most all the channels' lines, a floor 0 at most 255
	// values.
	d.scratch = resize(d.scratch, max(ch*long/2, 256))
	for b, n := range [2]int{s.info.ShortBlock, long} {
		tables := &d.sizes[ilog(n)]
		if tables.imdct == nil {
			tables.imdct = dsp.NewIMDCT(n/2, 1)
			tables.slope = make([]float32, n/2)
			for i := range tables.slope {
				x := math.Sin((float64(i) + 0.5) / float64(n/2) * math.Pi / 2)
				tables.slope[i] = float32(math.Sin(math.Pi / 2 * x * x))
			}
		}
		d.imdct[b], d.slope[b] = tables.imdct, tables.slope
	}
}

// resize returns s with length n, in the same memory where it has room. The
// contents are unspecified.
func resize[T any](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}
	return s[:n]
}

// Info returns what the identification header says.
func (d *Decoder) Info() Info { return d.s.info }

// Format is the output format. It is final from the start. Layout is the usual
// one for the channel count (Vorbis I 4.3.9).
func (d *Decoder) Format() Format { return d.format }

// MaxFrames is the most frames one packet can give: half the long block size.
func (d *Decoder) MaxFrames() int { return d.maxFrames }

// Preroll is one packet: a block's samples are complete only once the next one
// has been overlapped with it.
func (d *Decoder) Preroll() Preroll { return core.Preroll{Packets: 1} }

// Reset forgets the last block, as after a seek. The next packet gives no
// frames.
func (d *Decoder) Reset() { d.previous = 0 }

// Decode decodes one audio packet into dst and returns the number of frames: a
// quarter of the last block size and of this one, so it varies from packet to
// packet, and none for the first packet and the first after Reset. It does not
// allocate on success.
//
// A dst too small gives io.ErrShortBuffer and changes nothing. A packet that is
// not an audio packet of the stream, an empty one included, gives an error
// wrapping ErrFormat and also changes nothing. A packet that ends early is
// normal in Vorbis and is decoded as far as it goes.
func (d *Decoder) Decode(packet []byte, dst []float32) (frames int, err error) {
	if len(packet) > d.limits.MaxPacketBytes {
		return 0, core.Errorf(core.ErrLimit, core.Vorbis, -1, "packet of %d bytes", len(packet))
	}
	number := d.modes.mode(packet)
	if number < 0 {
		return 0, core.Errorf(core.ErrFormat, core.Vorbis, -1, "not an audio packet")
	}
	mode := d.s.modes[number]
	n := d.modes.blocks[mode.long]
	if d.previous > 0 {
		frames = (d.previous + n) / 4
	}
	ch := d.format.Channels
	if len(dst) < frames*ch {
		return 0, io.ErrShortBuffer
	}
	r := &d.reader
	r.init(packet)
	// The packet type, the mode, and for a long block the shapes of its
	// window's sides, which follow from the neighbouring block sizes.
	r.read(1 + ilog(len(d.s.modes)-1) + 2*mode.long)

	d.spectra(&d.s.mappings[mode.mapping], mode.long, n/2)

	for c := range ch {
		d.imdct[mode.long].Transform(d.block, d.spectrum[c][:n/2], d.work)
		if frames > 0 {
			d.overlap(dst, waveOrder[ch][c], c, n)
		}
		copy(d.tail[c], d.block[n/2:n])
	}
	d.previous = n
	return frames, nil
}

// spectra decodes the spectrum of each channel, m lines long (4.3.2 to 4.3.6).
func (d *Decoder) spectra(mapping *mapping, long, m int) {
	s, r := d.s, &d.reader
	ch := d.format.Channels
	for c := range ch {
		clear(d.spectrum[c][:m])
		s.floors[mapping.floor[mapping.mux[c]]].decode(r, s.books, &d.curves[c], d.scratch)
		if r.eop {
			// The packet ends inside the floors: a silent block (4.3.2).
			for c := range ch {
				clear(d.spectrum[c][:m])
			}
			return
		}
	}

	// A channel coupled with a used one needs its residue (4.3.3).
	var silent [maxChannels]bool
	for c := range ch {
		silent[c] = !d.curves[c].used
	}
	for _, k := range mapping.coupling {
		if !silent[k.magnitude] || !silent[k.angle] {
			silent[k.magnitude], silent[k.angle] = false, false
		}
	}

	for i, number := range mapping.residue {
		d.vectors, d.skip = d.vectors[:0], d.skip[:0]
		for c := range ch {
			if int(mapping.mux[c]) == i {
				d.vectors = append(d.vectors, d.spectrum[c][:m])
				d.skip = append(d.skip, silent[c])
			}
		}
		if len(d.vectors) > 0 {
			s.residues[number].decode(r, s.books, d.vectors, d.skip, d.classes, d.scratch)
		}
	}

	for i := len(mapping.coupling) - 1; i >= 0; i-- {
		k := mapping.coupling[i]
		uncouple(d.spectrum[k.magnitude][:m], d.spectrum[k.angle][:m])
	}

	for c := range ch {
		f, curve := &s.floors[mapping.floor[mapping.mux[c]]], &d.curves[c]
		switch {
		case !curve.used:
			clear(d.spectrum[c][:m])
		case f.one != nil:
			f.one.apply(curve, d.spectrum[c][:m])
		default:
			f.zero.apply(curve, long, d.spectrum[c][:m])
		}
	}
}

// uncouple undoes the square polar coupling of two channels (4.3.5). With t
// the angle, negated where the magnitude is not positive, a positive angle
// gives the second channel m-t and any other gives the first m+t. The signs
// in coded audio follow no pattern a processor could predict, so this works on
// the bits and does not branch.
func uncouple(magnitude, angle []float32) {
	angle = angle[:len(magnitude)]
	for i, m := range magnitude {
		a := angle[i]
		ab := math.Float32bits(a)
		// All ones where the value is above zero.
		mPositive := uint32(-int64(int32(math.Float32bits(m))) >> 63)
		aPositive := uint32(-int64(int32(ab)) >> 63)
		t := ab ^ (^mPositive & (1 << 31))
		magnitude[i] = m + math.Float32frombits(t&^aPositive)
		angle[i] = m - math.Float32frombits(t&aPositive)
	}
}

// overlap writes the frames from the centre of the last block to the centre of
// this one, of size n, to channel out of dst (4.3.8). The windows cross over
// the width that the smaller block allows.
func (d *Decoder) overlap(dst []float32, out, c, n int) {
	p, ch := d.previous, d.format.Channels
	small := 0
	if min(p, n) != d.modes.blocks[0] {
		small = 1
	}
	slope := d.slope[small]
	w := len(slope)
	tail, cur := d.tail[c], d.block
	start := p/4 - w/2 // of the cross-over, in the output
	shift := n/4 - p/4 // from the output to this block
	j := out
	// The last block alone, the cross-over, then this block alone. A hostile
	// stream can overflow to values that are not numbers: v-v is not zero for
	// exactly those and the infinities.
	for _, v := range tail[:start] {
		if v-v != 0 {
			v = 0
		}
		dst[j] = v
		j += ch
	}
	falling, rising := tail[start:start+w], cur[start+shift:start+shift+w]
	slope = slope[:w]
	for i, a := range falling {
		v := a*slope[w-1-i] + rising[i]*slope[i]
		if v-v != 0 {
			v = 0
		}
		dst[j] = v
		j += ch
	}
	for _, v := range cur[start+w+shift : (p+n)/4+shift] {
		if v-v != 0 {
			v = 0
		}
		dst[j] = v
		j += ch
	}
}
