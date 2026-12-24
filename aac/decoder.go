package aac

import (
	"errors"
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
)

// Decoder decodes single access units (raw_data_blocks), such as the packets of
// an MP4 or Matroska file. It satisfies oneaudio.Decoder. It is for one
// goroutine at a time.
//
// A stream with spectral band replication (SBR, HE-AAC) gives 2048 frames a
// packet at twice the core's sampling rate, and parametric stereo (HE-AAC v2)
// makes two channels of one. A configuration need not declare either: without
// a declaration, the first packet Decode accepts settles the format. A mono
// stream with SBR whose first packet does not show whether it has parametric
// stereo, lacking the SBR header, comes out as two channels, which are equal
// unless parametric stereo follows. A decoder that has decoded the stream's
// first packet, and is then Reset, keeps the format that packet showed.
//
// Output is the same on every run. Noise (perceptual noise substitution and
// SBR's noise floor) is drawn from generators that Reset restarts, so noise
// decoded after a seek differs in its samples, though not in its energy, from a
// linear decode.
//
// A Decoder comes from NewDecoder; its zero value is not usable.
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

	// What the block's fill elements hold.
	fills, fillLen, singles int
	fillPair                bool
	payload                 [maxSBRBytes]byte

	settled   bool        // the output format is final
	probedSBR bool        // the last block probed shows SBR
	sbr       *sbrDecoder // nil without SBR
	output    [2][2 * frameSize]float32
	// seekFirst: Reset came before any unit was decoded, so what follows is not
	// the start of the stream.
	seekFirst bool

	// Scratch space of the filterbank.
	window [2 * frameSize]float32
	work   [frameSize / 2]complex64
}

// noiseSeed starts the generator of perceptual noise substitution. ISO/IEC
// 14496-3 4.6.13 asks only for random values, so the generator and its seed
// are a free choice; the state must not be zero.
const noiseSeed = 2463534242

// NewDecoder returns a decoder for the stream that config, an
// AudioSpecificConfig, describes. AAC LC with one or two channels and a
// sampling rate of 8 to 48 kHz is decoded, alone or with SBR and parametric
// stereo; anything else gives an error wrapping errors.ErrUnsupported.
func NewDecoder(config []byte, opts ...Option) (*Decoder, error) {
	o := core.Resolve(opts)
	if len(config) > o.Limits.MaxHeaderBytes {
		return nil, core.Errorf(ErrLimit, core.AAC, -1, "AudioSpecificConfig of %d bytes", len(config))
	}
	c, err := ParseConfig(config)
	if err != nil {
		return nil, err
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
		format:    core.Format{Codec: core.AAC},
	}
	channels := c.Channels
	if c.PS {
		channels = 2
	}
	d.setFormat(c.SBR, channels)
	return d
}

// Config is what the decoder was made with.
func (d *Decoder) Config() Config { return d.config }

// downsampled reports that the configuration asks for SBR at the core's rate.
func (d *Decoder) downsampled() bool {
	return d.config.SBR && d.config.ExtensionRate == d.config.SampleRate
}

func (d *Decoder) setFormat(sbr bool, channels int) {
	rate := d.config.SampleRate
	if sbr && !d.downsampled() {
		rate *= 2
	}
	d.format.SampleRate, d.format.Channels = rate, channels
	d.format.Layout = core.DefaultLayout(channels)
}

// Format is the output format: see oneaudio.Decoder. It is what the
// configuration declares until the first successful Decode.
func (d *Decoder) Format() Format { return d.format }

// MaxFrames is the most frames one packet can give: 2048, or 1024 when the
// configuration declares that there is no SBR.
func (d *Decoder) MaxFrames() int {
	if d.config.SBRAbsent {
		return frameSize
	}
	return 2 * frameSize
}

// sbrPreroll is how far back a seek goes with SBR once its header is at hand.
// The filters and the overlap need two access units. More is needed because
// envelopes and noise floors are mostly coded as differences from those before
// (ISO/IEC 14496-3, 4.6.18.3), and are wrong until a unit codes them afresh:
// going back 3 units lost parts of the high band altogether after some seeks
// in the streams measured, and 9 left no block of it more than 4 dB off.
const sbrPreroll = 9

// psPreroll is how far back a seek goes in a stream that may use parametric
// stereo. Its header (ISO/IEC 14496-3, 8.6.4), and parameters that do not build
// on earlier frames, are only sent from time to time: about once a second by
// the encoders measured, which is at most 23 access units at the core rates of
// HE-AAC v2 (up to 24 kHz). One more gets from there to the wanted unit.
const psPreroll = 24

// headerPreroll is how far back a seek goes when the decoder has no SBR header
// to decode with. Encoders repeat the header (ISO/IEC 14496-3, 4.4.2.8), and
// that of parametric stereo with it, about once a second of audio: rate/1024
// access units, rounded up, at a core of rate Hz. The unit with the header codes
// its data afresh, so three more are enough for the filters and what follows.
func headerPreroll(rate int) int { return (rate+frameSize-1)/frameSize + 3 }

