package oneaudio

import (
	"errors"

	"recursiveai.org/go/oneaudio/internal/core"
)

// Codec names an audio coding format: MP3, AAC, FLAC, Opus or Vorbis. The zero
// value means unknown. Its String method returns the lower-case name, such as
// "mp3".
type Codec = core.Codec

// The codecs.
const (
	MP3    = core.MP3    // MPEG-1, 2 and 2.5 Audio Layer III
	AAC    = core.AAC    // AAC LC, HE-AAC and HE-AAC v2
	FLAC   = core.FLAC   // FLAC
	Opus   = core.Opus   // Opus
	Vorbis = core.Vorbis // Vorbis I
)

// ChannelLayout is a set of speaker positions, one bit each, with the values of
// WAVEFORMATEXTENSIBLE's channel mask. Channels are interleaved in the order of
// their bits, lowest first. Zero means the positions are not specified.
type ChannelLayout = core.ChannelLayout

// The speaker positions.
const (
	SpeakerFrontLeft          = core.FrontLeft
	SpeakerFrontRight         = core.FrontRight
	SpeakerFrontCenter        = core.FrontCenter
	SpeakerLowFrequency       = core.LowFrequency
	SpeakerBackLeft           = core.BackLeft
	SpeakerBackRight          = core.BackRight
	SpeakerFrontLeftOfCenter  = core.FrontLeftOfCenter
	SpeakerFrontRightOfCenter = core.FrontRightOfCenter
	SpeakerBackCenter         = core.BackCenter
	SpeakerSideLeft           = core.SideLeft
	SpeakerSideRight          = core.SideRight
)

// Format describes decoded audio. Its fields are:
//
//	SampleRate int           // frames per second
//	Channels   int           // samples in a frame, 1 to 8
//	Codec      Codec         // what was decoded
//	BitDepth   int           // bits per sample of a lossless source, 0 for lossy codecs
//	Layout     ChannelLayout // speaker positions, or 0 if unspecified
//
// SampleRate and Channels are 0 while not yet known, as in an MP3 Decoder before
// its first frame.
type Format = core.Format

// Preroll says how much a Decoder must decode and discard before the first
// frame wanted after a Reset, for its output to be right from that frame on.
// Its fields are:
//
//	Packets int // whole packets before the one holding the wanted frame
//	Frames  int // frames before the wanted frame
//
// Both must be satisfied: start early enough that at least Packets packets and
// at least Frames frames come first. At the start of a stream there is nothing
// to discard. Both are zero for FLAC.
type Preroll = core.Preroll

// Limits bounds what a file or configuration can make a Stream or Decoder use.
// A field that is zero or negative takes its default. Its fields are:
//
//	MaxPacketBytes  int           // largest compressed packet or frame; default 16 MiB
//	MaxHeaderBytes  int           // header and metadata bytes held in memory; default 16 MiB
//	MaxDecoderBytes int           // tables a decoder builds from headers; default 64 MiB
//	MaxSilence      time.Duration // silence a Stream inserts for missing audio; default 1 minute
//
// Exceeding one gives an error wrapping ErrLimit. MaxSilence counts the audio
// missing altogether, not the silence that stands in for a packet that failed to
// decode, and starts afresh at each SeekFrame.
type Limits = core.Limits

// Option configures Open and NewDecoder.
type Option = core.Option

// Strict makes a Stream return the first damage it meets as an error. By
// default it skips damage, puts silence where the audio was and counts it (see
// Stream.Skipped). A codec may also refuse departures from its specification
// (FLAC does). A Decoder reports every bad packet with or without Strict.
func Strict() Option { return func(o *core.Options) { o.Strict = true } }

// WithLimits replaces the default limits.
func WithLimits(l Limits) Option { return func(o *core.Options) { o.Limits = l } }

// Error is an error about the input, found with errors.As. Its fields are:
//
//	Codec  Codec  // zero if the codec is not known
//	Offset int64  // bytes from where the input starts, or -1 if unknown, as for packets
//	Reason string // detail for people; its wording may change
//	Err    error  // ErrFormat, ErrLimit or errors.ErrUnsupported
//
// Unwrap returns Err, so errors.Is(err, oneaudio.ErrFormat) and the like work.
// The input of Open starts at the reader's position when Open is called.
type Error = core.Error

