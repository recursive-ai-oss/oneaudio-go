package vorbis_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"slices"
	"testing"

	"recursiveai.org/go/oneaudio/ogg"
	"recursiveai.org/go/oneaudio/vorbis"
)

func packets(t testing.TB, name string) (out [][]byte) {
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

func config(ident, comment, setup []byte) []byte {
	b := []byte{2}
	for _, p := range [][]byte{ident, comment} {
		n := len(p)
		for ; n >= 255; n -= 255 {
			b = append(b, 255)
		}
		b = append(b, byte(n))
	}
	return slices.Concat(b, ident, comment, setup)
}

// bitWriter writes a packet least significant bit first (Vorbis I 2).
type bitWriter struct {
	b []byte
	n int
}

func (w *bitWriter) put(bits int, v uint32) *bitWriter {
	for i := range bits {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		w.b[w.n/8] |= byte(v>>i&1) << (w.n % 8)
		w.n++
	}
	return w
}

// floatBits packs m * 2^(e-788) (9.2.2).
func floatBits(m, e int) uint32 { return uint32(m) | uint32(e)<<21 }

// floor0Stream is a mono stream that uses floor 0 and residue format 0, which
// encoders of today do not write.
func floor0Stream() (cfg []byte, audio [][]byte) {
	ident := append([]byte("\x01vorbis"), 0, 0, 0, 0, 1, 0x40, 0x1f, 0, 0)
	ident = append(ident, make([]byte, 12)...)
	ident = append(ident, 0x86, 1) // blocks of 64 and 256

	w := &bitWriter{b: []byte("\x05vorbis"), n: 56}
	w.put(8, 1) // two codebooks
	// Book 0: two entries of one bit, vectors of two values: 1.0 and 1.5 steps.
	w.put(24, 0x564342).put(16, 2).put(24, 2).put(1, 0).put(1, 0).put(5, 0).put(5, 0)
	w.put(4, 2).put(32, floatBits(1, 787)).put(32, floatBits(1, 788)).put(4, 1).put(1, 1)
	w.put(2, 0).put(2, 1).put(2, 2).put(2, 0)
	// Book 1: the residue classes, one entry per codeword.
	w.put(24, 0x564342).put(16, 1).put(24, 2).put(1, 1).put(5, 0).put(2, 2).put(4, 0)
	w.put(6, 0).put(16, 0) // time domain
	w.put(6, 0).put(16, 0) // one floor of type 0
	w.put(8, 4).put(16, 8000).put(16, 64).put(6, 6).put(8, 40).put(4, 0).put(8, 0)
	w.put(6, 0).put(16, 0) // one residue of type 0
	w.put(24, 0).put(24, 128).put(24, 7).put(6, 1).put(8, 1)
	w.put(3, 1).put(1, 0).put(3, 0).put(1, 0).put(8, 0)
	w.put(6, 0).put(16, 0).put(1, 0).put(1, 0).put(2, 0).put(8, 0).put(8, 0).put(8, 0)
	w.put(6, 1) // two modes
	w.put(1, 0).put(16, 0).put(16, 0).put(8, 0)
	w.put(1, 1).put(16, 0).put(16, 0).put(8, 0)
	w.put(1, 1)

	for i := range 8 {
		p := &bitWriter{}
		p.put(1, 0).put(1, uint32(i&2)>>1)
		if i&2 != 0 {
			p.put(2, 3) // long neighbours
		}
		p.put(6, 50).put(1, 0).put(2, 2) // amplitude, book, two vectors
		for range 40 {
			p.put(8, 0x35)
		}
		audio = append(audio, p.b)
	}
	return config(ident, []byte("\x03vorbis"), w.b), audio
}

func decodeAll(t testing.TB, d *vorbis.Decoder, audio [][]byte) (out []float32) {
	buf := make([]float32, d.MaxFrames()*d.Format().Channels)
	for _, p := range audio {
		n, err := d.Decode(p, buf)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, buf[:n*d.Format().Channels]...)
	}
	return out
}

func TestDecoder(t *testing.T) {
	p := packets(t, "stereo.ogg")
	cfg := config(p[0], p[1], p[2])
	d, err := vorbis.NewDecoder(cfg)
	if err != nil {
		t.Fatal(err)
	}
	info := d.Info()
	if f := d.Format(); f.Channels != 2 || f.SampleRate != 44100 || d.MaxFrames() != info.LongBlock/2 || d.Preroll().Packets != 1 {
		t.Fatalf("%+v %+v", f, info)
	}
	for _, b := range [][]byte{cfg, p[0]} {
		if got, err := vorbis.ParseInfo(b); err != nil || got != info {
			t.Fatalf("ParseInfo: %+v, %v", got, err)
		}
	}
	audio := p[3:]
	all := decodeAll(t, d, audio)

	// A short buffer and a bad packet change nothing, and Reset forgets.
	d.Reset()
	buf := make([]float32, 2*d.MaxFrames())
	var got []float32
	for _, packet := range audio {
		for _, bad := range [][]byte{nil, p[0]} {
			if n, err := d.Decode(bad, buf); n != 0 || !errors.Is(err, vorbis.ErrFormat) {
				t.Fatalf("bad packet: %d, %v", n, err)
			}
		}
		if n, err := d.Decode(packet, buf[:1]); err != nil && (n != 0 || err != io.ErrShortBuffer) {
			t.Fatalf("short buffer: %d, %v", n, err)
		} else if err != nil {
			n, err = d.Decode(packet, buf)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, buf[:2*n]...)
		}
	}
	if !slices.Equal(got, all) {
		t.Fatalf("%d samples, want %d", len(got), len(all))
	}
	i := 0
	if n := testing.AllocsPerRun(len(audio)-2, func() { d.Decode(audio[i], buf); i++ }); n != 0 {
		t.Errorf("%v allocations per packet", n)
	}
	// A packet cut anywhere is still decoded or rejected.
	for _, packet := range audio {
		for k := range len(packet) {
			d.Decode(packet[:k], buf)
		}
	}
}

