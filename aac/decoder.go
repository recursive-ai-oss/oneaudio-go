package aac

import (
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
)

// Decoder decodes single access units (raw_data_blocks), such as the packets of
// an MP4 or Matroska file. It satisfies oneaudio.Decoder. It is for one
// goroutine at a time.
//
// Perceptual noise substitution draws its noise from a generator that Reset
// restarts, so output is the same on every run, but noise bands decoded after a
// seek differ in their samples (not in their energy) from a linear decode.
type Decoder struct {
	config    Config
	format    core.Format
	limits    core.Limits
	rateIndex int

	// The block being parsed.
	bits         bitReader
	commonWindow bool
	msPresent    int
	msUsed       [maxBands]bool

	ch     [2]channel
	random uint32

	// Scratch space of the filterbank.
	window [2 * frameSize]float32
	work   [frameSize / 2]complex64
}

const noiseSeed = 0x1f2e3d4c

// NewDecoder returns a decoder for the stream that config, an
// AudioSpecificConfig, describes. AAC LC with one or two channels and a
// sampling rate of 8 to 48 kHz is decoded; anything else gives an error
// wrapping errors.ErrUnsupported.
func NewDecoder(config []byte, opts ...Option) (*Decoder, error) {
	o := core.Resolve(opts)
	if len(config) > o.Limits.MaxHeaderBytes {
		return nil, core.Errorf(ErrLimit, core.AAC, -1, "AudioSpecificConfig of %d bytes", len(config))
	}
	c, err := ParseConfig(config)
	if err != nil {
		return nil, err
	}
	if c.SBR {
		return nil, unsupported("spectral band replication")
	}
	return newDecoder(c, o), nil
}

// newDecoder returns a decoder for a config that check accepts.
func newDecoder(c Config, o core.Options) *Decoder {
	d := &Decoder{
		config:    c,
		limits:    o.Limits,
		rateIndex: rateIndex(c.SampleRate),
		random:    noiseSeed,
		format: core.Format{
			SampleRate: c.SampleRate,
			Channels:   c.Channels,
			Codec:      core.AAC,
			Layout:     core.DefaultLayout(c.Channels),
		},
	}
	return d
}

// Config is what the decoder was made with.
func (d *Decoder) Config() Config { return d.config }

// Format is the output format.
func (d *Decoder) Format() core.Format { return d.format }

// MaxFrames is the most frames one packet can give.
func (d *Decoder) MaxFrames() int { return frameSize }

// Preroll is one access unit, whose second half overlaps the next one.
func (d *Decoder) Preroll() core.Preroll { return core.Preroll{Packets: 1, Frames: frameSize} }

// Reset forgets earlier packets.
func (d *Decoder) Reset() {
	d.random = noiseSeed
	for i := range d.ch {
		d.silence(&d.ch[i])
	}
}

func (d *Decoder) silence(c *channel) {
	clear(c.overlap[:])
	c.prevShape = 0
}

// Decode decodes one access unit into dst, which needs room for 1024 frames,
// and returns the number of frames written. See oneaudio.Decoder for the
// contract. After a damaged packet the next one starts from silence.
func (d *Decoder) Decode(packet []byte, dst []float32) (frames int, err error) {
	if len(packet) > d.limits.MaxPacketBytes {
		return 0, core.Errorf(ErrLimit, core.AAC, -1, "packet of %d bytes", len(packet))
	}
	channels := d.config.Channels
	if len(dst) < frameSize*channels {
		return 0, io.ErrShortBuffer
	}
	if _, err := d.parse(packet); err != nil {
		for i := range d.ch {
			d.silence(&d.ch[i])
		}
		return 0, err
	}
	d.synthesize()
	const scale = 1.0 / 32768
	for n := range channels {
		for i, v := range d.ch[n].time {
			dst[i*channels+n] = v * scale
		}
	}
	return frameSize, nil
}

// synthesize turns the parsed block into the time samples of each channel.
func (d *Decoder) synthesize() {
	channels := d.config.Channels
	for n := range channels {
		d.ch[n].dequantize()
	}
	d.substituteNoise()
	if d.commonWindow {
		d.jointStereo()
	}
	for n := range channels {
		c := &d.ch[n]
		if c.tns {
			d.shapeNoise(c)
		}
		d.filterbank(c)
	}
}
