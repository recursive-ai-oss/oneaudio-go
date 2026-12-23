package opus

// The inverse MDCT of CELT (RFC 6716 4.3.7): a rotation, a complex FFT of a
// quarter of the block and another rotation. Its sizes are 2^k*3*5, so it has
// its own FFT of radices 4, 2, 3 and 5. The arithmetic is written out in
// float32 because Go multiplies complex64 values in float64.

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

// fftStage combines p transforms of size m into one of size p*m. The field for
// its radix holds the p-1 twiddle factors of each of the m butterflies.
type fftStage struct {
	p, m int
	tw   []cpx // for radix 2
	tw3  [][2]cpx
	tw4  [][3]cpx
	tw5  [][4]cpx
}

type mdct struct {
	m int // coefficients
	// rot holds the rotation before and after the FFT.
	rot []cpx
	// perm places input j of the FFT, so that the stages can work in place.
	perm   []uint16
	stages []fftStage // innermost first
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
	t := &mdct{m: m, rot: make([]cpx, n4), perm: make([]uint16, n4)}
	// The rotation by pi*(i+1/8)/m, with the small angle of 1/8 taken to
	// first order as the reference transform does.
	eighth := 2 * math.Pi * 0.125 / float64(2*m)
	cos := func(i int) float64 { return math.Cos(2 * math.Pi * float64(i) / float64(2*m)) }
	for i := range n4 {
		c, s := cos(i), cos(n4-i)
		t.rot[i] = cpx{float32(s + eighth*c), float32(c - eighth*s)}
	}

	// Radix 4 first, whose innermost stage needs no multiplication.
	var radix []int
	for rest := n4; rest > 1; {
		for _, p := range []int{4, 2, 3, 5} {
			if rest%p == 0 {
				radix = append(radix, p)
				rest /= p
				break
			}
		}
	}
	size := 1
	for _, p := range radix {
		st := fftStage{p: p, m: size}
		for k := range size {
			var w [4]cpx
			for q := 1; q < p; q++ {
				s, c := math.Sincos(2 * math.Pi * float64(q*k) / float64(p*size))
				w[q-1] = cpx{float32(c), float32(s)}
			}
			switch p {
			case 2:
				st.tw = append(st.tw, w[0])
			case 3:
				st.tw3 = append(st.tw3, [2]cpx(w[:2]))
			case 4:
				st.tw4 = append(st.tw4, [3]cpx(w[:3]))
			default:
				st.tw5 = append(st.tw5, w)
			}
		}
		t.stages = append(t.stages, st)
		size *= p
	}
	// The digit reversal: the outermost radix takes every p-th input.
	order := []int{0}
	for _, p := range radix {
		next := make([]int, 0, p*len(order))
		for q := range p {
			for _, r := range order {
				next = append(next, q+p*r)
			}
		}
		order = next
	}
	for i, from := range order {
		t.perm[from] = uint16(i)
	}
	return t
}

// inverseFFT transforms a, already permuted, without scaling.
func (t *mdct) inverseFFT(a []cpx) {
	for i := range t.stages {
		s := &t.stages[i]
		switch {
		case s.p == 4 && s.m == 1:
			radix4First(a)
		case s.p == 4:
			radix4(a, s.m, s.tw4)
		case s.p == 2:
			radix2(a, s.m, s.tw)
		case s.p == 3:
			radix3(a, s.m, s.tw3)
		default:
			radix5(a, s.m, s.tw5)
		}
	}
}

func mul(a, b cpx) cpx { return cpx{a.r*b.r - a.i*b.i, a.r*b.i + a.i*b.r} }
func add(a, b cpx) cpx { return cpx{a.r + b.r, a.i + b.i} }
func sub(a, b cpx) cpx { return cpx{a.r - b.r, a.i - b.i} }

func radix4First(a []cpx) {
	for len(a) >= 4 {
		x := (*[4]cpx)(a)
		s0, d0 := add(x[0], x[2]), sub(x[0], x[2])
		s1, d1 := add(x[1], x[3]), sub(x[1], x[3])
		x[0] = add(s0, s1)
		x[1] = cpx{d0.r - d1.i, d0.i + d1.r}
		x[2] = sub(s0, s1)
		x[3] = cpx{d0.r + d1.i, d0.i - d1.r}
		a = a[4:]
	}
}

