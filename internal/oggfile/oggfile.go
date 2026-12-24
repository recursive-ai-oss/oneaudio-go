// Package oggfile reads the audio files that codecs carry in Ogg: it finds the
// codec's stream and the links of a chain, places each packet on the timeline
// by the granule positions, and seeks. Granule positions count output frames,
// as they do for Opus, Vorbis and FLAC.
package oggfile

import (
	"errors"
	"io"
	"slices"

	"recursiveai.org/go/oneaudio/internal/core"
	"recursiveai.org/go/oneaudio/ogg"
)

// Codec is what a codec tells the file reader about its Ogg mapping.
type Codec interface {
	// Headers returns the number of header packets of a logical stream whose
	// first packet is first, or 0 if the stream is not this codec's.
	Headers(first []byte) int
	// Link reads the header packets of one link.
	Link(headers [][]byte) (Link, error)
	// Activate prepares the decoder for the packets of a link.
	Activate(l Link) error
	// Duration is the number of frames an audio packet decodes to, or -1 if
	// it is malformed. Packets are asked about in stream order.
	Duration(packet []byte) int
}

// headerEnder is a Codec whose Headers returns a negative number for a stream
// that does not say how many there are. LastHeader says whether a header packet
// after the first is the last.
type headerEnder interface{ LastHeader(packet []byte) bool }

// restarter is a Codec whose packets depend on those before. Restart says that
// the next are packets of l from any point of it: its Duration and its decoder
// forget what came before.
type restarter interface{ Restart(l Link) }

// Link is what the headers of one link say.
type Link struct {
	Channels int
	// Rate is the sample rate, where links of a chain may differ in it.
	Rate int
	// Bits is the sample size of lossless audio, where links may differ in it.
	Bits int
	// PreSkip is the number of frames to drop from the start of the link.
	PreSkip int64
	// Setup is the codec's own.
	Setup any
}

const (
	maxStreams  = 64   // logical streams that may be multiplexed
	maxLinks    = 1024 // links of a chain that are indexed
	maxHeaders  = 1 << 16
	maxGranule  = 1 << 60
	probeWindow = 64 << 10
)

type link struct {
	Link
	offset  int64 // of the first BOS page
	data    int64 // just after the last header page
	end     int64 // of the last page; 0 when not known
	serial  uint32
	serials []uint32 // of every stream multiplexed in the link

	base   int64 // position of the link's first frame on the timeline
	start  int64 // granule position of its first decoded frame
	length int64
}

// Demuxer implements core.Demuxer.
type Demuxer struct {
	src     io.ReadSeeker
	codec   Codec
	id      core.Codec
	opts    core.Options
	pages   ogg.Reader
	asm     ogg.Assembler
	page    ogg.Page
	first   int64 // where the first link starts
	size    int64
	read    int64 // bytes read while indexing
	index   []link
	indexed bool // every link is in index
	mixed   bool // a link cannot follow the first
	number  int  // of the current link
	cur     link

	// The packets that end on the current page.
	packets [][]byte
	frames  []int
	next    int
	granule int64 // of the next packet's first frame
	placed  bool  // granule is known
	prime   bool  // the next page only sets the position, after a seek
	limit   int64 // granule at which the stream ends
	done    error // ends the stream until the next seek
	damaged bool  // damage reported since the last page of the stream
}

// Open reads the headers of the first link of r, which starts at offset start,
// and indexes the other links.
func Open(r io.ReadSeeker, start int64, o core.Options, id core.Codec, c Codec) (*Demuxer, error) {
	size, err := r.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, err
	}
	d := &Demuxer{src: r, codec: c, id: id, opts: o, first: start, size: size,
		packets: make([][]byte, 0, 255), frames: make([]int, 0, 255)}
	l, err := d.readLink(start)
	if err != nil {
		return nil, err
	}
	if err := d.codec.Activate(l.Link); err != nil {
		return nil, err
	}
	if err := d.buildIndex(l); err != nil {
		return nil, err
	}
	if len(d.index) > 0 {
		l = d.index[0]
	}
	// Reading the other links may have cost the codec what it had prepared.
	if err := d.codec.Activate(l.Link); err != nil {
		return nil, err
	}
	return d, d.enter(0, l, l.data)
}

func (d *Demuxer) errorf(kind error, offset int64, format string, args ...any) error {
	return core.Errorf(kind, d.id, offset, format, args...)
}

