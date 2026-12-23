package bench

import (
	"bytes"
	"io"

	mixaac "github.com/fzn0x/mixmusic/aac"
	g2aac "github.com/gen2brain/aac"
	llaac "github.com/llehouerou/go-aac"
	skaac "github.com/skrashevich/go-aac/pkg/decoder"
	tpaac "github.com/tphakala/go-aac/pcm"

	"recursiveai.org/go/oneaudio"
)

// rawAAC drops an ADTS header (ISO/IEC 14496-3 1.A.2.2): 7 bytes, or 9 with a CRC.
func rawAAC(b []byte) []byte {
	if b[1]&1 == 0 {
		return b[9:]
	}
	return b[7:]
}

// adtsFrames walks a file for the libraries that only decode frames.
type adtsFrames struct {
	rest []byte
}

func (a *adtsFrames) next() ([]byte, error) {
	b := a.rest
	if len(b) < 7 {
		return nil, io.EOF
	}
	n := int(b[3]&3)<<11 | int(b[4])<<3 | int(b[5]>>5)
	if n < 9 || n > len(b) {
		return nil, io.ErrUnexpectedEOF
	}
	a.rest = b[n:]
	return b[:n], nil
}

// framed is a file stream made of a packet decoder and adtsFrames.
type framed struct {
	Packets
	frames adtsFrames
}

func (s *framed) Next() (int, error) {
	for {
		b, err := s.frames.next()
		if err != nil {
			return 0, err
		}
		n, err := s.Decode(b)
		if err != nil || n > 0 {
			return n, err
		}
	}
}

func framedOpen(open func(*Input) (Packets, error)) func(*Input) (Stream, error) {
	return func(in *Input) (Stream, error) {
		p, err := open(in)
		if err != nil {
			return nil, err
		}
		return &framed{p, adtsFrames{in.Data}}, nil
	}
}

func packetDecoder(name, output string, open func(*Input) (Packets, error)) Decoder {
	return Decoder{Name: name, Output: output, Open: framedOpen(open), Packets: open}
}

type tphakalaAAC struct {
	*pcm
}

func openTphakalaAAC(in *Input) (Stream, error) {
	d, err := tpaac.NewDecoder(bytes.NewReader(in.Data))
	if err != nil {
		return nil, err
	}
	i := d.Info()
	return &tphakalaAAC{newPCM(i.SampleRate, i.Channels, 2, d)}, nil
}

func packetsTphakalaAAC(in *Input) (Packets, error) {
	d := tpaac.NewADTSDecoder()
	var buf []byte
	p := &packets[byte]{rate: in.Rate, ch: in.Channels, reset: d.Reset}
	p.decode = func(b []byte) ([]byte, error) {
		var n int
		var err error
		buf, n, err = d.DecodeFrame(buf[:0], b)
		if n > 0 {
			p.rate, p.ch = d.SampleRate(), d.Channels()
		}
		return buf, err
	}
	return p, nil
}

func openG2AAC(in *Input) (Stream, error) {
	r, err := g2aac.NewReader(bytes.NewReader(in.Data))
	if err != nil {
		return nil, err
	}
	c := r.Config()
	rate := c.SampleRate
	if c.SBR {
		rate = c.ExtSampleRate
	}
	ch := c.Channels
	// Read counts values, not frames.
	read := func(p []float32) (int, error) {
		n, err := r.Read(p)
		return n / ch, err
	}
	seek := func(frame int64) error {
		_, err := r.Seek(frame, io.SeekStart)
		return err
	}
	return &seekFloats{newFloats(rate, ch, read), seek}, nil
}

func packetsG2AAC(in *Input) (Packets, error) {
	c, err := g2aac.ParseConfig(in.Config)
	if err != nil {
		return nil, err
	}
	d, err := g2aac.NewDecoder(c)
	if err != nil {
		return nil, err
	}
	var buf []float32
	p := &packets[float32]{rate: in.Rate, ch: in.Channels, reset: reuse(d.Reset)}
	p.decode = func(b []byte) ([]float32, error) {
		var err error
		buf, err = d.Decode(buf[:0], rawAAC(b))
		c := d.Config()
		p.rate, p.ch = c.SampleRate, c.Channels
		if c.SBR {
			p.rate = c.ExtSampleRate
		}
		return buf, err
	}
	return p, nil
}

func packetsMix(in *Input) (Packets, error) {
	c, err := mixaac.ParseConfig(in.Config)
	if err != nil {
		return nil, err
	}
	// ADTS tells of SBR only in the frames.
	c = mixaac.ProbeConfig(c, rawAAC(in.Packets[0]))
	d, err := mixaac.NewDecoder(c)
	if err != nil {
		return nil, err
	}
	// Its output is always two channels, at the rate it reports.
	buf := make([]float32, 2*mixaac.MaxFrameLength)
	p := &packets[float32]{rate: d.SampleRate(), ch: 2, reset: reuse(d.Reset)}
	p.decode = func(b []byte) ([]float32, error) {
		n, err := d.Decode(rawAAC(b), buf)
		return buf[:2*n], err
	}
	return p, nil
}

func packetsSkrashevich(in *Input) (Packets, error) {
	p := &packets[float32]{rate: in.Rate, ch: in.Channels}
	var d *skaac.Decoder
	p.reset = func() error {
		d = skaac.New()
		return d.SetASC(in.Config)
	}
	p.decode = func(b []byte) ([]float32, error) { return d.DecodeFrame(rawAAC(b)) }
	return p, p.reset()
}

func packetsLlehouerou(in *Input) (Packets, error) {
	p := &packets[float32]{}
	var d *llaac.Decoder
	p.reset = func() error {
		d = llaac.NewDecoder()
		rate, ch, err := d.SimpleInit2(in.Config)
		p.rate, p.ch = int(rate), int(ch)
		return err
	}
	p.decode = func(b []byte) ([]float32, error) { return d.DecodeFloat32(rawAAC(b)) }
	return p, p.reset()
}

var aacDecoders = []Decoder{
	ours(oneaudio.AAC),
	{Name: "tphakala/go-aac", Output: "int16", Asm: asmBoth, Open: openTphakalaAAC, Packets: packetsTphakalaAAC},
	{Name: "gen2brain/aac", Output: "float32", Asm: asmTag, Open: openG2AAC, Seek: openG2AAC, Packets: packetsG2AAC},
	packetDecoder("fzn0x/mixmusic", "float32", packetsMix),
	packetDecoder("skrashevich/go-aac", "float32", packetsSkrashevich),
	packetDecoder("llehouerou/go-aac", "float32", packetsLlehouerou),
}

// The same decoders, asked for SBR and parametric stereo.
var heaacDecoders = aacDecoders
