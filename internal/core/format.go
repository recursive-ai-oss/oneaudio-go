package core

import "strconv"

// Codec is documented on the root package's alias.
type Codec uint8

// The codecs. Zero means unknown.
const (
	MP3 Codec = iota + 1
	AAC
	FLAC
	Opus
	Vorbis
)

// String returns the codec's lower-case name.
func (c Codec) String() string {
	switch c {
	case 0:
		return "unknown"
	case MP3:
		return "mp3"
	case AAC:
		return "aac"
	case FLAC:
		return "flac"
	case Opus:
		return "opus"
	case Vorbis:
		return "vorbis"
	}
	return "codec(" + strconv.Itoa(int(c)) + ")"
}

// ChannelLayout is documented on the root package's alias.
type ChannelLayout uint32

// Speaker positions, with the bit values of WAVEFORMATEXTENSIBLE.
const (
	FrontLeft ChannelLayout = 1 << iota
	FrontRight
	FrontCenter
	LowFrequency
	BackLeft
	BackRight
	FrontLeftOfCenter
	FrontRightOfCenter
	BackCenter
	SideLeft
	SideRight
)

// DefaultLayout returns the usual layout for 1 to 8 channels, the one Vorbis,
// Opus (RFC 7845 5.1.1.2) and FLAC (RFC 9639 9.1.3) assign once their channels
// are in WAVE order. It returns 0 for any other count.
func DefaultLayout(channels int) ChannelLayout {
	const front = FrontLeft | FrontRight
	const surround = front | FrontCenter | LowFrequency
	switch channels {
	case 1:
		return FrontCenter
	case 2:
		return front
	case 3:
		return front | FrontCenter
	case 4:
		return front | BackLeft | BackRight
	case 5:
		return front | FrontCenter | BackLeft | BackRight
	case 6:
		return surround | BackLeft | BackRight
	case 7:
		return surround | BackCenter | SideLeft | SideRight
	case 8:
		return surround | BackLeft | BackRight | SideLeft | SideRight
	}
	return 0
}

// Format is documented on the root package's alias.
type Format struct {
	SampleRate int
	Channels   int
	Codec      Codec
	BitDepth   int
	Layout     ChannelLayout
}

// Preroll is documented on the root package's alias.
type Preroll struct {
	Packets int
	Frames  int
}

// Decoder is the root package's Decoder, which documents the contract.
type Decoder interface {
	Format() Format
	MaxFrames() int
	Decode(packet []byte, dst []float32) (frames int, err error)
	Preroll() Preroll
	Reset()
}
