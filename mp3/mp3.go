// Package mp3 decodes MPEG Audio Layer III: MPEG-1, MPEG-2 and the MPEG-2.5
// extension, mono and stereo, at constant, variable and free-format bit rates.
// Layers I and II are not decoded.
//
// NewDecoder returns a decoder for single frames, such as the packets of an MP4
// or WebM file. Files are opened through oneaudio.Open, which importing the
// oneaudio package sets up: it skips ID3v1, ID3v2 and APE tags and trims the
// encoder delay and padding that a Xing or Info tag with a LAME extension
// records.
//
// Audio has one sample rate: where the frames of a file change theirs, as when
// two files have been joined, reading ends with an error wrapping
// errors.ErrUnsupported.
//
// Frame checksums are not verified.
package mp3

import "recursiveai.org/go/oneaudio/internal/core"

// Option configures NewDecoder; the options of the oneaudio package are these.
type Option = core.Option

// The kinds of error, the same values as in the oneaudio package. Unsupported
// input, such as Layer II, wraps errors.ErrUnsupported instead.
var (
	// ErrFormat means the data is damaged or is not what it claims to be.
	ErrFormat = core.ErrFormat
	// ErrLimit means a limit was exceeded.
	ErrLimit = core.ErrLimit
)
