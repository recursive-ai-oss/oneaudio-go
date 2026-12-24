package aac

import (
	"bytes"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"recursiveai.org/go/oneaudio/internal/core"
)

// leaf writes the code of a value of a Huffman tree.
func (w *bitWriter) leaf(t huffTree, value int) *bitWriter {
	var find func(node int, code []int) []int
	find = func(node int, code []int) []int {
		for bit, next := range t[node] {
			path := append(append([]int(nil), code...), bit)
			if int(next) == value-64 {
				return path
			}
			if next >= 0 {
				if found := find(int(next), path); found != nil {
					return found
				}
			}
		}
		return nil
	}
	for _, b := range find(0, nil) {
		w.put(b, 1)
	}
	return w
}

var testHeader = sbrHeader{ampRes: 1, startFreq: 5, stopFreq: 5, freqScale: 2, alterScale: 1,
	noiseBands: 2, limiterBands: 2, limiterGains: 2, interpolFreq: 1, smoothing: 1}

// sbrPayload is the data of a fill element for a mono core at 24 kHz: a header
// if asked for, one flat envelope, and parametric stereo if asked for.
func sbrPayload(header, ps bool) []byte {
	var bands bandTables
	if !bands.build(&testHeader, 48000) {
		panic("no tables")
	}
	w := &bitWriter{}
	w.put(sbrExtension, 4)
	if header {
		w.put(1, 1).put(testHeader.ampRes, 1).put(testHeader.startFreq, 4).put(testHeader.stopFreq, 4)
		w.put(0, 3).put(0, 2).put(0, 2) // crossover, reserved, no extra fields
	} else {
		w.put(0, 1)
	}
	w.put(0, 1)                          // no reserved bits
	w.put(fixFix, 2).put(0, 2).put(1, 1) // one envelope, high resolution
	w.put(0, 1).put(0, 1)                // coded in frequency
	w.put(0, 2*bands.nNoise)             // no inverse filtering
	w.put(30, 7)                         // the first band's level
	for range bands.nHi - 1 {
		w.leaf(envLevel15F, 0)
	}
	w.put(10, 5)
	for range bands.nNoise - 1 {
		w.leaf(envLevel30F, 0)
	}
	w.put(0, 1) // no sinusoids
	if !ps {
		w.put(0, 1)
		return w.b
	}
	d := &bitWriter{}
	d.put(1, 1).put(1, 1).put(0, 3).put(1, 1).put(0, 3).put(0, 1) // header: 10 bands each
	d.put(0, 1).put(1, 2)                                         // one envelope
	d.put(0, 1)
	for range 10 {
		d.leaf(psIIDFreq, 0)
	}
	d.put(0, 1)
	for range 10 {
		d.leaf(psICCFreq, 1)
	}
	size := (2 + d.n + 7) / 8
	w.put(1, 1)
	if size < 15 {
		w.put(size, 4)
	} else {
		w.put(15, 4).put(size-15, 8)
	}
	w.put(psExtensionID, 2)
	for i := range d.n {
		w.put(int(d.b[i/8]>>(7-i%8)), 1)
	}
	w.put(0, 8*size-2-d.n)
	return w.b
}

// unit is a raw_data_block with one spectral line and the given fill data, one
// single channel element for each.
func unit(fills ...[]byte) []byte {
	w := &bitWriter{}
	for tag, fill := range fills {
		sce := oneLine(180)
		// The element after its identifier and tag, bit by bit.
		r := bitReader{data: sce}
		r.skip(7)
		w.put(elementSCE, 3).put(tag, 4)
		for range elementBits - 7 {
			w.put(r.read(1), 1)
		}
		if fill == nil {
			continue
		}
		w.put(elementFIL, 3)
		if n := len(fill); n < 15 {
			w.put(n, 4)
		} else {
			w.put(15, 4).put(n-14, 8)
		}
		for _, b := range fill {
			w.put(int(b), 8)
		}
	}
	w.put(elementEND, 3)
	return w.b
}

