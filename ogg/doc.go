// Package ogg reads the Ogg container (RFC 3533): pages, and the packets of a
// logical stream that pages carry.
//
// Reader gives pages, checked by their CRC and found again after damage.
// Multiplexed streams arrive interleaved, told apart by their serial numbers;
// an Assembler per stream turns its pages into packets. Chained streams follow
// one another: the pages that start a later link have BOS set.
//
// Granule positions count in units the codec in the stream defines. Audio files
// are opened, seeked and played through oneaudio.Open.
package ogg

import "recursiveai.org/go/oneaudio/internal/core"

// Error is an error about the input, found with errors.As; it is the oneaudio
// package's Error. Its fields are:
//
//	Codec  oneaudio.Codec // zero: a page belongs to no codec
//	Offset int64          // byte offset in the input
//	Reason string         // detail for people; its wording may change
//	Err    error          // ErrFormat or ErrLimit
//
// Unwrap returns Err.
type Error = core.Error

// The kinds of error, the same values as in the oneaudio package.
var (
	// ErrFormat means the data is damaged or is not an Ogg page.
	ErrFormat = core.ErrFormat
	// ErrLimit means a packet is larger than the Assembler allows.
	ErrLimit = core.ErrLimit
)
