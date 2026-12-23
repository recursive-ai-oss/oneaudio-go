package opus

// The CELT band energies and bit allocation (RFC 6716 4.3.2 and 4.3.3).

// bandInts holds one integer per band.
type bandInts [celtBands]int

// bandEnergy holds a log energy per band and channel, channel by channel.
type bandEnergy [2 * celtBands]float32

// coarseEnergy decodes the coarse energy envelope (RFC 6716 4.3.2.1).
func coarseEnergy(d *rangeDecoder, e *bandEnergy, start, end, intra, channels, lm int) {
	model := &celtProbModel[lm][intra]
	var coef, beta float32 = celtPredCoef[lm], celtBetaCoef[lm]
	if intra != 0 {
		coef, beta = 0, 4915.0/32768
	}
	var prev [2]float32
	budget := len(d.buf) * 8
	for i := start; i < end; i++ {
		for c := range channels {
			var qi int
			switch left := budget - d.tell(); {
			case left >= 15:
				pi := 2 * min(i, 20)
				qi = d.laplace(uint32(model[pi])<<7, int(model[pi+1])<<6)
			case left >= 2:
				qi = d.icdf(celtSmallEnergyICDF[:], 2)
				qi = qi>>1 ^ -(qi & 1)
			case left >= 1:
				if d.bitLogp(1) {
					qi = -1
				}
			default:
				qi = -1
			}
			q := float32(qi)
			j := i + c*celtBands
			e[j] = max(-9, e[j])
			e[j] = max(-28, coef*e[j]+prev[c]+q)
			prev[c] = prev[c] + q - beta*q
		}
	}
}

// timeFrequency decodes the resolution changes of each band (RFC 6716 4.3.1).
func timeFrequency(d *rangeDecoder, res *bandInts, start, end, transient, lm int) {
	budget := len(d.buf) * 8
	tell := d.tell()
	logp := uint(4)
	if transient != 0 {
		logp = 2
	}
	reserved := 0
	if lm > 0 && tell+int(logp)+1 <= budget {
		reserved = 1
	}
	budget -= reserved
	changed, curr := 0, 0
	for i := start; i < end; i++ {
		if tell+int(logp) <= budget {
			if d.bitLogp(logp) {
				curr ^= 1
			}
			tell = d.tell()
			changed |= curr
		}
		res[i] = curr
		logp = 5
		if transient != 0 {
			logp = 4
		}
	}
	sel := 0
	if reserved != 0 && celtTFSelect[lm][4*transient+changed] != celtTFSelect[lm][4*transient+2+changed] {
		if d.bitLogp(1) {
			sel = 1
		}
	}
	for i := start; i < end; i++ {
		res[i] = int(celtTFSelect[lm][4*transient+2*sel+res[i]])
	}
}

// allocation is the outcome of the bit allocation.
type allocation struct {
	pulses    bandInts // shape bits, in eighths
	fine      bandInts // fine energy bits per channel
	priority  bandInts
	coded     int
	balance   int
	intensity int
	dual      bool
}

func width(i int) int { return int(celtEBands[i+1] - celtEBands[i]) }

