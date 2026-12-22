package aac

// The frequency band tables of SBR, derived from the header and the output
// sampling rate (TS 26.410; ISO/IEC 14496-3, 4.6.18.3).

import (
	"math"
	"slices"
)

// bandTables hold QMF band numbers: each table is the lower edges of its bands
// followed by the upper edge of the last.
type bandTables struct {
	master            [maxBandsSBR + 1]int
	high              [maxBandsSBR + 1]int
	low               [maxBandsSBR/2 + 1]int
	noiseEdges        [maxNoiseBands + 1]int
	nMaster, nHi, nLo int
	nNoise            int
}

// n is the number of bands of the high (res 1) or low resolution table.
func (t *bandTables) n(res int) int {
	if res != 0 {
		return t.nHi
	}
	return t.nLo
}

func (t *bandTables) table(res int) []int {
	if res != 0 {
		return t.high[:t.nHi+1]
	}
	return t.low[:t.nLo+1]
}

// crossover and top are the first band SBR makes and the band after the last.
func (t *bandTables) crossover() int { return t.high[0] }
func (t *bandTables) top() int       { return t.high[t.nHi] }

// startBand is k0 for a start frequency index, or 0 if unknown.
func startBand(rate, index int) int {
	switch rate {
	case 16000:
		return startBands16[index]
	case 22050:
		return startBands22[index]
	case 24000:
		return startBands24[index]
	case 32000:
		return startBands32[index]
	case 44100:
		return startBands44[index]
	case 48000:
		return startBands48[index]
	}
	// TS 26.410 has no rows for the higher output rates. These are the values
	// with which the conformance streams of ISO/IEC 14496-26, which all use
	// one start frequency index, decode to their reference output.
	if index == highRateStartIndex {
		switch rate {
		case 64000:
			return 16
		case 88200, 96000:
			return 14
		}
	}
	return 0
}

// highestStop is where the stop frequency table begins, or 0 if unknown.
func highestStop(rate int) int {
	switch rate {
	case 16000:
		return 48
	case 22050:
		return 35
	case 24000, 32000:
		return 32
	case 44100:
		return 23
	case 48000:
		return 21
	case 64000, 88200, 96000:
		// The band of 10 kHz, as the conformance streams confirm; the rows
		// above are that of 6 or 8 kHz.
		return (1280000 + rate/2) / rate
	}
	return 0
}

// octaves is log2(b/a).
func octaves(a, b int) float32 { return float32(math.Log2(float64(b) / float64(a))) }

// geometric splits the range from start to stop into len(widths) bands of equal
// ratio, giving each band's width, and sorts them.
func geometric(widths []int, start, stop int) {
	factor := float32(math.Pow(float64(float32(stop)*(1/float32(start))), float64(1/float32(len(widths)))))
	exact, previous := float32(start), start
	for i := range widths {
		exact *= factor
		current := int(exact + 0.5)
		widths[i] = current - previous
		previous = current
	}
	slices.Sort(widths)
}

// accumulate writes the edges of bands of the given widths, from start.
func accumulate(edges []int, start int, widths []int) {
	edges[0] = start
	for i, w := range widths {
		edges[i+1] = edges[i] + w
	}
}

// build derives the tables, and reports whether the header allows any.
func (t *bandTables) build(h *sbrHeader, rate int) bool {
	*t = bandTables{}
	if !t.buildMaster(h, rate) || h.xover > t.nMaster {
		return false
	}
	t.nHi = t.nMaster - h.xover
	copy(t.high[:], t.master[h.xover:t.nMaster+1])
	t.nLo = (t.nHi + 1) / 2
	if t.nLo <= 0 || t.nLo > maxBandsSBR/2 {
		return false
	}
	t.low[0] = t.high[0]
	for i := 1; i <= t.nLo; i++ {
		t.low[i] = t.high[2*i-t.nHi&1]
	}
	kx, k2 := t.high[0], t.top()
	if t.low[0] > analysisBands || t.low[0] >= t.low[t.nLo] {
		return false
	}
	t.nNoise = 1
	if h.noiseBands != 0 {
		t.nNoise = max(int(octaves(kx, k2)*float32(h.noiseBands)+0.5), 1)
	}
	if t.nNoise > maxNoiseBands {
		return false
	}
	// The noise bands take the low resolution bands in near equal numbers.
	at, left := 0, t.nLo
	for i := range t.nNoise + 1 {
		if i > 0 {
			step := left / (t.nNoise + 1 - i)
			left -= step
			at += step
		}
		t.noiseEdges[i] = t.low[at]
	}
	return true
}

