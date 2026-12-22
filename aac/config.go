package aac

import (
	"errors"

	"recursiveai.org/go/oneaudio/internal/core"
)

// The audio object types this package names.
const (
	objectLC  = 2
	objectSBR = 5
	objectPS  = 29
)

// sampleRates is indexed by samplingFrequencyIndex.
var sampleRates = [13]int{
	96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350,
}

// maxCoreRate is the highest sampling rate of the AAC core that is decoded.
const maxCoreRate = 48000

// Config is what an AudioSpecificConfig says about a stream.
type Config struct {
	ObjectType int // the core's audio object type: 2 for AAC LC
	SampleRate int // the core's sampling rate
	Channels   int // the core's channels: 1 or 2

	// SBR and PS report that the config declares spectral band replication or
	// parametric stereo. A stream may use both without declaring them.
	SBR, PS bool
	// SBRAbsent and PSAbsent report that the config declares there is no SBR,
	// or no parametric stereo.
	SBRAbsent, PSAbsent bool
	// ExtensionRate is the declared output rate of SBR, or 0.
	ExtensionRate int

	pair elementOrder
}

// elementOrder is which of two single channel elements is which channel, as a
// program_config_element lists them.
type elementOrder struct {
	split bool // the two channels are two single channel elements
	tags  [2]int
}

// ParseConfig parses an AudioSpecificConfig. A stream this package does not
// decode, such as a multichannel one, gives an error wrapping
// errors.ErrUnsupported.
func ParseConfig(b []byte) (Config, error) {
	r := bitReader{data: b}
	var c Config
	bad := func(kind error, format string, args ...any) (Config, error) {
		// What follows the end of the data is made up, so it is damage, not an
		// unsupported value.
		if r.overrun() {
			kind, format, args = ErrFormat, "AudioSpecificConfig is truncated", nil
		}
		return Config{}, core.Errorf(kind, core.AAC, -1, format, args...)
	}
	objectType := func() int {
		t := r.read(5)
		if t == 31 {
			t = 32 + r.read(6)
		}
		return t
	}
	rate := func() int {
		switch i := r.read(4); {
		case i < len(sampleRates):
			return sampleRates[i]
		case i == 15:
			return r.read(24)
		}
		return 0
	}

	c.ObjectType = objectType()
	c.SampleRate = rate()
	channelConfig := r.read(4)
	if c.ObjectType == objectSBR || c.ObjectType == objectPS {
		c.SBR, c.PS = true, c.ObjectType == objectPS
		c.ExtensionRate = rate()
		c.ObjectType = objectType()
	}
	if c.ObjectType != objectLC {
		return bad(errors.ErrUnsupported, "audio object type %d", c.ObjectType)
	}
	// GASpecificConfig
	if r.bit() {
		return bad(errors.ErrUnsupported, "960-sample frames")
	}
	if r.bit() {
		return bad(errors.ErrUnsupported, "dependency on a core coder")
	}
	extension := r.bit()
	switch channelConfig {
	case 0:
		n, pair, ok := readProgramConfig(&r)
		if !ok {
			return bad(ErrFormat, "bad program_config_element")
		}
		if n > 2 {
			return bad(errors.ErrUnsupported, "%d channels", n)
		}
		c.Channels, c.pair = n, pair
	case 1, 2:
		c.Channels = channelConfig
	default:
		return bad(errors.ErrUnsupported, "channel configuration %d", channelConfig)
	}
	if extension {
		r.skip(1) // extensionFlag3
	}
	if r.overrun() {
		return bad(ErrFormat, "")
	}
	// Backward compatible signalling follows the config, if there is room.
	if !c.SBR && r.left() >= 16 && r.read(11) == 0x2b7 && objectType() == objectSBR {
		if c.SBR = r.bit(); c.SBR {
			c.ExtensionRate = rate()
			if r.left() >= 12 && r.read(11) == 0x548 {
				c.PS = r.bit()
				c.PSAbsent = !c.PS
			}
		} else {
			c.SBRAbsent = true
		}
		if r.overrun() {
			return bad(ErrFormat, "")
		}
	}
	if c.Channels != 1 {
		c.PS = false // parametric stereo makes two channels of one
	}
	if err := c.check(); err != nil {
		return Config{}, err
	}
	if c.SBR && c.ExtensionRate != 0 && c.ExtensionRate != 2*c.SampleRate && c.ExtensionRate != c.SampleRate {
		return bad(errors.ErrUnsupported, "SBR output at %d Hz from a core at %d Hz", c.ExtensionRate, c.SampleRate)
	}
	return c, nil
}

// check refuses the core formats that are not decoded.
func (c *Config) check() error {
	if c.SampleRate > maxCoreRate {
		return core.Errorf(errors.ErrUnsupported, core.AAC, -1, "core sampling rate of %d Hz", c.SampleRate)
	}
	if rateIndex(c.SampleRate) < 0 {
		return core.Errorf(errors.ErrUnsupported, core.AAC, -1, "sampling rate of %d Hz", c.SampleRate)
	}
	if c.Channels < 1 || c.Channels > 2 {
		return core.Errorf(errors.ErrUnsupported, core.AAC, -1, "%d channels", c.Channels)
	}
	return nil
}

// rateIndex returns the index of a core sampling rate that has band tables, or
// -1. TS 26.410 has none for 7350 Hz.
func rateIndex(rate int) int {
	for i := 3; i <= 11; i++ {
		if sampleRates[i] == rate {
			return i
		}
	}
	return -1
}

// readProgramConfig reads a program_config_element and returns its channels.
func readProgramConfig(r *bitReader) (channels int, pair elementOrder, ok bool) {
	singles := 0
	r.skip(4 + 2 + 4) // element tag, object type, sampling frequency index
	front, side, back, lfe := r.read(4), r.read(4), r.read(4), r.read(2)
	assoc, coupling := r.read(3), r.read(4)
	if r.bit() { // mono mixdown
		r.skip(4)
	}
	if r.bit() { // stereo mixdown
		r.skip(4)
	}
	if r.bit() { // matrix mixdown
		r.skip(3)
	}
	for range front + side + back {
		cpe, tag := r.bit(), r.read(4)
		if cpe {
			channels += 2
			continue
		}
		channels++
		if singles < 2 {
			pair.tags[singles] = tag
		}
		singles++
	}
	channels += lfe
	r.skip(4*lfe + 4*assoc + 5*coupling)
	r.align()
	r.skip(8 * r.read(8)) // comment
	pair.split = singles == 2 && channels == 2
	return channels, pair, !r.overrun() && channels > 0
}
