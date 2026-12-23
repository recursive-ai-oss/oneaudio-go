package mp3

import "math"

// The hybrid filterbank of ISO/IEC 11172-3 2.4.3.4: alias reduction, an IMDCT
// per subband with overlap-add, and the 32-band polyphase synthesis filter.

//go:generate go run gen.go

const (
	subbands = 32
	slots    = 18 // time samples per subband and granule
)

var (
	aliasCS, aliasCA [8]float32
	// longWindows holds the window of each block type (that of type 2 is
	// unused), as it is for even subbands and with every other sample negated
	// for odd ones, which undoes the frequency inversion of the polyphase
	// filter bank. shortWindow is that of the short blocks.
	longWindows [4][2][36]float32
	shortWindow [12]float32
	// synthTaps holds the window of the polyphase filter as output j takes it,
	// together with output 32-j: for each of the eight pairs of slots the
	// coefficients D[64i+j], D[64i+32+j], D[64i+32-j] and D[64i+64-j].
	// synthEnds holds those of outputs 0 and 16, which have no partner.
	synthTaps [16][8][4]float32
	synthEnds [8][3]float32 // D[64i], D[64i+32] and D[64i+48]
)

func init() {
	for i, c := range aliasCoefficients {
		aliasCS[i] = float32(1 / math.Sqrt(1+c*c))
		aliasCA[i] = float32(c / math.Sqrt(1+c*c))
	}
	sine := func(i, n int) float32 { return float32(math.Sin(math.Pi / float64(n) * (float64(i) + 0.5))) }
	for i := range 36 {
		var w [4]float32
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
		for t, v := range w {
			longWindows[t][0][i] = v
			longWindows[t][1][i] = v * float32(1-2*(i&1))
		}
	}
	for i := range shortWindow {
		shortWindow[i] = sine(i, 12)
	}
	d := func(i int) float32 { return float32(synthWindow[i]) / 65536 }
	for i := range 8 {
		for j := 1; j < 16; j++ {
			synthTaps[j][i] = [4]float32{d(64*i + j), d(64*i + 32 + j), d(64*i + 32 - j), d(64*i + 64 - j)}
		}
		synthEnds[i] = [3]float32{d(64 * i), d(64*i + 32), d(64*i + 48)}
	}
}

// synthState is what the filterbank of one channel carries from granule to
// granule.
type synthState struct {
	// overlap is the second half of each subband's last transform, its sign
	// already set for the slot it is added into.
	overlap [subbands][slots]float32
	// history holds the transformed subband samples of the last 16 slots, the
	// even and the odd slots apart: for each of the 32 values, the last eight,
	// the newest at pos, written twice so that they lie in one piece.
	history [2][subbands][16]float32
	pos     [2]int
	parity  int // of the slot to come
}

// antialias runs the butterflies of the subband edges below end.
func antialias(xr *[granuleLines]float32, end int) {
	for edge := slots; edge < min(end, granuleLines); edge += slots {
		a := (*[16]float32)(xr[edge-8:])
		for i := range 8 {
			lo, hi := a[7-i], a[8+i]
			a[7-i] = lo*aliasCS[i] - hi*aliasCA[i]
			a[8+i] = hi*aliasCS[i] + lo*aliasCA[i]
		}
	}
}

// granule is the subband samples of one granule, slot by slot.
type granule = [slots][subbands]float32

// long turns the 18 lines of subband sb into 18 samples through the 36 point
// IMDCT: of its outputs, n < 9 are u[n+9], the next 18 are -u[26-n] and the
// rest -u[n-27], u being the cosine transform of the lines.
func long(out *granule, sb int, overlap, lines *[slots]float32, w *[36]float32) {
	var u [slots]float32
	dct18(&u, lines)
	sb &= subbands - 1
	for i := range 9 {
		out[i][sb] = overlap[i] + u[9+i]*w[i]
		out[9+i][sb] = overlap[9+i] - u[17-i]*w[9+i]
		overlap[i] = -u[8-i] * w[18+i]
		overlap[9+i] = -u[i] * w[27+i]
	}
}

// short does the same for the three short blocks of a subband, whose lines are
// interleaved: 12 point IMDCTs, overlapped by half.
func short(out *granule, sb int, overlap, lines *[slots]float32) {
	var y [36]float32
	for w := range 3 {
		var u [6]float32
		dct6(&u, lines, w)
		at := (*[12]float32)(y[6+6*w:])
		for i := range 3 {
			at[i] += u[3+i] * shortWindow[i]
			at[3+i] -= u[5-i] * shortWindow[3+i]
			at[6+i] -= u[2-i] * shortWindow[6+i]
			at[9+i] -= u[i] * shortWindow[9+i]
		}
	}
	// The odd samples of odd subbands change sign.
	if sb&1 != 0 {
		for i := 1; i < len(y); i += 2 {
			y[i] = -y[i]
		}
	}
	for i := range slots {
		out[i][sb&(subbands-1)] = overlap[i] + y[i]
		overlap[i] = y[slots+i]
	}
}

// The rotations of dct6 before and after its transform of three points.
var dct6Pre, dct6Post = func() (pre, post [3][2]float32) {
	for n := range pre {
		s, c := math.Sincos(math.Pi * (float64(n) + 0.25) / 6)
		pre[n] = [2]float32{float32(c), float32(s)}
		s, c = math.Sincos(math.Pi * float64(n) / 6)
		post[n] = [2]float32{float32(c), float32(s)}
	}
	return pre, post
}()

