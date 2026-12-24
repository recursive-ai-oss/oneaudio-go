package flac

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
)

// FLAC frames do not record their length, so the demuxer finds where a frame
// ends by decoding it, into the Decoder's buffer. A frame is taken only when
// its two checksums hold, which also makes resynchronising and seeking by
// bisection safe.

type seekPoint struct{ sample, offset uint64 } // offset from the first frame

// landing is a frame found while seeking.
type landing struct{ offset, pos int64 }

type demuxer struct {
	r    io.ReadSeeker
	dec  *Decoder
	opts core.Options

	base  int64 // where the input starts in r, for error offsets
	first int64 // offset of the first frame
	size  int64 // end of the input

	// buf holds the input from offset bufOff; cur is the read position in it.
	// Its capacity follows what has actually been read.
	buf    []byte
	bufOff int64
	cur    int
	eof    bool
	bound  int // the largest frame a sensible encoder writes

	h      header
	next   int64 // position of the next frame
	origin int64 // sample number of the first frame
	fixed  int64 // samples per frame number; 0 when the number counts samples
	total  int64 // -1 when unknown
	seek   []seekPoint

	target  int64 // what SeekTo asked for: frames before it are not heard
	skimmed bool  // the last frame was checked and not decoded

	lost     bool  // looking for the next frame after damage
	waste    int64 // bytes examined by failed attempts
	reported bool  // the input's early end has been reported
	end      error // ends the stream until the next seek

	alt frameDecoder // checks frames of another format
}

const (
	// How far into a stream without metadata the first frame is looked for.
	searchLimit = 1 << 20
	// Failed attempts may examine twice the bytes passed and this much more
	// before resynchronising jumps over what it examined, which keeps hostile
	// input from costing more than linear time.
	wasteAllowance = 4 << 20
)

func (m *demuxer) errorf(kind error, format string, args ...any) *core.Error {
	return core.Errorf(kind, core.FLAC, m.offset()-m.base, format, args...)
}

// offset is the read position in r.
func (m *demuxer) offset() int64 { return m.bufOff + int64(m.cur) }

// reposition moves the read position to off.
func (m *demuxer) reposition(off int64) error {
	if off >= m.bufOff && off <= m.bufOff+int64(len(m.buf)) {
		m.cur = int(off - m.bufOff)
		return nil
	}
	if _, err := m.r.Seek(off, io.SeekStart); err != nil {
		return err
	}
	m.buf, m.bufOff, m.cur, m.eof = m.buf[:0], off, 0, false
	return nil
}

