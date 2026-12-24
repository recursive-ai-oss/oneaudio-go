package oneaudio_test

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"recursiveai.org/go/oneaudio"
	"recursiveai.org/go/oneaudio/internal/oggtest"
)

// A file may hold any number of packets of which nothing is heard, and one call
// meets them all: they must not be decoded.

// check reads s from the start and after a seek, and bounds the packets each
// takes.
func checkWork(t *testing.T, s *oneaudio.Stream, want []float32, wantErr error, most int) {
	t.Helper()
	n := oneaudio.CountDecodes(s)
	for _, at := range []int{0, len(want) / s.Format().Channels / 2} {
		if err := s.SeekFrame(int64(at)); err != nil {
			t.Fatal(err)
		}
		*n = 0
		got, err := readAll(s)
		ch := s.Format().Channels
		// Opus seeks are close, not exact.
		exact := at == 0 || s.Format().Codec == oneaudio.Vorbis
		if !errors.Is(err, wantErr) || wantErr == nil &&
			(len(got) != len(want)-at*ch || exact && !slices.Equal(got, want[at*ch:])) {
			t.Fatalf("from %d: %d samples differ from the file alone, %v", at, len(got), err)
		}
		if *n > most {
			t.Errorf("from %d: %d packets decoded, want at most %d", at, *n, most)
		}
	}
}

// vorbisHeaders starts a stream of the packets' headers.
func vorbisHeaders(serial uint32, packets [][]byte) (*oggtest.Writer, []byte) {
	w := &oggtest.Writer{Serial: serial}
	return w, slices.Concat(w.Packets(oggtest.BOS, 0, packets[0]), w.Packets(0, 0, packets[1], packets[2]))
}

func TestVorbisBeforeStartNotDecoded(t *testing.T) {
	file := fileBytes(t, "vorbis/testdata/stereo.ogg")
	packets := oggPackets(t, file)
	alone := openBytes(t, file)
	n := oneaudio.CountDecodes(alone)
	want, err := readAll(alone)
	if err != nil {
		t.Fatal(err)
	}
	// Links whose only audio page says granule position 0: all of it lies
	// before the link (Vorbis I A.2).
	var chain []byte
	for i := range 50 {
		w, head := vorbisHeaders(uint32(100+i), packets)
		chain = slices.Concat(chain, head, w.Packets(0, 0, packets[3:]...))
	}
	checkWork(t, openBytes(t, slices.Concat(chain, file)), want, nil, *n)
}

func TestVorbisAfterEndAndLostPagesNotDecoded(t *testing.T) {
	packets := oggPackets(t, fileBytes(t, "vorbis/testdata/stereo.ogg"))
	audio := packets[3:]
	full, _ := vorbisLinear(t, packets)

	// The stream ends at frame 1, packets follow, and a last page says that
	// it is long.
	w, file := vorbisHeaders(1, packets)
	file = append(file, w.Packets(oggtest.EOS, 1, audio[0], audio[1])...)
	for range 20 {
		file = append(file, w.Packets(0, -1, audio...)...)
	}
	file = append(file, w.Packets(0, 1<<30)...)
	checkWork(t, openBytes(t, file), full[:2], nil, 2)

	// A page for each packet, with a page missing before every one.
	_, file = vorbisHeaders(1, packets)
	for i := range 200 {
		p := audio[i%len(audio)]
		file = append(file, oggtest.Page(0, int64(i), 1, uint32(2+2*i), []byte{byte(len(p))}, p)...)
	}
	s := openBytes(t, file)
	n := oneaudio.CountDecodes(s)
	if _, err := readAll(s); err != nil || *n != 0 {
		t.Fatalf("%d packets decoded, %v", *n, err)
	}
}

func TestOpusBeforeStartNotDecoded(t *testing.T) {
	packets := opusPackets(t)
	last := opusFile{serial: 1000, preSkip: 312}
	alone := openBytes(t, last.bytes(packets))
	n := oneaudio.CountDecodes(alone)
	want, err := readAll(alone)
	if err != nil {
		t.Fatal(err)
	}
	// Links no longer than their pre-skip (RFC 7845 4.2).
	var chain []byte
	for i := range 50 {
		chain = append(chain, opusFile{serial: uint32(1 + i), preSkip: 65535}.bytes(packets)...)
	}
	checkWork(t, openBytes(t, append(chain, last.bytes(packets)...)), want, nil, *n)
}

