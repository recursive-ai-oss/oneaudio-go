package flac

import "recursiveai.org/go/oneaudio/internal/core"

// The types below are the oneaudio package's, so that this package can be used
// without it.

// Option configures Open and NewDecoder.
type Option = core.Option

// Limits bounds what a file or configuration can make a Stream or Decoder use.
// A field that is zero or negative takes its default. Its fields are:
//
//	MaxPacketBytes  int           // largest compressed packet or frame; default 16 MiB
//	MaxHeaderBytes  int           // header and metadata bytes held in memory; default 16 MiB
//	MaxDecoderBytes int           // tables a decoder builds from headers; default 64 MiB
//	MaxSilence      time.Duration // silence a Stream inserts for missing audio; default 1 minute
type Limits = core.Limits

// Format describes decoded audio. Its fields are:
//
//	SampleRate int           // frames per second, 0 while not yet known
//	Channels   int           // samples in a frame, 1 to 8, or 0 while not yet known
//	Codec      Codec         // what was decoded, a oneaudio.Codec
//	BitDepth   int           // bits per sample of a lossless source, 0 for lossy codecs
//	Layout     ChannelLayout // speaker positions, a oneaudio.ChannelLayout, or 0 if unspecified
type Format = core.Format

// Preroll says how much a Decoder must decode and discard before the first
// frame wanted after a Reset. Its fields are:
//
//	Packets int // whole packets before the one holding the wanted frame
//	Frames  int // frames before the wanted frame
//
// Both must be satisfied.
type Preroll = core.Preroll

// Error is an error about the input, found with errors.As. Its fields are:
//
//	Codec  Codec      // zero if the codec is not known
//	Offset int64      // bytes from where the input starts, or -1 if unknown, as for packets
//	Reason string     // detail for people; its wording may change
//	Err    error      // ErrFormat, ErrLimit or errors.ErrUnsupported
//
// Unwrap returns Err.
type Error = core.Error

// The kinds of error, besides errors.ErrUnsupported: the same values as in the
// oneaudio package.
var (
	// ErrFormat means the data is damaged or is not what it claims to be.
	ErrFormat = core.ErrFormat
	// ErrLimit means a limit in Limits was exceeded.
	ErrLimit = core.ErrLimit
)

// Strict makes a Stream return the first damage it meets, or the first
// departure from RFC 9639 that it would otherwise play through, as an error.
// By default it skips damage, puts silence where the audio was and counts it
// (see Stream.Skipped). A Decoder reports every bad packet with or without it.
func Strict() Option { return func(o *core.Options) { o.Strict = true } }

// WithLimits replaces the default limits.
func WithLimits(l Limits) Option { return func(o *core.Options) { o.Limits = l } }
