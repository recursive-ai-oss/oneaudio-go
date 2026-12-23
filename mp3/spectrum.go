package mp3

import "math"

const (
	granuleLines = 576
	maxBands     = 39 // 13 short bands in 3 windows
)

// bandList is the sequence of scalefactor bands of a granule, in the order of
// its Huffman data: long bands, or short bands three windows each, or for mixed
// blocks some long bands and then short ones.
type bandList struct {
	n       int
	longEnd int // the number of long bands, which come first
	start   [maxBands + 1]int
	window  [maxBands]int // 0 to 2 for short bands, -1 for long ones
}

func (b *bandList) add(width, window int) {
	b.window[b.n] = window
	b.start[b.n+1] = b.start[b.n] + width
	b.n++
}

func (b *bandList) set(h Header, c *channelInfo) {
	ri := h.rateIndex()
	b.n, b.longEnd = 0, 0
	shortFrom := 0
	if c.blockType != 2 {
		for _, w := range sfbWidthsLong[ri] {
			b.add(int(w), -1)
		}
		b.longEnd = b.n
		return
	}
	if c.mixed {
		// ISO/IEC 11172-3 2.4.2.7: the two lowest subbands are long (four at
		// 8 kHz), and the short bands start at band 3.
		n := 6
		if h.Version == MPEG1 {
			n = 8
		}
		for _, w := range sfbWidthsLong[ri][:n] {
			b.add(int(w), -1)
		}
		b.longEnd, shortFrom = n, 3
	}
	for _, w := range sfbWidthsShort[ri][shortFrom:] {
		for win := range 3 {
			b.add(int(w), win)
		}
	}
}

// lsfPartitions is nr_of_sfb of ISO/IEC 13818-3 2.4.3.2 by the range of
// scalefac_compress, then long, short and mixed blocks. The last three rows are
// for the right channel of intensity stereo.
var lsfPartitions = [6][3][4]int{
	{{6, 5, 5, 5}, {9, 9, 9, 9}, {6, 9, 9, 9}},
	{{6, 5, 7, 3}, {9, 9, 12, 6}, {6, 9, 12, 6}},
	{{11, 10, 0, 0}, {18, 18, 0, 0}, {15, 18, 0, 0}},
	{{7, 7, 7, 0}, {12, 12, 12, 0}, {6, 15, 12, 0}},
	{{6, 6, 6, 3}, {12, 9, 9, 6}, {6, 12, 9, 6}},
	{{8, 8, 5, 0}, {15, 12, 9, 0}, {6, 18, 9, 0}},
}

