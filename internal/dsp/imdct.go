// Package dsp holds the transforms the codecs share.
package dsp

import (
	"math"
	"math/bits"
)

// DCT4 is the type-IV cosine transform of M values, M a power of two of at
// least 4:
//
//	X[n] = scale * sum over k < M of x[k] * cos(pi/M * (n + 1/2) * (k + 1/2))
//
// It holds only tables, so one value serves any number of goroutines; the
// caller provides the scratch space.
type DCT4 struct {
	m       int
	pre     []complex64 // rotation before the FFT, with the scale
	post    []complex64 // rotation after it
	fft     fft
	reverse []uint16 // bit-reversal permutation
}

// NewDCT4 returns the transform of m values.
func NewDCT4(m int, scale float64) *DCT4 {
	if m < 4 || m > 1<<16 || m&(m-1) != 0 {
		panic("dsp: bad transform size")
	}
	t := &DCT4{m: m}
	h := m / 2
	rot := func(angle, gain float64) complex64 {
		s, c := math.Sincos(angle)
		return complex(float32(gain*c), float32(gain*s))
	}
	shift := 16 - bits.Len(uint(h-1))
	for n := range h {
		t.pre = append(t.pre, rot(-math.Pi*(float64(n)+0.25)/float64(m), scale))
		t.post = append(t.post, rot(-math.Pi*float64(n)/float64(m), 1))
		t.reverse = append(t.reverse, bits.Reverse16(uint16(n))>>shift)
	}
	t.fft = newFFT(h)
	return t
}

//go:generate go run gen.go

// Transform writes the M values of the transform of in to out. work needs a
// length of at least M/2. out may be in itself.
//
// The complex arithmetic is written out on float32 parts, here and in the FFT:
// Go computes complex64 products in float64, at several times the cost.
func (t *DCT4) Transform(out, in []float32, work []complex64) {
	m, h := t.m, t.m/2
	in, out, work = in[:m], out[:m], work[:h]
	switch m {
	case 32:
		dct4x32((*[32]float32)(out), (*[32]float32)(in), (*[16]complex64)(t.pre), (*[16]complex64)(t.post))
		return
	case 64:
		dct4x64((*[64]float32)(out), (*[64]float32)(in), (*[32]complex64)(t.pre), (*[32]complex64)(t.post))
		return
	}
	// An FFT of M/2 complex points does the work.
	pre, reverse := t.pre[:h], t.reverse[:h]
	for n, w := range pre {
		a, b := in[2*n], in[m-1-2*n]
		wr, wi := real(w), imag(w)
		work[reverse[n]] = complex(a*wr-b*wi, a*wi+b*wr)
	}
	t.fft.transform(work)
	post := t.post[:len(work)]
	for k, z := range work {
		w := post[k]
		zr, zi, wr, wi := real(z), imag(z), real(w), imag(w)
		out[2*k] = zr*wr - zi*wi
		out[m-1-2*k] = -(zr*wi + zi*wr)
	}
}

// IMDCT is the inverse modified discrete cosine transform of M coefficients
// into 2M samples, M a power of two of at least 4:
//
//	y[n] = scale * sum over k < M of x[k] * cos(pi/M * (n + 1/2 + M/2) * (k + 1/2))
//
// It is as safe to share as a DCT4.
type IMDCT struct{ dct *DCT4 }

// NewIMDCT returns the transform of m coefficients.
func NewIMDCT(m int, scale float64) *IMDCT { return &IMDCT{NewDCT4(m, scale)} }

// Transform writes the 2M samples of in's M coefficients to out. work needs a
// length of at least M/2, and out of at least 2M; in is not changed and must
// not overlap out.
func (t *IMDCT) Transform(out, in []float32, work []complex64) {
	m := t.dct.m
	out = out[:2*m]
	// u is the DCT-IV of the coefficients, held in the middle of out while it
	// is unfolded: y[n] = u[n+M/2], then -u[3M/2-1-n], then -u[n-3M/2].
	u := out[m/2 : 3*m/2]
	t.dct.Transform(u, in, work)
	for n := range m / 2 {
		out[n] = u[n+m/2]
		out[2*m-1-n] = -u[m/2-1-n]
	}
	for i, j := 0, m-1; i <= j; i, j = i+1, j-1 {
		u[i], u[j] = -u[j], -u[i]
	}
}
