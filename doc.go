// Package oneaudio decodes MP3, AAC, FLAC, Opus and Vorbis audio, from files
// and from packets.
//
// Open takes a file and gives a Stream of float32 samples. NewDecoder takes a
// codec and its configuration and gives a Decoder for packets that come from
// somewhere else, such as an MP4 or WebM demuxer.
//
// Samples are interleaved float32, nominally in [-1, 1] and not clipped, with
// channels in WAVE order. A frame is one sample for every channel; lengths,
// positions and counts are in frames. Nothing is resampled or mixed: audio
// comes out at its own rate and channel count.
//
// # Errors
//
// Errors about the input are of type *Error and wrap one of ErrFormat (damaged
// data), ErrLimit (a limit in Limits was exceeded) or errors.ErrUnsupported (a
// format, codec or profile that is not decoded). Errors from the reader are
// returned so that errors.Is finds them.
//
// All input is treated as hostile. Sizes are checked before anything is
// allocated for them.
//
// # Concurrency
//
// A Stream or Decoder is for one goroutine at a time. Separate ones share
// nothing that changes, and none of them starts a goroutine.
package oneaudio