// scalefactors reads part2 into sf, one value for each band of b. For the right
// channel of MPEG-2 intensity stereo it also sets illegal, the position that
// means a band is not intensity coded, or -1 where there is none.
func (d *Decoder) scalefactors(r *bitReader, h Header, gr, ch int, c *channelInfo, b *bandList) {
	sf := &d.sf[ch]
	if h.Version == MPEG1 {
		// ISO/IEC 11172-3 2.4.2.7, scalefac_compress.
		slen1 := [16]int{0, 0, 0, 0, 3, 1, 1, 1, 2, 2, 2, 3, 3, 3, 4, 4}[c.scalefacCompress]
		slen2 := [16]int{0, 1, 2, 3, 0, 1, 2, 3, 1, 2, 3, 1, 2, 3, 2, 3}[c.scalefacCompress]
		if c.blockType == 2 {
			// Long bands of a mixed block and short bands 0 to 5 use slen1;
			// short bands 6 to 11 use slen2.
			first := b.n - 7*3 // short bands 6 to 12
			for i := range b.n {
				switch {
				case i < first:
					sf[i] = uint8(r.read(slen1))
				case i < b.n-3:
					sf[i] = uint8(r.read(slen2))
				default:
					sf[i] = 0
				}
			}
			return
		}
		for group, start := range [4]int{0, 6, 11, 16} {
			if gr == 1 && d.side.scfsi[ch][group] {
				continue // the values of granule 0 stand
			}
			slen := slen1
			if group >= 2 {
				slen = slen2
			}
			for i := start; i < [4]int{6, 11, 16, 21}[group]; i++ {
				sf[i] = uint8(r.read(slen))
			}
		}
		sf[21] = 0
		return
	}

	var slen [4]int
	rng, sfc := 0, c.scalefacCompress
	intensity := ch == 1 && h.Mode == JointStereo && h.ModeExtension&1 != 0
	switch {
	case intensity:
		d.intensityScale = sfc & 1
		switch sfc >>= 1; {
		case sfc < 180:
			rng, slen = 3, [4]int{sfc / 36, sfc % 36 / 6, sfc % 36 % 6, 0}
		case sfc < 244:
			sfc -= 180
			rng, slen = 4, [4]int{sfc % 64 >> 4, sfc % 16 >> 2, sfc % 4, 0}
		default:
			sfc -= 244
			rng, slen = 5, [4]int{sfc / 3, sfc % 3, 0, 0}
		}
	case sfc < 400:
		rng, slen = 0, [4]int{sfc >> 4 / 5, sfc >> 4 % 5, sfc % 16 >> 2, sfc % 4}
	case sfc < 500:
		sfc -= 400
		rng, slen = 1, [4]int{sfc >> 2 / 5, sfc >> 2 % 5, sfc % 4, 0}
	default:
		sfc -= 500
		rng, slen = 2, [4]int{sfc / 3, sfc % 3, 0, 0}
		c.preflag = 1
	}
	kind := 0
	if c.blockType == 2 {
		kind = 1
		if c.mixed {
			kind = 2
		}
	}
	i := 0
	for p, n := range lsfPartitions[rng][kind] {
		for range n {
			if i < b.n {
				sf[i] = uint8(r.read(slen[p]))
				if intensity {
					d.illegal[i] = -1
					if slen[p] > 0 {
						d.illegal[i] = 1<<slen[p] - 1
					}
				}
				i++
			}
		}
	}
	for ; i < b.n; i++ {
		sf[i], d.illegal[i] = 0, -1
	}
}

// huffman decodes part3, which ends at bit end of the main data, and applies
// the gains of ISO/IEC 11172-3 2.4.3.4: it fills d.xr[ch] and returns the number
// of lines before the trailing zeros. b is the granule's list of bands and
// d.sf[ch] their scalefactors.
func (d *Decoder) huffman(r *bitReader, h Header, end int, c *channelInfo, b *bandList, ch int) int {
	xr := &d.xr[ch]
	region1 := b.start[min(c.region0+1, b.n)]
	if c.blockType == 2 {
		// Region 0 covers the lines of the first three short bands, also in a
		// mixed block, whose own band count would reach further for LSF.
		short := &sfbWidthsShort[h.rateIndex()]
		region1 = 3 * int(short[0]+short[1]+short[2])
	}
	region2 := b.start[min(c.region0+c.region1+2, b.n)]
	big := 2 * c.bigValues
	i, band := 0, 0
	for region, limit := range [3]int{region1, region2, granuleLines} {
		limit = min(limit, big)
		t := &bigTables[c.tableSelect[region]]
		if t.table == nil {
			if i < limit {
				clear(xr[i:limit])
				i = limit
			}
			continue
		}
		// One band at a time, as far as the region goes; bands are of even
		// width, so pairs do not cross them.
		for i < limit {
			for band < b.n-1 && b.start[band+1] <= i {
				band++
			}
			stop := limit
			if e := b.start[band+1]; e > i && e < stop {
				stop = e
			}
			n := (stop - i + 1) &^ 1
			t.pairs(r, xr[i:i+n], d.gain(c, b, ch, band))
			i += n
		}
	}
	// count1: quadruples until the bits of the granule are used up.
	bigEnd := i
	quad := countTables[c.count1Table]
	for r.pos < end && i+4 <= granuleLines {
		quad.four(r, (*[4]float32)(xr[i:]))
		if r.pos > end {
			break // stuffing that looked like a code
		}
		i += 4
	}
	for i > 0 && xr[i-1] == 0 {
		i--
	}
	clear(xr[i:])
	// The quadruples cross bands, so their gains come afterwards.
	for k := bigEnd; k < i; {
		for band < b.n-1 && b.start[band+1] <= k {
			band++
		}
		stop := i
		if e := b.start[band+1]; e > k && e < stop {
			stop = e
		}
		gain := d.gain(c, b, ch, band)
		for ; k < stop; k++ {
			xr[k] *= gain
		}
	}
	return i
}

