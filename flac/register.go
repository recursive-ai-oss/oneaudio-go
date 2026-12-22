package flac

import (
	"io"

	"recursiveai.org/go/oneaudio/internal/core"
)

func init() {
	core.Register(core.Plugin{
		Codec: core.FLAC,
		NewDecoder: func(config []byte, o core.Options) (core.Decoder, error) {
			d, err := newDecoder(config, o)
			if err != nil {
				return nil, err
			}
			return d, nil
		},
		Sniff: sniff,
		Open: func(r io.ReadSeeker, start int64, o core.Options) (core.Demuxer, core.Decoder, error) {
			m, err := newDemuxer(r, start, o)
			if err != nil {
				return nil, nil, err
			}
			return m, m.dec, nil
		},
	})
}

// sniff matches the stream marker, or a whole first frame for a stream without
// metadata; a frame's sync code alone is shared with other formats.
func sniff(head []byte) core.Match {
	if len(head) >= 4 && string(head[:4]) == "fLaC" {
		return core.Certain
	}
	if syncs(head) {
		var d frameDecoder
		if _, _, st := checkFrame(head, &d); st == ok {
			return core.Certain
		}
	}
	return core.NoMatch
}
