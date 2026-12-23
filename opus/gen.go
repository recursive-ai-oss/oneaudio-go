//go:build ignore

// Gen writes fft.go: the small inverse FFTs that CELT's inverse MDCT is built
// from, as straight-line code in float32, without the loops, index arithmetic
// and trivial products of a general transform. Their sizes are 15, which is
// taken as 3 times 5, and the powers of two 4 to 32, taken by split radix.
package main

import (
	"bytes"
	"fmt"
	"go/format"
	"log"
	"math"
	"os"
)

// term is a variable, or its negation: a change of sign costs nothing until
// the value is used.
type term struct {
	name string
	neg  bool
}

type value struct{ re, im term }

type writer struct {
	bytes.Buffer
	n int
}

func (w *writer) let(expr string) term {
	w.n++
	name := fmt.Sprintf("v%d", w.n)
	fmt.Fprintf(w, "%s := %s\n", name, expr)
	return term{name: name}
}

func minus(a term) term { a.neg = !a.neg; return a }

func (w *writer) sum(a, b term) term {
	switch {
	case a.neg && b.neg:
		return minus(w.let(a.name + " + " + b.name))
	case a.neg:
		return w.let(b.name + " - " + a.name)
	case b.neg:
		return w.let(a.name + " - " + b.name)
	}
	return w.let(a.name + " + " + b.name)
}

func (w *writer) scale(a term, f float64) term {
	if f < 0 {
		a, f = minus(a), -f
	}
	v := w.let(fmt.Sprintf("%s * %.17g", a.name, f))
	v.neg = a.neg
	return v
}

func (w *writer) add(a, b value) value { return value{w.sum(a.re, b.re), w.sum(a.im, b.im)} }
func (w *writer) sub(a, b value) value {
	return value{w.sum(a.re, minus(b.re)), w.sum(a.im, minus(b.im))}
}

// times multiplies by i.
func times(a value) value { return value{minus(a.im), a.re} }

// turn multiplies a by exp(2*pi*i*k/n).
func (w *writer) turn(a value, k, n int) value {
	k %= n
	for 4*k >= n {
		a, k = times(a), k-n/4
	}
	if k == 0 {
		return a
	}
	s, c := math.Sincos(2 * math.Pi * float64(k) / float64(n))
	if 8*k == n {
		return value{
			w.scale(w.sum(a.re, minus(a.im)), math.Sqrt2/2),
			w.scale(w.sum(a.re, a.im), math.Sqrt2/2),
		}
	}
	return value{
		w.sum(w.scale(a.re, c), w.scale(a.im, -s)),
		w.sum(w.scale(a.re, s), w.scale(a.im, c)),
	}
}

// fft returns the inverse transform of x, unscaled.
func (w *writer) fft(x []value) []value {
	n := len(x)
	out := make([]value, n)
	switch {
	case n == 1:
		return x
	case n == 2:
		return []value{w.add(x[0], x[1]), w.sub(x[0], x[1])}
	case n == 3:
		s, d := w.add(x[1], x[2]), w.sub(x[1], x[2])
		half := value{w.sum(x[0].re, w.scale(s.re, -0.5)), w.sum(x[0].im, w.scale(s.im, -0.5))}
		sin := math.Sin(2 * math.Pi / 3)
		jd := times(value{w.scale(d.re, sin), w.scale(d.im, sin)})
		return []value{w.add(x[0], s), w.add(half, jd), w.sub(half, jd)}
	case n == 5:
		// With c1, c2 = cos(2pi/5), cos(4pi/5) and s1, s2 the sines, c1 and
		// c2 are -1/4 plus and minus sqrt(5)/4, and the two odd parts share
		// one product.
		s1, s2 := math.Sin(2*math.Pi/5), math.Sin(4*math.Pi/5)
		scale := func(a value, f float64) value { return value{w.scale(a.re, f), w.scale(a.im, f)} }
		p1, d1 := w.add(x[1], x[4]), w.sub(x[1], x[4])
		p2, d2 := w.add(x[2], x[3]), w.sub(x[2], x[3])
		sum := w.add(p1, p2)
		mid := w.sub(x[0], scale(sum, 0.25))
		diff := scale(w.sub(p1, p2), math.Sqrt(5)/4)
		e1, e2 := w.add(mid, diff), w.sub(mid, diff)
		both := scale(w.add(d1, d2), s2)
		o1 := times(w.add(both, scale(d1, s1-s2)))
		o2 := times(w.sub(both, scale(d2, s1+s2)))
		return []value{w.add(x[0], sum), w.add(e1, o1), w.add(e2, o2), w.sub(e2, o2), w.sub(e1, o1)}
	case n == 15:
		// Prime factors: input 5a+3b, output k is bin (k mod 3, k mod 5),
		// and no twiddle factors between the two.
		var rows [5][]value
		for b := range rows {
			rows[b] = w.fft([]value{x[(3*b)%15], x[(3*b+5)%15], x[(3*b+10)%15]})
		}
		for a := range 3 {
			col := w.fft([]value{rows[0][a], rows[1][a], rows[2][a], rows[3][a], rows[4][a]})
			for k := range out {
				if k%3 == a {
					out[k] = col[k%5]
				}
			}
		}
	default:
		// Split radix.
		var even, one, three []value
		for i := 0; i < n; i += 2 {
			even = append(even, x[i])
		}
		for i := 1; i < n; i += 4 {
			one = append(one, x[i])
			three = append(three, x[(i+2)%n])
		}
		u, z, y := w.fft(even), w.fft(one), w.fft(three)
		for k := range n / 4 {
			a, b := w.turn(z[k], k, n), w.turn(y[k], 3*k, n)
			s, d := w.add(a, b), times(w.sub(a, b))
			out[k], out[k+n/2] = w.add(u[k], s), w.sub(u[k], s)
			out[k+n/4], out[k+3*n/4] = w.add(u[k+n/4], d), w.sub(u[k+n/4], d)
		}
	}
	return out
}

// codelet writes a transform of n points from x to y[0], y[stride], ...
func codelet(out *bytes.Buffer, n, stride int) {
	w := &writer{}
	x := make([]value, n)
	for i := range x {
		x[i] = value{w.let(fmt.Sprintf("x[%d].r", i)), w.let(fmt.Sprintf("x[%d].i", i))}
	}
	for k, v := range w.fft(x) {
		for _, t := range []*term{&v.re, &v.im} {
			if t.neg {
				*t = w.let("-" + t.name)
			}
		}
		fmt.Fprintf(w, "y[%d] = cpx{%s, %s}\n", k*stride, v.re.name, v.im.name)
	}
	fmt.Fprintf(out, "\nfunc fft%d(y *[%d]cpx, x *[%d]cpx) {\n%s}\n", n, (n-1)*stride+1, n, w.String())
}

func main() {
	var out bytes.Buffer
	out.WriteString("// Code generated by gen.go; DO NOT EDIT.\n\npackage opus\n")
	for _, n := range []int{4, 8, 16, 32} {
		codelet(&out, n, 15)
	}
	codelet(&out, 15, 1)
	src, err := format.Source(out.Bytes())
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile("fft.go", src, 0o644); err != nil {
		log.Fatal(err)
	}
}
