package opus

import (
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
	"recursiveai.org/go/oneaudio/internal/oggfile"
	"recursiveai.org/go/oneaudio/ogg"
)

func init() {
	core.Register(core.Plugin{
		Codec: core.Opus,
		NewDecoder: func(config []byte, o core.Options) (core.Decoder, error) {
			d, err := newDecoder(config, o)
			if err != nil {
				return nil, err
			}
			return d, nil
		},
		Sniff: sniff,
		Open: func(r io.ReadSeeker, start int64, o core.Options) (core.Demuxer, core.Decoder, error) {
			m := &mapping{dec: &Decoder{limits: o.Limits}}
			demux, err := oggfile.Open(r, start, o, core.Opus, m)
			if err != nil {
				return nil, nil, err
			}
			return demux, m.dec, nil
		},
	})
}

// sniff looks for an OpusHead among the first pages of an Ogg stream.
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

// mapping is Opus in Ogg (RFC 7845).
type mapping struct{ dec *Decoder }

func (m *mapping) Headers(first []byte) int {
	if len(first) >= len(magic) && string(first[:len(magic)]) == magic {
		return 2
	}
	return 0
}

func (m *mapping) Link(headers [][]byte) (oggfile.Link, error) {
	h, err := ParseHead(headers[0])
	if err != nil {
		return oggfile.Link{}, err
	}
	if tags := headers[1]; len(tags) < 8 || string(tags[:8]) != "OpusTags" {
		return oggfile.Link{}, core.Errorf(core.ErrFormat, core.Opus, -1, "no OpusTags after OpusHead")
	}
	return oggfile.Link{Channels: h.Channels, PreSkip: int64(h.PreSkip), Setup: h}, nil
}

func (m *mapping) Activate(l oggfile.Link) error {
	h := l.Setup.(Head)
	if len(m.dec.streams) > 0 && m.dec.head == h {
		m.dec.Reset()
		return nil
	}
	return m.dec.configure(h)
}

func (m *mapping) Duration(packet []byte) int {
	if len(packet) > m.dec.limits.MaxPacketBytes {
		return -1
	}
	return m.dec.duration(packet)
}
