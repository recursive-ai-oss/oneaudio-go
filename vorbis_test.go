package oneaudio_test

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"slices"
	"testing"
	"time"

	"recursiveai.org/go/oneaudio"
	"recursiveai.org/go/oneaudio/internal/oggtest"
	"recursiveai.org/go/oneaudio/ogg"
)

func fileBytes(t testing.TB, name string) []byte {
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// oggPackets returns every packet of a file with one logical stream.
func oggPackets(t testing.TB, file []byte) (packets [][]byte) {
	r := ogg.NewReader(bytes.NewReader(file))
	var a ogg.Assembler
	var p ogg.Page
	for {
		if err := r.Next(&p); err == io.EOF {
			return packets
		} else if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Add(&p); err != nil {
			t.Fatal(err)
		}
		for {
			packet, ok := a.Next()
			if !ok {
				break
			}
			packets = append(packets, bytes.Clone(packet))
		}
	}
}

func vorbisConfig(h [][]byte) []byte {
	b := []byte{2}
	for _, p := range h[:2] {
		n := len(p)
		for ; n >= 255; n -= 255 {
			b = append(b, 255)
		}
		b = append(b, byte(n))
	}
	return slices.Concat(b, h[0], h[1], h[2])
}

// vorbisLinear decodes the audio packets as they come, without trimming, and
// returns how many frames each gave.
func vorbisLinear(t testing.TB, packets [][]byte) (out []float32, frames []int) {
	d, err := oneaudio.NewDecoder(oneaudio.Vorbis, vorbisConfig(packets))
	if err != nil {
		t.Fatal(err)
	}
	ch := d.Format().Channels
	buf := make([]float32, d.MaxFrames()*ch)
	for _, p := range packets[3:] {
		n, err := d.Decode(p, buf)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, buf[:n*ch]...)
		frames = append(frames, n)
	}
	return out, frames
}

// vorbisPages puts the audio packets perPage to a page. shift is added to
// every granule position, and trim taken from the last.
func vorbisPages(t testing.TB, packets [][]byte, serial uint32, perPage int, shift, trim int) (pages [][]byte) {
	_, frames := vorbisLinear(t, packets)
	w := oggtest.Writer{Serial: serial}
	pages = append(pages, w.Packets(oggtest.BOS, 0, packets[0]), w.Packets(0, 0, packets[1], packets[2]))
	granule := shift
	for i := 3; i < len(packets); i += perPage {
		end := min(i+perPage, len(packets))
		for _, n := range frames[i-3 : end-3] {
			granule += n
		}
		flags, g := byte(0), granule
		if end == len(packets) {
			flags, g = oggtest.EOS, granule-trim
		}
		pages = append(pages, w.Packets(flags, int64(g), packets[i:end]...))
	}
	return pages
}

func checkExactSeeks(t *testing.T, s *oneaudio.Stream, all []float32) {
	t.Helper()
	ch := s.Format().Channels
	frames := len(all) / ch
	buf := make([]float32, ch*3000)
	for _, at := range []int{frames / 2, 0, 1, 127, 1024, frames - 1, frames / 3 * 2, 4097, frames, frames + 5} {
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
		if n != min(3000, frames-at) || !slices.Equal(buf[:n*ch], all[at*ch:(at+n)*ch]) {
			t.Fatalf("seek %d: %d frames differ from the linear read, %v", at, n, err)
		}
	}
}

func TestOggVorbis(t *testing.T) {
	for _, c := range []struct {
		name            string
		rate, ch, total int
	}{
		{"mono", 44100, 1, 22050},
		{"stereo", 44100, 2, 22050},
		{"six", 48000, 6, 14400},
	} {
		s := openBytes(t, fileBytes(t, "vorbis/testdata/"+c.name+".ogg"))
		if f := s.Format(); f.Codec != oneaudio.Vorbis || f.SampleRate != c.rate || f.Channels != c.ch {
			t.Fatalf("%s: format %+v", c.name, f)
		}
		checkLen(t, s, c.total, true)
		all, err := readAll(s)
		if n, _ := s.Skipped(); err != nil || len(all) != c.total*c.ch || n != 0 {
			t.Fatalf("%s: %d samples, %d skipped, %v", c.name, len(all), n, err)
		}
		checkExactSeeks(t, s, all)
	}
}

