package flac

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"time"

	"recursiveai.org/go/oneaudio/internal/core"
)

// source finds the frames of a file: a demuxer, or the Ogg reader.
type source interface {
	Next(p *core.Packet) error
	SeekTo(pos int64) error
	Length() (frames int64, exact bool)
}

// Stream is the decoded audio of a FLAC or Ogg FLAC file, read as float32 or as
// integers; it is oneaudio.Stream with ReadInt and StreamInfo. It comes from
// Open; its zero value is not usable. It is for one goroutine at a time.
type Stream struct {
	src    source
	dec    *Decoder
	info   StreamInfo
	strict bool
	pkt    core.Packet

	off, end   int   // frames of the decoded block still to be read
	gap        int64 // frames of silence to be read before them
	pos        int64 // the next frame read
	maxSilence int64
	silence    int64 // gap frames that may still be inserted
	err        error // ends reading until the next seek
	closed     bool

	pending       error // damage not yet known to lie after the position
	pendingNum    int
	skipped       int
	skippedFrames int64
}

var errClosed = fmt.Errorf("oneaudio: flac: %w", fs.ErrClosed)

// Open reads the headers of r. The input starts at r's current position, past
// which any ID3v2 tags are skipped, and runs to its end; the Stream owns r's
// position until Close.
//
// Ogg FLAC (RFC 9639 10.1) is read too. Its chained links play one after
// another while they have the channel count, sample rate and bit depth of the
// first; at one that differs reading ends with an error wrapping
// errors.ErrUnsupported.
//
// A stream without the "fLaC" marker and metadata is read from its first whole
// frame, taking the format from it; its length is then unknown.
func Open(r io.ReadSeeker, opts ...Option) (*Stream, error) {
	o := core.Resolve(opts)
	base, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, fmt.Errorf("oneaudio: flac: %w", err)
	}
	start, err := skipID3(r, base)
	if err != nil {
		return nil, fmt.Errorf("oneaudio: flac: %w", err)
	}
	rd := &Stream{strict: o.Strict}
	if err := rd.open(r, base, start, o); err != nil {
		var bad *core.Error
		if errors.As(err, &bad) {
			return nil, err
		}
		return nil, fmt.Errorf("oneaudio: flac: %w", err)
	}
	rd.info = rd.dec.info
	frames := o.Limits.MaxSilence.Seconds() * float64(rd.info.SampleRate)
	rd.maxSilence = int64(min(frames, 1<<62))
	rd.silence = rd.maxSilence
	return rd, nil
}

// open finds the frames of the input that starts at base in r, its audio at
// start. Error offsets count from base.
func (rd *Stream) open(r io.ReadSeeker, base, start int64, o core.Options) error {
	ogg, err := isOgg(r, start)
	if err != nil {
		return err
	}
	if ogg {
		if base != 0 {
			r = &offsetReader{r, base}
		}
		demux, dec, err := openOgg(r, start-base, o)
		if err != nil {
			return err
		}
		rd.src, rd.dec = demux, dec
		return nil
	}
	m, err := newDemuxer(r, start, o)
	if err != nil {
		var bad *core.Error
		if errors.As(err, &bad) && bad.Offset >= base {
			bad.Offset -= base
		}
		return err
	}
	m.base = base
	rd.src, rd.dec = m, m.dec
	return nil
}

// skipID3 leaves r after the ID3v2 tags at off and returns that offset.
func skipID3(r io.ReadSeeker, off int64) (int64, error) {
	for {
		if _, err := r.Seek(off, io.SeekStart); err != nil {
			return 0, err
		}
		var h [10]byte
		if _, err := io.ReadFull(r, h[:]); err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return 0, err
		}
		if string(h[:3]) != "ID3" || h[3] == 0xff || h[4] == 0xff || (h[6]|h[7]|h[8]|h[9])&0x80 != 0 {
			_, err := r.Seek(off, io.SeekStart)
			return off, err
		}
		off += 10 + (int64(h[6])<<21 | int64(h[7])<<14 | int64(h[8])<<7 | int64(h[9]))
		if h[5]&0x10 != 0 { // a footer
			off += 10
		}
	}
}

// StreamInfo returns the STREAMINFO block. For a stream without one it holds
// the format and the widest block sizes.
func (s *Stream) StreamInfo() StreamInfo { return s.info }

// Format is the format of the samples.
func (s *Stream) Format() Format { return s.dec.format }

// Len is the length in frames, or -1 if unknown. exact reports that it is the
// file's own count. A damaged or truncated file may end before it, and should a
// file turn out to hold more, the length becomes unknown. It can so change, or
// an unknown length become known, while the Stream is read or sought.
func (s *Stream) Len() (frames int64, exact bool) { return s.src.Length() }

// next returns up to want frames: their samples, or nil for silence. It returns
// 0 frames once r.err is set.
func (s *Stream) next(want int) ([]int32, int) {
	ch := s.dec.channels
	for s.err == nil {
		room := int64(want)
		if length, exact := s.src.Length(); exact {
			if s.pos >= length {
				s.err = io.EOF
				break
			}
			room = min(room, length-s.pos)
		}
		switch {
		case s.gap > 0:
			k := int(min(room, s.gap))
			s.gap -= int64(k)
			s.pos += int64(k)
			return nil, k
		case s.off < s.end:
			k := min(int(room), s.end-s.off)
			src := s.dec.out[s.off*ch : (s.off+k)*ch]
			s.off += k
			s.pos += int64(k)
			return src, k
		}
		s.fill()
	}
	return nil, 0
}

