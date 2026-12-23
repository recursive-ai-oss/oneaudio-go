package aac

// The QMF banks of spectral band replication (ISO/IEC 14496-3, 4.6.18.4): 32
// bands analyse the core's output and 64 bands synthesise at twice the rate.
// The subband values are scaled as in TS 26.410, half as large as in ISO/IEC
// 14496-3, which the envelope energies of this package assume.

import (
	"math"

	"recursiveai.org/go/oneaudio/internal/dsp"
)

const (
	analysisBands  = 32
	synthesisBands = 64
	qmfSlots       = 32 // subband samples per band in one frame
	overlapSlots   = 6  // slots by which processing lags the analysis
	slotCount      = qmfSlots + overlapSlots
)

type slot = [synthesisBands]complex64

var (
	analysisDCT  = dsp.NewDCT4(analysisBands, 1)
	synthesisDCT = dsp.NewDCT4(synthesisBands, 1.0/32)
	halfDCT      = dsp.NewDCT4(synthesisBands/2, 1.0/32)

	analysisRotation = func() (t [analysisBands]complex64) {
		for k := range t {
			s, c := math.Sincos(-3 * math.Pi / 128 * (float64(k) + 0.5))
			t[k] = complex(float32(c), float32(s))
		}
		return t
	}()

	// TS 26.410 turns the subbands before the smaller synthesis bank.
	halfRotation = func() (t [synthesisBands / 2]complex64) {
		for k := range t {
			s, c := math.Sincos(-math.Pi / 128 * (float64(k) + 0.5))
			t[k] = complex(float32(c), float32(s))
		}
		return t
	}()

	analysisWindow = func() (w [320]float32) {
		for i := range w {
			w[i] = float32(qmfWindow[2*i])
		}
		return w
	}()

	synthesisWindow = func() (w [640]float32) {
		for i := range w {
			w[i] = float32(qmfWindow[i])
		}
		return w
	}()
)

// analysisBank holds the last 320 input samples, the latest first. They start
// at pos in a ring that is held twice over, so that they lie in one piece.
type analysisBank struct {
	x   [640]float32
	pos int
}

type synthesisBank struct {
	v   [1280]float32 // a ring of the last ten transforms
	pos int
}

// qmfScratch is the workspace of the banks.
type qmfScratch struct {
	a, b [synthesisBands]float32
	work [synthesisBands / 2]complex64
}

// times and scaled are complex products written out in float32: Go computes
// complex64 products in float64, at several times the cost.
func times(a, b complex64) complex64 {
	return complex(real(a)*real(b)-imag(a)*imag(b), real(a)*imag(b)+imag(a)*real(b))
}

func scaled(a complex64, g float32) complex64 { return complex(real(a)*g, imag(a)*g) }

// analyse splits 32 samples into the lower half of a slot and clears the rest.
func (q *analysisBank) analyse(out *slot, in []float32, s *qmfScratch) {
	if q.pos == 0 {
		q.pos = len(q.x) / 2
	}
	q.pos -= analysisBands
	first := (*[analysisBands]float32)(q.x[q.pos:])
	second := (*[analysisBands]float32)(q.x[q.pos+len(q.x)/2:])
	for i, v := range (*[analysisBands]float32)(in) {
		k := (analysisBands - 1 - i) & (analysisBands - 1) // no bounds check
		first[k], second[k] = v, v
	}

	x := (*[320]float32)(q.x[q.pos:])
	w := &analysisWindow
	var u [64]float32
	for i := range u {
		u[i] = x[i]*w[i] + x[i+64]*w[i+64] + x[i+128]*w[i+128] + x[i+192]*w[i+192] + x[i+256]*w[i+256]
	}
	// X[k] = sum u[n] exp(i pi/32 (k+1/2)(n-1/4)) is a cosine and a sine
	// transform of 32 points, then a rotation. The sine transform is a cosine
	// transform of the reversed input with every other sign changed.
	for m := range analysisBands {
		s.a[m] = u[m] - u[63-m]
		s.b[31-m] = u[m] + u[63-m]
	}
	analysisDCT.Transform(s.a[:], s.a[:], s.work[:])
	analysisDCT.Transform(s.b[:], s.b[:], s.work[:])
	for k := 0; k < analysisBands; k += 2 {
		out[k] = times(complex(s.a[k], s.b[k]), analysisRotation[k])
		out[k+1] = times(complex(s.a[k+1], -s.b[k+1]), analysisRotation[k+1])
	}
	clear(out[analysisBands:])
}

