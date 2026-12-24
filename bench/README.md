# Speed of oneaudio against other pure-Go decoders

The bar, per codec: at or ahead of the fastest pure-Go decoder that decodes the
same file correctly, and where there is none, at least 100 times faster than
playback on one CPU core.

    ./run.sh

makes the inputs, checks every decoder, runs the benchmarks at `-cpu 1` and
prints one line per input and operation:
ours, the best competitor without assembly, which decides the bar, and the best
default build. It needs ffmpeg (with libmp3lame,
libvorbis, libopus and libflite), ffprobe and curl, and a Go toolchain of the
version in `go.mod`; this is a module of its own, so the library itself keeps
requiring nothing. `./run.sh -c 1 -t 1x` shows quickly that everything runs, and
`./run.sh '^mp3-128k/decode'` runs a part.

## Decoders

| Codec | Compared with |
|---|---|
| MP3 | hajimehoshi/go-mp3, llehouerou/go-mp3, tphakala/go-mp3 |
| FLAC | mewkiz/flac, tphakala/go-flac |
| Vorbis | jfreymuth/oggvorbis, gen2brain/vorbis |
| Opus | tphakala/go-opus, thesyncim/gopus, pion/opus, fzn0x/mixmusic (packets only) |
| AAC-LC, HE-AAC | tphakala/go-aac, gen2brain/aac, fzn0x/mixmusic, skrashevich/go-aac, llehouerou/go-aac |

Versions are in `go.mod`. They are Go code only. Libraries that use cgo, load a
native library, or carry a C or WebAssembly build of another decoder (as machine
translations of C do, among them thesyncim/goaac and kazzmir/opus-go) are left
out, and so are players' wrappers around the decoders above (beep, Ebitengine).
Ports of C decoders written in Go are in.

## Assembly

oneaudio has none. **The bar is against each competitor's build without
assembly**; its default build is timed and shown beside it. `run.sh` makes a
second pass, built with `-tags noasm,purego` and run with `SIMD_DISABLE=all`,
over the libraries that have assembly:

| Library | Assembly for | Turned off by |
|---|---|---|
| tphakala/go-mp3 | amd64, arm64 | `noasm` tag |
| tphakala/go-aac | amd64, arm64 | `noasm` tag and `SIMD_DISABLE=all` |
| tphakala/go-flac | amd64, arm64 | `SIMD_DISABLE=all` |
| tphakala/go-opus | amd64, arm, arm64 | `SIMD_DISABLE=all` |
| gen2brain/aac, gen2brain/vorbis | amd64, arm64, riscv64 | `noasm` tag |
| pion/opus | arm64 | `purego` tag |

`SIMD_DISABLE` is the switch of github.com/tphakala/simd, through which these
libraries detect the CPU: `all` clears every feature, which their documentation
gives as the way to take the Go code. The other libraries have no assembly. The
Go standard library's own stays on, for them as for oneaudio.

Each library is used through its public API as its documentation shows. Where a
library has no file reader, the benchmark walks the frames and calls its packet
decoder. An operation a library does not offer has no entry: gopus, for one,
finds packets in an Ogg file but does not seek in the audio.

## Correctness first

Every decoder's output is compared with ffmpeg's decode of the same file, and
for HE-AAC with the reference output ISO publishes with the streams:

- the sample rate and channel count must match;
- the output may be shifted and longer or shorter by up to 8192 frames, since
  libraries differ in the delay and padding they trim;
- after removing that shift, the RMS difference must be at most
  2^-11/sqrt(12) of full scale (the limited accuracy of ISO/IEC 11172-4);
  FLAC must match exactly. The first and last 4096 frames are not compared for
  lossy codecs;
- a seek must land on the frame asked for, with the same accuracy over the next
  4096 frames (looser for Opus, whose state converges after a seek, and HE-AAC,
  whose noise differs after one).

A decoder that fails is listed under the table with the reason and is not timed
for that input. `go test -run TestCorrect -v` shows every result.

## What is timed

A run takes each filter's benchmarks `-c` times over, once through the default
builds and once through those without assembly each time, so that a change in
the machine's speed during the run falls on all decoders alike. The times in the
table are medians.

A ratio is the median, over the rounds, of the competitor's time over ours in
the same round, and its spread is the interquartile range of those ratios; the
best competitor is the one with the lowest ratio. A ratio closer to 1 than its
spread is a **tie**, whichever side of 1 it is on; with a single round there is
no spread and no tie. The other decoders and whatever else the machine is doing
share the time of a round, so two results of one round need not have run under
the same load.

- **decode**: open the file from memory and decode all of it. `x-realtime` is
  the audio's duration over the time taken; MB/s counts compressed bytes.
- **open**: open only. Libraries read different amounts here: some scan the
  whole file to find its length.
- **seek**: one seek in an open file and the 4096 frames after it.
- **packets**: decode every packet with the packet decoder, no container.

The bar applies to decode and packets; open and seek are for information.

Each library produces its own natural output and nothing is converted while
the clock runs: oneaudio gives float32 (int32 for FLAC, like mewkiz/flac);
go-mp3 and its fork, go-flac, go-opus and go-aac give 16 or 24-bit
integers; the others give float32. go-flac's MD5 verification is turned off, as
oneaudio does none.

## Inputs

`gen.sh` makes them in `data/`, which is not committed: a minute of synthetic
stereo music (changing chords, beats, a noise floor) as MP3 at 128 and 320
kbit/s and VBR, FLAC at 16 and 24 bits, Vorbis, Opus at 128, 256 and 510
kbit/s and AAC-LC; a minute of synthetic speech as mono Opus at 24 kbit/s
(SILK) and 32 kbit/s (hybrid). AAC is encoded without perceptual
noise substitution, whose noise differs from one decoder to another. ffmpeg has
no HE-AAC encoder, so the HE-AAC inputs are two ISO/IEC 14496-26 conformance
streams, 43 seconds of HE-AAC and 14 seconds of HE-AAC v2.
