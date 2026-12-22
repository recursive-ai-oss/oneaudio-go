package oneaudio

import (
	"bytes"
	"encoding/binary"
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
)

// A made-up codec that drives the common code. A file is a header and then
// 8-byte packets of fakeFrames frames each. The sample at untrimmed frame i of
// channel c is i + c/4, so any misplaced frame shows. Like a lapped codec with a
// bit reservoir, the decoder gives -1 until it has decoded fakePreroll packets
// in a row, unless it started at the first packet.
const (
	fakeCodec  Codec = 200
	fakeFrames       = 100
	headerLen        = 14
	packetLen        = 8
)

var fakePreroll = Preroll{Packets: 2, Frames: 150}

// Packet kinds.
const (
	good = iota
	bad  // the decoder rejects it
	lost // the demuxer reports it as damage and passes over it
)

type fakeFile struct {
	channels int
	delay    int
	length   int64 // -1 unknown
	exact    bool
	sbr      bool // mono header, but the packets are stereo at twice the rate
	kinds    []byte
}

func (f fakeFile) bytes() []byte {
	b := []byte("FAKE")
	var flags byte
	if f.exact {
		flags |= 1
	}
	if f.sbr {
		flags |= 2
	}
	b = append(b, byte(f.channels), flags)
	b = binary.BigEndian.AppendUint32(b, uint32(f.delay))
	b = binary.BigEndian.AppendUint32(b, uint32(f.length))
	for i, k := range f.kinds {
		var p [packetLen]byte
		p[0] = k
		binary.BigEndian.PutUint32(p[4:], uint32(i))
		if f.sbr {
			p[1] = 1
		}
		b = append(b, p[:]...)
	}
	return b
}

type fakeDecoder struct {
	format  Format
	max     int
	settled bool
	next    int // index that continues the run
	run     int // packets decoded in a row
	fromTop bool
}

func newFakeDecoder(channels int) *fakeDecoder {
	return &fakeDecoder{
		format: Format{SampleRate: 8000, Channels: channels, Codec: fakeCodec, Layout: core.DefaultLayout(channels)},
		// A mono configuration leaves SBR possible.
		max: fakeFrames * max(1, 3-channels),
	}
}

func (d *fakeDecoder) Format() Format   { return d.format }
func (d *fakeDecoder) MaxFrames() int   { return d.max }
func (d *fakeDecoder) Preroll() Preroll { return fakePreroll }
func (d *fakeDecoder) Reset()           { d.run, d.fromTop = 0, false }

func (d *fakeDecoder) Decode(p []byte, dst []float32) (int, error) {
	if len(p) != packetLen || p[0] == bad {
		return 0, core.Errorf(ErrFormat, fakeCodec, -1, "bad packet")
	}
	frames := fakeFrames
	if p[1] == 1 {
		frames *= 2
		if !d.settled {
			d.format.SampleRate, d.format.Channels = 16000, 2
			d.format.Layout = core.DefaultLayout(2)
		}
	}
	ch := d.format.Channels
	if len(dst) < frames*ch {
		return 0, io.ErrShortBuffer
	}
	d.settled = true
	i := int(binary.BigEndian.Uint32(p[4:]))
	if d.run == 0 || i != d.next {
		d.run, d.fromTop = 0, i == 0
	}
	valid := d.fromTop || d.run >= fakePreroll.Packets
	d.run, d.next = d.run+1, i+1
	for f := range frames {
		for c := range ch {
			v := float32(-1)
			if valid {
				v = float32(i*frames+f) + float32(c)/4
			}
			dst[f*ch+c] = v
		}
	}
	return frames, nil
}

type fakeDemuxer struct {
	r      io.ReadSeeker
	head   fakeFile
	start  int64
	frames int // per packet
	index  int
	buf    [packetLen]byte
	seeks  []int64
}

var errLost = core.Errorf(ErrFormat, fakeCodec, -1, "lost packet")

func (d *fakeDemuxer) Next(p *core.Packet) error {
	if _, err := io.ReadFull(d.r, d.buf[:]); err != nil {
		return err
	}
	i := d.index
	d.index++
	if d.buf[0] == lost {
		return errLost
	}
	*p = core.Packet{Data: d.buf[:], Pos: int64(i*d.frames - d.head.delay), Frames: d.frames}
	return nil
}

func (d *fakeDemuxer) SeekTo(pos int64) error {
	d.seeks = append(d.seeks, pos)
	i := max(0, (pos+int64(d.head.delay))/int64(d.frames))
	i = min(i, 1<<32)
	d.index = int(i)
	_, err := d.r.Seek(d.start+headerLen+i*packetLen, io.SeekStart)
	return err
}

func (d *fakeDemuxer) Length() (int64, bool) { return d.head.length, d.head.exact }

func init() {
	core.Register(core.Plugin{
		Codec: fakeCodec,
		NewDecoder: func(config []byte, _ core.Options) (core.Decoder, error) {
			if len(config) != 1 || config[0] < 1 || config[0] > 8 {
				return nil, core.Errorf(ErrFormat, fakeCodec, -1, "bad config")
			}
			return newFakeDecoder(int(config[0])), nil
		},
		Sniff: func(head []byte) core.Match {
			if bytes.HasPrefix(head, []byte("FAKE")) {
				return core.Certain
			}
			return core.NoMatch
		},
		Open: openFake,
	})
}

func openFake(r io.ReadSeeker, start int64, _ core.Options) (core.Demuxer, core.Decoder, error) {
	var h [headerLen]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, nil, core.Errorf(ErrFormat, fakeCodec, start, "short header")
	}
	d := &fakeDemuxer{r: r, start: start, frames: fakeFrames, head: fakeFile{
		channels: int(h[4]),
		exact:    h[5]&1 != 0,
		sbr:      h[5]&2 != 0,
		delay:    int(binary.BigEndian.Uint32(h[6:])),
		length:   int64(int32(binary.BigEndian.Uint32(h[10:]))),
	}}
	if d.head.channels < 1 || d.head.channels > 8 {
		return nil, nil, core.Errorf(ErrFormat, fakeCodec, start+4, "bad channel count")
	}
	dec := newFakeDecoder(d.head.channels)
	if d.head.sbr {
		d.frames *= 2
		// Probe, so that the format is final.
		var p core.Packet
		if err := d.Next(&p); err != nil {
			return nil, nil, err
		}
		if _, err := dec.Decode(p.Data, make([]float32, 2*dec.MaxFrames())); err != nil {
			return nil, nil, err
		}
		dec.Reset()
		if err := d.SeekTo(0); err != nil {
			return nil, nil, err
		}
	}
	return d, dec, nil
}
