package mp3

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
)

func init() {
	core.Register(core.Plugin{
		Codec: core.MP3,
		NewDecoder: func(_ []byte, o core.Options) (core.Decoder, error) {
			return newDecoder(o), nil
		},
		Sniff: sniff,
		Open:  open,
	})
}

const (
	// The delay of the decoder itself, which gapless trimming adds to the
	// encoder's delay: 528 samples and one, as the LAME tag assumes.
	decoderDelay = 529

	bufferSize = 64 << 10
	lookahead  = 2*maxFrame + 64 // what has to be in the buffer to judge a frame
	sniffRange = 4096            // how much may precede the first frame for Sniff
	indexStep  = 32              // frames between the entries of the seek index
	maxLost    = 64              // the longest run of damaged frames given silence
	ringSize   = 128             // frames a seek can back up over
	maxPadding = 1 << 20         // the most zeros looked through as padding
)

// stream is what the frames of one file have in common.
type stream struct {
	ref  Header
	free int // the length of a free-format frame without padding
}

// frame reads the header at the start of b and reports whether it belongs to
// the stream, and the frame's length.
func (s *stream) frame(b []byte) (h Header, size int, ok bool) {
	h, ok = parseHeader(b)
	if !ok || h.Version != s.ref.Version || h.SampleRate != s.ref.SampleRate ||
		(h.Bitrate == 0) != (s.ref.Bitrate == 0) {
		return h, 0, false
	}
	if size = h.Size(); size == 0 {
		if s.free == 0 {
			return h, 0, false
		}
		size = s.free
		if h.Padding {
			size++
		}
	}
	return h, size, size >= h.dataOffset() && size <= maxFrame
}

// freeLength finds the frame length of a free-format stream, whose first header
// is at the start of b, from the distance to the next one. atEnd says that b is
// all that is left. It returns 0 if there is no telling.
func freeLength(h Header, b []byte, atEnd bool) int {
	s := stream{ref: h}
	pad := func(h Header) int {
		if h.Padding {
			return 1
		}
		return 0
	}
	for q := h.dataOffset(); q <= maxFrame && q+HeaderSize <= len(b); q++ {
		if b[q] != 0xff {
			continue
		}
		s.free = q - pad(h)
		next, size, ok := s.frame(b[q:])
		if !ok || s.free < h.dataOffset() {
			continue
		}
		// A third header, where there is room for one, rules out a chance
		// match in the data.
		if q+size+HeaderSize <= len(b) {
			if _, _, ok := s.frame(b[q+size:]); !ok || next.Mode > Mono {
				continue
			}
		}
		return s.free
	}
	if atEnd && len(b) <= maxFrame && len(b)-pad(h) >= h.dataOffset() {
		return len(b) - pad(h)
	}
	return 0
}

// tagLength returns the length of the tag or padding at the start of b, which
// is rest bytes from the end of the audio, or 0 if there is none.
func tagLength(b []byte, rest int64) int64 {
	switch {
	case len(b) >= 10 && string(b[:3]) == "ID3" && (b[6]|b[7]|b[8]|b[9])&0x80 == 0:
		n := 10 + (int64(b[6])<<21 | int64(b[7])<<14 | int64(b[8])<<7 | int64(b[9]))
		if b[5]&0x10 != 0 {
			n += 10
		}
		return n
	case len(b) >= 32 && string(b[:8]) == "APETAGEX":
		return 32 + int64(binary.LittleEndian.Uint32(b[12:]))
	case len(b) >= 3 && string(b[:3]) == "TAG" && (rest == 128 || rest == 128+227):
		return rest
	case rest <= int64(len(b)):
		for _, c := range b[:rest] {
			if c != 0 {
				return 0
			}
		}
		return rest
	}
	return 0
}

// confirmed reports whether the frame of the given length at the start of b,
// rest bytes from the end, is followed by what can follow a frame.
func (s *stream) confirmed(b []byte, size int, rest int64) bool {
	if int64(size) >= rest {
		return int64(size) == rest
	}
	if size >= len(b) {
		return false
	}
	_, _, ok := s.frame(b[size:])
	return ok || tagLength(b[size:], rest-int64(size)) > 0
}

