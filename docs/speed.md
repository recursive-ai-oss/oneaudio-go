# Speed

oneaudio against the other pure-Go decoders, each decoding the same file on one
CPU core.

- **Without assembly,** which oneaudio doesn't use, it is ahead of the fastest
  Go decoder on every MP3, AAC, FLAC and Vorbis file here. For Opus,
  gopus is 4% faster on music at 510 kbit/s. The other Opus rows are too close to
  call, though gopus has the better figure in all the music ones.
- **Decoders with assembly are faster** for MP3 and AAC, up to 2.5 times for
  HE-AAC. For FLAC and Vorbis files the two are within 20% of each other, either
  way.
- **Any of them is fast enough to play music:** oneaudio's slowest result is 306
  times faster than playback.

## Decoding a file

Open the file from memory and decode all of it: a minute of stereo music, or of
mono speech for the two speech rows. The HE-AAC file is 43 seconds long and the
HE-AAC v2 file 14. The number in brackets after a time is how many times faster
than playback it is.

"Against it" is the other decoder's time divided by oneaudio's: above 1, oneaudio
is faster. The number in brackets is the spread of that ratio between rounds. A
ratio closer to 1 than its spread is a tie.

| Input | oneaudio | Fastest without assembly | Against it | Fastest with assembly allowed | Against it |
|---|---|---|---|---|---|
| MP3 128 kbit/s | 58.2 ms (1032x) | `tphakala/go-mp3` 70.1 ms (856x) | ahead, 1.20 (0.19) | `tphakala/go-mp3` 43.7 ms (1372x) | behind, 0.77 (0.10) |
| MP3 320 kbit/s | 60.7 ms (989x) | `tphakala/go-mp3` 78.4 ms (767x) | ahead, 1.30 (0.09) | `tphakala/go-mp3` 54.6 ms (1099x) | behind, 0.93 (0.04) |
| MP3 VBR | 59.2 ms (1015x) | `tphakala/go-mp3` 68.6 ms (874x) | ahead, 1.22 (0.06) | `tphakala/go-mp3` 45.3 ms (1326x) | behind, 0.77 (0.06) |
| AAC-LC 128 kbit/s | 42.2 ms (1421x) | `gen2brain/aac` 45 ms (1334x) | ahead, 1.06 (0.02) | `gen2brain/aac` 23.9 ms (2515x) | behind, 0.56 (0.04) |
| AAC-LC 256 kbit/s | 49.5 ms (1212x) | `gen2brain/aac` 52.1 ms (1152x) | ahead, 1.06 (0.02) | `gen2brain/aac` 30.4 ms (1976x) | behind, 0.62 (0.03) |
| HE-AAC | 63 ms (677x) | `gen2brain/aac` 83.1 ms (514x) | ahead, 1.34 (0.03) | `gen2brain/aac` 25.2 ms (1696x) | behind, 0.40 (0.03) |
| HE-AAC v2 | 10.9 ms (1244x) | `fzn0x/mixmusic` 65.9 ms (206x) | ahead, 6.11 (0.27) | `fzn0x/mixmusic` 65.9 ms (206x) | ahead, 6.11 (0.27) |
| FLAC 16 bits | 55 ms (1092x) | `tphakala/go-flac` 59.2 ms (1014x) | ahead, 1.08 (0.06) | `tphakala/go-flac` 52.6 ms (1140x) | behind, 0.94 (0.04) |
| FLAC 24 bits | 60.2 ms (997x) | `tphakala/go-flac` 79.9 ms (751x) | ahead, 1.32 (0.03) | `tphakala/go-flac` 71.2 ms (842x) | ahead, 1.19 (0.06) |
| Vorbis quality 5 | 55.5 ms (1082x) | `gen2brain/vorbis` 86 ms (698x) | ahead, 1.56 (0.04) | `gen2brain/vorbis` 60.1 ms (999x) | ahead, 1.08 (0.01) |
| Opus 128 kbit/s | 125 ms (479x) | `thesyncim/gopus` 115 ms (520x) | tie, 0.92 (0.10) | `thesyncim/gopus` 115 ms (520x) | tie, 0.92 (0.10) |
| Opus 256 kbit/s | 133 ms (451x) | `thesyncim/gopus` 128 ms (470x) | tie, 0.95 (0.05) | `thesyncim/gopus` 128 ms (470x) | tie, 0.95 (0.05) |
| Opus 510 kbit/s | 189 ms (321x) | `thesyncim/gopus` 177 ms (342x) | behind, 0.96 (0.03) | `thesyncim/gopus` 177 ms (342x) | behind, 0.96 (0.03) |
| Opus speech 24 kbit/s | 45.2 ms (1328x) | `thesyncim/gopus` 45.7 ms (1313x) | tie, 1.04 (0.07) | `thesyncim/gopus` 45.7 ms (1313x) | tie, 1.04 (0.07) |
| Opus speech 32 kbit/s | 65.4 ms (918x) | `thesyncim/gopus` 72.3 ms (829x) | tie, 1.06 (0.07) | `thesyncim/gopus` 72.3 ms (829x) | tie, 1.06 (0.07) |