func TestFloor0(t *testing.T) {
	cfg, audio := floor0Stream()
	d, err := vorbis.NewDecoder(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var peak float32
	for _, v := range decodeAll(t, d, audio) {
		if v != v {
			t.Fatal("not a number")
		}
		peak = max(peak, v, -v)
	}
	if peak == 0 {
		t.Fatal("silence")
	}
}

func TestLimits(t *testing.T) {
	p := packets(t, "stereo.ogg")
	cfg := config(p[0], p[1], p[2])
	for name, l := range map[string]vorbis.Limits{
		"header":  {MaxHeaderBytes: len(cfg) - 1},
		"decoder": {MaxDecoderBytes: 100000},
	} {
		if _, err := vorbis.NewDecoder(cfg, vorbis.WithLimits(l)); !errors.Is(err, vorbis.ErrLimit) {
			t.Errorf("%s: %v", name, err)
		}
	}
	d, err := vorbis.NewDecoder(cfg, vorbis.WithLimits(vorbis.Limits{MaxPacketBytes: 10}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Decode(p[3+1], make([]float32, 8192)); !errors.Is(err, vorbis.ErrLimit) {
		t.Errorf("packet: %v", err)
	}

	// Ordered codeword lengths name millions of entries in a few bytes.
	w := &bitWriter{b: []byte("\x05vorbis"), n: 56}
	w.put(8, 0).put(24, 0x564342).put(16, 1).put(24, 1<<24-1).put(1, 1).put(5, 23).put(24, 1<<24-1)
	if _, err := vorbis.NewDecoder(config(p[0], p[1], w.b)); !errors.Is(err, vorbis.ErrLimit) {
		t.Errorf("ordered codebook: %v", err)
	}
}

func TestHeaders(t *testing.T) {
	p := packets(t, "stereo.ogg")
	try := func(ident, comment, setup []byte) error {
		d, err := vorbis.NewDecoder(config(ident, comment, setup))
		if err == nil {
			d.Decode(p[4], make([]float32, 8192))
			d.Decode(p[5], make([]float32, 8192))
		} else if !errors.Is(err, vorbis.ErrFormat) && !errors.Is(err, vorbis.ErrLimit) && !errors.Is(err, errors.ErrUnsupported) {
			t.Fatal(err)
		}
		return err
	}
	for i := range len(p[2]) {
		if try(p[0], p[1], p[2][:i]) == nil {
			t.Fatalf("a setup header of %d bytes of %d passed", i, len(p[2]))
		}
	}
	for i := range len(p[2]) * 8 {
		b := slices.Clone(p[2])
		b[i/8] ^= 1 << (i % 8)
		try(p[0], p[1], b)
	}
	for i := range len(p[0]) * 8 {
		b := slices.Clone(p[0])
		b[i/8] ^= 1 << (i % 8)
		try(b, p[1], p[2])
	}
	many := slices.Clone(p[0])
	many[11] = 9
	if err := try(many, p[1], p[2]); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("nine channels: %v", err)
	}
	for _, b := range [][]byte{nil, {2}, {2, 255}, {2, 200, 1, 1}, {1, 0, 0}} {
		if _, err := vorbis.NewDecoder(b); !errors.Is(err, vorbis.ErrFormat) {
			t.Errorf("config %v: %v", b, err)
		}
	}
}

func FuzzParseSetup(f *testing.F) {
	for _, name := range []string{"mono.ogg", "six.ogg"} {
		p := packets(f, name)
		f.Add(p[0], p[2])
	}
	cfg, _ := floor0Stream()
	n := int(cfg[1])
	f.Add(cfg[3:3+n], cfg[3+n+int(cfg[2]):])
	f.Fuzz(func(t *testing.T, ident, setup []byte) {
		vorbis.ParseInfo(ident)
		vorbis.NewDecoder(config(ident, []byte("\x03vorbis"), setup),
			vorbis.WithLimits(vorbis.Limits{MaxDecoderBytes: 8 << 20}))
	})
}

// FuzzDecoder gives a configuration and a run of packets, each preceded by its
// length in two bytes.
func FuzzDecoder(f *testing.F) {
	frame := func(audio [][]byte) (b []byte) {
		for _, p := range audio {
			b = append(append(b, byte(len(p)), byte(len(p)>>8)), p...)
		}
		return b
	}
	for _, name := range []string{"mono.ogg", "stereo.ogg", "six.ogg"} {
		p := packets(f, name)
		f.Add(config(p[0], p[1], p[2]), frame(p[3:12]))
	}
	cfg, audio := floor0Stream()
	f.Add(cfg, frame(audio))
	f.Fuzz(func(t *testing.T, cfg, stream []byte) {
		d, err := vorbis.NewDecoder(cfg, vorbis.WithLimits(vorbis.Limits{MaxDecoderBytes: 8 << 20}))
		if err != nil {
			return
		}
		buf := make([]float32, d.MaxFrames()*d.Format().Channels)
		for len(stream) >= 2 {
			n := min(int(stream[0])|int(stream[1])<<8, len(stream)-2)
			frames, err := d.Decode(stream[2:2+n], buf)
			if err == io.ErrShortBuffer {
				t.Fatal("MaxFrames was not enough")
			}
			for _, v := range buf[:frames*d.Format().Channels] {
				if v != v {
					t.Fatal("not a number")
				}
			}
			stream = stream[2+n:]
		}
	})
}
