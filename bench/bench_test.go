package bench

import (
	"io"
	"testing"
)

// BenchmarkAudio is named row/operation/decoder. Operations: decode (open the
// file in memory and decode all of it), open, seek (one seek and the 4096
// frames after it), packets (decode every packet, without a container).
func BenchmarkAudio(b *testing.B) {
	for _, r := range Rows {
		b.Run(r.Name, func(b *testing.B) {
			in := load(b, r)
			for _, op := range []struct {
				name, check string
				run         func(*testing.B, *Input, Decoder)
			}{
				{"decode", "decode", benchDecode},
				{"open", "decode", benchOpen},
				{"seek", "seek", benchSeek},
				{"packets", "packets", benchPackets},
			} {
				b.Run(op.name, func(b *testing.B) {
					for _, d := range Decoders[r.Codec] {
						if !has(d, op.check) || asmOnly && d.Asm == "" {
							continue
						}
						b.Run(d.Name, func(b *testing.B) {
							if v := Check(in, d, op.check); v.Err != nil {
								b.Skip("wrong output: ", v.Err)
							}
							op.run(b, in, d)
						})
					}
				})
			}
		})
	}
}

func has(d Decoder, op string) bool {
	for _, o := range ops(d) {
		if o == op {
			return true
		}
	}
	return false
}

// speed reports how many times faster than playback the loop ran.
func speed(b *testing.B, in *Input) {
	seconds := float64(in.Frames()) / float64(in.Rate)
	b.ReportMetric(seconds*float64(b.N)/b.Elapsed().Seconds(), "x-realtime")
}

func benchDecode(b *testing.B, in *Input, d Decoder) {
	b.SetBytes(int64(len(in.Data)))
	b.ReportAllocs()
	for b.Loop() {
		s, err := d.Open(in)
		if err != nil {
			b.Fatal(err)
		}
		for {
			if _, err := s.Next(); err == io.EOF {
				break
			} else if err != nil {
				b.Fatal(err)
			}
		}
	}
	speed(b, in)
}

func benchOpen(b *testing.B, in *Input, d Decoder) {
	b.ReportAllocs()
	for b.Loop() {
		if _, err := d.Open(in); err != nil {
			b.Fatal(err)
		}
	}
}

func benchSeek(b *testing.B, in *Input, d Decoder) {
	s, err := d.Seek(in)
	if err != nil {
		b.Fatal(err)
	}
	targets := seekTargets(in)
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if err := s.(Seeker).Seek(targets[i&1]); err != nil {
			b.Fatal(err)
		}
		for frames := 0; frames < chunk; {
			n, err := s.Next()
			if err != nil {
				b.Fatal(err)
			}
			frames += n
		}
	}
}

func benchPackets(b *testing.B, in *Input, d Decoder) {
	p, err := d.Packets(in)
	if err != nil {
		b.Fatal(err)
	}
	size := 0
	for _, pkt := range in.Packets {
		size += len(pkt)
	}
	b.SetBytes(int64(size))
	b.ReportAllocs()
	for b.Loop() {
		if err := p.Reset(); err != nil {
			b.Fatal(err)
		}
		for _, pkt := range in.Packets {
			// The check has bounded how many may fail.
			p.Decode(pkt)
		}
	}
	speed(b, in)
}
