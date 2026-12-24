package aac

// The syntax of SBR data (ISO/IEC 14496-3, 4.4.2.8) and of the parametric
// stereo data it carries (8.6.4). Parsing fills an sbrFrame and changes
// nothing that processing uses, so that a payload can be parsed before the
// frame it applies to is made.

const (
	maxEnvelopes   = 5
	maxBandsSBR    = 48 // QMF bands above the crossover
	maxNoiseBands  = 5
	maxSBRBytes    = 15 + 255 - 1 // the most a fill element holds
	timeSlots      = 16
	psExtensionID  = 2
	sbrExtension   = 13
	sbrExtensionCR = 14
)

// huffTree is a Huffman code as a binary tree: a child below zero is a leaf
// holding the value less 64.
type huffTree [][2]int8

func (t huffTree) decode(r *bitReader) int {
	i := 0
	for i >= 0 {
		i = int(t[i][r.read(1)])
	}
	return i + 64
}

type sbrHeader struct {
	ampRes, startFreq, stopFreq, xover       int
	freqScale, alterScale, noiseBands        int
	limiterBands, limiterGains, interpolFreq int
	smoothing                                int
}

// sameBands reports whether two headers give the same frequency tables.
func (h *sbrHeader) sameBands(o *sbrHeader) bool {
	return h.startFreq == o.startFreq && h.stopFreq == o.stopFreq && h.xover == o.xover &&
		h.freqScale == o.freqScale && h.alterScale == o.alterScale && h.noiseBands == o.noiseBands
}

const (
	fixFix = iota
	fixVar
	varFix
	varVar
)

// sbrGrid is the time and frequency grid of one channel. Borders are in time
// slots.
type sbrGrid struct {
	fixed        bool // of the FIXFIX class
	nEnv, nNoise int
	borders      [maxEnvelopes + 1]int
	freqRes      [maxEnvelopes]int // 1 for the high resolution table
	transient    int               // the envelope a transient starts, or -1
	noiseBorders [3]int
}

const (
	uncoupled = iota
	couplingLevel
	couplingBalance
)

// sbrData is what a payload says about one channel, still delta coded.
type sbrData struct {
	grid      sbrGrid
	envTime   [maxEnvelopes]bool // delta coded in time rather than frequency
	noiseTime [2]bool
	invf      [maxNoiseBands]int
	ampRes    int
	coupling  int
	env       [maxEnvelopes * maxBandsSBR]float32
	noise     [2 * maxNoiseBands]float32
	harmonics [maxBandsSBR]bool
}

// psHeader is the configuration of the parametric stereo data, which carries
// over from one frame to the next.
type psHeader struct {
	enableIID, enableICC, enableExt bool
	iidMode, iccMode                int // 0, 1, 2: 10, 20 and 34 parameters
	fine                            bool
}

const maxPSEnvelopes = 5

type psData struct {
	psHeader
	varBorders bool
	nEnv       int
	borders    [maxPSEnvelopes + 1]int // in QMF slots
	iid, icc   [maxPSEnvelopes][34]int8
	iidTime    [maxPSEnvelopes]bool
	iccTime    [maxPSEnvelopes]bool
}

// sbrFrame is the parsed payload of one core frame.
type sbrFrame struct {
	present   bool // there was a payload
	hasHeader bool
	badHeader bool // the header gives no usable frequency tables
	hasData   bool // data was parsed against a header
	ok        bool // and was sound
	lost      bool // the header in use turned out not to be the data's
	hasPS     bool
	header    sbrHeader
	bands     bandTables
	pair      bool
	ch        [2]sbrData
	ps        psData
}

// sbrParser is what parsing carries from payload to payload.
type sbrParser struct {
	haveHeader bool
	seen       bool // there has been a payload
	leading    bool // and the first one had a header
	header     sbrHeader
	bands      bandTables
	ps         psHeader
	unfit      int // payloads in a row that do not fit the header
}

// maxUnfit is how many payloads in a row may fail to parse before the header
// they are read against is given up. One or two are damage, to be concealed;
// more mean that the header is not theirs, as where two streams are joined and
// the second has yet to send its own. Keeping it would conceal from then on,
// with the core cut off at the old crossover, and would now and then take for
// sound what happens to parse.
const maxUnfit = 3

// assumeStart is for a parser whose first payload will not be the stream's
// first: the stream is taken to begin with a header, as encoders make them.
func (p *sbrParser) assumeStart() { p.seen, p.leading = true, true }

// keepsHeader reports whether there is a header that seek will keep.
func (p *sbrParser) keepsHeader() bool { return p.haveHeader && p.leading }

