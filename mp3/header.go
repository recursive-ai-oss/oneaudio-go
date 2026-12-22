package mp3

import (
	"errors"

	"recursiveai.org/go/oneaudio/internal/core"
)

// Version is the MPEG audio version of a frame.
type Version uint8

// The versions.
const (
	MPEG1  Version = iota + 1 // ISO/IEC 11172-3: 32, 44.1 and 48 kHz
	MPEG2                     // ISO/IEC 13818-3: 16, 22.05 and 24 kHz
	MPEG25                    // the MPEG-2.5 extension: 8, 11.025 and 12 kHz
)

// Mode is the channel mode of a frame.
type Mode uint8

// The channel modes, with their values in the header.
const (
	Stereo Mode = iota
	JointStereo
	DualChannel
	Mono
)

// HeaderSize is the number of bytes of a frame header.
const HeaderSize = 4

// Header is the header of one frame.
type Header struct {
	Version    Version
	SampleRate int
	Bitrate    int // bits per second, or 0 for free format
	Mode       Mode
	// ModeExtension applies to JointStereo: bit 0 is intensity stereo and bit
	// 1 mid/side stereo.
	ModeExtension uint8
	CRC           bool // a 16-bit checksum follows the header
	Padding       bool // the frame is one byte longer
}

var (
	sampleRates = [9]int{44100, 48000, 32000, 22050, 24000, 16000, 11025, 12000, 8000}
	// Bit rates in kbit/s for MPEG-1, and for the two others.
	bitrates = [2][15]int{
		{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320},
		{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160},
	}
)

// parseHeader reads the four bytes of a Layer III header.
func parseHeader(b []byte) (h Header, ok bool) {
	// ISO/IEC 11172-3 2.4.1.3; MPEG-2.5 shortens the sync word to 11 bits.
	if len(b) < HeaderSize || b[0] != 0xff || b[1]&0xe0 != 0xe0 || b[1]>>1&3 != 1 {
		return h, false
	}
	switch b[1] >> 3 & 3 {
	case 3:
		h.Version = MPEG1
	case 2:
		h.Version = MPEG2
	case 0:
		h.Version = MPEG25
	default:
		return h, false
	}
	br, sr := int(b[2]>>4), int(b[2]>>2&3)
	if br == 15 || sr == 3 {
		return h, false
	}
	h.SampleRate = sampleRates[int(h.Version-1)*3+sr]
	h.Bitrate = bitrates[min(int(h.Version-1), 1)][br] * 1000
	h.CRC = b[1]&1 == 0
	h.Padding = b[2]&2 != 0
	h.Mode = Mode(b[3] >> 6)
	h.ModeExtension = b[3] >> 4 & 3
	return h, true
}

// ParseHeader reads the header at the start of b. Bytes that are no header give
// an error wrapping ErrFormat; a header of MPEG audio Layer I or II gives one
// wrapping errors.ErrUnsupported.
func ParseHeader(b []byte) (Header, error) {
	if h, ok := parseHeader(b); ok {
		return h, nil
	}
	if len(b) >= HeaderSize && b[0] == 0xff && b[1]&0xe0 == 0xe0 && b[1]>>3&3 != 1 &&
		(b[1]>>1&3 == 2 || b[1]>>1&3 == 3) && b[2]>>4 != 15 && b[2]>>2&3 != 3 {
		return Header{}, core.Errorf(errors.ErrUnsupported, core.MP3, -1, "MPEG audio Layer I or II")
	}
	return Header{}, core.Errorf(ErrFormat, core.MP3, -1, "not a frame header")
}

// Channels is 1 or 2.
func (h Header) Channels() int {
	if h.Mode == Mono {
		return 1
	}
	return 2
}

// Samples is the number of frames of audio in the frame: 1152 for MPEG-1 and
// 576 otherwise.
func (h Header) Samples() int {
	if h.Version == MPEG1 {
		return 1152
	}
	return 576
}

// Size is the length of the whole frame in bytes, header included, or 0 for free
// format, where only the distance to the next header tells.
func (h Header) Size() int {
	if h.Bitrate == 0 || h.SampleRate == 0 {
		return 0
	}
	n := h.Samples() / 8 * h.Bitrate / h.SampleRate
	if h.Padding {
		n++
	}
	return n
}

// sideInfoSize is the length of the side information, ISO/IEC 11172-3 2.4.1.7.
func (h Header) sideInfoSize() int {
	switch {
	case h.Version == MPEG1 && h.Mode != Mono:
		return 32
	case h.Version == MPEG1 || h.Mode != Mono:
		return 17
	}
	return 9
}

// dataOffset is where the main data of a frame starts.
func (h Header) dataOffset() int {
	n := HeaderSize + h.sideInfoSize()
	if h.CRC {
		n += 2
	}
	return n
}

// rateIndex is the row of the tables that go by sampling frequency.
func (h Header) rateIndex() int {
	for i, r := range sampleRates {
		if r == h.SampleRate {
			return i
		}
	}
	return 0
}
