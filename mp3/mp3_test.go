package mp3_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"slices"
	"testing"

	"recursiveai.org/go/oneaudio"
	"recursiveai.org/go/oneaudio/mp3"
)

// The files in testdata were encoded with LAME from generated tones and clicks.
var files = []struct {
	name           string
	rate, channels int
	frames         int64 // of the source signal
	tag            int   // 1 if an Info frame records delay and padding
}{
	{"joint-44100-vbr", 44100, 2, 22050, 1},
	{"mono-22050-cbr", 22050, 1, 11025, 0},
	{"stereo-8000-low", 8000, 2, 4000, 0},
	{"free-32000", 32000, 2, 16000, 1},
}

func load(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".mp3")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// split cuts a clean stream into frames.
func split(t testing.TB, data []byte) (frames [][]byte) {
	t.Helper()
	free := 0
	for len(data) > 0 {
		h, err := mp3.ParseHeader(data)
		if err != nil {
			t.Fatal(err)
		}
		n := h.Size()
		if n == 0 {
			pad := 0
			if h.Padding {
				pad = 1
			}
			if free == 0 {
				free = bytes.Index(data[4:], data[:2]) + 4 - pad
			}
			n = free + pad
		}
		n = min(n, len(data))
		frames = append(frames, data[:n])
		data = data[n:]
	}
	return frames
}

