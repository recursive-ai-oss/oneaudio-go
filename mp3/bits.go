package mp3

// bitReader reads bits from data, most significant first. Past the end it reads
// zeros.
type bitReader struct {
	data []byte
	pos  int // in bits
}

// peek returns the next n bits without consuming them, 1 <= n <= 24.
func (r *bitReader) peek(n int) uint32 {
	i := r.pos >> 3
	var w uint32
	if i+4 <= len(r.data) {
		b := r.data[i : i+4 : i+4]
		w = uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
	} else {
		for k := range 4 {
			w <<= 8
			if i+k < len(r.data) {
				w |= uint32(r.data[i+k])
			}
		}
	}
	return w << (r.pos & 7) >> (32 - n)
}

func (r *bitReader) read(n int) int {
	if n == 0 {
		return 0
	}
	v := r.peek(n)
	r.pos += n
	return int(v)
}
