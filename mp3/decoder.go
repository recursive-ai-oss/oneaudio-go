package mp3

import (
	"errors"
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
)

const (
	maxSamples   = 1152
	maxReservoir = 511  // the largest main_data_begin
	maxFrame     = 8192 // no frame of any bit rate is longer
	// Preroll before a frame has shown the sizes in use, and its upper bound.
	defaultPreroll, maxPreroll = 30, 90
)

// Decoder decodes Layer III frames: one packet is one whole frame, header
// included. It implements oneaudio.Decoder.
//
// The output format is that of the first frame decoded. A later frame with
// another sample rate is rejected with an error wrapping errors.ErrUnsupported;
// one with another channel count is converted,
// by doubling a single channel or averaging two. A Xing or Info frame is a frame
// of silence here.
//
// Frames refer back to the data of earlier ones (the bit reservoir). A frame
// whose data is not all there, as after Reset, gives silence and no error.
//
// A Decoder comes from NewDecoder; its zero value is not usable.
type Decoder struct {
	format   core.Format
	settled  bool
	maxBytes int
	minMain  int // the smallest main data of a frame so far, or 0
	maxBack  int
	perFrame int

	buf            [maxReservoir + maxFrame]byte // the reservoir, then the current frame
	resLen         int
	side           sideInfo
	bands          bandList
	sf             [2][maxBands]uint8
	illegal        [maxBands]int
	intensityScale int
	is             [2][granuleLines]int32
	lines          [2]int
	xr             [2][granuleLines]float32
	tmp            [granuleLines]float32
	synth          [2]synthState
	pcm            [2][maxSamples]float32
}

// NewDecoder returns a Decoder. MP3 needs no configuration. Of the limits only
// MaxPacketBytes applies.
func NewDecoder(opts ...Option) *Decoder {
	return newDecoder(core.Resolve(opts))
}

func newDecoder(o core.Options) *Decoder {
	return &Decoder{format: core.Format{Codec: core.MP3}, maxBytes: o.Limits.MaxPacketBytes}
}

// Format is the output format. It is zero but for the codec until the first
// frame.
func (d *Decoder) Format() Format { return d.format }

// MaxFrames is 1152.
func (d *Decoder) MaxFrames() int { return maxSamples }

// Preroll is the number of frames that can hold the bit reservoir of a frame and
// of the one before it, going by the smallest frame decoded so far.
func (d *Decoder) Preroll() Preroll {
	if d.minMain == 0 {
		return core.Preroll{Packets: defaultPreroll}
	}
	return core.Preroll{Packets: min((d.maxBack+d.minMain-1)/d.minMain+2, maxPreroll)}
}

// Reset forgets earlier frames and keeps the output format.
func (d *Decoder) Reset() {
	d.resLen = 0
	d.synth = [2]synthState{}
}

func (d *Decoder) setFormat(h Header) {
	d.format.SampleRate, d.format.Channels = h.SampleRate, h.Channels()
	d.format.Layout = core.DefaultLayout(d.format.Channels)
}

// Decode decodes one frame. See oneaudio.Decoder.
func (d *Decoder) Decode(packet []byte, dst []float32) (frames int, err error) {
	if len(packet) > d.maxBytes {
		return 0, core.Errorf(ErrLimit, core.MP3, -1, "packet of %d bytes", len(packet))
	}
	h, err := ParseHeader(packet)
	if err != nil {
		return 0, err
	}
	size := h.Size()
	if size == 0 { // free format
		size = len(packet)
	}
	if size > len(packet) || size < h.dataOffset() || size > maxFrame {
		return 0, core.Errorf(ErrFormat, core.MP3, -1, "frame of %d bytes in a packet of %d", size, len(packet))
	}
	if d.settled && h.SampleRate != d.format.SampleRate {
		return 0, core.Errorf(errors.ErrUnsupported, core.MP3, -1, "sample rate changes to %d Hz", h.SampleRate)
	}
	if !d.settled {
		d.setFormat(h)
	}
	n, ch := h.Samples(), d.format.Channels
	if len(dst) < n*ch {
		return 0, io.ErrShortBuffer
	}
	if err := d.frame(h, packet[:size]); err != nil {
		return 0, err
	}
	d.settled = true
	switch {
	case ch == 1 && h.Channels() == 1:
		copy(dst, d.pcm[0][:n])
	case ch == 1:
		for i := range n {
			dst[i] = (d.pcm[0][i] + d.pcm[1][i]) / 2
		}
	default:
		left, right := d.pcm[0][:n], d.pcm[h.Channels()-1][:n]
		right = right[:len(left)]
		for i, v := range left {
			p := dst[2*i : 2*i+2 : 2*i+2]
			p[0], p[1] = v, right[i]
		}
	}
	return n, nil
}

// frame decodes into d.pcm and moves the reservoir on.
func (d *Decoder) frame(h Header, packet []byte) error {
	mainData := packet[h.dataOffset():]
	if len(mainData) > 0 && (d.minMain == 0 || len(mainData) < d.minMain) {
		d.minMain = len(mainData)
	}
	d.maxBack = 255
	if h.Version == MPEG1 {
		d.maxBack = maxReservoir
	}

	sideOK := d.side.parse(h, packet[h.dataOffset()-h.sideInfoSize():h.dataOffset()])
	start := d.resLen - d.side.mainDataBegin
	end := d.resLen + copy(d.buf[d.resLen:], mainData)
	defer func() {
		// Keep what a later frame can refer to.
		d.resLen = copy(d.buf[:], d.buf[max(0, end-maxReservoir):end])
	}()

	granules, nch := h.Samples()/granuleLines, h.Channels()
	bitsNeeded := 0
	for gr := range granules {
		for ch := range nch {
			bitsNeeded += d.side.gr[gr][ch].part23Length
		}
	}
	if !sideOK || start >= 0 && bitsNeeded > 8*(end-start) {
		for ch := range d.synth {
			d.synth[ch].overlap = [subbands][slots]float32{}
		}
		return core.Errorf(ErrFormat, core.MP3, -1, "bad side information")
	}

	var r bitReader
	if start >= 0 {
		r.data = d.buf[start:end]
	}
	for gr := range granules {
		if start < 0 {
			// The reservoir is missing: run silence through the filters.
			var silent channelInfo
			for ch := range nch {
				clear(d.xr[ch][:])
				d.synth[ch].hybrid(h, &silent, &d.xr[ch], d.pcm[ch][gr*granuleLines:])
			}
			continue
		}
		for ch := range nch {
			c := &d.side.gr[gr][ch]
			partEnd := r.pos + c.part23Length
			d.bands.set(h, c)
			d.scalefactors(&r, h, gr, ch, c, &d.bands)
			d.lines[ch] = d.huffman(&r, h, partEnd, c, &d.bands, &d.is[ch])
			r.pos = partEnd
			d.requantize(c, &d.bands, ch, d.lines[ch])
		}
		// The band list is now that of the last channel, which is the one
		// intensity stereo goes by.
		if nch == 2 && h.Mode == JointStereo {
			d.stereo(h, &d.bands)
		}
		for ch := range nch {
			c := &d.side.gr[gr][ch]
			if c.blockType == 2 {
				d.bands.set(h, c)
				d.reorder(&d.bands, &d.xr[ch])
			}
			d.synth[ch].hybrid(h, c, &d.xr[ch], d.pcm[ch][gr*granuleLines:])
		}
	}
	return nil
}