// fill reads until want bytes follow the read position or the input ends.
func (m *demuxer) fill(want int) error {
	empty := 0
	for !m.eof && len(m.buf)-m.cur < want {
		if len(m.buf) == cap(m.buf) {
			dst := m.buf[:0]
			if m.cur <= cap(m.buf)/2 {
				dst = make([]byte, 0, max(2*cap(m.buf), 32<<10))
			}
			m.bufOff += int64(m.cur)
			m.buf, m.cur = append(dst, m.buf[m.cur:]...), 0
		}
		n, err := m.r.Read(m.buf[len(m.buf):cap(m.buf)])
		m.buf = m.buf[:len(m.buf)+n]
		switch {
		case err == io.EOF:
			m.eof = true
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

// attempt decodes the frame at the read position. It returns its length, or the
// bytes examined and why there is no frame there. An error ends the stream.
func (m *demuxer) attempt() (n int, st status, err error) {
	limit := m.opts.Limits.MaxPacketBytes
	for want := min(m.bound, limit); ; {
		if err := m.fill(want); err != nil {
			return 0, corrupt, err
		}
		w := m.buf[m.cur:]
		cut := len(w) > limit
		if cut {
			w = w[:limit]
		}
		if st = parseHeader(w, &m.h); st != ok {
			return min(len(w), 16), st, nil
		}
		if !m.dec.matches(&m.h) {
			n, st = m.otherFormat(w)
			if st == ok {
				return 0, corrupt, m.errorf(errors.ErrUnsupported, "the format changes inside the stream")
			}
		} else if m.h.blockSize > m.dec.maxBlock {
			return m.h.size, corrupt, nil
		} else if m.skimmed = !m.dec.verify && max(m.next, m.position(&m.h))+int64(m.h.blockSize) <= m.target; m.skimmed {
			m.dec.skimming = true
			n, st = m.dec.walk(w, &m.h)
			m.dec.skimming = false
		} else {
			n, st = m.dec.decode(w, &m.h)
		}
		if st != shortData {
			return n, st, nil
		}
		if cut || len(w) == limit && !m.eof {
			if limit < m.bound {
				return 0, corrupt, m.errorf(core.ErrLimit, "frame larger than %d bytes", limit)
			}
			return n, corrupt, nil
		}
		if m.eof {
			return n, shortData, nil
		}
		want = 2 * len(w)
	}
}

// otherFormat tries the frame at w, whose header differs from the stream's
// format, to tell a real change of format from damage.
func (m *demuxer) otherFormat(w []byte) (int, status) {
	h := m.h
	if h.bps == 0 {
		h.bps = m.dec.bps
	}
	m.alt.verify = true
	m.alt.channels, m.alt.bps = h.channels, h.bps
	return m.alt.decode(w, &h)
}

// sync advances to the next sync code and reports whether there is one.
func (m *demuxer) sync() (bool, error) {
	for {
		if err := m.fill(m.window()); err != nil {
			return false, err
		}
		for {
			w := m.buf[m.cur:]
			i := bytes.IndexByte(w, 0xff)
			if i < 0 {
				m.cur = len(m.buf)
				break
			}
			m.cur += i
			if i+1 >= len(w) {
				break
			}
			if syncs(w[i:]) {
				return true, nil
			}
			m.cur++
		}
		if m.eof {
			return false, nil
		}
	}
}

// pass moves past a position where an attempt failed.
func (m *demuxer) pass(examined int) {
	m.waste += int64(examined)
	step := 1
	if m.waste > 2*(m.offset()-m.first)+wasteAllowance {
		step = max(1, examined)
	}
	m.cur = min(m.cur+step, len(m.buf))
}

// skipFailed moves past a failed attempt of n bytes. A whole frame that cannot
// be decoded is passed over entirely, so that no byte pays for two of them.
func (m *demuxer) skipFailed(n int, st status) {
	if st == invalid {
		m.cur = min(m.cur+n, len(m.buf))
		return
	}
	m.pass(n)
}

// position is where on the timeline the frame with header h starts.
func (m *demuxer) position(h *header) int64 {
	n := h.number
	if !h.variable && m.fixed > 0 {
		n *= m.fixed
	}
	return n - m.origin
}

// Next implements core.Demuxer.
func (m *demuxer) Next(p *core.Packet) error {
	m.dec.ready = nil
	for m.end == nil {
		if err := m.fill(m.window()); err != nil {
			return err
		}
		if m.cur >= len(m.buf) {
			return m.finish()
		}
		if m.lost {
			found, err := m.sync()
			if err != nil {
				return err
			}
			if !found {
				return m.finish()
			}
		}
		// After damage most candidates are not frames: see frameDecoder.verify.
		m.dec.verify = m.lost
		n, st, err := m.attempt()
		m.dec.verify = false
		if err != nil {
			if errors.Is(err, errors.ErrUnsupported) || errors.Is(err, core.ErrLimit) {
				m.end = err
			}
			return err
		}
		if st == ok {
			return m.emit(p, n)
		}
		if m.lost {
			m.skipFailed(n, st)
			continue
		}
		if m.trailer() {
			return m.finish()
		}
		why := "damaged frame"
		if st == shortData {
			why = "the last frame is cut short"
		}
		err = m.errorf(core.ErrFormat, "%s", why)
		m.lost = true
		m.pass(n)
		return err
	}
	return m.end
}

func (m *demuxer) emit(p *core.Packet, n int) error {
	size := m.h.blockSize
	// A frame says where it belongs. One that is ahead of its place marks lost
	// audio; a number that goes back, or past the end, is not believed.
	pos := m.next
	if at := m.position(&m.h); at > pos && (m.total < 0 || at < m.total) {
		pos = at
	}
	data := m.buf[m.cur : m.cur+n]
	var err error
	if m.total >= 0 && pos+int64(size) > m.total {
		// The total is wrong: it must not cut the audio that is there.
		if m.opts.Strict {
			err = m.errorf(core.ErrFormat, "more than the %d samples of STREAMINFO", m.total)
		}
		m.total = -1
	}
	if most := m.dec.info.MaxFrameSize; m.opts.Strict && most > 0 && n > most {
		err = m.errorf(core.ErrFormat, "frame of %d bytes, more than the %d of STREAMINFO", n, most)
	}
	m.cur += n
	m.next = pos + int64(size)
	m.lost = false
	if err != nil {
		return err
	}
	*p = core.Packet{Data: data, Pos: pos, Frames: size}
	if !m.skimmed {
		m.dec.ready, m.dec.readyCount = data, size
	}
	return nil
}

// finish is the end of the input.
func (m *demuxer) finish() error {
	if m.opts.Strict && !m.reported && m.next < m.total {
		m.reported = true
		return m.errorf(core.ErrFormat, "ends after %d of %d samples", m.next, m.total)
	}
	return io.EOF
}

// trailer reports whether all that is left is a tag or zero padding, which is
// not damage.
func (m *demuxer) trailer() bool {
	rest := m.buf[m.cur:]
	if bytes.HasPrefix(rest, []byte("APETAGEX")) || bytes.HasPrefix(rest, []byte("ID3")) {
		return true
	}
	if !m.eof {
		return false
	}
	if len(rest) == 128 && bytes.HasPrefix(rest, []byte("TAG")) {
		return true
	}
	return len(bytes.TrimLeft(rest, "\x00")) == 0
}

// Length implements core.Demuxer.
func (m *demuxer) Length() (int64, bool) { return m.total, m.total >= 0 }

// probe returns the first frame starting at or after off and before end.
func (m *demuxer) probe(off, end int64) (landing, bool, error) {
	if err := m.reposition(off); err != nil {
		return landing{}, false, err
	}
	for {
		found, err := m.sync()
		if err != nil || !found || m.offset() >= end {
			return landing{}, false, err
		}
		m.dec.verify = true
		n, st, err := m.attempt()
		m.dec.verify = false
		if err != nil {
			var bad *core.Error
			if !errors.As(err, &bad) {
				return landing{}, false, err
			}
			n = 1
		} else if st == ok {
			return landing{m.offset(), m.position(&m.h)}, true, nil
		}
		m.skipFailed(n, st)
	}
}

// SeekTo implements core.Demuxer: it bisects the file for the last frame
// starting at or before pos, narrowed first by the seek table. Frames are
// trusted for their position, the table is not.
func (m *demuxer) SeekTo(pos int64) error {
	m.dec.ready = nil
	m.end, m.lost, m.reported, m.waste = nil, false, false, 0
	at := landing{offset: m.first}
	if pos > 0 {
		end := m.size
		before, after := -1, -1
		for i, s := range m.seek {
			if s.offset >= uint64(m.size-m.first) || s.sample > 1<<62 {
				continue
			}
			if int64(s.sample)-m.origin <= pos {
				before = i
			} else {
				after = i
				break
			}
		}
		if before >= 0 {
			f, found, err := m.probe(m.first+int64(m.seek[before].offset), end)
			if err != nil {
				return err
			}
			if found && f.pos >= 0 && f.pos <= pos {
				at = f
			}
		}
		if after >= 0 {
			f, found, err := m.probe(m.first+int64(m.seek[after].offset), end)
			if err != nil {
				return err
			}
			if found && f.pos > pos && f.offset > at.offset {
				end = f.offset
			}
		}
		// Stop once reading forward is cheaper than another probe.
		for end-at.offset > 64<<10 {
			mid := at.offset + (end-at.offset)/2
			f, found, err := m.probe(mid, end)
			if err != nil {
				return err
			}
			if found && f.pos >= at.pos && f.pos <= pos {
				at = f
			} else {
				end = mid
			}
		}
	}
	m.next, m.target = at.pos, pos
	return m.reposition(at.offset)
}

// newDemuxer reads the metadata of the stream starting at offset start of r,
// which is positioned there.
func newDemuxer(r io.ReadSeeker, start int64, o core.Options) (*demuxer, error) {
	size, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return nil, err
	}
	m := &demuxer{r: r, opts: o, size: size, bufOff: start, total: -1}
	var marker [4]byte
	if _, err := io.ReadFull(r, marker[:]); err != nil {
		return nil, m.readError(err)
	}
	if string(marker[:]) != "fLaC" {
		// A stream picked up part way, as from a multicast (RFC 9639 7):
		// frames alone, which carry their own format.
		if err := m.headerless(start); err != nil {
			return nil, err
		}
		return m, nil
	}
	info, l, err := m.metadata(start + 4)
	if err != nil {
		return nil, err
	}
	if m.dec, err = makeDecoder(info, l, o.Limits); err != nil {
		return nil, err
	}
	if info.TotalSamples > 0 {
		m.total = info.TotalSamples
	}
	m.setBound()
	m.buf, m.bufOff, m.cur, m.eof = m.buf[:0], m.first, 0, false
	if _, err := r.Seek(m.first, io.SeekStart); err != nil {
		return nil, err
	}
	if err := m.fill(m.window()); err != nil {
		return nil, err
	}
	if info.MinBlockSize == info.MaxBlockSize {
		m.fixed = int64(info.MaxBlockSize)
	}
	var h header
	if w := m.buf[m.cur:]; parseHeader(w, &h) == ok {
		if !m.dec.matches(&h) {
			m.h = h
			if _, st := m.otherFormat(w); st == ok {
				return nil, m.errorf(core.ErrFormat, "the frames disagree with STREAMINFO")
			}
		} else {
			m.origin = m.position(&h)
		}
	}
	return m, nil
}

func (m *demuxer) readError(err error) error {
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		return m.errorf(core.ErrFormat, "ends inside the headers")
	}
	return err
}

// metadata reads the metadata blocks from offset off and leaves m.first at the
// first frame. Only STREAMINFO, the first seek table and the first comment
// block are read; the others are passed over.
func (m *demuxer) metadata(off int64) (info StreamInfo, l core.ChannelLayout, err error) {
	var mask uint32
	var haveMask, haveComment, haveSeek bool
	for i, last := 0, false; !last; i++ {
		m.bufOff = off
		if _, err := m.r.Seek(off, io.SeekStart); err != nil {
			return info, 0, err
		}
		var h [4]byte
		if _, err := io.ReadFull(m.r, h[:]); err != nil {
			return info, 0, m.readError(err)
		}
		last = h[0]&0x80 != 0
		kind, n := int(h[0]&0x7f), blockLength(h[:])
		if kind == 127 || int64(n) > m.size-off-4 {
			return info, 0, m.errorf(core.ErrFormat, "bad metadata block")
		}
		if i == 0 && (kind != blockStreamInfo || n != streamInfoSize) {
			return info, 0, m.errorf(core.ErrFormat, "the first metadata block is not STREAMINFO")
		}
		var body []byte
		if i == 0 || kind == blockSeekTable && !haveSeek || kind == blockVorbisComment && !haveComment {
			if n <= m.opts.Limits.MaxHeaderBytes {
				// Grows with what is there, not with the declared length.
				if body, err = io.ReadAll(io.LimitReader(m.r, int64(n))); err != nil {
					return info, 0, err
				}
				if len(body) != n {
					return info, 0, m.errorf(core.ErrFormat, "ends inside the headers")
				}
			} else if i == 0 {
				return info, 0, m.errorf(core.ErrLimit, "metadata of %d bytes", n)
			}
		}
		switch {
		case i == 0:
			if info, err = parseStreamInfo(body, m.opts.Strict, off+4-m.base); err != nil {
				return info, 0, err
			}
		case kind == blockStreamInfo:
			if m.opts.Strict {
				return info, 0, m.errorf(core.ErrFormat, "two STREAMINFO blocks")
			}
		case kind == blockSeekTable && body != nil:
			haveSeek = true
			for ; len(body) >= 18; body = body[18:] {
				s := seekPoint{binary.BigEndian.Uint64(body), binary.BigEndian.Uint64(body[8:])}
				if s.sample != 1<<64-1 { // a placeholder
					m.seek = append(m.seek, s)
				}
			}
		case kind == blockVorbisComment && body != nil:
			haveComment = true
			var valid bool
			if mask, haveMask, valid = channelMask(body); !valid && m.opts.Strict {
				return info, 0, m.errorf(core.ErrFormat, "bad Vorbis comment block")
			}
		}
		off += 4 + int64(n)
	}
	m.first = off
	return info, layout(info.Channels, mask, haveMask), nil
}

// headerless finds the first frame of a stream that has no metadata and takes
// the format from it.
func (m *demuxer) headerless(start int64) error {
	m.first, m.bound = start, 1<<16
	m.bufOff = start
	if _, err := m.r.Seek(start, io.SeekStart); err != nil {
		return err
	}
	for {
		found, err := m.sync()
		if err != nil {
			return err
		}
		if !found || m.offset()-start > searchLimit {
			return m.errorf(errors.ErrUnsupported, "not a FLAC stream")
		}
		h, st := m.standalone()
		if st == ok {
			info := StreamInfo{MinBlockSize: 16, MaxBlockSize: maxBlockSize,
				SampleRate: h.sampleRate, Channels: h.channels, BitsPerSample: h.bps}
			if m.dec, err = makeDecoder(info, core.DefaultLayout(h.channels), m.opts.Limits); err != nil {
				return err
			}
			m.setBound()
			m.first, m.fixed = m.offset(), int64(h.blockSize)
			m.origin = m.position(&h)
			return nil
		}
		m.pass(16)
	}
}

// standalone tries the frame at the read position without a STREAMINFO.
func (m *demuxer) standalone() (header, status) {
	for want := 1 << 16; ; want *= 2 {
		if err := m.fill(want); err != nil {
			return header{}, corrupt
		}
		w := m.buf[m.cur:]
		h, _, st := checkFrame(w, &m.alt)
		if st != shortData || m.eof || len(w) >= min(m.opts.Limits.MaxPacketBytes, 4<<20) {
			return h, st
		}
	}
}

// checkFrame decodes a frame that states its whole format in its header, with
// buffers made for it in d.
func checkFrame(b []byte, d *frameDecoder) (header, int, status) {
	var h header
	if st := parseHeader(b, &h); st != ok {
		return h, 0, st
	}
	if h.sampleRate == 0 || h.bps == 0 {
		return h, 0, corrupt
	}
	d.verify = true
	d.channels, d.bps = h.channels, h.bps
	n, st := d.decode(b, &h)
	return h, n, st
}

func (m *demuxer) setBound() {
	d := m.dec
	m.bound = d.maxBlock*d.channels*(d.bps+1)/8 + 8*d.channels + 32
}

// window is how far to read ahead for a frame.
func (m *demuxer) window() int { return min(m.bound, m.opts.Limits.MaxPacketBytes) }