// seek readies the parser for payloads out of order. A stream that began with
// a header keeps the last one, so that a seek into a stream that sends it
// rarely does not lose the high band. A stream that began without one must
// wait for one again, as a linear decode of its beginning does.
func (p *sbrParser) seek() {
	if !p.leading {
		p.haveHeader = false
	}
	p.unfit = 0
}

// parse reads the payload of a fill element, extension type included, into f.
// rate is the output rate and pair says that the payload follows a channel pair
// element.
func (p *sbrParser) parse(f *sbrFrame, payload []byte, rate int, pair bool) {
	*f = sbrFrame{present: true, pair: pair}
	r := bitReader{data: payload}
	if r.read(4) == sbrExtensionCR {
		r.skip(10) // the checksum is not verified
	}
	hasHeader := r.bit()
	if !p.seen {
		p.seen, p.leading = true, hasHeader
	}
	if hasHeader {
		h := readSBRHeader(&r)
		if !p.haveHeader || !h.sameBands(&p.header) {
			if r.overrun() || !p.bands.build(&h, rate) {
				p.haveHeader = false
				f.badHeader = true
				return
			}
		}
		p.header, p.haveHeader = h, true
		f.hasHeader = true
	}
	if !p.haveHeader {
		return
	}
	f.header, f.bands = p.header, p.bands
	f.hasData = true
	if pair {
		f.ok = p.pairElement(f, &r)
	} else {
		f.ok = p.singleElement(f, &r)
	}
	// The data must end in the last byte of the payload.
	f.ok = f.ok && (r.pos+7)&^7 == 8*len(payload)
	if f.ok || f.hasHeader {
		p.unfit = 0
	} else if p.unfit++; p.unfit >= maxUnfit {
		p.haveHeader, f.lost, p.unfit = false, true, 0
	}
}

func readSBRHeader(r *bitReader) sbrHeader {
	h := sbrHeader{
		ampRes:    r.read(1),
		startFreq: r.read(4),
		stopFreq:  r.read(4),
		xover:     r.read(3),
		freqScale: 2, alterScale: 1, noiseBands: 2,
		limiterBands: 2, limiterGains: 2, interpolFreq: 1, smoothing: 1,
	}
	r.skip(2)
	extra1, extra2 := r.bit(), r.bit()
	if extra1 {
		h.freqScale, h.alterScale, h.noiseBands = r.read(2), r.read(1), r.read(2)
	}
	if extra2 {
		h.limiterBands, h.limiterGains = r.read(2), r.read(2)
		h.interpolFreq, h.smoothing = r.read(1), r.read(1)
	}
	return h
}

func (p *sbrParser) singleElement(f *sbrFrame, r *bitReader) bool {
	d := &f.ch[0]
	if r.bit() {
		r.skip(4) // reserved
	}
	if !d.grid.read(r) {
		return false
	}
	p.directions(d, r)
	p.filterModes(d, r)
	if !p.envelope(d, r) {
		return false
	}
	p.noiseFloor(d, r)
	p.harmonics(d, r)
	return p.extended(f, r, true)
}

func (p *sbrParser) pairElement(f *sbrFrame, r *bitReader) bool {
	left, right := &f.ch[0], &f.ch[1]
	if r.bit() {
		r.skip(8) // reserved
	}
	if r.bit() {
		left.coupling, right.coupling = couplingLevel, couplingBalance
	}
	if !left.grid.read(r) {
		return false
	}
	if left.coupling != uncoupled {
		right.grid = left.grid
	} else if !right.grid.read(r) {
		return false
	}
	p.directions(left, r)
	p.directions(right, r)
	p.filterModes(left, r)
	if left.coupling != uncoupled {
		right.invf = left.invf
		if !p.envelope(left, r) {
			return false
		}
		p.noiseFloor(left, r)
		if !p.envelope(right, r) {
			return false
		}
	} else {
		p.filterModes(right, r)
		if !p.envelope(left, r) || !p.envelope(right, r) {
			return false
		}
		p.noiseFloor(left, r)
	}
	p.noiseFloor(right, r)
	p.harmonics(left, r)
	p.harmonics(right, r)
	return p.extended(f, r, false)
}

