package vorbis

import (
	"bytes"
	"math/rand/v2"
	"os"
	"runtime"
	"slices"
	"testing"

	"recursiveai.org/go/oneaudio/internal/core"
	"recursiveai.org/go/oneaudio/ogg"
)

// lsbWriter writes a header least significant bit first (Vorbis I 2).
type lsbWriter struct {
	b []byte
	n int
}

func (w *lsbWriter) put(bits int, v uint32) {
	for i := range bits {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		w.b[len(w.b)-1] |= byte(v>>i&1) << (w.n % 8)
		w.n++
	}
}

// largeBook is a setup header of one codebook with 2^log entries of ordered
// lengths and dim values each, from a lattice of one value: a few dozen bytes
// that stand for large tables. The rest of the setup is the least there is.
func largeBook(log, dim int) []byte {
	w := &lsbWriter{}
	put := func(pairs ...int) {
		for i := 0; i < len(pairs); i += 2 {
			w.put(pairs[i], uint32(pairs[i+1]))
		}
	}
	put(8, 0, 24, codebookSync, 16, dim, 24, 1<<log, 1, 1, 5, log-1, log+1, 1<<log)
	if dim == 1 {
		put(4, 0)
	} else {
		put(4, 1, 32, 0, 32, 0, 4, 0, 1, 0, 1, 0) // the lookup table
	}
	put(6, 0, 16, 0)                   // time domain
	put(6, 0, 16, 1, 5, 0, 2, 1, 4, 8) // a floor of type 1
	put(6, 0, 16, 0, 24, 0, 24, 0, 24, 0, 6, 0, 8, 0, 3, 0, 1, 0)
	put(6, 0, 16, 0, 1, 0, 1, 0, 2, 0, 8, 0, 8, 0, 8, 0) // a mapping
	put(6, 0, 1, 0, 16, 0, 16, 0, 8, 0, 1, 1)            // a mode
	return append([]byte("\x05vorbis"), w.b...)
}

func filePackets(t testing.TB, name string) (out [][]byte) {
	f, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	r := ogg.NewReader(bytes.NewReader(f))
	var a ogg.Assembler
	var p ogg.Page
	for r.Next(&p) == nil {
		if _, err := a.Add(&p); err != nil {
			t.Fatal(err)
		}
		for packet, ok := a.Next(); ok; packet, ok = a.Next() {
			out = append(out, bytes.Clone(packet))
		}
	}
	return out
}

// What a header builds follows its size, not the entries and values it names.
func TestLargeBooksCostLittle(t *testing.T) {
	ident := filePackets(t, "stereo.ogg")[0]
	for _, c := range []struct{ log, dim int }{{8, 60000}, {17, 1}, {17, 65535}} {
		header := largeBook(c.log, c.dim)
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		s, err := parseSetup(ident, header, core.Resolve(nil))
		runtime.ReadMemStats(&b)
		if err != nil {
			t.Fatalf("2^%d entries of %d values: %v", c.log, c.dim, err)
		}
		if n := b.TotalAlloc - a.TotalAlloc; n > 1<<17 {
			t.Errorf("2^%d entries of %d values: %d bytes allocated for %d", c.log, c.dim, n, len(header))
		}
		if s.books[0].count != 1<<c.log {
			t.Errorf("%d entries", s.books[0].count)
		}
	}
}

// Decoding without the tables that are only there for speed gives the same
// samples.
func TestSparingIsExact(t *testing.T) {
	for _, name := range []string{"mono.ogg", "stereo.ogg", "six.ogg"} {
		p := filePackets(t, name)
		var got [2][]float32
		for i, spare := range []int{1 << 30, 0} {
			s, err := parseSetupSparing(p[0], p[2], core.Resolve(nil), spare)
			if err != nil {
				t.Fatal(name, err)
			}
			d := &Decoder{limits: core.Resolve(nil).Limits}
			d.configure(s)
			buf := make([]float32, s.info.LongBlock/2*s.info.Channels)
			for _, packet := range p[3:] {
				n, err := d.Decode(packet, buf)
				if err != nil {
					t.Fatal(name, err)
				}
				got[i] = append(got[i], buf[:n*s.info.Channels]...)
			}
		}
		if len(got[0]) == 0 || !slices.Equal(got[0], got[1]) {
			t.Errorf("%s: the samples differ", name)
		}
	}
}

// The value at a place of a lattice vector, found directly, is the one found by
// filling the vector up to it.
func TestLatticeValue(t *testing.T) {
	for _, mults := range [][]uint16{{3}, {0, 1}, {2, 5, 9}} {
		for _, sequence := range []bool{false, true} {
			l := &lattice{mults: mults, minimum: -1.5, delta: 0.25, sequence: sequence}
			for entry := range 30 {
				v := make([]float32, 12)
				l.fill(v, entry)
				for j, want := range v {
					if got := l.value(entry, j); got != want {
						t.Fatalf("%v sequence %v entry %d place %d: %v, want %v", mults, sequence, entry, j, got, want)
					}
				}
			}
		}
	}
}

// A book with ordered lengths reads the same codewords as the same lengths
// listed one by one.
func TestOrderedMatchesListed(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for round := range 300 {
		// A complete code: split a leaf of the tree until there are enough.
		lengths := []int{1, 1}
		for range rng.IntN(200) {
			i := rng.IntN(len(lengths))
			if lengths[i] < 20 {
				lengths[i]++
				lengths = append(lengths, lengths[i])
			}
		}
		slices.Sort(lengths)
		n := len(lengths)
		w := &lsbWriter{}
		w.put(5, uint32(lengths[0]-1))
		for i, l := 0, lengths[0]; i < n; l++ {
			count := 0
			for i+count < n && lengths[i+count] == l {
				count++
			}
			w.put(ilog(n-i), uint32(count))
			i += count
		}
		spare := []int{0, 40, 1 << 20}[round%3]
		opts := core.Resolve(nil)
		var ordered, listed codebook
		p := &setupParser{o: opts, spare: spare}
		p.r.init(w.b)
		if err := p.ordered(&ordered, n); err != nil {
			t.Fatal(err)
		}
		for i, l := range lengths {
			p.used, p.lengths = append(p.used, int32(i)), append(p.lengths, uint8(l))
		}
		if err := p.huffman(&listed); err != nil {
			t.Fatal(err)
		}
		data := make([]byte, 64)
		for i := range data {
			data[i] = byte(rng.Uint32())
		}
		var a, b bitReader
		a.init(data)
		b.init(data)
		for !a.eop {
			if x, y := ordered.scalar(&a), listed.scalar(&b); x != y {
				t.Fatalf("round %d, %d entries: %d and %d", round, n, x, y)
			}
		}
	}
}
