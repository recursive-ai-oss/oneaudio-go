package aac

// Reading ADTS files: a sequence of frames, each with its own header, possibly
// with ID3 or APE tags around or between them. ADTS records neither a length
// nor the encoder's delay, so nothing is trimmed.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
)

const (
	bufferSize  = 64 << 10
	maxFrame    = 1<<13 - 1
	lookahead   = maxFrame + HeaderSize
	sniffRange  = 4096 // how much may precede the first frame
	indexStep   = 32   // blocks between the entries of the seek index
	probeBlocks = 32   // blocks tried to learn the output format
	// psBlocks is how far a mono stream with SBR is read for the first data
	// that shows whether it has parametric stereo.
	psBlocks = 1024
)

type indexEntry struct{ offset, block int64 }

type demuxer struct {
	r      io.ReadSeeker
	dec    *Decoder
	limits core.Limits

	ref     Header
	samples int64 // frames a block gives
	first   int64 // offset of the first frame
	size    int64 // end of the input

	// buf holds the input from offset bufOff; cur is the read position in it.
	buf    []byte
	bufOff int64
	cur    int

	block   int64  // blocks before the next one
	payload []byte // what is left of the current frame, in buf
	pending int    // blocks left in it
	crc     bool   // each of those blocks is followed by a checksum
	index   []indexEntry
	total   int64 // blocks in the file, or -1 until the end has been read

	estimate int64 // blocks in the file, guessed from its beginning
}

// sniff looks for consecutive ADTS frames near the start of head.
func sniff(head []byte) core.Match {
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
		h, ok := parseHeader(head[p:])
		if !ok {
			continue
		}
		need := 2
		if p > 0 {
			need = 3
		}
		for q := p; ; need-- {
			if need == 0 || atEnd && q == len(head) && q > p {
				if p == 0 {
					return core.Certain
				}
				return core.Possible
			}
			if q >= len(head) {
				break
			}
			next, ok := parseHeader(head[q:])
			if !ok || !next.same(h) {
				break
			}
			q += next.Size
		}
		// A file holding one truncated frame.
		if p == 0 && atEnd && h.Size > len(head) {
			return core.Possible
		}
	}
	return core.NoMatch
}

func open(r io.ReadSeeker, start int64, o core.Options) (core.Demuxer, core.Decoder, error) {
	size, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, nil, err
	}
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return nil, nil, err
	}
	m := &demuxer{r: r, limits: o.Limits, size: size, bufOff: start,
		buf: make([]byte, 0, bufferSize), total: -1, samples: frameSize}

	// The first frame is one that another frame, or the end, follows.
	if err := m.fill(sniffRange + 2*lookahead); err != nil {
		return nil, nil, err
	}
	at := m.find(m.buf, sniffRange, nil)
	if at < 0 {
		return nil, nil, core.Errorf(ErrFormat, core.AAC, start, "no ADTS frame")
	}
	m.cur = at
	m.first = m.offset()
	m.ref, _ = parseHeader(m.buf[at:])
	frame := m.buf[at:min(at+m.ref.Size, len(m.buf))]
	config, err := m.ref.config(frame[min(m.ref.HeaderLength, len(frame)):])
	if err != nil {
		return nil, nil, err
	}
	m.dec = newDecoder(config, o)
	m.index = append(m.index, indexEntry{m.first, 0})

	// Guess the length from the frames already read.
	var blocks, q int64
	for q = int64(at); q+HeaderSize <= int64(len(m.buf)); {
		h, ok := parseHeader(m.buf[q:])
		if !ok || !h.same(m.ref) || q+int64(h.Size) > int64(len(m.buf)) {
			break
		}
		blocks += int64(h.Blocks)
		q += int64(h.Size)
	}
	if blocks > 0 {
		m.estimate = int64(float64(size-m.first) / float64(q-int64(at)) * float64(blocks))
	}
	if err := m.probe(); err != nil {
		return nil, nil, err
	}
	return m, m.dec, nil
}

// probe decodes the first blocks until one settles the output format, which
// ADTS never declares, and goes back to the start.
func (m *demuxer) probe() error {
	if err := m.lookAhead(); err != nil {
		return err
	}
	buf := make([]float32, 2*m.dec.MaxFrames())
	var p core.Packet
	for range probeBlocks {
		err := m.Next(&p)
		if err == nil {
			_, err = m.dec.Decode(p.Data, buf)
		}
		if m.dec.settled || err == io.EOF {
			break
		}
		if err != nil && !errors.Is(err, ErrFormat) {
			return err
		}
	}
	// Nothing readable: the format stays as the header has it.
	m.dec.settled = true
	if m.dec.format.SampleRate != m.dec.config.SampleRate {
		m.samples = 2 * frameSize
	}
	m.dec.Reset()
	m.block, m.total = 0, -1
	return m.reposition(m.first)
}