func (t *bandTables) buildMaster(h *sbrHeader, rate int) bool {
	k0 := startBand(rate, h.startFreq)
	if k0 <= 0 {
		return false
	}
	var k2 int
	switch h.stopFreq {
	case 14:
		k2 = 2 * k0
	case 15:
		k2 = 3 * k0
	default:
		k1 := highestStop(rate)
		if k1 == 0 {
			return false
		}
		var widths, edges [14]int
		geometric(widths[:13], k1, synthesisBands)
		accumulate(edges[:], k1, widths[:13])
		k2 = edges[h.stopFreq]
	}
	k2 = min(k2, synthesisBands)
	limit := maxBandsSBR
	switch {
	case rate == 44100:
		limit = 35
	case rate >= 48000:
		limit = 32
	}
	if k2 <= k0 || k2-k0 > limit {
		return false
	}

	var widths [2 * synthesisBands]int
	if h.freqScale == 0 {
		dk, n := 1, (k2-k0)&^1
		if h.alterScale != 0 {
			dk, n = 2, ((k2-k0)/2+1)&^1
		}
		if n < 1 || n > maxBandsSBR {
			return false
		}
		w := widths[:n]
		for i := range w {
			w[i] = dk
		}
		rest := k2 - (k0 + n*dk)
		for i := 0; rest < 0 && i < n; i, rest = i+1, rest+1 {
			w[i]--
		}
		for i := n - 1; rest > 0 && i >= 0; i, rest = i-1, rest-1 {
			w[i]++
		}
		t.nMaster = n
		accumulate(t.master[:], k0, w)
		return true
	}

	perOctave := [4]float32{0, 12, 10, 8}[h.freqScale]
	count := func(start, stop int, warp bool) int {
		n := 0.5 * octaves(start, stop) * perOctave
		if warp {
			n *= 25200.0 / 32768.0
		}
		return 2 * int(n+0.5)
	}
	k1, two := k2, 1000*k2 > 2245*k0
	if two {
		k1 = 2 * k0
	}
	n0 := count(k0, k1, false)
	n1 := 0
	if two {
		if n1 = count(k1, k2, h.alterScale != 0); n1 < 1 {
			return false
		}
	}
	if n0 < 1 || n0+n1 > maxBandsSBR {
		return false
	}
	w0 := widths[:n0]
	geometric(w0, k0, k1)
	if w0[0] <= 0 {
		return false
	}
	t.nMaster = n0 + n1
	accumulate(t.master[:n0+1], k0, w0)
	if two {
		w1 := widths[n0 : n0+n1]
		geometric(w1, k1, k2)
		// The upper region's bands are no narrower than the lower's.
		if last := w0[n0-1]; last > w1[0] {
			change := min(last-w1[0], (w1[n1-1]-w1[0])/2)
			w1[0] += change
			w1[n1-1] -= change
			slices.Sort(w1)
		}
		accumulate(t.master[n0:], k1, w1)
	}
	// Bands must not be empty for what follows.
	for i := range t.nMaster {
		if t.master[i+1] <= t.master[i] {
			return false
		}
	}
	return true
}

const (
	maxPatches  = 6
	maxLimiters = maxBandsSBR/2 + maxPatches
)

// patch is a run of low bands copied up to make high bands.
type patch struct{ source, target, n int }

type patching struct {
	n       int
	patches [maxPatches + 1]patch
	// The limiter's bands, as offsets from the crossover.
	nLimiter int
	limiter  [maxLimiters + 1]int
}

