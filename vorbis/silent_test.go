package vorbis_test

import (
	"slices"
	"testing"

	"recursiveai.org/go/oneaudio/vorbis"
)

// A block that codes nothing is not transformed, and still overlaps those beside
// it.
func TestSilentBlocks(t *testing.T) {
	p := packets(t, "stereo.ogg")
	d, err := vorbis.NewDecoder(config(p[0], p[1], p[2]))
	if err != nil {
		t.Fatal(err)
	}
	dst := make([]float32, d.MaxFrames()*2)
	loud := p[len(p)/2]
	silent := []byte{0} // no channel has a floor (4.3.2)
	for i, step := range []struct {
		packet []byte
		zero   bool
	}{{loud, false}, {loud, false}, {silent, false}, {silent, true}, {silent, true}, {loud, false}} {
		n, err := d.Decode(step.packet, dst)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			continue
		}
		if zero := !slices.ContainsFunc(dst[:2*n], func(v float32) bool { return v != 0 }); n == 0 || zero != step.zero {
			t.Errorf("packet %d: %d frames, all zero %v", i, n, zero)
		}
	}
}
