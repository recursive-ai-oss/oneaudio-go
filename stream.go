package oneaudio

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"time"

	"recursiveai.org/go/oneaudio/internal/core"
)

// Stream is the decoded audio of one file. Encoder delay and padding are
// already trimmed off where the file records them: frame 0 is the first frame
// to be heard. A Stream comes from Open; its zero value is not usable.
type Stream struct {
	demux  core.Demuxer
	dec    core.Decoder
	passer core.Discarder // dec, where it is one
	format Format
	strict bool

	maxFrames  int
	maxSilence int64 // frames

	pkt      core.Packet
	buf      []float32 // one decoded packet
	off, end int       // frames of buf still to be read
	gap      int64     // frames of silence to be read before buf
	pos      int64     // the next frame Read returns
	silence  int64     // gap frames that may still be inserted
	err      error     // ends reading until the next seek
	closed   bool

	// Damage the demuxer reported, held until the next packet shows whether it
	// lies before a seek target, where it does not matter.
	pending    error
	pendingNum int

	skipped       int
	skippedFrames int64
}

// Open reads the headers of r and returns its audio as a Stream. The file type
// is recognised from its content. The input starts at r's current position and
// runs to its end; the Stream owns r's position until Close.
//
// Content that is not recognised, including containers this module does not
// read such as MP4, WebM and WAV, gives an *Error wrapping
// errors.ErrUnsupported.
func Open(r io.ReadSeeker, opts ...Option) (*Stream, error) {
	o := core.Resolve(opts)
	base, err := r.Seek(0, io.SeekCurrent)
	if err != nil {
		return nil, fmt.Errorf("oneaudio: %w", err)
	}
	if base != 0 {
		r = &offsetReader{r: r, base: base}
	}
	start, head, err := sniff(r)
	if err != nil {
		return nil, fmt.Errorf("oneaudio: %w", err)
	}
	p := core.Detect(head)
	if p == nil {
		return nil, core.Errorf(errors.ErrUnsupported, 0, start, "unrecognised content")
	}
	if _, err := r.Seek(start, io.SeekStart); err != nil {
		return nil, fmt.Errorf("oneaudio: %w", err)
	}
	demux, dec, err := p.Open(r, start, o)
	if err != nil {
		return nil, err
	}
	return newStream(demux, dec, o)
}

func newStream(demux core.Demuxer, dec core.Decoder, o core.Options) (*Stream, error) {
	f, n := dec.Format(), dec.MaxFrames()
	if f.SampleRate <= 0 || f.Channels <= 0 || f.Channels > 8 || n <= 0 {
		return nil, core.Errorf(errors.ErrUnsupported, f.Codec, -1,
			"%d channels at %d Hz", f.Channels, f.SampleRate)
	}
	s := &Stream{
		demux:     demux,
		dec:       dec,
		format:    f,
		strict:    o.Strict,
		maxFrames: n,
		buf:       make([]float32, n*f.Channels),
	}
	// Float arithmetic, so that a very long limit saturates.
	frames := o.Limits.MaxSilence.Seconds() * float64(f.SampleRate)
	s.maxSilence = int64(min(frames, 1<<62))
	s.silence = s.maxSilence
	s.passer, _ = dec.(core.Discarder)
	return s, nil
}

// Format is the format of the samples Read returns. It is final as soon as
// Open returns, also where a Decoder only learns it from the first packet, and
// does not change.
func (s *Stream) Format() Format { return s.format }

// Len is the length in frames, after trimming, or -1 if unknown. exact reports
// whether it is the file's own count; otherwise it is an estimate. A damaged or
// truncated file may end before an exact length. An estimate can change, and an
// unknown length become known, while the Stream is read or sought.
func (s *Stream) Len() (frames int64, exact bool) {
	frames, exact = s.demux.Length()
	if frames < 0 {
		return -1, false
	}
	return frames, exact
}

// Read fills dst with whole interleaved frames and returns how many it wrote.
// It does not allocate once warmed up.
//
// At the end it returns 0, io.EOF. An error never comes with frames: those
// decoded before it are returned first, and the error by the following call. It
// is then returned by every call until SeekFrame succeeds. A dst shorter than
// one frame gives io.ErrShortBuffer and reads nothing.
func (s *Stream) Read(dst []float32) (frames int, err error) {
	if s.closed {
		return 0, errClosed
	}
	ch := s.format.Channels
	want := len(dst) / ch
	if want == 0 {
		return 0, io.ErrShortBuffer
	}
	n := 0
	for n < want && s.err == nil {
		room := int64(want - n)
		if length, exact := s.demux.Length(); exact && length >= 0 {
			if s.pos >= length {
				s.err = io.EOF
				break
			}
			room = min(room, length-s.pos)
		}
		switch {
		case s.gap > 0:
			k := int(min(room, s.gap))
			clear(dst[n*ch : (n+k)*ch])
			s.gap -= int64(k)
			s.pos += int64(k)
			n += k
		case s.off < s.end:
			k := min(int(room), s.end-s.off)
			copy(dst[n*ch:], s.buf[s.off*ch:(s.off+k)*ch])
			s.off += k
			s.pos += int64(k)
			n += k
		default:
			s.fill()
		}
	}
	if n > 0 {
		return n, nil
	}
	return 0, s.err
}

