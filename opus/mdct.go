package opus

// The inverse MDCT of CELT (RFC 6716 4.3.7): a rotation, a complex FFT of a
// quarter of the block and another rotation. Its sizes are 15 times a power of
// two, so it has its own FFT, from the pieces in fft.go. The arithmetic is
// written out in float32 because Go multiplies complex64 values in float64.

//go:generate go run gen.go

import (
	"math"
	"math/bits"
)

func ilog(v uint32) int { return bits.Len32(v) }

// fftRoom is the room a transform works in: a power of two that holds the
// largest, of a quarter of 1920, so that a masked index into it needs no
// bounds check.
const fftRoom = 512

// cpx is a complex number.
type cpx struct{ r, i float32 }

// The FFT of a quarter of a block, 15 times a power of two points, is taken by
// the prime factor method: 15 transforms of the power of two and then as many
// of 15 points, with no twiddle factors between them, only an order of the
// inputs and one of the outputs.

type mdct struct {
	m int // coefficients
	// rot holds the rotation before and after the FFT, and neg its negation,
	// which spares the rotation before it a change of sign.
	rot, neg []cpx
	// in places input j of the FFT, and out is where its bin j ends up.
	in, out []uint16
}

// mdcts holds the four block sizes, 120 to 960 coefficients. Read only after
// initialisation.
var mdcts = func() (t [4]*mdct) {
	for lm := range t {
		t[lm] = newMDCT(celtShort << lm)
	}
	return t
}()

func newMDCT(m int) *mdct {
	n4 := m / 2
	t := &mdct{m: m, rot: make([]cpx, n4), neg: make([]cpx, n4), in: make([]uint16, n4), out: make([]uint16, n4)}
	// The rotation by pi*(i+1/8)/m, with the small angle of 1/8 taken to
	// first order as the reference transform does.
	eighth := 2 * math.Pi * 0.125 / float64(2*m)
	cos := func(i int) float64 { return math.Cos(2 * math.Pi * float64(i) / float64(2*m)) }
	for i := range n4 {
		c, s := cos(i), cos(n4-i)
		t.rot[i] = cpx{float32(s + eighth*c), float32(c - eighth*s)}
		t.neg[i] = cpx{-t.rot[i].r, -t.rot[i].i}
	}
	p := n4 / 15
	for a := range 15 {
		for b := range p {
			t.in[(p*a+15*b)%n4] = uint16(p*a + b)
		}
	}
	for k := range n4 {
		t.out[k] = uint16(15*(k%p) + k%15)
	}
	return t
}

// inverseFFT transforms a, in the order of t.in, into b, in that of t.out,
// without scaling. It overwrites nothing of a.
func (t *mdct) inverseFFT(b, a *[fftRoom]cpx) {
	switch p := t.m / 30; p {
	case 4:
		for i := range 15 {
			fft4((*[46]cpx)(b[i:]), (*[4]cpx)(a[4*i:]))
		}
	case 8:
		for i := range 15 {
			fft8((*[106]cpx)(b[i:]), (*[8]cpx)(a[8*i:]))
		}
	case 16:
		for i := range 15 {
			fft16((*[226]cpx)(b[i:]), (*[16]cpx)(a[16*i:]))
		}
	default:
		for i := range 15 {
			fft32((*[466]cpx)(b[i:]), (*[32]cpx)(a[32*i:]))
		}
	}
	for i := range t.m / 30 {
		row := (*[15]cpx)(b[15*i:])
		fft15(row, row)
	}
}

// backward writes the block of coefficients in[0], in[stride], ... into out,
// which holds m+120 samples: the first 120 are added to, the rest set.
func (t *mdct) backward(out, in []float32, stride int, work *[2][fftRoom]cpx, g *[celtMaxFrame]float32) {
	m, n4 := t.m, t.m/2
	a, bins := &work[0], &work[1]
	rot := t.rot[:n4]
	neg := t.neg[:len(rot)]
	perm := t.in[:len(rot)]
	lo, hi := 0, (m-1)*stride
	for i, w := range rot {
		x, y := in[lo], in[hi]
		lo += 2 * stride
		hi -= 2 * stride
		a[perm[i]&(fftRoom-1)] = cpx{x*w.r - y*w.i, x*neg[i].i + y*neg[i].r}
	}
	t.inverseFFT(bins, a)
	// Each value gives a sample from the front of b and one from its back.
	b := g[:m]
	front, back := b, b
	for i, at := range t.out[:len(rot)] {
		if len(front) < 2 || len(back) < 2 {
			break // never taken: b holds two samples for each value
		}
		v, w := bins[at&(fftRoom-1)], rot[i]
		front[0] = v.i*w.r - v.r*w.i
		back[len(back)-1] = v.i*w.i + v.r*w.r
		front, back = front[2:], back[:len(back)-2]
	}

	const ov = celtShort
	out = out[:m+ov]
	// Mirror and window on both sides (RFC 6716 4.3.7). The middle of the
	// block is copied, the two ends are folded over the window.
	copy(out[ov:], b[ov/2:n4])
	copy(out[n4+ov/2:m], b[n4:m-ov/2])
	rise, fall := (*[ov / 2]float32)(out), (*[ov / 2]float32)(out[ov/2:])
	head := (*[ov / 2]float32)(b)
	win := (*[ov]float32)(celtWindow[:])
	for i := range head {
		v := head[ov/2-1-i]
		rise[i] -= win[i] * v
		fall[ov/2-1-i] += win[ov-1-i] * v
	}
	rise, fall = (*[ov / 2]float32)(out[m:]), (*[ov / 2]float32)(out[m+ov/2:])
	tail := (*[ov / 2]float32)(b[m-ov/2:])
	for i, v := range tail {
		rise[i] = win[ov-1-i] * v
		fall[ov/2-1-i] = win[i] * v
	}
}