// elementBits is the length of the element in oneLine.
var elementBits = func() int {
	d, err := NewDecoder(mono48)
	if err != nil {
		panic(err)
	}
	r := &d.bits
	*r = bitReader{data: oneLine(180)}
	r.skip(3 + 4)
	if err := d.channelStream(&d.ch[0], false); err != nil {
		panic(err)
	}
	return r.pos
}()

// asc writes an AudioSpecificConfig for a mono core at 24 kHz: plain, or with
// SBR declared at the given output rate index.
func asc(sbrRate int) []byte {
	w := &bitWriter{}
	if sbrRate == 0 {
		w.put(objectLC, 5).put(6, 4).put(1, 4).put(0, 3)
	} else {
		w.put(objectSBR, 5).put(6, 4).put(1, 4).put(sbrRate, 4).put(objectLC, 5).put(0, 3)
	}
	return w.b
}

func TestSBRFormat(t *testing.T) {
	for name, test := range map[string]struct {
		config          []byte
		first           []byte
		rate, channels  int
		frames          int
		announced, more int // channels and rate before the first packet
		before, after   int // packets of pre-roll before and after it
	}{
		"explicit":              {asc(3), sbrPayload(true, false), 48000, 1, 2048, 1, 48000, 27, 9},
		"implicit":              {asc(0), sbrPayload(true, false), 48000, 1, 2048, 1, 24000, 27, 9},
		"parametric":            {asc(0), sbrPayload(true, true), 48000, 2, 2048, 1, 24000, 27, 24},
		"header comes later":    {asc(0), sbrPayload(false, false), 48000, 2, 2048, 1, 24000, 27, 27},
		"explicit, no SBR data": {asc(3), nil, 48000, 2, 2048, 1, 48000, 27, 24},
		"downsampled":           {asc(6), sbrPayload(true, false), 24000, 1, 1024, 1, 24000, 27, 9},
		"no SBR at all":         {asc(0), nil, 24000, 1, 1024, 1, 24000, 27, 1},
	} {
		d, err := NewDecoder(test.config)
		if err != nil {
			t.Fatal(name, err)
		}
		if f := d.Format(); f.SampleRate != test.more || f.Channels != test.announced {
			t.Error(name, "announces", f.SampleRate, f.Channels)
		}
		if d.MaxFrames() != 2048 {
			t.Error(name, "MaxFrames", d.MaxFrames())
		}
		if p := d.Preroll(); p.Packets != test.before {
			t.Error(name, "pre-roll before the first packet", p)
		}
		buf := make([]float32, 2*2048)
		short := buf[:test.frames*test.channels-1]
		if _, err := d.Decode(unit(test.first), short); err != io.ErrShortBuffer {
			t.Fatal(name, "short buffer:", err)
		}
		if f := d.Format(); f.SampleRate != test.rate || f.Channels != test.channels {
			t.Fatal(name, "format", f.SampleRate, f.Channels)
		}
		// Later packets and Reset do not change it.
		for _, fill := range [][]byte{test.first, nil, sbrPayload(true, true), sbrPayload(false, false)} {
			n, err := d.Decode(unit(fill), buf)
			if err != nil || n != test.frames {
				t.Fatal(name, n, err)
			}
			d.Reset()
			if f := d.Format(); f.SampleRate != test.rate || f.Channels != test.channels {
				t.Fatal(name, "format changed to", f.SampleRate, f.Channels)
			}
		}
		per := test.frames
		if per == 2048 && test.after == 1 {
			per = 1024
		}
		if p := d.Preroll(); p.Packets != test.after || p.Frames != test.after*per {
			t.Error(name, "pre-roll after the first packet", p)
		}
	}
}