// read reads sbr_grid and checks it.
func (g *sbrGrid) read(r *bitReader) bool {
	class := r.read(2)
	g.fixed = class == fixFix
	n := 0
	switch class {
	case fixFix:
		g.nEnv = 1 << r.read(2)
		res := r.read(1)
		if g.nEnv > maxEnvelopes {
			return false
		}
		for i := range g.nEnv {
			g.freqRes[i] = res
		}
		for i := range g.nEnv + 1 {
			g.borders[i] = i * timeSlots / g.nEnv
		}
		g.transient = -1
		g.nNoise = min(g.nEnv, 2)
		g.noiseBorders = [3]int{0, timeSlots / g.nNoise, timeSlots}
	case fixVar:
		border := r.read(2) + timeSlots
		n = r.read(2)
		g.nEnv = n + 1
		g.borders[0] = 0
		g.borders[g.nEnv] = border
		for k := range n {
			border -= 2*r.read(2) + 2
			g.borders[g.nEnv-1-k] = border
		}
		p := r.read(pointerBits(n))
		if p > n+1 {
			return false
		}
		g.transient = -1
		if p != 0 {
			g.transient = n + 2 - p
		}
		for k := n; k >= 0; k-- {
			g.freqRes[k] = r.read(1)
		}
		if p <= 1 {
			g.noiseBorders[1] = g.borders[n]
		} else {
			g.noiseBorders[1] = g.borders[g.transient]
		}
	case varFix:
		border := r.read(2)
		n = r.read(2)
		g.nEnv = n + 1
		g.borders[0] = border
		for k := 1; k <= n; k++ {
			border += 2*r.read(2) + 2
			g.borders[k] = border
		}
		g.borders[g.nEnv] = timeSlots
		p := r.read(pointerBits(n))
		if p > n+1 {
			return false
		}
		g.transient = -1
		if p > 1 {
			g.transient = p - 1
		}
		for k := range g.nEnv {
			g.freqRes[k] = r.read(1)
		}
		switch p {
		case 0:
			g.noiseBorders[1] = g.borders[1]
		case 1:
			g.noiseBorders[1] = g.borders[n]
		default:
			g.noiseBorders[1] = g.borders[g.transient]
		}
	default:
		left := r.read(2)
		right := r.read(2) + timeSlots
		nl, nr := r.read(2), r.read(2)
		g.nEnv = nl + nr + 1
		if g.nEnv > maxEnvelopes {
			return false
		}
		g.borders[0] = left
		for k, border := 1, left; k <= nl; k++ {
			border += 2*r.read(2) + 2
			g.borders[k] = border
		}
		g.borders[g.nEnv] = right
		for k, border := 0, right; k < nr; k++ {
			border -= 2*r.read(2) + 2
			g.borders[g.nEnv-1-k] = border
		}
		p := r.read(pointerBits(nl + nr))
		if p > nl+nr+1 {
			return false
		}
		g.transient = -1
		if p != 0 {
			g.transient = g.nEnv + 1 - p
		}
		for k := range g.nEnv {
			g.freqRes[k] = r.read(1)
		}
		g.noiseBorders[0] = left
		switch {
		case g.nEnv == 1:
			g.noiseBorders[1] = right
		case p <= 1:
			g.noiseBorders[1] = g.borders[g.nEnv-1]
			g.noiseBorders[2] = right
		default:
			g.noiseBorders[1] = g.borders[g.transient]
			g.noiseBorders[2] = right
		}
	}
	g.nNoise = min(g.nEnv, 2)
	if class == fixVar || class == varFix {
		g.noiseBorders[0] = g.borders[0]
		g.noiseBorders[g.nNoise] = g.borders[g.nEnv]
	}
	return g.check()
}

// pointerBits is the width of bs_pointer, ceil(log2(n+2)).
func pointerBits(n int) int {
	bits := 0
	for 1<<bits < n+2 {
		bits++
	}
	return bits
}

func (g *sbrGrid) check() bool {
	first, last := g.borders[0], g.borders[g.nEnv]
	if first < 0 || first > 3 || last < timeSlots || last > timeSlots+3 || g.transient > g.nEnv {
		return false
	}
	for i := range g.nEnv {
		if g.borders[i] >= g.borders[i+1] {
			return false
		}
	}
	if g.noiseBorders[0] != first || g.noiseBorders[g.nNoise] != last {
		return false
	}
	for i := range g.nNoise {
		start := g.noiseBorders[i]
		if start >= g.noiseBorders[i+1] {
			return false
		}
		found := false
		for _, b := range g.borders[:g.nEnv] {
			found = found || b == start
		}
		if !found {
			return false
		}
	}
	return true
}

func (p *sbrParser) directions(d *sbrData, r *bitReader) {
	for i := range d.grid.nEnv {
		d.envTime[i] = r.bit()
	}
	for i := range d.grid.nNoise {
		d.noiseTime[i] = r.bit()
	}
}

func (p *sbrParser) filterModes(d *sbrData, r *bitReader) {
	for i := range p.bands.nNoise {
		d.invf[i] = r.read(2)
	}
}

