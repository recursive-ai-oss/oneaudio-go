package vorbis

// residue is the configuration of what is left of a spectrum once the floor is
// taken out (Vorbis I 8).
type residue struct {
	kind       int
	begin, end int
	partition  int
	classes    int
	classbook  int
	books      [][8]int16 // of each class and pass; -1 for none
}

func (p *setupParser) residue(s *residue) error {
	r := &p.r
	s.kind = int(r.read(16))
	if s.kind > 2 {
		return p.bad("unknown residue type %d", s.kind)
	}
	s.begin = int(r.read(24))
	s.end = int(r.read(24))
	s.partition = int(r.read(24)) + 1
	s.classes = int(r.read(6)) + 1
	s.classbook = int(r.read(8))
	if s.classbook >= len(p.s.books) || p.s.books[s.classbook].dim == 0 {
		return p.bad("bad residue class codebook")
	}
	// The class book must have an entry for every group of classes (8.6.1).
	need := 1
	for range min(p.s.books[s.classbook].dim, 25) {
		if need *= s.classes; need > p.s.books[s.classbook].count {
			return p.bad("residue class codebook is too small")
		}
	}
	if err := p.grow(16 * s.classes); err != nil {
		return err
	}
	var cascade [64]uint8
	for i := range s.classes {
		low := r.read(3)
		high := uint32(0)
		if r.flag() {
			high = r.read(5)
		}
		cascade[i] = uint8(high*8 + low)
	}
	s.books = make([][8]int16, s.classes)
	for i := range s.books {
		for pass := range 8 {
			s.books[i][pass] = -1
			if cascade[i]>>pass&1 != 0 {
				book := int(r.read(8))
				if !p.vectorBook(book) {
					return p.bad("residue needs a codebook with vectors")
				}
				s.books[i][pass] = int16(book)
			}
		}
	}
	if r.eop || s.end < s.begin {
		return p.bad("bad residue")
	}
	return nil
}

// decode adds the residue of one submap to vectors, which are zero and all of
// the same length. skip marks those that are not coded. classes is scratch
// space of at least a value for each partition of each vector, and scratch room
// for as many values as the vectors hold together.
//
// The end of the packet ends decoding and keeps what was read (8.6.2).
func (s *residue) decode(r *bitReader, books []codebook, vectors [][]float32, skip []bool, classes []uint8, scratch []float32) {
	n, stride := len(vectors[0]), 1
	coded := len(vectors)
	if s.kind == 2 {
		// One vector holds all of them, interleaved (8.6.5).
		all := true
		for _, v := range skip {
			all = all && v
		}
		if all {
			return
		}
		stride, coded = len(vectors), 1
	}
	size := n * stride
	begin, end := min(s.begin, size), min(s.end, size)
	partitions := (end - begin) / s.partition
	if partitions == 0 {
		return
	}
	classbook := &books[s.classbook]
	for pass := range 8 {
		for done := 0; done < partitions; {
			if pass == 0 {
				for j := range coded {
					if s.kind != 2 && skip[j] {
						continue
					}
					v := classbook.scalar(r)
					if v < 0 {
						return
					}
					row := classes[j*partitions:][:partitions]
					// The last of the group is the lowest digit. With one
					// class there is nothing to work out, and the group may
					// be of any size.
					if s.classes == 1 {
						clear(row[done:min(done+classbook.dim, partitions)])
						continue
					}
					for i := classbook.dim - 1; i >= 0; i-- {
						if done+i < partitions {
							row[done+i] = uint8(v % s.classes)
						}
						v /= s.classes
					}
				}
			}
			for i := 0; i < classbook.dim && done < partitions; i++ {
				offset := begin + done*s.partition
				for j := range coded {
					if s.kind != 2 && skip[j] {
						continue
					}
					book := s.books[classes[j*partitions+done]][pass]
					if book < 0 {
						continue
					}
					b := &books[book]
					var ok bool
					switch s.kind {
					case 0:
						ok = addInterleaved(r, b, vectors[j][offset:offset+s.partition], scratch)
					case 1:
						ok = add(r, b, vectors[j][offset:offset+s.partition], scratch)
					default:
						ok = addAcross(r, b, vectors, offset, s.partition, scratch)
					}
					if !ok {
						return
					}
				}
				done++
			}
		}
	}
}

// addInterleaved is residue format 0 (8.6.3).
func addInterleaved(r *bitReader, b *codebook, out, scratch []float32) bool {
	step := len(out) / b.dim
	for i := range step {
		v := b.vector(r, b.dim, scratch)
		if v == nil {
			return false
		}
		for j, x := range v {
			out[i+j*step] += x
		}
	}
	return true
}

// add is residue format 1 (8.6.4). A partition that the book's dimension does
// not divide takes only the start of its last vector.
func add(r *bitReader, b *codebook, out, scratch []float32) bool {
	for len(out) > 0 {
		v := b.vector(r, len(out), scratch)
		if v == nil {
			return false
		}
		for i, x := range v {
			out[i] += x
		}
		out = out[len(v):]
	}
	return true
}

// addAcross is format 1 on the interleaved vector of format 2, written straight
// to the vectors it stands for.
func addAcross(r *bitReader, b *codebook, vectors [][]float32, offset, count int, scratch []float32) bool {
	ch := len(vectors)
	// Stereo with whole frames to a vector, as encoders write it.
	if ch == 2 && b.vectors != nil && b.dim&1 == 0 && offset&1 == 0 && count&1 == 0 {
		i, n := offset/2, count/2
		return addStereo(r, b, vectors[0][i:i+n], vectors[1][i:i+n])
	}
	c, i := offset%ch, offset/ch
	for count > 0 {
		v := b.vector(r, count, scratch)
		if v == nil {
			return false
		}
		count -= len(v)
		for _, x := range v {
			vectors[c][i] += x
			if c++; c == ch {
				c = 0
				i++
			}
		}
	}
	return true
}

// addStereo is addAcross for two channels, a book of stored vectors of even
// dimension and a part that starts and ends between frames.
func addStereo(r *bitReader, b *codebook, left, right []float32) bool {
	right = right[:len(left)]
	dim := b.dim
	// Most residue books code one frame or two to a vector.
	if dim == 2 {
		for k := range left {
			e := b.decode(r)
			if e < 0 {
				return false
			}
			v := (*[2]float32)(b.vectors[2*e:])
			left[k] += v[0]
			right[k] += v[1]
		}
		return true
	}
	for k := 0; k < len(left); {
		e := b.decode(r)
		if e < 0 {
			return false
		}
		v := b.vectors[e*dim : e*dim+dim]
		for j := 0; j < len(v)-1 && k < len(left); j += 2 {
			left[k] += v[j]
			right[k] += v[j+1]
			k++
		}
	}
	return true
}
