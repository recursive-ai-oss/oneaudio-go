package ogg_test

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"testing"

	"recursiveai.org/go/oneaudio"
	"recursiveai.org/go/oneaudio/internal/oggtest"
	"recursiveai.org/go/oneaudio/ogg"
)

func fill(n int, v byte) []byte { return bytes.Repeat([]byte{v}, n) }

// packets reads every packet of the one stream in b.
func packets(t testing.TB, b []byte) (got [][]byte, damage, lost int) {
	r := ogg.NewReader(bytes.NewReader(b))
	var a ogg.Assembler
	var p ogg.Page
	for {
		err := r.Next(&p)
		if err == io.EOF {
			return got, damage, lost
		}
		if errors.Is(err, oneaudio.ErrFormat) {
			damage++
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if p.Offset < 0 || p.Offset+int64(p.Size()) > int64(len(b)) || r.Offset() != p.Offset+int64(p.Size()) {
			t.Fatalf("page at %d of %d bytes", p.Offset, p.Size())
		}
		missing, err := a.Add(&p)
		if err != nil {
			t.Fatal(err)
		}
		if missing {
			lost++
		}
		for {
			pk, ok := a.Next()
			if !ok {
				break
			}
			got = append(got, bytes.Clone(pk))
		}
	}
}

// sample is a stream of five packets: one small, one of exactly 255 bytes,
// one that spans three pages, an empty one and another small one.
func sample() (pages [][]byte, want [][]byte) {
	w := &oggtest.Writer{Serial: 7}
	large := append(append(fill(510, 'a'), fill(510, 'b')...), fill(20, 'c')...)
	pages = [][]byte{
		w.Packets(oggtest.BOS, 0, fill(10, 1), fill(255, 2)),
		w.Raw(0, -1, []byte{255, 255}, large[:510]),
		w.Raw(oggtest.Continued, -1, []byte{255, 255}, large[510:1020]),
		w.Raw(oggtest.Continued|oggtest.EOS, 9, []byte{20, 0, 5}, append(large[1020:], fill(5, 3)...)),
	}
	return pages, [][]byte{fill(10, 1), fill(255, 2), large, {}, fill(5, 3)}
}

func join(p [][]byte) []byte { return bytes.Join(p, nil) }

func equal(t *testing.T, got, want [][]byte) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%d packets, want %d", len(got), len(want))
	}
	for i := range got {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatalf("packet %d: %d bytes, want %d", i, len(got[i]), len(want[i]))
		}
	}
}

func TestPackets(t *testing.T) {
	pages, want := sample()
	got, damage, lost := packets(t, join(pages))
	equal(t, got, want)
	if damage != 0 || lost != 0 {
		t.Fatal(damage, lost)
	}
}

func TestDamage(t *testing.T) {
	pages, want := sample()
	// A lost middle page takes the spanning packet with it.
	got, damage, lost := packets(t, join([][]byte{pages[0], pages[1], pages[3]}))
	equal(t, got, [][]byte{want[0], want[1], want[3], want[4]})
	if damage != 0 || lost != 1 {
		t.Fatal(damage, lost)
	}
	// So does a corrupted one, which is also reported as damage.
	bad := bytes.Clone(pages[2])
	bad[100] ^= 1
	got, damage, lost = packets(t, join([][]byte{pages[0], pages[1], bad, pages[3]}))
	equal(t, got, [][]byte{want[0], want[1], want[3], want[4]})
	if damage != 1 || lost != 1 {
		t.Fatal(damage, lost)
	}
	// Bytes between pages are skipped, a false capture pattern included.
	got, damage, _ = packets(t, join([][]byte{[]byte("junkOggS junk"), pages[0], []byte("Ogg"), pages[1], pages[2], pages[3], pages[0][:40]}))
	equal(t, got, want)
	if damage != 3 {
		t.Fatal(damage)
	}
}

func TestPacketLimit(t *testing.T) {
	pages, _ := sample()
	a := ogg.Assembler{MaxPacketBytes: 800}
	r := ogg.NewReader(bytes.NewReader(join(pages)))
	var p ogg.Page
	failed := 0
	for r.Next(&p) == nil {
		if _, err := a.Add(&p); errors.Is(err, oneaudio.ErrLimit) {
			failed++
		}
		for {
			pk, ok := a.Next()
			if !ok {
				break
			}
			if len(pk) > 800 {
				t.Fatal(len(pk))
			}
		}
	}
	if failed != 1 {
		t.Fatal(failed)
	}
}

// Pages that lie about their size, over and over, must not make reading slow.
func TestFalsePages(t *testing.T) {
	falsePage := append([]byte("OggS\x00"), make([]byte, 21)...)
	falsePage = append(append(falsePage, 255), fill(255, 255)...)
	b := bytes.Repeat(falsePage, 20000) // 5.6 MB of 64 KB claims
	pages, _ := sample()
	got, damage, _ := packets(t, append(b, pages[0]...))
	if damage == 0 || len(got) > 2 {
		t.Fatal(damage, len(got))
	}
}

func TestNoAllocations(t *testing.T) {
	pages, _ := sample()
	b := bytes.Repeat(join(pages), 200)
	r := ogg.NewReader(bytes.NewReader(b))
	var a ogg.Assembler
	var p ogg.Page
	step := func() {
		if err := r.Next(&p); err != nil {
			t.Fatal(err)
		}
		a.Add(&p)
		for {
			if _, ok := a.Next(); !ok {
				break
			}
		}
	}
	for range 40 {
		step()
	}
	if n := testing.AllocsPerRun(400, step); n != 0 {
		t.Errorf("%v allocations per page", n)
	}
}

func FuzzReader(f *testing.F) {
	pages, _ := sample()
	f.Add(join(pages))
	f.Add(join(pages[1:]))
	f.Add([]byte("OggS\x00\x00OggS"))
	f.Fuzz(func(t *testing.T, b []byte) {
		got, _, _ := packets(t, b)
		total := 0
		for _, p := range got {
			total += len(p)
		}
		if total > len(b) {
			t.Fatalf("%d bytes of packets from %d", total, len(b))
		}
		ogg.ParsePage(b)
	})
}

// The limit holds also for the page that completes a packet.
func TestPacketLimitOnLastPage(t *testing.T) {
	w := &oggtest.Writer{Serial: 7}
	pages := [][]byte{
		w.Raw(oggtest.BOS, -1, []byte{255, 255}, fill(510, 'a')),
		w.Raw(oggtest.Continued, 3, []byte{255, 100, 4}, fill(359, 'b')),
	}
	a := ogg.Assembler{MaxPacketBytes: 600}
	var got []int
	for i, b := range pages {
		p, _, err := ogg.ParsePage(b)
		if err != nil {
			t.Fatal(err)
		}
		_, err = a.Add(&p)
		if over := i == 1; errors.Is(err, ogg.ErrLimit) != over {
			t.Fatalf("page %d: %v", i, err)
		}
		for {
			pk, ok := a.Next()
			if !ok {
				break
			}
			got = append(got, len(pk))
		}
	}
	if !slices.Equal(got, []int{4}) {
		t.Fatalf("packets of %v bytes, want the one after the long one", got)
	}
}
