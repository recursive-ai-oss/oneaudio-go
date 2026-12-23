package vorbis

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// Vorbis I 4.3.5, as the specification writes it.
func TestUncouple(t *testing.T) {
	values := []float32{-3.5, -1, 0, 1, 2.25}
	for _, m := range values {
		for _, a := range values {
			wantM, wantA := m, m
			switch {
			case m > 0 && a > 0:
				wantA = m - a
			case m > 0:
				wantM = m + a
			case a > 0:
				wantA = m + a
			default:
				wantM = m - a
			}
			gotM, gotA := []float32{m}, []float32{a}
			uncouple(gotM, gotA)
			if gotM[0] != wantM || gotA[0] != wantA {
				t.Errorf("uncouple(%v, %v) = %v, %v, want %v, %v", m, a, gotM[0], gotA[0], wantM, wantA)
			}
		}
	}
}

// Vorbis I 9.2.6 and 9.2.7: each value of a line is its value by division.
func TestRenderLine(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		x0 := rng.IntN(40)
		x1 := x0 + 1 + rng.IntN(60)
		y0, y1 := rng.IntN(256), rng.IntN(256)
		if rng.IntN(4) == 0 {
			y1 = y0
		}
		got := make([]float32, 64)
		want := make([]float32, 64)
		for i := range got {
			got[i], want[i] = 1, 1
		}
		renderLine(x0, y0, x1, y1, got)
		for x := x0; x < min(x1, len(want)); x++ {
			want[x] = inverseDB[y0+(y1-y0)*(x-x0)/(x1-x0)]
		}
		if !slices.Equal(got, want) {
			t.Fatalf("renderLine(%d, %d, %d, %d) differs", x0, y0, x1, y1)
		}
	}
}

// Residue format 2 is format 1 on the channels interleaved (Vorbis I 8.6.5),
// whatever the channel count, the dimension and where a part begins and ends.
func TestAddAcross(t *testing.T) {
	rng := rand.New(rand.NewPCG(3, 4))
	for range 5000 {
		// A book of four codewords of two bits.
		b := &codebook{dim: 1 + rng.IntN(9), count: 4, fast: []uint32{2, 1<<5 | 2, 2<<5 | 2, 3<<5 | 2}}
		for range 4 * b.dim {
			b.vectors = append(b.vectors, float32(rng.IntN(100)))
		}
		packet := make([]byte, rng.IntN(12))
		for i := range packet {
			packet[i] = byte(rng.Uint32())
		}
		ch, lines := 1+rng.IntN(4), 24
		offset := rng.IntN(ch * lines / 2)
		count := 1 + rng.IntN(ch*lines-offset)

		got, want := make([][]float32, ch), make([]float32, ch*lines)
		for c := range got {
			got[c] = make([]float32, lines)
		}
		var r, ref bitReader
		r.init(packet)
		ref.init(packet)
		ok := addAcross(&r, b, got, offset, count, nil)
		wantOK := add(&ref, b, want[offset:offset+count], nil)
		if ok != wantOK || r.left() != ref.left() {
			t.Fatalf("ch %d dim %d [%d:+%d]: %v with %d bits left, want %v with %d", ch, b.dim, offset, count, ok, r.left(), wantOK, ref.left())
		}
		for i, v := range want {
			if got[i%ch][i/ch] != v {
				t.Fatalf("ch %d dim %d [%d:+%d]: value %d is %v, want %v", ch, b.dim, offset, count, i, got[i%ch][i/ch], v)
			}
		}
	}
}