// The high band appears once a header has been seen, and parametric stereo
// makes the channels differ.
func TestSBRBands(t *testing.T) {
	decode := func(fill []byte) []float32 {
		d, err := NewDecoder(asc(0))
		if err != nil {
			t.Fatal(err)
		}
		var out []float32
		buf := make([]float32, 2*2048)
		for range 6 {
			n, err := d.Decode(unit(fill), buf)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, buf[:n*d.Format().Channels]...)
		}
		return out
	}
	// The energy of the second difference weighs the high band.
	high := func(x []float32, stride int) (sum float64) {
		for i := len(x) / 2; i+2*stride < len(x); i += stride {
			v := float64(x[i] - 2*x[i+stride] + x[i+2*stride])
			sum += v * v
		}
		return sum
	}
	without, with := decode(sbrPayload(false, false)), decode(sbrPayload(true, false))
	// Without a header the channels are two, and equal.
	for i := 0; i < len(without); i += 2 {
		if without[i] != without[i+1] {
			t.Fatal("channels differ without parametric stereo")
		}
	}
	if a, b := high(without, 2), high(with, 1); b < 100*a {
		t.Error("no high band:", a, b)
	}
	stereo := decode(sbrPayload(true, true))
	differ := 0.0
	for i := len(stereo) / 2; i < len(stereo); i += 2 {
		differ += math.Abs(float64(stereo[i] - stereo[i+1]))
	}
	if differ == 0 {
		t.Error("parametric stereo gave equal channels")
	}
}

func TestDualMonoSBR(t *testing.T) {
	// Two single channel elements, from a program_config_element.
	w := &bitWriter{}
	w.put(objectLC, 5).put(6, 4).put(0, 4).put(0, 3)
	w.put(0, 4).put(1, 2).put(6, 4).put(2, 4).put(0, 4).put(0, 4).put(0, 2).put(0, 3).put(0, 4)
	w.put(0, 3).put(0, 1).put(0, 4).put(0, 1).put(1, 4)
	w.put(0, (8-w.n%8)%8).put(0, 8)
	d, err := NewDecoder(w.b)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]float32, 2*2048)
	if _, err := d.Decode(unit(sbrPayload(true, false), sbrPayload(true, false)), buf); !errors.Is(err, errors.ErrUnsupported) {
		t.Error("dual mono SBR:", err)
	}
	if n, err := d.Decode(unit(nil, nil), buf); err != nil || n != 1024 {
		t.Error("dual mono:", n, err)
	}
}

// Every header a stream can send gives tables that stay inside the 64 bands, or
// none.
func TestBandTables(t *testing.T) {
	built := 0
	for _, rate := range []int{16000, 22050, 24000, 32000, 44100, 48000, 64000, 88200, 96000} {
		for n := range 1 << 16 {
			h := sbrHeader{startFreq: n & 15, stopFreq: n >> 4 & 15, xover: n >> 8 & 7,
				freqScale: n >> 11 & 3, alterScale: n >> 13 & 1, noiseBands: n >> 14 & 3, limiterBands: n >> 8 & 3}
			var b bandTables
			if !b.build(&h, rate) {
				continue
			}
			var p patching
			if !p.build(&b, &h, rate) {
				continue
			}
			built++
			if b.top() > synthesisBands || b.crossover() > analysisBands || b.nNoise > maxNoiseBands {
				t.Fatalf("%d Hz %+v: %+v", rate, h, b)
			}
			for res := range 2 {
				table := b.table(res)
				for i := 1; i < len(table); i++ {
					if table[i] <= table[i-1] {
						t.Fatalf("%d Hz %+v: table %v", rate, h, table)
					}
				}
			}
			if p.limiter[0] != 0 || p.limiter[p.nLimiter] != b.top()-b.crossover() {
				t.Fatalf("%d Hz %+v: limiter %v", rate, h, p.limiter[:p.nLimiter+1])
			}
		}
	}
	if built == 0 {
		t.Fatal("no header gave tables")
	}
}

