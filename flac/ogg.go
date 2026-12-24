package flac

import (
	"encoding/binary"
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
	"recursiveai.org/go/oneaudio/internal/oggfile"
	"recursiveai.org/go/oneaudio/ogg"
)

// FLAC in Ogg (RFC 9639 10.1). The first packet holds a marker, the version of
// the mapping, the number of header packets that follow (0 if not known), the
// stream marker and STREAMINFO. Each further header packet is one metadata
// block, and each audio packet one frame.
const (
	oggMagic = "\x7fFLAC"
	// The first packet: 13 bytes and the STREAMINFO block with its header.
	oggFirstSize = 13 + 4 + streamInfoSize
)

// isOgg reports whether an Ogg page starts at off, leaving r there.
func isOgg(r io.ReadSeeker, off int64) (bool, error) {
	if _, err := r.Seek(off, io.SeekStart); err != nil {
		return false, err
	}
	var b [4]byte
	if _, err := io.ReadFull(r, b[:]); err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
		return false, err
	}
	_, err := r.Seek(off, io.SeekStart)
	return string(b[:]) == "OggS", err
}

// sniffOgg looks for the mapping's marker among the first pages of an Ogg
// stream.
func sniffOgg(head []byte) bool {
	for {
		p, n, err := ogg.ParsePage(head)
		if err != nil || !p.BOS {
			return false
		}
		if len(p.Body) >= len(oggMagic) && string(p.Body[:len(oggMagic)]) == oggMagic {
			return true
		}
		head = head[n:]
	}
}

func openOgg(r io.ReadSeeker, start int64, o core.Options) (*oggfile.Demuxer, *Decoder, error) {
	m := &oggMapping{opts: o, dec: &Decoder{}}
	demux, err := oggfile.Open(r, start, o, core.FLAC, m)
	if err != nil {
		return nil, nil, err
	}
	return demux, m.dec, nil
}

// oggDecoder is the decoder of an Ogg FLAC file. A later link of a chain may
// have longer blocks, and MaxFrames must not change.
type oggDecoder struct{ *Decoder }

func (oggDecoder) MaxFrames() int { return maxBlockSize }

func (d oggDecoder) Discard(packet []byte) error { return d.discard(packet) }

type oggMapping struct {
	opts core.Options
	dec  *Decoder
}

type oggLink struct {
	info   StreamInfo
	layout core.ChannelLayout
}

func (m *oggMapping) Headers(first []byte) int {
	if len(first) != oggFirstSize || string(first[:5]) != oggMagic || first[5] != 1 ||
		string(first[9:13]) != "fLaC" || first[13]&0x7f != blockStreamInfo ||
		blockLength(first[13:]) != streamInfoSize {
		return 0
	}
	switch n := int(binary.BigEndian.Uint16(first[7:])); {
	case n > 0:
		return 1 + n
	case first[13]&0x80 != 0: // the last metadata block
		return 1
	}
	return -1
}

func (m *oggMapping) LastHeader(packet []byte) bool { return len(packet) > 0 && packet[0]&0x80 != 0 }

func (m *oggMapping) Link(headers [][]byte) (oggfile.Link, error) {
	info, err := parseStreamInfo(headers[0][17:], m.opts.Strict, -1)
	if err != nil {
		return oggfile.Link{}, err
	}
	var mask uint32
	var found bool
	for _, b := range headers[1:] {
		if len(b) >= 4 && b[0]&0x7f == blockVorbisComment && blockLength(b) <= len(b)-4 {
			mask, found, _ = channelMask(b[4 : 4+blockLength(b)])
			break
		}
	}
	return oggfile.Link{Channels: info.Channels, Rate: info.SampleRate, Bits: info.BitsPerSample,
		Setup: oggLink{info, layout(info.Channels, mask, found)}}, nil
}

func (m *oggMapping) Activate(l oggfile.Link) error {
	k := l.Setup.(oggLink)
	if m.dec.info == k.info {
		return nil
	}
	first, format := m.dec.info.Channels == 0, m.dec.format
	if err := m.dec.configure(k.info, k.layout, m.opts.Limits); err != nil {
		return err
	}
	// The layout is the first link's: the format of a file does not change.
	if !first {
		m.dec.format = format
	}
	return nil
}

func (m *oggMapping) Duration(packet []byte) int {
	var h header
	if len(packet) > m.opts.Limits.MaxPacketBytes || parseHeader(packet, &h) != ok {
		return -1
	}
	return h.blockSize
}

// nativeDecoder is the decoder of a file of frames, which the demuxer has
// already checked.
type nativeDecoder struct{ *Decoder }

func (d nativeDecoder) Discard([]byte) error {
	d.ready = nil
	return nil
}

// offsetReader makes offset 0 of r the byte at base.
type offsetReader struct {
	r    io.ReadSeeker
	base int64
}

func (o *offsetReader) Read(p []byte) (int, error) { return o.r.Read(p) }

func (o *offsetReader) Seek(off int64, whence int) (int64, error) {
	if whence == io.SeekStart {
		off += o.base
	}
	n, err := o.r.Seek(off, whence)
	return n - o.base, err
}