## Decoding packets

The same audio, packet by packet, without a container. For HE-AAC v2 no other
Go decoder gave correct output.

| Input | oneaudio | Fastest without assembly | Against it | Fastest with assembly allowed | Against it |
|---|---|---|---|---|---|
| MP3 128 kbit/s | 54.4 ms (1103x) | `tphakala/go-mp3` 65.8 ms (914x) | ahead, 1.22 (0.04) | `tphakala/go-mp3` 45.1 ms (1331x) | behind, 0.81 (0.05) |
| MP3 320 kbit/s | 63.3 ms (948x) | `tphakala/go-mp3` 73.6 ms (815x) | ahead, 1.20 (0.07) | `tphakala/go-mp3` 55 ms (1093x) | behind, 0.86 (0.07) |
| MP3 VBR | 54.4 ms (1104x) | `tphakala/go-mp3` 69.8 ms (859x) | ahead, 1.24 (0.05) | `tphakala/go-mp3` 46.6 ms (1290x) | behind, 0.84 (0.03) |
| AAC-LC 128 kbit/s | 41.4 ms (1449x) | `gen2brain/aac` 42.3 ms (1420x) | tie, 1.03 (0.07) | `gen2brain/aac` 23.5 ms (2554x) | behind, 0.55 (0.04) |
| AAC-LC 256 kbit/s | 48.4 ms (1242x) | `gen2brain/aac` 51.9 ms (1157x) | ahead, 1.07 (0.06) | `gen2brain/aac` 28.8 ms (2085x) | behind, 0.59 (0.03) |
| HE-AAC | 61.4 ms (695x) | `gen2brain/aac` 80.6 ms (529x) | ahead, 1.32 (0.04) | `gen2brain/aac` 25.3 ms (1687x) | behind, 0.41 (0.00) |
| HE-AAC v2 | 10.6 ms (1279x) | none | - | none | - |
| FLAC 16 bits | 51.9 ms (1155x) | `mewkiz/flac` 196 ms (307x) | ahead, 3.79 (0.13) | `mewkiz/flac` 196 ms (307x) | ahead, 3.79 (0.13) |
| FLAC 24 bits | 59.3 ms (1012x) | `mewkiz/flac` 220 ms (273x) | ahead, 3.68 (0.07) | `mewkiz/flac` 220 ms (273x) | ahead, 3.68 (0.07) |
| Vorbis quality 5 | 55.5 ms (1082x) | `gen2brain/vorbis` 77.1 ms (778x) | ahead, 1.43 (0.05) | `gen2brain/vorbis` 52.3 ms (1147x) | behind, 0.95 (0.01) |
| Opus 128 kbit/s | 117 ms (511x) | `thesyncim/gopus` 119 ms (504x) | tie, 0.97 (0.04) | `thesyncim/gopus` 119 ms (504x) | tie, 0.97 (0.04) |
| Opus 256 kbit/s | 128 ms (469x) | `thesyncim/gopus` 126 ms (475x) | tie, 0.97 (0.07) | `thesyncim/gopus` 126 ms (475x) | tie, 0.97 (0.07) |
| Opus 510 kbit/s | 196 ms (306x) | `thesyncim/gopus` 187 ms (321x) | behind, 0.96 (0.03) | `thesyncim/gopus` 187 ms (321x) | behind, 0.96 (0.03) |
| Opus speech 24 kbit/s | 46.2 ms (1300x) | `thesyncim/gopus` 45.5 ms (1320x) | tie, 0.98 (0.12) | `thesyncim/gopus` 45.5 ms (1320x) | tie, 0.98 (0.12) |
| Opus speech 32 kbit/s | 67.8 ms (885x) | `thesyncim/gopus` 71 ms (845x) | tie, 1.06 (0.07) | `thesyncim/gopus` 71 ms (845x) | tie, 1.06 (0.07) |