// fill takes the next frame, leaving what is to be read in gap and off:end, or
// setting err.
func (s *Stream) fill() {
	s.off, s.end = 0, 0
	if err := s.src.Next(&s.pkt); err != nil {
		switch {
		case err == io.EOF:
			if s.report() {
				s.err = io.EOF
			}
		case errors.Is(err, core.ErrFormat):
			if s.pending == nil {
				s.pending = err
			}
			s.pendingNum++
		default:
			s.err = err
		}
		return
	}
	start, skip, frames := s.pkt.Pos, s.pkt.Skip, s.pkt.Frames
	if start+int64(frames) <= s.pos {
		// Before a seek target, where damage does not matter either.
		s.pending, s.pendingNum = nil, 0
		return
	}
	// The demuxer of a FLAC file has decoded the frame already; the packets
	// of an Ogg file are decoded here.
	n, err := s.dec.packet(s.pkt.Data, math.MaxInt)
	if err != nil {
		if errors.Is(err, core.ErrFormat) {
			// The next frame's position shows how much is missing.
			if s.pending == nil {
				s.pending = err
			}
			s.pendingNum++
		} else {
			s.err = err
		}
		return
	}
	frames = max(0, min(frames, n-skip))
	reported := s.pending != nil
	if !s.report() {
		return
	}
	if start < s.pos {
		s.off, s.end = skip+int(s.pos-start), skip+frames
		return
	}
	s.off, s.end = skip, skip+frames
	missing := start - s.pos
	switch {
	case missing == 0:
		return
	case s.strict:
		s.err = core.Errorf(core.ErrFormat, core.FLAC, -1, "%d frames missing", missing)
	case missing > s.silence:
		rate := float64(s.dec.info.SampleRate)
		s.err = core.Errorf(core.ErrLimit, core.FLAC, -1,
			"more than %v of audio missing", time.Duration(float64(s.maxSilence)/rate*float64(time.Second)))
	default:
		if !reported {
			s.skipped++
		}
		s.gap = missing
		s.silence -= missing
		s.skippedFrames += missing
		return
	}
	s.off, s.end = 0, 0
}

// report accounts for pending damage. It returns false if reading must stop.
func (s *Stream) report() bool {
	if s.pending == nil {
		return true
	}
	err := s.pending
	s.pending = nil
	if s.strict {
		s.pendingNum = 0
		s.err = err
		return false
	}
	s.skipped += s.pendingNum
	s.pendingNum = 0
	return true
}

// room is the number of whole frames that fit in n samples.
func (s *Stream) room(n int) (int, error) {
	if s.closed {
		return 0, errClosed
	}
	if n < s.dec.channels {
		return 0, io.ErrShortBuffer
	}
	return n / s.dec.channels, nil
}

// ReadInt fills dst with whole interleaved frames of integer samples, sign
// extended from the stream's bit depth, and returns the number of frames. It
// does not allocate once warmed up.
//
// At the end it returns 0, io.EOF. An error never comes with frames; it is then
// returned by every call until SeekFrame succeeds. A dst shorter than one frame
// gives io.ErrShortBuffer and reads nothing.
func (s *Stream) ReadInt(dst []int32) (frames int, err error) {
	want, err := s.room(len(dst))
	if err != nil {
		return 0, err
	}
	ch := s.dec.channels
	for frames < want {
		src, n := s.next(want - frames)
		if n == 0 {
			break
		}
		if src == nil {
			clear(dst[frames*ch : (frames+n)*ch])
		} else {
			copy(dst[frames*ch:], src)
		}
		frames += n
	}
	if frames > 0 {
		return frames, nil
	}
	return 0, s.err
}

// Read is ReadInt with float32 samples, nominally in [-1, 1]. Samples deeper
// than 24 bits are rounded.
func (s *Stream) Read(dst []float32) (frames int, err error) {
	want, err := s.room(len(dst))
	if err != nil {
		return 0, err
	}
	ch := s.dec.channels
	for frames < want {
		src, n := s.next(want - frames)
		if n == 0 {
			break
		}
		if src == nil {
			clear(dst[frames*ch : (frames+n)*ch])
		} else {
			toFloat(dst[frames*ch:], src, s.dec.scale)
		}
		frames += n
	}
	if frames > 0 {
		return frames, nil
	}
	return 0, s.err
}

// SeekFrame makes frame the next one read, counting from 0; the samples that
// follow are exactly those a linear read gives from there. A frame at or past
// the end is not an error: the next read returns io.EOF. A negative frame is an
// error and changes nothing. A successful seek clears an earlier read error. A
// seek that fails for another reason, such as an error from the reader, leaves
// the Stream at frame, and every read returns that error until a seek succeeds.
func (s *Stream) SeekFrame(frame int64) error {
	if s.closed {
		return errClosed
	}
	if frame < 0 {
		return fmt.Errorf("oneaudio: flac: seek to negative frame %d", frame)
	}
	err := s.src.SeekTo(frame)
	s.pos, s.gap, s.off, s.end = frame, 0, 0, 0
	s.pending, s.pendingNum = nil, 0
	s.silence = s.maxSilence
	s.err = err
	return err
}

// Position is the frame the next Read or ReadInt starts at, counting from 0
// like SeekFrame. After a seek it is the frame sought, even one past the end.
// Close does not change it.
func (s *Stream) Position() int64 { return s.pos }

// Skipped reports the damage passed over: the number of places, and the frames
// of silence put in for them.
func (s *Stream) Skipped() (places int, frames int64) { return s.skipped, s.skippedFrames }

// Close ends the use of the Stream; reading and seeking then return an error
// wrapping fs.ErrClosed. It does not close the file and always returns nil.
func (s *Stream) Close() error {
	s.closed = true
	return nil
}
