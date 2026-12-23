// Package vorbis decodes Vorbis I, both floor types, with one to eight channels
// in WAVE channel order.
//
// NewDecoder returns a decoder for the packets of a container. Its
// configuration is the three header packets in one Xiph-laced block, the layout
// of Matroska's CodecPrivate. Ogg Vorbis files are opened through
// oneaudio.Open, which importing the oneaudio package sets up: it places the
// audio as the granule positions say, trimming the start and the end.
//
// In a chained file, links play one after another while they have the channel
// count and sample rate of the first. At the first that differs, reading ends
// with an error wrapping errors.ErrUnsupported. A later link that is damaged
// where it starts ends playback there: the damage is skipped over, or returned
// by a strict stream.
package vorbis

import "recursiveai.org/go/oneaudio/internal/core"

// Option configures NewDecoder; it is the oneaudio package's Option.
type Option = core.Option

// Limits bounds what a configuration or packet can make a Decoder use; it is
// the oneaudio package's Limits. Zero fields take their defaults.
type Limits = core.Limits

// The kinds of error, besides errors.ErrUnsupported: the same values as in the
// oneaudio package.
var (
	// ErrFormat means the data is damaged or is not what it claims to be.
	ErrFormat = core.ErrFormat
	// ErrLimit means a limit in Limits was exceeded.
	ErrLimit = core.ErrLimit
)

// WithLimits replaces the default limits.
func WithLimits(l Limits) Option { return func(o *core.Options) { o.Limits = l } }
