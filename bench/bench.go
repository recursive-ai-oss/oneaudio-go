// Package bench measures the speed of oneaudio against other pure-Go audio
// decoders. See README.md for the method.
package bench

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"recursiveai.org/go/oneaudio/ogg"
)

// Row is one input that decoders are compared on.
type Row struct {
	Name, Codec, File string
}

// Rows lists the inputs gen.sh makes.
var Rows = []Row{
	{"mp3-128k", "mp3", "mp3-128.mp3"},
	{"mp3-320k", "mp3", "mp3-320.mp3"},
	{"mp3-vbr", "mp3", "mp3-vbr.mp3"},
	{"flac-16bit", "flac", "flac-16.flac"},
	{"flac-24bit", "flac", "flac-24.flac"},
	{"vorbis-q5", "vorbis", "vorbis-q5.ogg"},
	{"opus-music-128k", "opus", "opus-music.opus"},
	{"opus-music-256k", "opus", "opus-music-256.opus"},
	{"opus-music-510k", "opus", "opus-music-510.opus"},
	{"opus-speech-24k-mono", "opus", "opus-speech.opus"},
	{"opus-hybrid-32k-mono", "opus", "opus-hybrid.opus"},
	{"aac-lc-128k", "aac", "aac-lc-128.aac"},
	{"aac-lc-256k", "aac", "aac-lc-256.aac"},
	{"he-aac-v1", "he-aac", "he-aac.aac"},
	{"he-aac-v2", "he-aac", "he-aac-v2.aac"},
}

// Input is a loaded row.
type Input struct {
	Row
	Data []byte
	// Ref is ffmpeg's decode, or for HE-AAC ISO's reference output:
	// interleaved float32.
	Ref            []float32
	Rate, Channels int
	// Packets are the codec's packets as the file stores them (AAC with
	// their ADTS headers), and Config is what a packet decoder is given.
	Packets [][]byte
	Config  []byte
}

// Frames is the reference decode's length.
func (in *Input) Frames() int { return len(in.Ref) / in.Channels }

// Stream is a decoder reading a file.
type Stream interface {
	Format() (rate, channels int)
	// Next decodes the next piece into the decoder's own buffer and returns
	// its length in frames, or io.EOF at the end.
	Next() (int, error)
	// Append converts the piece Next decoded to float32 and appends it.
	// Benchmarks don't call it.
	Append(dst []float32) []float32
}

// Seeker is a Stream that can go to a frame.
type Seeker interface {
	Seek(frame int) error
}

// Packets is a packet decoder.
type Packets interface {
	Format() (rate, channels int)
	Decode(packet []byte) (int, error)
	Append(dst []float32) []float32
	// Reset returns the decoder to the start of the stream.
	Reset() error
}

// Decoder is one library's decoder for one codec.
type Decoder struct {
	Name string
	// Output is the sample format the decoder is timed producing.
	Output string
	// Asm is how to turn off the library's assembly, empty where it has none.
	// Such a library is timed a second time, built that way.
	Asm string
	// Open, Seek and Packets are nil where the library has no such use.
	// Seek opens a Stream that is also a Seeker.
	Open    func(*Input) (Stream, error)
	Seek    func(*Input) (Stream, error)
	Packets func(*Input) (Packets, error)
}

// How the assembly of the libraries that have it is turned off. The tag is
// theirs or that of their SIMD module; SIMD_DISABLE is read when a program
// starts by github.com/tphakala/simd, through which tphakala's libraries detect
// the CPU.
const (
	asmTag    = "-tags noasm"
	asmEnv    = "SIMD_DISABLE=all"
	asmBoth   = asmTag + " and " + asmEnv
	asmPurego = "-tags purego (arm64 only)"
)

// asmOnly restricts a run to the libraries with assembly: the second pass,
// built without it.
var asmOnly = os.Getenv("BENCH_ASM_ONLY") != ""

