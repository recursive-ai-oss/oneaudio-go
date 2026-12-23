package flac_test

import (
	"io"
	"log"
	"os"

	"recursiveai.org/go/oneaudio/flac"
)

// Read a file's samples exactly, as integers.
func ExampleOpen() {
	f, err := os.Open("song.flac")
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	s, err := flac.Open(f, flac.Strict())
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()

	channels := s.Format().Channels
	buf := make([]int32, 4096*channels)
	for {
		frames, err := s.ReadInt(buf)
		store(buf[:frames*channels], s.Format().BitDepth)
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Fatal(err)
		}
	}
}

// store stands for whatever takes the samples.
func store(samples []int32, bitDepth int) {}