func readAll(t testing.TB, s *oneaudio.Stream, piece int) []float32 {
	t.Helper()
	buf := make([]float32, piece)
	var out []float32
	for {
		n, err := s.Read(buf)
		out = append(out, buf[:n*s.Format().Channels]...)
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func open(t testing.TB, data []byte, opts ...oneaudio.Option) *oneaudio.Stream {
	t.Helper()
	s, err := oneaudio.Open(bytes.NewReader(data), opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestFiles(t *testing.T) {
	for _, f := range files {
		data := load(t, f.name)
		s := open(t, data, oneaudio.Strict())
		if got := s.Format(); got.SampleRate != f.rate || got.Channels != f.channels || got.Codec != oneaudio.MP3 {
			t.Fatal(f.name, got)
		}
		if f.tag == 0 {
			// Nothing says what to trim: whole frames come out.
			h, _ := mp3.ParseHeader(data)
			f.frames = int64(len(split(t, data)) * h.Samples())
		}
		if n, exact := s.Len(); n != f.frames || exact != (f.tag == 1) {
			t.Error(f.name, "Len", n, exact)
		}
		all := readAll(t, s, 4096)
		if int64(len(all)) != f.frames*int64(f.channels) {
			t.Error(f.name, "read", len(all)/f.channels)
		}
		if !slices.Equal(all, readAll(t, open(t, data), 7*f.channels+1)) {
			t.Error(f.name, "reading in pieces differs")
		}

		// Seeking gives exactly the linear samples.
		ch := f.channels
		buf := make([]float32, 700*ch)
		for at := f.frames; at >= 0; at -= 997 {
			for _, s := range []*oneaudio.Stream{s, open(t, data)} {
				if err := s.SeekFrame(at); err != nil {
					t.Fatal(err)
				}
				n, err := s.Read(buf)
				want := all[int(at)*ch : min(int(at)*ch+len(buf), len(all))]
				if err != nil && err != io.EOF || !slices.Equal(buf[:n*ch], want) {
					t.Fatal(f.name, "seek to", at, n, err)
				}
			}
		}

		// The packet decoder gives the same samples, untrimmed.
		d, err := oneaudio.NewDecoder(oneaudio.MP3, nil)
		if err != nil {
			t.Fatal(err)
		}
		var packets []float32
		dst := make([]float32, d.MaxFrames()*2)
		for _, p := range split(t, data)[f.tag:] {
			n, err := d.Decode(p, dst)
			if err != nil {
				t.Fatal(f.name, err)
			}
			packets = append(packets, dst[:n*ch]...)
		}
		if !bytes.Contains(floatBytes(packets), floatBytes(all)) {
			t.Error(f.name, "packets differ from the file")
		}
	}
}

func floatBytes(x []float32) []byte {
	b, err := binary.Append(nil, binary.LittleEndian, x)
	if err != nil {
		panic(err)
	}
	return b
}

// silent returns n frames of silence: a 128 kbit/s 44.1 kHz stereo header and
// zeros, which are side information for empty granules.
func silent(n int) []byte {
	frame := make([]byte, 417)
	copy(frame, []byte{0xff, 0xfb, 0x90, 0x00})
	return bytes.Repeat(frame, n)
}

// infoFrame is a frame with a Xing tag and a LAME extension.
func infoFrame(frames, delay, padding int) []byte {
	f := silent(1)
	b := append(f[:36], "Info"...)
	b = binary.BigEndian.AppendUint32(b, 1) // the frame count follows
	b = binary.BigEndian.AppendUint32(b, uint32(frames))
	b = append(b, "LAME3.100"...)
	b = append(b, make([]byte, 12)...)
	b = append(b, byte(delay>>4), byte(delay<<4|padding>>8), byte(padding))
	return f
}

func TestTagsAndLength(t *testing.T) {
	id3v2 := append([]byte{'I', 'D', '3', 4, 0, 0, 0, 0, 1, 0}, make([]byte, 128)...)
	id3v1 := append([]byte("TAG"), make([]byte, 125)...)
	ape := func(header bool) []byte {
		part := func(flags uint32) []byte {
			b := []byte("APETAGEX")
			for _, v := range []uint32{2000, 32 + 32, 1, flags, 0, 0} {
				b = binary.LittleEndian.AppendUint32(b, v)
			}
			return b
		}
		if header {
			return slices.Concat(part(0xa0000000), bytes.Repeat([]byte{'x'}, 32), part(0x80000000))
		}
		return slices.Concat(bytes.Repeat([]byte{'x'}, 32), part(0))
	}
	for name, c := range map[string]struct {
		data  []byte
		n     int64
		exact bool
	}{
		"bare":       {silent(10), 11520, false},
		"gapless":    {append(infoFrame(10, 576, 1000), silent(10)...), 11520 - 576 - 1000, true},
		"all tags":   {slices.Concat(id3v2, silent(10), ape(true), id3v1), 11520, false},
		"apev1":      {slices.Concat(silent(10), ape(false)), 11520, false},
		"tag inside": {slices.Concat(silent(5), id3v2, ape(true), silent(5)), 11520, false},
		"zeros":      {append(silent(10), make([]byte, 3000)...), 11520, false},
		"long zeros": {append(silent(10), make([]byte, 100000)...), 11520, false},
		"one frame":  {silent(1), 1152, false},
	} {
		s := open(t, c.data, oneaudio.Strict())
		if got := readAll(t, s, 1000); int64(len(got)) != 2*c.n {
			t.Error(name, "read", len(got)/2)
		}
		if n, exact := s.Len(); n != c.n || exact != c.exact {
			t.Error(name, "Len", n, exact)
		}
	}
	// A tag that promises less than the file holds, as after joining two
	// files, cuts nothing.
	short := infoFrame(3, 576, 0)
	binary.BigEndian.PutUint32(short[40:], 3) // flags: frames and bytes
	s := open(t, append(infoFrame(3, 576, 1000), silent(10)...))
	if n, exact := s.Len(); !exact || n != 3*1152-1576 {
		t.Fatal(n, exact)
	}
}

func TestDamage(t *testing.T) {
	frame := silent(1)
	// One frame with a broken header: the timeline keeps its place.
	data := silent(10)
	data[4*417] = 0
	s := open(t, data)
	if got := readAll(t, s, 4096); len(got) != 2*11520 {
		t.Fatal(len(got) / 2)
	}
	if places, frames := s.Skipped(); places != 1 || frames != 1152 {
		t.Fatal(places, frames)
	}
	if _, err := io.ReadAll(reader{open(t, data, oneaudio.Strict())}); !errors.Is(err, oneaudio.ErrFormat) {
		t.Fatal(err)
	}

	// Side information no stream may hold.
	for name, edit := range map[string]func(f []byte){
		"big_values":    func(f []byte) { f[4+4] = 0xff; f[4+5] = 0xff },
		"block type 0":  func(f []byte) { f[4+6] |= 0x04 },
		"part2_3":       func(f []byte) { f[4+2], f[4+3], f[4+9], f[4+10] = 0x0f, 0xff, 0xff, 0xff },
		"cut off frame": nil,
	} {
		bad := slices.Clone(frame)
		if edit != nil {
			edit(bad)
		} else {
			bad = bad[:100]
		}
		d := mp3.NewDecoder()
		dst := make([]float32, 2304)
		if _, err := d.Decode(frame, dst); err != nil {
			t.Fatal(err)
		}
		if n, err := d.Decode(bad, dst); n != 0 || !errors.Is(err, mp3.ErrFormat) {
			t.Error(name, n, err)
		}
		if n, err := d.Decode(frame, dst); n != 1152 || err != nil {
			t.Error(name, "after:", n, err)
		}
	}
}

// Two files of different rates joined end to end play as far as the first goes;
// a single header with another rate is only damage.
func TestRateChange(t *testing.T) {
	other := silent(5)
	for i := 0; i < len(other); i += 417 {
		other[i+2] = 0x94 // 48 kHz, 384 bytes
	}
	other = slices.Concat(other[:384], other[417:417+384], other[834:834+384])
	for name, tail := range map[string][]byte{"three frames": other, "one frame": other[:384]} {
		s := open(t, slices.Concat(silent(10), tail))
		buf := make([]float32, 4096)
		total := 0
		var err error
		for err == nil {
			var n int
			n, err = s.Read(buf)
			total += n
		}
		if total != 11520 || !errors.Is(err, errors.ErrUnsupported) {
			t.Error(name, total, err)
		}
		// A seek past the change succeeds, and reading reports it.
		if err := s.SeekFrame(20000); err != nil {
			t.Error(name, "seek:", err)
		}
		if n, err := s.Read(buf); n != 0 || !errors.Is(err, errors.ErrUnsupported) {
			t.Error(name, "after seek:", n, err)
		}
	}
	d := mp3.NewDecoder()
	dst := make([]float32, 2304)
	if _, err := d.Decode(silent(1), dst); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Decode(other[:384], dst); !errors.Is(err, errors.ErrUnsupported) {
		t.Error("packet:", err)
	}
}

// Zeros appended to a tagged file do not undo the trimming of its end.
func TestPaddedTaggedFile(t *testing.T) {
	tagged := infoFrame(10, 576, 1000)
	binary.BigEndian.PutUint32(tagged[40:], 3) // the frame and byte counts follow
	copy(tagged[48:], binary.BigEndian.AppendUint32(nil, 11*417))
	copy(tagged[52:], "LAME3.100")
	copy(tagged[73:], []byte{576 >> 4, 576&15<<4 | 1000>>8, 1000 & 255})
	for _, padding := range []int{2000, 100000} {
		s := open(t, slices.Concat(tagged, silent(10), make([]byte, padding)), oneaudio.Strict())
		const want = 11520 - 576 - 1000
		if got := readAll(t, s, 4096); len(got) != 2*want {
			t.Error(padding, "read", len(got)/2)
		}
		if n, exact := s.Len(); n != want || !exact {
			t.Error(padding, "Len", n, exact)
		}
	}
}

type reader struct{ s *oneaudio.Stream }

func (r reader) Read(p []byte) (int, error) {
	var buf [512]float32
	n, err := r.s.Read(buf[:])
	return min(n, len(p)), err
}

func TestDecoderContract(t *testing.T) {
	packets := split(t, load(t, "joint-44100-vbr"))[1:]
	d := mp3.NewDecoder()
	if f := d.Format(); f.SampleRate != 0 || f.Channels != 0 || d.MaxFrames() != 1152 {
		t.Fatal(f)
	}
	if n, err := d.Decode(packets[0], make([]float32, 100)); n != 0 || err != io.ErrShortBuffer {
		t.Fatal(n, err)
	}
	if f := d.Format(); f.SampleRate != 44100 || f.Channels != 2 {
		t.Fatal(f)
	}
	for _, p := range [][]byte{nil, {0xff}, []byte("not a frame")} {
		if _, err := d.Decode(p, make([]float32, 2304)); !errors.Is(err, mp3.ErrFormat) {
			t.Error(err)
		}
	}
	if _, err := d.Decode([]byte{0xff, 0xfd, 0x90, 0}, nil); !errors.Is(err, errors.ErrUnsupported) {
		t.Error("Layer II:", err)
	}
	small := mp3.NewDecoder(oneaudio.WithLimits(oneaudio.Limits{MaxPacketBytes: 10}))
	if _, err := small.Decode(packets[0], nil); !errors.Is(err, mp3.ErrLimit) {
		t.Error(err)
	}

	// Without the bit reservoir a frame is silent, not an error; after the
	// pre-roll the output is that of a linear decode.
	linear := make([][]float32, len(packets))
	for i, p := range packets {
		linear[i] = make([]float32, 2304)
		if _, err := d.Decode(p, linear[i]); err != nil {
			t.Fatal(err)
		}
	}
	silentFrames := 0
	for at := 1; at < len(packets); at++ {
		d.Reset()
		dst := make([]float32, 2304)
		if n, err := d.Decode(packets[at], dst); n != 1152 || err != nil {
			t.Fatal(at, n, err)
		}
		if packets[at][4] != 0 && slices.Equal(dst, make([]float32, 2304)) { // main_data_begin
			silentFrames++
		}
		d.Reset()
		for i := max(0, at-d.Preroll().Packets); i <= at; i++ {
			if _, err := d.Decode(packets[i], dst); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(dst, linear[at]) {
			t.Fatal("after pre-roll, frame", at)
		}
	}
	if silentFrames == 0 {
		t.Error("no frame needed the reservoir")
	}
}

func TestHostile(t *testing.T) {
	drain := func(data []byte) {
		s, err := oneaudio.Open(bytes.NewReader(data))
		if err != nil {
			return
		}
		buf := make([]float32, 4096)
		for total := 0; ; {
			n, err := s.Read(buf)
			if err != nil {
				break
			}
			if total += n; total > 1152*len(data) {
				t.Fatal("Read does not end")
			}
		}
		if err := s.SeekFrame(1 << 62); err != nil {
			t.Fatal(err)
		}
		s.Read(buf)
	}
	// Truncation everywhere, inside headers, side information, tags and data.
	for _, f := range files {
		data := load(t, f.name)
		for n := 0; n < len(data); n += 1 + n/100 {
			drain(data[:n])
			drain(data[n:])
		}
	}
	huge := []byte{'I', 'D', '3', 4, 0, 0, 0x7f, 0x7f, 0x7f, 0x7f}
	ape := append([]byte("APETAGEX\xd0\x07\x00\x00\xff\xff\xff\xff"), make([]byte, 16)...)
	free := silent(1)
	free[2] = 0
	for _, data := range [][]byte{
		append(slices.Clone(huge), silent(2)...),
		slices.Concat(silent(2), huge, silent(2)),
		slices.Concat(silent(2), ape, silent(2)),
		slices.Concat(silent(2), ape),
		free,                                // no second header
		append(free, make([]byte, 9000)...), // none within reach
		bytes.Repeat([]byte{0xff, 0xfb, 0x00, 0x00}, 40000),
		bytes.Repeat([]byte{0xff}, 100000),
	} {
		drain(data)
	}
	// A lone free-format frame is as long as the file.
	if got := readAll(t, open(t, free), 4096); len(got) != 2304 {
		t.Error("lone free-format frame:", len(got)/2)
	}
}

func TestNoAllocations(t *testing.T) {
	for _, f := range files {
		packets := split(t, load(t, f.name))[1:]
		d := mp3.NewDecoder()
		dst := make([]float32, 2304)
		i := 0
		if n := testing.AllocsPerRun(len(packets)-1, func() {
			if _, err := d.Decode(packets[i], dst); err != nil {
				t.Fatal(err)
			}
			i++
		}); n != 0 {
			t.Error(f.name, "Decode allocates", n)
		}
	}
	s := open(t, bytes.Repeat(silent(100), 10))
	buf := make([]float32, 3000)
	s.Read(buf)
	if n := testing.AllocsPerRun(500, func() {
		if _, err := s.Read(buf); err != nil {
			t.Fatal(err)
		}
	}); n != 0 {
		t.Error("Read allocates", n)
	}
}

func FuzzDecoder(f *testing.F) {
	for _, file := range files {
		data := load(f, file.name)
		p := split(f, data)
		f.Add(p[1], p[2])
	}
	f.Add(silent(1), []byte{0xff, 0xe3, 0x18, 0xc4, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, a, b []byte) {
		d := mp3.NewDecoder()
		dst := make([]float32, 2304)
		for _, p := range [][]byte{a, b, a, b} {
			if n, err := d.Decode(p, dst); n < 0 || n > 1152 || err != nil && n != 0 {
				t.Fatal(n, err)
			}
		}
	})
}

func FuzzOpen(f *testing.F) {
	for _, file := range files {
		data := load(f, file.name)
		f.Add(data[:min(len(data), 1500)], int64(1000))
	}
	f.Add(append(infoFrame(3, 576, 1000), silent(3)...), int64(7))
	other := silent(3)
	other[2], other[417+2], other[834+2] = 0x94, 0x94, 0x94 // 48 kHz
	f.Add(append(silent(3), other...), int64(2000))
	f.Add(append(silent(3), make([]byte, 20000)...), int64(2000))
	f.Fuzz(func(t *testing.T, data []byte, seek int64) {
		s, err := oneaudio.Open(bytes.NewReader(data))
		if err != nil {
			return
		}
		buf := make([]float32, 4096)
		read := func() {
			for total := 0; ; {
				n, err := s.Read(buf)
				if err != nil {
					return
				}
				if total += n; n <= 0 || total > 1152*len(data)+48000*60 {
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