// find returns the position in b, below limit, of a frame that is followed by
// another one or by the end of the input, or -1. With ref set the frame has to
// belong to its stream. Where such a frame has another starting inside it, the
// inner one is taken: a false header can happen to end where a real one starts.
func (m *demuxer) find(b []byte, limit int, ref *Header) int {
	p := m.candidate(b, limit, ref)
	for p >= 0 {
		h, _ := parseHeader(b[p:])
		inner := m.candidate(b[p+1:], h.Size-1, &h)
		if inner < 0 {
			break
		}
		p += 1 + inner
	}
	return p
}

func (m *demuxer) candidate(b []byte, limit int, ref *Header) int {
	atEnd := m.bufOff+int64(len(m.buf)) >= m.size
	for p := 0; p < limit && p+HeaderSize <= len(b); p++ {
		h, ok := parseHeader(b[p:])
		if !ok || ref != nil && !h.same(*ref) {
			continue
		}
		q := p + h.Size
		if q+HeaderSize > len(b) {
			if atEnd && q <= len(b) {
				return p
			}
			continue
		}
		if next, ok := parseHeader(b[q:]); ok && next.same(h) || tagLength(b[q:], int64(len(b)-q), atEnd) > 0 {
			return p
		}
	}
	return -1
}

// followed reports whether what comes after the frame of n bytes at the start
// of b can follow a frame.
func (m *demuxer) followed(b []byte, n int) bool {
	if n == len(b) {
		return true
	}
	next, ok := parseHeader(b[n:])
	return ok && next.same(m.ref) || tagLength(b[n:], int64(len(b)-n), true) > 0
}

// tagLength returns the length of the tag at the start of b, or 0 if there is
// none. rest is the number of bytes to the end of the input if atEnd.
func tagLength(b []byte, rest int64, atEnd bool) int64 {
	switch {
	case len(b) >= 10 && string(b[:3]) == "ID3" && (b[6]|b[7]|b[8]|b[9])&0x80 == 0:
		n := 10 + (int64(b[6])<<21 | int64(b[7])<<14 | int64(b[8])<<7 | int64(b[9]))
		if b[5]&0x10 != 0 { // footer
			n += 10
		}
		return n
	case len(b) >= 32 && string(b[:8]) == "APETAGEX":
		return 32 + int64(binary.LittleEndian.Uint32(b[12:]))
	case atEnd && len(b) >= 3 && string(b[:3]) == "TAG" && (rest == 128 || rest == 128+227):
		return rest
	}
	return 0
}

// offset is the read position in r.
func (m *demuxer) offset() int64 { return m.bufOff + int64(m.cur) }

func (m *demuxer) reposition(off int64) error {
	m.payload, m.pending = nil, 0
	if off >= m.bufOff && off <= m.bufOff+int64(len(m.buf)) {
		m.cur = int(off - m.bufOff)
		return nil
	}
	if _, err := m.r.Seek(off, io.SeekStart); err != nil {
		return err
	}
	m.buf, m.bufOff, m.cur = m.buf[:0], off, 0
	return nil
}

