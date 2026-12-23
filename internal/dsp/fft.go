package dsp

import "math"

// fft is a complex FFT of a power of two of at least 2 points, decimating in
// time: the input is in bit-reversed order, the output in natural order. A
// first pass of 2, 4 or 8 points needs no twiddle factors; every later pass is
// of radix 4, two radix-2 passes in one.
type fft struct {
	first    int // points of the first pass
	twiddles []twiddle4
}

// twiddle4 holds w^k, w^2k and w^3k of one radix-4 butterfly, w = exp(-2*pi*i/(4q))
// for the pass that joins transforms of q points.
type twiddle4 struct{ r1, i1, r2, i2, r3, i3 float32 }

func newFFT(n int) fft {
	f := fft{first: n}
	if n > 8 {
		// 4 or 8, whichever leaves a power of four.
		for f.first = n; f.first > 8; f.first /= 4 {
		}
		if f.first == 2 {
			f.first = 8
		}
	}
	for q := f.first; q < n; q *= 4 {
		for k := range q {
			a := -2 * math.Pi * float64(k) / float64(4*q)
			s1, c1 := math.Sincos(a)
			s2, c2 := math.Sincos(2 * a)
			s3, c3 := math.Sincos(3 * a)
			f.twiddles = append(f.twiddles, twiddle4{float32(c1), float32(s1), float32(c2), float32(s2), float32(c3), float32(s3)})
		}
	}
	return f
}

// transform works in place on x, whose length is the size the fft was made for.
func (f *fft) transform(x []complex64) {
	switch f.first {
	case 2:
		a, b := x[0], x[1]
		x[0], x[1] = a+b, a-b
	case 4:
		for i := 0; i+4 <= len(x); i += 4 {
			first4((*[4]complex64)(x[i:]))
		}
	case 8:
		for i := 0; i+8 <= len(x); i += 8 {
			first8((*[8]complex64)(x[i:]))
		}
	}
	tw := f.twiddles
	for q := f.first; q < len(x); q *= 4 {
		w := tw[:q]
		tw = tw[q:]
		for s := 0; s < len(x); s += 4 * q {
			butterflies(x[s:s+4*q], w)
		}
	}
}

// butterflies joins the four transforms of len(w) points that make up x. In
// bit-reversed order they are those of the input's residues 0, 2, 1 and 3.
func butterflies(x []complex64, w []twiddle4) {
	q := len(w)
	a := x[:q]
	b := x[q:][:len(a)]
	c := x[2*q:][:len(a)]
	d := x[3*q:][:len(a)]
	w = w[:len(a)]
	for k := range a {
		t := &w[k]
		br, bi := real(b[k]), imag(b[k])
		cr, ci := real(c[k]), imag(c[k])
		dr, di := real(d[k]), imag(d[k])
		t1r, t1i := br*t.r2-bi*t.i2, br*t.i2+bi*t.r2
		t2r, t2i := cr*t.r1-ci*t.i1, cr*t.i1+ci*t.r1
		t3r, t3i := dr*t.r3-di*t.i3, dr*t.i3+di*t.r3
		ar, ai := real(a[k]), imag(a[k])
		u0r, u0i := ar+t1r, ai+t1i
		u1r, u1i := ar-t1r, ai-t1i
		sr, si := t2r+t3r, t2i+t3i
		vr, vi := t2r-t3r, t2i-t3i
		a[k] = complex(u0r+sr, u0i+si)
		b[k] = complex(u1r+vi, u1i-vr)
		c[k] = complex(u0r-sr, u0i-si)
		d[k] = complex(u1r-vi, u1i+vr)
	}
}

// first4 is the transform of 4 points in bit-reversed order.
func first4(x *[4]complex64) {
	ar, ai := real(x[0]), imag(x[0])
	br, bi := real(x[1]), imag(x[1])
	cr, ci := real(x[2]), imag(x[2])
	dr, di := real(x[3]), imag(x[3])
	u0r, u0i := ar+br, ai+bi
	u1r, u1i := ar-br, ai-bi
	sr, si := cr+dr, ci+di
	vr, vi := cr-dr, ci-di
	x[0] = complex(u0r+sr, u0i+si)
	x[1] = complex(u1r+vi, u1i-vr)
	x[2] = complex(u0r-sr, u0i-si)
	x[3] = complex(u1r-vi, u1i+vr)
}

// first8 is the transform of 8 points in bit-reversed order: the transforms of
// the two halves, the second turned by the eighth roots of one.
func first8(x *[8]complex64) {
	first4((*[4]complex64)(x[:4]))
	first4((*[4]complex64)(x[4:]))
	const r = math.Sqrt2 / 2
	t0r, t0i := real(x[4]), imag(x[4])
	t1r, t1i := r*(real(x[5])+imag(x[5])), r*(imag(x[5])-real(x[5]))
	t2r, t2i := imag(x[6]), -real(x[6])
	t3r, t3i := r*(imag(x[7])-real(x[7])), -r*(real(x[7])+imag(x[7]))
	a0r, a0i := real(x[0]), imag(x[0])
	a1r, a1i := real(x[1]), imag(x[1])
	a2r, a2i := real(x[2]), imag(x[2])
	a3r, a3i := real(x[3]), imag(x[3])
	x[0] = complex(a0r+t0r, a0i+t0i)
	x[1] = complex(a1r+t1r, a1i+t1i)
	x[2] = complex(a2r+t2r, a2i+t2i)
	x[3] = complex(a3r+t3r, a3i+t3i)
	x[4] = complex(a0r-t0r, a0i-t0i)
	x[5] = complex(a1r-t1r, a1i-t1i)
	x[6] = complex(a2r-t2r, a2i-t2i)
	x[7] = complex(a3r-t3r, a3i-t3i)
}
