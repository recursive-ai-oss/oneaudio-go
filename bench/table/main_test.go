package main

import (
	"slices"
	"testing"
)

func TestVerdict(t *testing.T) {
	for _, c := range []struct {
		name         string
		mine, theirs []float64
		want         string
	}{
		{"clear win", []float64{100, 100, 100, 100, 100, 100}, []float64{120, 121, 119, 122, 118, 120}, "met"},
		{"clear loss", []float64{100, 100, 100, 100, 100, 100}, []float64{80, 81, 79, 82, 78, 80}, "not met"},
		{"narrow win", []float64{100, 100, 100, 100, 100, 100}, []float64{101, 97, 105, 99, 104, 102}, "tie"},
		{"narrow loss", []float64{100, 100, 100, 100, 100, 100}, []float64{99, 103, 95, 101, 96, 98}, "tie"},
		// Both slow down together: the rounds agree although the times do not.
		{"shared load", []float64{100, 200, 100, 200}, []float64{110, 220, 110, 220}, "met"},
		{"one round ahead", []float64{100}, []float64{101}, "met"},
		{"one round behind", []float64{100}, []float64{99}, "not met"},
	} {
		if got := against(c.mine, c.theirs); got.verdict() != c.want {
			t.Errorf("%s: %q (ratio %.3f, spread %.3f), want %q", c.name, got.verdict(), got.ratio, got.spread, c.want)
		}
	}
}

// The rounds are paired by their order, which taking a median must not change.
func TestMedianKeepsOrder(t *testing.T) {
	v := []float64{3, 1, 2}
	if m := median(v); m != 2 || !slices.Equal(v, []float64{3, 1, 2}) {
		t.Errorf("median %v, left %v", m, v)
	}
}
