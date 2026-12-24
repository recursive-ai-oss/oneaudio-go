package flac

import (
	"errors"
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
)

// Decoder decodes single FLAC frames. It satisfies oneaudio.Decoder, and gives
// integer samples with DecodeInt. It is for one goroutine at a time.
//
// A Decoder comes from NewDecoder; its zero value is not usable.
type Decoder struct {
	frameDecoder
	info   StreamInfo
	format core.Format
	scale  float32
	limits core.Limits

	// The frame a Stream has already decoded into out while
	// measuring it, so that it is not decoded twice.
	ready      []byte
	readyCount int

	badHeader, badFrame error // see damaged
}

// NewDecoder returns a decoder for the frames of the stream that config
// describes: "fLaC" followed by the metadata blocks, STREAMINFO first. Only
// STREAMINFO and a channel mask tag are used.
func NewDecoder(config []byte, opts ...Option) (*Decoder, error) {
	return newDecoder(config, core.Resolve(opts))
}

func newDecoder(config []byte, o core.Options) (*Decoder, error) {
	if len(config) > o.Limits.MaxHeaderBytes {
		return nil, core.Errorf(core.ErrLimit, core.FLAC, -1, "configuration of %d bytes", len(config))
	}
	if len(config) < 8+streamInfoSize || string(config[:4]) != "fLaC" ||
		config[4]&0x7f != blockStreamInfo || blockLength(config[4:]) != streamInfoSize {
		return nil, core.Errorf(core.ErrFormat, core.FLAC, -1, "configuration does not start with STREAMINFO")
	}
	info, err := parseStreamInfo(config[8:], o.Strict, -1)
	if err != nil {
		return nil, err
	}
	var mask uint32
	var found bool
	for b := config[8+streamInfoSize:]; len(b) >= 4 && !found; {
		n := blockLength(b)
		if n > len(b)-4 {
			return nil, core.Errorf(core.ErrFormat, core.FLAC, -1, "metadata block is cut short")
		}
		if b[0]&0x7f == blockVorbisComment {
			mask, found, _ = channelMask(b[4 : 4+n])
		}
		b = b[4+n:]
	}
	return makeDecoder(info, layout(info.Channels, mask, found), o.Limits)
}

func blockLength(b []byte) int { return int(b[1])<<16 | int(b[2])<<8 | int(b[3]) }

func makeDecoder(info StreamInfo, l core.ChannelLayout, limits core.Limits) (*Decoder, error) {
	d := &Decoder{}
	if err := d.configure(info, l, limits); err != nil {
		return nil, err
	}
	return d, nil
}

// configure sets d up for the stream that info describes, keeping the buffers
// that are large enough: a chained file has as many streams as it has links.
func (d *Decoder) configure(info StreamInfo, l core.ChannelLayout, limits core.Limits) error {
	if n := bufferBytes(info.Channels, info.MaxBlockSize); n > limits.MaxDecoderBytes {
		return core.Errorf(core.ErrLimit, core.FLAC, -1, "decoder needs %d bytes", n)
	}
	d.info, d.format, d.limits, d.ready = info, info.format(l), limits, nil
	d.scale = 1 / float32(uint64(1)<<(info.BitsPerSample-1))
	d.init(info.Channels, info.BitsPerSample, info.MaxBlockSize)
	return nil
}

// StreamInfo returns the stream's STREAMINFO block.
func (d *Decoder) StreamInfo() StreamInfo { return d.info }

// Format is the output format. It is final from the start.
func (d *Decoder) Format() Format { return d.format }

// MaxFrames is the stream's largest block size, the most frames one packet can
// give.
func (d *Decoder) MaxFrames() int { return d.maxBlock }

// Preroll is zero: every FLAC frame decodes on its own.
func (d *Decoder) Preroll() Preroll { return core.Preroll{} }

// Reset is called after a seek. A Decoder keeps nothing between packets.
func (d *Decoder) Reset() {}