// dct6 is X[n] = sum x[k] cos(pi (2n+1) (2k+1) / 24) of the values
// x[k] = lines[3k+w].
func dct6(out *[6]float32, lines *[slots]float32, w int) {
	var r, i [3]float32
	for n := range r {
		a, b := lines[6*n+w], lines[15-6*n+w]
		c, s := dct6Pre[n][0], dct6Pre[n][1]
		r[n], i[n] = a*c+b*s, b*c-a*s
	}
	const half3 = 0.8660254037844386
	sr, si := r[1]+r[2], i[1]+i[2]
	ur, ui := (r[1]-r[2])*half3, (i[1]-i[2])*half3
	tr, ti := r[0]-0.5*sr, i[0]-0.5*si
	zr := [3]float32{r[0] + sr, tr + ui, tr - ui}
	zi := [3]float32{i[0] + si, ti - ur, ti + ur}
	for k := range zr {
		c, s := dct6Post[k][0], dct6Post[k][1]
		out[2*k] = zr[k]*c + zi[k]*s
		out[5-2*k] = zr[k]*s - zi[k]*c
	}
}

// hybrid turns the lines of one granule into 576 samples in out.
func (s *synthState) hybrid(h Header, c *channelInfo, xr *[granuleLines]float32, out []float32) {
	// The subbands above the last line that is not zero only play out what is
	// left from the last granule.
	lines := granuleLines
	for lines > 0 && xr[lines-1] == 0 {
		lines--
	}
	longEnd := subbands
	if c.blockType == 2 {
		longEnd = 0
		if c.mixed {
			longEnd = 2
			if h.SampleRate == 8000 {
				longEnd = 4
			}
		}
	} else if lines > 0 {
		// Mixed blocks have no butterflies; all other long blocks have all.
		// They carry lines up to eight places over an edge.
		antialias(xr, lines+8)
		lines = min(lines+8, granuleLines)
	}
	used := (lines + slots - 1) / slots
	var sub granule
	for sb := range used {
		overlap, in := &s.overlap[sb&(subbands-1)], (*[slots]float32)(xr[sb*slots:])
		if sb < longEnd {
			window := c.blockType
			if c.mixed && sb < 4 && (sb < 2 || h.SampleRate == 8000) {
				window = 0
			}
			long(&sub, sb, overlap, in, &longWindows[window&3][sb&1])
		} else {
			short(&sub, sb, overlap, in)
		}
	}
	for sb := used; sb < subbands; sb++ {
		overlap := &s.overlap[sb]
		for t, v := range overlap {
			sub[t][sb] = v
		}
		*overlap = [slots]float32{}
	}
	for t := range slots {
		s.polyphase(&sub[t], (*[subbands]float32)(out[t*subbands:]))
	}
}

// polyphase is the synthesis subband filter, ISO/IEC 11172-3 figure A.2: one
// sample of each subband in, 32 samples of audio out.
//
// The figure's vector V[i] = sum in[k] cos((16+i)(2k+1) pi/64), 0 <= i < 64,
// is by the symmetries of the cosine the 32 point DCT X of the samples:
// X[16+i] for i < 16, zero at 16, -X[48-i] up to 47 and -X[i-48] above. Only X
// is kept. The output j is the sum over the eight pairs of slots of
// V[j] D[64i+j] of the newer and V[32+j] D[64i+32+j] of the older, and outputs
// j and 32-j read the same two values of X.
func (s *synthState) polyphase(in, out *[subbands]float32) {
	var x [subbands]float32
	dct32(&x, in)

	p := s.parity & 1
	s.parity = p ^ 1
	at := (s.pos[p] - 1) & 7
	s.pos[p] = at
	for k, v := range x {
		h := &s.history[p][k]
		h[at], h[at+8] = v, v
	}

	newer, older := &s.history[p], &s.history[p^1]
	before := s.pos[p^1] & 7
	for j := 1; j < 16; j++ {
		a := (*[8]float32)(newer[(16+j)&31][at:])
		b := (*[8]float32)(older[(16-j)&31][before:])
		w := &synthTaps[j&15]
		var low0, low1, high0, high1 float32
		low0 += a[0]*w[0][0] - b[0]*w[0][1]
		high0 -= a[0]*w[0][2] + b[0]*w[0][3]
		low1 += a[1]*w[1][0] - b[1]*w[1][1]
		high1 -= a[1]*w[1][2] + b[1]*w[1][3]
		low0 += a[2]*w[2][0] - b[2]*w[2][1]
		high0 -= a[2]*w[2][2] + b[2]*w[2][3]
		low1 += a[3]*w[3][0] - b[3]*w[3][1]
		high1 -= a[3]*w[3][2] + b[3]*w[3][3]
		low0 += a[4]*w[4][0] - b[4]*w[4][1]
		high0 -= a[4]*w[4][2] + b[4]*w[4][3]
		low1 += a[5]*w[5][0] - b[5]*w[5][1]
		high1 -= a[5]*w[5][2] + b[5]*w[5][3]
		low0 += a[6]*w[6][0] - b[6]*w[6][1]
		high0 -= a[6]*w[6][2] + b[6]*w[6][3]
		low1 += a[7]*w[7][0] - b[7]*w[7][1]
		high1 -= a[7]*w[7][2] + b[7]*w[7][3]
		out[j&31], out[(32-j)&31] = low0+low1, high0+high1
	}
	a := (*[8]float32)(newer[16][at:])
	b := (*[8]float32)(older[16][before:])
	c := (*[8]float32)(older[0][before:])
	var first, middle float32
	for i, t := range &synthEnds {
		first += a[i]*t[0] - b[i]*t[1]
		middle -= c[i] * t[2]
	}
	out[0], out[16] = first, middle
}