func (d *Demuxer) reposition(off int64) error {
	if _, err := d.src.Seek(off, io.SeekStart); err != nil {
		return err
	}
	d.pages.Reset(d.src, off)
	return nil
}

// readLink reads the header pages of the link at off.
func (d *Demuxer) readLink(off int64) (link, error) {
	l := link{offset: off}
	if err := d.reposition(off); err != nil {
		return l, err
	}
	asm := ogg.Assembler{MaxPacketBytes: d.opts.Limits.MaxHeaderBytes}
	var headers [][]byte
	want, total, complete := 0, 0, false
	for {
		if err := d.pages.Next(&d.page); err != nil {
			if err == io.EOF {
				return l, d.errorf(core.ErrFormat, off, "the headers are cut short")
			}
			return l, err
		}
		p := &d.page
		if p.BOS {
			if len(l.serials) == maxStreams {
				return l, d.errorf(core.ErrLimit, p.Offset, "more than %d multiplexed streams", maxStreams)
			}
			l.serials = append(l.serials, p.Serial)
			if want != 0 {
				continue
			}
			probe := ogg.Assembler{MaxPacketBytes: d.opts.Limits.MaxHeaderBytes}
			if _, err := probe.Add(p); err != nil {
				return l, err
			}
			first, ok := probe.Next()
			if !ok {
				continue
			}
			if want = d.codec.Headers(first); want == 0 {
				continue
			}
			if want > maxHeaders {
				return l, d.errorf(core.ErrFormat, p.Offset, "%d header packets", want)
			}
			l.serial = p.Serial
		} else if want == 0 {
			return l, d.errorf(errors.ErrUnsupported, p.Offset, "no %v stream in the file", d.id)
		}
		if p.Serial != l.serial {
			continue
		}
		lost, err := asm.Add(p)
		if err != nil {
			return l, err
		}
		if lost {
			return l, d.errorf(core.ErrFormat, p.Offset, "a header page is missing")
		}
		for !complete {
			packet, ok := asm.Next()
			if !ok {
				break
			}
			if total += len(packet); total > d.opts.Limits.MaxHeaderBytes {
				return l, d.errorf(core.ErrLimit, p.Offset, "headers of more than %d bytes", d.opts.Limits.MaxHeaderBytes)
			}
			headers = append(headers, slices.Clone(packet))
			complete = len(headers) == want
			if e, ok := d.codec.(headerEnder); ok && want < 0 && len(headers) > 1 {
				complete = e.LastHeader(packet)
			}
			if len(headers) > maxHeaders {
				return l, d.errorf(core.ErrFormat, p.Offset, "more than %d header packets", maxHeaders)
			}
		}
		if complete {
			break
		}
	}
	var err error
	if l.Link, err = d.codec.Link(headers); err != nil {
		return l, err
	}
	l.data = d.pages.Offset()
	return l, nil
}

// scan calls use for the intact pages that start in [from, to) until it
// returns false, within the work that indexing may cost.
func (d *Demuxer) scan(from, to int64, use func(p *ogg.Page) bool) error {
	if err := d.reposition(from); err != nil {
		return err
	}
	last := from
	for {
		err := d.pages.Next(&d.page)
		now := d.pages.Offset()
		d.read += now - last
		last = now
		switch {
		case err == io.EOF:
			return nil
		case errors.Is(err, core.ErrFormat):
			continue
		case err != nil:
			return err
		}
		if d.page.Offset >= to {
			return nil
		}
		if !use(&d.page) {
			return nil
		}
	}
}

// overBudget says that indexing has cost more than a file of this size should,
// as only a contrived one can make it.
func (d *Demuxer) overBudget() bool { return d.read > 8*(d.size-d.first)+16<<20 }

// checkStart applies RFC 7845 4.5 to the first page of a link on which packets
// end: an Opus stream whose granule position there is smaller than what the
// page holds, or on a last page smaller than the pre-skip, is invalid.
func (d *Demuxer) checkStart(l *Link, p *ogg.Page, total int64) error {
	if d.id != core.Opus || total == 0 || p.Granule >= total || p.EOS && p.Granule >= l.PreSkip {
		return nil
	}
	return d.errorf(core.ErrFormat, p.Offset, "granule position %d is before the start of the stream", p.Granule)
}

func (d *Demuxer) restart(l Link) {
	if r, ok := d.codec.(restarter); ok {
		r.Restart(l)
	}
}

