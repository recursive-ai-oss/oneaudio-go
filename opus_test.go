package oneaudio_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"runtime"
	"slices"
	"testing"

	"recursiveai.org/go/oneaudio"
	"recursiveai.org/go/oneaudio/internal/oggtest"
)

// opusPackets returns 151 stereo packets of 20 ms.
func opusPackets(t testing.TB) [][]byte {
	b, err := os.ReadFile("opus/testdata/mix.bit")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := oggtest.DemoPackets(b)
	return p[:50]
}

// opusFile builds an Ogg Opus stream of one packet per page, or per packets
// pages, ending trim frames before the end of the audio.
type opusFile struct {
	serial                uint32
	channels, preSkip     int
	perPage, trim, origin int
	gain                  int16
}

func (o opusFile) pages(packets [][]byte) [][]byte {
	if o.channels == 0 {
		o.channels = 2
	}
	if o.perPage == 0 {
		o.perPage = 1
	}
	w := &oggtest.Writer{Serial: o.serial}
	pages := [][]byte{
		w.Packets(oggtest.BOS, 0, oggtest.OpusHead(o.channels, o.preSkip, o.gain)),
		w.Packets(0, 0, oggtest.OpusTags),
	}
	granule := int64(o.origin)
	for i := 0; i < len(packets); i += o.perPage {
		group := packets[i:min(i+o.perPage, len(packets))]
		granule += int64(960 * len(group))
		flags, g := byte(0), granule
		if i+o.perPage >= len(packets) {
			flags, g = oggtest.EOS, granule-int64(o.trim)
		}
		pages = append(pages, w.Packets(flags, g, group...))
	}
	return pages
}

func (o opusFile) bytes(packets [][]byte) []byte { return bytes.Join(o.pages(packets), nil) }

// linear decodes packets as they come, without trimming.
func linear(t testing.TB, packets [][]byte) []float32 {
	d, err := oneaudio.NewDecoder(oneaudio.Opus, oggtest.OpusHead(2, 0, 0))
	if err != nil {
		t.Fatal(err)
	}
	var out []float32
	buf := make([]float32, 2*5760)
	for _, p := range packets {
		n, err := d.Decode(p, buf)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, buf[:2*n]...)
	}
	return out
}

