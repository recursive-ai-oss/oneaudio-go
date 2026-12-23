package aac

import (
	"errors"

	"recursiveai.org/go/oneaudio/internal/core"
)

// Header is the header of one ADTS frame (ISO/IEC 14496-3, 1.A.2).
type Header struct {
	MPEG2      bool // the ID bit: an ISO/IEC 13818-7 stream
	ObjectType int  // the profile plus one: 2 for AAC LC
	// SampleRate is the rate of the AAC core; SBR, which the header does not
	// tell of, doubles it.
	SampleRate    int
	ChannelConfig int // 0 means a program_config_element in the first block gives the channels
	HeaderLength  int // 7, or 9 with a checksum (more with several blocks)
	Size          int // the whole frame in bytes, header included
	Blocks        int // raw_data_blocks in the frame, 1 to 4
}

// HeaderSize is the number of bytes ParseHeader needs.
const HeaderSize = 7

// ParseHeader parses the ADTS frame header at the start of b. Checksums are not
// verified.
func ParseHeader(b []byte) (Header, error) {
	h, ok := parseHeader(b)
	if !ok {
		return Header{}, core.Errorf(ErrFormat, core.AAC, -1, "not an ADTS frame header")
	}
	return h, nil
}

func parseHeader(b []byte) (h Header, ok bool) {
	// Syncword and a layer of zero.
	if len(b) < HeaderSize || b[0] != 0xff || b[1]&0xf6 != 0xf0 {
		return h, false
	}
	index := int(b[2] >> 2 & 15)
	if index >= len(sampleRates) {
		return h, false
	}
	h = Header{
		MPEG2:         b[1]&8 != 0,
		ObjectType:    int(b[2]>>6) + 1,
		SampleRate:    sampleRates[index],
		ChannelConfig: int(b[2]&1)<<2 | int(b[3]>>6),
		Size:          int(b[3]&3)<<11 | int(b[4])<<3 | int(b[5]>>5),
		Blocks:        int(b[6]&3) + 1,
		HeaderLength:  HeaderSize,
	}
	if b[1]&1 == 0 { // protection_absent is off
		// adts_error_check, or adts_header_error_check with block positions.
		h.HeaderLength += 2 * h.Blocks
	}
	return h, h.Size > h.HeaderLength
}

// same reports whether two headers can belong to one stream.
func (h Header) same(o Header) bool {
	return h.ObjectType == o.ObjectType && h.SampleRate == o.SampleRate && h.ChannelConfig == o.ChannelConfig
}

// config describes the stream of h. block is the first raw_data_block, which
// has to carry the channels if the header does not.
func (h Header) config(block []byte) (Config, error) {
	c := Config{ObjectType: h.ObjectType, SampleRate: h.SampleRate, Channels: h.ChannelConfig}
	if c.ObjectType != objectLC {
		return c, core.Errorf(errors.ErrUnsupported, core.AAC, -1, "audio object type %d", c.ObjectType)
	}
	if c.Channels == 0 {
		r := bitReader{data: block}
		if r.read(3) != elementPCE {
			return c, core.Errorf(errors.ErrUnsupported, core.AAC, -1, "no channel configuration")
		}
		n, pair, ok := readProgramConfig(&r)
		if !ok {
			return c, core.Errorf(ErrFormat, core.AAC, -1, "bad program_config_element")
		}
		c.Channels, c.pair = n, pair
	}
	return c, c.check()
}
