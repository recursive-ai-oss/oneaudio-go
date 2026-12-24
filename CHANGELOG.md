# Changelog

## 1.0.1 (2026-12-24)

### Fixed

- **Small crafted files could keep a program busy for a very long time.** One
  call of `Stream.Read` or `SeekFrame` decoded every packet before the audio it
  returned, even those nothing is heard of. An Ogg Vorbis file of 5 KB took 6
  seconds, and the time grew with the size of the file. Such packets are no longer
  decoded, beyond what later audio depends on, in any codec. FLAC seeks no longer
  decode the frames before their target. Please update if you open files you do
  not control.
- A chained Ogg Vorbis file with large setup headers could hold several times
  `Limits.MaxDecoderBytes`. Only one link's tables are kept now.
- Vorbis blocks that code only silence, and some patterns of lost Opus packets,
  cost less to decode.
- **Chained Ogg files:** where the end of a link was trimmed by more than its last
  packet, silence was put in and the start of the next link was cut.
- **HE-AAC after a seek:** the high band could drop out for a moment, and with a
  packet decoder that had not read the start of the stream it could be missing for
  up to a second, with the stereo image. A stream cut out of a longer one could
  lose its high band after any seek. `Preroll` now asks for as many packets as it
  takes: 9 instead of 3, still 24 where there may be parametric stereo, and about
  a second of audio until the decoder has met the stream's settings.
- **HE-AAC files that begin in the middle of a stream:** `Open` could give a mono
  stream as two equal channels. It now reads on until it can tell.

### Known limits

- The samples just after an HE-AAC seek are close to those of a linear read, not
  equal: in a few places the high band was up to 4 dB off for a moment.
- A packet decoder whose first packet lacks the HE-AAC stream's settings gives two
  equal channels for a mono stream, unless its configuration rules out parametric
  stereo. Decoding the stream's first packet before the first seek avoids it,
  where that packet has the settings.
- Decoding takes time in proportion to the audio in a file, and a small file can
  hold hours of it. Stop reading when you have enough.

## 1.0.0 (2026-12-24)

The first release.

- Decodes MP3 (MPEG-1, 2 and 2.5 Layer III), AAC LC, HE-AAC and HE-AAC v2 in
  mono and stereo, FLAC, Opus and Vorbis.
- Opens MP3, ADTS, FLAC, Ogg FLAC, Ogg Opus and Ogg Vorbis files, recognised from
  their content, chained Ogg files included.
- Decodes packets from any container, with the pre-roll each codec needs before
  a seek point.
- Exact seeking; encoder delay and padding are trimmed where the file records
  them.
- Damage is skipped with the timeline kept, or reported at once with `Strict`.
- FLAC as integer samples, and Ogg pages and packets, in packages of their own.
- Limits on packet, header and decoder memory.
- Pure Go with no dependencies; Go 1.24 or later.
