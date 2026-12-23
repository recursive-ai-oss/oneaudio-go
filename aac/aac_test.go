package aac

import (
	"bytes"
	"errors"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"testing"

	"recursiveai.org/go/oneaudio/internal/core"
)

// bitWriter builds streams from the syntax.
type bitWriter struct {
	b []byte
	n int
}

func (w *bitWriter) put(v, n int) *bitWriter {
	for i := n - 1; i >= 0; i-- {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		w.b[w.n/8] |= byte(v>>i&1) << (7 - w.n%8)
		w.n++
	}
	return w
}

// code writes the codeword of a symbol of codebook book (0: scalefactors).
func (w *bitWriter) code(book, symbol int) *bitWriter {
	code := uint64(0)
	for i, s := range codebooks[book].symbols {
		n := int(codebooks[book].lengths[i])
		if int(s) == symbol {
			return w.put(int(code>>(32-n)), n)
		}
		code += 1 << (32 - n)
	}
	panic("no such symbol")
}

// oneLine is an SCE whose only nonzero value is a 1 in the first bin.
func oneLine(gain int) []byte {
	w := &bitWriter{}
	w.put(elementSCE, 3).put(0, 4).put(gain, 8)
	w.put(0, 1).put(onlyLong, 2).put(0, 1).put(1, 6).put(0, 1) // ics_info
	w.put(1, 4).put(1, 5)                                      // one band of codebook 1
	w.code(0, 60)                                              // no change of scalefactor
	w.put(0, 3)                                                // no pulse, TNS or gain control
	w.code(1, 2|1<<2|1<<4|1<<6)                                // (1, 0, 0, 0)
	w.put(elementEND, 3)
	return w.b
}

var mono48 = []byte{0x11, 0x88} // AAC LC, 48 kHz, one channel

func TestSpectralLine(t *testing.T) {
	d, err := NewDecoder(mono48)
	if err != nil {
		t.Fatal(err)
	}
	const gain = 180
	got := make([]float32, frameSize)
	for block := range 3 {
		if n, err := d.Decode(oneLine(gain), got); err != nil || n != frameSize {
			t.Fatal(n, err)
		}
		// The inverse transform of ISO/IEC 14496-3 4.6.11 with a sine window.
		x := math.Exp2(float64(gain-100) / 4)
		basis := func(n int) float64 {
			w := math.Sin(math.Pi / 2048 * (float64(n) + 0.5))
			return w * x / 1024 * math.Cos(math.Pi/1024*(float64(n)+0.5+512)*0.5) / 32768
		}
		for n, v := range got {
			want := basis(n)
			if block > 0 {
				want += basis(n + 1024)
			}
			if math.Abs(float64(v)-want) > 1e-6 {
				t.Fatalf("block %d sample %d: %g, want %g", block, n, v, want)
			}
		}
	}
}

func TestParseConfig(t *testing.T) {
	c, err := ParseConfig([]byte{0x12, 0x10})
	if err != nil || c != (Config{ObjectType: 2, SampleRate: 44100, Channels: 2}) {
		t.Fatal(c, err)
	}
	// A rate given in full.
	w := &bitWriter{}
	w.put(2, 5).put(15, 4).put(22050, 24).put(1, 4).put(0, 3)
	if c, err = ParseConfig(w.b); err != nil || c.SampleRate != 22050 || c.Channels != 1 {
		t.Fatal(c, err)
	}
	// SBR declared absent after the config.
	w = &bitWriter{}
	w.put(2, 5).put(8, 4).put(1, 4).put(0, 3).put(0x2b7, 11).put(5, 5).put(0, 1)
	if c, err = ParseConfig(w.b); err != nil || c.SBR || !c.SBRAbsent {
		t.Fatal(c, err)
	}
	for name, test := range map[string]struct {
		config []byte
		want   error
	}{
		"empty":             {nil, ErrFormat},
		"truncated":         {[]byte{0x12}, ErrFormat},
		"main profile":      {[]byte{0x0a, 0x10}, errors.ErrUnsupported},
		"long term":         {[]byte{0x22, 0x10}, errors.ErrUnsupported},
		"six channels":      {[]byte{0x11, 0xb0}, errors.ErrUnsupported},
		"96 kHz":            {[]byte{0x10, 0x10}, errors.ErrUnsupported},
		"7350 Hz":           {[]byte{0x16, 0x10}, errors.ErrUnsupported},
		"960 sample frames": {[]byte{0x12, 0x14}, errors.ErrUnsupported},
		"core coder":        {[]byte{0x12, 0x12}, errors.ErrUnsupported},
		"reserved rate":     {[]byte{0x16, 0x90}, errors.ErrUnsupported},
		"empty PCE":         {[]byte{0x12, 0x00, 0, 0, 0, 0, 0}, ErrFormat},
		"reserved channels": {[]byte{0x12, 0x78}, errors.ErrUnsupported},
	} {
		if _, err := ParseConfig(test.config); !errors.Is(err, test.want) {
			t.Errorf("%s: %v, want %v", name, err, test.want)
		}
	}
}