func openBytes(t testing.TB, b []byte, opts ...oneaudio.Option) *oneaudio.Stream {
	s, err := oneaudio.Open(bytes.NewReader(b), opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func readAll(s *oneaudio.Stream) ([]float32, error) {
	var out []float32
	ch := s.Format().Channels
	buf := make([]float32, ch*777)
	for {
		n, err := s.Read(buf)
		out = append(out, buf[:n*ch]...)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

func checkLen(t *testing.T, s *oneaudio.Stream, want int, exact bool) {
	t.Helper()
	if n, ex := s.Len(); n != int64(want) || ex != exact {
		t.Fatalf("Len %d %v, want %d %v", n, ex, want, exact)
	}
}

func TestOggOpus(t *testing.T) {
	packets := opusPackets(t)
	full := linear(t, packets)
	for name, o := range map[string]opusFile{
		"plain":             {},
		"pre-skip and trim": {preSkip: 312, trim: 400},
		"pages of seven":    {preSkip: 3840, trim: 1000, perPage: 7},
		"late start":        {preSkip: 312, origin: 1 << 40, perPage: 3},
	} {
		s := openBytes(t, o.bytes(packets))
		want := full[2*o.preSkip : len(full)-2*o.trim]
		checkLen(t, s, len(want)/2, true)
		got, err := readAll(s)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: %d samples, want %d, %v", name, len(got), len(want), err)
		}
		if n, _ := s.Skipped(); n != 0 {
			t.Fatalf("%s: skipped %d", name, n)
		}
	}
}

func TestOggOpusGain(t *testing.T) {
	packets := opusPackets(t)
	got, err := readAll(openBytes(t, opusFile{gain: -256 * 6}.bytes(packets)))
	if err != nil {
		t.Fatal(err)
	}
	for i, v := range linear(t, packets) {
		if d := got[i] - v*0.5011872; d > 1e-6 || d < -1e-6 {
			t.Fatalf("sample %d: %v, want %v", i, got[i], v*0.5011872)
		}
	}
}

// checkSeeks seeks about and compares with the linear read. After the 80 ms
// pre-roll the decoder's state, and so its output, is close to but not the
// same as that of a linear decode.
func checkSeeks(t *testing.T, s *oneaudio.Stream, all []float32) {
	t.Helper()
	frames := len(all) / s.Format().Channels
	ch := s.Format().Channels
	buf := make([]float32, ch*2000)
	for _, at := range []int{frames / 2, 0, 1, frames - 1, 959, 4000, frames / 3 * 2, frames, frames + 5} {
		if err := s.SeekFrame(int64(at)); err != nil {
			t.Fatal(err)
		}
		n, err := s.Read(buf)
		if at >= frames {
			if n != 0 || err != io.EOF {
				t.Fatalf("seek past the end: %d, %v", n, err)
			}
			continue
		}
		if n != min(2000, frames-at) {
			t.Fatalf("seek %d: %d frames, %v", at, n, err)
		}
		for i, v := range buf[:n*ch] {
			if d := v - all[at*ch+i]; d > 0.02 || d < -0.02 {
				t.Fatalf("seek %d, sample %d: %v, want %v", at, i, v, all[at*ch+i])
			}
		}
	}
}

func TestOggOpusSeek(t *testing.T) {
	packets := opusPackets(t)
	var long [][]byte
	for range 20 {
		long = append(long, packets...) // 20 s, more than the search window
	}
	for _, o := range []opusFile{{preSkip: 312, trim: 100}, {preSkip: 312, perPage: 25, origin: 5000}} {
		s := openBytes(t, o.bytes(long))
		all, err := readAll(s)
		if err != nil {
			t.Fatal(err)
		}
		checkSeeks(t, s, all)
	}
}

func TestOggOpusChain(t *testing.T) {
	packets := opusPackets(t)
	a := opusFile{serial: 1, preSkip: 312, trim: 200}
	b := opusFile{serial: 2, preSkip: 1000, origin: 7777, perPage: 4}
	first, _ := readAll(openBytes(t, a.bytes(packets[:20])))
	second, _ := readAll(openBytes(t, b.bytes(packets[20:])))
	c := opusFile{serial: 3}
	third, _ := readAll(openBytes(t, c.bytes(packets[:3])))
	want := slices.Concat(first, second, third)
	s := openBytes(t, slices.Concat(a.bytes(packets[:20]), b.bytes(packets[20:]), c.bytes(packets[:3])))
	checkLen(t, s, len(want)/2, true)
	got, err := readAll(s)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("%d samples, want %d, %v", len(got), len(want), err)
	}
	checkSeeks(t, s, want)

	// A link of another channel count ends the stream with an error.
	mono := opusFile{serial: 4, channels: 1}
	s = openBytes(t, slices.Concat(a.bytes(packets[:20]), mono.bytes(packets[:5]), c.bytes(packets[:3])))
	checkLen(t, s, len(first)/2, false)
	got, err = readAll(s)
	if !errors.Is(err, errors.ErrUnsupported) || !slices.Equal(got, first) {
		t.Fatalf("%d samples, want %d, %v", len(got), len(first), err)
	}
	if err := s.SeekFrame(0); err != nil {
		t.Fatal(err)
	}
	if got, _ = readAll(s); !slices.Equal(got, first) {
		t.Fatal("different after seeking back")
	}
}

func TestOggOpusMultiplexed(t *testing.T) {
	packets := opusPackets(t)
	audio := opusFile{serial: 1, preSkip: 312}.pages(packets)
	w := &oggtest.Writer{Serial: 9}
	pages := [][]byte{w.Packets(oggtest.BOS, 0, []byte("\x80theora")), audio[0], w.Packets(0, 0, make([]byte, 40)), audio[1]}
	for i, p := range audio[2:] {
		pages = append(pages, p, w.Packets(0, int64(i), make([]byte, 3000)))
	}
	want, _ := readAll(openBytes(t, bytes.Join(audio, nil)))
	s := openBytes(t, bytes.Join(pages, nil))
	checkLen(t, s, len(want)/2, true)
	got, err := readAll(s)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("%d samples, want %d, %v", len(got), len(want), err)
	}
	checkSeeks(t, s, want)
}

func TestOggOpusLostPage(t *testing.T) {
	packets := opusPackets(t)
	pages := opusFile{preSkip: 312}.pages(packets)
	whole := bytes.Join(pages, nil)
	want, _ := readAll(openBytes(t, whole))
	damaged := bytes.Clone(pages[12])
	damaged[len(damaged)-1] ^= 1
	for name, b := range map[string][]byte{
		"lost":    slices.Concat(bytes.Join(pages[:12], nil), bytes.Join(pages[13:], nil)),
		"damaged": slices.Concat(bytes.Join(pages[:12], nil), damaged, bytes.Join(pages[13:], nil)),
	} {
		s := openBytes(t, b)
		got, err := readAll(s)
		if err != nil || len(got) != len(want) {
			t.Fatalf("%s: %d samples, want %d, %v", name, len(got), len(want), err)
		}
		// Page 12 holds packet 10: silence stands in for it, and the
		// timeline stays.
		from := 2 * (10*960 - 312)
		if !slices.Equal(got[:from], want[:from]) || !slices.Equal(got[from:from+1920], make([]float32, 1920)) {
			t.Fatalf("%s: wrong audio around the gap", name)
		}
		if places, frames := s.Skipped(); places != 1 || frames != 960 {
			t.Fatalf("%s: skipped %d places, %d frames", name, places, frames)
		}
		if _, err := readAll(openBytes(t, b, oneaudio.Strict())); !errors.Is(err, oneaudio.ErrFormat) {
			t.Fatalf("%s: strict: %v", name, err)
		}
	}
	// Cut anywhere, the file gives the start of the audio or fails to open.
	for n := 0; n < len(whole); n += 97 {
		s, err := oneaudio.Open(bytes.NewReader(whole[:n]))
		if err != nil {
			if !errors.Is(err, oneaudio.ErrFormat) && !errors.Is(err, errors.ErrUnsupported) {
				t.Fatalf("cut at %d: %v", n, err)
			}
			continue
		}
		got, err := readAll(s)
		if err != nil || len(got) > len(want) || !slices.Equal(got, want[:len(got)]) {
			t.Fatalf("cut at %d: %d samples, %v", n, len(got), err)
		}
	}
}

// Granule positions and headers that lie must cost neither time nor memory.
func TestOggOpusHostile(t *testing.T) {
	packets := opusPackets(t)
	head := opusFile{}.pages(packets)

	// A granule position far past the audio is a gap longer than allowed.
	w := &oggtest.Writer{}
	lie := slices.Concat(w.Packets(oggtest.BOS, 0, oggtest.OpusHead(2, 0, 0)), w.Packets(0, 0, oggtest.OpusTags),
		w.Packets(0, 960, packets[0]), w.Packets(oggtest.EOS, 1<<62, packets[1]))
	_, err := readAll(openBytes(t, lie))
	if !errors.Is(err, oneaudio.ErrLimit) {
		t.Fatal(err)
	}

	// A comment header that never ends.
	w = &oggtest.Writer{}
	endless := w.Packets(oggtest.BOS, 0, oggtest.OpusHead(2, 0, 0))
	full := bytes.Repeat([]byte{255}, 255)
	body := make([]byte, 255*255)
	copy(body, oggtest.OpusTags)
	endless = append(endless, w.Raw(0, -1, full, body)...)
	for range 40 {
		endless = append(endless, w.Raw(oggtest.Continued, -1, full, body)...)
	}
	_, err = oneaudio.Open(bytes.NewReader(endless), oneaudio.WithLimits(oneaudio.Limits{MaxHeaderBytes: 1 << 20}))
	if !errors.Is(err, oneaudio.ErrLimit) {
		t.Fatal(err)
	}

	// Many tiny links.
	var chain []byte
	for i := range 3000 {
		chain = append(chain, opusFile{serial: uint32(i)}.bytes(packets[:1])...)
	}
	got, err := readAll(openBytes(t, chain))
	if err != nil || len(got) != 3000*1920 {
		t.Fatal(len(got), err)
	}

	for name, c := range map[string]struct {
		b    []byte
		kind error
	}{
		"no comment header": {slices.Concat(head[0], head[2]), oneaudio.ErrFormat},
		"headers only":      {head[0], oneaudio.ErrFormat},
		"bad OpusHead":      {(&oggtest.Writer{}).Packets(oggtest.BOS, 0, []byte("OpusHead\x01\x00")), oneaudio.ErrFormat},
	} {
		if _, err := oneaudio.Open(bytes.NewReader(c.b)); !errors.Is(err, c.kind) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestOggOpusNoAllocations(t *testing.T) {
	packets := opusPackets(t)
	var long [][]byte
	for range 10 {
		long = append(long, packets...)
	}
	s := openBytes(t, opusFile{preSkip: 312, perPage: 3}.bytes(long))
	buf := make([]float32, 2*960)
	read := func() {
		if _, err := s.Read(buf); err != nil {
			t.Fatal(err)
		}
	}
	for range 100 {
		read()
	}
	if n := testing.AllocsPerRun(300, read); n != 0 {
		t.Errorf("%v allocations per Read", n)
	}
}

func FuzzOpenOggOpus(f *testing.F) {
	packets := opusPackets(f)[:4]
	a := opusFile{serial: 1, preSkip: 312, trim: 10}.bytes(packets)
	b := opusFile{serial: 2, perPage: 2}.bytes(packets)
	f.Add(a, int64(100))
	f.Add(slices.Concat(a, b), int64(4000))
	f.Add(a[:len(a)-3], int64(0))
	broken := opusFile{serial: 2}.pages(packets)
	f.Add(slices.Concat(a, broken[0], broken[2]), int64(100))
	f.Fuzz(func(t *testing.T, data []byte, at int64) {
		s, err := oneaudio.Open(bytes.NewReader(data), oneaudio.WithLimits(oneaudio.Limits{MaxSilence: 1e9}))
		if err != nil {
			return
		}
		buf := make([]float32, 960*s.Format().Channels)
		for pass := range 2 {
			for range 3000 {
				if _, err := s.Read(buf); err != nil {
					break
				}
			}
			if pass == 0 && at >= 0 {
				s.SeekFrame(at)
			}
		}
	})
}

// A malformed packet in the middle of a page costs its own place on the
// timeline, not that of the packets before it on the same page.
func TestOggOpusMalformedPacket(t *testing.T) {
	packets := opusPackets(t)
	good := linear(t, packets[:10])
	packets[10] = []byte{packets[10][0]&0xfc | 1, 1, 2, 3} // code 1 with an odd length
	file := opusFile{perPage: 4}
	// opusFile counts 960 frames for every packet, the malformed one included.
	b := file.bytes(packets)
	s := openBytes(t, b)
	checkLen(t, s, 960*len(packets), true)
	got, err := readAll(s)
	if err != nil || len(got) != 2*960*len(packets) {
		t.Fatalf("%d samples, %v", len(got), err)
	}
	if !slices.Equal(got[:len(good)], good) {
		t.Fatal("the audio before the malformed packet changed")
	}
	if !slices.Equal(got[len(good):len(good)+2*960], make([]float32, 2*960)) {
		t.Fatal("no silence in the malformed packet's place")
	}
	if places, frames := s.Skipped(); places != 1 || frames != 960 {
		t.Fatalf("skipped %d places, %d frames", places, frames)
	}
	got, err = readAll(openBytes(t, b, oneaudio.Strict()))
	if !errors.Is(err, oneaudio.ErrFormat) || !slices.Equal(got, good) {
		t.Fatalf("strict: %d samples, %v", len(got), err)
	}
}

// A later link that cannot be read ends playback after what came before it,
// and reading does not go round on the same damage.
func TestOggOpusBrokenLink(t *testing.T) {
	packets := opusPackets(t)[:10]
	first := opusFile{serial: 1}.bytes(packets)
	second := opusFile{serial: 2}.pages(packets)
	for name, rest := range map[string][]byte{
		"cut in its headers": slices.Concat(second[0], second[1][:20]),
		"no comment header":  slices.Concat(second[0], second[2]),
		"bad first granule":  opusFile{serial: 2, origin: -500, perPage: 4}.bytes(packets),
	} {
		b := slices.Concat(first, rest)
		got, err := readAll(openBytes(t, b))
		if err != nil || len(got) != 2*960*len(packets) {
			t.Fatalf("%s: %d samples, %v", name, len(got), err)
		}
		if _, err = readAll(openBytes(t, b, oneaudio.Strict())); !errors.Is(err, oneaudio.ErrFormat) {
			t.Fatalf("%s: strict: %v", name, err)
		}
	}
}

// RFC 7845 4.5: a granule position before the start of the stream is invalid.
func TestOggOpusBadStart(t *testing.T) {
	packets := opusPackets(t)[:10]
	for name, b := range map[string][]byte{
		"first page": opusFile{origin: -500, perPage: 4}.bytes(packets),
		"last page":  opusFile{preSkip: 312, trim: 700}.bytes(packets[:1]),
	} {
		if _, err := oneaudio.Open(bytes.NewReader(b)); !errors.Is(err, oneaudio.ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Links of a few bytes each, every one with another channel mapping, must not
// cost a decoder apiece.
func TestOggOpusManyLinks(t *testing.T) {
	var b []byte
	for i := range 2000 {
		head := append(oggtest.OpusHead(2, 0, 0)[:18], 1, 2, byte(2*(i%2)), 0, 1) // two streams, coupled or not
		w := &oggtest.Writer{Serial: uint32(i)}
		b = append(b, w.Packets(oggtest.BOS, 0, head)...)
		b = append(b, w.Packets(0, 0, oggtest.OpusTags)...)
	}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	got, err := readAll(openBytes(t, b))
	runtime.ReadMemStats(&after)
	if err != nil || len(got) != 0 {
		t.Fatal(len(got), err)
	}
	if n := after.TotalAlloc - before.TotalAlloc; n > 32<<20 {
		t.Fatalf("%d bytes allocated for %d bytes of input", n, len(b))
	}
}
