package vorbis

import (
	"bytes"
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
	"recursiveai.org/go/oneaudio/internal/oggfile"
	"recursiveai.org/go/oneaudio/ogg"
)

const magic = "\x01vorbis"

func init() {
	core.Register(core.Plugin{
		Codec: core.Vorbis,
		NewDecoder: func(config []byte, o core.Options) (core.Decoder, error) {
			d, err := newDecoder(config, o)
			if err != nil {
				return nil, err
			}
			return d, nil
		},
		Sniff: sniff,
		Open: func(r io.ReadSeeker, start int64, o core.Options) (core.Demuxer, core.Decoder, error) {
			// Links of a chain may have other block sizes, and MaxFrames
			// must not change, so a file's decoder allows for the largest.
			m := &oggMapping{opts: o, dec: &Decoder{limits: o.Limits, maxFrames: maxBlockFrames}}
			demux, err := oggfile.Open(r, start, o, core.Vorbis, m)
			if err != nil {
				return nil, nil, err
			}
			return demux, fileDecoder{m.dec}, nil
		},
	})
}

// fileDecoder is the decoder of a file, which passes over packets that are not
// heard.
type fileDecoder struct{ *Decoder }

func (d fileDecoder) Discard(packet []byte) error { return d.discard(packet) }

// sniff looks for an identification header among the first pages of an Ogg
// stream.
func sniff(head []byte) core.Match {
	for {
		p, n, err := ogg.ParsePage(head)
		if err != nil || !p.BOS {
			return core.NoMatch
		}
		if len(p.Body) >= len(magic) && string(p.Body[:len(magic)]) == magic {
			return core.Certain
		}
		head = head[n:]
	}
}

// oggMapping is Vorbis in Ogg (Vorbis I A).
type oggMapping struct {
	opts core.Options
	dec  *Decoder

	// The headers last parsed and what they gave, so that they are not parsed
	// twice over.
	ident, header []byte
	parsed        *setup

	// For Duration.
	modes    modeInfo
	previous int
}

// oggLink keeps the headers of a link rather than the decoder built from them,
// so that what a chain costs to remember follows the size of the file.
type oggLink struct {
	ident, header []byte
	modes         modeInfo
}

func (m *oggMapping) Headers(first []byte) int {
	if len(first) >= len(magic) && string(first[:len(magic)]) == magic {
		return 3
	}
	return 0
}

func (m *oggMapping) setup(ident, header []byte) (*setup, error) {
	if m.parsed != nil && bytes.Equal(ident, m.ident) && bytes.Equal(header, m.header) {
		return m.parsed, nil
	}
	// A setup may take up to MaxDecoderBytes, so the ones there are go before
	// the next is built: the limit then holds for a chain as for one stream.
	// Activate builds the decoder's again where it is needed.
	m.parsed, m.dec.s = nil, nil
	s, err := parseSetup(ident, header, m.opts)
	if err != nil {
		return nil, err
	}
	m.ident, m.header, m.parsed = ident, header, s
	return s, nil
}

func (m *oggMapping) Link(headers [][]byte) (oggfile.Link, error) {
	if err := checkComment(headers[1]); err != nil {
		return oggfile.Link{}, err
	}
	s, err := m.setup(headers[0], headers[2])
	if err != nil {
		return oggfile.Link{}, err
	}
	return oggfile.Link{Channels: s.info.Channels, Rate: s.info.SampleRate,
		// The headers kept are those last parsed, so that links that repeat
		// them hold one copy.
		Setup: &oggLink{ident: m.ident, header: m.header, modes: s.modeInfo()}}, nil
}

func (m *oggMapping) Activate(l oggfile.Link) error {
	k := l.Setup.(*oggLink)
	s, err := m.setup(k.ident, k.header)
	if err != nil {
		return err
	}
	if m.dec.s != s {
		m.dec.configure(s)
	}
	m.dec.Reset()
	return nil
}

// Restart says that the packets that follow are of link l and do not continue
// those before, as after a lost page: the first of them only primes the overlap.
func (m *oggMapping) Restart(l oggfile.Link) {
	m.modes, m.previous = l.Setup.(*oggLink).modes, 0
	m.dec.Reset()
}

func (m *oggMapping) Duration(packet []byte) int {
	if len(packet) > m.opts.Limits.MaxPacketBytes {
		return -1
	}
	number := m.modes.mode(packet)
	if number < 0 {
		return -1
	}
	n := m.modes.blocks[m.modes.long[number]]
	frames := 0
	if m.previous > 0 {
		frames = (m.previous + n) / 4
	}
	m.previous = n
	return frames
}