// startGranule is the granule position of the link's first frame: that of the
// first page on which packets end, less what they hold (RFC 7845 4.5).
func (d *Demuxer) startGranule(l *link) (int64, error) {
	asm := ogg.Assembler{MaxPacketBytes: d.opts.Limits.MaxPacketBytes}
	var total, start int64
	var invalid error
	d.restart(l.Link)
	err := d.scan(l.data, d.size, func(p *ogg.Page) bool {
		if p.BOS {
			return false
		}
		if p.Serial != l.serial {
			return true
		}
		if _, err := asm.Add(p); err != nil {
			return false
		}
		for {
			packet, ok := asm.Next()
			if !ok {
				break
			}
			if n := d.codec.Duration(packet); n > 0 && len(packet) > 0 {
				total += int64(n)
			}
		}
		if p.Granule < 0 {
			return true
		}
		invalid = d.checkStart(&l.Link, p, total)
		start = max(0, min(p.Granule, maxGranule)-total)
		return false
	})
	if err == nil {
		err = invalid
	}
	return start, err
}

// lastGranule finds the last granule position of the link's stream, searching
// back from its end.
func (d *Demuxer) lastGranule(l *link, end int64) (int64, error) {
	last := int64(-1)
	for window := int64(probeWindow); last < 0 && !d.overBudget(); window *= 2 {
		from := max(l.data, end-window)
		err := d.scan(from, end, func(p *ogg.Page) bool {
			if p.Serial == l.serial && p.Granule >= 0 {
				last = min(p.Granule, maxGranule)
			}
			return true
		})
		if err != nil {
			return 0, err
		}
		if from == l.data {
			break
		}
	}
	return last, nil
}

// linkEnd returns where the next link starts, or the size of the input. The
// pages of a link carry its serial numbers, which the next one does not reuse,
// so the boundary can be found by bisection.
func (d *Demuxer) linkEnd(l *link) (int64, error) {
	lastIn := true
	for window := int64(probeWindow); !d.overBudget(); window *= 2 {
		from, found := max(l.data, d.size-window), false
		err := d.scan(from, d.size, func(p *ogg.Page) bool {
			lastIn, found = slices.Contains(l.serials, p.Serial), true
			return true
		})
		if err != nil {
			return 0, err
		}
		if found || from == l.data {
			break
		}
	}
	if lastIn {
		return d.size, nil
	}
	lo, hi := l.data, d.size
	for hi-lo > probeWindow && !d.overBudget() {
		mid := lo + (hi-lo)/2
		next := hi
		err := d.scan(mid, hi, func(p *ogg.Page) bool {
			if slices.Contains(l.serials, p.Serial) {
				next = p.Offset + int64(p.Size())
			} else {
				next = -1
			}
			return false
		})
		if err != nil {
			return 0, err
		}
		if next >= 0 && next < hi {
			lo = next
		} else {
			hi = mid
		}
	}
	end := d.size
	err := d.scan(lo, d.size, func(p *ogg.Page) bool {
		if slices.Contains(l.serials, p.Serial) {
			return true
		}
		end = p.Offset
		return false
	})
	return end, err
}

// buildIndex finds every link and its length. A file it cannot index is still
// played from start to end.
func (d *Demuxer) buildIndex(l link) error {
	var links []link
	base := int64(0)
	for len(links) < maxLinks {
		start, err := d.startGranule(&l)
		if err != nil {
			if len(links) > 0 && errors.Is(err, core.ErrFormat) {
				// Reading reaches the link and reports it.
				d.index, d.mixed = links, true
				return nil
			}
			return err
		}
		end, err := d.linkEnd(&l)
		if err != nil {
			return err
		}
		last, err := d.lastGranule(&l, end)
		if err != nil {
			return err
		}
		if d.overBudget() {
			return nil
		}
		l.base, l.start, l.end = base, start, end
		l.length = max(0, last-start-l.PreSkip)
		base = min(base+l.length, maxGranule)
		links = append(links, l)
		if end >= d.size {
			d.index, d.indexed = links, true
			return nil
		}
		next, err := d.readLink(end)
		if err != nil {
			if errors.Is(err, core.ErrFormat) || errors.Is(err, errors.ErrUnsupported) {
				// What follows is no link that can be played.
				d.index, d.mixed = links, true
				return nil
			}
			return err
		}
		if next.Channels != links[0].Channels || next.Rate != links[0].Rate || next.Bits != links[0].Bits {
			d.index, d.mixed = links, true
			return nil
		}
		l = next
	}
	return nil
}

