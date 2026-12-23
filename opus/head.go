package opus

import (
	"encoding/binary"
	"errors"
	"math"

	"recursiveai.org/go/oneaudio/internal/core"
)

// Head is the Opus identification header, "OpusHead" (RFC 7845 5.1), which is
// also the configuration that containers carry.
type Head struct {
	Version  uint8
	Channels int // output channels, 1 to 8
	// PreSkip is the number of 48 kHz samples to discard from the start of
	// the decoded stream.
	PreSkip int
	// InputSampleRate is the rate of the material before encoding, for
	// information only; 0 when unknown. Opus always decodes at 48 kHz.
	InputSampleRate int
	// OutputGain is applied by the Decoder, in units of 1/256 dB.
	OutputGain int16
	// MappingFamily is 0 for mono or stereo, 1 for the layouts of up to eight
	// channels in Vorbis order (RFC 7845 5.1.1).
	MappingFamily uint8
	// Streams is the number of Opus streams in each packet, of which the
	// first Coupled decode to two channels.
	Streams, Coupled int
	// Mapping says, for each output channel in the header's order, which
	// decoded channel it takes, or 255 for silence.
	Mapping [8]uint8
}

const magic = "OpusHead"

// ParseHead reads an identification header. A version or mapping family this
// package does not decode gives an error wrapping errors.ErrUnsupported.
func ParseHead(b []byte) (Head, error) {
	var h Head
	bad := func(kind error, format string, args ...any) (Head, error) {
		return Head{}, core.Errorf(kind, core.Opus, -1, format, args...)
	}
	if len(b) < 19 || string(b[:8]) != magic {
		return bad(core.ErrFormat, "not an OpusHead")
	}
	h.Version = b[8]
	if h.Version >= 16 {
		return bad(errors.ErrUnsupported, "header version %d", h.Version)
	}
	h.Channels = int(b[9])
	h.PreSkip = int(binary.LittleEndian.Uint16(b[10:]))
	h.InputSampleRate = int(min(binary.LittleEndian.Uint32(b[12:]), math.MaxInt32))
	h.OutputGain = int16(binary.LittleEndian.Uint16(b[16:]))
	h.MappingFamily = b[18]
	if h.Channels == 0 {
		return bad(core.ErrFormat, "no channels")
	}
	if h.MappingFamily > 1 {
		return bad(errors.ErrUnsupported, "channel mapping family %d", h.MappingFamily)
	}
	if h.MappingFamily == 0 {
		if h.Channels > 2 {
			return bad(core.ErrFormat, "%d channels in mapping family 0", h.Channels)
		}
		h.Streams, h.Coupled = 1, h.Channels-1
		h.Mapping = [8]uint8{0, 1}
		return h, nil
	}
	if h.Channels > 8 {
		return bad(core.ErrFormat, "%d channels in mapping family 1", h.Channels)
	}
	if len(b) < 21+h.Channels {
		return bad(core.ErrFormat, "channel mapping table is cut short")
	}
	h.Streams, h.Coupled = int(b[19]), int(b[20])
	if h.Streams == 0 || h.Coupled > h.Streams || h.Streams+h.Coupled > 255 {
		return bad(core.ErrFormat, "%d streams with %d coupled", h.Streams, h.Coupled)
	}
	for i := range h.Channels {
		m := b[21+i]
		if int(m) >= h.Streams+h.Coupled && m != 255 {
			return bad(core.ErrFormat, "channel %d maps to missing channel %d", i, m)
		}
		h.Mapping[i] = m
	}
	return h, nil
}

// waveOrder says, for each channel count, which channel of the Vorbis order
// (RFC 7845 5.1.1.2) each channel of the WAVE order takes.
var waveOrder = [9][8]uint8{
	1: {0},
	2: {0, 1},
	3: {0, 2, 1},
	4: {0, 1, 2, 3},
	5: {0, 2, 1, 3, 4},
	6: {0, 2, 1, 5, 3, 4},
	7: {0, 2, 1, 6, 5, 3, 4},
	8: {0, 2, 1, 7, 5, 6, 3, 4},
}
