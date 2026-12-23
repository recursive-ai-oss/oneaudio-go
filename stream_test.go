package oneaudio

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"slices"
	"testing"
	"time"

	"recursiveai.org/go/oneaudio/internal/core"
)

func packets(n int) []byte { return make([]byte, n) }

// plain is 10 stereo packets with 130 frames of delay and 75 of padding.
func plain() fakeFile {
	return fakeFile{channels: 2, delay: 130, length: 795, exact: true, kinds: packets(10)}
}

func open(t testing.TB, f fakeFile, opts ...Option) *Stream {
	t.Helper()
	s, err := Open(bytes.NewReader(f.bytes()), opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// readAll reads in pieces of the given number of samples.
func readAll(s *Stream, piece int) (out []float32, err error) {
	buf := make([]float32, piece)
	for {
		n, err := s.Read(buf)
		if n > 0 && err != nil {
			return out, errors.New("frames and an error together")
		}
		out = append(out, buf[:n*s.Format().Channels]...)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

// ramp is the expected stereo output for untrimmed frames [from, to).
func ramp(from, to int) (out []float32) {
	for i := from; i < to; i++ {
		out = append(out, float32(i), float32(i)+0.25)
	}
	return out
}

func TestReadAndTrim(t *testing.T) {
	want := ramp(130, 130+795)
	for _, piece := range []int{2, 7, 199, 4096} {
		s := open(t, plain())
		got, err := readAll(s, piece)
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("piece %d: %d samples, %v", piece, len(got), err)
		}
		if n, err := s.Read(make([]float32, 8)); n != 0 || err != io.EOF {
			t.Fatal("after the end:", n, err)
		}
		if n, exact := s.Len(); n != 795 || !exact {
			t.Fatal("Len:", n, exact)
		}
	}
	// An estimate never cuts, and an unknown length is -1.
	for _, length := range []int64{500, -1} {
		f := plain()
		f.length, f.exact = length, false
		s := open(t, f)
		if got, err := readAll(s, 64); err != nil || !slices.Equal(got, ramp(130, 1000)) {
			t.Fatal("estimate:", len(got), err)
		}
		if n, exact := s.Len(); n != length || exact {
			t.Fatal("Len:", n, exact)
		}
	}
}

func TestShortDst(t *testing.T) {
	s := open(t, plain())
	for _, n := range []int{0, 1} {
		if _, err := s.Read(make([]float32, n)); err != io.ErrShortBuffer {
			t.Fatal(n, err)
		}
	}
	if got, err := readAll(s, 3); err != nil || !slices.Equal(got, ramp(130, 925)) {
		t.Fatal("a short dst consumed audio:", err)
	}
}

func TestSeek(t *testing.T) {
	for _, exact := range []bool{true, false} {
		f := plain()
		f.exact = exact
		s := open(t, f)
		linear, err := readAll(s, 128)
		if err != nil {
			t.Fatal(err)
		}
		frames := len(linear) / 2
		for n := 0; n <= frames+250; n++ {
			if err := s.SeekFrame(int64(n)); err != nil {
				t.Fatal(err)
			}
			got, err := readAll(s, 90)
			if err != nil || !slices.Equal(got, linear[2*min(n, frames):]) {
				t.Fatalf("seek %d: %d samples, %v", n, len(got), err)
			}
		}
		if err := s.SeekFrame(1 << 62); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Read(make([]float32, 2)); err != io.EOF {
			t.Fatal(err)
		}
		if err := s.SeekFrame(-1); err == nil {
			t.Fatal("negative seek accepted")
		}
	}
}

// silenced is want with the untrimmed frames [from, to) of a plain file zeroed.
func silenced(from, to int) []float32 {
	out := ramp(130, 925)
	clear(out[2*(from-130) : 2*(to-130)])
	return out
}

func TestDamage(t *testing.T) {
	for _, kind := range []byte{bad, lost} {
		f := plain()
		f.kinds[5] = kind
		want := silenced(500, 600)
		s := open(t, f)
		got, err := readAll(s, 33)
		// The decoder lost its history, so what follows is the fake's -1 for
		// two packets.
		for i := 2 * (600 - 130); i < 2*(800-130); i++ {
			want[i] = -1
		}
		if err != nil || !slices.Equal(got, want) {
			t.Fatalf("kind %d: %d samples, %v", kind, len(got), err)
		}
		if places, frames := s.Skipped(); places != 1 || frames != 100 {
			t.Fatal("Skipped:", places, frames)
		}

		// A seek past the damage, and its pre-roll, does not meet it.
		if err := s.SeekFrame(700); err != nil {
			t.Fatal(err)
		}
		if got, err := readAll(s, 33); err != nil || !slices.Equal(got, ramp(830, 925)) {
			t.Fatal("after damage:", err)
		}
		if places, _ := s.Skipped(); places != 1 {
			t.Fatal("damage before the target was counted:", places)
		}

		s = open(t, f, Strict())
		got, err = readAll(s, 33)
		var e *Error
		if !errors.Is(err, ErrFormat) || !errors.As(err, &e) || e.Codec != fakeCodec {
			t.Fatal("strict:", err)
		}
		if !slices.Equal(got, ramp(130, 500)) {
			t.Fatal("strict: frames before the damage:", len(got)/2)
		}
		if _, again := s.Read(make([]float32, 2)); again != err {
			t.Fatal("error is not kept:", again)
		}
		if err := s.SeekFrame(0); err != nil {
			t.Fatal(err)
		}
		if n, err := s.Read(make([]float32, 2)); n != 1 || err != nil {
			t.Fatal("seek did not clear the error:", n, err)
		}
	}
}

func TestDamageAtEnd(t *testing.T) {
	f := plain()
	f.kinds[9] = lost
	s := open(t, f)
	if got, err := readAll(s, 64); err != nil || !slices.Equal(got, ramp(130, 900)) {
		t.Fatal(len(got), err)
	}
	if places, _ := s.Skipped(); places != 1 {
		t.Fatal(places)
	}
	if _, err := readAll(open(t, f, Strict()), 64); !errors.Is(err, ErrFormat) {
		t.Fatal(err)
	}
}

func TestMaxSilence(t *testing.T) {
	f := plain()
	f.kinds[4], f.kinds[6] = lost, lost
	// 150 frames at 8000 Hz: the first gap fits, the second does not.
	s := open(t, f, WithLimits(Limits{MaxSilence: 150 * time.Second / 8000}))
	if _, err := readAll(s, 64); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	if err := s.SeekFrame(400); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Read(make([]float32, 64)); n == 0 {
		t.Fatal("the limit did not start afresh:", err)
	}
}

func TestOpenAtOffsetAfterTags(t *testing.T) {
	tag := append([]byte("ID3\x04\x00\x00\x00\x00\x01\x00"), make([]byte, 128)...)
	r := bytes.NewReader(slices.Concat([]byte("outside"), tag, tag, plain().bytes()))
	r.Seek(7, io.SeekStart)
	s, err := Open(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SeekFrame(500); err != nil {
		t.Fatal(err)
	}
	if got, err := readAll(s, 64); err != nil || !slices.Equal(got, ramp(630, 925)) {
		t.Fatal(len(got), err)
	}
}

type closeSpy struct {
	*bytes.Reader
	closed bool
}

func (c *closeSpy) Close() error { c.closed = true; return nil }

func TestClose(t *testing.T) {
	r := &closeSpy{Reader: bytes.NewReader(plain().bytes())}
	s, err := Open(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil || r.closed {
		t.Fatal("Close:", err, r.closed)
	}
	if _, err := s.Read(make([]float32, 2)); !errors.Is(err, fs.ErrClosed) {
		t.Fatal(err)
	}
	if err := s.SeekFrame(0); !errors.Is(err, fs.ErrClosed) {
		t.Fatal(err)
	}
}

type failAfter struct {
	*bytes.Reader
	fail bool
}

var errDisk = errors.New("disk")

func (f *failAfter) Read(p []byte) (int, error) {
	if f.fail {
		return 0, errDisk
	}
	return f.Reader.Read(p)
}

func TestReadFailure(t *testing.T) {
	if _, err := Open(&failAfter{Reader: bytes.NewReader(nil), fail: true}); !errors.Is(err, errDisk) {
		t.Fatal(err)
	}
	r := &failAfter{Reader: bytes.NewReader(plain().bytes())}
	s, err := Open(r)
	if err != nil {
		t.Fatal(err)
	}
	r.fail = true
	if _, err := s.Read(make([]float32, 2)); !errors.Is(err, errDisk) {
		t.Fatal(err)
	}
}

func TestReadDoesNotAllocate(t *testing.T) {
	f := plain()
	f.kinds, f.length = packets(2000), -1
	f.exact = false
	s := open(t, f)
	buf := make([]float32, 300)
	s.Read(buf)
	if n := testing.AllocsPerRun(100, func() {
		if _, err := s.Read(buf); err != nil {
			t.Fatal(err)
		}
	}); n != 0 {
		t.Fatal(n, "allocations per Read")
	}
}

// A configuration that announces mono, with packets that turn out to be stereo
// at twice the rate.
func TestFormatFoundByFirstPacket(t *testing.T) {
	sbr := fakeFile{channels: 1, sbr: true, length: -1, kinds: packets(3)}
	first := sbr.bytes()[headerLen : headerLen+packetLen]

	for _, short := range []bool{false, true} {
		d, err := NewDecoder(fakeCodec, []byte{1})
		if err != nil {
			t.Fatal(err)
		}
		if f, n := d.Format(), d.MaxFrames(); f.Channels != 1 || f.SampleRate != 8000 || n != 200 {
			t.Fatal("before decoding:", f, n)
		}
		dst := make([]float32, d.MaxFrames()*max(2, d.Format().Channels))
		if short {
			dst = dst[:d.MaxFrames()*d.Format().Channels]
			if n, err := d.Decode(first, dst); n != 0 || err != io.ErrShortBuffer {
				t.Fatal(n, err)
			}
			if f := d.Format(); f.Channels != 2 || f.SampleRate != 16000 {
				t.Fatal("format after a short buffer:", f)
			}
			dst = make([]float32, d.MaxFrames()*d.Format().Channels)
		}
		if n, err := d.Decode(first, dst); n != 200 || err != nil || !slices.Equal(dst[:2*n], ramp(0, 200)) {
			t.Fatal(n, err)
		}
		if f := d.Format(); f.Channels != 2 || f.SampleRate != 16000 {
			t.Fatal("format:", f)
		}
		d.Reset()
		if f := d.Format(); f.Channels != 2 || f.SampleRate != 16000 || d.MaxFrames() != 200 {
			t.Fatal("after Reset:", f)
		}
	}

	s := open(t, sbr)
	if f := s.Format(); f.Channels != 2 || f.SampleRate != 16000 {
		t.Fatal("Stream format at Open:", f)
	}
	if got, err := readAll(s, 64); err != nil || !slices.Equal(got, ramp(0, 600)) {
		t.Fatal(len(got), err)
	}
}

func TestUnsupported(t *testing.T) {
	for _, in := range []string{"", "RIFF....WAVE", "ID3\x04\x00\x00\x7f\x7f\x7f\x7f"} {
		_, err := Open(bytes.NewReader([]byte(in)))
		var e *Error
		if !errors.Is(err, errors.ErrUnsupported) || !errors.As(err, &e) || e.Codec != 0 {
			t.Fatalf("%q: %v", in, err)
		}
	}
	for _, c := range []Codec{0, 250} {
		d, err := NewDecoder(c, nil)
		var e *Error
		if d != nil || !errors.Is(err, errors.ErrUnsupported) || !errors.As(err, &e) || e.Codec != c || e.Offset != -1 {
			t.Fatal(c, d, err)
		}
	}
	if d, err := NewDecoder(fakeCodec, nil); d != nil || !errors.Is(err, ErrFormat) {
		t.Fatal(d, err)
	}
}

func TestErrorText(t *testing.T) {
	err := &Error{Codec: FLAC, Offset: 12, Reason: "bad checksum", Err: ErrFormat}
	if got, want := err.Error(), "oneaudio: flac: invalid data at byte 12: bad checksum"; got != want {
		t.Fatalf("%q", got)
	}
}

func FuzzOpen(f *testing.F) {
	seed := plain()
	seed.kinds[3], seed.kinds[5] = bad, lost
	f.Add(seed.bytes(), int64(300))
	f.Add([]byte("ID3\x04\x00\x10\x00\x00\x00\x00FAKE"), int64(0))
	f.Add(fakeFile{channels: 1, sbr: true, delay: 1 << 30, length: 5, exact: true, kinds: packets(2)}.bytes(), int64(1))
	f.Fuzz(func(t *testing.T, data []byte, seek int64) {
		s, err := Open(bytes.NewReader(data))
		if err != nil {
			return
		}
		buf := make([]float32, 512)
		read := func() {
			// Trimmed packets give nothing, so output is bounded by input.
			for total := 0; ; {
				n, err := s.Read(buf)
				if err != nil {
					return
				}
				if total += n; n <= 0 || total > len(data)*fakeFrames+8000*60 {
					t.Fatal("Read does not end")
				}
			}
		}
		read()
		if s.SeekFrame(seek) == nil {
			read()
		}
	})
}

// scripted is a Demuxer that replays a list of packets and errors.
type scripted struct{ steps []any }

func (s *scripted) Next(p *core.Packet) error {
	if len(s.steps) == 0 {
		return io.EOF
	}
	step := s.steps[0]
	s.steps = s.steps[1:]
	if err, ok := step.(error); ok {
		return err
	}
	*p = step.(core.Packet)
	return nil
}

func (s *scripted) SeekTo(int64) error    { return nil }
func (s *scripted) Length() (int64, bool) { return -1, false }

func TestDamageWithoutAFullPacket(t *testing.T) {
	data := fakeFile{kinds: packets(2)}.bytes()[headerLen:]
	full := func(pos int64) core.Packet {
		return core.Packet{Data: data[:packetLen], Pos: pos, Frames: fakeFrames}
	}
	for name, tc := range map[string]struct {
		steps  []any
		frames int // silence expected
	}{
		"report before a packet of no frames": {[]any{errLost, core.Packet{Data: data[:packetLen]}, full(0)}, 0},
		"bad packet of no frames":             {[]any{core.Packet{}, full(0)}, 0},
		"jump that was not reported":          {[]any{full(0), full(150)}, 50},
	} {
		for _, strict := range []bool{false, true} {
			s, err := newStream(&scripted{tc.steps}, newFakeDecoder(2), core.Resolve(nil))
			if err != nil {
				t.Fatal(err)
			}
			s.strict = strict
			_, err = readAll(s, 64)
			places, frames := s.Skipped()
			if strict && !errors.Is(err, ErrFormat) {
				t.Error(name, "strict:", err)
			}
			if !strict && (err != nil || places != 1 || frames != int64(tc.frames)) {
				t.Error(name, places, frames, err)
			}
		}
	}
}

func TestPosition(t *testing.T) {
	s := open(t, plain())
	at := func(want int64) {
		t.Helper()
		if got := s.Position(); got != want {
			t.Fatalf("position %d, want %d", got, want)
		}
	}
	at(0)
	if _, err := s.Read(make([]float32, 14)); err != nil {
		t.Fatal(err)
	}
	at(7)
	for _, frame := range []int64{300, 5000, 0} {
		if err := s.SeekFrame(frame); err != nil {
			t.Fatal(err)
		}
		at(frame)
	}
	if _, err := readAll(s, 90); err != nil {
		t.Fatal(err)
	}
	at(795)
	s.SeekFrame(-1)
	s.Close()
	at(795)
}
