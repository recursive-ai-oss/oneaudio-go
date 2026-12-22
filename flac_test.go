package oneaudio_test

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"

	"recursiveai.org/go/oneaudio"
)

// Open and NewDecoder reach the FLAC codec.
func TestOpenFLAC(t *testing.T) {
	// STREAMINFO for one block of 16 samples of 16-bit mono at 44100 Hz.
	data := []byte{'f', 'L', 'a', 'C', 0x80, 0, 0, 34, 0, 16, 0, 16, 0, 0, 0, 0, 0, 0}
	data = binary.BigEndian.AppendUint64(data, 44100<<44|15<<36|16)
	data = append(data, make([]byte, 16)...)
	// The frame: a header and its CRC-8, a constant subframe, the CRC-16.
	frame := []byte{0xff, 0xf8, 0x69, 0x08, 0x00, 0x0f}
	crc := func(b []byte, poly uint16, width int) (c uint16) {
		for _, x := range b {
			c ^= uint16(x) << (width - 8)
			for range 8 {
				top := c & (1 << (width - 1))
				c <<= 1
				if top != 0 {
					c ^= poly
				}
			}
			if width == 8 {
				c &= 0xff
			}
		}
		return c
	}
	frame = append(frame, byte(crc(frame, 0x07, 8)))
	frame = append(frame, 0x00, 0x03, 0xe8)
	sum := crc(frame, 0x8005, 16)
	frame = append(frame, byte(sum>>8), byte(sum))

	s, err := oneaudio.Open(bytes.NewReader(append(data, frame...)), oneaudio.Strict())
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]float32, 64)
	n, err := s.Read(buf)
	if n != 16 || err != nil || buf[15] != float32(1000)/32768 || s.Format().Codec != oneaudio.FLAC {
		t.Fatalf("Read = %d, %v, %v", n, err, buf[:16])
	}
	if _, err := s.Read(buf); err != io.EOF {
		t.Fatal(err)
	}
	d, err := oneaudio.NewDecoder(oneaudio.FLAC, data)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := d.Decode(frame, buf); n != 16 || err != nil {
		t.Fatalf("Decode = %d, %v", n, err)
	}
}
