package opus

import (
	"bytes"
	"testing"
)

// paddedPacket is a CELT packet of one empty frame of 2.5 ms with about n bytes
// of padding (RFC 6716 3.2.5).
func paddedPacket(n int) []byte {
	p := []byte{28<<3 | 3, 0x40 | 1}
	for left := n; ; left -= 254 {
		if left < 255 {
			p = append(p, byte(left))
			break
		}
		p = append(p, 255)
	}
	return append(p, make([]byte, n)...)
}

// Packets put off are bounded in number and in bytes, and never to less than
// the pre-roll.
func TestHeldPacketsBounded(t *testing.T) {
	head := append([]byte("OpusHead"), 1, 1, 0, 0, 0x80, 0xbb, 0, 0, 0, 0, 0)
	for _, c := range []struct{ size, count, packets int }{
		{10, 5000, maxHeld},
		{100 << 10, 5000, 40}, // 4 MiB of them
		{1 << 20, 200, 32},    // the pre-roll, though it is more than that
	} {
		d, err := NewDecoder(head)
		if err != nil {
			t.Fatal(err)
		}
		packet := paddedPacket(c.size)
		for i := range c.count {
			if err := d.discard(packet); err != nil {
				t.Fatal(err)
			}
			h := &d.held
			if kept := len(h.packets) - h.first; kept != min(i+1, c.packets) || h.samples != 120*kept {
				t.Fatalf("%d bytes, packet %d: %d kept, %d samples", c.size, i, kept, h.samples)
			}
		}
		if most := 4 * max(maxHeldBytes, c.packets*len(packet)); cap(d.held.data) > most {
			t.Errorf("%d bytes: a buffer of %d", c.size, cap(d.held.data))
		}
		for _, p := range d.held.packets[d.held.first:] {
			if !bytes.Equal(d.held.data[p.at:p.at+p.size], packet) {
				t.Fatal("a held packet changed")
			}
		}
		if err := d.replay(make([]float32, d.MaxFrames())); err != nil || len(d.held.packets) != 0 {
			t.Fatal(err)
		}
	}
}

// Passing packets over allocates nothing once warm.
func TestDiscardNoAllocations(t *testing.T) {
	head := append([]byte("OpusHead"), 1, 1, 0, 0, 0x80, 0xbb, 0, 0, 0, 0, 0)
	d, err := NewDecoder(head)
	if err != nil {
		t.Fatal(err)
	}
	packet := paddedPacket(10 << 10)
	for range 3000 {
		d.discard(packet)
	}
	if n := testing.AllocsPerRun(2000, func() { d.discard(packet) }); n != 0 {
		t.Errorf("%v allocations", n)
	}
}