// sniff looks for consecutive frame headers near the start of head.
func sniff(head []byte) core.Match {
	// Containers that can hold MPEG audio are not MPEG audio files.
	for _, magic := range []string{"OggS", "fLaC", "RIFF", "FORM", "\x1a\x45\xdf\xa3"} {
		if bytes.HasPrefix(head, []byte(magic)) {
			return core.NoMatch
		}
	}
	if len(head) >= 8 && string(head[4:8]) == "ftyp" {
		return core.NoMatch
	}
	atEnd := len(head) < core.SniffLen
	for p := 0; p < sniffRange && p+HeaderSize <= len(head); p++ {
		if head[p] != 0xff {
			continue
		}
		h, ok := parseHeader(head[p:])
		if !ok {
			continue
		}
		s := stream{ref: h}
		if h.Bitrate == 0 {
			if s.free = freeLength(h, head[p:], atEnd); s.free == 0 {
				continue
			}
		}
		_, size, ok := s.frame(head[p:])
		if !ok {
			continue
		}
		if p == 0 {
			if t, ok := parseTag(h, head[:min(size, len(head))]); ok && t.xing {
				return core.Certain
			}
			// A truncated only frame still counts.
			if atEnd && size > len(head) && len(head) >= h.dataOffset() {
				return core.Possible
			}
		}
		need := 2
		if p > 0 {
			need = 3
		}
		for q := p; ; need-- {
			if need == 0 || atEnd && q == len(head) && q > p {
				return core.Possible
			}
			if q >= len(head) {
				break
			}
			_, n, ok := s.frame(head[q:])
			if !ok {
				break
			}
			q += n
		}
	}
	return core.NoMatch
}

// changed returns the sample rate of the frames at the start of b, rest bytes
// from the end, if they are of another rate than the stream's: several that
// follow one another, or all that is left. It returns 0 otherwise, as for a
// single damaged header.
func (s *stream) changed(b []byte, rest int64) int {
	h, ok := parseHeader(b)
	if !ok || h.SampleRate == s.ref.SampleRate {
		return 0
	}
	other := stream{ref: h}
	if h.Bitrate == 0 {
		if other.free = freeLength(h, b, int64(len(b)) == rest); other.free == 0 {
			return 0
		}
	}
	for q, n := 0, 0; q < len(b); {
		_, size, ok := other.frame(b[q:])
		if !ok {
			return 0
		}
		q += size
		if n++; n == 3 || int64(q) == rest {
			return h.SampleRate
		}
	}
	return 0
}

// tag is what the information frame at the head of a file records.
type tag struct {
	xing           bool  // a Xing or Info tag, as opposed to VBRI
	frames, bytes  int64 // -1 when not recorded
	gapless        bool  // delay and padding are recorded
	delay, padding int64
}

// parseTag reads a Xing, Info or VBRI tag from a whole frame. The LAME
// extension with the encoder's delay and padding follows the Xing fields.
func parseTag(h Header, frame []byte) (t tag, ok bool) {
	t.frames, t.bytes = -1, -1
	at := func(off int, magic ...string) bool {
		for _, m := range magic {
			if off+len(m) <= len(frame) && string(frame[off:off+len(m)]) == m {
				return true
			}
		}
		return false
	}
	p := HeaderSize + h.sideInfoSize()
	if h.CRC && !at(p, "Xing", "Info") {
		p += 2
	}
	if !at(p, "Xing", "Info") {
		if v := HeaderSize + 32; at(v, "VBRI") && v+18 <= len(frame) {
			t.frames = int64(binary.BigEndian.Uint32(frame[v+14:]))
			return t, true
		}
		return t, false
	}
	t.xing = true
	field := func() int64 {
		if p+4 > len(frame) {
			p = len(frame)
			return -1
		}
		p += 4
		return int64(binary.BigEndian.Uint32(frame[p-4:]))
	}
	field() // the magic
	flags := field()
	if flags < 0 {
		return t, true
	}
	if flags&1 != 0 {
		t.frames = field()
	}
	if flags&2 != 0 {
		t.bytes = field()
	}
	if flags&4 != 0 {
		p += 100 // the table of contents
	}
	if flags&8 != 0 {
		field() // quality
	}
	if p+24 <= len(frame) && at(p, "LAME", "Lavc", "Lavf", "L3.9") {
		b := frame[p+21:]
		t.gapless = true
		t.delay = int64(b[0])<<4 | int64(b[1])>>4
		t.padding = int64(b[1]&15)<<8 | int64(b[2])
	}
	return t, true
}

