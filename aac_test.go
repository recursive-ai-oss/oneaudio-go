package oneaudio_test

import (
	"bytes"
	"io"
	"os"
	"slices"
	"testing"

	"recursiveai.org/go/oneaudio"
)

func TestOpenADTS(t *testing.T) {
	file, err := os.ReadFile("aac/testdata/stereo.aac")
	if err != nil {
		t.Fatal(err)
	}
	s, err := oneaudio.Open(bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	f := s.Format()
	if f.Codec != oneaudio.AAC || f.SampleRate != 44100 || f.Channels != 2 {
		t.Fatal(f)
	}
	readAll := func() (pcm []float32) {
		buf := make([]float32, 2*777)
		for {
			n, err := s.Read(buf)
			pcm = append(pcm, buf[:2*n]...)
			if err == io.EOF {
				return pcm
			}
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	linear := readAll()
	if n, exact := s.Len(); !exact || int(n) != len(linear)/2 || n%1024 != 0 {
		t.Fatal(n, exact, len(linear)/2)
	}
	for _, at := range []int{5000, 0, 1023, 1024, len(linear)/2 - 1} {
		if err := s.SeekFrame(int64(at)); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(readAll(), linear[2*at:]) {
			t.Error("seek differs at frame", at)
		}
	}
	if places, _ := s.Skipped(); places != 0 {
		t.Error(places, "places skipped")
	}
}
