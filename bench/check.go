package bench

import (
	"errors"
	"fmt"
	"io"
	"math"
	"sync"
)

// The largest RMS difference from the reference output, on a scale of 1, with which
// a decoder counts as decoding a file. For the lossy codecs it is the limited
// accuracy of ISO/IEC 11172-4, 2^-11/sqrt(12); FLAC is lossless and must match.
func tolerance(codec string) float64 {
	if codec == "flac" {
		return 0
	}
	return math.Exp2(-11) / math.Sqrt(12)
}

// maxLag is how far, in frames, a decoder's output may be shifted against
// the reference: libraries differ in the delay and padding they trim. Its length may
// differ by as much.
const maxLag = 8192

// edge is left out of the comparison at both ends, where the trimming differs.
const edge = 4096

// Verdict says whether a decoder's output of one operation on one row is right.
type Verdict struct {
	Err    error
	Detail string
	lag    int
}

var (
	verdicts   = map[string]Verdict{}
	verdictsMu sync.Mutex
)

// Check decodes a row with a decoder and compares the result with the reference.
// op is "decode", "packets" or "seek"; a seek is judged only after decode is.
func Check(in *Input, d Decoder, op string) Verdict {
	key := in.Name + "/" + d.Name + "/" + op
	verdictsMu.Lock()
	v, ok := verdicts[key]
	verdictsMu.Unlock()
	if ok {
		return v
	}
	func() {
		// A library that panics on the input fails the check.
		defer func() {
			if r := recover(); r != nil {
				v = Verdict{Err: fmt.Errorf("panic: %v", r)}
			}
		}()
		switch op {
		case "decode":
			v = checkDecode(in, d)
		case "packets":
			v = checkPackets(in, d)
		case "seek":
			if lin := Check(in, d, "decode"); lin.Err != nil {
				v = Verdict{Err: errors.New("linear decode is wrong")}
			} else {
				v = checkSeek(in, d, lin.lag)
			}
		}
	}()
	verdictsMu.Lock()
	verdicts[key] = v
	verdictsMu.Unlock()
	return v
}

func checkDecode(in *Input, d Decoder) Verdict {
	s, err := d.Open(in)
	if err != nil {
		return Verdict{Err: err}
	}
	var out []float32
	for {
		_, err := s.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return Verdict{Err: err}
		}
		out = s.Append(out)
		if len(out) > 2*len(in.Ref)+1<<20 {
			return Verdict{Err: errors.New("decodes without end")}
		}
	}
	rate, ch := s.Format()
	return compare(in, out, rate, ch)
}

func checkPackets(in *Input, d Decoder) Verdict {
	p, err := d.Packets(in)
	if err != nil {
		return Verdict{Err: err}
	}
	// Twice, so that Reset is checked too: the benchmark relies on it.
	var v Verdict
	for range 2 {
		if err := p.Reset(); err != nil {
			return Verdict{Err: err}
		}
		var out []float32
		bad := 0
		var first error
		for _, b := range in.Packets {
			n, err := p.Decode(b)
			if err != nil {
				if bad++; first == nil {
					first = err
				}
				continue
			}
			if n > 0 {
				out = p.Append(out)
			}
		}
		rate, ch := p.Format()
		// ffmpeg, too, goes on past a packet it cannot decode, as at the
		// joins of a repeated stream; more than a few is failure.
		if bad > len(in.Packets)/100 {
			return Verdict{Err: fmt.Errorf("%d of %d packets fail, the first with: %w", bad, len(in.Packets), first)}
		}
		if v = compare(in, out, rate, ch); v.Err != nil {
			return v
		}
	}
	return v
}

// difference is the RMS of out, shifted by lag frames, against ref frames
// [from, to).
func difference(in *Input, out []float32, lag, from, to int) float64 {
	c := in.Channels
	var sum float64
	for i := from * c; i < to*c; i++ {
		e := float64(out[i+lag*c] - in.Ref[i])
		sum += e * e
	}
	return math.Sqrt(sum / float64((to-from)*c))
}

func compare(in *Input, out []float32, rate, ch int) Verdict {
	if rate != in.Rate || ch != in.Channels {
		return Verdict{Err: fmt.Errorf("gives %d Hz, %d channels; the file is %d Hz, %d channels", rate, ch, in.Rate, in.Channels)}
	}
	frames, ref := len(out)/ch, in.Frames()
	if d := frames - ref; d > maxLag || d < -maxLag || (in.Codec == "flac" && d != 0) {
		return Verdict{Err: fmt.Errorf("gives %d frames, the reference has %d", frames, ref)}
	}
	// Find the shift on a window two seconds in, then compare everything.
	at, window := min(2*rate, ref/4), 8192
	lag, best := 0, math.Inf(1)
	for l := -maxLag; l <= maxLag; l++ {
		if at+l < 0 || at+window+l > frames {
			continue
		}
		var sum float64
		for i := 0; i < window && sum < best; i++ {
			e := float64(out[(at+i+l)*ch] - in.Ref[(at+i)*ch])
			sum += e * e
		}
		if sum < best {
			lag, best = l, sum
		}
	}
	if in.Codec == "flac" && lag != 0 {
		return Verdict{Err: fmt.Errorf("output is shifted by %d frames", lag)}
	}
	from, to := max(edge, -lag+edge), min(ref, frames-lag)-edge
	if in.Codec == "flac" {
		from, to = 0, ref
	}
	rms := difference(in, out, lag, from, to)
	v := Verdict{lag: lag, Detail: fmt.Sprintf("rms %.2g, shift %d, %+d frames", rms, lag, frames-ref)}
	if !(rms <= tolerance(in.Codec)) {
		v.Err = fmt.Errorf("differs from the reference: %s", v.Detail)
	}
	return v
}

// checkSeek seeks forwards and back and compares a piece after each place.
func checkSeek(in *Input, d Decoder, lag int) Verdict {
	s, err := d.Seek(in)
	if err != nil {
		return Verdict{Err: err}
	}
	sk := s.(Seeker)
	// A seek may start the decoder's state afresh. Opus converges rather than
	// matching at once, and HE-AAC's noise is not the same as in a linear
	// decode, so only the place is held to.
	limit := tolerance(in.Codec)
	switch in.Codec {
	case "opus":
		limit = 0.01
	case "he-aac":
		limit = 0.05
	}
	var worst float64
	for _, target := range seekTargets(in) {
		if err := sk.Seek(target); err != nil {
			return Verdict{Err: err}
		}
		var out []float32
		for len(out) < chunk*in.Channels {
			if _, err := s.Next(); err != nil {
				return Verdict{Err: fmt.Errorf("after a seek: %w", err)}
			}
			out = s.Append(out)
		}
		// out[0] is at target in the decoder's own count.
		rms := difference(in, out, lag-target, target-lag, target-lag+chunk)
		worst = max(worst, rms)
		if !(rms <= limit) {
			// Say whether it is only the start, as when a decoder's state
			// is not rebuilt, or the place itself.
			settles := ""
			for from := 576; from <= chunk/2; from += 576 {
				if difference(in, out, lag-target, target-lag+from, target-lag+chunk) <= limit {
					settles = fmt.Sprintf(", right from %d frames after it on", from)
					break
				}
			}
			return Verdict{Err: fmt.Errorf("after a seek to frame %d the output differs: rms %.2g%s", target, rms, settles)}
		}
	}
	return Verdict{Detail: fmt.Sprintf("rms %.2g", worst)}
}

// seekTargets are the two places the seek check and benchmark go to in turn.
func seekTargets(in *Input) [2]int {
	return [2]int{in.Frames() * 2 / 3, in.Frames() / 3}
}