## Opening and seeking

For information. "Open" isn't a like-for-like comparison: some decoders read only
the first header, others look further to find the length or how much silence to
trim. "Seek" is one jump and the 4096 frames after it.

**Open**

| Input | oneaudio | Fastest without assembly | Against it | Fastest with assembly allowed | Against it |
|---|---|---|---|---|---|
| MP3 128 kbit/s | 0.0683 ms | `tphakala/go-mp3` 0.00377 ms | behind, 0.05 (0.03) | `tphakala/go-mp3` 0.00344 ms | behind, 0.05 (0.02) |
| MP3 320 kbit/s | 0.0665 ms | `tphakala/go-mp3` 0.00329 ms | behind, 0.05 (0.01) | `tphakala/go-mp3` 0.00402 ms | behind, 0.06 (0.01) |
| MP3 VBR | 0.0771 ms | `tphakala/go-mp3` 0.00329 ms | behind, 0.05 (0.03) | `tphakala/go-mp3` 0.00383 ms | behind, 0.04 (0.02) |
| AAC-LC 128 kbit/s | 0.179 ms | `tphakala/go-aac` 0.00741 ms | behind, 0.04 (0.02) | `tphakala/go-aac` 0.00946 ms | behind, 0.05 (0.02) |
| AAC-LC 256 kbit/s | 0.213 ms | `tphakala/go-aac` 0.00786 ms | behind, 0.04 (0.01) | `tphakala/go-aac` 0.00826 ms | behind, 0.04 (0.01) |
| HE-AAC | 0.11 ms | `gen2brain/aac` 0.142 ms | ahead, 1.28 (0.18) | `gen2brain/aac` 0.0761 ms | behind, 0.68 (0.07) |
| HE-AAC v2 | 0.111 ms | `fzn0x/mixmusic` 0.249 ms | ahead, 2.19 (0.13) | `fzn0x/mixmusic` 0.249 ms | ahead, 2.19 (0.13) |
| FLAC 16 bits | 0.0141 ms | `mewkiz/flac` 0.0013 ms | behind, 0.09 (0.02) | `mewkiz/flac` 0.0013 ms | behind, 0.09 (0.02) |
| FLAC 24 bits | 0.0165 ms | `mewkiz/flac` 0.00144 ms | behind, 0.09 (0.01) | `mewkiz/flac` 0.00144 ms | behind, 0.09 (0.01) |
| Vorbis quality 5 | 0.285 ms | `gen2brain/vorbis` 0.385 ms | ahead, 1.37 (0.16) | `gen2brain/vorbis` 0.394 ms | ahead, 1.37 (0.08) |
| Opus 128 kbit/s | 0.153 ms | `pion/opus` 0.0283 ms | behind, 0.17 (0.03) | `pion/opus` 0.0225 ms | behind, 0.14 (0.03) |
| Opus 256 kbit/s | 0.134 ms | `pion/opus` 0.0195 ms | behind, 0.15 (0.01) | `pion/opus` 0.0206 ms | behind, 0.16 (0.01) |
| Opus 510 kbit/s | 0.205 ms | `pion/opus` 0.0318 ms | behind, 0.16 (0.04) | `pion/opus` 0.0323 ms | behind, 0.15 (0.01) |
| Opus speech 24 kbit/s | 0.169 ms | `pion/opus` 0.0272 ms | behind, 0.16 (0.02) | `pion/opus` 0.0316 ms | behind, 0.19 (0.07) |
| Opus speech 32 kbit/s | 0.119 ms | `pion/opus` 0.0183 ms | behind, 0.16 (0.01) | `pion/opus` 0.0178 ms | behind, 0.14 (0.02) |