// Preroll is one access unit, whose second half overlaps the next one, or 9
// with SBR, whose data build on earlier units for longer, or 24 where there may
// be parametric stereo (a mono core with stereo output), whose settings are
// sent about once a second. Before the format is settled it allows for SBR and
// parametric stereo wherever the configuration and the core rate leave them
// likely, so it can be larger than it is after the first packet.
//
// With SBR those are the values once the decoder has an SBR header that it
// keeps across Reset. Until then, it also goes back far enough to meet one in a
// stream that repeats it at least once a second: the core rate divided by 1024,
// rounded up, plus 3 access units (27 at a 24 kHz core, 50 at 48 kHz), or 24 if
// that is more and there may be parametric stereo. So a decoder that has decoded
// nothing asks for that many wherever SBR is possible, even if the stream then
// turns out to be plain AAC LC. A stream that repeats its header less often
// lacks the high band, and the stereo image of parametric stereo, after a seek
// until the header comes.
//
// A decoder keeps the header if the first SBR data it decoded had one, or if
// Reset was called before it decoded any unit, as for a seek that is its first
// act. A stream whose first unit has no header, as one cut out of a longer
// stream, loses it at each Reset, so that a seek to its start gives what a
// linear decode does; Preroll therefore stays long for it.
func (d *Decoder) Preroll() Preroll {
	sbr := d.sbr != nil
	ps := sbr && d.format.Channels == 2
	if !d.settled {
		sbr = d.config.SBR || !d.config.SBRAbsent && d.config.SampleRate <= 24000
		ps = sbr && !d.config.PSAbsent
	}
	if !sbr {
		return core.Preroll{Packets: 1, Frames: frameSize}
	}
	packets := sbrPreroll
	if ps && d.config.Channels == 1 {
		packets = psPreroll
	}
	if d.sbr == nil || !d.sbr.parser.keepsHeader() {
		packets = max(packets, headerPreroll(d.config.SampleRate))
	}
	frames := packets * frameSize
	if !d.downsampled() {
		frames *= 2
	}
	return core.Preroll{Packets: packets, Frames: frames}
}

// Reset forgets earlier packets.
func (d *Decoder) Reset() {
	d.random = noiseSeed
	for i := range d.ch {
		d.silence(&d.ch[i])
	}
	if d.sbr != nil {
		d.sbr.reset()
	}
	if !d.settled {
		d.seekFirst = true
	}
}

func (d *Decoder) silence(c *channel) {
	clear(c.overlap[:])
	c.prevShape = 0
}

// Decode decodes one access unit into dst and returns the number of frames
// written: 1024, or 2048 with SBR. See oneaudio.Decoder for the contract. After
// a damaged packet the next one starts from silence.
func (d *Decoder) Decode(packet []byte, dst []float32) (frames int, err error) {
	if len(packet) > d.limits.MaxPacketBytes {
		return 0, core.Errorf(ErrLimit, core.AAC, -1, "packet of %d bytes", len(packet))
	}
	if _, err := d.parse(packet); err != nil {
		// A packet that is not decoded leaves no trace; a damaged one has lost
		// the audio the next would overlap.
		if errors.Is(err, ErrFormat) {
			for i := range d.ch {
				d.silence(&d.ch[i])
			}
		}
		return 0, err
	}
	if !d.settled {
		d.probe()
	}
	frames, channels := frameSize, d.format.Channels
	sbr := d.sbr != nil || !d.settled && d.probedSBR
	if sbr && !d.downsampled() {
		frames *= 2
	}
	if len(dst) < frames*channels {
		return 0, io.ErrShortBuffer
	}
	if !d.settled {
		d.settled = true
		if sbr && d.sbr == nil {
			d.sbr = newSBR(2*d.config.SampleRate, d.downsampled())
			if d.seekFirst {
				d.sbr.parser.assumeStart()
			}
		}
	}
	d.synthesize()
	const scale = 1.0 / 32768
	if d.sbr == nil {
		if channels == 2 {
			interleave(dst, d.ch[0].time[:], d.ch[1].time[:], scale)
		} else {
			for i, v := range d.ch[0].time {
				dst[i] = v * scale
			}
		}
		return frames, nil
	}
	f := &d.sbr.frame
	f.present = false
	if d.fills > 0 {
		d.sbr.parser.parse(f, d.payload[:d.fillLen], d.sbr.rate, d.fillPair)
	}
	coreChannels := [2]*channel{&d.ch[0], &d.ch[1]}
	d.sbr.process(coreChannels[:d.config.Channels], &d.output, channels)
	if channels == 2 {
		interleave(dst, d.output[0][:frames], d.output[1][:frames], scale)
	} else {
		for i, v := range d.output[0][:frames] {
			dst[i] = v * scale
		}
	}
	return frames, nil
}

// interleave writes two channels to dst, scaled.
func interleave(dst, left, right []float32, scale float32) {
	right = right[:len(left)]
	for i, v := range left {
		p := dst[2*i : 2*i+2 : 2*i+2]
		p[0], p[1] = v*scale, right[i]*scale
	}
}

// probe sets the format that the first block shows. It can be asked again, for
// a block that did not fit the caller's buffer.
func (d *Decoder) probe() {
	c := &d.config
	if !c.SBR && (c.SBRAbsent || d.fills == 0) {
		d.probedSBR = false
		d.setFormat(false, c.Channels)
		return
	}
	channels := c.Channels
	if channels == 1 && !c.PSAbsent {
		// Only the payload tells whether there is parametric stereo, and only
		// one that is read against a header can say there is none.
		channels = 2
		if !c.PS && d.fills > 0 {
			var p sbrParser
			var f sbrFrame
			p.parse(&f, d.payload[:d.fillLen], 2*c.SampleRate, d.fillPair)
			if f.ok && !f.hasPS {
				channels = 1
			}
		}
	}
	d.probedSBR = true
	d.setFormat(true, channels)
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