func radix4(a []cpx, m int, tw [][3]cpx) {
	for len(a) >= 4*m {
		a0 := a[:m]
		a1 := a[m:][:len(a0)]
		a2 := a[2*m:][:len(a0)]
		a3 := a[3*m:][:len(a0)]
		w := tw[:len(a0)]
		for k := range a0 {
			in0 := a0[k]
			in1, in2, in3 := mul(a1[k], w[k][0]), mul(a2[k], w[k][1]), mul(a3[k], w[k][2])
			s0, d0 := add(in0, in2), sub(in0, in2)
			s1, d1 := add(in1, in3), sub(in1, in3)
			a0[k] = add(s0, s1)
			a1[k] = cpx{d0.r - d1.i, d0.i + d1.r}
			a2[k] = sub(s0, s1)
			a3[k] = cpx{d0.r + d1.i, d0.i - d1.r}
		}
		a = a[4*m:]
	}
}

func radix2(a []cpx, m int, tw []cpx) {
	for len(a) >= 2*m {
		a0 := a[:m]
		a1 := a[m:][:len(a0)]
		w := tw[:len(a0)]
		for k := range a0 {
			in0, in1 := a0[k], mul(a1[k], w[k])
			a0[k] = add(in0, in1)
			a1[k] = sub(in0, in1)
		}
		a = a[2*m:]
	}
}

func radix3(a []cpx, m int, tw [][2]cpx) {
	const sin = 0.86602540378443864676 // sin(2*pi/3)
	for len(a) >= 3*m {
		a0 := a[:m]
		a1 := a[m:][:len(a0)]
		a2 := a[2*m:][:len(a0)]
		w := tw[:len(a0)]
		for k := range a0 {
			in0 := a0[k]
			in1, in2 := mul(a1[k], w[k][0]), mul(a2[k], w[k][1])
			s, d := add(in1, in2), sub(in1, in2)
			half := cpx{in0.r - 0.5*s.r, in0.i - 0.5*s.i}
			jd := cpx{-sin * d.i, sin * d.r}
			a0[k] = add(in0, s)
			a1[k] = add(half, jd)
			a2[k] = sub(half, jd)
		}
		a = a[3*m:]
	}
}

func radix5(a []cpx, m int, tw [][4]cpx) {
	const (
		c1 = 0.30901699437494742410  // cos(2*pi/5)
		c2 = -0.80901699437494742410 // cos(4*pi/5)
		s1 = 0.95105651629515357212  // sin(2*pi/5)
		s2 = 0.58778525229247312917  // sin(4*pi/5)
	)
	for len(a) >= 5*m {
		a0 := a[:m]
		a1 := a[m:][:len(a0)]
		a2 := a[2*m:][:len(a0)]
		a3 := a[3*m:][:len(a0)]
		a4 := a[4*m:][:len(a0)]
		w := tw[:len(a0)]
		for k := range a0 {
			in0 := a0[k]
			in1, in2 := mul(a1[k], w[k][0]), mul(a2[k], w[k][1])
			in3, in4 := mul(a3[k], w[k][2]), mul(a4[k], w[k][3])
			p1, d1 := add(in1, in4), sub(in1, in4)
			p2, d2 := add(in2, in3), sub(in2, in3)
			e1 := cpx{in0.r + c1*p1.r + c2*p2.r, in0.i + c1*p1.i + c2*p2.i}
			e2 := cpx{in0.r + c2*p1.r + c1*p2.r, in0.i + c2*p1.i + c1*p2.i}
			o1 := cpx{-(s1*d1.i + s2*d2.i), s1*d1.r + s2*d2.r}
			o2 := cpx{-(s2*d1.i - s1*d2.i), s2*d1.r - s1*d2.r}
			a0[k] = cpx{in0.r + p1.r + p2.r, in0.i + p1.i + p2.i}
			a1[k] = add(e1, o1)
			a2[k] = add(e2, o2)
			a3[k] = sub(e2, o2)
			a4[k] = sub(e1, o1)
		}
		a = a[5*m:]
	}
}

// backward writes the block of coefficients in[0], in[stride], ... into out,
// which holds m+120 samples: the first 120 are added to, the rest set.
func (t *mdct) backward(out, in []float32, stride int, work *[fftRoom]cpx, g *[celtMaxFrame]float32) {
	m, n4 := t.m, t.m/2
	a := work[:n4]
	rot := t.rot[:n4]
	perm := t.perm[:len(rot)]
	lo, hi := 0, (m-1)*stride
	for i, w := range rot {
		x, y := in[lo], in[hi]
		lo += 2 * stride
		hi -= 2 * stride
		work[perm[i]&(fftRoom-1)] = cpx{x*w.r - y*w.i, -x*w.i - y*w.r}
	}
	t.inverseFFT(a)
	// Each value gives a sample from the front of b and one from its back.
	b := g[:m]
	front, back := b, b
	for i, v := range a[:len(rot)] {
		if len(front) < 2 || len(back) < 2 {
			break // never taken: b holds two samples for each value
		}
		w := rot[i]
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
