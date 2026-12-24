package oneaudio

import "recursiveai.org/go/oneaudio/internal/core"

// CountDecodes counts the packets s has decoded from here on, those it passes
// over not among them.
func CountDecodes(s *Stream) *int {
	n := new(int)
	s.dec = counting{s.dec, n}
	return n
}

type counting struct {
	core.Decoder
	n *int
}

func (c counting) Decode(p []byte, dst []float32) (int, error) {
	*c.n++
	return c.Decoder.Decode(p, dst)
}