// Impossible grids are refused: too many envelopes, borders that cross, and a
// transient pointer beyond the envelopes.
func TestGrids(t *testing.T) {
	for name, bits := range map[string]*bitWriter{
		"eight envelopes": (&bitWriter{}).put(fixFix, 2).put(3, 2).put(0, 1),
		"seven variable":  (&bitWriter{}).put(varVar, 2).put(0, 4).put(3, 2).put(3, 2).put(0, 30),
		"borders cross":   (&bitWriter{}).put(fixVar, 2).put(0, 2).put(3, 2).put(63, 6).put(0, 8),
		"pointer":         (&bitWriter{}).put(varFix, 2).put(0, 2).put(1, 2).put(3, 2).put(3, 2).put(0, 8),
		"past the start":  (&bitWriter{}).put(varFix, 2).put(3, 2).put(3, 2).put(63, 6).put(0, 8),
	} {
		var g sbrGrid
		if g.read(&bitReader{data: bits.b}) {
			t.Error(name, g)
		}
	}
}

// Random and truncated SBR data must give samples or errors, never a panic or a
// non-finite value.
func TestDamagedSBR(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	buf := make([]float32, 2*2048)
	for _, config := range [][]byte{asc(0), asc(3), asc(6)} {
		d, err := NewDecoder(config)
		if err != nil {
			t.Fatal(err)
		}
		for n := range 3000 {
			fill := sbrPayload(true, n%2 == 0)
			switch {
			case n%3 == 0:
				fill = fill[:1+r.IntN(len(fill))]
			case n%3 == 1:
				for range 1 + r.IntN(4) {
					fill[1+r.IntN(len(fill)-1)] ^= 1 << r.IntN(8)
				}
			default:
				fill = make([]byte, 1+r.IntN(200))
				for i := range fill {
					fill[i] = byte(r.IntN(256))
				}
				fill[0] = sbrExtension<<4 | fill[0]&15
			}
			frames, _ := d.Decode(unit(fill), buf)
			for _, v := range buf[:frames*d.Format().Channels] {
				if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
					t.Fatal("sample", v)
				}
			}
			if n%97 == 0 {
				d.Reset()
			}
		}
	}
}

func TestSBRNoAllocations(t *testing.T) {
	d, err := NewDecoder(asc(0))
	if err != nil {
		t.Fatal(err)
	}
	units := [][]byte{unit(sbrPayload(true, true)), unit(sbrPayload(false, true)), unit(nil)}
	buf := make([]float32, 2*2048)
	if _, err := d.Decode(units[0], buf); err != nil {
		t.Fatal(err)
	}
	if n := testing.AllocsPerRun(50, func() {
		for _, u := range units {
			if _, err := d.Decode(u, buf); err != nil {
				t.Fatal(err)
			}
		}
	}); n != 0 {
		t.Error(n, "allocations")
	}
}

// An ADTS stream that signals SBR only in its data opens at twice the core's
// rate, even when the first frame carries none.
func TestADTSWithSBR(t *testing.T) {
	var file []byte
	for _, fill := range [][]byte{nil, sbrPayload(true, false), sbrPayload(false, false), sbrPayload(false, false)} {
		file = append(file, adtsFrame(unit(fill))...)
	}
	m, d := openStream(t, file)
	if f := d.Format(); f.SampleRate != 48000 || f.Channels != 1 {
		t.Fatal(f.SampleRate, f.Channels)
	}
	positions, damage := read(t, m)
	if damage != 0 || len(positions) != 4 || positions[3] != 3*2048 {
		t.Fatal(positions, damage)
	}
	if n, exact := m.Length(); n != 4*2048 || !exact {
		t.Fatal(n, exact)
	}
}

// A file may begin between two SBR headers. Open reads on to the next one to
// learn whether a mono stream has parametric stereo, and assumes it may if
// there is none.
func TestOpenLateHeader(t *testing.T) {
	for _, test := range []struct{ lead, channels int }{
		{40, 1}, {psBlocks - 1, 1}, {psBlocks, 2},
	} {
		var file []byte
		for i := range test.lead + 1 {
			u := unit(sbrPayload(i == test.lead, false))
			file = append(file, adtsFrame(u)...)
		}
		m, d := openStream(t, file)
		if f := d.Format(); f.Channels != test.channels {
			t.Error("header after", test.lead, "units:", f.Channels, "channels")
		}
		if positions, damage := read(t, m); damage != 0 || len(positions) != test.lead+1 {
			t.Error("read", len(positions), damage)
		}
	}
}

