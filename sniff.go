package oneaudio

import (
	"errors"
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
)

// sniff skips the ID3v2 tags at the front of r, which several formats may carry,
// and returns where they end and the bytes that follow. Tags are skipped by
// seeking, so their declared size costs nothing.
func sniff(r io.ReadSeeker) (start int64, head []byte, err error) {
	var h [10]byte
	for {
		if _, err := r.Seek(start, io.SeekStart); err != nil {
			return 0, nil, err
		}
		if _, err := io.ReadFull(r, h[:]); err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			return 0, nil, err
		}
		size := id3Size(h)
		if size == 0 {
			break
		}
		start += size
	}
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return 0, nil, err
	}
	// Grows with what is there, so a short input costs a small buffer.
	head, err = io.ReadAll(io.LimitReader(r, core.SniffLen))
	return start, head, err
}

// id3Size returns the length of the ID3v2 tag that h starts, or 0 if h is not a
// tag header (ID3v2.4.0 structure, 3.1 and 3.4).
func id3Size(h [10]byte) int64 {
	if h[0] != 'I' || h[1] != 'D' || h[2] != '3' || h[3] == 0xff || h[4] == 0xff ||
		(h[6]|h[7]|h[8]|h[9])&0x80 != 0 {
		return 0
	}
	n := 10 + (int64(h[6])<<21 | int64(h[7])<<14 | int64(h[8])<<7 | int64(h[9]))
	if h[5]&0x10 != 0 { // footer
		n += 10
	}
	return n
}

// offsetReader makes the input's first byte, at base in r, offset 0.
type offsetReader struct {
	r    io.ReadSeeker
	base int64
}

func (o *offsetReader) Read(p []byte) (int, error) { return o.r.Read(p) }

func (o *offsetReader) Seek(offset int64, whence int) (int64, error) {
	if whence == io.SeekStart {
		if offset < 0 || offset+o.base < 0 {
			return 0, errors.New("seek out of range")
		}
		offset += o.base
	}
	n, err := o.r.Seek(offset, whence)
	return n - o.base, err
}
