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

// analysisBank holds the last 320 input samples, the latest first.
type analysisBank struct{ x [320]float32 }

type synthesisBank struct {
	v   [1280]float32 // a ring of the last ten transforms
	pos int
}

// qmfScratch is the workspace of the banks.
type qmfScratch struct {
	a, b [synthesisBands]float32
	work [synthesisBands / 2]complex64
}

// analyse splits 32 samples into the lower half of a slot and clears the rest.
func (q *analysisBank) analyse(out *slot, in []float32, s *qmfScratch) {
	copy(q.x[32:], q.x[:len(q.x)-32])
	for i, v := range in[:32] {
		q.x[31-i] = v
	}
	var u [64]float32
	for i := range u {
		sum := float32(0)
		for j := i; j < len(q.x); j += 64 {
			sum += q.x[j] * analysisWindow[j]
		}
		u[i] = sum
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
	for k := range analysisBands {
		im := s.b[k]
		if k&1 != 0 {
			im = -im
		}
		out[k] = complex(s.a[k], im) * analysisRotation[k]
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
	v := q.v[q.pos : q.pos+128]
	for n := range synthesisBands {
		c, sn := s.a[n], s.b[n]
		if n&1 != 0 {
			sn = -sn
		}
		v[n] = sn - c
		v[127-n] = sn + c
	}

	out = out[:synthesisBands]
	clear(out)
	for i := range 5 {
		for half := range 2 {
			at := (q.pos + 256*i + 192*half) % len(q.v)
			part := q.v[at : at+64]
			w := synthesisWindow[128*i+64*half:][:64]
			for k := range out {
				out[k] += part[k] * w[k]
			}
		}
	}
}

// synthesiseHalf turns the lower 32 bands of a slot into 32 samples, for SBR
// whose output keeps the core's rate (4.6.18.4.3).
func (q *synthesisBank) synthesiseHalf(out []float32, in *slot, s *qmfScratch) {
	for k := range synthesisBands / 2 {
		v := in[k] * halfRotation[k]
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