// enter makes l, the link of the given number, current and continues reading
// at off.
func (d *Demuxer) enter(number int, l link, off int64) error {
	d.number, d.cur = number, l
	d.asm.MaxPacketBytes = d.opts.Limits.MaxPacketBytes
	d.asm.Reset()
	d.packets, d.frames, d.next = d.packets[:0], d.frames[:0], 0
	d.placed, d.prime, d.done, d.damaged = false, false, nil, false
	d.limit = maxGranule
	d.restart(l.Link)
	return d.reposition(off)
}

// follow moves on to the link that starts at off.
func (d *Demuxer) follow(off int64) error {
	number := d.number + 1
	var l link
	if number < len(d.index) && d.index[number].offset == off {
		l = d.index[number]
	} else {
		var err error
		if l, err = d.readLink(off); err != nil {
			return err
		}
		l.base = d.cur.base
		if d.placed {
			l.base += max(0, min(d.granule, d.limit)-d.cur.start-d.cur.PreSkip)
		}
		l.base = min(l.base, maxGranule)
		l.start = -1
	}
	if l.Channels != d.cur.Channels {
		return d.errorf(errors.ErrUnsupported, off, "a chained link has %d channels after %d", l.Channels, d.cur.Channels)
	}
	if l.Bits != d.cur.Bits {
		return d.errorf(errors.ErrUnsupported, off, "a chained link has %d bits per sample after %d", l.Bits, d.cur.Bits)
	}
	if l.Rate != d.cur.Rate {
		return d.errorf(errors.ErrUnsupported, off, "a chained link is at %d Hz after %d", l.Rate, d.cur.Rate)
	}
	if err := d.codec.Activate(l.Link); err != nil {
		return err
	}
	return d.enter(number, l, l.data)
}

// Next implements core.Demuxer.
func (d *Demuxer) Next(p *core.Packet) error {
	for {
		if d.next < len(d.packets) {
			d.emit(p)
			return nil
		}
		if d.done != nil {
			return d.done
		}
		if err := d.pages.Next(&d.page); err != nil {
			if err == io.EOF {
				d.done = io.EOF
			}
			d.damaged = d.damaged || errors.Is(err, core.ErrFormat)
			return err
		}
		page := &d.page
		if page.BOS && !slices.Contains(d.cur.serials, page.Serial) {
			if err := d.follow(page.Offset); err != nil {
				// Nothing can be played from here on. Damage is reported
				// once, as a Demuxer must; anything else repeats.
				d.done = err
				if errors.Is(err, core.ErrFormat) {
					d.done = io.EOF
				}
				return err
			}
			continue
		}
		if page.Serial != d.cur.serial {
			continue
		}
		lost, err := d.asm.Add(page)
		if err != nil {
			return err
		}
		if lost {
			d.restart(d.cur.Link)
		}
		if err := d.collect(); err != nil {
			d.done = io.EOF
			return err
		}
		// A damaged page is also a missing one: report it once.
		reported := d.damaged
		d.damaged = false
		if lost && !reported {
			return d.errorf(core.ErrFormat, page.Offset, "pages are missing")
		}
	}
}