// frames splits an ADTS file into the payloads of its frames.
func frames(t testing.TB, name string) (file []byte, units [][]byte, config []byte) {
	file, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var h Header
	for b := file; len(b) > 0; b = b[h.Size:] {
		if h, err = ParseHeader(b); err != nil {
			t.Fatal(err)
		}
		units = append(units, b[h.HeaderLength:h.Size])
	}
	index := 0
	for sampleRates[index] != h.SampleRate {
		index++
	}
	w := &bitWriter{}
	w.put(h.ObjectType, 5).put(index, 4).put(h.ChannelConfig, 4).put(0, 3)
	return file, units, w.b
}

// decodeAll decodes a file's units with the packet decoder.
func decodeAll(t testing.TB, units [][]byte, config []byte) (pcm []float32, channels int) {
	d, err := NewDecoder(config)
	if err != nil {
		t.Fatal(err)
	}
	channels = d.Format().Channels
	buf := make([]float32, frameSize*channels)
	for i, u := range units {
		n, err := d.Decode(u, buf)
		if err != nil {
			t.Fatalf("unit %d: %v", i, err)
		}
		pcm = append(pcm, buf[:n*channels]...)
	}
	return pcm, channels
}

func openStream(t testing.TB, file []byte, opts ...Option) (core.Demuxer, core.Decoder) {
	m, d, err := open(bytes.NewReader(file), 0, core.Resolve(opts))
	if err != nil {
		t.Fatal(err)
	}
	return m, d
}

// read drains a demuxer, returning the packets' positions and the damage.
func read(t testing.TB, m core.Demuxer) (positions []int64, damage int) {
	var p core.Packet
	for {
		switch err := m.Next(&p); {
		case err == io.EOF:
			return positions, damage
		case errors.Is(err, ErrFormat):
			damage++
		case err != nil:
			t.Fatal(err)
		default:
			positions = append(positions, p.Pos)
		}
	}
}

func TestADTS(t *testing.T) {
	for name, channels := range map[string]int{"mono.aac": 1, "stereo.aac": 2} {
		file, units, config := frames(t, name)
		want, ch := decodeAll(t, units, config)
		if ch != channels {
			t.Fatal(name, ch)
		}
		if m := sniff(file); m != core.Certain {
			t.Fatal(name, "not recognised", m)
		}
		m, d := openStream(t, file)
		buf := make([]float32, frameSize*channels)
		var p core.Packet
		var got []float32
		for {
			if err := m.Next(&p); err == io.EOF {
				break
			} else if err != nil {
				t.Fatal(err)
			}
			n, err := d.Decode(p.Data, buf)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, buf[:n*channels]...)
		}
		if !slicesEqual(got, want) {
			t.Fatal(name, "file and packets differ")
		}
		if n, exact := m.Length(); !exact || n != int64(len(units))*frameSize {
			t.Fatal(name, n, exact)
		}
		// Seeking with one unit of pre-roll gives the samples of a linear read.
		for _, target := range []int{3, len(units) - 2, 0, 5} {
			if err := m.SeekTo(int64((target - 1) * frameSize)); err != nil {
				t.Fatal(err)
			}
			d.Reset()
			for k := max(target-1, 0); k <= target; k++ {
				if err := m.Next(&p); err != nil || p.Pos != int64(k*frameSize) {
					t.Fatal(name, target, p.Pos, err)
				}
				if _, err := d.Decode(p.Data, buf); err != nil {
					t.Fatal(err)
				}
			}
			if !slicesEqual(buf, want[target*frameSize*channels:][:len(buf)]) {
				t.Fatal(name, "seek differs at unit", target)
			}
		}
	}
}

