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

// Reader reads the audio of a FLAC or Ogg FLAC file, as float32 or as integers. It is for
// one goroutine at a time.
type Reader struct {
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
// which any ID3v2 tags are skipped, and runs to its end; the Reader owns r's
// position until Close.
//
// Ogg FLAC (RFC 9639 10.1) is read too. Its chained links play one after
// another while they have the channel count, sample rate and bit depth of the
// first; at one that differs reading ends with an error wrapping
// errors.ErrUnsupported.
//
// A stream without the "fLaC" marker and metadata is read from its first whole
// frame, taking the format from it; its length is then unknown.
func Open(r io.ReadSeeker, opts ...Option) (*Reader, error) {
	o := core.Resolve(opts)
	base, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, fmt.Errorf("oneaudio: flac: %w", err)
	}
	start, err := skipID3(r, base)
	if err != nil {
		return nil, fmt.Errorf("oneaudio: flac: %w", err)
	}
	rd := &Reader{strict: o.Strict}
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
func (rd *Reader) open(r io.ReadSeeker, base, start int64, o core.Options) error {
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
func (r *Reader) StreamInfo() StreamInfo { return r.info }

// Format is the format of the samples.
func (r *Reader) Format() core.Format { return r.dec.format }

// Len is the length in frames, or -1 if unknown. exact reports that it is the
// file's own count. A damaged or truncated file may end before it, and should a
// file turn out to hold more, the length becomes unknown.
func (r *Reader) Len() (frames int64, exact bool) { return r.src.Length() }

// next returns up to want frames: their samples, or nil for silence. It returns
// 0 frames once r.err is set.
func (r *Reader) next(want int) ([]int32, int) {
	ch := r.dec.channels
	for r.err == nil {
		room := int64(want)
		if length, exact := r.src.Length(); exact {
			if r.pos >= length {
				r.err = io.EOF
				break
			}
			room = min(room, length-r.pos)
		}
		switch {
		case r.gap > 0:
			k := int(min(room, r.gap))
			r.gap -= int64(k)
			r.pos += int64(k)
			return nil, k
		case r.off < r.end:
			k := min(int(room), r.end-r.off)
			src := r.dec.out[r.off*ch : (r.off+k)*ch]
			r.off += k
			r.pos += int64(k)
			return src, k
		}
		r.fill()
	}
	return nil, 0
}

// fill takes the next frame, leaving what is to be read in gap and off:end, or
// setting err.
func (r *Reader) fill() {
	r.off, r.end = 0, 0
	if err := r.src.Next(&r.pkt); err != nil {
		switch {
		case err == io.EOF:
			if r.report() {
				r.err = io.EOF
			}
		case errors.Is(err, core.ErrFormat):
			if r.pending == nil {
				r.pending = err
			}
			r.pendingNum++
		default:
			r.err = err
		}
		return
	}
	start, skip, frames := r.pkt.Pos, r.pkt.Skip, r.pkt.Frames
	if start+int64(frames) <= r.pos {
		// Before a seek target, where damage does not matter either.
		r.pending, r.pendingNum = nil, 0
		return
	}
	// The demuxer of a FLAC file has decoded the frame already; the packets
	// of an Ogg file are decoded here.
	n, err := r.dec.packet(r.pkt.Data, math.MaxInt)
	if err != nil {
		if errors.Is(err, core.ErrFormat) {
			// The next frame's position shows how much is missing.
			if r.pending == nil {
				r.pending = err
			}
			r.pendingNum++
		} else {
			r.err = err
		}
		return
	}
	frames = max(0, min(frames, n-skip))
	reported := r.pending != nil
	if !r.report() {
		return
	}
	if start < r.pos {
		r.off, r.end = skip+int(r.pos-start), skip+frames
		return
	}
	r.off, r.end = skip, skip+frames
	missing := start - r.pos
	switch {
	case missing == 0:
		return
	case r.strict:
		r.err = core.Errorf(core.ErrFormat, core.FLAC, -1, "%d frames missing", missing)
	case missing > r.silence:
		rate := float64(r.dec.info.SampleRate)
		r.err = core.Errorf(core.ErrLimit, core.FLAC, -1,
			"more than %v of audio missing", time.Duration(float64(r.maxSilence)/rate*float64(time.Second)))
	default:
		if !reported {
			r.skipped++
		}
		r.gap = missing
		r.silence -= missing
		r.skippedFrames += missing
		return
	}
	r.off, r.end = 0, 0
}

// report accounts for pending damage. It returns false if reading must stop.
func (r *Reader) report() bool {
	if r.pending == nil {
		return true
	}
	err := r.pending
	r.pending = nil
	if r.strict {
		r.pendingNum = 0
		r.err = err
		return false
	}
	r.skipped += r.pendingNum
	r.pendingNum = 0
	return true
}

// room is the number of whole frames that fit in n samples.
func (r *Reader) room(n int) (int, error) {
	if r.closed {
		return 0, errClosed
	}
	if n < r.dec.channels {
		return 0, io.ErrShortBuffer
	}
	return n / r.dec.channels, nil
}

// ReadInt fills dst with whole interleaved frames of integer samples, sign
// extended from the stream's bit depth, and returns the number of frames. It
// does not allocate once warmed up.
//
// At the end it returns 0, io.EOF. An error never comes with frames; it is then
// returned by every call until SeekFrame succeeds. A dst shorter than one frame
// gives io.ErrShortBuffer and reads nothing.
func (r *Reader) ReadInt(dst []int32) (frames int, err error) {
	want, err := r.room(len(dst))
	if err != nil {
		return 0, err
	}
	ch := r.dec.channels
	for frames < want {
		src, n := r.next(want - frames)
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
	return 0, r.err
}

// Read is ReadInt with float32 samples, nominally in [-1, 1]. Samples deeper
// than 24 bits are rounded.
func (r *Reader) Read(dst []float32) (frames int, err error) {
	want, err := r.room(len(dst))
	if err != nil {
		return 0, err
	}
	ch := r.dec.channels
	for frames < want {
		src, n := r.next(want - frames)
		if n == 0 {
			break
		}
		if src == nil {
			clear(dst[frames*ch : (frames+n)*ch])
		} else {
			toFloat(dst[frames*ch:], src, r.dec.scale)
		}
		frames += n
	}
	if frames > 0 {
		return frames, nil
	}
	return 0, r.err
}

// SeekFrame makes frame the next one read, counting from 0; the samples that
// follow are exactly those a linear read gives from there. A frame at or past
// the end is not an error: the next read returns io.EOF. A negative frame is an
// error and changes nothing. A successful seek clears an earlier read error.
func (r *Reader) SeekFrame(frame int64) error {
	if r.closed {
		return errClosed
	}
	if frame < 0 {
		return fmt.Errorf("oneaudio: flac: seek to negative frame %d", frame)
	}
	err := r.src.SeekTo(frame)
	r.pos, r.gap, r.off, r.end = frame, 0, 0, 0
	r.pending, r.pendingNum = nil, 0
	r.silence = r.maxSilence
	r.err = err
	return err
}

// Skipped reports the damage passed over: the number of places, and the frames
// of silence put in for them.
func (r *Reader) Skipped() (places int, frames int64) { return r.skipped, r.skippedFrames }

// Close ends the use of the Reader; reading and seeking then return an error
// wrapping fs.ErrClosed. It does not close the file and always returns nil.
func (r *Reader) Close() error {
	r.closed = true
	return nil
}
