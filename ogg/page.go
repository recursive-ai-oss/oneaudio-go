package ogg

import (
	"encoding/binary"
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
)

// Page is one Ogg page (RFC 3533 6).
type Page struct {
	// Offset is the position of the page in the input.
	Offset int64
	// Granule is the codec's position at the end of the last packet that ends
	// on this page, or -1 if none does.
	Granule  int64
	Serial   uint32
	Sequence uint32
	// Continued says that the first segments continue a packet of an earlier
	// page; BOS and EOS mark the first and last page of a logical stream.
	Continued, BOS, EOS bool
	// Segments is the lacing table: the segment sizes, where a value below
	// 255 ends a packet.
	Segments []byte
	// Body is the segments' data.
	Body []byte
}

// Size is the number of bytes the page occupies.
func (p *Page) Size() int { return headerSize + len(p.Segments) + len(p.Body) }

const (
	headerSize = 27
	// MaxPageSize is the size of the largest possible page.
	MaxPageSize = headerSize + 255 + 255*255
)

// crcTables drives the page checksum, eight bytes at a time: the CRC-32 of
// polynomial 0x04c11db7, most significant bit first, from zero (RFC 3533 6).
var crcTables = func() (t [8][256]uint32) {
	for i := range 256 {
		c := uint32(i) << 24
		for range 8 {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04c11db7
			} else {
				c <<= 1
			}
		}
		t[0][i] = c
	}
	for k := 1; k < 8; k++ {
		for i := range 256 {
			c := t[k-1][i]
			t[k][i] = c<<8 ^ t[0][c>>24]
		}
	}
	return t
}()

func crc(c uint32, b []byte) uint32 {
	for len(b) >= 8 {
		c ^= binary.BigEndian.Uint32(b)
		c = crcTables[7][c>>24] ^ crcTables[6][c>>16&0xff] ^ crcTables[5][c>>8&0xff] ^ crcTables[4][c&0xff] ^
			crcTables[3][b[4]] ^ crcTables[2][b[5]] ^ crcTables[1][b[6]] ^ crcTables[0][b[7]]
		b = b[8:]
	}
	for _, v := range b {
		c = c<<8 ^ crcTables[0][byte(c>>24)^v]
	}
	return c
}

type pageState int

const (
	pageOK pageState = iota
	pageShort
	pageBad
)

// check parses the page at the start of b into p. With pageShort, n is how
// many bytes are needed.
func check(b []byte, p *Page) (n int, st pageState) {
	if len(b) < headerSize {
		return headerSize, pageShort
	}
	if string(b[:4]) != "OggS" || b[4] != 0 {
		return 0, pageBad
	}
	segs := int(b[26])
	n = headerSize + segs
	if len(b) < n {
		return n, pageShort
	}
	body := 0
	for _, s := range b[headerSize:n] {
		body += int(s)
	}
	table := n
	n += body
	if len(b) < n {
		return n, pageShort
	}
	var zero [4]byte
	c := crc(0, b[:22])
	c = crc(c, zero[:])
	if crc(c, b[26:n]) != binary.LittleEndian.Uint32(b[22:]) {
		return n, pageBad
	}
	*p = Page{
		Continued: b[5]&1 != 0,
		BOS:       b[5]&2 != 0,
		EOS:       b[5]&4 != 0,
		Granule:   int64(binary.LittleEndian.Uint64(b[6:])),
		Serial:    binary.LittleEndian.Uint32(b[14:]),
		Sequence:  binary.LittleEndian.Uint32(b[18:]),
		Segments:  b[headerSize:table],
		Body:      b[table:n],
	}
	return n, pageOK
}

// ParsePage reads the page at the start of b and returns it with its size.
// The page's slices point into b, and its Offset is 0.
//
// Bytes that are no intact page give an error wrapping ErrFormat, and so does a
// page of which b holds only the start; the two are not told apart.
func ParsePage(b []byte) (Page, int, error) {
	var p Page
	n, st := check(b, &p)
	switch st {
	case pageShort:
		return Page{}, 0, core.Errorf(core.ErrFormat, 0, 0, "Ogg page is cut short")
	case pageBad:
		return Page{}, 0, core.Errorf(core.ErrFormat, 0, 0, "not an Ogg page")
	}
	return p, n, nil
}

