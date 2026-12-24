# Changelog

## Unreleased

- Small crafted files could keep one `Stream.Read` or `SeekFrame` busy for
  minutes, most of them in an Ogg file: a few kilobytes of Vorbis whose packets
  are never heard decoded for seconds, at every seek again. Packets of which
  nothing is heard are no longer decoded, beyond what later audio and a seek's
  pre-roll depend on. FLAC seeks no longer decode the frames before their target.
- Vorbis blocks that code only silence cost much less, and Opus packets lost
  between good ones somewhat less.
- A chained Ogg Vorbis file with large setup headers could hold several times
  `Limits.MaxDecoderBytes`; only one link's tables are now kept.
- The samples of a file are unchanged, but for this one: in a chained Ogg file,
  a link whose end trimmed more than its last packet put silence in and cut the
  start of the next link. The next link now plays whole.
- HE-AAC and HE-AAC v2: a packet decoder that seeks before it has read the start
  of a stream now asks `Preroll` for enough packets to meet the stream's settings,
  which are repeated about once a second, so the high band and the stereo image
  are there from the seek target on. Once it has them, the pre-roll is as before.
- A stream that begins without those settings, such as one cut out of a longer
  one, no longer loses the high band after a seek. Each seek in it takes the
  longer pre-roll.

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
