package aac

import "recursiveai.org/go/oneaudio/internal/core"

func init() {
	core.Register(core.Plugin{
		Codec: core.AAC,
		NewDecoder: func(config []byte, o core.Options) (core.Decoder, error) {
			d, err := NewDecoder(config, func(p *core.Options) { *p = o })
			if err != nil {
				return nil, err
			}
			return d, nil
		},
		Sniff: sniff,
		Open:  open,
	})
}
