package core

import "time"

// Limits is documented on the root package's alias.
type Limits struct {
	MaxPacketBytes  int
	MaxHeaderBytes  int
	MaxDecoderBytes int
	MaxSilence      time.Duration
}

// Options is what a list of Option values resolves to.
type Options struct {
	Strict bool
	Limits Limits // every field is positive
}

// Option is documented on the root package's alias.
type Option func(*Options)

// Resolve applies opts and fills the defaults in. Codec packages call it in
// their own exported constructors; the plug-in functions receive its result.
func Resolve(opts []Option) Options {
	var o Options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	l := &o.Limits
	if l.MaxPacketBytes <= 0 {
		l.MaxPacketBytes = 16 << 20
	}
	if l.MaxHeaderBytes <= 0 {
		l.MaxHeaderBytes = 16 << 20
	}
	if l.MaxDecoderBytes <= 0 {
		l.MaxDecoderBytes = 64 << 20
	}
	if l.MaxSilence <= 0 {
		l.MaxSilence = time.Minute
	}
	return o
}
