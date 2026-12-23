// Package opus decodes Opus (RFC 6716, updated by RFC 8251): every mode, and
// one to eight channels through the multistream mapping families 0 and 1 of
// RFC 7845. Output is at 48 kHz, in WAVE channel order.
//
// NewDecoder returns a decoder for the packets of a container. Its
// configuration is an OpusHead. Ogg Opus files are opened through
// oneaudio.Open, which importing the oneaudio package sets up: it discards the
// pre-skip, applies the output gain and trims the end as the granule positions
// say.
//
// In a chained file, links play one after another while they have the channel
// count of the first. At the first that differs, reading ends with an error
// wrapping errors.ErrUnsupported.
// A later link that is damaged where it starts ends playback there: the damage
// is skipped over, or returned by a strict stream.
package opus
