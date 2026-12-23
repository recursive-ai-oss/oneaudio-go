package bench

import (
	"encoding/binary"
	"io"
)

// chunk is how many frames every file decoder is asked for at a time.
const chunk = 4096

// floats adapts a reader of float32 samples. read returns frames.
type floats struct {
	rate, ch, n int
	buf         []float32
	read        func([]float32) (int, error)
}

func newFloats(rate, ch int, read func([]float32) (int, error)) *floats {
	return &floats{rate: rate, ch: ch, buf: make([]float32, chunk*ch), read: read}
}

func (s *floats) Format() (int, int) { return s.rate, s.ch }

func (s *floats) Next() (int, error) {
	n, err := s.read(s.buf)
	s.n = n
	if n > 0 && err == io.EOF {
		err = nil
	} else if n == 0 && err == nil {
		return 0, io.ErrNoProgress
	}
	return n, err
}

func (s *floats) Append(dst []float32) []float32 { return append(dst, s.buf[:s.n*s.ch]...) }

// pcm adapts a reader of little-endian integer samples of 2 or 3 bytes.
type pcm struct {
	rate, ch, size, n int
	buf               []byte
	r                 io.Reader
}

func newPCM(rate, ch, size int, r io.Reader) *pcm {
	return &pcm{rate: rate, ch: ch, size: size, r: r, buf: make([]byte, chunk*ch*size)}
}

func (s *pcm) Format() (int, int) { return s.rate, s.ch }

func (s *pcm) Next() (int, error) {
	n, err := io.ReadFull(s.r, s.buf)
	s.n = n
	if err == io.ErrUnexpectedEOF {
		err = nil
	}
	return n / (s.ch * s.size), err
}

func (s *pcm) Append(dst []float32) []float32 { return appendBytes(dst, s.buf[:s.n], s.size) }

func appendBytes(dst []float32, b []byte, size int) []float32 {
	for ; len(b) >= size; b = b[size:] {
		if size == 2 {
			dst = append(dst, float32(int16(binary.LittleEndian.Uint16(b)))/(1<<15))
		} else {
			v := int32(uint32(b[0])<<8|uint32(b[1])<<16|uint32(b[2])<<24) >> 8
			dst = append(dst, float32(v)/(1<<23))
		}
	}
	return dst
}

func appendInt16(dst []float32, v []int16) []float32 {
	for _, x := range v {
		dst = append(dst, float32(x)/(1<<15))
	}
	return dst
}

// packets adapts a packet decoder whose decode returns the samples of one
// packet, interleaved, in a buffer it or the adapter owns: float32, int16, or
// bytes holding 16-bit little-endian samples.
type packets[T float32 | int16 | byte] struct {
	rate, ch int
	out      []T
	decode   func([]byte) ([]T, error)
	reset    func() error
}

func (p *packets[T]) Format() (int, int) { return p.rate, p.ch }

func (p *packets[T]) Decode(b []byte) (int, error) {
	out, err := p.decode(b)
	p.out = out
	n := len(out) / p.ch
	if _, ok := any(out).([]byte); ok {
		n /= 2
	}
	return n, err
}

func (p *packets[T]) Append(dst []float32) []float32 {
	switch out := any(p.out).(type) {
	case []float32:
		return append(dst, out...)
	case []int16:
		return appendInt16(dst, out)
	case []byte:
		return appendBytes(dst, out, 2)
	}
	return dst
}

func (p *packets[T]) Reset() error { return p.reset() }

// reuse is a Reset for decoders whose own cannot fail.
func reuse(reset func()) func() error { return func() error { reset(); return nil } }