// allocate splits the frame's bits between the bands (RFC 6716 4.3.3).
func allocate(a *allocation, d *rangeDecoder, start, end int, offsets, caps *bandInts,
	trim, total, channels, lm int) {
	total = max(total, 0)
	skipStart := start
	skipRsv := 0
	if total >= 1<<bitRes {
		skipRsv = 1 << bitRes
	}
	total -= skipRsv
	intensityRsv, dualRsv := 0, 0
	if channels == 2 {
		intensityRsv = int(celtLog2Frac[end-start])
		if intensityRsv > total {
			intensityRsv = 0
		} else {
			total -= intensityRsv
			if total >= 1<<bitRes {
				dualRsv = 1 << bitRes
			}
			total -= dualRsv
		}
	}

	var bits1, bits2, thresh, trims bandInts
	for j := start; j < end; j++ {
		thresh[j] = max(channels<<bitRes, (3*width(j)<<lm<<bitRes)>>4)
		trims[j] = channels * width(j) * (trim - 5 - lm) * (end - j - 1) * (1 << (lm + bitRes)) >> 6
		if width(j)<<lm == 1 {
			trims[j] -= channels << bitRes
		}
	}
	const vectors = 11
	var widths bandInts // of all channels
	for j := start; j < end; j++ {
		widths[j] = channels * width(j)
	}
	vector := func(v, j int) int { return widths[j] * int(celtAllocation[v][j]) << lm >> 2 }
	lo, hi := 1, vectors-1
	for lo <= hi {
		sum := 0
		mid := (lo + hi) >> 1
		row := &celtAllocation[mid]
		at := func(j int) int {
			b := widths[j] * int(row[j]) << lm >> 2
			if b > 0 {
				b = max(0, b+trims[j])
			}
			return b + offsets[j]
		}
		j := end - 1
		for ; j >= start; j-- {
			b := at(j)
			if b >= thresh[j] {
				break
			}
			if b >= channels<<bitRes {
				sum += channels << bitRes
			}
		}
		for ; j >= start; j-- {
			sum += min(at(j), caps[j])
		}
		if sum > total {
			hi = mid - 1
		} else {
			lo = mid + 1
		}
	}
	hi = lo
	lo--
	for j := start; j < end; j++ {
		b1 := vector(lo, j)
		b2 := caps[j]
		if hi < vectors {
			b2 = vector(hi, j)
		}
		if b1 > 0 {
			b1 = max(0, b1+trims[j])
		}
		if b2 > 0 {
			b2 = max(0, b2+trims[j])
		}
		if lo > 0 {
			b1 += offsets[j]
		}
		b2 += offsets[j]
		if offsets[j] > 0 {
			skipStart = j
		}
		bits1[j], bits2[j] = b1, max(0, b2-b1)
	}

	// Interpolate between the two allocation vectors.
	floor := channels << bitRes
	stereo := 0
	if channels > 1 {
		stereo = 1
	}
	logM := lm << bitRes
	// sumAt is the allocation a fraction x of the way from one vector to the
	// other. From the top, bands below their threshold get the least they can
	// use; from the first band that reaches it, every band gets its share.
	b1s, b2s := bits1[start:end], bits2[start:end]
	b2s = b2s[:len(b1s)]
	ths, cps := thresh[start:end], caps[start:end]
	ths, cps = ths[:len(b1s)], cps[:len(b1s)]
	sumAt := func(x int, out *bandInts) int {
		sum := 0
		j := len(b1s) - 1
		for ; j >= 0; j-- {
			t := b1s[j] + x*b2s[j]>>allocSteps
			if t >= ths[j] {
				break
			}
			if t >= floor {
				t = floor
			} else {
				t = 0
			}
			t = min(t, cps[j])
			if out != nil {
				out[start+j] = t
			}
			sum += t
		}
		for ; j >= 0; j-- {
			t := min(b1s[j]+x*b2s[j]>>allocSteps, cps[j])
			if out != nil {
				out[start+j] = t
			}
			sum += t
		}
		return sum
	}
	l, h := 0, 1<<allocSteps
	for range allocSteps {
		mid := (l + h) >> 1
		if sumAt(mid, nil) > total {
			h = mid
		} else {
			l = mid
		}
	}
	bits := &a.pulses
	*bits = bandInts{}
	a.fine, a.priority = bandInts{}, bandInts{}
	psum := sumAt(l, bits)

	// Skip bands from the top.
	coded := end
	for ; ; coded-- {
		j := coded - 1
		if j <= skipStart {
			total += skipRsv
			break
		}
		left := total - psum
		span := int(celtEBands[coded] - celtEBands[start])
		per := left / span
		left -= span * per
		rem := max(left-int(celtEBands[j]-celtEBands[start]), 0)
		w := int(celtEBands[coded] - celtEBands[j])
		band := bits[j] + per*w + rem
		if band >= max(thresh[j], floor+1<<bitRes) {
			if d.bitLogp(1) {
				break
			}
			psum += 1 << bitRes
			band -= 1 << bitRes
		}
		psum -= bits[j] + intensityRsv
		if intensityRsv > 0 {
			intensityRsv = int(celtLog2Frac[j-start])
		}
		psum += intensityRsv
		if band >= floor {
			psum += floor
			bits[j] = floor
		} else {
			bits[j] = 0
		}
	}

	a.intensity = 0
	if intensityRsv > 0 {
		a.intensity = start + int(d.uint(uint32(coded+1-start)))
	}
	if a.intensity <= start {
		total += dualRsv
		dualRsv = 0
	}
	a.dual = false
	if dualRsv > 0 {
		a.dual = d.bitLogp(1)
	}

	left := total - psum
	span := int(celtEBands[coded] - celtEBands[start])
	per := left / span
	left -= span * per
	for j := start; j < coded; j++ {
		bits[j] += per * width(j)
	}
	for j := start; j < coded; j++ {
		t := min(left, width(j))
		bits[j] += t
		left -= t
	}

	// Divide each band's bits between fine energy and shape.
	balance := 0
	j := start
	for ; j < coded; j++ {
		n := width(j) << lm
		bits[j] += balance
		var excess int
		if n > 1 {
			excess = max(bits[j]-caps[j], 0)
			bits[j] -= excess
			den := channels * n
			if channels == 2 && n > 2 && !a.dual && j < a.intensity {
				den++
			}
			nlog := den * (int(celtLogN[j]) + logM)
			offset := nlog>>1 - den*fineOffset
			if n == 2 {
				offset += den << bitRes >> 2
			}
			if bits[j]+offset < den*2<<bitRes {
				offset += nlog >> 2
			} else if bits[j]+offset < den*3<<bitRes {
				offset += nlog >> 3
			}
			e := max(0, (bits[j]+offset+den<<(bitRes-1))/(den<<bitRes))
			if channels*e > bits[j]>>bitRes {
				e = bits[j] >> stereo >> bitRes
			}
			e = min(e, maxFineBits)
			a.fine[j] = e
			if e*(den<<bitRes) >= bits[j]+offset {
				a.priority[j] = 1
			}
			bits[j] -= channels * e << bitRes
		} else {
			excess = max(0, bits[j]-channels<<bitRes)
			bits[j] -= excess
			a.fine[j] = 0
			a.priority[j] = 1
		}
		if excess > 0 {
			extra := min(excess>>(stereo+bitRes), maxFineBits-a.fine[j])
			a.fine[j] += extra
			eb := extra * channels << bitRes
			a.priority[j] = 0
			if eb >= excess-balance {
				a.priority[j] = 1
			}
			excess -= eb
		}
		balance = excess
	}
	a.balance = balance
	for ; j < end; j++ {
		a.fine[j] = bits[j] >> stereo >> bitRes
		bits[j] = 0
		a.priority[j] = 0
		if a.fine[j] < 1 {
			a.priority[j] = 1
		}
	}
	a.coded = coded
}

// fineEnergy refines the coarse energy with the allocated bits.
func fineEnergy(d *rangeDecoder, e *bandEnergy, a *allocation, start, end, channels int) {
	for i := start; i < end; i++ {
		n := a.fine[i]
		if n <= 0 {
			continue
		}
		for c := range channels {
			q := d.bits(uint(n))
			e[i+c*celtBands] += (float32(q)+0.5)*float32(int(1)<<(14-n))*(1.0/16384) - 0.5
		}
	}
}

// finalEnergy spends the bits left over (RFC 6716 4.3.2.2).
func finalEnergy(d *rangeDecoder, e *bandEnergy, a *allocation, start, end, left, channels int) {
	for prio := range 2 {
		for i := start; i < end && left >= channels; i++ {
			if a.fine[i] >= maxFineBits || a.priority[i] != prio {
				continue
			}
			for c := range channels {
				q := d.bits(1)
				e[i+c*celtBands] += (float32(q) - 0.5) * float32(int(1)<<(14-a.fine[i]-1)) * (1.0 / 16384)
				left--
			}
		}
	}
}