// The test files hold known tones, which fix the channel order: WAVE order is
// front left, front right, centre, low frequency, back left, back right.
func TestVorbisChannelOrder(t *testing.T) {
	all, err := readAll(openBytes(t, fileBytes(t, "vorbis/testdata/six.ogg")))
	if err != nil {
		t.Fatal(err)
	}
	for c, hz := range []float64{220, 330, 440, 55, 550, 660} {
		var sin, cos float64
		for i := 2000; i < 12000; i++ {
			w := 2 * math.Pi * hz * float64(i) / 48000
			sin += math.Sin(w) * float64(all[6*i+c])
			cos += math.Cos(w) * float64(all[6*i+c])
		}
		if a := math.Hypot(sin, cos) / 5000; math.Abs(a-0.3) > 0.06 {
			t.Errorf("channel %d: %v Hz at %v, want 0.3", c, hz, a)
		}
	}
}

func TestOggVorbisTrim(t *testing.T) {
	packets := oggPackets(t, fileBytes(t, "vorbis/testdata/stereo.ogg"))
	full, _ := vorbisLinear(t, packets)
	n := len(full) / 2
	for name, c := range map[string]struct {
		perPage, shift, trim int
		from, to             int
	}{
		"plain":        {perPage: 5, to: n},
		"end trimmed":  {perPage: 4, trim: 100, to: n - 100},
		"start cut":    {perPage: 4, shift: -96, from: 96, to: n},
		"later origin": {perPage: 4, shift: 100000, to: n},
	} {
		s := openBytes(t, bytes.Join(vorbisPages(t, packets, 1, c.perPage, c.shift, c.trim), nil))
		want := full[2*c.from : 2*c.to]
		got, err := readAll(s)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s: %d samples, want %d, %v", name, len(got), len(want), err)
		}
		checkLen(t, s, len(want)/2, true)
		checkExactSeeks(t, s, got)
	}
}

func TestOggVorbisLong(t *testing.T) {
	// Long enough that seeking has to bisect.
	packets := oggPackets(t, fileBytes(t, "vorbis/testdata/stereo.ogg"))
	long := slices.Clone(packets)
	for range 40 {
		long = append(long, packets[3:]...)
	}
	for _, perPage := range []int{1, 30} {
		s := openBytes(t, bytes.Join(vorbisPages(t, long, 1, perPage, 0, 0), nil))
		all, err := readAll(s)
		if err != nil {
			t.Fatal(err)
		}
		checkExactSeeks(t, s, all)
	}
}

func TestOggVorbisChain(t *testing.T) {
	stereo := fileBytes(t, "vorbis/testdata/stereo.ogg")
	one, err := readAll(openBytes(t, stereo))
	if err != nil {
		t.Fatal(err)
	}
	// The same audio with another serial number and other block boundaries.
	packets := oggPackets(t, stereo)
	other := bytes.Join(vorbisPages(t, packets, 77, 3, 0, 500), nil)
	full, _ := vorbisLinear(t, packets)
	want := slices.Concat(one, full[:len(full)-1000])
	s := openBytes(t, slices.Concat(stereo, other))
	checkLen(t, s, len(want)/2, true)
	got, err := readAll(s)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("%d samples, want %d, %v", len(got), len(want), err)
	}
	checkExactSeeks(t, s, got)

	for _, next := range []string{"mono", "six"} {
		s := openBytes(t, slices.Concat(stereo, fileBytes(t, "vorbis/testdata/"+next+".ogg")))
		got, err := readAll(s)
		if !slices.Equal(got, one) || !isUnsupported(err) {
			t.Fatalf("%s after stereo: %d samples, %v", next, len(got), err)
		}
	}
}