type checkpoint struct{ no, off int64 }

// demuxer finds the frames of a file.
type demuxer struct {
	stream
	r   io.ReadSeeker
	dec *Decoder

	buf    []byte // holds n bytes of the file from offset bufOff
	bufOff int64
	n      int
	rpos   int64 // the reader's position, or -1

	first, end int64 // the first audio frame and the end of the audio
	off        int64 // where to look for the next frame
	no         int64 // and its number
	prev       int   // the length of the last frame, or 0 after a seek

	spf, skip int64 // samples per frame, and samples trimmed off the start
	length    int64 // of the timeline, or -1
	exact     bool

	index []checkpoint
	// The frame found behind damage that has been reported but not delivered.
	held    found
	hasHeld bool
}

// found is a frame and what preceded it.
type found struct {
	off     int64
	size    int
	lost    int64 // frames that the damage before it is taken to have held
	damaged bool
}

// window returns the bytes of the file from off: lookahead bytes, or all there
// are before d.end. The slice is valid until the next call.
func (d *demuxer) window(off int64) ([]byte, error) {
	want := int(max(0, min(d.end-off, lookahead)))
	if off < d.bufOff || off+int64(want) > d.bufOff+int64(d.n) {
		keep := 0
		if off >= d.bufOff && off < d.bufOff+int64(d.n) {
			keep = copy(d.buf, d.buf[off-d.bufOff:d.n])
		}
		d.bufOff, d.n = off, keep
		if at := off + int64(keep); d.rpos != at {
			if _, err := d.r.Seek(at, io.SeekStart); err != nil {
				d.rpos = -1
				return nil, err
			}
			d.rpos = at
		}
		full := int(min(d.end-off, int64(len(d.buf))))
		for empty := 0; d.n < full; {
			k, err := d.r.Read(d.buf[d.n:full])
			d.n += k
			d.rpos += int64(k)
			if err == io.EOF {
				d.end = d.bufOff + int64(d.n) // shorter than it was
				break
			}
			if err == nil && k == 0 {
				if empty++; empty > 100 {
					err = io.ErrNoProgress
				}
			}
			if err != nil {
				d.rpos = -1
				return nil, err
			}
		}
		want = min(want, d.n)
	}
	i := int(off - d.bufOff)
	return d.buf[i:min(i+want, d.n)], nil
}

// find locates the next frame from d.off, passing over tags and damage. At the
// end it returns io.EOF, with damaged set if what was left was not a tag. It
// moves d.off to the frame. Frames of another sample rate, as where two files
// have been joined, give an error wrapping errors.ErrUnsupported and leave
// d.off before them.
func (d *demuxer) find() (f found, err error) {
	for d.off < d.end {
		b, err := d.window(d.off)
		if err != nil {
			return f, err
		}
		rest := d.end - d.off
		if _, size, ok := d.frame(b); ok && int64(size) <= rest {
			return found{off: d.off, size: size, damaged: f.damaged, lost: f.lost}, nil
		}
		if n := tagLength(b, rest); n > 0 {
			d.off += min(n, rest)
			continue
		}
		// Padding longer than the window shows.
		if len(b) > 0 && b[0] == 0 {
			if padding, err := d.zeros(d.off); err != nil {
				return f, err
			} else if padding {
				d.off = d.end
				continue
			}
			if b, err = d.window(d.off); err != nil {
				return f, err
			}
		}
		if rate := d.changed(b, rest); rate != 0 {
			return f, core.Errorf(errors.ErrUnsupported, core.MP3, d.off, "sample rate changes to %d Hz", rate)
		}
		// Lost sync: search for a frame that another one follows.
		f.damaged = true
		from := d.off
		for d.off++; d.off < d.end; d.off++ {
			b, err := d.window(d.off)
			if err != nil {
				return f, err
			}
			if len(b) == 0 || b[0] != 0xff {
				continue
			}
			if _, size, ok := d.frame(b); ok && d.confirmed(b, size, d.end-d.off) {
				if d.prev > 0 {
					if lost := (d.off - from + int64(d.prev/2)) / int64(d.prev); lost <= maxLost {
						f.lost = lost
					}
				}
				f.off, f.size = d.off, size
				return f, nil
			}
		}
	}
	d.off = max(d.off, d.end)
	return f, io.EOF
}