// envelope reads sbr_envelope.
func (p *sbrParser) envelope(d *sbrData, r *bitReader) bool {
	d.ampRes = p.header.ampRes
	if d.grid.nEnv == 1 && d.grid.fixed {
		d.ampRes = 0
	}
	var freq, time huffTree
	startBits, scale := 7-d.ampRes, 1
	switch {
	case d.coupling == couplingBalance && d.ampRes == 0:
		freq, time = envBalance15F, envBalance15T
	case d.coupling == couplingBalance:
		freq, time = envBalance30F, envBalance30T
	case d.ampRes == 0:
		freq, time = envLevel15F, envLevel15T
	default:
		freq, time = envLevel30F, envLevel30T
	}
	if d.coupling == couplingBalance {
		startBits, scale = startBits-1, 2
	}
	values := d.env[:]
	for e := range d.grid.nEnv {
		n := p.bands.n(d.grid.freqRes[e])
		if n > len(values) {
			return false
		}
		i := 0
		if !d.envTime[e] {
			values[0] = float32(r.read(startBits) * scale)
			i = 1
		}
		tree := freq
		if d.envTime[e] {
			tree = time
		}
		for ; i < n; i++ {
			values[i] = float32(tree.decode(r) * scale)
		}
		values = values[n:]
	}
	return true
}

func (p *sbrParser) noiseFloor(d *sbrData, r *bitReader) {
	time, freq, scale := noiseLevelT, envLevel30F, 1
	if d.coupling == couplingBalance {
		time, freq, scale = noiseBalanceT, envBalance30F, 2
	}
	n := p.bands.nNoise
	for e := range d.grid.nNoise {
		values := d.noise[e*n:][:n]
		i, tree := 0, time
		if !d.noiseTime[e] {
			values[0] = float32(r.read(5) * scale)
			i, tree = 1, freq
		}
		for ; i < n; i++ {
			values[i] = float32(tree.decode(r) * scale)
		}
	}
}

func (p *sbrParser) harmonics(d *sbrData, r *bitReader) {
	if !r.bit() {
		return
	}
	for i := range p.bands.nHi {
		d.harmonics[i] = r.bit()
	}
}

// extended reads bs_extended_data, which carries parametric stereo.
func (p *sbrParser) extended(f *sbrFrame, r *bitReader, single bool) bool {
	if !r.bit() {
		return true
	}
	n := r.read(4)
	if n == 15 {
		n += r.read(8)
	}
	left := 8 * n
	for left > 7 && !r.overrun() {
		id := r.read(2)
		left -= 2
		if id == psExtensionID && single && !f.hasPS {
			start := r.pos
			p.parametric(f, r)
			left -= r.pos - start
			continue
		}
		// Other extensions have no length of their own: the rest is theirs.
		r.skip(left &^ 7)
		left &= 7
	}
	if left < 0 {
		return false
	}
	r.skip(left)
	return !r.overrun()
}

// parametric reads ps_data.
func (p *sbrParser) parametric(f *sbrFrame, r *bitReader) {
	d := &f.ps
	h := &p.ps
	if r.bit() {
		if h.enableIID = r.bit(); h.enableIID {
			h.iidMode = r.read(3)
			h.fine = h.iidMode > 2
			if h.fine {
				h.iidMode -= 3
			}
		}
		if h.enableICC = r.bit(); h.enableICC {
			if h.iccMode = r.read(3); h.iccMode > 2 {
				h.iccMode -= 3
			}
		}
		h.enableExt = r.bit()
	}
	d.psHeader = *h
	d.varBorders = r.bit()
	if d.varBorders {
		d.nEnv = 1 + r.read(2)
		for e := 1; e <= d.nEnv; e++ {
			d.borders[e] = r.read(5) + 1
		}
	} else {
		d.nEnv = [4]int{0, 1, 2, 4}[r.read(2)]
	}
	if h.iidMode > 2 || h.iccMode > 2 {
		return // a reserved mode: the parameters cannot be read
	}
	bins := [3]int{10, 20, 34}
	if h.enableIID {
		for e := range d.nEnv {
			d.iidTime[e] = r.bit()
			tree := psIIDFreq
			switch {
			case d.iidTime[e] && h.fine:
				tree = psIIDFineTime
			case d.iidTime[e]:
				tree = psIIDTime
			case h.fine:
				tree = psIIDFineFreq
			}
			for i := range bins[h.iidMode] {
				d.iid[e][i] = int8(tree.decode(r))
			}
		}
	}
	if h.enableICC {
		for e := range d.nEnv {
			d.iccTime[e] = r.bit()
			tree := psICCFreq
			if d.iccTime[e] {
				tree = psICCTime
			}
			for i := range bins[h.iccMode] {
				d.icc[e][i] = int8(tree.decode(r))
			}
		}
	}
	// The extension holds the phase parameters, which the baseline decoder
	// leaves out.
	if h.enableExt {
		n := r.read(4)
		if n == 15 {
			n += r.read(8)
		}
		r.skip(8 * n)
	}
	f.hasPS = !r.overrun()
}