// fill takes the next packet from the demuxer and decodes it, leaving what is
// to be read in gap and buf[off:end], or setting err.
func (s *Stream) fill() {
	s.off, s.end = 0, 0
	if err := s.demux.Next(&s.pkt); err != nil {
		switch {
		case err == io.EOF:
			if s.report() {
				s.err = io.EOF
			}
		case errors.Is(err, ErrFormat):
			s.damaged(err)
		default:
			s.err = err
		}
		return
	}

	skip := max(0, min(s.pkt.Skip, s.maxFrames))
	frames := max(0, min(s.pkt.Frames, s.maxFrames-skip))
	start := max(-1<<62, min(s.pkt.Pos, 1<<62))
	ch := s.format.Channels

	// Where nothing of the packet will be heard, the decoder need only do what
	// later packets depend on.
	var got int
	var err error
	if s.passer != nil && (frames == 0 || start+int64(frames) <= s.pos) {
		err = s.passer.Discard(s.pkt.Data)
	} else {
		got, err = s.dec.Decode(s.pkt.Data, s.buf)
	}
	if err != nil && !errors.Is(err, ErrFormat) {
		s.err = err
		return
	}
	if start+int64(frames) <= s.pos {
		// Pre-roll, or trimmed away: decoded only to prime the decoder. A
		// packet of no frames at the read position is neither: it leaves damage
		// pending, and a failure to decode it is damage too.
		if frames > 0 || start < s.pos {
			s.pending, s.pendingNum = nil, 0
		} else if err != nil {
			s.damaged(err)
		}
		return
	}
	reported := s.pending != nil
	if !s.report() {
		return
	}
	if err != nil {
		if s.strict {
			s.err = err
			return
		}
		s.skipped++
		s.skippedFrames += start + int64(frames) - max(start, s.pos)
		got = 0
	}
	got = max(0, min(got, skip+frames))
	clear(s.buf[got*ch : (skip+frames)*ch])
	s.off, s.end = skip, skip+frames

	if start < s.pos {
		s.off += int(s.pos - start)
		return
	}
	if missing := start - s.pos; missing > 0 {
		if s.strict {
			s.err = core.Errorf(ErrFormat, s.format.Codec, -1, "%d frames missing", missing)
		} else if missing > s.silence {
			s.err = core.Errorf(ErrLimit, s.format.Codec, -1,
				"more than %v of audio missing", time.Duration(float64(s.maxSilence)/float64(s.format.SampleRate)*float64(time.Second)))
		} else {
			if !reported {
				s.skipped++
			}
			s.gap = missing
			s.silence -= missing
			s.skippedFrames += missing
		}
		if s.err != nil {
			s.off, s.end = 0, 0
		}
	}
}

// damaged holds damage until report accounts for it.
func (s *Stream) damaged(err error) {
	if s.pending == nil {
		s.pending = err
	}
	s.pendingNum++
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

// SeekFrame makes frame the next one Read returns, counting from 0. The samples
// that follow are those a linear read gives from there: exactly for FLAC, and
// within the codec's accuracy otherwise. A frame at or past the end is not an
// error; Read then returns io.EOF. A negative frame is an error and changes
// nothing.
//
// A successful seek clears an earlier Read error. The decoding that leads up to
// the target happens in the next Read. A seek that fails for any other reason
// than a negative frame, such as an error from the reader, leaves the Stream at
// frame, and every Read returns that error until a seek succeeds.
func (s *Stream) SeekFrame(frame int64) error {
	if s.closed {
		return errClosed
	}
	if frame < 0 {
		return fmt.Errorf("oneaudio: seek to negative frame %d", frame)
	}
	pre := s.dec.Preroll()
	// No packet is longer than maxFrames, so this many frames hold at least
	// pre.Packets packets.
	back := max(int64(pre.Frames), int64(pre.Packets)*int64(s.maxFrames))
	err := s.demux.SeekTo(frame - back)
	s.dec.Reset()
	s.pos, s.gap, s.off, s.end = frame, 0, 0, 0
	s.pending, s.pendingNum = nil, 0
	s.silence = s.maxSilence
	s.err = err
	return err
}

// Position is the frame the next Read starts at, counting from 0 like
// SeekFrame. After a seek it is the frame sought, even one past the end. Close
// does not change it.
func (s *Stream) Position() int64 { return s.pos }

// Skipped reports the damage passed over: the number of places, and the frames
// of silence put in for them. Where the damage hides how much audio was lost,
// no silence can be put in. The counts run over the life of the Stream, so
// damage read again after a seek is counted again.
func (s *Stream) Skipped() (places int, frames int64) {
	return s.skipped, s.skippedFrames
}

// Close ends the use of the Stream; Read and SeekFrame then return an error
// wrapping fs.ErrClosed. It does not close the reader given to Open, and always
// returns nil.
func (s *Stream) Close() error {
	s.closed = true
	return nil
}

var errClosed = fmt.Errorf("oneaudio: stream: %w", fs.ErrClosed)
