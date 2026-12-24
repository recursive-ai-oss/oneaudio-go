package oneaudio_test

import (
	"bytes"
	"errors"
	"slices"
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

	// The stream ends at frame 1, packets follow, and a last page says that
	// it is long.
	w, file := vorbisHeaders(1, packets)
	file = append(file, w.Packets(oggtest.EOS, 1, audio[0], audio[1])...)
	for range 20 {
		file = append(file, w.Packets(0, -1, audio...)...)
	}
	file = append(file, w.Packets(0, 1<<30)...)
	checkWork(t, openBytes(t, file, oneaudio.WithLimits(oneaudio.Limits{MaxSilence: 1e9})), nil, oneaudio.ErrLimit, 2)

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
