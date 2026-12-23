package flac

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"runtime"
	"slices"
	"testing"
	"time"
)

func readAll(r *Reader) (out []int32, err error) {
	buf := make([]int32, 1001*r.Format().Channels)
	for {
		n, err := r.ReadInt(buf)
		out = append(out, buf[:n*r.Format().Channels]...)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

// decode opens and reads data, and returns the first error of either.
func decode(data []byte, opts ...Option) ([]int32, *Reader, error) {
	r, err := Open(bytes.NewReader(data), opts...)
	if err != nil {
		return nil, nil, err
	}
	out, err := readAll(r)
	return out, r, err
}

func expected(frames, channels int) []int32 {
	var out []int32
	for i := range frames {
		for c := range channels {
			out = append(out, sample(i, c))
		}
	}
	return out
}

func TestReader(t *testing.T) {
	data, _ := stream(10, 256, 2, false, false)
	got, r, err := decode(data, Strict())
	if err != nil {
		t.Fatal(err)
	}
	if want := expected(2560, 2); !slices.Equal(got, want) {
		t.Fatalf("got %d samples, want %d equal ones", len(got), len(want))
	}
	if n, exact := r.Len(); n != 2560 || !exact {
		t.Errorf("Len = %d, %v", n, exact)
	}
	if err := r.SeekFrame(0); err != nil {
		t.Fatal(err)
	}
	floats := make([]float32, 5)
	if n, err := r.Read(floats); n != 2 || err != nil || floats[3] != float32(sample(1, 1))/32768 {
		t.Errorf("Read = %d, %v: %v", n, err, floats)
	}
	if _, err := r.Read(floats[:1]); err != io.ErrShortBuffer {
		t.Errorf("short buffer: %v", err)
	}
	if err := r.SeekFrame(-1); err == nil {
		t.Error("negative seek accepted")
	}
	r.Close()
	if _, err := r.Read(floats); !errors.Is(err, fs.ErrClosed) {
		t.Errorf("after Close: %v", err)
	}
}

func TestSeek(t *testing.T) {
	const blocks, size = 400, 256
	for _, c := range []struct {
		name         string
		table, wrong bool
	}{{"table", true, false}, {"no table", false, false}, {"wrong table", true, true}} {
		data, _ := stream(blocks, size, 2, c.table, c.wrong)
		r, err := Open(bytes.NewReader(data), Strict())
		if err != nil {
			t.Fatal(err)
		}
		want := expected(blocks*size, 2)
		buf := make([]int32, 2*700)
		for _, at := range []int{50000, 0, 1, 255, 256, 257, 102399, 77777, 3, 102400, 200000, 60000} {
			if err := r.SeekFrame(int64(at)); err != nil {
				t.Fatal(err)
			}
			n, err := r.ReadInt(buf)
			if at >= blocks*size {
				if n != 0 || err != io.EOF {
					t.Errorf("%s: at %d: %d, %v", c.name, at, n, err)
				}
				continue
			}
			if err != nil || n != min(700, blocks*size-at) || !slices.Equal(buf[:2*n], want[2*at:][:2*n]) {
				t.Errorf("%s: at %d: %d frames, %v", c.name, at, n, err)
			}
		}
	}
}

func TestTruncation(t *testing.T) {
	data, _ := stream(3, 32, 2, true, false)
	full := expected(96, 2)
	for n := range len(data) {
		got, _, err := decode(data[:n])
		if err != nil && !errors.Is(err, ErrFormat) && !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("%d bytes: %v", n, err)
		}
		if len(got) > len(full) || !slices.Equal(got, full[:len(got)]) {
			t.Fatalf("%d bytes: wrong samples", n)
		}
		if _, _, err := decode(data[:n], Strict()); err == nil {
			t.Fatalf("%d bytes: strict reading found nothing wrong", n)
		}
	}
}

func TestDamage(t *testing.T) {
	data, frames := stream(5, 64, 2, false, false)
	start := len(data) - len(bytes.Join(frames, nil))
	for name, at := range map[string]int{"header": 3, "samples": 30, "CRC-16": len(frames[0]) - 1} {
		bad := slices.Clone(data)
		bad[start+2*len(frames[0])+at] ^= 4
		got, r, err := decode(bad)
		if err != nil {
			t.Fatal(name, err)
		}
		want := expected(320, 2)
		clear(want[2*128 : 2*192])
		if !slices.Equal(got, want) {
			t.Errorf("%s: the damaged block is not silence", name)
		}
		if places, n := r.Skipped(); places != 1 || n != 64 {
			t.Errorf("%s: skipped %d places, %d frames", name, places, n)
		}
		_, _, err = decode(bad, Strict())
		var e *Error
		if !errors.Is(err, ErrFormat) || !errors.As(err, &e) || e.Offset != int64(start+2*len(frames[0])) {
			t.Errorf("%s: strict: %v", name, err)
		}
	}
}

func TestBlockLargerThanStreamInfo(t *testing.T) {
	data := append([]byte("fLaC"), metadataBlock(0, true, streamInfo(16, 1, 0))...)
	data = append(data, verbatim(0, 16, 16, 1)...)
	data = append(data, verbatim(1, 16, 4096, 1)...)
	got, r, err := decode(data)
	if places, _ := r.Skipped(); err != nil || len(got) != 16 || places != 1 {
		t.Errorf("%d samples, %d places, %v", len(got), places, err)
	}
}

// subframeStream is a mono file of one frame of 16 samples with the given
// subframe.
func subframeStream(sub func(*bitWriter)) []byte {
	w := frameHeader(0, 16, 1)
	sub(w)
	return append(append([]byte("fLaC"), metadataBlock(0, true, streamInfo(16, 1, 16))...), w.footer()...)
}

func TestOverflow(t *testing.T) {
	for name, sub := range map[string]func(*bitWriter){
		"predictor": func(w *bitWriter) {
			w.put(9<<1, 8) // fixed, order 1
			w.put(32767, 16)
			w.put(0, 6)    // Rice, one partition
			w.put(2, 4)    // parameter
			for range 15 { // each residual +1
				w.put(0b110, 3)
			}
		},
		"residual": func(w *bitWriter) {
			w.put(8<<1, 8) // fixed, order 0
			w.put(1, 2)    // 5-bit parameters
			w.put(0, 4)
			w.put(30, 5)
			w.put(1, 5) // a quotient of 4: more than 32 bits
			w.put(0, 30)
		},
		"coefficient shift": func(w *bitWriter) {
			w.put(32<<1, 8)
			w.put(0, 16)
			w.put(3, 4)
			w.put(0x1f, 5) // negative
			w.put(0, 100)
		},
		"wasted bits": func(w *bitWriter) {
			w.put(1, 8)
			w.put(1, 40)
		},
		"partition order": func(w *bitWriter) {
			w.put(12<<1, 8) // fixed, order 4, in partitions of one sample
			w.put(0, 64)
			w.put(0, 2)
			w.put(4, 4)
			w.put(0, 200)
		},
		"reserved type": func(w *bitWriter) { w.put(2<<1, 8); w.put(0, 64) },
	} {
		if _, _, err := decode(subframeStream(sub), Strict()); !errors.Is(err, ErrFormat) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// allocated is the bytes f allocates.
func allocated(f func()) uint64 {
	var a, b runtime.MemStats
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

func TestDeclaredSizesCostNothing(t *testing.T) {
	for _, kind := range []int{1, 3, 4, 6} {
		data := append([]byte("fLaC"), metadataBlock(0, false, streamInfo(4096, 2, 0))...)
		data = append(data, byte(0x80|kind), 0xff, 0xff, 0xff, 0, 0)
		if n := allocated(func() {
			if _, _, err := decode(data); !errors.Is(err, ErrFormat) {
				t.Errorf("block %d: %v", kind, err)
			}
		}); n > 1<<16 {
			t.Errorf("block %d: %d bytes allocated", kind, n)
		}
	}
	// The widest stream there is, with no frames, allocates its buffers only.
	info := streamInfo(65535, 8, 1<<35)
	data := append([]byte("fLaC"), metadataBlock(0, true, info)...)
	if n := allocated(func() { decode(data) }); n > 4<<20 {
		t.Errorf("%d bytes allocated", n)
	}
	for _, l := range []Limits{{MaxDecoderBytes: 1000}, {MaxHeaderBytes: 8}, {MaxPacketBytes: 100}} {
		data, _ := stream(2, 256, 2, false, false)
		if _, _, err := decode(data, WithLimits(l)); !errors.Is(err, ErrLimit) {
			t.Errorf("%+v: %v", l, err)
		}
	}
}

// A file full of headers that lead nowhere must not cost the square of its size.
func TestFalseSyncsAreLinear(t *testing.T) {
	data := append([]byte("fLaC"), metadataBlock(0, true, streamInfo(65535, 8, 0))...)
	w := frameHeader(0, 65535, 8)
	w.put(1<<1, 8) // a verbatim subframe swallows what follows
	data = append(data, bytes.Repeat(w.b, 4<<20/len(w.b))...)
	if _, _, err := decode(data); err != nil {
		t.Fatal(err)
	}
}

func TestPackets(t *testing.T) {
	data, frames := stream(3, 128, 2, false, false)
	d, err := NewDecoder(data[:len(data)-len(bytes.Join(frames, nil))])
	if err != nil {
		t.Fatal(err)
	}
	out := make([]int32, d.MaxFrames()*2)
	if _, err := d.DecodeInt(frames[1], out[:10]); err != io.ErrShortBuffer {
		t.Errorf("short buffer: %v", err)
	}
	if n, err := d.DecodeInt(frames[1], out); n != 128 || err != nil || out[1] != sample(128, 1) {
		t.Errorf("DecodeInt = %d, %v", n, err)
	}
	for _, p := range [][]byte{nil, frames[0][:40], append(slices.Clone(frames[0]), 0)} {
		if _, err := d.Decode(p, make([]float32, 256)); !errors.Is(err, ErrFormat) {
			t.Errorf("%d bytes: %v", len(p), err)
		}
	}
	if _, err := d.DecodeInt(verbatim(0, 128, 128, 1), out); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("another format: %v", err)
	}
}

func TestNoAllocations(t *testing.T) {
	data, frames := stream(200, 4096, 2, false, false)
	r, err := Open(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]float32, 2*3000)
	for range 20 {
		r.Read(buf)
	}
	if n := testing.AllocsPerRun(100, func() {
		if _, err := r.Read(buf); err != nil {
			t.Fatal(err)
		}
	}); n != 0 {
		t.Errorf("Read allocates %v times", n)
	}
	d, err := NewDecoder(data[:len(data)-len(bytes.Join(frames, nil))])
	if err != nil {
		t.Fatal(err)
	}
	out := make([]float32, 2*4096)
	if n := testing.AllocsPerRun(20, func() { d.Decode(frames[3], out) }); n != 0 {
		t.Errorf("Decode allocates %v times", n)
	}
}

func FuzzOpen(f *testing.F) {
	plain, frames := stream(3, 16, 2, false, false)
	table, _ := stream(6, 16, 1, true, false)
	f.Add(plain, int64(20))
	f.Add(table, int64(70))
	f.Add(bytes.Join(frames, nil), int64(0))
	f.Add(subframeStream(func(w *bitWriter) { w.put(33<<1, 8); w.put(0, 32); w.put(5<<5|9, 9); w.put(0, 80) }), int64(3))
	f.Fuzz(func(t *testing.T, data []byte, seek int64) {
		for _, strict := range []bool{false, true} {
			opts := []Option{WithLimits(Limits{MaxDecoderBytes: 1 << 20, MaxSilence: 1e8})}
			if strict {
				opts = append(opts, Strict())
			}
			r, err := Open(bytes.NewReader(data), opts...)
			if err != nil {
				continue
			}
			buf := make([]float32, 4096*8)
			total := 0
			for range 2 {
				for total < 1<<22 {
					n, err := r.Read(buf)
					total += n
					if err != nil {
						break
					}
				}
				if seek < 0 || r.SeekFrame(seek) != nil {
					break
				}
			}
		}
	})
}

func FuzzDecode(f *testing.F) {
	data, frames := stream(1, 16, 2, false, false)
	config := data[:len(data)-len(frames[0])]
	f.Add(config, frames[0])
	f.Fuzz(func(t *testing.T, config, packet []byte) {
		d, err := NewDecoder(config, WithLimits(Limits{MaxDecoderBytes: 1 << 20}))
		if err != nil {
			return
		}
		out := make([]float32, d.MaxFrames()*d.Format().Channels)
		if n, err := d.Decode(packet, out); err == nil && (n < 1 || n > d.MaxFrames()) {
			t.Fatalf("%d frames of at most %d", n, d.MaxFrames())
		}
	})
}

// constantFrame says one value for a whole block, the most audio a frame of its
// size can stand for.
func constantFrame(number, size, channels int) []byte {
	w := frameHeader(number, size, channels)
	for range channels {
		w.put(0, 8)
		w.put(100, 16)
	}
	return w.footer()
}

// Damaged frames of a few bytes that each stand for half a million samples must
// cost their bytes, not their samples, to pass over: decoding these would take
// many seconds.
func TestBadFramesAreNotDecoded(t *testing.T) {
	bad := constantFrame(1, 65535, 8)
	bad[len(bad)-1] ^= 1
	data := append([]byte("fLaC"), metadataBlock(0, true, streamInfo(65535, 8, 0))...)
	data = append(data, constantFrame(0, 65535, 8)...)
	data = append(data, bytes.Repeat(bad, 4000)...)
	start := time.Now()
	r, err := Open(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := readAll(r); err != nil || len(out) != 8*65535 {
		t.Fatalf("%d samples, %v", len(out), err)
	}
	for _, at := range []int64{40000, 1 << 30, 0} {
		if err := r.SeekFrame(at); err != nil {
			t.Fatal(err)
		}
		if _, err := readAll(r); err != nil {
			t.Fatal(err)
		}
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("%v for %d bytes", d, len(data))
	}
}

// Headers that claim another format, each a different one, must not each cost
// buffers of their own.
func TestOtherFormatHeadersAllocateNothing(t *testing.T) {
	data := append([]byte("fLaC"), metadataBlock(0, true, streamInfo(16, 2, 0))...)
	data = append(data, verbatim(0, 16, 16, 2)...)
	var heads []byte
	for _, channels := range []int{1, 8} {
		heads = append(heads, frameHeader(1, 65535, channels).b...)
	}
	data = append(data, bytes.Repeat(heads, 2000)...)
	if n := allocated(func() {
		if _, _, err := decode(data); err != nil {
			t.Error(err)
		}
	}); n > 4<<20 {
		t.Errorf("%d bytes allocated", n)
	}
}

// The check made before decoding must agree with decoding on every frame of a
// real encoder's stream, and a whole frame that cannot be decoded is passed over
// with its neighbours intact.
func TestCheckedFrames(t *testing.T) {
	data := append([]byte("fLaC"), metadataBlock(0, true, streamInfo(64, 2, 0))...)
	data = append(data, verbatim(0, 64, 64, 2)...)
	// A first order predictor that leaves 16 bits, in a frame whose checksum
	// holds, after a damaged one.
	w := frameHeader(1, 64, 2)
	for range 2 {
		w.put(9<<1, 8)
		w.put(32767, 16)
		w.put(0, 6)
		w.put(0, 4)
		for range 63 {
			w.put(1, 3) // a residual of one
		}
	}
	damaged := verbatim(1, 64, 64, 2)
	damaged[20] ^= 1
	data = slices.Concat(data, damaged, w.footer(), verbatim(2, 64, 64, 2))
	r, err := Open(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	out, err := readAll(r)
	if err != nil || len(out) != 3*64*2 || !slices.Equal(out[:128], expected(64, 2)) || out[2*128] == 0 {
		t.Fatalf("%d samples, %v", len(out), err)
	}
}

func TestCheckAgreesWithDecoding(t *testing.T) {
	file, err := os.ReadFile("testdata/stereo.oga")
	if err != nil {
		t.Fatal(err)
	}
	var plain, checked frameDecoder
	frames := 0
	for i := range file {
		var h header
		if !syncs(file[i:]) || parseHeader(file[i:], &h) != ok {
			continue
		}
		if h.bps == 0 {
			h.bps = 16
		}
		plain.init(h.channels, h.bps, h.blockSize)
		checked.verify, checked.channels, checked.bps = true, h.channels, h.bps
		n, st := plain.decode(file[i:], &h)
		m, st2 := checked.decode(file[i:], &h)
		if st == ok {
			frames++
			if st2 != ok || m != n || !slices.Equal(checked.out[:h.blockSize*h.channels], plain.out[:h.blockSize*h.channels]) {
				t.Fatalf("frame at %d: %d %d, %d %d", i, n, st, m, st2)
			}
		}
	}
	if frames == 0 {
		t.Fatal("no frames")
	}
}

func TestDamagedPacketsAllocateNothing(t *testing.T) {
	data := append([]byte("fLaC"), metadataBlock(0, true, streamInfo(64, 2, 0))...)
	d, err := NewDecoder(data)
	if err != nil {
		t.Fatal(err)
	}
	damaged := verbatim(0, 64, 64, 2)
	damaged[20] ^= 1
	dst := make([]float32, 128)
	for _, p := range [][]byte{{0xff}, damaged} {
		if _, err := d.Decode(p, dst); !errors.Is(err, ErrFormat) {
			t.Fatal(err)
		}
		if n := testing.AllocsPerRun(20, func() { d.Decode(p, dst) }); n != 0 {
			t.Errorf("%v allocations for a damaged packet", n)
		}
	}
}