// Next implements core.Demuxer.
func (d *demuxer) Next(p *core.Packet) error {
	f, ok := d.held, d.hasHeld
	d.hasHeld = false
	if !ok {
		var err error
		at := d.off
		f, err = d.find()
		if f.damaged && (err == nil || err == io.EOF) {
			d.held, d.hasHeld = f, err == nil
			return core.Errorf(ErrFormat, core.MP3, at, "lost synchronisation")
		}
		if err == io.EOF && !d.exact {
			d.length = max(0, d.no*d.spf-d.skip) // now counted
		}
		if err != nil {
			return err
		}
	}
	b, err := d.window(f.off)
	if err != nil {
		return err
	}
	if f.damaged {
		d.dec.resLen = 0 // the reservoir has a hole
	}
	d.no += f.lost
	if len(d.index) == 0 || d.no >= d.index[len(d.index)-1].no+indexStep {
		d.index = append(d.index, checkpoint{d.no, f.off})
	}
	*p = core.Packet{Data: b[:min(f.size, len(b))], Pos: d.no*d.spf - d.skip, Frames: int(d.spf)}
	d.no++
	d.off, d.prev = f.off+int64(f.size), f.size
	return nil
}

// SeekTo implements core.Demuxer. It starts early enough for the frame before
// the one holding pos to have its whole bit reservoir.
func (d *demuxer) SeekTo(pos int64) error {
	if pos > 1<<61 {
		pos = 1 << 61
	}
	target := max(0, (max(pos, -d.skip)+d.skip)/d.spf-2)
	i := 0
	for lo, hi := 0, len(d.index); lo < hi; {
		if mid := int(uint(lo+hi) >> 1); d.index[mid].no <= target-ringSize {
			i, lo = mid, mid+1
		} else {
			hi = mid
		}
	}
	d.off, d.no, d.prev, d.hasHeld = d.first, 0, 0, false
	if i < len(d.index) {
		d.off, d.no = d.index[i].off, d.index[i].no
	}

	// The frames passed, with the bytes of main data each carries.
	var ring [ringSize]struct {
		off, no int64
		main    int
	}
	count := 0
	for {
		f, err := d.find()
		if err == io.EOF || errors.Is(err, errors.ErrUnsupported) {
			return nil // Next reports a change of rate
		}
		if err != nil {
			return err
		}
		b, err := d.window(f.off)
		if err != nil {
			return err
		}
		h, _, _ := d.frame(b)
		d.no += f.lost
		if len(d.index) == 0 || d.no >= d.index[len(d.index)-1].no+indexStep {
			d.index = append(d.index, checkpoint{d.no, f.off})
		}
		e := &ring[count%ringSize]
		e.off, e.no, e.main = f.off, d.no, f.size-h.dataOffset()
		count++
		if d.no >= target {
			break
		}
		d.no++
		d.off, d.prev = f.off+int64(f.size), f.size
	}
	j := count - 1
	for have := 0; j > 0 && count-j < ringSize && have < maxReservoir; {
		j--
		have += ring[j%ringSize].main
	}
	d.off, d.no, d.prev = ring[j%ringSize].off, ring[j%ringSize].no, 0
	return nil
}

// Length implements core.Demuxer.
func (d *demuxer) Length() (int64, bool) { return d.length, d.exact }

// zeros reports whether there is nothing but zeros from off to the end of the
// audio. It gives up, with false, beyond maxPadding bytes.
func (d *demuxer) zeros(off int64) (bool, error) {
	if off < 0 || d.end-off > maxPadding {
		return false, nil
	}
	for off < d.end {
		b, err := d.window(off)
		if err != nil || len(b) == 0 {
			return false, err
		}
		for _, c := range b {
			if c != 0 {
				return false, nil
			}
		}
		off += int64(len(b))
	}
	return true, nil
}