// adtsFrame puts an access unit of a mono core at 24 kHz behind a header.
func adtsFrame(u []byte) []byte {
	w := &bitWriter{}
	w.put(0xfff, 12).put(0, 3).put(1, 1).put(1, 2).put(6, 4).put(0, 1).put(1, 3).put(0, 4)
	w.put(HeaderSize+len(u), 13).put(0x7ff, 11).put(0, 2)
	return append(w.b, u...)
}

// Parametric stereo sends its settings only from time to time, so a seek has
// to start far enough back to meet them. The file is a tone in HE-AAC v2 from
// a widely used encoder, which sends them every 21 access units.
func TestParametricStereoPreroll(t *testing.T) {
	m, c := openStream(t, mustRead(t, "tone-he2.aac"))
	d := c.(*Decoder)
	var units [][]byte
	for {
		var p core.Packet
		if err := m.Next(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		units = append(units, bytes.Clone(p.Data))
	}
	buf := make([]float32, 2*d.MaxFrames())
	decode := func(i int) []float32 {
		n, err := d.Decode(units[i], buf)
		if err != nil || n != 2048 {
			t.Fatal(i, n, err)
		}
		return buf[:2*n]
	}
	var linear [][]float32
	for i := range units {
		linear = append(linear, slices.Clone(decode(i)))
	}
	pre := d.Preroll().Packets
	for target := range units {
		d.Reset()
		for i := max(target-pre, 0); i < target; i++ {
			decode(i)
		}
		for k, v := range decode(target) {
			if diff := v - linear[target][k]; diff > 1e-3 || diff < -1e-3 {
				t.Fatalf("a seek to unit %d with %d of pre-roll differs by %g", target, pre, diff)
			}
		}
	}
}

func FuzzSBR(f *testing.F) {
	f.Add(asc(0), sbrPayload(true, false), sbrPayload(false, false))
	f.Add(asc(3), sbrPayload(true, true), sbrPayload(false, true))
	f.Add(asc(6), sbrPayload(true, false), []byte{0xe0, 0xff})
	f.Fuzz(func(t *testing.T, config, a, b []byte) {
		d, err := NewDecoder(config, core.Option(func(*core.Options) {}))
		if err != nil || len(a) > maxSBRBytes || len(b) > maxSBRBytes {
			return
		}
		buf := make([]float32, d.MaxFrames()*2)
		for _, fill := range [][]byte{a, b, b, a} {
			if len(fill) == 0 {
				fill = nil
			}
			n, _ := d.Decode(unit(fill), buf)
			for _, v := range buf[:n*d.Format().Channels] {
				if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
					t.Fatal("sample", v)
				}
			}
		}
	})
}

// After Reset, a stream that began without an SBR header waits for one again,
// as a linear decode of its beginning does; one that began with a header keeps
// it.
func TestHeaderAfterReset(t *testing.T) {
	for _, leading := range []bool{false, true} {
		d, err := NewDecoder(asc(3))
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]float32, 2*2048)
		decode := func(header bool) []float32 {
			n, err := d.Decode(unit(sbrPayload(header, false)), buf)
			if err != nil {
				t.Fatal(err)
			}
			return slices.Clone(buf[:n*d.Format().Channels])
		}
		first := decode(leading)
		decode(true)
		d.Reset()
		// Both ways the unit without a header now sounds as the first one did:
		// with the high band only if that had it.
		if !slices.Equal(decode(false), first) {
			t.Errorf("first unit with header %v: output differs from the start", leading)
		}
	}
}

