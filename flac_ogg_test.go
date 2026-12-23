package oneaudio_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"runtime"
	"slices"
	"testing"

	"recursiveai.org/go/oneaudio"
	"recursiveai.org/go/oneaudio/flac"
	"recursiveai.org/go/oneaudio/internal/oggtest"
)

// The SHA-256 of the 16-bit little-endian samples of testdata/stereo.oga, as
// ffmpeg decodes it.
const oggFLACSum = "b30d2cabdcc7e9a8235dc5ce33c4f4d3cfc11945f0acaa82bfb6124de18314b4"

func readInts(t testing.TB, r *flac.Reader) (out []int32) {
	buf := make([]int32, 2*999)
	for {
		n, err := r.ReadInt(buf)
		out = append(out, buf[:2*n]...)
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

func sum16(samples []int32) string {
	var b []byte
	for _, v := range samples {
		b = binary.LittleEndian.AppendUint16(b, uint16(v))
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// repage rewrites an Ogg FLAC file of 13230 frames in blocks of 4608, one
// packet to a page, with the given count of header packets and marking the
// last of them.
func repage(t testing.TB, file []byte, serial uint32, count int) []byte {
	packets := oggPackets(t, file)
	first := slices.Clone(packets[0])
	binary.BigEndian.PutUint16(first[7:], uint16(count))
	comment := slices.Clone(packets[1])
	comment[0] |= 0x80
	w := oggtest.Writer{Serial: serial}
	out := slices.Concat(w.Packets(oggtest.BOS, 0, first), w.Packets(0, 0, comment))
	granule := 0
	for i, p := range packets[2:] {
		flags := byte(0)
		if granule += 4608; i == len(packets)-3 {
			flags, granule = oggtest.EOS, 13230
		}
		out = append(out, w.Packets(flags, int64(granule), p)...)
	}
	return out
}

func TestOggFLAC(t *testing.T) {
	file := fileBytes(t, "flac/testdata/stereo.oga")
	for name, b := range map[string][]byte{
		"as written":                  file,
		"header count not given":      repage(t, file, 5, 0),
		"header count given, a frame": repage(t, file, 6, 1),
	} {
		r, err := flac.Open(bytes.NewReader(b))
		if err != nil {
			t.Fatal(name, err)
		}
		if n, exact := r.Len(); n != 13230 || !exact || r.StreamInfo().BitsPerSample != 16 {
			t.Fatalf("%s: length %d %v", name, n, exact)
		}
		all := readInts(t, r)
		if places, _ := r.Skipped(); sum16(all) != oggFLACSum || places != 0 {
			t.Fatalf("%s: %d samples, wrong sum, %d skipped", name, len(all), places)
		}

		s := openBytes(t, b)
		checkLen(t, s, 13230, true)
		got, err := readAll(s)
		if err != nil || len(got) != len(all) {
			t.Fatalf("%s: %d samples, %v", name, len(got), err)
		}
		for i, v := range got {
			if v != float32(all[i])/32768 {
				t.Fatalf("%s: sample %d differs", name, i)
			}
		}
		checkExactSeeks(t, s, got)
		buf := make([]int32, 2*100)
		for _, at := range []int{9000, 4607, 4608, 0} {
			if err := r.SeekFrame(int64(at)); err != nil {
				t.Fatal(err)
			}
			if n, err := r.ReadInt(buf); n != 100 || !slices.Equal(buf, all[2*at:2*at+200]) {
				t.Fatalf("%s: seek %d: %d, %v", name, at, n, err)
			}
		}
	}
}

func TestOggFLACChain(t *testing.T) {
	file := fileBytes(t, "flac/testdata/stereo.oga")
	chain := slices.Concat(file, repage(t, file, 5, 1))
	r, err := flac.Open(bytes.NewReader(append([]byte("ID3\x04\x00\x00\x00\x00\x00\x00"), chain...)))
	if err != nil {
		t.Fatal(err)
	}
	all := readInts(t, r)
	if len(all) != 4*13230 || sum16(all[:2*13230]) != oggFLACSum || sum16(all[2*13230:]) != oggFLACSum {
		t.Fatalf("%d samples from two links", len(all))
	}
	s := openBytes(t, chain)
	got, err := readAll(s)
	if err != nil || len(got) != len(all) {
		t.Fatalf("%d samples, %v", len(got), err)
	}
	checkExactSeeks(t, s, got)

	mono := openBytes(t, slices.Concat(file, fileBytes(t, "vorbis/testdata/mono.ogg")))
	if got, err := readAll(mono); len(got) != 2*13230 || !isUnsupported(err) {
		t.Fatalf("Vorbis after FLAC: %d samples, %v", len(got), err)
	}
}

func TestOggFLACDamage(t *testing.T) {
	file := repage(t, fileBytes(t, "flac/testdata/stereo.oga"), 5, 1)
	for i := 0; i < len(file); i += 11 {
		readToEnd(t, file[:i], 0)
		flipped := slices.Clone(file)
		flipped[i] ^= 0x41
		readToEnd(t, flipped, 5000)
	}
	s := openBytes(t, file)
	buf := make([]float32, 2*100)
	s.Read(buf)
	if n := testing.AllocsPerRun(50, func() { s.Read(buf) }); n != 0 {
		t.Errorf("%v allocations per Read", n)
	}
	if _, err := oneaudio.Open(bytes.NewReader(file), oneaudio.WithLimits(oneaudio.Limits{MaxDecoderBytes: 1000})); err == nil {
		t.Error("opened within a limit of 1000 bytes")
	}
}

func FuzzOpenOggFLAC(f *testing.F) {
	file := fileBytes(f, "flac/testdata/stereo.oga")
	f.Add(repage(f, file, 5, 0), int64(5000))
	fuzzOpen(f, file, repage(f, file, 6, 1))
}

// A chain may have many links whose streams differ, each with the longest
// blocks: they share the decoder's buffers.
func TestOggFLACChainSharesBuffers(t *testing.T) {
	packets := oggPackets(t, fileBytes(t, "flac/testdata/stereo.oga"))
	var chain []byte
	for i := range 200 {
		first := slices.Clone(packets[0])
		binary.BigEndian.PutUint16(first[7:], 1)
		binary.BigEndian.PutUint16(first[19:], 65535) // the largest block
		first[35] = byte(i & 1)                       // another MD5
		comment := slices.Clone(packets[1])
		comment[0] |= 0x80
		w := oggtest.Writer{Serial: uint32(i)}
		chain = append(chain, slices.Concat(w.Packets(oggtest.BOS, 0, first), w.Packets(0, 0, comment),
			w.Packets(oggtest.EOS, 4608, packets[2]))...)
	}
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	s := openBytes(t, chain)
	got, err := readAll(s)
	runtime.ReadMemStats(&b)
	if err != nil || len(got) != 200*4608*2 {
		t.Fatalf("%d samples, %v", len(got), err)
	}
	// The test's own copy of the samples takes a part of this.
	if n := b.TotalAlloc - a.TotalAlloc; n > 64<<20 {
		t.Errorf("%d bytes allocated for %d bytes of input", n, len(chain))
	}
}
