// Package aac decodes AAC LC audio, mono and stereo, with sampling rates from 8
// to 48 kHz.
//
// NewDecoder returns a decoder for single access units, such as the packets of
// an MP4 or Matroska file, given their AudioSpecificConfig. ADTS files are
// opened through oneaudio.Open, which importing the oneaudio package sets up.
// ADTS records neither a length nor the encoder's delay, so nothing is trimmed.
//
// Multichannel streams, cores above 48 kHz, 960-sample frames and the other
// audio object types (Main, SSR, LTP, the error resilient and low delay types)
// give errors wrapping errors.ErrUnsupported. Frame checksums are not verified.
//
// The numeric tables come from 3GPP TS 26.410.
package aac

import "recursiveai.org/go/oneaudio/internal/core"

// Option configures NewDecoder; the options of the oneaudio package are these.
type Option = core.Option

// The kinds of error, the same values as in the oneaudio package. Unsupported
// input wraps errors.ErrUnsupported instead.
var (
	// ErrFormat means the data is damaged or is not what it claims to be.
	ErrFormat = core.ErrFormat
	// ErrLimit means a limit was exceeded.
	ErrLimit = core.ErrLimit
)
