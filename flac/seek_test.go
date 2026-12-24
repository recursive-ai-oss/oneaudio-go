package flac

import (
	"bytes"
	"testing"

	"recursiveai.org/go/oneaudio/internal/core"
)

// The frames between where a seek lands and its target are checked and not
// decoded.
func TestSeekDecodesNothingBeforeTarget(t *testing.T) {
	const size = 192
	data, _ := stream(100, size, 2, false, false)
	m, err := newDemuxer(bytes.NewReader(data), 0, core.Resolve(nil))
	if err != nil {
		t.Fatal(err)
	}
	const target = 57*size + 5
	if err := m.SeekTo(target); err != nil {
		t.Fatal(err)
	}
	var p core.Packet
	passed := 0
	for {
		if err := m.Next(&p); err != nil {
			t.Fatal(err)
		}
		if p.Pos+int64(p.Frames) > target {
			break
		}
		if m.dec.ready != nil {
			t.Fatalf("the frame at %d was decoded", p.Pos)
		}
		passed++
	}
	if passed == 0 || m.dec.ready == nil {
		t.Fatalf("%d frames passed, the one heard decoded: %v", passed, m.dec.ready != nil)
	}
}
