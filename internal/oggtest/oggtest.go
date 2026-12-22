// Package oggtest builds Ogg streams for tests.
package oggtest

import "encoding/binary"

// Page builds one page from a lacing table and its data (RFC 3533 6).
func Page(flags byte, granule int64, serial, sequence uint32, lacing, body []byte) []byte {
	b := append([]byte("OggS"), 0, flags)
	b = binary.LittleEndian.AppendUint64(b, uint64(granule))
	b = binary.LittleEndian.AppendUint32(b, serial)
	b = binary.LittleEndian.AppendUint32(b, sequence)
	b = append(b, 0, 0, 0, 0, byte(len(lacing)))
	b = append(append(b, lacing...), body...)
	var c uint32
	for _, v := range b {
		c ^= uint32(v) << 24
		for range 8 {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04c11db7
			} else {
				c <<= 1
			}
		}
	}
	binary.LittleEndian.PutUint32(b[22:], c)
	return b
}

// Flags of a page.
const (
	Continued = 1
	BOS       = 2
	EOS       = 4
)

// Writer builds one logical stream.
type Writer struct {
	Serial   uint32
	sequence uint32
}

// Packets returns a page holding the whole packets given.
func (w *Writer) Packets(flags byte, granule int64, packets ...[]byte) []byte {
	var lacing, body []byte
	for _, p := range packets {
		for n := len(p); ; n -= 255 {
			if n < 255 {
				lacing = append(lacing, byte(n))
				break
			}
			lacing = append(lacing, 255)
		}
		body = append(body, p...)
	}
	return w.Raw(flags, granule, lacing, body)
}

// Raw returns the next page of the stream with the given segments.
func (w *Writer) Raw(flags byte, granule int64, lacing, body []byte) []byte {
	p := Page(flags, granule, w.Serial, w.sequence, lacing, body)
	w.sequence++
	return p
}

// OpusHead returns an identification header (RFC 7845 5.1) for mono or stereo.
func OpusHead(channels, preSkip int, gain int16) []byte {
	b := append([]byte("OpusHead"), 1, byte(channels))
	b = binary.LittleEndian.AppendUint16(b, uint16(preSkip))
	b = binary.LittleEndian.AppendUint32(b, 48000)
	b = binary.LittleEndian.AppendUint16(b, uint16(gain))
	return append(b, 0)
}

// OpusTags is the shortest comment header.
var OpusTags = append([]byte("OpusTags"), 0, 0, 0, 0, 0, 0, 0, 0)

// DemoPackets splits the bitstream files of the RFC 6716 demonstration
// program: a length, the encoder's final range and the packet.
func DemoPackets(b []byte) (packets [][]byte, ranges []uint32) {
	for len(b) >= 8 {
		n := int(binary.BigEndian.Uint32(b))
		if n < 0 || n > len(b)-8 {
			break
		}
		ranges = append(ranges, binary.BigEndian.Uint32(b[4:]))
		packets = append(packets, b[8:8+n])
		b = b[8+n:]
	}
	return packets, ranges
}
