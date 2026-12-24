package opus

import (
	"io"
	"math"

	"recursiveai.org/go/oneaudio/internal/core"
)

// Decoder decodes Opus packets to 48 kHz. It satisfies oneaudio.Decoder. It
// does not discard the pre-skip. It is for one goroutine at a time.
//
// A Decoder comes from NewDecoder; its zero value is not usable.
type Decoder struct {
	head   Head
	format core.Format
	limits core.Limits
	scale  float32 // output gain

	// streams holds a decoder for each stream that some channel maps to.
	streams []*streamDecoder
	// spare holds every stream decoder made so far, for configure to use
	// again.
	spare []*streamDecoder
	// For output channel i, in WAVE order: its stream, or -1 for silence,
	// and the channel within it.
	source [8]struct{ stream, channel int }

	pkt packet
	// The framing of the last packet, for concealment.
	frames, frameSize int
	out               []float32 // one stream's decoded packet

	held heldPackets // of a file: see register.go
}

const streamBytes = 160 << 10 // more than one stream's state

// NewDecoder returns a decoder for the stream that config, an OpusHead,
// describes. Channels come out in WAVE order.
func NewDecoder(config []byte, opts ...Option) (*Decoder, error) {
	return newDecoder(config, core.Resolve(opts))
}

func newDecoder(config []byte, o core.Options) (*Decoder, error) {
	if len(config) > o.Limits.MaxHeaderBytes {
		return nil, core.Errorf(core.ErrLimit, core.Opus, -1, "configuration of %d bytes", len(config))
	}
	h, err := ParseHead(config)
	if err != nil {
		return nil, err
	}
	d := &Decoder{limits: o.Limits}
	if err := d.configure(h); err != nil {
		return nil, err
	}
	return d, nil
}

// configure sets the decoder up for h and resets it.
func (d *Decoder) configure(h Head) error {
	var streams []*streamDecoder
	index := map[int]int{}
	for i := range h.Channels {
		from := int(h.Mapping[waveOrder[h.Channels][i]])
		if from == 255 {
			d.source[i].stream = -1
			continue
		}
		n, channel, channels := from/2, from%2, 2
		if from >= 2*h.Coupled {
			n, channel, channels = from-h.Coupled, 0, 1
		}
		at, ok := index[n]
		if !ok {
			at = len(streams)
			index[n] = at
			if (at+1)*streamBytes > d.limits.MaxDecoderBytes {
				return core.Errorf(core.ErrLimit, core.Opus, -1, "decoder needs more than %d bytes", d.limits.MaxDecoderBytes)
			}
			if at == len(d.spare) {
				d.spare = append(d.spare, &streamDecoder{dirty: true})
			}
			s := d.spare[at]
			s.index = n
			s.init(channels)
			streams = append(streams, s)
		}
		d.source[i].stream, d.source[i].channel = at, channel
	}
	d.head, d.streams = h, streams
	d.format = core.Format{SampleRate: 48000, Channels: h.Channels, Codec: core.Opus,
		Layout: core.DefaultLayout(h.Channels)}
	d.scale = float32(math.Pow(10, float64(h.OutputGain)/(20*256)))
	if d.out == nil {
		d.out = make([]float32, 2*maxPacketLength)
	}
	d.Reset()
	return nil
}

// Head returns the identification header.
func (d *Decoder) Head() Head { return d.head }

// Format is the output format, always at 48 kHz. It is final from the start.
func (d *Decoder) Format() Format { return d.format }

// MaxFrames is 5760, the 120 ms of the longest packet.
func (d *Decoder) MaxFrames() int { return maxPacketLength }

// Preroll is the 80 ms that RFC 7845 4.6 asks for after a seek.
func (d *Decoder) Preroll() Preroll { return core.Preroll{Frames: 3840} }

// Reset forgets earlier packets. Concealment before the next packet gives
// silence.
func (d *Decoder) Reset() {
	for _, s := range d.streams {
		s.reset()
	}
	d.frames, d.frameSize = 1, ms20
	d.held.next, d.held.n = 0, 0
}

// split finds the part of data that belongs to each stream, calling use for
// each, and returns the number of samples, which every stream must share. A
// nil use only checks.
func (d *Decoder) split(data []byte, use func(stream int)) (samples int, ok bool) {
	for n := range d.head.Streams {
		used, ok := d.pkt.parse(data, n < d.head.Streams-1)
		if !ok {
			return 0, false
		}
		data = data[used:]
		s := d.pkt.count * d.pkt.samples
		if n > 0 && s != samples {
			return 0, false
		}
		samples = s
		if use != nil {
			use(n)
		}
	}
	return samples, true
}

// duration is the number of samples packet decodes to, or -1 if it is
// malformed.
func (d *Decoder) duration(packet []byte) int {
	n, ok := d.split(packet, nil)
	if !ok {
		return -1
	}
	return n
}

// Decode decodes one packet into dst and returns the number of frames. An
// empty packet conceals one lost packet of the same duration as the last one,
// or 20 ms if there has been none since the start or the last Reset; with no
// earlier audio that is silence. Forward error correction data is not used. See
// oneaudio.Decoder for the rest.
func (d *Decoder) Decode(data []byte, dst []float32) (frames int, err error) {
	if len(data) > d.limits.MaxPacketBytes {
		return 0, core.Errorf(core.ErrLimit, core.Opus, -1, "packet of %d bytes", len(data))
	}
	ch := d.head.Channels
	if len(data) == 0 {
		frames = d.frames * d.frameSize
	} else {
		if frames = d.duration(data); frames < 0 {
			return 0, core.Errorf(core.ErrFormat, core.Opus, -1, "malformed packet")
		}
	}
	if len(dst) < frames*ch {
		return 0, io.ErrShortBuffer
	}
	dst = dst[:frames*ch]
	for i := range ch {
		if d.source[i].stream < 0 {
			for j := range frames {
				dst[j*ch+i] = 0
			}
		}
	}

	if len(data) == 0 {
		for at, s := range d.streams {
			for f := range d.frames {
				s.decode(nil, d.out[f*d.frameSize*s.channels:], d.frameSize)
			}
			d.route(dst, at, frames)
		}
		return frames, nil
	}

	for n := range d.head.Streams {
		used, _ := d.pkt.parse(data, n < d.head.Streams-1)
		data = data[used:]
		for at, s := range d.streams {
			if s.index != n {
				continue
			}
			s.toc = d.pkt.toc
			done := 0
			for _, frame := range d.pkt.frames[:d.pkt.count] {
				done += s.decode(frame, d.out[done*s.channels:], d.pkt.samples)
			}
			d.route(dst, at, frames)
		}
	}
	d.frames, d.frameSize = d.pkt.count, d.pkt.samples
	return frames, nil
}

// route copies the decoded stream at into the channels that map to it.
func (d *Decoder) route(dst []float32, at, frames int) {
	ch, from := d.head.Channels, d.streams[at].channels
	// The usual case, one stream that is the whole output, is a copy.
	if ch == from && d.scale == 1 && d.source[0].stream == at && d.source[0].channel == 0 &&
		(ch == 1 || d.source[1].stream == at && d.source[1].channel == 1) {
		copy(dst[:frames*ch], d.out)
		return
	}
	for i := range ch {
		if d.source[i].stream != at {
			continue
		}
		c := d.source[i].channel
		for j := range frames {
			dst[j*ch+i] = d.out[j*from+c] * d.scale
		}
	}
}