// fill reads until want bytes follow the read position or the input ends.
func (m *demuxer) fill(want int) error {
	if len(m.buf)-m.cur >= want || m.bufOff+int64(len(m.buf)) >= m.size {
		return nil
	}
	m.bufOff += int64(m.cur)
	m.buf = m.buf[:copy(m.buf, m.buf[m.cur:])]
	m.cur = 0
	for empty := 0; len(m.buf) < cap(m.buf) && m.bufOff+int64(len(m.buf)) < m.size; {
		n, err := m.r.Read(m.buf[len(m.buf):cap(m.buf)])
		m.buf = m.buf[:len(m.buf)+n]
		switch {
		case err == io.EOF:
			// Shorter than Seek said.
			m.size = m.bufOff + int64(len(m.buf))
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

func (m *demuxer) damaged(off int64, reason string) error {
	return core.Errorf(ErrFormat, core.AAC, off, "%s", reason)
}

// advance moves to the next frame and makes its blocks pending.
func (m *demuxer) advance() error {
	for {
		if err := m.fill(2 * lookahead); err != nil {
			return err
		}
		b := m.buf[m.cur:]
		if len(b) == 0 {
			m.total = m.block
			return io.EOF
		}
		off := m.offset()
		h, ok := parseHeader(b)
		if ok && h.same(m.ref) && h.Size <= len(b) {
			// A frame that nothing follows may be a false header in damaged
			// data: it must not swallow a frame that starts inside it.
			if !m.followed(b, h.Size) {
				if p := m.find(b[1:], h.Size-1, &m.ref); p >= 0 {
					m.cur += 1 + p
					return m.damaged(off, "false ADTS frame header")
				}
			}
			if h.Size > m.limits.MaxPacketBytes {
				return core.Errorf(ErrLimit, core.AAC, off, "frame of %d bytes", h.Size)
			}
			if m.block >= m.index[len(m.index)-1].block+indexStep {
				m.index = append(m.index, indexEntry{off, m.block})
			}
			m.payload, m.pending = b[h.HeaderLength:h.Size], h.Blocks
			m.crc = h.HeaderLength > HeaderSize
			m.cur += h.Size
			return nil
		}
		rest := m.size - off
		if n := tagLength(b, rest, true); n > 0 {
			if err := m.reposition(off + min(n, rest)); err != nil {
				return err
			}
			continue
		}
		// Lost: skip to the next frame of this stream.
		m.cur++
		for {
			if err := m.fill(2 * lookahead); err != nil {
				return err
			}
			b = m.buf[m.cur:]
			if len(b) < HeaderSize {
				m.cur = len(m.buf)
				break
			}
			// Positions whose next frame may not be in the buffer yet are
			// left for the next round.
			limit := len(b)
			if m.bufOff+int64(len(m.buf)) < m.size {
				limit -= lookahead
			}
			if p := m.find(b, limit, &m.ref); p >= 0 {
				m.cur += p
				break
			}
			m.cur += max(limit, 1)
			m.cur = min(m.cur, len(m.buf))
		}
		return m.damaged(off, "no ADTS frame where one was expected")
	}
}

// Next returns the next raw_data_block.
func (m *demuxer) Next(p *core.Packet) error {
	if m.pending == 0 {
		if err := m.advance(); err != nil {
			return err
		}
	}
	data := m.payload
	m.pending--
	if m.pending > 0 {
		// Blocks of one frame have no lengths: parsing one finds its end.
		n, err := m.dec.parse(data)
		if err != nil {
			// The rest of the frame is lost, and shows as a gap.
			p.Data, p.Pos, p.Skip, p.Frames = data, m.block*m.samples, 0, int(m.samples)
			m.block += int64(m.pending) + 1
			m.pending = 0
			return nil
		}
		data = data[:n]
		if m.crc {
			n += 2
		}
		m.payload = m.payload[min(n, len(m.payload)):]
	}
	p.Data, p.Pos, p.Skip, p.Frames = data, m.block*m.samples, 0, int(m.samples)
	m.block++
	return nil
}

// SeekTo positions the demuxer on the block that holds pos.
func (m *demuxer) SeekTo(pos int64) error {
	target := max(pos, 0) / m.samples
	from := m.index[0]
	for _, e := range m.index {
		if e.block > target {
			break
		}
		from = e
	}
	if m.block > target || m.block < from.block {
		if err := m.reposition(from.offset); err != nil {
			return err
		}
		m.block = from.block
	}
	var p core.Packet
	for m.block < target {
		err := m.Next(&p)
		if err == io.EOF {
			break
		}
		if err != nil && !errors.Is(err, ErrFormat) {
			return err
		}
	}
	return nil
}

// Length is exact once the end has been read.
func (m *demuxer) Length() (int64, bool) {
	switch {
	case m.total >= 0:
		return m.total * m.samples, true
	case m.estimate > 0:
		return m.estimate * m.samples, false
	}
	return -1, false
}

// lookAhead reads the first blocks for what one block may not show: whether
// there is SBR data at all, and for a mono stream whether it has parametric
// stereo, which takes a payload that can be read: one is looked for further,
// as a stream cut out of a longer one has none before its next SBR header. It
// goes back to the start. A decoder of single packets cannot look ahead.
func (m *demuxer) lookAhead() error {
	c := &m.dec.config
	var parser sbrParser
	var f sbrFrame
	var p core.Packet
	for i := 0; i < probeBlocks || c.SBR && c.Channels == 1 && i < psBlocks; i++ {
		err := m.Next(&p)
		if err == io.EOF {
			break
		}
		if err == nil {
			_, err = m.dec.parse(p.Data)
		}
		if err != nil {
			if errors.Is(err, ErrFormat) {
				continue
			}
			// Further on, it is for reading to report.
			if i >= probeBlocks {
				break
			}
			return err
		}
		if m.dec.fills == 0 {
			continue
		}
		c.SBR = true
		if c.Channels != 1 {
			break
		}
		parser.parse(&f, m.dec.payload[:m.dec.fillLen], 2*c.SampleRate, m.dec.fillPair)
		if f.ok {
			c.PS, c.PSAbsent = f.hasPS, !f.hasPS
			break
		}
	}
	m.block, m.total = 0, -1
	return m.reposition(m.first)
}
