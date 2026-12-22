package mp3

import "math"

// The hybrid filterbank of ISO/IEC 11172-3 2.4.3.4: alias reduction, an IMDCT
// per subband with overlap-add, and the 32-band polyphase synthesis filter.

const (
	subbands = 32
	slots    = 18 // time samples per subband and granule
)

var (
	aliasCS, aliasCA [8]float32
	// imdctLong holds the windowed cosines of the long transform for each of
	// the four block types (that of type 2 is unused).
	imdctLong  [4][36][18]float32
	imdctShort [12][6]float32
	windowD    [512]float32
	dctTwiddle [63]float32 // for lengths 32, 16, 8, 4 and 2, one after another
)

func init() {
	for i, c := range aliasCoefficients {
		aliasCS[i] = float32(1 / math.Sqrt(1+c*c))
		aliasCA[i] = float32(c / math.Sqrt(1+c*c))
	}
	sine := func(i, n int) float64 { return math.Sin(math.Pi / float64(n) * (float64(i) + 0.5)) }
	for i := range 36 {
		var w [4]float64
		w[0] = sine(i, 36)
		switch { // the start window, and the stop window as its mirror image
		case i < 18:
			w[1] = sine(i, 36)
		case i < 24:
			w[1] = 1
		case i < 30:
			w[1] = sine(i-18, 12)
		}
		switch {
		case i >= 18:
			w[3] = sine(i, 36)
		case i >= 12:
			w[3] = 1
		case i >= 6:
			w[3] = sine(i-6, 12)
		}
		for k := range 18 {
			c := math.Cos(math.Pi / 72 * float64((2*i+1+18)*(2*k+1)))
			for t := range 4 {
				imdctLong[t][i][k] = float32(w[t] * c)
			}
		}
	}
	for i := range 12 {
		for k := range 6 {
			imdctShort[i][k] = float32(sine(i, 12) * math.Cos(math.Pi/24*float64((2*i+1+6)*(2*k+1))))
		}
	}
	for i, v := range synthWindow {
		windowD[i] = float32(v) / 65536
	}
	at := 0
	for n := 32; n > 1; n /= 2 {
		for k := range n / 2 {
			dctTwiddle[at] = float32(0.5 / math.Cos(math.Pi*float64(2*k+1)/float64(2*n)))
			at++
		}
	}
}

// dct replaces x by X[m] = sum x[k] cos(pi m (2k+1) / 2n), for n = len(x) a
// power of two up to 32, with tw the twiddle factors from that length on.
func dct(x, tmp, tw []float32) {
	n := len(x)
	if n == 1 {
		return
	}
	h := n / 2
	for k := range h {
		a, b := x[k], x[n-1-k]
		tmp[k], tmp[h+k] = a+b, (a-b)*tw[k]
	}
	dct(tmp[:h], x[:h], tw[h:])
	dct(tmp[h:n], x[h:], tw[h:])
	for m := range h - 1 {
		x[2*m], x[2*m+1] = tmp[m], tmp[h+m]+tmp[h+m+1]
	}
	x[n-2], x[n-1] = tmp[h-1], tmp[n-1]
}

// synthState is what the filterbank of one channel carries from granule to
// granule.
type synthState struct {
	overlap [subbands][slots]float32
	v       [1024]float32 // a ring of 16 blocks of 64
	offset  int
}

func antialias(xr *[granuleLines]float32) {
	for edge := slots; edge < granuleLines; edge += slots {
		for i := range 8 {
			lo, hi := xr[edge-1-i], xr[edge+i]
			xr[edge-1-i] = lo*aliasCS[i] - hi*aliasCA[i]
			xr[edge+i] = hi*aliasCS[i] + lo*aliasCA[i]
		}
	}
}

// hybrid turns the lines of one granule into 576 samples in out.
func (s *synthState) hybrid(h Header, c *channelInfo, xr *[granuleLines]float32, out []float32) {
	long := subbands
	if c.blockType == 2 {
		long = 0
		if c.mixed {
			long = 2
			if h.SampleRate == 8000 {
				long = 4
			}
		}
	} else {
		// Mixed blocks have no butterflies; all other long blocks have all.
		antialias(xr)
	}
	var sub [slots][subbands]float32
	for sb := range subbands {
		in := (*[slots]float32)(xr[sb*slots:])
		var y [36]float32
		if sb < long {
			window := c.blockType
			if c.mixed && sb < 4 && (sb < 2 || h.SampleRate == 8000) {
				window = 0
			}
			for i := range y {
				var sum float32
				for k, v := range in {
					sum += v * imdctLong[window][i][k]
				}
				y[i] = sum
			}
		} else {
			for w := range 3 {
				for i := range 12 {
					var sum float32
					for k := range 6 {
						sum += in[3*k+w] * imdctShort[i][k]
					}
					y[6+6*w+i] += sum
				}
			}
		}
		for t := range slots {
			v := y[t] + s.overlap[sb][t]
			s.overlap[sb][t] = y[slots+t]
			// Undo the frequency inversion of the polyphase filter bank.
			if sb&t&1 != 0 {
				v = -v
			}
			sub[t][sb] = v
		}
	}
	for t := range slots {
		s.polyphase(&sub[t], (*[subbands]float32)(out[t*subbands:]))
	}
}

// polyphase is the synthesis subband filter, ISO/IEC 11172-3 figure A.2: one
// sample of each subband in, 32 samples of audio out.
func (s *synthState) polyphase(in, out *[subbands]float32) {
	// V[i] = sum in[k] cos((16+i)(2k+1) pi/64), 0 <= i < 64, which the
	// symmetries of the cosine give from a 32-point DCT.
	var x, tmp [subbands]float32
	x = *in
	dct(x[:], tmp[:], dctTwiddle[:])
	s.offset = (s.offset - 64) & 1023
	v := (*[64]float32)(s.v[s.offset:])
	for i := range 16 {
		v[i] = x[16+i]
		v[48+i] = -x[i]
	}
	v[16] = 0
	for i := 17; i < 48; i++ {
		v[i] = -x[48-i]
	}
	*out = [subbands]float32{}
	for i := range 8 {
		a := (*[subbands]float32)(s.v[(s.offset+128*i)&1023:])
		b := (*[subbands]float32)(s.v[(s.offset+128*i+96)&1023:])
		da := (*[subbands]float32)(windowD[64*i:])
		db := (*[subbands]float32)(windowD[64*i+32:])
		for j := range out {
			out[j] += a[j]*da[j] + b[j]*db[j]
		}
	}
}
