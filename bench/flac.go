package bench

import (
	"bytes"
	"io"

	mewkiz "github.com/mewkiz/flac"
	"github.com/mewkiz/flac/frame"
	tpflac "github.com/tphakala/go-flac/pcm"

	"recursiveai.org/go/oneaudio/flac"
)

// ints is a stream of integer samples at the source's depth.
type ints struct {
	rate, ch, bits, n int
	buf               []int32
}

func (s *ints) Format() (int, int) { return s.rate, s.ch }

func (s *ints) Append(dst []float32) []float32 {
	scale := 1 / float32(int64(1)<<(s.bits-1))
	for _, v := range s.buf[:s.n*s.ch] {
		dst = append(dst, float32(v)*scale)
	}
	return dst
}

type oneFLAC struct {
	ints
	read func([]int32) (int, error)
	seek func(int64) error
}

func (s *oneFLAC) Next() (int, error) {
	n, err := s.read(s.buf)
	s.n = n
	return n, err
}

func (s *oneFLAC) Seek(frame int) error { return s.seek(int64(frame)) }

func openFLAC(in *Input) (Stream, error) {
	r, err := flac.Open(bytes.NewReader(in.Data))
	if err != nil {
		return nil, err
	}
	i := r.StreamInfo()
	return &oneFLAC{ints{rate: i.SampleRate, ch: i.Channels, bits: i.BitsPerSample,
		buf: make([]int32, chunk*i.Channels)}, r.ReadInt, r.SeekFrame}, nil
}

// mewkizFLAC gives a FLAC frame at a time, interleaved by the adapter, which
// is what a player has to do with it.
type mewkizFLAC struct {
	ints
	s *mewkiz.Stream
	// skip is what a seek leaves to drop: Seek lands on a frame's start.
	skip int
}

func (s *ints) interleave(f *frame.Frame, from int) int {
	n := int(f.BlockSize) - from
	if cap(s.buf) < n*s.ch {
		s.buf = make([]int32, n*s.ch)
	}
	s.buf = s.buf[:n*s.ch]
	for c, sub := range f.Subframes {
		for i, v := range sub.Samples[from:f.BlockSize] {
			s.buf[i*s.ch+c] = v
		}
	}
	s.n = n
	return n
}

func (s *mewkizFLAC) Next() (int, error) {
	for {
		f, err := s.s.ParseNext()
		if err != nil {
			return 0, err
		}
		if s.skip >= int(f.BlockSize) {
			s.skip -= int(f.BlockSize)
			continue
		}
		n := s.interleave(f, s.skip)
		s.skip = 0
		return n, nil
	}
}

func (s *mewkizFLAC) Seek(frame int) error {
	first, err := s.s.Seek(uint64(frame))
	s.skip = frame - int(first)
	return err
}

func mewkizOpen(open func(*bytes.Reader) (*mewkiz.Stream, error)) func(*Input) (Stream, error) {
	return func(in *Input) (Stream, error) {
		s, err := open(bytes.NewReader(in.Data))
		if err != nil {
			return nil, err
		}
		return &mewkizFLAC{ints: ints{rate: int(s.Info.SampleRate), ch: int(s.Info.NChannels),
			bits: int(s.Info.BitsPerSample)}, s: s}, nil
	}
}

type tphakalaFLAC struct {
	*pcm
	d *tpflac.Decoder
}

func (s *tphakalaFLAC) Seek(frame int) error {
	_, err := s.d.SeekToSample(int64(frame))
	return err
}

func openTphakalaFLAC(in *Input) (Stream, error) {
	// Like oneaudio, without verifying the MD5 of the audio.
	d, err := tpflac.NewDecoder(bytes.NewReader(in.Data), tpflac.SkipMD5Verification())
	if err != nil {
		return nil, err
	}
	i := d.Info()
	return &tphakalaFLAC{newPCM(i.SampleRate, i.Channels, (d.OutputBitDepth()+7)/8, d), d}, nil
}

// intPackets is a FLAC packet decoder.
type intPackets struct {
	ints
	decode func([]byte) (int, error)
}

func (p *intPackets) Decode(b []byte) (int, error) { return p.decode(b) }
func (p *intPackets) Reset() error                 { return nil }

func packetsFLAC(in *Input) (Packets, error) {
	d, err := flac.NewDecoder(in.Config)
	if err != nil {
		return nil, err
	}
	i := d.StreamInfo()
	p := &intPackets{ints: ints{rate: i.SampleRate, ch: i.Channels, bits: i.BitsPerSample,
		buf: make([]int32, d.MaxFrames()*i.Channels)}}
	p.decode = func(b []byte) (int, error) {
		n, err := d.DecodeInt(b, p.buf)
		p.n = n
		return n, err
	}
	return p, nil
}

func packetsMewkiz(in *Input) (Packets, error) {
	s, err := mewkiz.New(bytes.NewReader(in.Data))
	if err != nil {
		return nil, err
	}
	var r bytes.Reader
	p := &intPackets{ints: ints{rate: int(s.Info.SampleRate), ch: int(s.Info.NChannels),
		bits: int(s.Info.BitsPerSample)}}
	p.decode = func(b []byte) (int, error) {
		r.Reset(b)
		f, err := frame.Parse(io.Reader(&r))
		if err != nil {
			return 0, err
		}
		return p.interleave(f, 0), nil
	}
	return p, nil
}

var flacDecoders = []Decoder{
	{Name: Ours, Output: "int32", Open: openFLAC, Seek: openFLAC, Packets: packetsFLAC},
	{Name: "mewkiz/flac", Output: "int32",
		Open:    mewkizOpen(func(r *bytes.Reader) (*mewkiz.Stream, error) { return mewkiz.New(r) }),
		Seek:    mewkizOpen(func(r *bytes.Reader) (*mewkiz.Stream, error) { return mewkiz.NewSeek(r) }),
		Packets: packetsMewkiz},
	{Name: "tphakala/go-flac", Output: "int16/int24", Asm: asmEnv, Open: openTphakalaFLAC, Seek: openTphakalaFLAC},
}
