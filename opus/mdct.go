package opus

// The inverse MDCT of CELT (RFC 6716 4.3.7). Its sizes are 2^k*3*5, so it has
// its own mixed-radix FFT.

import (
	"math"
	"math/bits"
)

func ilog(v uint32) int { return bits.Len32(v) }

type mdct struct {
	m     int // coefficients
	trig  []float32
	sine  float32
	order []uint16
	radix []int // innermost first
	roots []complex64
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
	t := &mdct{m: m, sine: float32(2 * math.Pi * 0.125 / float64(2*m))}
	n4 := m / 2
	for i := range n4 + 1 {
		t.trig = append(t.trig, float32(math.Cos(2*math.Pi*float64(i)/float64(2*m))))
	}
	for rest := n4; rest > 1; {
		for _, p := range []int{4, 2, 3, 5} {
			if rest%p == 0 {
				t.radix = append(t.radix, p)
				rest /= p
				break
			}
		}
	}
	for i, j := 0, len(t.radix)-1; i < j; i, j = i+1, j-1 {
		t.radix[i], t.radix[j] = t.radix[j], t.radix[i]
	}
	order := []uint16{0}
	for _, p := range t.radix {
		next := make([]uint16, 0, p*len(order))
		for q := range p {
			for _, r := range order {
				next = append(next, uint16(q)+uint16(p)*r)
			}
		}
		order = next
	}
	t.order = order
	for i := range n4 {
		s, c := math.Sincos(2 * math.Pi * float64(i) / float64(n4))
		t.roots = append(t.roots, complex(float32(c), float32(s)))
	}
	return t
}

// inverseFFT transforms a, already in t.order, without scaling.
func (t *mdct) inverseFFT(a []complex64) {
	n := len(a)
	size := 1
	for _, p := range t.radix {
		block := size * p
		step := n / block
		for start := 0; start < n; start += block {
			for k := range size {
				var in [5]complex64
				for q := range p {
					in[q] = a[start+q*size+k] * t.roots[q*k*step]
				}
				switch p {
				case 2:
					a[start+k] = in[0] + in[1]
					a[start+size+k] = in[0] - in[1]
				case 4:
					s0, d0 := in[0]+in[2], in[0]-in[2]
					s1, d1 := in[1]+in[3], in[1]-in[3]
					j := complex(-imag(d1), real(d1))
					a[start+k] = s0 + s1
					a[start+size+k] = d0 + j
					a[start+2*size+k] = s0 - s1
					a[start+3*size+k] = d0 - j
				default:
					for s := range p {
						sum := in[0]
						for q := 1; q < p; q++ {
							sum += in[q] * t.roots[q*s%p*(n/p)]
						}
						a[start+s*size+k] = sum
					}
				}
			}
		}
		size = block
	}
}

// backward writes the block of coefficients in[0], in[stride], ... into out,
// which holds m+120 samples: the first 120 are added to, the rest set.
func (t *mdct) backward(out, in []float32, stride int, work []complex64, folded []float32) {
	m, n4 := t.m, t.m/2
	work = work[:n4]
	f := folded[:m]
	trig, sine := t.trig, t.sine

	for i := range n4 {
		a, b := in[2*i*stride], in[(m-1-2*i)*stride]
		yr := -b*trig[i] + a*trig[n4-i]
		yi := -b*trig[n4-i] - a*trig[i]
		work[i] = complex(yr-yi*sine, yi+yr*sine)
	}
	var tmp [celtMaxFrame / 2]complex64
	copy(tmp[:n4], work)
	for i, from := range t.order {
		work[i] = tmp[from]
	}
	t.inverseFFT(work)
	for i, v := range work {
		re, im := real(v), imag(v)
		yr := re*trig[i] - im*trig[n4-i]
		yi := im*trig[i] + re*trig[n4-i]
		f[2*i] = yr - yi*sine
		f[2*i+1] = yi + yr*sine
	}
	var g [celtMaxFrame]float32
	for i := range n4 {
		g[2*i] = -f[2*i]
		g[2*i+1] = f[m-1-2*i]
	}

	const ov = celtShort
	out = out[:m+ov]
	// Mirror and window on both sides (RFC 6716 4.3.7).
	fp, xp, yp := n4-1, ov+n4-ov/2-1, 0
	for range n4 - ov/2 {
		out[xp] = g[fp]
		xp--
		fp--
	}
	for i := range ov / 2 {
		v := g[fp]
		fp--
		out[yp] -= celtWindow[i] * v
		out[xp] += celtWindow[ov-1-i] * v
		yp++
		xp--
	}
	fp, xp, yp = n4, ov/2+n4, m+ov-1
	for range n4 - ov/2 {
		out[xp] = g[fp]
		xp++
		fp++
	}
	for i := range ov / 2 {
		v := g[fp]
		fp++
		out[yp] = celtWindow[i] * v
		out[xp] = celtWindow[ov-1-i] * v
		yp--
		xp++
	}
}