**Seek**

| Input | oneaudio | Fastest without assembly | Against it | Fastest with assembly allowed | Against it |
|---|---|---|---|---|---|
| MP3 128 kbit/s | 0.298 ms | none | - | none | - |
| MP3 320 kbit/s | 0.272 ms | none | - | none | - |
| MP3 VBR | 0.271 ms | none | - | none | - |
| AAC-LC 128 kbit/s | 0.115 ms | `gen2brain/aac` 0.0979 ms | behind, 0.86 (0.08) | `gen2brain/aac` 0.0498 ms | behind, 0.44 (0.02) |
| AAC-LC 256 kbit/s | 0.109 ms | `gen2brain/aac` 0.089 ms | behind, 0.82 (0.07) | `gen2brain/aac` 0.0506 ms | behind, 0.46 (0.01) |
| HE-AAC | 0.376 ms | `gen2brain/aac` 7.51 ms | ahead, 20.08 (0.46) | `gen2brain/aac` 3.23 ms | ahead, 8.60 (0.64) |
| HE-AAC v2 | 1.23 ms | none | - | none | - |
| FLAC 16 bits | 1.41 ms | `tphakala/go-flac` 1.22 ms | behind, 0.87 (0.01) | `tphakala/go-flac` 1.09 ms | behind, 0.77 (0.04) |
| FLAC 24 bits | 1.51 ms | `tphakala/go-flac` 1.43 ms | behind, 0.94 (0.03) | `tphakala/go-flac` 1.29 ms | behind, 0.85 (0.01) |
| Vorbis quality 5 | 0.85 ms | `jfreymuth/oggvorbis` 1.67 ms | ahead, 1.97 (0.03) | `jfreymuth/oggvorbis` 1.67 ms | ahead, 1.97 (0.03) |
| Opus 128 kbit/s | 2.37 ms | `tphakala/go-opus` 8.32 ms | ahead, 3.56 (0.11) | `tphakala/go-opus` 5.84 ms | ahead, 2.46 (0.18) |
| Opus 256 kbit/s | 2.6 ms | `tphakala/go-opus` 8.59 ms | ahead, 3.15 (0.10) | `tphakala/go-opus` 6.52 ms | ahead, 2.48 (0.06) |
| Opus 510 kbit/s | 1.56 ms | `tphakala/go-opus` 10.6 ms | ahead, 6.85 (0.19) | `tphakala/go-opus` 8.5 ms | ahead, 5.36 (0.17) |
| Opus speech 24 kbit/s | 0.878 ms | `tphakala/go-opus` 2.72 ms | ahead, 3.02 (0.20) | `tphakala/go-opus` 2.76 ms | ahead, 3.17 (0.09) |
| Opus speech 32 kbit/s | 1.36 ms | `tphakala/go-opus` 4.77 ms | ahead, 3.54 (0.14) | `tphakala/go-opus` 4.01 ms | ahead, 2.96 (0.17) |

For the MP3 files and HE-AAC v2 there is nothing to compare with: the other
decoders either don't offer a seek or didn't give the right audio after it.

## How it was measured

- **24 December 2026, on a shared machine:** AMD Ryzen 9 7950X3D, 16 cores,
  Linux, Go 1.27.4. Other jobs were running throughout, with a load average
  between 14 and 49, and part of the benchmark ran as two jobs side by side. On an
  idle machine the times would be lower. The ratios are the part to rely on.
- **Six rounds.** In each round every decoder ran for at least one second on
  every input, first in its default build and then, for those that have
  assembly, built without it. Times are medians, ratios are medians of the six
  rounds, and the spread is their interquartile range.
- **Correctness first.** A decoder is timed on a file only if its output matches the
  reference. Several decoders failed on some files and aren't listed there.
- **Repeat it:** `bench/run.sh -c 6 -t 1s`. The inputs, the checks and the list of
  decoders are described in [bench/README.md](../bench/README.md), and their
  versions are in [bench/go.mod](../bench/go.mod).
