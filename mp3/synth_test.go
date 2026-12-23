package mp3

import (
	"math"
	"math/rand/v2"
	"testing"
)

// The fast transforms of the filterbank against their definitions.
func TestTransforms(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	var in32, out32 [32]float32
	var in18, out18 [18]float32
	var out6 [6]float32
	for range 100 {
		for i := range in32 {
			in32[i] = 2*r.Float32() - 1
		}
		copy(in18[:], in32[:])
		dct32(&out32, &in32)
		dct18(&out18, &in18)
		for m, got := range out32 {
			want := 0.0
			for k, x := range in32 {
				want += float64(x) * math.Cos(math.Pi*float64(m*(2*k+1))/64)
			}
			if math.Abs(float64(got)-want) > 2e-5 {
				t.Fatalf("dct32 %d: %g, want %g", m, got, want)
			}
		}
		for n, got := range out18 {
			want := 0.0
			for k, x := range in18 {
				want += float64(x) * math.Cos(math.Pi*float64((2*n+1)*(2*k+1))/72)
			}
			if math.Abs(float64(got)-want) > 1e-5 {
				t.Fatalf("dct18 %d: %g, want %g", n, got, want)
			}
		}
		for w := range 3 {
			dct6(&out6, &in18, w)
			for n, got := range out6 {
				want := 0.0
				for k := range 6 {
					want += float64(in18[3*k+w]) * math.Cos(math.Pi*float64((2*n+1)*(2*k+1))/24)
				}
				if math.Abs(float64(got)-want) > 1e-5 {
					t.Fatalf("dct6 window %d, %d: %g, want %g", w, n, got, want)
				}
			}
		}
	}
}

// The polyphase filter against ISO/IEC 11172-3 figure A.2 as written.
func TestPolyphase(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	var s synthState
	var v [1024]float64
	for slot := range 50 {
		var in, out [32]float32
		for i := range in {
			in[i] = 2*r.Float32() - 1
		}
		s.polyphase(&in, &out)
		copy(v[64:], v[:])
		for i := range 64 {
			v[i] = 0
			for k, x := range in {
				v[i] += float64(x) * math.Cos(math.Pi*float64((16+i)*(2*k+1))/64)
			}
		}
		for j, got := range out {
			want := 0.0
			for i := range 8 {
				want += v[128*i+j]*float64(synthWindow[64*i+j]) + v[128*i+96+j]*float64(synthWindow[64*i+32+j])
			}
			if want /= 65536; math.Abs(float64(got)-want) > 2e-5 {
				t.Fatalf("slot %d, sample %d: %g, want %g", slot, j, got, want)
			}
		}
	}
}