// The packets put off are decoded once one that is heard follows, so the
// samples are those of decoding them all.
func TestOpusPreSkipExact(t *testing.T) {
	packets := opusPackets(t)
	got, err := readAll(openBytes(t, opusFile{preSkip: 20000}.bytes(packets)))
	if err != nil || !slices.Equal(got, linear(t, packets)[2*20000:]) {
		t.Fatalf("%d samples differ from decoding every packet, %v", len(got), err)
	}
}

// Links with setup headers of their own, of which the decoder keeps one at a
// time.
func TestVorbisChainOfSetups(t *testing.T) {
	file := fileBytes(t, "vorbis/testdata/stereo.ogg")
	packets := oggPackets(t, file)
	other := slices.Clone(packets)
	other[2] = append(bytes.Clone(packets[2]), 0) // after the framing bit
	second := bytes.Join(vorbisPages(t, other, 7, 4, 0, 0), nil)
	one, err := readAll(openBytes(t, file))
	if err != nil {
		t.Fatal(err)
	}
	two, err := readAll(openBytes(t, second))
	if err != nil {
		t.Fatal(err)
	}
	third := bytes.Join(vorbisPages(t, packets, 8, 40, 0, 0), nil)
	three, err := readAll(openBytes(t, third))
	if err != nil {
		t.Fatal(err)
	}
	s := openBytes(t, slices.Concat(file, second, third))
	got, err := readAll(s)
	if err != nil || !slices.Equal(got, slices.Concat(one, two, three)) {
		t.Fatalf("%d samples, %v", len(got), err)
	}
	checkExactSeeks(t, s, got)
}

// The end of a link may trim many packets (here all 40 of its last page, or
// half of them). The next link comes out whole and nothing counts as missing.
func TestEndTrimOverPackets(t *testing.T) {
	file := fileBytes(t, "vorbis/testdata/stereo.ogg")
	packets := oggPackets(t, file)
	want, err := readAll(openBytes(t, file))
	if err != nil {
		t.Fatal(err)
	}
	full, _ := vorbisLinear(t, packets)
	for _, end := range []int{0, len(full) / 4} {
		w, link := vorbisHeaders(1, packets)
		link = append(link, w.Packets(oggtest.EOS, int64(end), packets[3:]...)...)
		s := openBytes(t, slices.Concat(link, file), oneaudio.Strict())
		all := slices.Concat(full[:2*end], want)
		checkLen(t, s, len(all)/2, true)
		got, err := readAll(s)
		if places, frames := s.Skipped(); err != nil || !slices.Equal(got, all) || places != 0 || frames != 0 {
			t.Fatalf("end %d: %d samples, want %d, skipped %d/%d, %v", end, len(got), len(all), places, frames, err)
		}
		checkExactSeeks(t, s, all)
	}
}

