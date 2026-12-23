package bench

import (
	"bytes"

	g2vorbis "github.com/gen2brain/vorbis"
	"github.com/jfreymuth/oggvorbis"
	"github.com/jfreymuth/vorbis"

	"recursiveai.org/go/oneaudio"
)

type seekFloats struct {
	*floats
	seek func(int64) error
}

func (s *seekFloats) Seek(frame int) error { return s.seek(int64(frame)) }

func openJfreymuth(in *Input) (Stream, error) {
	r, err := oggvorbis.NewReader(bytes.NewReader(in.Data))
	if err != nil {
		return nil, err
	}
	ch := r.Channels()
	// Read counts values, not frames.
	read := func(p []float32) (int, error) {
		n, err := r.Read(p)
		return n / ch, err
	}
	return &seekFloats{newFloats(r.SampleRate(), ch, read), r.SetPosition}, nil
}

func openG2Vorbis(in *Input) (Stream, error) {
	r, err := g2vorbis.NewReader(bytes.NewReader(in.Data))
	if err != nil {
		return nil, err
	}
	i := r.Info()
	ch := i.Channels
	// Read counts values, not frames.
	read := func(p []float32) (int, error) {
		n, err := r.Read(p)
		return n / ch, err
	}
	seek := func(frame int64) error {
		_, err := r.Seek(frame, 0)
		return err
	}
	return &seekFloats{newFloats(i.SampleRate, ch, read), seek}, nil
}

// vorbisHeaders takes the three headers out of the Xiph-laced config.
func vorbisHeaders(config []byte) [3][]byte {
	b := config[1:]
	var size [2]int
	for i := range size {
		for b[0] == 255 {
			size[i] += 255
			b = b[1:]
		}
		size[i] += int(b[0])
		b = b[1:]
	}
	return [3][]byte{b[:size[0]], b[size[0] : size[0]+size[1]], b[size[0]+size[1]:]}
}

var vorbisDecoders = []Decoder{
	ours(oneaudio.Vorbis),
	{Name: "jfreymuth/oggvorbis", Output: "float32", Open: openJfreymuth, Seek: openJfreymuth,
		Packets: func(in *Input) (Packets, error) {
			var d vorbis.Decoder
			for _, h := range vorbisHeaders(in.Config) {
				if err := d.ReadHeader(h); err != nil {
					return nil, err
				}
			}
			buf := make([]float32, d.BufferSize())
			p := &packets[float32]{rate: d.SampleRate(), ch: d.Channels(), reset: func() error { d.Clear(); return nil }}
			p.decode = func(b []byte) ([]float32, error) { return d.DecodeInto(b, buf) }
			return p, nil
		}},
	{Name: "gen2brain/vorbis", Output: "float32", Asm: asmTag, Open: openG2Vorbis, Seek: openG2Vorbis,
		Packets: func(in *Input) (Packets, error) {
			h := vorbisHeaders(in.Config)
			d, err := g2vorbis.NewDecoder(h[0], h[1], h[2])
			if err != nil {
				return nil, err
			}
			var buf []float32
			i := d.Info()
			p := &packets[float32]{rate: i.SampleRate, ch: i.Channels, reset: func() error { d.Reset(); return nil }}
			p.decode = func(b []byte) ([]float32, error) {
				var err error
				buf, err = d.Decode(buf[:0], b)
				return buf, err
			}
			return p, nil
		}},
}