func TestOggVorbisDamage(t *testing.T) {
	packets := oggPackets(t, fileBytes(t, "vorbis/testdata/stereo.ogg"))
	pages := vorbisPages(t, packets, 1, 4, 0, 0)
	all, err := readAll(openBytes(t, bytes.Join(pages, nil)))
	if err != nil {
		t.Fatal(err)
	}
	lost := bytes.Join(slices.Delete(slices.Clone(pages), 4, 5), nil)
	s := openBytes(t, lost)
	got, err := readAll(s)
	if places, _ := s.Skipped(); err != nil || len(got) != len(all) || places != 1 {
		t.Fatalf("a lost page: %d samples of %d, %d places, %v", len(got), len(all), places, err)
	}
	// Silence stands for the lost page and for the block that only primes the
	// overlap again; the rest is as before.
	_, frames := vorbisLinear(t, packets)
	from, to := 0, 0
	for i, n := range frames[:13] {
		if i < 8 {
			from += n
		}
		to += n
	}
	want := slices.Clone(all)
	clear(want[2*from : 2*to])
	if !slices.Equal(got, want) {
		t.Fatal("a lost page changed more than its own place")
	}
	if _, err := readAll(openBytes(t, lost, oneaudio.Strict())); err == nil {
		t.Fatal("a strict stream passed over a lost page")
	}
	// Every truncation and every early byte flipped: reading must end.
	file := fileBytes(t, "vorbis/testdata/mono.ogg")
	for i := 0; i < len(file); i += 7 {
		readToEnd(t, file[:i], 0)
		flipped := slices.Clone(file)
		flipped[i] ^= 0x41
		readToEnd(t, flipped, 100)
	}
	// The same with pages whose checksums hold, as only a made file's do.
	for i := range pages {
		readToEnd(t, bytes.Join(slices.Delete(slices.Clone(pages), i, i+1), nil), 3000)
		readToEnd(t, bytes.Join(slices.Insert(slices.Clone(pages), i, pages[i]), nil), 3000)
	}
}

func TestOggVorbisNoAllocations(t *testing.T) {
	s := openBytes(t, fileBytes(t, "vorbis/testdata/stereo.ogg"))
	buf := make([]float32, 2*200)
	read := func() {
		if _, err := s.Read(buf); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if n := testing.AllocsPerRun(60, read); n != 0 {
		t.Errorf("%v allocations per Read", n)
	}
}

// readToEnd opens data and reads it, seeks and reads again, failing if either
// does not end within what the input can hold.
func readToEnd(t testing.TB, data []byte, at int64) {
	// A millisecond of silence at most for each place of damage.
	s, err := oneaudio.Open(bytes.NewReader(data), oneaudio.WithLimits(oneaudio.Limits{MaxSilence: 1e6}))
	if err != nil {
		return
	}
	buf := make([]float32, 4096*s.Format().Channels)
	// A packet takes a byte at least and gives 65535 frames at most.
	most := 65535*(len(data)+1) + s.Format().SampleRate/1000 + 1
	for range 2 {
		total, ended := 0, false
		for range 20000 {
			n, err := s.Read(buf)
			total += n
			if err != nil {
				ended = true
				break
			}
			if n == 0 {
				t.Fatal("Read gave neither frames nor an error")
			}
		}
		if total > most || !ended && total < 20000 {
			t.Fatalf("reading does not end: %d frames from %d bytes", total, len(data))
		}
		s.SeekFrame(at)
	}
}

func fuzzOpen(f *testing.F, a, b []byte) {
	f.Add(a, int64(100))
	f.Add(slices.Concat(a, b), int64(4000))
	f.Add(slices.Concat(b, a), int64(20000))
	f.Add(a[:len(a)-3], int64(0))
	f.Add(slices.Concat(a[:len(a)/2], a[len(a)/2+100:]), int64(9000))
	f.Fuzz(func(t *testing.T, data []byte, at int64) {
		// An input that never ends would otherwise only stall the fuzzer.
		hung := time.AfterFunc(20*time.Second, func() { panic("reading does not end") })
		defer hung.Stop()
		readToEnd(t, data, at&(1<<62-1))
	})
}

func FuzzOpenOggVorbis(f *testing.F) {
	stereo := fileBytes(f, "vorbis/testdata/stereo.ogg")
	mono := fileBytes(f, "vorbis/testdata/mono.ogg")
	f.Add(bytes.Join(vorbisPages(f, oggPackets(f, mono), 9, 3, -96, 50), nil), int64(5000))
	fuzzOpen(f, stereo, mono)
}

func isUnsupported(err error) bool { return errors.Is(err, errors.ErrUnsupported) }
