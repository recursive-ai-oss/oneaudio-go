package vorbis

import (
	"bytes"
	"testing"

	"recursiveai.org/go/oneaudio/internal/core"
)

// A setup may take all of MaxDecoderBytes, so reading a chain keeps the tables
// of one link at a time.
func TestMappingKeepsOneSetup(t *testing.T) {
	p := filePackets(t, "stereo.ogg")
	opts := core.Resolve(nil)
	m := &oggMapping{opts: opts, dec: &Decoder{limits: opts.Limits}}
	first := [][]byte{p[0], p[1], p[2]}
	second := [][]byte{p[0], p[1], append(bytes.Clone(p[2]), 0)}
	a, err := m.Link(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Activate(a); err != nil {
		t.Fatal(err)
	}
	for _, headers := range [][][]byte{second, first, second} {
		l, err := m.Link(headers)
		if err != nil {
			t.Fatal(err)
		}
		if m.dec.s != nil && m.dec.s != m.parsed {
			t.Fatal("two setups are held")
		}
		if err := m.Activate(l); err != nil {
			t.Fatal(err)
		}
		if m.dec.s == nil || m.dec.s != m.parsed {
			t.Fatal("the decoder's setup is not the one held")
		}
	}
}
