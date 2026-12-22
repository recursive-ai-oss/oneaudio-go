package aac

import (
	"math"
	"testing"
)

// A signal that goes through the analysis and synthesis banks comes out at
// twice the rate, the same but for a delay.
func TestQMFReconstruction(t *testing.T) {
	var a analysisBank
	var s synthesisBank
	var w qmfScratch
	signal := func(x float64) float64 { return math.Sin(0.21*x) + 0.5*math.Sin(1.9*x+1) + 0.25*math.Sin(2.8*x) }
	var out []float32
	in := make([]float32, 32)
	for n := range 100 {
		for i := range in {
			in[i] = float32(signal(float64(32*n + i)))
		}
		var x slot
		a.analyse(&x, in, &w)
		block := make([]float32, 64)
		s.synthesise(block, &x, &w)
		out = append(out, block...)
	}
	best, at := math.Inf(1), 0
	for delay := range 1200 {
		worst := 0.0
		for i := 2000; i < 4000 && worst < best; i++ {
			worst = math.Max(worst, math.Abs(float64(out[i])-signal(float64(i-delay)/2)))
		}
		if worst < best {
			best, at = worst, delay
		}
	}
	if best > 0.01 {
		t.Fatalf("error %g at delay %d", best, at)
	}
	t.Logf("error %g at delay %d", best, at)
}