// Decode decodes one FLAC frame into dst as interleaved float32 and returns the
// number of frames (samples per channel). Samples deeper than 24 bits are
// rounded; DecodeInt keeps them exact. It does not allocate on success.
//
// A dst too small for the frame gives io.ErrShortBuffer. A damaged frame, or
// bytes after the frame, give an error wrapping ErrFormat, a packet over
// Limits.MaxPacketBytes one wrapping ErrLimit, and a frame whose
// sample rate, channel count or bit depth differ from the stream's one wrapping
// errors.ErrUnsupported. The contents of dst are then unspecified.
func (d *Decoder) Decode(packet []byte, dst []float32) (int, error) {
	n, err := d.packet(packet, len(dst))
	if err != nil {
		return 0, err
	}
	toFloat(dst, d.out[:n*d.channels], d.scale)
	return n, nil
}

// DecodeInt is Decode with integer samples, sign extended from the stream's bit
// depth.
func (d *Decoder) DecodeInt(packet []byte, dst []int32) (int, error) {
	n, err := d.packet(packet, len(dst))
	if err != nil {
		return 0, err
	}
	copy(dst, d.out[:n*d.channels])
	return n, nil
}

// discard is what Decode does with a frame whose samples are not wanted: it
// reads the frame to its checksum without writing them. A frame of a few bytes
// may stand for 65535 samples of eight channels, and a file may hold any number
// that are never heard.
func (d *Decoder) discard(b []byte) error {
	h, err := d.header(b)
	if err != nil {
		return err
	}
	d.skimming = true
	n, st := d.walk(b, &h)
	d.skimming = false
	if st != ok || n != len(b) {
		return d.damaged(&d.badFrame, "damaged frame")
	}
	return nil
}

// header checks that b starts a frame of the stream.
func (d *Decoder) header(b []byte) (h header, err error) {
	if len(b) > d.limits.MaxPacketBytes {
		return h, core.Errorf(core.ErrLimit, core.FLAC, -1, "packet of %d bytes", len(b))
	}
	if parseHeader(b, &h) != ok {
		return h, d.damaged(&d.badHeader, "bad frame header")
	}
	if !d.matches(&h) {
		return h, core.Errorf(errors.ErrUnsupported, core.FLAC, -1, "the format changes inside the stream")
	}
	if h.blockSize > d.maxBlock {
		return h, core.Errorf(core.ErrFormat, core.FLAC, -1,
			"block of %d samples, more than the stream's %d", h.blockSize, d.maxBlock)
	}
	return h, nil
}

func toFloat(dst []float32, src []int32, scale float32) {
	dst = dst[:len(src)]
	for i, v := range src {
		dst[i] = float32(v) * scale
	}
}

// packet leaves the samples of the frame b in out, if room holds them.
func (d *Decoder) packet(b []byte, room int) (int, error) {
	if len(b) > 0 && len(b) == len(d.ready) && &b[0] == &d.ready[0] {
		if room < d.readyCount*d.channels {
			return 0, io.ErrShortBuffer
		}
		d.ready = nil
		return d.readyCount, nil
	}
	h, err := d.header(b)
	if err != nil {
		return 0, err
	}
	if room < h.blockSize*d.channels {
		return 0, io.ErrShortBuffer
	}
	d.ready = nil
	if n, st := d.decode(b, &h); st != ok || n != len(b) {
		return 0, d.damaged(&d.badFrame, "damaged frame")
	}
	return h.blockSize, nil
}

// damaged returns the error for a damaged packet, made once: a stream may hold
// one in every byte, and each must not cost an allocation.
func (d *Decoder) damaged(err *error, reason string) error {
	if *err == nil {
		*err = core.Errorf(core.ErrFormat, core.FLAC, -1, "%s", reason)
	}
	return *err
}

// matches reports whether a frame has the stream's format.
func (d *Decoder) matches(h *header) bool {
	return h.channels == d.channels &&
		(h.bps == 0 || h.bps == d.bps) &&
		(h.sampleRate == 0 || h.sampleRate == d.info.SampleRate)
}
