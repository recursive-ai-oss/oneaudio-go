package core

import "io"

// A codec package plugs into the root package in two steps:
//
//  1. It calls Register from an init function.
//  2. The root package gains a file codec_<name>.go holding only a blank
//     import of the codec package. Nothing else in the root changes.
//
// The codec package imports this package and never the root. It returns its
// errors with Errorf, so that errors.Is and errors.As work for every caller, and
// it may alias Option, Limits, Format and Preroll in its own API.
//
// The root's Stream does everything that is common to files: whole-frame reads,
// trimming, pre-roll, exact seeking, silence for damage and the strict mode. A
// codec supplies a Decoder, which turns one packet into samples, and a Demuxer,
// which finds the packets and says where each one belongs.
//
// For each packet Stream calls Next, then Decode, before it calls Next again, so
// a Demuxer that shares state with its Decoder may reconfigure it in Next or
// SeekTo, as at a link of a chained stream. Reset must not undo that, and
// Format and MaxFrames stay as they were at Open. A Decode error wrapping
// ErrFormat is damage, which Stream handles; any other error ends the stream.
// Stream also hands the decoder the packets before a seek target, and all others
// of which nothing will be heard: to Discard where the Decoder is a Discarder,
// and to Decode otherwise.

// Discarder is a Decoder that can pass over a packet of which nothing will be
// heard for less than decoding it costs. A file may hold any number of them, all
// read by one call of Stream, so a codec whose packets are dear to decode, or
// small for what they decode to, implements it.
type Discarder interface {
	// Discard stands for Decode of packet where the samples are not wanted. It
	// returns the error Decode would, and what is decoded afterwards is what it
	// would be had packet been decoded. Reset drops what Discard has kept.
	Discard(packet []byte) error
}

// Plugin is what a codec package registers.
type Plugin struct {
	Codec Codec

	// NewDecoder returns a packet decoder for the codec's configuration bytes
	// (see the root package's NewDecoder). config is only valid during the
	// call: copy what is kept. Required.
	NewDecoder func(config []byte, o Options) (Decoder, error)

	// Sniff says whether head is the start of a file this codec opens. head is
	// the input after any leading ID3v2 tags, at most SniffLen bytes, and may
	// be shorter or empty. It must not keep or change head. A container shared
	// between codecs, such as Ogg, is matched only when the codec's own
	// signature is found in it.
	Sniff func(head []byte) Match

	// Open opens a file Sniff matched. start is the offset just past the
	// leading ID3v2 tags, and r is positioned there. Offset 0 of r is the start
	// of the input. The Demuxer and the Decoder are used by one Stream, from one
	// goroutine, and may share state.
	//
	// The Decoder comes back reset and with its final Format: a codec whose
	// format is only known after decoding (HE-AAC with implicit signalling)
	// probes here, decoding the first packet, then calling Reset and seeking
	// back. The format never changes afterwards, nor does MaxFrames; where the
	// input changes format, the Demuxer ends the stream.
	//
	// Sniff and Open are both nil for a codec that only decodes packets.
	Open func(r io.ReadSeeker, start int64, o Options) (Demuxer, Decoder, error)
}

// SniffLen is the most bytes Sniff is given.
const SniffLen = 64 << 10

// Match is how sure a Sniff function is.
type Match int

// The strongest match wins.
const (
	NoMatch  Match = iota
	Possible       // a frame sync pattern or another weak sign
	Certain        // a signature
)

// Packet is one packet and its place in the stream.
//
// The timeline counts frames at the output rate, and 0 is the first frame the
// listener hears. The packet covers [Pos, Pos+Frames), filled by the decoder's
// output from frame Skip on:
//
//   - Frames before 0 are dropped by Stream, so encoder delay and pre-skip are
//     expressed by giving the first packets a negative Pos.
//   - Frames beyond an exact Length are dropped too (end padding).
//   - Skip and Frames trim inside the stream: Frames smaller than the decoded
//     count cuts the end (a final granule position), and Skip cuts the start (a
//     later link of a chain).
//   - If the decoder gives fewer frames than Skip+Frames, as a lapped codec
//     does for the first packet after Reset, Stream pads with silence.
//
// Positions are contiguous: each Pos is the previous Pos+Frames. A jump forward
// means audio is missing; Stream fills it with silence, bounded by
// Limits.MaxSilence. Skip+Frames is at most the decoder's MaxFrames. A packet
// may have Frames == 0, and is still decoded.
type Packet struct {
	Data   []byte // owned by the Demuxer, valid until its next call
	Pos    int64
	Skip   int
	Frames int
}

// Demuxer reads the packets of one file. Once warmed up, Next must not
// allocate.
type Demuxer interface {
	// Next sets every field of p to the next packet. It returns io.EOF at the
	// end, and again on each later call.
	//
	// Damage (lost sync, a failed checksum, truncation) is reported once, as an
	// *Error wrapping ErrFormat; the following call resumes after it. Every call
	// consumes input, so damage cannot repeat for ever. Stream skips the report,
	// or in strict mode returns it. Any other error, such as one from the
	// reader, ends the stream; do not report a failed read as damage.
	Next(p *Packet) error

	// SeekTo positions the Demuxer so that the next packet starts at or before
	// pos, as close as is practical, or is the first packet of the stream. pos
	// may be negative or past the end. Packets after SeekTo carry the same Pos,
	// Skip and Frames as in a linear read. Stream has already allowed for the
	// decoder's Preroll, and calls Reset on the decoder after SeekTo.
	SeekTo(pos int64) error

	// Length is the number of frames on the timeline from 0, after trimming, or
	// -1 when unknown. exact means Stream may cut the output there; an estimate
	// is never used to cut. It may improve as the file is read, and must be
	// cheap.
	Length() (frames int64, exact bool)
}

var plugins []Plugin

// Register adds a codec. It must only be called during package initialisation.
func Register(p Plugin) {
	if p.Codec == 0 || p.NewDecoder == nil || (p.Sniff == nil) != (p.Open == nil) || Lookup(p.Codec) != nil {
		panic("oneaudio: bad or repeated codec registration: " + p.Codec.String())
	}
	plugins = append(plugins, p)
}

// Lookup returns the plug-in for c, or nil.
func Lookup(c Codec) *Plugin {
	for i := range plugins {
		if plugins[i].Codec == c {
			return &plugins[i]
		}
	}
	return nil
}

// Detect returns the plug-in that matches head best, or nil.
func Detect(head []byte) *Plugin {
	var best *Plugin
	match := NoMatch
	for i := range plugins {
		if p := &plugins[i]; p.Sniff != nil {
			if m := p.Sniff(head); m > match {
				best, match = p, m
			}
		}
	}
	return best
}