// The kinds of error, besides errors.ErrUnsupported. The codec packages return
// these same values.
var (
	// ErrFormat means the data is damaged or is not what it claims to be.
	ErrFormat = core.ErrFormat
	// ErrLimit means a limit in Limits was exceeded.
	ErrLimit = core.ErrLimit
)

// Decoder turns the packets of one stream into samples. It never trims encoder
// delay or padding; whatever supplies the packets knows what to trim.
//
// No methods will be added to this interface; further abilities are methods of
// the codec packages' decoders or separate interfaces.
//
// # Output format
//
// What a configuration announces can differ from what the packets hold. With
// HE-AAC, spectral band replication (SBR) doubles the sample rate and the
// frames in a packet, and parametric stereo turns one channel into two, and an
// AudioSpecificConfig need not declare either. So Format, not the
// configuration, is where to read the output format:
//
//   - Before the first successful Decode, Format is what the configuration
//     promises, and it may still change.
//   - After it, Format is final: no later packet changes the sample rate or
//     the channel count, and Reset keeps them.
//   - MaxFrames allows from the start for the doubled frame size whenever the
//     configuration leaves SBR possible.
//
// A buffer of MaxFrames() * max(2, Format().Channels) samples therefore holds
// the output of any packet, from the first one on. A smaller buffer, such as
// MaxFrames() * Format().Channels for a configuration that announces mono, can
// be too short for the first packet: see Decode.
type Decoder interface {
	// Format is the output format, as far as it is known: see above.
	Format() Format

	// MaxFrames is the most frames one packet can give. It never changes.
	MaxFrames() int

	// Decode decodes one packet into dst and returns the number of frames
	// written, which may be 0 (a first Vorbis packet, for example).
	//
	// If dst is too small for this packet it returns io.ErrShortBuffer,
	// consumes nothing and leaves the decoding state as it was, so the same
	// packet can be passed again with a larger buffer. Format already reports
	// the format of that packet.
	//
	// An empty packet asks the Opus decoder to conceal one lost packet, as
	// long as the previous one; other codecs reject it.
	//
	// A bad packet gives an error wrapping ErrFormat and no frames. A packet
	// larger than Limits.MaxPacketBytes gives one wrapping ErrLimit. A packet
	// holding something that is not decoded, such as a change of sample rate
	// (or, for FLAC, of channel count or bit depth) within the stream, gives
	// one wrapping errors.ErrUnsupported. Those two consume nothing. The
	// Decoder remains usable after any error, and the contents of dst are
	// unspecified after any error but io.ErrShortBuffer.
	//
	// A packet that only lacks earlier data, as after Reset, is not an error:
	// it gives silence or fewer frames. packet is not kept or changed, and
	// Decode does not allocate once warmed up.
	Decode(packet []byte, dst []float32) (frames int, err error)

	// Preroll is what to decode and discard before a seek target. It can change
	// as packets are decoded (MP3, AAC): ask at each seek, not once.
	Preroll() Preroll

	// Reset forgets earlier packets. Call it after a seek or a gap. It keeps
	// a settled output format.
	Reset()
}

// NewDecoder returns a Decoder for packets of codec c. config is the codec's
// configuration, in this form whatever container the packets came from:
//
//	MP3     none; config is ignored
//	AAC     AudioSpecificConfig
//	FLAC    "fLaC" followed by the metadata blocks, STREAMINFO first
//	Opus    OpusHead as in RFC 7845
//	Vorbis  the three header packets, Xiph-laced as in Matroska's CodecPrivate
//
// config is not kept or changed. A codec or profile that is not decoded gives
// an error wrapping errors.ErrUnsupported.
//
// The result is the codec package's *Decoder (*flac.Decoder for FLAC, and so on),
// so a type assertion reaches its other methods.
func NewDecoder(c Codec, config []byte, opts ...Option) (Decoder, error) {
	p := core.Lookup(c)
	if p == nil {
		return nil, core.Errorf(errors.ErrUnsupported, c, -1, "no decoder for this codec")
	}
	d, err := p.NewDecoder(config, core.Resolve(opts))
	if err != nil {
		return nil, err
	}
	return d, nil
}
