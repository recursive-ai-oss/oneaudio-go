package vorbis

import (
	"encoding/binary"
	"errors"
	"math"

	"recursiveai.org/go/oneaudio/internal/core"
)

const (
	// Lookup vectors and fast decoding tables are built up to this many values
	// and this many more for each byte of the setup header. What is beyond is
	// decoded without them, more slowly and with the same result.
	spareBase    = 4096
	sparePerByte = 32

	maxChannels = 8
	// maxBlockFrames is the most frames a packet can give: half the largest
	// block size (Vorbis I 4.2.2).
	maxBlockFrames = 4096
	identSize      = 30
)

// Info is what the identification header of a stream says (Vorbis I 4.2.2).
type Info struct {
	Channels   int
	SampleRate int
	// ShortBlock and LongBlock are the two block sizes of the stream, powers of
	// two from 64 to 8192. A packet gives at most LongBlock/2 frames.
	ShortBlock, LongBlock int
	// The bit rates in bits per second are hints; 0 or less means unset.
	MaxBitrate, NominalBitrate, MinBitrate int
}

// ParseInfo reads the identification header, the first packet of a stream. It
// also accepts the configuration NewDecoder takes, which starts with it.
//
// A header that is not one gives an error wrapping ErrFormat, and a version
// other than Vorbis I one wrapping errors.ErrUnsupported. Any channel count
// from 1 to 255 is reported, although only up to eight channels are decoded.
func ParseInfo(b []byte) (Info, error) {
	if len(b) > 0 && b[0] == 2 {
		headers, err := unlace(b)
		if err != nil {
			return Info{}, err
		}
		b = headers[0]
	}
	bad := func(kind error, format string, args ...any) (Info, error) {
		return Info{}, core.Errorf(kind, core.Vorbis, -1, format, args...)
	}
	if len(b) < identSize || string(b[:7]) != "\x01vorbis" {
		return bad(core.ErrFormat, "not an identification header")
	}
	le := binary.LittleEndian
	if v := le.Uint32(b[7:]); v != 0 {
		return bad(errors.ErrUnsupported, "version %d", v)
	}
	rate := le.Uint32(b[12:])
	i := Info{
		Channels:       int(b[11]),
		SampleRate:     int(rate),
		MaxBitrate:     int(int32(le.Uint32(b[16:]))),
		NominalBitrate: int(int32(le.Uint32(b[20:]))),
		MinBitrate:     int(int32(le.Uint32(b[24:]))),
		ShortBlock:     1 << (b[28] & 15),
		LongBlock:      1 << (b[28] >> 4),
	}
	switch {
	case i.Channels == 0 || rate == 0:
		return bad(core.ErrFormat, "%d channels at %d Hz", i.Channels, rate)
	case rate > math.MaxInt32:
		return bad(errors.ErrUnsupported, "sample rate of %d Hz", rate)
	case i.ShortBlock < 64 || i.LongBlock > 8192 || i.ShortBlock > i.LongBlock:
		return bad(core.ErrFormat, "block sizes %d and %d", i.ShortBlock, i.LongBlock)
	case b[29]&1 == 0:
		return bad(core.ErrFormat, "no framing bit in the identification header")
	}
	return i, nil
}

var errConfig = "configuration is not three Xiph-laced headers"

// unlace splits a configuration in the layout Matroska uses for CodecPrivate:
// the number of packets less one, the lengths of all but the last as runs of
// 255 ended by a smaller byte, then the packets.
func unlace(b []byte) (headers [3][]byte, err error) {
	bad := func() ([3][]byte, error) {
		return headers, core.Errorf(core.ErrFormat, core.Vorbis, -1, "%s", errConfig)
	}
	if len(b) < 1 || b[0] != 2 {
		return bad()
	}
	b = b[1:]
	var size [2]int
	for i := range size {
		for {
			if len(b) == 0 {
				return bad()
			}
			v := b[0]
			b = b[1:]
			size[i] += int(v)
			if v != 255 {
				break
			}
		}
	}
	// Each length is at most 255 times len(b), so the sum cannot overflow.
	if size[0] > len(b) || size[1] > len(b)-size[0] {
		return bad()
	}
	return [3][]byte{b[:size[0]], b[size[0] : size[0]+size[1]], b[size[0]+size[1]:]}, nil
}

type mode struct {
	long    int // 0 for a short block, 1 for a long one
	mapping int
}

type coupling struct{ magnitude, angle int }

type mapping struct {
	coupling []coupling
	mux      [maxChannels]uint8 // the submap of each channel
	floor    []uint8            // of each submap
	residue  []uint8
}

// setup is what the headers of a stream configure. It is not changed once read.
type setup struct {
	info     Info
	books    []codebook
	floors   []floor
	residues []residue
	mappings []mapping
	modes    []mode
}

// setupParser reads the setup header within the limits.
type setupParser struct {
	r     bitReader
	o     core.Options
	s     *setup
	bytes int // allocated for the decoder so far

	// spare is what may still be built ahead of need, in entries of the
	// tables that are a matter of speed alone.
	spare int

	size           int // of the header in bytes
	orderedEntries int // of the codebooks with ordered lengths
	used           []int32
	lengths        []uint8
	values         []uint16
}

func (p *setupParser) bad(format string, args ...any) error {
	return core.Errorf(core.ErrFormat, core.Vorbis, -1, format, args...)
}

func (p *setupParser) limit(format string, args ...any) error {
	return core.Errorf(core.ErrLimit, core.Vorbis, -1, format, args...)
}

// grow counts n more bytes against the decoder's memory limit.
func (p *setupParser) grow(n int) error {
	if n > p.o.Limits.MaxDecoderBytes-p.bytes {
		return p.limit("decoder needs more than %d bytes", p.o.Limits.MaxDecoderBytes)
	}
	p.bytes += n
	return nil
}

