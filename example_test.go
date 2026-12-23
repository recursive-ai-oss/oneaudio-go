package oneaudio_test

import (
	"io"
	"log"
	"os"

	"recursiveai.org/go/oneaudio"
)

// Play a file, starting one second in.
func ExampleOpen() {
	f, err := os.Open("song.mp3")
	if err != nil {
		log.Fatal(err)
	}
	defer f.Close()
	s, err := oneaudio.Open(f)
	if err != nil {
		log.Fatal(err)
	}
	defer s.Close()

	format := s.Format()
	if err := s.SeekFrame(int64(format.SampleRate)); err != nil {
		log.Fatal(err)
	}
	buf := make([]float32, 4096*format.Channels)
	for {
		frames, err := s.Read(buf)
		play(buf[:frames*format.Channels], s.Position())
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Fatal(err)
		}
	}
}

// play stands for a sound device.
func play(samples []float32, position int64) {}
