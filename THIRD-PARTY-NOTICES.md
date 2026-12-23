# Third party notices

## RFC 6716 reference code

The constant tables in opus/silktables.go and opus/celttables.go, and smaller
constants in opus/bands.go, opus/celt.go, opus/silk.go and opus/silkdec.go, are
taken from the reference code attached to RFC 6716, which the RFC makes part of
the Opus specification. Its licence:

```
Copyright 1994-2011 IETF Trust, Xiph.Org, Skype Limited, Octasic,
                    Jean-Marc Valin, Timothy B. Terriberry,
                    CSIRO, Gregory Maxwell, Mark Borgerding,
                    Erik de Castro Lopo. All rights reserved.

This file is extracted from RFC6716. Please see that RFC for additional
information.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions
are met:

- Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.

- Redistributions in binary form must reproduce the above copyright
notice, this list of conditions and the following disclaimer in the
documentation and/or other materials provided with the distribution.

- Neither the name of Internet Society, IETF or IETF Trust, nor the
names of specific contributors, may be used to endorse or promote
products derived from this software without specific prior written
permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
``AS IS'' AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT OWNER
OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL,
EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO,
PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR
PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF
LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING
NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF THIS
SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
```

## Numeric tables from other specifications

The decoders are original code. These numeric tables, which the formats define,
come from published specifications:

- `aac`: the codebooks, scale factor band offsets, windows and the tables of
  spectral band replication and parametric stereo appear in 3GPP TS 26.410, the
  floating-point reference of the Enhanced aacPlus codec, which refers to
  ISO/IEC 14496-3.
- `mp3`: the tables of ISO/IEC 11172-3 and 13818-3 as listed in M. Sieler and
  R. Sperschneider, "MPEG-Layer3 Bitstream Syntax and Decoding" (1997).
- `vorbis`: the floor table of the Vorbis I specification by the Xiph.Org
  Foundation.

## Test files

The audio files under the `testdata` directories were encoded from generated
tones, clicks and noise. None is taken from a recording or a collection.
