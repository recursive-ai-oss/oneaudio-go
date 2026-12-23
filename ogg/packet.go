package ogg

import (
	"recursiveai.org/go/oneaudio/internal/core"
)

// Assembler puts the packets of one logical stream back together from its
// pages. The zero value is ready to use. It is for one goroutine at a time.
type Assembler struct {
	// MaxPacketBytes bounds a packet that spans pages; 0 means 16 MiB.
	MaxPacketBytes int

	partial  []byte // the start of a packet that continues
	holding  bool
	dropping bool // the rest of the continuing packet is not wanted
	started  bool
	sequence uint32

	segs []byte
	body []byte
	done []byte // a spanning packet just completed
	free []byte
}

// Reset forgets the stream's state, as before the pages after a seek.
func (a *Assembler) Reset() {
	*a = Assembler{MaxPacketBytes: a.MaxPacketBytes, partial: a.partial[:0], free: a.free}
}

// Add starts on the next page of the stream. Its packets are then given by
// Next, which must be called until it returns false before the next Add.
//
// lost reports that pages are missing before this one: the sequence number
// jumped, or a continuing packet has no beginning or no end. What is left of
// such a packet is dropped. On the first page given to an Assembler, or the
// first after Reset, the end of a packet begun earlier is dropped and is not a
// loss. The error wraps ErrLimit for a packet spanning pages that is over
// MaxPacketBytes, which is dropped; Next is still to be called, and gives the
// other packets of the page.
func (a *Assembler) Add(p *Page) (lost bool, err error) {
	if a.started && p.Sequence != a.sequence+1 {
		lost = true
		a.holding = false
		a.partial = a.partial[:0]
	}
	if p.Continued {
		if !a.holding && !a.dropping {
			// After a Reset this is expected.
			lost = lost || a.started
			a.dropping = true
		}
	} else {
		if a.holding {
			lost = true
			a.holding = false
			a.partial = a.partial[:0]
		}
		a.dropping = false
	}
	a.started, a.sequence = true, p.Sequence
	a.segs, a.body = p.Segments, p.Body

	// A packet continued from earlier pages is judged by what this page adds
	// to it, whether or not it ends here.
	limit := a.MaxPacketBytes
	if limit <= 0 {
		limit = 16 << 20
	}
	if a.holding {
		n := len(a.partial)
		for _, s := range p.Segments {
			n += int(s)
			if s < 255 {
				break
			}
		}
		if n > limit {
			a.holding, a.dropping = false, true
			a.partial = a.partial[:0]
			err = core.Errorf(core.ErrLimit, 0, p.Offset, "packet of more than %d bytes", limit)
		}
	}
	return lost, err
}

// Next returns the next packet that ends on the page given to Add. It is valid
// until the page's buffer is reused or Add is called.
func (a *Assembler) Next() (packet []byte, ok bool) {
	for len(a.segs) > 0 {
		n, i := 0, 0
		ended := false
		for i < len(a.segs) && !ended {
			n += int(a.segs[i])
			ended = a.segs[i] < 255
			i++
		}
		part := a.body[:n]
		a.segs, a.body = a.segs[i:], a.body[n:]
		if a.dropping {
			a.dropping = !ended
			continue
		}
		if !ended {
			if !a.holding {
				a.partial = a.partial[:0]
			}
			a.partial = append(a.partial, part...)
			a.holding = true
			return nil, false
		}
		if a.holding {
			a.holding = false
			a.partial = append(a.partial, part...)
			// Hand out the buffer and keep the other for the next
			// packet that spans pages.
			a.done, a.partial, a.free = a.partial, a.free[:0], a.partial
			return a.done, true
		}
		return part, true
	}
	return nil, false
}