var (
	// pow43 is n^(4/3), for every magnitude the Huffman data can give and on
	// to a power of two.
	pow43 [1 << 14]float32
	// quarterPowers holds 2^(e/4) at e+400, for every exponent the gains of
	// ISO/IEC 11172-3 2.4.3.4 and 13818-3 can add up to.
	quarterPowers [512]float32
)

func init() {
	for i := range pow43 {
		pow43[i] = float32(math.Pow(float64(i), 4.0/3))
	}
	for i := range quarterPowers {
		quarterPowers[i] = float32(math.Pow(2, float64(i-400)/4))
	}
}

// gain is what the lines of a band are multiplied by after the power law.
func (d *Decoder) gain(c *channelInfo, b *bandList, ch, band int) float32 {
	// The exponent in quarter powers of two.
	e := c.globalGain - 210
	s := int(d.sf[ch][band])
	if w := b.window[band]; w >= 0 {
		e -= 8 * c.subblockGain[w]
	} else if c.preflag != 0 {
		s += int(pretab[band])
	}
	e -= s << (1 + c.scalefacScale)
	return quarterPowers[(e+400)&511]
}

// stereo turns mid/side and intensity coded lines into left and right, ISO/IEC
// 11172-3 2.4.3.4 and 13818-3 2.4.3.2. b and the scalefactors are those of the
// right channel.
func (d *Decoder) stereo(h Header, b *bandList) {
	ms := h.ModeExtension&2 != 0
	left, right := &d.xr[0], &d.xr[1]
	midSide := func(from, to int) {
		if !ms {
			return
		}
		for i := from; i < to; i++ {
			m, s := left[i], right[i]
			left[i], right[i] = (m+s)*math.Sqrt2/2, (m-s)*math.Sqrt2/2
		}
	}
	if h.ModeExtension&1 == 0 {
		midSide(0, max(d.lines[0], d.lines[1]))
		return
	}

	// Intensity stereo covers the bands above the last one in which the right
	// channel holds anything, found per window for short blocks.
	last := [3]int{-1, -1, -1} // by window; long bands count for all
	lastLong := -1
	for band := range b.n {
		zero := true
		for i := b.start[band]; i < b.start[band+1]; i++ {
			if d.xr[1][i] != 0 {
				zero = false
				break
			}
		}
		if zero {
			continue
		}
		if w := b.window[band]; w >= 0 {
			last[w] = band
			lastLong = b.longEnd
		} else {
			lastLong = band
		}
	}
	for band := range b.n {
		from, to := b.start[band], b.start[band+1]
		w := b.window[band]
		if w < 0 && band <= lastLong || w >= 0 && band <= last[w] {
			midSide(from, to)
			continue
		}
		// The top band has no scalefactor of its own: it takes the position of
		// the band below.
		src := band
		if w < 0 && band == 21 {
			src = 20
		} else if w >= 0 && band >= b.n-3 {
			src = band - 3
		}
		pos := int(d.sf[1][src])
		var kl, kr float32
		if h.Version == MPEG1 {
			if pos >= 7 {
				midSide(from, to)
				continue
			}
			s, co := math.Sincos(float64(pos) * math.Pi / 12)
			kl, kr = float32(s/(s+co)), float32(co/(s+co))
		} else {
			if pos == d.illegal[src] {
				midSide(from, to)
				continue
			}
			kl, kr = 1, 1
			k := float32(math.Pow(2, -float64((pos+1)/2)*float64(1+d.intensityScale)/4))
			if pos&1 != 0 {
				kl = k
			} else {
				kr = k
			}
		}
		for i := from; i < to; i++ {
			v := left[i]
			left[i], right[i] = v*kl, v*kr
		}
	}
}

// reorder puts the lines of short blocks, which come band by band and window by
// window, into subband order with the three windows interleaved.
func (d *Decoder) reorder(b *bandList, xr *[granuleLines]float32) {
	if b.longEnd == b.n {
		return
	}
	first := b.start[b.longEnd]
	for band := b.longEnd; band < b.n; band += 3 {
		from, width := b.start[band], b.start[band+1]-b.start[band]
		// The band's lines within one window start at from/3.
		for w := range 3 {
			for i := range width {
				d.tmp[from+3*i+w] = xr[from+w*width+i]
			}
		}
	}
	copy(xr[first:], d.tmp[first:])
}
