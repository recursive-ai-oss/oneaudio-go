package oneaudio_test

import (
	"errors"
	"io"
	"log"

	"recursiveai.org/go/oneaudio"
)

// Decode packets taken from a container, starting at packet target.
func ExampleNewDecoder() {
	config, packets := demux() // an AudioSpecificConfig and its access units
	dec, err := oneaudio.NewDecoder(oneaudio.AAC, config)
	if err != nil {
		log.Fatal(err)
	}
	// Room for any packet, also when the first one turns mono into stereo.
	buf := make([]float32, dec.MaxFrames()*max(2, dec.Format().Channels))

	// After a seek, start early enough to satisfy the pre-roll and drop what
	// comes before the target.
	target := len(packets) / 2
	dec.Reset()
	pre := dec.Preroll() // ask at every seek
	first := target - max(pre.Packets, (pre.Frames+dec.MaxFrames()-1)/dec.MaxFrames())

	for i := max(0, first); i < len(packets); i++ {
		frames, err := dec.Decode(packets[i], buf)
		switch {
		case errors.Is(err, io.ErrShortBuffer):
			log.Fatal(err) // nothing was consumed: retry with more room
		case errors.Is(err, oneaudio.ErrFormat):
			continue // a damaged packet: skip it
		case err != nil:
			log.Fatal(err)
		}
		if i >= target {
			play(buf[:frames*dec.Format().Channels], 0)
		}
	}
}

// demux stands for a container reader.
func demux() (config []byte, packets [][]byte) { return []byte{0x12, 0x10}, nil }
