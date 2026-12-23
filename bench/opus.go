package bench

import (
	"bytes"
	"encoding/binary"

	mixopus "github.com/fzn0x/mixmusic/opus"
	pion "github.com/pion/opus"
	"github.com/pion/opus/pkg/oggreader"
	"github.com/thesyncim/gopus"
	gopusogg "github.com/thesyncim/gopus/container/ogg"
	"github.com/tphakala/go-opus/oggopus"
	tpopus "github.com/tphakala/go-opus/opus"

	"recursiveai.org/go/oneaudio"
)

// Every Opus decoder decodes at 48 kHz.
const opusRate = 48000

// maxOpus is the longest packet, 120 ms, in frames.
const maxOpus = 5760

type tphakalaOpus struct {
	*pcm
	d *oggopus.Decoder
}

func (s *tphakalaOpus) Seek(frame int) error {
	_, err := s.d.SeekToSample(int64(frame))
	return err
}

func openTphakalaOpus(in *Input) (Stream, error) {
	d, err := oggopus.NewDecoder(bytes.NewReader(in.Data))
	if err != nil {
		return nil, err
	}
	return &tphakalaOpus{newPCM(opusRate, d.Info().Channels, 2, d), d}, nil
}

// gopusStream joins gopus's Ogg reader to its decoder.
type gopusStream struct {
	r      *gopusogg.Reader
	d      *gopus.Decoder
	packet []byte
	buf    []float32
	ch, n  int
}

func (s *gopusStream) Format() (int, int) { return opusRate, s.ch }

func (s *gopusStream) Next() (int, error) {
	size, _, err := s.r.ReadPacketInto(s.packet)
	if err != nil {
		return 0, err
	}
	s.n, err = s.d.Decode(s.packet[:size], s.buf)
	return s.n, err
}

func (s *gopusStream) Append(dst []float32) []float32 {
	return append(dst, s.buf[:s.n*s.ch]...)
}

func openGopus(in *Input) (Stream, error) {
	r, err := gopusogg.NewReader(bytes.NewReader(in.Data))
	if err != nil {
		return nil, err
	}
	ch := int(r.Channels())
	d, err := gopus.NewDecoder(gopus.DefaultDecoderConfig(opusRate, ch))
	if err != nil {
		return nil, err
	}
	return &gopusStream{r: r, d: d, ch: ch, packet: make([]byte, 1<<16), buf: make([]float32, maxOpus*ch)}, nil
}

// pionStream joins pion's Ogg reader to its decoder.
type pionStream struct {
	r     *oggreader.OggReader
	d     pion.Decoder
	buf   []float32
	ch, n int
}

func (s *pionStream) Format() (int, int) { return opusRate, s.ch }

func (s *pionStream) Next() (int, error) {
	for {
		packet, _, err := s.r.ParseNextPacket()
		if err != nil {
			return 0, err
		}
		if len(packet) >= 8 && binary.LittleEndian.Uint64(packet) == binary.LittleEndian.Uint64([]byte("OpusTags")) {
			continue
		}
		s.n, err = s.d.DecodeToFloat32(packet, s.buf)
		return s.n, err
	}
}

func (s *pionStream) Append(dst []float32) []float32 { return append(dst, s.buf[:s.n*s.ch]...) }

func openPion(in *Input) (Stream, error) {
	r, h, err := oggreader.NewWith(bytes.NewReader(in.Data))
	if err != nil {
		return nil, err
	}
	ch := int(h.Channels)
	d, err := pion.NewDecoderWithOutput(opusRate, ch)
	if err != nil {
		return nil, err
	}
	return &pionStream{r: r, d: d, ch: ch, buf: make([]float32, maxOpus*ch)}, nil
}

var opusDecoders = []Decoder{
	ours(oneaudio.Opus),
	{Name: "tphakala/go-opus", Output: "int16", Asm: asmEnv, Open: openTphakalaOpus, Seek: openTphakalaOpus,
		Packets: func(in *Input) (Packets, error) {
			ch := in.Channels
			d, err := tpopus.NewDecoder(opusRate, ch)
			if err != nil {
				return nil, err
			}
			buf := make([]int16, maxOpus*ch)
			p := &packets[int16]{rate: opusRate, ch: ch, reset: reuse(d.Reset)}
			p.decode = func(b []byte) ([]int16, error) {
				n, err := d.Decode(b, buf)
				return buf[:n*ch], err
			}
			return p, nil
		}},
	{Name: "thesyncim/gopus", Output: "float32", Open: openGopus,
		Packets: func(in *Input) (Packets, error) {
			ch := in.Channels
			d, err := gopus.NewDecoder(gopus.DefaultDecoderConfig(opusRate, ch))
			if err != nil {
				return nil, err
			}
			buf := make([]float32, maxOpus*ch)
			p := &packets[float32]{rate: opusRate, ch: ch, reset: reuse(d.Reset)}
			p.decode = func(b []byte) ([]float32, error) {
				n, err := d.Decode(b, buf)
				return buf[:n*ch], err
			}
			return p, nil
		}},
	{Name: "pion/opus", Output: "float32", Asm: asmPurego, Open: openPion,
		Packets: func(in *Input) (Packets, error) {
			ch := in.Channels
			d, err := pion.NewDecoderWithOutput(opusRate, ch)
			if err != nil {
				return nil, err
			}
			buf := make([]float32, maxOpus*ch)
			p := &packets[float32]{rate: opusRate, ch: ch,
				reset: func() error { return d.Init(opusRate, ch) }}
			p.decode = func(b []byte) ([]float32, error) {
				n, err := d.DecodeToFloat32(b, buf)
				return buf[:n*ch], err
			}
			return p, nil
		}},
	{Name: "fzn0x/mixmusic", Output: "float32",
		Packets: func(in *Input) (Packets, error) {
			ch := in.Channels
			d, err := mixopus.NewDecoder(opusRate, ch)
			if err != nil {
				return nil, err
			}
			buf := make([]float32, maxOpus*ch)
			p := &packets[float32]{rate: opusRate, ch: ch, reset: reuse(d.Reset)}
			p.decode = func(b []byte) ([]float32, error) {
				n, err := d.Decode(b, buf, false)
				return buf[:n*ch], err
			}
			return p, nil
		}},
}
