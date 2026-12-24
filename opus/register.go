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
			return demux, fileDecoder{m.dec}, nil
		},
	})
}

// fileDecoder is the decoder of a file, which puts off the packets that are not
// heard until one is that depends on them.
type fileDecoder struct{ *Decoder }

func (d fileDecoder) Discard(packet []byte) error { return d.discard(packet) }

func (d fileDecoder) Decode(packet []byte, dst []float32) (int, error) {
	if err := d.replay(dst); err != nil {
		return 0, err
	}
	return d.Decoder.Decode(packet, dst)
}

// maxHeld is the most packets that are put off. The decoder's state after a
// packet depends on those before, ever less the older they are: these are at
// least 2.5 s, more than any pre-skip and than the pre-roll of a seek with the
// rest of the page it starts in, unless that holds more than these do.
const maxHeld = 1024

// heldPackets are the packets passed over, the oldest at next once all are in
// use.
type heldPackets struct {
	packets [][]byte
	next, n int
}

func (d *Decoder) discard(packet []byte) error {
	if len(packet) > d.limits.MaxPacketBytes {
		return core.Errorf(core.ErrLimit, core.Opus, -1, "packet of %d bytes", len(packet))
	}
	if d.duration(packet) < 0 {
		return core.Errorf(core.ErrFormat, core.Opus, -1, "malformed packet")
	}
	h := &d.held
	if h.next == len(h.packets) {
		h.packets = append(h.packets, nil)
	}
	h.packets[h.next] = append(h.packets[h.next][:0], packet...)
	h.next = (h.next + 1) % maxHeld
	h.n = min(h.n+1, maxHeld)
	return nil
}

// replay decodes the packets put off, into dst, which has room for any packet
// and whose contents are then dropped.
func (d *Decoder) replay(dst []float32) error {
	h := &d.held
	for ; h.n > 0; h.n-- {
		if _, err := d.Decode(h.packets[(h.next-h.n+maxHeld)%maxHeld], dst); err != nil {
			return err
		}
	}
	h.next = 0
	return nil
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
