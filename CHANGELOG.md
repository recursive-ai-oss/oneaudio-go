# Changelog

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
