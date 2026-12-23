package bench

import (
	"bytes"
	"io"

	"recursiveai.org/go/oneaudio"
)

type oneStream struct {
	*floats
	s *oneaudio.Stream
}

func (s *oneStream) Seek(frame int) error { return s.s.SeekFrame(int64(frame)) }

func openOurs(in *Input) (Stream, error) {
	s, err := oneaudio.Open(bytes.NewReader(in.Data))
	if err != nil {
		return nil, err
	}
	f := s.Format()
	return &oneStream{newFloats(f.SampleRate, f.Channels, s.Read), s}, nil
}

func packetsOurs(codec oneaudio.Codec, strip bool) func(*Input) (Packets, error) {
	return func(in *Input) (Packets, error) {
		var config []byte
		if codec != oneaudio.MP3 {
			config = in.Config
		}
		d, err := oneaudio.NewDecoder(codec, config)
		if err != nil {
			return nil, err
		}
		buf := make([]float32, d.MaxFrames()*max(2, d.Format().Channels, in.Channels))
		p := &packets[float32]{rate: in.Rate, ch: in.Channels, reset: func() error { d.Reset(); return nil }}
		p.decode = func(b []byte) ([]float32, error) {
			if strip {
				b = rawAAC(b)
			}
			n, err := d.Decode(b, buf)
			if err == io.ErrShortBuffer {
				n, err = d.Decode(b, buf)
			}
			f := d.Format()
			p.rate, p.ch = f.SampleRate, f.Channels
			return buf[:n*f.Channels], err
		}
		return p, nil
	}
}

func ours(codec oneaudio.Codec) Decoder {
	return Decoder{Name: Ours, Output: "float32", Open: openOurs, Seek: openOurs,
		Packets: packetsOurs(codec, codec == oneaudio.AAC)}
}
