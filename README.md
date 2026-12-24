# oneaudio

Pure Go audio decoding: MP3, AAC (with HE-AAC), FLAC, Opus and Vorbis, from
files or from packets, in one module with no cgo and no dependencies.

```go
f, err := os.Open("song.mp3") // or .aac, .flac, .opus, .ogg
if err != nil {
	log.Fatal(err)
}
defer f.Close()
s, err := oneaudio.Open(f) // the format is recognised from the content
if err != nil {
	log.Fatal(err)
}
format := s.Format() // for example 44100 Hz, 2 channels
buf := make([]float32, 4096*format.Channels)
for {
	frames, err := s.Read(buf)
	play(buf[:frames*format.Channels]) // your sound output
	if err == io.EOF {
		break
	}
	if err != nil {
		log.Fatal(err)
	}
}
```

- **One API for five codecs.** No separate library, sample format and seek
  behaviour to learn for each one.
- **Made for players.** `SeekFrame` lands on the exact sample frame, the silence
  encoders add is trimmed where the file records it, and a damaged stretch is
  skipped with the timeline kept.
- **Accurate.** FLAC is bit-exact, MP3 and AAC stay within the error ISO allows a
  full-accuracy decoder on its own test streams, and Opus passes all twelve of the
  RFC's test vectors.
- **Also decodes packets.** If your audio comes out of a video file, an `.m4a` or
  the network as separate compressed packets, `NewDecoder` decodes them one by
  one, and says how much to decode before a seek point.
- **Limits for files you don't trust.** Packet size, header size, the memory for
  decoding tables and the silence put in for missing audio are capped, and you can
  change each cap (`Limits`). Decoding time isn't capped: a small file can hold
  hours of audio, so stop reading when you have enough. Before 1.0, every codec's
  decoder and the file readers were fuzzed, 16 targets for half an hour each,
  without a failure.
- **Fast.** A minute of stereo music decodes in 42 to 189 ms on one core of a Ryzen
  9 7950X3D. For MP3, AAC, FLAC and Vorbis files that is ahead of every other Go
  decoder we measured without assembly; for Opus it is about level with the
  fastest. Some decoders that use assembly are faster still
  ([measurements](docs/speed.md)).
- **Light at run time.** No goroutines, and no allocation per read or packet once
  warmed up.

oneaudio decodes. It does not encode, play to a sound device, resample or mix:
samples come out as `float32` at the file's own rate and channel count.

## Install

```sh
go get recursiveai.org/go/oneaudio
```

Go 1.24 or later.

## What it decodes

| Codec | Decoded | Files |
|---|---|---|
| MP3 | MPEG-1, 2 and 2.5 Layer III, any bit rate mode | `.mp3` |
| AAC | AAC LC, HE-AAC and HE-AAC v2, mono and stereo | `.aac` (ADTS) |
| FLAC | 4 to 32 bits, 1 to 8 channels | `.flac`, Ogg FLAC |
| Opus | all modes, 1 to 8 channels, at 48 kHz | `.opus`, `.ogg` |
| Vorbis | Vorbis I, 1 to 8 channels | `.ogg` |

It does not open `.m4a`, `.mp4` or `.webm` files itself: take their packets with a
library that reads those containers and pass them to `NewDecoder`. Multichannel
AAC is not decoded, nor are MPEG Layers I and II (`.mp1`, `.mp2`); they give an
error wrapping `errors.ErrUnsupported`.

FLAC can also be read as exact integer samples, with
[`flac.Open`](https://pkg.go.dev/recursiveai.org/go/oneaudio/flac).

## Documentation

[API reference](https://pkg.go.dev/recursiveai.org/go/oneaudio), with examples
for playing a file, decoding packets and reading Ogg pages. How fast it is and
how that was measured: [speed](docs/speed.md).

## Licence

MIT or Apache-2.0, at your choice ([MIT](LICENSE-MIT),
[Apache-2.0](LICENSE-APACHE)). Some constant
tables come from the Opus specification, whose licence is in the
[notices](THIRD-PARTY-NOTICES.md).
