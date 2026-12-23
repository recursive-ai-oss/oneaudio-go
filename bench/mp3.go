package bench

import (
	"bytes"
	"io"

	hajime "github.com/hajimehoshi/go-mp3"
	llehouerou "github.com/llehouerou/go-mp3"
	tpmp3 "github.com/tphakala/go-mp3"

	"recursiveai.org/go/oneaudio"
)

// byteMP3 is what the two readers of 16-bit stereo share.
type byteMP3 interface {
	io.ReadSeeker
	SampleRate() int
}

type mp3Stream struct {
	*pcm
	d byteMP3
}

func (s *mp3Stream) Seek(frame int) error {
	_, err := s.d.Seek(int64(frame)*4, io.SeekStart)
	return err
}

func byteStream[D byteMP3](open func(io.Reader) (D, error)) func(*Input) (Stream, error) {
	return func(in *Input) (Stream, error) {
		d, err := open(bytes.NewReader(in.Data))
		if err != nil {
			return nil, err
		}
		return &mp3Stream{newPCM(d.SampleRate(), 2, 2, d), d}, nil
	}
}

// tphakalaStream walks the file with DecodeFrame, as its documentation says to.
type tphakalaStream struct {
	d        *tpmp3.Decoder
	rest     []byte
	buf      []float32
	n        int
	rate, ch int
}

func (s *tphakalaStream) Format() (int, int) { return s.rate, s.ch }

func (s *tphakalaStream) Next() (int, error) {
	for len(s.rest) > 0 {
		n, info, err := s.d.DecodeFrame(s.rest, s.buf)
		if err != nil {
			return 0, err
		}
		if info.FrameBytes == 0 {
			break
		}
		s.rest = s.rest[info.FrameBytes:]
		if n > 0 {
			s.n, s.rate, s.ch = n, info.SampleRate, info.Channels
			return n, nil
		}
	}
	return 0, io.EOF
}

func (s *tphakalaStream) Append(dst []float32) []float32 { return append(dst, s.buf[:s.n*s.ch]...) }

var mp3Decoders = []Decoder{
	ours(oneaudio.MP3),
	{Name: "hajimehoshi/go-mp3", Output: "int16",
		Open: byteStream(hajime.NewDecoder), Seek: byteStream(hajime.NewDecoder)},
	{Name: "llehouerou/go-mp3", Output: "int16",
		Open: byteStream(llehouerou.NewDecoder), Seek: byteStream(llehouerou.NewDecoder)},
	{Name: "tphakala/go-mp3", Output: "float32", Asm: asmTag,
		Open: func(in *Input) (Stream, error) {
			s := &tphakalaStream{d: tpmp3.NewDecoder(), rest: in.Data, buf: make([]float32, 1152*2)}
			// The format is known from the first frame on.
			s.rate, s.ch = in.Rate, in.Channels
			return s, nil
		},
		Packets: func(in *Input) (Packets, error) {
			d := tpmp3.NewDecoder()
			buf := make([]float32, 1152*2)
			p := &packets[float32]{rate: in.Rate, ch: in.Channels, reset: func() error { d.Reset(); return nil }}
			p.decode = func(b []byte) ([]float32, error) {
				n, info, err := d.DecodeFrame(b, buf)
				if n > 0 {
					p.rate, p.ch = info.SampleRate, info.Channels
				}
				return buf[:n*p.ch], err
			}
			return p, nil
		}},
}
