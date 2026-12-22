package flac

import (
	"bytes"
	"encoding/binary"
	"math/bits"
)

// A small writer of streams with known samples, for tests.

type bitWriter struct {
	b    []byte
	used int // bits of the last byte
}

func (w *bitWriter) put(v uint64, n int) {
	for i := n - 1; i >= 0; i-- {
		if w.used == 0 {
			w.b = append(w.b, 0)
		}
		w.b[len(w.b)-1] |= byte(v>>i&1) << (7 - w.used)
		w.used = (w.used + 1) % 8
	}
}

// frameHeader starts a fixed block size frame of 16-bit audio whose rate is in
// STREAMINFO.
func frameHeader(number, blockSize, channels int) *bitWriter {
	w := &bitWriter{}
	w.put(0xfff8, 16)
	w.put(7, 4) // a 16-bit block size follows
	w.put(0, 4)
	w.put(uint64(channels-1), 4)
	w.put(4, 3)
	w.put(0, 1)
	if number < 0x80 {
		w.put(uint64(number), 8)
	} else {
		n := (bits.Len(uint(number)) + 3) / 5 // continuation bytes
		w.put(uint64(0xff<<(7-n))&0xff|uint64(number)>>(6*n), 8)
		for i := n - 1; i >= 0; i-- {
			w.put(0x80|uint64(number)>>(6*i)&63, 8)
		}
	}
	w.put(uint64(blockSize-1), 16)
	w.put(uint64(crc8(w.b)), 8)
	return w
}

func (w *bitWriter) footer() []byte {
	w.used = 0
	return binary.BigEndian.AppendUint16(w.b, crc16(w.b))
}

// sample is the signal of the test streams.
func sample(frame, channel int) int32 {
	return int32(int16(frame*(31+channel*6) + frame*frame/7))
}

// verbatim is frame number of a stream of blocks of the given size.
func verbatim(number, blockSize, size, channels int) []byte {
	w := frameHeader(number, size, channels)
	for c := range channels {
		w.put(1<<1, 8)
		for i := range size {
			w.put(uint64(uint16(sample(number*blockSize+i, c))), 16)
		}
	}
	return w.footer()
}

func metadataBlock(kind int, last bool, body []byte) []byte {
	if last {
		kind |= 0x80
	}
	return append([]byte{byte(kind), byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}, body...)
}

func streamInfo(blockSize, channels int, total int) []byte {
	b := binary.BigEndian.AppendUint16(nil, uint16(blockSize))
	b = binary.BigEndian.AppendUint16(b, uint16(blockSize))
	b = append(b, make([]byte, 6)...)
	b = binary.BigEndian.AppendUint64(b, 44100<<44|uint64(channels-1)<<41|15<<36|uint64(total))
	return append(b, make([]byte, 16)...)
}

// stream builds a file of blocks frames; table is the offsets of a seek table,
// wrong ones if wrong is set, or none.
func stream(blocks, blockSize, channels int, table, wrong bool) (data []byte, frames [][]byte) {
	for i := range blocks {
		frames = append(frames, verbatim(i, blockSize, blockSize, channels))
	}
	data = append([]byte("fLaC"), metadataBlock(0, !table, streamInfo(blockSize, channels, blocks*blockSize))...)
	if table {
		var points []byte
		offset := 0
		for i, f := range frames {
			if i%4 == 0 {
				at := offset
				if wrong {
					at = offset*3/2 + 7
				}
				points = binary.BigEndian.AppendUint64(points, uint64(i*blockSize))
				points = binary.BigEndian.AppendUint64(points, uint64(at))
				points = binary.BigEndian.AppendUint16(points, uint16(blockSize))
			}
			offset += len(f)
		}
		data = append(data, metadataBlock(3, true, points)...)
	}
	return append(data, bytes.Join(frames, nil)...), frames
}