// trimTags moves d.end back over the tags at the end of the file.
func (d *demuxer) trimTags(start int64) error {
	var b [227]byte
	read := func(back int64, n int) (bool, error) {
		if d.end-back < start {
			return false, nil
		}
		if _, err := d.r.Seek(d.end-back, io.SeekStart); err != nil {
			return false, err
		}
		_, err := io.ReadFull(d.r, b[:n])
		return err == nil, err
	}
	for {
		before := d.end
		// ID3v1, with its extension in front of it.
		if ok, err := read(128, 3); err != nil {
			return err
		} else if ok && string(b[:3]) == "TAG" {
			d.end -= 128
			if ok, err := read(227, 4); err != nil {
				return err
			} else if ok && string(b[:4]) == "TAG+" {
				d.end -= 227
			}
		}
		// APE: the footer gives the size of all but the header.
		if ok, err := read(32, 32); err != nil {
			return err
		} else if ok && string(b[:8]) == "APETAGEX" {
			n := int64(binary.LittleEndian.Uint32(b[12:]))
			if b[23]&0x80 != 0 {
				n += 32
			}
			if n >= 32 && n <= d.end-start {
				d.end -= n
			}
		}
		// ID3v2 appended, found by its footer.
		if ok, err := read(10, 10); err != nil {
			return err
		} else if ok && string(b[:3]) == "3DI" && (b[6]|b[7]|b[8]|b[9])&0x80 == 0 {
			n := 20 + (int64(b[6])<<21 | int64(b[7])<<14 | int64(b[8])<<7 | int64(b[9]))
			if n <= d.end-start {
				d.end -= n
			}
		}
		if d.end == before {
			return nil
		}
	}
}

func open(r io.ReadSeeker, start int64, o core.Options) (core.Demuxer, core.Decoder, error) {
	end, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, nil, err
	}
	d := &demuxer{r: r, dec: newDecoder(o), end: end, rpos: -1, buf: make([]byte, bufferSize), length: -1}
	if err := d.trimTags(start); err != nil {
		return nil, nil, err
	}

	// The first frame, which may be an information tag.
	for d.off = start; ; d.off++ {
		if d.off >= d.end || d.off-start >= bufferSize {
			return nil, nil, core.Errorf(ErrFormat, core.MP3, start, "no frame found")
		}
		b, err := d.window(d.off)
		if err != nil {
			return nil, nil, err
		}
		h, ok := parseHeader(b)
		if !ok {
			continue
		}
		d.stream = stream{ref: h}
		atEnd := d.off+int64(len(b)) == d.end
		if h.Bitrate == 0 {
			if d.free = freeLength(h, b, atEnd); d.free == 0 {
				continue
			}
		}
		_, size, ok := d.frame(b)
		// At the very start one frame is enough, even a truncated one.
		if ok && (d.off == start || d.confirmed(b, size, d.end-d.off)) {
			break
		}
	}
	b, err := d.window(d.off)
	if err != nil {
		return nil, nil, err
	}
	h, size, _ := d.frame(b)
	d.spf = int64(h.Samples())
	frames, taggedBytes := int64(-1), int64(-1)
	if size <= len(b) {
		if t, ok := parseTag(h, b[:size]); ok {
			frames, taggedBytes = t.frames, t.bytes
			if t.gapless {
				d.skip = t.delay + decoderDelay
			}
			if t.gapless && frames >= 0 {
				d.length = max(0, frames*d.spf-t.delay-t.padding)
				// A file longer than the tag says, as joined files are, is
				// not to be cut short.
				d.exact = taggedBytes < 0 || d.end-d.off <= taggedBytes+int64(2*size)
				if !d.exact {
					// Zeros after the tagged bytes are padding, not audio.
					if d.exact, err = d.zeros(d.off + taggedBytes); err != nil {
						return nil, nil, err
					}
				}
			}
			d.off += int64(size)
			if next, err := d.window(d.off); err != nil {
				return nil, nil, err
			} else if audio, _, ok := d.frame(next); ok {
				h = audio
			}
		}
	}
	d.first = d.off
	d.dec.setFormat(h)
	d.dec.settled = true

	if !d.exact {
		bytesPerFrame := float64(d.free)
		if h.Bitrate > 0 {
			bytesPerFrame = float64(d.spf) / 8 * float64(h.Bitrate) / float64(h.SampleRate)
		}
		if frames < 0 && bytesPerFrame > 0 {
			frames = int64(float64(d.end-d.first)/bytesPerFrame + 0.5)
		}
		if frames >= 0 {
			d.length = max(0, frames*d.spf-d.skip)
		}
	}
	entries := (d.end-d.first)/(indexStep*int64(max(size, 1))) + 2
	d.index = make([]checkpoint, 0, min(entries, 1<<16))
	return d, d.dec, nil
}
