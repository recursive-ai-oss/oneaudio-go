package dsp

import (
	"math"
	"math/rand/v2"
	"testing"
)

func TestIMDCT(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for _, m := range []int{4, 8, 16, 32, 64, 128, 256, 512, 1024, 2048, 4096} {
		in := make([]float32, m)
		for i := range in {
			in[i] = 2*r.Float32() - 1
		}
		out := make([]float32, 2*m)
		NewIMDCT(m, 1/float64(m)).Transform(out, in, make([]complex64, m/2))
		for n, got := range out {
			want := 0.0
			for k, x := range in {
				want += float64(x) * math.Cos(math.Pi/float64(m)*(float64(n)+0.5+float64(m)/2)*(float64(k)+0.5))
			}
			if want /= float64(m); math.Abs(float64(got)-want) > 1e-6 {
				t.Fatalf("size %d, sample %d: %g, want %g", m, n, got, want)
			}
		}
	}
}