// synthesise turns one slot into 64 samples.
func (q *synthesisBank) synthesise(out []float32, in *slot, s *qmfScratch) {
	for k := range synthesisBands {
		s.a[k] = real(in[k])
		s.b[63-k] = imag(in[k])
	}
	synthesisDCT.Transform(s.a[:], s.a[:], s.work[:])
	synthesisDCT.Transform(s.b[:], s.b[:], s.work[:])

	if q.pos == 0 {
		q.pos = len(q.v)
	}
	q.pos -= 128
	v := (*[128]float32)(q.v[q.pos:])
	for n := 0; n < synthesisBands; n += 2 {
		c0, s0, c1, s1 := s.a[n], s.b[n], s.a[n+1], s.b[n+1]
		v[n], v[127-n] = s0-c0, s0+c0
		v[n+1], v[126-n] = -s1-c1, -s1+c1
	}

	// The output is the sum of ten windowed blocks of the ring, two from
	// every other transform.
	var part [10]*[64]float32
	for i := range 5 {
		at := q.pos + 256*i
		part[2*i] = (*[64]float32)(q.v[at%len(q.v):])
		part[2*i+1] = (*[64]float32)(q.v[(at+192)%len(q.v):])
	}
	p0, p1, p2, p3, p4 := part[0], part[1], part[2], part[3], part[4]
	w := &synthesisWindow
	o := (*[synthesisBands]float32)(out)
	for k := range o {
		o[k] = p0[k]*w[k] + p1[k]*w[k+64] + p2[k]*w[k+128] + p3[k]*w[k+192] + p4[k]*w[k+256]
	}
	p0, p1, p2, p3, p4 = part[5], part[6], part[7], part[8], part[9]
	for k := range o {
		o[k] += p0[k]*w[k+320] + p1[k]*w[k+384] + p2[k]*w[k+448] + p3[k]*w[k+512] + p4[k]*w[k+576]
	}
}

// synthesiseHalf turns the lower 32 bands of a slot into 32 samples, for SBR
// whose output keeps the core's rate (4.6.18.4.3).
func (q *synthesisBank) synthesiseHalf(out []float32, in *slot, s *qmfScratch) {
	for k := range synthesisBands / 2 {
		v := times(in[k], halfRotation[k])
		s.a[k] = real(v)
		s.b[31-k] = imag(v)
	}
	halfDCT.Transform(s.a[:], s.a[:], s.work[:])
	halfDCT.Transform(s.b[:], s.b[:], s.work[:])

	if q.pos == 0 {
		q.pos = len(q.v) / 2
	}
	q.pos -= 64
	v := q.v[q.pos : q.pos+64]
	for n := range synthesisBands / 2 {
		c, sn := s.a[n], s.b[n]
		if n&1 != 0 {
			sn = -sn
		}
		v[n] = sn - c
		v[63-n] = sn + c
	}

	out = out[:synthesisBands/2]
	clear(out)
	for i := range 5 {
		for half := range 2 {
			at := (q.pos + 128*i + 96*half) % (len(q.v) / 2)
			part := q.v[at : at+32]
			w := analysisWindow[64*i+32*half:][:32]
			for k := range out {
				out[k] += part[k] * w[k]
			}
		}
	}
}