// parseSetup reads the identification and setup headers of a stream.
func parseSetup(ident, header []byte, o core.Options) (*setup, error) {
	return parseSetupSparing(ident, header, o, spareBase+sparePerByte*len(header))
}

// parseSetupSparing is parseSetup with a given spare, 0 for no table that is
// only there for speed.
func parseSetupSparing(ident, header []byte, o core.Options, spare int) (*setup, error) {
	info, err := ParseInfo(ident)
	if err != nil {
		return nil, err
	}
	if info.Channels > maxChannels {
		return nil, core.Errorf(errors.ErrUnsupported, core.Vorbis, -1, "%d channels", info.Channels)
	}
	if len(header) > o.Limits.MaxHeaderBytes {
		return nil, core.Errorf(core.ErrLimit, core.Vorbis, -1, "setup header of %d bytes", len(header))
	}
	p := &setupParser{o: o, s: &setup{info: info}, spare: spare, size: len(header)}
	if len(header) < 7 || string(header[:7]) != "\x05vorbis" {
		return nil, p.bad("not a setup header")
	}
	p.r.init(header[7:])
	// The decoder's own buffers, per channel: the spectrum, the transformed
	// block, the half kept for overlapping and the floor.
	if err := p.grow(info.Channels*info.LongBlock*4*3 + 64<<10); err != nil {
		return nil, err
	}
	if err := p.parse(); err != nil {
		return nil, err
	}
	return p.s, nil
}

func (p *setupParser) parse() error {
	r, s := &p.r, p.s

	s.books = make([]codebook, r.read(8)+1)
	for i := range s.books {
		if err := p.codebook(&s.books[i]); err != nil {
			return err
		}
	}
	// Time domain transforms: placeholders (4.2.4).
	for range r.read(6) + 1 {
		if r.read(16) != 0 {
			return p.bad("unknown time domain transform")
		}
	}
	s.floors = make([]floor, r.read(6)+1)
	for i := range s.floors {
		if err := p.floor(&s.floors[i]); err != nil {
			return err
		}
	}
	s.residues = make([]residue, r.read(6)+1)
	for i := range s.residues {
		if err := p.residue(&s.residues[i]); err != nil {
			return err
		}
	}
	s.mappings = make([]mapping, r.read(6)+1)
	for i := range s.mappings {
		if err := p.mapping(&s.mappings[i]); err != nil {
			return err
		}
	}
	s.modes = make([]mode, r.read(6)+1)
	for i := range s.modes {
		m := &s.modes[i]
		m.long = int(r.read(1))
		window, transform := r.read(16), r.read(16)
		m.mapping = int(r.read(8))
		if window != 0 || transform != 0 || m.mapping >= len(s.mappings) {
			return p.bad("bad mode")
		}
	}
	if !r.flag() {
		return p.bad("setup header is cut short or has no framing bit")
	}
	return nil
}

// mapping reads a mapping configuration (4.2.4).
func (p *setupParser) mapping(m *mapping) error {
	r, s := &p.r, p.s
	if r.read(16) != 0 {
		return p.bad("unknown mapping type")
	}
	channels := s.info.Channels
	submaps := 1
	if r.flag() {
		submaps = int(r.read(4)) + 1
	}
	if r.flag() {
		steps := int(r.read(8)) + 1
		if err := p.grow(steps * 16); err != nil {
			return err
		}
		m.coupling = make([]coupling, steps)
		for i := range m.coupling {
			c := coupling{int(r.read(ilog(channels - 1))), int(r.read(ilog(channels - 1)))}
			if c.magnitude == c.angle || c.magnitude >= channels || c.angle >= channels {
				return p.bad("bad channel coupling")
			}
			m.coupling[i] = c
		}
	}
	if r.read(2) != 0 {
		return p.bad("reserved mapping bits are set")
	}
	if submaps > 1 {
		for i := range channels {
			m.mux[i] = uint8(r.read(4))
			if int(m.mux[i]) >= submaps {
				return p.bad("channel in a submap that does not exist")
			}
		}
	}
	m.floor, m.residue = make([]uint8, submaps), make([]uint8, submaps)
	for i := range submaps {
		r.read(8) // unused time configuration
		m.floor[i], m.residue[i] = uint8(r.read(8)), uint8(r.read(8))
		if int(m.floor[i]) >= len(s.floors) || int(m.residue[i]) >= len(s.residues) {
			return p.bad("mapping names a floor or residue that does not exist")
		}
	}
	if r.eop {
		return p.bad("setup header is cut short")
	}
	return nil
}

// modeInfo is what finding the length of a packet needs.
type modeInfo struct {
	blocks [2]int
	long   []int // of each mode
}

func (s *setup) modeInfo() modeInfo {
	m := modeInfo{blocks: [2]int{s.info.ShortBlock, s.info.LongBlock}, long: make([]int, len(s.modes))}
	for i, md := range s.modes {
		m.long[i] = md.long
	}
	return m
}

// mode returns the mode of an audio packet, or -1 if it is none: a header
// packet, a mode that does not exist, or a packet that ends before its window
// flags do (4.3.1). Such a packet is discarded.
func (m *modeInfo) mode(packet []byte) int {
	if len(packet) == 0 || packet[0]&1 != 0 {
		return -1
	}
	n := ilog(len(m.long) - 1)
	// At most nine bits: the packet type, six of mode and two window flags.
	v := int(packet[0]) >> 1
	bits := 7
	if len(packet) > 1 {
		v |= int(packet[1]) << 7
		bits = 15
	}
	i := v & (1<<n - 1)
	if i >= len(m.long) || n+2*m.long[i] > bits {
		return -1
	}
	return i
}
