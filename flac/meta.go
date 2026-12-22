package flac

import (
	"encoding/binary"
	"errors"
	"math/bits"
	"strconv"
	"strings"

	"recursiveai.org/go/oneaudio/internal/core"
)

// StreamInfo is the STREAMINFO metadata block (RFC 9639 8.2). A zero
// MinFrameSize, MaxFrameSize or TotalSamples means unknown, as does an all zero
// MD5.
type StreamInfo struct {
	MinBlockSize, MaxBlockSize int // samples per channel
	MinFrameSize, MaxFrameSize int // bytes
	SampleRate                 int
	Channels                   int // 1 to 8
	BitsPerSample              int // 4 to 32
	TotalSamples               int64
	MD5                        [16]byte // of the unencoded audio
}

const (
	streamInfoSize = 34

	blockStreamInfo    = 0
	blockSeekTable     = 3
	blockVorbisComment = 4
)

// parseStreamInfo parses the block's 34 bytes. In strict mode it also holds the
// block sizes to the limits of RFC 9639 8.2, which some files break harmlessly.
func parseStreamInfo(b []byte, strict bool, offset int64) (StreamInfo, error) {
	v := binary.BigEndian.Uint64(b[10:])
	s := StreamInfo{
		MinBlockSize:  int(binary.BigEndian.Uint16(b)),
		MaxBlockSize:  int(binary.BigEndian.Uint16(b[2:])),
		MinFrameSize:  int(b[4])<<16 | int(b[5])<<8 | int(b[6]),
		MaxFrameSize:  int(b[7])<<16 | int(b[8])<<8 | int(b[9]),
		SampleRate:    int(v >> 44),
		Channels:      int(v>>41&7) + 1,
		BitsPerSample: int(v>>36&31) + 1,
		TotalSamples:  int64(v & (1<<36 - 1)),
	}
	copy(s.MD5[:], b[18:])
	switch {
	case s.SampleRate == 0:
		// Allowed for data that is not audio.
		return s, core.Errorf(errors.ErrUnsupported, core.FLAC, offset, "no sample rate")
	case s.BitsPerSample < 4:
		return s, core.Errorf(core.ErrFormat, core.FLAC, offset, "%d bits per sample", s.BitsPerSample)
	case s.MaxBlockSize == 0,
		strict && (s.MinBlockSize < 16 || s.MaxBlockSize < s.MinBlockSize):
		return s, core.Errorf(core.ErrFormat, core.FLAC, offset,
			"block sizes %d to %d", s.MinBlockSize, s.MaxBlockSize)
	}
	return s, nil
}

// channelMask reads a Vorbis comment block (RFC 9639 8.6) for the
// WAVEFORMATEXTENSIBLE_CHANNEL_MASK tag (8.6.2). valid is false where the
// block's lengths do not add up.
func channelMask(b []byte) (mask uint32, found, valid bool) {
	field := func() ([]byte, bool) {
		if len(b) < 4 {
			return nil, false
		}
		n := binary.LittleEndian.Uint32(b)
		if uint64(n) > uint64(len(b)-4) {
			return nil, false
		}
		f := b[4 : 4+n]
		b = b[4+n:]
		return f, true
	}
	if _, ok := field(); !ok { // vendor string
		return 0, false, false
	}
	if len(b) < 4 {
		return 0, false, false
	}
	count := binary.LittleEndian.Uint32(b)
	b = b[4:]
	for range count {
		f, ok := field()
		if !ok {
			return mask, found, false
		}
		name, value, _ := strings.Cut(string(f[:min(len(f), 64)]), "=")
		if !found && strings.EqualFold(name, "WAVEFORMATEXTENSIBLE_CHANNEL_MASK") {
			if hex, ok := strings.CutPrefix(strings.ToLower(value), "0x"); ok {
				if v, err := strconv.ParseUint(hex, 16, 32); err == nil {
					mask, found = uint32(v), true
				}
			}
		}
	}
	return mask, found, true
}

// layout is the speaker positions of the stream: the usual ones for the channel
// count (RFC 9639 9.1.3) unless a tag names others (8.6.2). A tag may name
// fewer speakers than there are channels, or none; one naming more, or unknown
// ones, is ignored.
func layout(channels int, mask uint32, found bool) core.ChannelLayout {
	if found && mask < 1<<18 && bits.OnesCount32(mask) <= channels {
		return core.ChannelLayout(mask)
	}
	return core.DefaultLayout(channels)
}

func (s *StreamInfo) format(l core.ChannelLayout) core.Format {
	return core.Format{SampleRate: s.SampleRate, Channels: s.Channels, Codec: core.FLAC,
		BitDepth: s.BitsPerSample, Layout: l}
}
