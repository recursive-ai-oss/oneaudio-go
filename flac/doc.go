// Package flac decodes FLAC (RFC 9639): 4 to 32 bits per sample and 1 to 8
// channels, from native FLAC files, Ogg FLAC files and packets.
//
// Open reads a file and gives its samples as float32 or as integers. A float32
// holds 24 bits exactly; for deeper sources use the integer methods, ReadInt
// and DecodeInt, which are exact at every depth. Integer samples are sign
// extended to 32 bits and keep the source's scale: at 16 bits they lie in
// [-32768, 32767].
//
// NewDecoder decodes single frames that come from a container. Its
// configuration is "fLaC" followed by the metadata blocks, STREAMINFO first.
//
// A stream has one sample rate, channel count and bit depth throughout. Where
// they change, decoding ends with an error wrapping errors.ErrUnsupported.
package flac
