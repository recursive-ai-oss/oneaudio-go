package flac

import "recursiveai.org/go/oneaudio/internal/core"

// Option configures Open and NewDecoder; it is the oneaudio package's Option.
type Option = core.Option

// Limits bounds what a file or configuration can make a Reader or Decoder use;
// it is the oneaudio package's Limits. Zero fields take their defaults.
type Limits = core.Limits

// Error is an error about the input, found with errors.As; it is the oneaudio
// package's Error.
type Error = core.Error

// The kinds of error, besides errors.ErrUnsupported: the same values as in the
// oneaudio package.
var (
	// ErrFormat means the data is damaged or is not what it claims to be.
	ErrFormat = core.ErrFormat
	// ErrLimit means a limit in Limits was exceeded.
	ErrLimit = core.ErrLimit
)

// Strict makes a Reader return the first damage it meets, or the first
// departure from RFC 9639 that it would otherwise play through, as an error.
// By default it skips damage, puts silence where the audio was and counts it
// (see Reader.Skipped).
func Strict() Option { return func(o *core.Options) { o.Strict = true } }

// WithLimits replaces the default limits.
func WithLimits(l Limits) Option { return func(o *core.Options) { o.Limits = l } }