// Ours is the name of this library's entry.
const Ours = "oneaudio"

// Decoders lists the decoders of each codec, ours first.
var Decoders = map[string][]Decoder{
	"mp3": mp3Decoders, "flac": flacDecoders, "vorbis": vorbisDecoders,
	"opus": opusDecoders, "aac": aacDecoders, "he-aac": heaacDecoders,
}

// DataDir is where gen.sh put the inputs.
func DataDir() string {
	if d := os.Getenv("BENCH_DATA"); d != "" {
		return d
	}
	return "data"
}

// Load reads a row's file, reference decode and packets.
func Load(r Row) (*Input, error) {
	path := filepath.Join(DataDir(), r.File)
	stem := strings.TrimSuffix(path, filepath.Ext(path))
	in := &Input{Row: r}
	var err error
	if in.Data, err = os.ReadFile(path); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(stem + ".f32")
	if err != nil {
		return nil, err
	}
	in.Ref = make([]float32, len(raw)/4)
	for i := range in.Ref {
		in.Ref[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[4*i:]))
	}
	// The reference's format is the one oneaudio reports; the correctness
	// test checks the reference's length against it.
	s, err := Decoders[r.Codec][0].Open(in)
	if err != nil {
		return nil, err
	}
	in.Rate, in.Channels = s.Format()
	switch r.Codec {
	case "vorbis", "opus":
		err = in.oggPackets()
	default:
		err = in.indexedPackets(stem + ".pkts")
	}
	return in, err
}

// indexedPackets cuts the file at the places ffprobe found its packets.
func (in *Input) indexedPackets(name string) error {
	list, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	first := -1
	for _, line := range strings.Fields(string(list)) {
		f := strings.Split(line, ",")
		if len(f) < 2 {
			return errors.New("bad packet list " + name)
		}
		size, err1 := strconv.Atoi(f[0])
		pos, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil || pos+size > len(in.Data) {
			return errors.New("bad packet list " + name)
		}
		if first < 0 {
			first = pos
		}
		in.Packets = append(in.Packets, in.Data[pos:pos+size])
	}
	if first < 0 {
		return errors.New("empty packet list " + name)
	}
	switch in.Codec {
	case "flac":
		in.Config = in.Data[:first]
	case "aac", "he-aac":
		// ISO/IEC 14496-3 1.6.2.1: the AudioSpecificConfig of an ADTS header.
		h := in.Packets[0]
		channels := h[2]&1<<2 | h[3]>>6
		if channels == 0 {
			// The parametric stereo stream describes its one core channel
			// in a program config element instead.
			channels = 1
		}
		asc := uint16(h[2]>>6+1)<<11 | uint16(h[2]>>2&15)<<7 | uint16(channels)<<3
		in.Config = []byte{byte(asc >> 8), byte(asc)}
	}
	return nil
}

// oggPackets takes an Opus or Vorbis file apart.
func (in *Input) oggPackets() error {
	r := ogg.NewReader(bytes.NewReader(in.Data))
	var p ogg.Page
	var a ogg.Assembler
	var all [][]byte
	for {
		if err := r.Next(&p); err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		if _, err := a.Add(&p); err != nil {
			return err
		}
		for pkt, ok := a.Next(); ok; pkt, ok = a.Next() {
			all = append(all, bytes.Clone(pkt))
		}
	}
	if len(all) < 4 {
		return errors.New("too few Ogg packets in " + in.File)
	}
	if in.Codec == "opus" {
		in.Config, in.Packets = all[0], all[2:]
		return nil
	}
	// Xiph lacing, as in Matroska's CodecPrivate.
	c := []byte{2}
	for _, h := range all[:2] {
		n := len(h)
		for ; n >= 255; n -= 255 {
			c = append(c, 255)
		}
		c = append(c, byte(n))
	}
	for _, h := range all[:3] {
		c = append(c, h...)
	}
	in.Config, in.Packets = c, all[3:]
	return nil
}