// Reader reads the pages of an Ogg stream, finding the next one again after
// damage. It is for one goroutine at a time.
type Reader struct {
	r        io.Reader
	buf      []byte
	off      int64 // input offset of buf[0]
	start    int   // read position in buf
	end      int   // bytes held
	eof      bool
	lost     bool  // damage has been reported and no page found since
	waste    int64 // bytes of pages whose checksum failed
	consumed int64
}

// NewReader returns a Reader of the pages in r. Offsets count from r's current
// position.
func NewReader(r io.Reader) *Reader {
	pr := &Reader{}
	pr.Reset(r, 0)
	return pr
}

// Reset makes the Reader read from r, whose next byte is at offset, as after a
// seek. It keeps its buffer.
func (r *Reader) Reset(rd io.Reader, offset int64) {
	*r = Reader{r: rd, buf: r.buf, off: offset}
}

// Offset is the input offset just after the last page Next returned.
func (r *Reader) Offset() int64 { return r.off + int64(r.start) }

// fill reads until want bytes are held or the input ends.
func (r *Reader) fill(want int) error {
	if r.end-r.start >= want || r.eof {
		return nil
	}
	if r.start+want > len(r.buf) {
		if want > len(r.buf) || r.start < len(r.buf)/2 {
			// Grow with what has been read, so that a short input
			// costs a small buffer.
			size := max(2*len(r.buf), want, 4<<10)
			size = min(size, 2*MaxPageSize)
			if size > len(r.buf) {
				b := make([]byte, size)
				copy(b, r.buf[r.start:r.end])
				r.buf = b
			} else {
				copy(r.buf, r.buf[r.start:r.end])
			}
		} else {
			copy(r.buf, r.buf[r.start:r.end])
		}
		r.off += int64(r.start)
		r.end -= r.start
		r.start = 0
	}
	for empty := 0; r.end-r.start < want && !r.eof; {
		n, err := r.r.Read(r.buf[r.end:])
		r.end += n
		switch {
		case err == io.EOF:
			r.eof = true
		case err != nil:
			return err
		case n == 0:
			if empty++; empty == 100 {
				return io.ErrNoProgress
			}
		}
	}
	return nil
}

func (r *Reader) skip(n int) {
	r.start += n
	r.consumed += int64(n)
}

// Next sets p to the next page. Its slices are valid until the next call of
// Next or Reset. It returns io.EOF at the end.
//
// Bytes that are not part of an intact page are damage, reported once per run
// as an *oneaudio.Error wrapping ErrFormat; the following call goes on from
// the next page. A call does not allocate once the Reader is warmed up.
func (r *Reader) Next(p *Page) error {
	damaged := func() error {
		if r.lost {
			return nil
		}
		r.lost = true
		return core.Errorf(core.ErrFormat, 0, r.Offset(), "damaged Ogg data")
	}
	for want := headerSize; ; {
		if err := r.fill(want); err != nil {
			return err
		}
		w := r.buf[r.start:r.end]
		if len(w) == 0 {
			return io.EOF
		}
		n, st := check(w, p)
		if st == pageShort && !r.eof {
			want = n
			continue
		}
		if st == pageOK {
			p.Offset = r.Offset()
			r.skip(n)
			r.lost = false
			return nil
		}
		err := damaged()
		// Look for the next capture pattern. A failed checksum has cost
		// time in proportion to the page's declared size; when that adds
		// up, jump the whole of it, so that the work stays linear.
		step := 1
		if st == pageBad && n > 0 {
			r.waste += int64(n)
			if r.waste > 2*r.consumed+4<<20 {
				step = n
			}
		}
		if step == 1 {
			for step < len(w) && w[step] != 'O' {
				step++
			}
		}
		r.skip(step)
		want = headerSize
		if err != nil {
			return err
		}
	}
}