// nearest returns the master table entry at or above goal (up), or at or below.
func (t *bandTables) nearest(goal int, up bool) int {
	m := t.master[:t.nMaster+1]
	i, found := slices.BinarySearch(m, goal)
	switch {
	case found:
		return goal
	case i == 0:
		return m[0]
	case i == len(m) || !up:
		return m[i-1]
	}
	return m[i]
}

// build lays out the patches (TS 26.410; ISO/IEC 14496-3, 4.6.18.6.3) and the
// limiter bands (4.6.18.7.3).
func (p *patching) build(t *bandTables, h *sbrHeader, rate int) bool {
	*p = patching{}
	lsb, kx, usb := t.master[0], t.crossover(), t.top()
	if lsb < 5 {
		return false
	}
	var goal int
	switch {
	case rate == 44100:
		goal = 46
	case rate == 48000:
		goal = 43
	case rate <= 32000:
		goal = 64
	default:
		goal = highRateGoalBand(rate)
	}
	goal = t.nearest(goal, true)
	if goal > usb || usb-goal < 4 {
		goal = usb
	}
	source, target, n := 1+kx-lsb, kx, 0
	for range 4 * maxPatches {
		if target >= usb {
			break
		}
		if n > maxPatches {
			return false
		}
		width := goal - target
		if width >= lsb-source {
			distance := (target - source) &^ 1
			width = lsb - (target - distance)
			width = t.nearest(target+width, false) - target
		}
		distance := (width + target - lsb + 1) &^ 1
		if width > 0 {
			p.patches[n] = patch{source: target - distance, target: target, n: width}
			target += width
			n++
		}
		source = 1
		if d := target - goal; d > -3 && d < 3 {
			goal = usb
		}
	}
	if target < usb || n == 0 {
		return false
	}
	if n > 1 && p.patches[n-1].n < 3 {
		n--
	}
	if n > maxPatches {
		return false
	}
	p.n = n
	for i := range n {
		q := p.patches[i]
		if q.source < 0 || q.source+q.n > kx || q.target+q.n > synthesisBands {
			return false
		}
	}
	return p.limiterBands(t, h.limiterBands)
}

func (p *patching) limiterBands(t *bandTables, choice int) bool {
	lsb, usb := t.low[0], t.low[t.nLo]
	if choice == 0 {
		p.limiter[0], p.limiter[1], p.nLimiter = 0, usb-lsb, 1
		return true
	}
	perOctave := [4]float32{1, 1.2, 2, 3}[choice]
	var borders [maxPatches + 1]int
	for i := range p.n {
		borders[i] = p.patches[i].target - lsb
	}
	borders[p.n] = usb - lsb
	var work [maxBandsSBR/2 + maxPatches + 1]int
	for k := range t.nLo + 1 {
		work[k] = t.low[k] - lsb
	}
	for k := 1; k < p.n; k++ {
		work[t.nLo+k] = borders[k]
	}
	last := t.nLo + p.n - 1
	bands := last
	all := work[:last+1]
	slices.Sort(all)
	isBorder := func(v int) bool { return slices.Contains(borders[:p.n+1], v) }
	// Bands too narrow are merged, keeping the patch borders. A dropped edge
	// becomes one above all others, to be sorted out of the way.
	for lo, hi := 0, 1; hi <= last; hi++ {
		if octaves(all[lo]+lsb, all[hi]+lsb)*perOctave < 0.49 {
			switch {
			case all[hi] == all[lo] || !isBorder(all[hi]):
				all[hi] = usb
				bands--
				continue
			case !isBorder(all[lo]):
				all[lo] = usb
				bands--
			}
		}
		lo = hi
	}
	slices.Sort(all)
	if bands <= 0 || bands > maxLimiters {
		return false
	}
	p.nLimiter = bands
	copy(p.limiter[:], all[:bands+1])
	return true
}

// The only start frequency index known above 48 kHz.
const highRateStartIndex = 9

// highRateGoalBand is the band of 16 kHz, where the patches aim above 48 kHz,
// as the rows of TS 26.410 for 44.1 and 48 kHz do.
func highRateGoalBand(rate int) int { return (4096000 + rate) / (2 * rate) }