func slicesEqual(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// adts wraps payload in a frame header for AAC LC, 44.1 kHz stereo.
func adts(blocks int, crc bool, payload ...[]byte) []byte {
	head := HeaderSize
	protection := 1
	if crc {
		head += 2 * blocks
		protection = 0
	}
	body := bytes.Join(payload, nil)
	w := &bitWriter{}
	w.put(0xfff, 12).put(0, 3).put(protection, 1).put(1, 2).put(4, 4).put(0, 1).put(2, 3).put(0, 4)
	w.put(head+len(body), 13).put(0x7ff, 11).put(blocks-1, 2)
	if crc {
		w.put(0, 16*blocks)
	}
	return append(w.b, body...)
}

func TestADTSLayouts(t *testing.T) {
	_, units, config := frames(t, "stereo.aac")
	want, _ := decodeAll(t, units[:8], config)
	check := func(name string, file []byte, damage int, gaps bool) {
		m, d := openStream(t, file)
		var p core.Packet
		var got []float32
		buf := make([]float32, 2*frameSize)
		found := 0
		for {
			err := m.Next(&p)
			if err == io.EOF {
				break
			}
			if errors.Is(err, ErrFormat) {
				found++
				continue
			}
			if err != nil {
				t.Fatal(name, err)
			}
			if n, err := d.Decode(p.Data, buf); err == nil {
				got = append(got, buf[:2*n]...)
			}
		}
		if found != damage {
			t.Errorf("%s: %d reports of damage, want %d", name, found, damage)
		}
		if !gaps && !slicesEqual(got, want) {
			t.Errorf("%s: %d samples differ from the packets' %d", name, len(got), len(want))
		}
	}
	join := func(crc bool, per int) (file []byte) {
		for i := 0; i < 8; i += per {
			var parts [][]byte
			for _, u := range units[i : i+per] {
				parts = append(parts, u)
				if crc && per > 1 {
					parts = append(parts, []byte{0xaa, 0x55})
				}
			}
			file = append(file, adts(per, crc, parts...)...)
		}
		return file
	}
	plain := join(false, 1)
	check("plain", plain, 0, false)
	check("checksums", join(true, 1), 0, false)
	check("four blocks a frame", join(false, 4), 0, false)
	check("two blocks with checksums", join(true, 2), 0, false)

	id3 := []byte{'I', 'D', '3', 4, 0, 0, 0, 0, 0, 3, 1, 2, 3}
	tag := append([]byte("TAG"), make([]byte, 125)...)
	first := len(adts(1, false, units[0]))
	check("tags", bytes.Join([][]byte{plain[:first], id3, plain[first:], tag}, nil), 0, false)
	junk := bytes.Repeat([]byte{0xff, 0xf1, 0x50, 0x80}, 500) // headers that lead nowhere
	check("junk between frames", bytes.Join([][]byte{plain[:first], junk, plain[first:]}, nil), 1, false)
	check("truncated end", plain[:len(plain)-5], 1, true)
	check("junk at the end", append(bytes.Clone(plain), junk...), 1, false)
}

func TestOpenRefusals(t *testing.T) {
	frame := adts(1, false, make([]byte, 20))
	for name, change := range map[string]func([]byte){
		"main profile": func(b []byte) { b[2] &^= 0xc0 },
		"six channels": func(b []byte) { b[2] |= 1; b[3] |= 0x80 },
		"96 kHz":       func(b []byte) { b[2] &^= 0x3c },
	} {
		b := bytes.Clone(frame)
		change(b)
		_, _, err := open(bytes.NewReader(append(b, b...)), 0, core.Resolve(nil))
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Error(name, err)
		}
	}
}

// Damaged units must give an error or samples, never a panic or a non-finite
// value.
func TestDamagedUnits(t *testing.T) {
	_, units, config := frames(t, "stereo.aac")
	d, err := NewDecoder(config)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]float32, 2*frameSize)
	try := func(u []byte) error {
		_, err := d.Decode(u, buf)
		if err != nil && !errors.Is(err, ErrFormat) && !errors.Is(err, errors.ErrUnsupported) {
			t.Fatal(err)
		}
		for _, v := range buf {
			if !(v >= -16 && v <= 16) {
				t.Fatal("sample", v)
			}
		}
		return err
	}
	unit := units[5]
	for n := range len(unit) {
		if try(unit[:n]) == nil {
			t.Error("accepted a unit cut to", n)
		}
	}
	for i := range 8 * len(unit) {
		u := bytes.Clone(unit)
		u[i/8] ^= 1 << (i % 8)
		try(u)
	}
	r := rand.New(rand.NewPCG(1, 2))
	for range 5000 {
		u := make([]byte, r.IntN(400))
		for i := range u {
			u[i] = byte(r.IntN(256))
		}
		try(u)
	}
	// An escape, a section and a fill element that never end.
	for _, b := range []byte{0x00, 0xff} {
		try(bytes.Repeat([]byte{b}, 10000))
	}
	// Full-scale noise and the largest gains stay finite.
	for _, gain := range []int{0, 255} {
		try(oneLine(gain))
	}
}

