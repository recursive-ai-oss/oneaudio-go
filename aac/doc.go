// Package aac decodes AAC audio, mono and stereo: AAC LC with core sampling
// rates from 8 to 48 kHz, and HE-AAC (LC with spectral band replication, SBR)
// and HE-AAC v2 (with parametric stereo), whose output rate is up to 96 kHz.
//
// NewDecoder returns a decoder for single access units, such as the packets of
// an MP4 or Matroska file, given their AudioSpecificConfig. ADTS files are
// opened through oneaudio.Open, which importing the oneaudio package sets up.
// ADTS records neither a length nor the encoder's delay, so nothing is trimmed.
//
// SBR and parametric stereo are recognised however they are signalled: by the
// audio object type of the configuration, by its backward compatible extension,
// or only by the data itself. See Decoder for how that settles the format. For
// ADTS files oneaudio.Open looks at the first frames before it reports one.
//
// Parametric stereo is decoded as in the baseline profile: interchannel phase
// parameters are skipped. Above an output rate of 48 kHz only the SBR start
// frequency index 9 is known; a stream with another one keeps its rate but
// loses the band above the core's.
//
// Multichannel streams, dual mono with SBR, cores above 48 kHz, 960-sample
// frames and the other audio object types (Main, SSR, LTP, the error resilient
// and low delay types) give errors wrapping errors.ErrUnsupported. Checksums
// are not verified.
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