// collect takes the packets that end on the current page and works out where
// they belong.
func (d *Demuxer) collect() error {
	d.packets, d.frames, d.next = d.packets[:0], d.frames[:0], 0
	total := int64(0)
	bad := -1 // the first malformed packet, whose duration is unknown
	for {
		packet, ok := d.asm.Next()
		if !ok {
			break
		}
		if len(packet) == 0 {
			continue // an empty packet would ask for concealment
		}
		n := d.codec.Duration(packet)
		if n < 0 {
			if bad < 0 {
				bad = len(d.packets)
			}
			n = 0
		}
		d.packets = append(d.packets, packet)
		d.frames = append(d.frames, n)
		total += int64(n)
	}
	granule := min(d.page.Granule, maxGranule)
	if d.prime {
		// The page a seek landed on: its packets are passed over and
		// only say where the next one starts.
		if granule >= 0 {
			d.granule, d.placed, d.prime = granule, true, false
			d.packets, d.frames = d.packets[:0], d.frames[:0]
		}
		return nil
	}
	if len(d.packets) == 0 {
		return nil
	}
	switch {
	case granule < 0:
	case !d.placed:
		if err := d.checkStart(&d.cur.Link, &d.page, total); err != nil {
			d.packets, d.frames = d.packets[:0], d.frames[:0]
			return err
		}
		d.granule, d.placed = max(0, granule-total), true
		switch {
		case d.page.EOS && granule < total:
			d.limit = granule
		case d.id == core.Vorbis:
			// A first granule position short of what the page holds drops
			// that much from the start (Vorbis I A.2).
			d.granule = granule - total
		}
	case granule > d.granule+total:
		// Audio is missing: what the malformed packet held, if there is one,
		// and otherwise what came before the page.
		if bad >= 0 {
			d.frames[bad] = int(min(granule-d.granule-total, 1<<30))
		} else {
			d.granule = granule - total
		}
	case d.page.EOS:
		d.limit = granule // the end of the stream is trimmed
	}
	if !d.placed {
		d.packets, d.frames = d.packets[:0], d.frames[:0]
		return nil
	}
	if d.cur.start < 0 {
		d.cur.start = max(0, d.granule)
	}
	return nil
}

func (d *Demuxer) emit(p *core.Packet) {
	n := int64(d.frames[d.next])
	from := d.granule
	to := max(from, min(from+n, d.limit))
	d.granule = min(from+n, maxGranule)
	// The end of the stream may trim more than one packet (RFC 7845 4.4):
	// those wholly past it stand at the end, not beyond, which would read as
	// missing audio.
	pos := d.cur.base + min(from, d.limit) - d.cur.start - d.cur.PreSkip
	skip, frames := int64(0), to-from
	if d.number > 0 && pos < d.cur.base {
		// A later link's pre-skip must not reach into the one before.
		skip = min(d.cur.base-pos, frames)
		frames -= skip
		pos = d.cur.base
	}
	p.Data, p.Pos, p.Skip, p.Frames = d.packets[d.next], pos, int(skip), int(frames)
	d.next++
}

// SeekTo implements core.Demuxer.
func (d *Demuxer) SeekTo(pos int64) error {
	number, l := 0, d.cur
	switch {
	case len(d.index) > 0:
		for number+1 < len(d.index) && d.index[number+1].base <= pos {
			number++
		}
		l = d.index[number]
	case d.number > 0:
		// Without an index, start again from the first link.
		first, err := d.readLink(d.first)
		if err != nil {
			return err
		}
		if first.start, err = d.startGranule(&first); err != nil {
			return err
		}
		l = first
	}
	if err := d.codec.Activate(l.Link); err != nil {
		return err
	}
	at, found := l.data, false
	if target := pos - l.base; len(d.index) > 0 && target > 0 {
		target = min(target, maxGranule) + l.start + l.PreSkip
		var err error
		if at, found, err = d.search(&l, target); err != nil {
			return err
		}
	}
	if err := d.enter(number, l, at); err != nil {
		return err
	}
	d.prime = found
	return nil
}

// search returns the offset of the last page of the link's stream whose
// granule position is at most target, or of the link's first audio page.
func (d *Demuxer) search(l *link, target int64) (at int64, found bool, err error) {
	at = l.data
	lo, hi := l.data, l.end
	d.read = 0
	for hi-lo > probeWindow && !d.overBudget() {
		mid := lo + (hi-lo)/2
		below := int64(-1)
		err := d.scan(mid, hi, func(p *ogg.Page) bool {
			if p.Serial != l.serial || p.Granule < 0 {
				return true
			}
			if p.Granule <= target {
				below = p.Offset
			}
			return false
		})
		if err != nil {
			return 0, false, err
		}
		if below >= 0 {
			lo, at, found = below+1, below, true
		} else {
			hi = mid
		}
	}
	err = d.scan(lo, l.end, func(p *ogg.Page) bool {
		if p.Serial != l.serial || p.Granule < 0 {
			return true
		}
		if p.Granule > target {
			return false
		}
		at, found = p.Offset, true
		return true
	})
	return at, found, err
}

// Length implements core.Demuxer.
func (d *Demuxer) Length() (frames int64, exact bool) {
	if len(d.index) == 0 {
		return -1, false
	}
	last := &d.index[len(d.index)-1]
	// When a later link cannot be played, the length is not used to cut,
	// so that reading reaches the link and says so.
	return last.base + last.length, d.indexed
}