func TestDecoderContract(t *testing.T) {
	_, units, config := frames(t, "stereo.aac")
	d, err := NewDecoder(config, core.Option(func(o *core.Options) { o.Limits.MaxPacketBytes = 4000 }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Decode(units[0], make([]float32, 2*frameSize-1)); err != io.ErrShortBuffer {
		t.Fatal(err)
	}
	buf := make([]float32, 2*frameSize)
	if _, err := d.Decode(nil, buf); !errors.Is(err, ErrFormat) {
		t.Fatal(err)
	}
	if _, err := d.Decode(make([]byte, 4001), buf); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	if n := testing.AllocsPerRun(50, func() {
		for _, u := range units[:4] {
			if _, err := d.Decode(u, buf); err != nil {
				t.Fatal(err)
			}
		}
	}); n != 0 {
		t.Error(n, "allocations")
	}
	m, _ := openStream(t, mustRead(t, "stereo.aac"))
	var p core.Packet
	if n := testing.AllocsPerRun(10, func() {
		if err := m.Next(&p); err != nil {
			t.Fatal(err)
		}
	}); n != 0 {
		t.Error(n, "allocations reading")
	}
}

func mustRead(t testing.TB, name string) []byte {
	file, _, _ := frames(t, name)
	return file
}

func FuzzDecoder(f *testing.F) {
	for _, name := range []string{"mono.aac", "stereo.aac"} {
		_, units, config := frames(f, name)
		f.Add(config, units[0], units[5])
	}
	f.Add(mono48, oneLine(180), []byte{0xff})
	f.Fuzz(func(t *testing.T, config, a, b []byte) {
		d, err := NewDecoder(config)
		if err != nil {
			return
		}
		buf := make([]float32, d.MaxFrames()*2)
		for _, u := range [][]byte{a, b, a} {
			n, _ := d.Decode(u, buf)
			// The core decoder holds its output to 16. The filters and gains of
			// SBR can raise that; it must stay finite.
			limit := float32(16)
			if d.sbr != nil {
				limit = math.MaxFloat32
			}
			for _, v := range buf[:n*d.Format().Channels] {
				if !(v >= -limit && v <= limit) {
					t.Fatal("sample", v)
				}
			}
		}
	})
}

func FuzzOpen(f *testing.F) {
	for _, name := range []string{"mono.aac", "stereo.aac"} {
		file := mustRead(f, name)
		f.Add(file[:900])
	}
	f.Fuzz(func(t *testing.T, file []byte) {
		sniff(file)
		m, d, err := open(bytes.NewReader(file), 0, core.Resolve(nil))
		if err != nil {
			return
		}
		buf := make([]float32, d.MaxFrames()*2)
		var p core.Packet
		for range len(file) + 2 {
			err := m.Next(&p)
			if err == io.EOF {
				if err := m.SeekTo(p.Pos / 2); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				d.Decode(p.Data, buf)
			}
		}
		t.Fatal("no end")
	})
}

// A packet holding something that is not decoded leaves the state as it was.
func TestUnsupportedPacketLeavesNoTrace(t *testing.T) {
	_, units, config := frames(t, "stereo.aac")
	want, channels := decodeAll(t, units, config)
	d, err := NewDecoder(config)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]float32, d.MaxFrames()*2)
	var got []float32
	for _, u := range units {
		// An id_syn_ele of 3 is a low frequency effects channel.
		if _, err := d.Decode([]byte{0x60, 0}, buf); !errors.Is(err, errors.ErrUnsupported) {
			t.Fatal(err)
		}
		n, err := d.Decode(u, buf)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, buf[:n*channels]...)
	}
	if !slicesEqual(got, want) {
		t.Fatal("the output differs from a decode without the refused packets")
	}
}
