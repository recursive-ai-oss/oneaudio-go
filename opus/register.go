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

// The most packets that are put off, and the most bytes they may take. The
// decoder's state after a packet depends on those before, ever less the older
// they are: maxHeld packets are at least 2.5 s, more than any pre-skip and
// than the pre-roll of a seek with the rest of the page it starts in, unless
// that holds more than these do. A packet may be padded to any size, so the
// oldest also go beyond maxHeldBytes, though never into the pre-roll.
const (
	maxHeld      = 1024
	maxHeldBytes = 4 << 20
)

// heldPackets are the packets passed over, one after another in data, oldest
// first. Those before index first of packets are dropped.
type heldPackets struct {
	data    []byte
	packets []heldPacket
	first   int
	samples int // of the packets not dropped
}

type heldPacket struct{ at, size, samples int }

func (h *heldPackets) clear() {
	h.data, h.packets, h.first, h.samples = h.data[:0], h.packets[:0], 0, 0
}

// add puts packet, of the given length in samples, after the others and drops
// from the front what is over the bounds while preroll samples remain.
func (h *heldPackets) add(packet []byte, samples, preroll int) {
	h.packets = append(h.packets, heldPacket{len(h.data), len(packet), samples})
	h.data = append(h.data, packet...)
	h.samples += samples
	for h.first < len(h.packets) {
		oldest := h.packets[h.first]
		over := len(h.packets)-h.first > maxHeld || len(h.data)-oldest.at > maxHeldBytes
		if !over || h.samples-oldest.samples < preroll {
			break
		}
		h.samples -= oldest.samples
		h.first++
	}
	// Move what is kept to the front once more is dropped than kept, so that
	// the buffers stay within a few times what they hold.
	if h.first == len(h.packets) {
		h.clear()
	} else if dead := h.packets[h.first].at; dead > len(h.data)-dead || h.first > maxHeld {
		h.data = h.data[:copy(h.data, h.data[dead:])]
		h.packets = h.packets[:copy(h.packets, h.packets[h.first:])]
		h.first = 0
		for i := range h.packets {
			h.packets[i].at -= dead
		}
	}
}

func (d *Decoder) discard(packet []byte) error {
	if len(packet) > d.limits.MaxPacketBytes {
		return core.Errorf(core.ErrLimit, core.Opus, -1, "packet of %d bytes", len(packet))
	}
	samples := d.duration(packet)
	if samples < 0 {
		return core.Errorf(core.ErrFormat, core.Opus, -1, "malformed packet")
	}
	d.held.add(packet, samples, d.Preroll().Frames)
	return nil
}

// replay decodes the packets put off, into dst, which has room for any packet
// and whose contents are then dropped.
func (d *Decoder) replay(dst []float32) error {
	h := &d.held
	for _, p := range h.packets[h.first:] {
		if _, err := d.Decode(h.data[p.at:p.at+p.size], dst); err != nil {
			return err
		}
	}
	h.clear()
	// An unusually long run is not held on to.
	if cap(h.data) > 4*maxHeldBytes {
		h.data = nil
	}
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