// A later link's setup header that is broken, or too large, must leave the
// stream usable, or end it with an error: also where the links are too many to
// index, so that each is first read when playing reaches it.
func TestVorbisSetupFailureLaterInChain(t *testing.T) {
	file := fileBytes(t, "vorbis/testdata/stereo.ogg")
	packets := oggPackets(t, file)
	want, err := readAll(openBytes(t, file))
	if err != nil {
		t.Fatal(err)
	}
	with := func(setup []byte) []byte {
		p := slices.Clone(packets)
		p[2] = setup
		// The setup header goes on as many pages as it needs.
		w := &oggtest.Writer{Serial: 9}
		b := slices.Concat(w.Packets(oggtest.BOS, 0, p[0]), w.Packets(0, 0, p[1]))
		for rest, flags := p[2], byte(0); ; flags = 1 { // a continued page
			if len(rest) < 255*255 {
				b = append(b, w.Packets(flags, 0, rest)...)
				break
			}
			b = append(b, w.Raw(flags, -1, bytes.Repeat([]byte{255}, 255), rest[:255*255])...)
			rest = rest[255*255:]
		}
		return append(b, w.Packets(oggtest.EOS, 1000, p[3:6]...)...)
	}
	broken := with(packets[2][:len(packets[2])/2])
	large := with(append(bytes.Clone(packets[2]), make([]byte, 100<<10)...))
	short := func(serial int) []byte {
		w, b := vorbisHeaders(uint32(serial), packets)
		return append(b, w.Packets(oggtest.EOS, 128, packets[3:5]...)...)
	}
	// Another serial number than the first link, as a chain must have.
	last := bytes.Join(vorbisPages(t, packets, 8, 40, 0, 0), nil)
	var many []byte
	for i := range 1030 {
		many = append(many, short(100+i)...)
	}
	mono := fileBytes(t, "vorbis/testdata/mono.ogg")
	limits := oneaudio.WithLimits(oneaudio.Limits{MaxHeaderBytes: 64 << 10})
	for name, data := range map[string][]byte{
		"broken":              slices.Concat(file, broken, last),
		"large":               slices.Concat(file, large, last),
		"broken, not indexed": slices.Concat(many, broken, last),
		"large, not indexed":  slices.Concat(many, large, last),
		// Its setup is read before the link is turned down.
		"mono":              slices.Concat(file, mono, last),
		"mono, not indexed": slices.Concat(many, mono, last),
	} {
		s, err := oneaudio.Open(bytes.NewReader(data), limits)
		if err != nil {
			// A link over a limit found while indexing fails Open.
			if name != "large" || !errors.Is(err, oneaudio.ErrLimit) {
				t.Fatal(name, "open:", err)
			}
			continue
		}
		first, firstErr := readAll(s)
		if len(first) == 0 {
			t.Fatal(name, "nothing read", firstErr)
		}
		for _, at := range []int{0, len(first) / 4, len(first)/2 - 1, 0} {
			if err := s.SeekFrame(int64(at)); err != nil {
				t.Fatal(name, err)
			}
			got, err := readAll(s)
			if !slices.Equal(got, first[2*at:]) || (err == nil) != (firstErr == nil) {
				t.Fatalf("%s: from %d: %d samples, %v; first %v", name, at, len(got), err, firstErr)
			}
		}
		if strings.HasSuffix(name, "not indexed") {
			if n, exact := s.Len(); exact {
				t.Fatal(name, "indexed", n)
			}
		} else if !slices.Equal(first[:len(want)], want) {
			t.Fatal(name, "the first link differs")
		}
		t.Log(name, len(first)/2, firstErr)
	}
}

// A reader that fails part way through a seek, which by then may have parsed
// another link's headers, leaves a stream that reads nothing until a seek
// succeeds.
func TestVorbisFailedSeekInChain(t *testing.T) {
	packets := oggPackets(t, fileBytes(t, "vorbis/testdata/stereo.ogg"))
	var data []byte
	for i := range 1030 { // too many to index
		p := slices.Clone(packets)
		if i == 0 {
			p[2] = append(bytes.Clone(p[2]), 0)
		}
		w, b := vorbisHeaders(uint32(100+i), p)
		data = append(data, append(b, w.Packets(oggtest.EOS, 128, p[3:5]...)...)...)
	}
	for reads := 0; ; reads++ {
		r := &failingReader{Reader: bytes.NewReader(data), left: -1}
		s, err := oneaudio.Open(r)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]float32, 2*1000) // into the eighth link
		first, err := s.Read(buf)
		if first != 1000 || err != nil {
			t.Fatal(first, err)
		}
		want := slices.Clone(buf)
		r.left = reads
		seekErr := s.SeekFrame(0)
		if seekErr != nil {
			if n, err := s.Read(buf); n != 0 || err == nil {
				t.Fatal("read after a failed seek:", n, err)
			}
		}
		r.left = -1
		if err := s.SeekFrame(0); err != nil {
			t.Fatal(err)
		}
		if n, err := s.Read(buf); n != 1000 || err != nil || !slices.Equal(buf, want) {
			t.Fatalf("after %d reads: %d frames, %v", reads, n, err)
		}
		if seekErr == nil {
			if reads == 0 {
				t.Fatal("the seek read nothing")
			}
			return
		}
	}
}

// failingReader fails every read once left of them have been made.
type failingReader struct {
	*bytes.Reader
	left int // or -1 for no failure
}

func (r *failingReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, errors.New("read failed")
	}
	if r.left > 0 {
		r.left--
	}
	return r.Reader.Read(p)
}