// A seek may be the first thing asked of a decoder. The pre-roll then reaches a
// repeated header, and once one is kept across Reset it is as short as ever.
func TestPrerollWithoutHeader(t *testing.T) {
	for name, test := range map[string]struct {
		seekFirst   bool
		firstHeader bool
		want        int // packets: the core is mono at 24 kHz
	}{
		// Without a header the first unit cannot rule out parametric stereo.
		"seek first":                  {seekFirst: true, want: 24},
		"starts with a header":        {firstHeader: true, want: 9},
		"starts without a header":     {want: 27},
		"seek first, header in place": {seekFirst: true, firstHeader: true, want: 9},
	} {
		d, err := NewDecoder(asc(3))
		if err != nil {
			t.Fatal(err)
		}
		if test.seekFirst {
			d.Reset()
		}
		buf := make([]float32, 2*2048)
		for _, header := range []bool{test.firstHeader, false, true, false} {
			if _, err := d.Decode(unit(sbrPayload(header, false)), buf); err != nil {
				t.Fatal(name, err)
			}
		}
		for range 2 {
			if p := d.Preroll(); p.Packets != test.want || p.Frames != test.want*2048 {
				t.Error(name, p, "want", test.want)
			}
			d.Reset()
		}
	}
}

// A header that payload after payload does not fit is another stream's: one
// damaged payload is concealed, but a run of them brings back the plain
// upsampling of the core until the next header.
func TestUnfitHeaderIsGivenUp(t *testing.T) {
	d, err := NewDecoder(asc(3))
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]float32, 2*2048)
	decode := func(fill []byte) {
		if _, err := d.Decode(unit(fill), buf); err != nil {
			t.Fatal(err)
		}
	}
	good := sbrPayload(false, false)
	unfit := append(slices.Clone(good), 0, 0) // does not end where the data does
	decode(sbrPayload(true, false))
	for range 2 {
		for range maxUnfit - 1 {
			decode(unfit)
		}
		if d.sbr.state != sbrRunning {
			t.Fatal("gave up too soon")
		}
		decode(good)
	}
	for range maxUnfit {
		decode(unfit)
	}
	if d.sbr.state != sbrUpsampling {
		t.Fatal("still running")
	}
	decode(good)
	if d.sbr.state != sbrUpsampling {
		t.Fatal("running without a header")
	}
	decode(sbrPayload(true, false))
	if d.sbr.state != sbrRunning {
		t.Fatal("the next header does not start the high band")
	}
}

// ISO/IEC 14496-3, 4.6.18.7.5: the gain of a band is found with an epsilon of 1
// on the standard's scale, a quarter on this one, and the limiter compares the
// sums of a limiter band with next to nothing added. A band as weak as epsilon
// therefore comes out at exactly the energy of its envelope.
func TestGainOfWeakBands(t *testing.T) {
	var bands bandTables
	var patches patching
	h := testHeader
	h.limiterGains = 1
	if !bands.build(&h, 48000) || !patches.build(&bands, &h, 48000) {
		t.Fatal("no tables")
	}
	const reference = 1024
	var s hfState
	var l levels
	d := sbrData{grid: sbrGrid{nEnv: 1, nNoise: 1, transient: -1, borders: [6]int{0, timeSlots}, noiseBorders: [3]int{0, timeSlots}}}
	for i := range d.env {
		d.env[i] = reference
	}
	kx, top := bands.crossover(), bands.top()
	for i := range s.x {
		for k := kx; k < top; k++ {
			s.x[i][k] = 0.5 // an energy of a quarter
		}
	}
	s.adjust(&d, &bands, &patches, &h, &l)
	for k := kx; k < top; k++ {
		if got := energy(s.x[0][k]); got < 0.999*reference || got > 1.001*reference {
			t.Fatalf("band %d: energy %g, want %d", k, got, reference)
		}
	}
}

// Weak bands set their own limit: with 1 added to the sums of the limiter band,
// as TS 26.410 does, gains that belong there would be cut.
func TestLimiterOfWeakBands(t *testing.T) {
	p := patching{nLimiter: 1}
	p.limiter[1] = 2
	var l levels
	for k := range 2 {
		l.reference[k], l.estimate[k], l.gain[k] = 16, 0.01, 48
	}
	l.limit(&p, 1, false)
	// Not limited, and too weak to be made up in full: the boost is at its most.
	if want := float32(48 * 2.51188643); l.gain[0] < 0.999*want || l.gain[0] > 1.001*want {
		t.Fatalf("gain %g, want %g", l.gain[0], want)
	}
}
