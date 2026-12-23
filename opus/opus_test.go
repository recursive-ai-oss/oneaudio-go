package opus

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"os"
	"testing"

	"recursiveai.org/go/oneaudio/internal/oggtest"
)

func demo(t testing.TB, name string) ([][]byte, []uint32) {
	b, err := os.ReadFile("testdata/" + name + ".bit")
	if err != nil {
		t.Fatal(err)
	}
	return oggtest.DemoPackets(b)
}

func newTest(t testing.TB, channels int) *Decoder {
	d, err := NewDecoder(oggtest.OpusHead(channels, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The streams in testdata come from the encoder of the RFC 6716 reference
// code. After every packet the range decoder must end where the encoder did.
// SILK is defined in integers, so there the samples must match the reference
// decoder's too, concealed ones included.
func TestReferenceStreams(t *testing.T) {
	for _, c := range []struct {
		name     string
		channels int
		sum      string // SHA-256 of the reference decoder's 16-bit output
	}{
		{"nb", 1, "481182700e7d19bfb65bee5cd0a92f18e698b0f73abe5177bf1dfaab902bf2e8"},
		{"mb_loss", 1, "d5ac20ddd38d1412587a41d05db27a935b855cf439cf8eea6cc3761dbb1817d8"},
		{"wbs", 2, "26af7ca97a2a9e24b72d66e0580a24faa3cef21c0a2379ced61501a31b2d99c8"},
		{"wbs_loss", 2, "222350302490fbfdddb45762afc5e20270a622d494fd3b14e06c25321279b518"},
		{"fbh", 2, ""},
		{"celt25", 2, ""},
		{"mix", 2, ""},
	} {
		packets, ranges := demo(t, c.name)
		d := newTest(t, c.channels)
		pcm := make([]float32, d.MaxFrames()*c.channels)
		var out []byte
		var energy float64
		for i, p := range packets {
			n, err := d.Decode(p, pcm)
			if err != nil {
				t.Fatalf("%s packet %d: %v", c.name, i, err)
			}
			if len(p) > 1 && d.streams[0].finalRange != ranges[i] {
				t.Fatalf("%s packet %d: final range %08x, want %08x", c.name, i, d.streams[0].finalRange, ranges[i])
			}
			for _, v := range pcm[:n*c.channels] {
				energy += float64(v) * float64(v)
				s := max(-32768, min(32767, math.RoundToEven(float64(v)*32768)))
				out = binary.LittleEndian.AppendUint16(out, uint16(int16(s)))
			}
		}
		if rms := math.Sqrt(energy / float64(len(out)/2)); !(rms > 0.02 && rms < 1) {
			t.Errorf("%s: RMS %v", c.name, rms)
		}
		if sum := sha256.Sum256(out); c.sum != "" && hex.EncodeToString(sum[:]) != c.sum {
			t.Errorf("%s: samples differ from the reference decoder's", c.name)
		}
	}
}

func TestConcealment(t *testing.T) {
	for _, name := range []string{"nb", "wbs", "fbh", "celt25", "mix"} {
		packets, _ := demo(t, name)
		d := newTest(t, 2)
		pcm := make([]float32, d.MaxFrames()*2)
		if n, err := d.Decode(nil, pcm); err != nil || n != 960 {
			t.Fatalf("%s: concealment before any packet: %d, %v", name, n, err)
		}
		for _, v := range pcm[:1920] {
			if v != 0 {
				t.Fatalf("%s: concealment before any packet is not silent", name)
			}
		}
		want := 0
		for _, p := range packets[:10] {
			if want, _ = d.Decode(p, pcm); want == 0 {
				t.Fatalf("%s: no audio", name)
			}
		}
		for i := range 30 {
			n, err := d.Decode(nil, pcm)
			if err != nil || n != want {
				t.Fatalf("%s loss %d: %d, %v, want %d", name, i, n, err, want)
			}
			for _, v := range pcm[:2*n] {
				if !(v >= -2 && v <= 2) {
					t.Fatalf("%s loss %d: sample %v", name, i, v)
				}
			}
		}
	}
}

func TestPacketRules(t *testing.T) {
	d := newTest(t, 2)
	pcm := make([]float32, d.MaxFrames()*2)
	for name, p := range map[string][]byte{
		"code 1 of odd length":       {0xf9, 1, 2, 3},
		"code 2 cut short":           {0xfa},
		"code 2 frame past the end":  {0xfa, 9, 1},
		"code 3 without a count":     {0xfb},
		"code 3 of no frames":        {0xfb, 0},
		"more than 120 ms":           {0x1b, 3, 0, 0, 0},
		"padding past the end":       {0xfb, 0x41, 200},
		"endless padding":            {0xfb, 0x41, 255, 255, 255},
		"frame over 1275 bytes":      append([]byte{0xf8}, make([]byte, 1276)...),
		"constant size not dividing": {0xfb, 3, 1, 2},
	} {
		if n, err := d.Decode(p, pcm); !errors.Is(err, ErrFormat) || n != 0 {
			t.Errorf("%s: %d, %v", name, n, err)
		}
	}
	// 120 ms in 48 frames of 2.5 ms, the most a packet holds.
	if n, err := d.Decode([]byte{0xe3, 48}, pcm); err != nil || n != 5760 {
		t.Errorf("48 empty frames: %d, %v", n, err)
	}
	if _, err := d.Decode([]byte{0xe3, 48}, pcm[:100]); err != io.ErrShortBuffer {
		t.Errorf("short buffer: %v", err)
	}
}

func TestHead(t *testing.T) {
	family1 := func(channels, streams, coupled byte, mapping ...byte) []byte {
		h := oggtest.OpusHead(1, 312, -256)
		h[9], h[18] = channels, 1
		return append(append(h, streams, coupled), mapping...)
	}
	h, err := ParseHead(family1(6, 4, 2, 0, 4, 1, 2, 3, 5))
	if err != nil || h.Channels != 6 || h.Streams != 4 || h.Coupled != 2 || h.PreSkip != 312 || h.OutputGain != -256 {
		t.Fatalf("%+v, %v", h, err)
	}
	for name, c := range map[string]struct {
		b    []byte
		kind error
	}{
		"short":         {[]byte("OpusHead"), ErrFormat},
		"no channels":   {oggtest.OpusHead(0, 0, 0), ErrFormat},
		"family 0 of 3": {oggtest.OpusHead(3, 0, 0), ErrFormat},
		"nine channels": {family1(9, 9, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8), ErrFormat},
		"no streams":    {family1(1, 0, 0, 0), ErrFormat},
		"too coupled":   {family1(2, 1, 2, 0, 1), ErrFormat},
		"too many":      {family1(2, 200, 100, 0, 1), ErrFormat},
		"bad mapping":   {family1(2, 1, 0, 0, 1), ErrFormat},
		"short mapping": {family1(6, 4, 2, 0), ErrFormat},
		"family 255":    {append(oggtest.OpusHead(1, 0, 0)[:18], 255, 1, 0, 0), errors.ErrUnsupported},
		"version 16":    {append([]byte("OpusHead\x10"), oggtest.OpusHead(1, 0, 0)[9:]...), errors.ErrUnsupported},
	} {
		if _, err := NewDecoder(c.b); !errors.Is(err, c.kind) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// selfDelimited rewrites a one-frame packet in the framing of RFC 6716
// appendix B.
func selfDelimited(p []byte) []byte {
	n := len(p) - 1
	b := []byte{p[0]}
	if n < 252 {
		b = append(b, byte(n))
	} else {
		first := 252 + n&3
		b = append(b, byte(first), byte((n-first)/4))
	}
	return append(b, p[1:]...)
}

// Each channel of a multistream packet must be the stream it maps to, in WAVE
// order.
func TestMultistream(t *testing.T) {
	stereo, _ := demo(t, "fbh") // 10 ms packets
	if stereo[0][0]&3 != 0 {
		t.Fatal("test stream has more than one frame per packet")
	}
	// Three channels in Vorbis order, left, centre, right: left and right
	// from the coupled stream, the centre silent.
	h := oggtest.OpusHead(1, 0, 0)
	h[9], h[18] = 3, 1
	h = append(h, 2, 1, 0, 255, 1)
	d, err := NewDecoder(h)
	if err != nil {
		t.Fatal(err)
	}
	ref := newTest(t, 2)
	pcm := make([]float32, 3*5760)
	want := make([]float32, 2*5760)
	for _, p := range stereo[:20] {
		both := append(selfDelimited(p), p...)
		n, err := d.Decode(both, pcm)
		if err != nil {
			t.Fatal(err)
		}
		if m, _ := ref.Decode(p, want); m != n {
			t.Fatalf("%d frames, want %d", n, m)
		}
		for i := range n {
			// WAVE order is left, right, centre.
			if pcm[3*i] != want[2*i] || pcm[3*i+1] != want[2*i+1] || pcm[3*i+2] != 0 {
				t.Fatalf("frame %d: %v, want %v", i, pcm[3*i:3*i+3], want[2*i:2*i+2])
			}
		}
	}
}

func TestNoAllocations(t *testing.T) {
	for _, name := range []string{"nb", "wbs", "fbh", "celt25", "mix"} {
		packets, _ := demo(t, name)
		d := newTest(t, 2)
		pcm := make([]float32, d.MaxFrames()*2)
		i := 0
		n := testing.AllocsPerRun(100, func() {
			p := packets[i%len(packets)]
			if i%7 == 6 {
				p = nil
			}
			if _, err := d.Decode(p, pcm); err != nil {
				t.Fatal(err)
			}
			i++
		})
		if n != 0 {
			t.Errorf("%s: %v allocations per packet", name, n)
		}
	}
}

func FuzzDecoder(f *testing.F) {
	for _, name := range []string{"nb", "mb_loss", "wbs", "fbh", "celt25", "mix"} {
		packets, _ := demo(f, name)
		var seed []byte
		for _, p := range packets[:6] {
			seed = binary.BigEndian.AppendUint16(seed, uint16(len(p)))
			seed = append(seed, p...)
		}
		f.Add(byte(1), seed)
	}
	f.Add(byte(0), []byte{0, 1, 0xfc, 0, 0, 0, 3, 0x0b, 0xff, 0xff})
	f.Fuzz(func(t *testing.T, kind byte, data []byte) {
		h := oggtest.OpusHead(1+int(kind&1), 0, 0)
		if kind&2 != 0 {
			h[9], h[18] = 6, 1
			h = append(h, 4, 2, 0, 4, 1, 2, 3, 5)
		}
		d, err := NewDecoder(h)
		if err != nil {
			t.Fatal(err)
		}
		pcm := make([]float32, d.MaxFrames()*d.Format().Channels)
		for len(data) >= 2 {
			n := min(int(binary.BigEndian.Uint16(data)), len(data)-2)
			frames, err := d.Decode(data[2:2+n], pcm)
			data = data[2+n:]
			if err != nil && !errors.Is(err, ErrFormat) {
				t.Fatal(err)
			}
			for _, v := range pcm[:frames*d.Format().Channels] {
				if v != v {
					t.Fatal("NaN")
				}
			}
		}
	})
}

func FuzzHead(f *testing.F) {
	f.Add(oggtest.OpusHead(2, 312, 100))
	f.Fuzz(func(t *testing.T, b []byte) {
		if d, err := NewDecoder(b); err == nil {
			d.Decode(nil, make([]float32, 960*d.Format().Channels))
		}
	})
}

// The fast exponential must give the float32 that math.Exp2 does.
func TestExp2(t *testing.T) {
	for i := range 200_000 {
		x := float64(float32(-160 + float64(i)*(192.0/200_000)))
		if a, b := float32(exp2(x)), float32(math.Exp2(x)); a != b {
			t.Fatalf("exp2(%v) = %v, want %v", x, a, b)
		}
	}
}

// The table behind tellFrac gives what the squaring of RFC 6716 4.1.6 gives,
// for every 16-bit range.
func TestTellFrac(t *testing.T) {
	for r := uint32(1 << 15); r < 1<<16; r++ {
		d := rangeDecoder{rng: r, total: 100}
		if got, want := d.tellFrac(), 100<<bitRes-(16<<bitRes+log2Eighths(r)); got != want {
			t.Fatalf("range %d: %d, want %d", r, got, want)
		}
	}
}

// The prime factor FFT of the inverse MDCT agrees with the transform taken
// term by term, at all four block sizes.
func TestInverseFFT(t *testing.T) {
	for _, m := range mdcts {
		n := m.m / 2
		var x, placed, bins [fftRoom]cpx
		for i := range n {
			x[i] = cpx{float32(i*37%101) - 50, float32(i*53%97) - 48}
			placed[m.in[i]] = x[i]
		}
		m.inverseFFT(&bins, &placed)
		for k := range n {
			var re, im float64
			for i := range n {
				s, c := math.Sincos(2 * math.Pi * float64(i*k%n) / float64(n))
				re += float64(x[i].r)*c - float64(x[i].i)*s
				im += float64(x[i].r)*s + float64(x[i].i)*c
			}
			got := bins[m.out[k]]
			if math.Abs(float64(got.r)-re) > 0.05 || math.Abs(float64(got.i)-im) > 0.05 {
				t.Fatalf("%d points, bin %d: %v, want %v %v", n, k, got, re, im)
			}
		}
	}
}

// The pulse vectors are those of the procedure of RFC 6716 4.3.4.2, taken one
// position at a time.
func TestDecodeVector(t *testing.T) {
	u := func(n, k int) uint64 { return uint64(pvqU[n][k]) }
	buf := make([]byte, 64)
	for seed := range 20000 {
		for i := range buf {
			buf[i] = byte((seed*31 + i*97) * (seed + 13) >> 3)
		}
		n, k := 2+seed%23, 1+seed%37
		if u(n, k)+u(n, k+1) > math.MaxUint32 {
			continue
		}
		var d, ref rangeDecoder
		d.init(buf)
		ref.init(buf)
		var got, want [32]float32
		yy := decodeVector(&d, got[:n], k)
		i := uint64(ref.uint(uint32(u(n, k) + u(n, k+1))))
		sum := int32(0)
		for j := range n {
			m, sign, from := n-j, 1, k
			if i >= u(m, k+1) {
				sign, i = -1, i-u(m, k+1)
			}
			if m == 1 {
				want[j] = float32(sign * k)
				sum += int32(k * k)
				break
			}
			for u(m, k) > i {
				k--
			}
			i -= u(m, k)
			want[j] = float32(sign * (from - k))
			sum += int32((from - k) * (from - k))
		}
		if got != want || yy != sum || d.val != ref.val || d.rng != ref.rng {
			t.Fatalf("seed %d, n %d: %v (%d), want %v (%d)", seed, n, got[:n], yy, want[:n], sum)
		}
	}
}

// The rotation of stride 1, which takes two steps at once, agrees with the
// steps of RFC 6716 4.3.4.3 taken singly.
func TestRotate(t *testing.T) {
	for n := 3; n < 40; n++ {
		var x [40]float32
		for i := range x {
			x[i] = float32(i%17) - 8
		}
		y := x
		c, s := float32(0.8), float32(0.6)
		rotate(x[:n], 1, c, s)
		for i := 0; i < n-1; i++ {
			a, b := y[i], y[i+1]
			y[i+1] = c*b + s*a
			y[i] = c*a - s*b
		}
		for i := n - 3; i >= 0; i-- {
			a, b := y[i], y[i+1]
			y[i+1] = c*b + s*a
			y[i] = c*a - s*b
		}
		for i := range x {
			if math.Abs(float64(x[i]-y[i])) > 1e-4 {
				t.Fatal(n, i, x[i], y[i])
			}
		}
	}
}

// The shortcuts of decodeShell must read the same symbols as splitting every
// part in turn, down to the empty ones (RFC 6716 4.2.7.8.3).
func TestDecodeShell(t *testing.T) {
	var split func(d *rangeDecoder, out []int32, level, total int)
	split = func(d *rangeDecoder, out []int32, level, total int) {
		first := 0
		if total > 0 {
			first = d.icdf(shellTables[level][silkShellCodeTableOffsets[total]:], 8)
		}
		if level == 0 {
			out[0], out[1] = int32(first), int32(total-first)
			return
		}
		split(d, out[:len(out)/2], level-1, first)
		split(d, out[len(out)/2:], level-1, total-first)
	}
	data := make([]byte, 64)
	seed := uint32(1)
	for round := range 2000 {
		for i := range data {
			seed = lcgRand(seed)
			data[i] = byte(seed >> 24)
		}
		total := 1 + round%16
		var a, b rangeDecoder
		a.init(data)
		b.init(data)
		var got, want [16]int32
		used := decodeShell(&a, &got, total)
		split(&b, want[:], 3, total)
		var holds uint32
		for i, v := range want {
			if v != 0 {
				holds |= 1 << i
			}
		}
		if got != want || used != holds || a.rng != b.rng || a.val != b.val || a.off != b.off {
			t.Fatalf("total %d: %v, used %#x, want %v", total, got, used, want)
		}
	}
}
