package opus

// Pitch analysis for CELT's loss concealment (RFC 6716 4.4).

// autocorrelate fills ac with the autocorrelation of x, windowed at both ends
// into tmp when window is given.
func autocorrelate(x, ac, window, tmp []float32) {
	n := len(x)
	if window != nil {
		tmp = tmp[:n]
		copy(tmp, x)
		for i, w := range window {
			tmp[i] = x[i] * w
			tmp[n-i-1] = x[n-i-1] * w
		}
		x = tmp
	}
	for lag := range ac {
		var d float32
		for i := lag; i < n; i++ {
			d += x[i] * x[i-lag]
		}
		ac[lag] = d
	}
	ac[0] += 10
}

// levinson derives prediction coefficients from an autocorrelation.
func levinson(lpc, ac []float32) {
	clear(lpc)
	if ac[0] == 0 {
		return
	}
	err := ac[0]
	for i := range lpc {
		var rr float32
		for j := range i {
			rr += lpc[j] * ac[i-j]
		}
		rr += ac[i+1]
		r := -rr / err
		lpc[i] = r
		for j := range (i + 1) >> 1 {
			a, b := lpc[j], lpc[i-1-j]
			lpc[j] = a + r*b
			lpc[i-1-j] = b + r*a
		}
		err -= r * r * err
		if err < 0.001*ac[0] {
			break
		}
	}
}

// downsample puts a whitened, half rate mix of the history into s.pitch.
func (s *celtDecoder) downsample() {
	lp := s.pitch[:]
	clear(lp)
	for c := range s.channels {
		x := &s.history[c]
		for i := 1; i < len(lp); i++ {
			lp[i] += 0.5 * (0.5*(x[2*i-1]+x[2*i+1]) + x[2*i])
		}
		lp[0] += 0.5 * (0.5*x[1] + x[0])
	}
	var ac [5]float32
	var lpc [4]float32
	autocorrelate(lp, ac[:], nil, nil)
	ac[0] *= 1.0001
	for i := 1; i <= 4; i++ {
		ac[i] -= ac[i] * (0.008 * float32(i)) * (0.008 * float32(i))
	}
	levinson(lpc[:], ac[:])
	tmp := float32(1)
	for i := range lpc {
		tmp *= 0.9
		lpc[i] *= tmp
	}
	var m [4]float32
	for i, v := range lp {
		lp[i] = v + lpc[0]*m[0] + lpc[1]*m[1] + lpc[2]*m[2] + lpc[3]*m[3]
		m[3], m[2], m[1], m[0] = m[2], m[1], m[0], v
	}
	var last float32
	for i, v := range lp {
		lp[i] = v + 0.8*last
		last = v
	}
}

// bestPitch keeps the two lags with the highest normalized correlation.
func bestPitch(xcorr, y []float32, length int) (best [2]int) {
	syy := float32(1)
	num := [2]float32{-1, -1}
	var den [2]float32
	best[1] = 1
	for _, v := range y[:length] {
		syy += v * v
	}
	for i, x := range xcorr {
		if x > 0 {
			n := x * x
			if n*den[1] > num[1]*syy {
				if n*den[0] > num[0]*syy {
					num[1], den[1], best[1] = num[0], den[0], best[0]
					num[0], den[0], best[0] = n, syy, i
				} else {
					num[1], den[1], best[1] = n, syy, i
				}
			}
		}
		syy += y[i+length]*y[i+length] - y[i]*y[i]
		syy = max(1, syy)
	}
	return best
}

// pitchSearch finds the lag at which x best matches y, first coarsely.
func pitchSearch(x, y []float32, length, maxPitch int) int {
	var x4 [celtHistory / 4]float32
	var y4 [celtHistory / 4]float32
	var xcorr [celtHistory / 4]float32
	lag := length + maxPitch
	for j := range length >> 2 {
		x4[j] = x[2*j]
	}
	for j := range lag >> 2 {
		y4[j] = y[2*j]
	}
	for i := range maxPitch >> 2 {
		var sum float32
		for j, v := range x4[:length>>2] {
			sum += v * y4[i+j]
		}
		xcorr[i] = max(-1, sum)
	}
	best := bestPitch(xcorr[:maxPitch>>2], y4[:], length>>2)

	half := maxPitch >> 1
	for i := range half {
		xcorr[i] = 0
		if abs(i-2*best[0]) > 2 && abs(i-2*best[1]) > 2 {
			continue
		}
		var sum float32
		for j, v := range x[:length>>1] {
			sum += v * y[i+j]
		}
		xcorr[i] = max(-1, sum)
	}
	best = bestPitch(xcorr[:half], y, length>>1)

	offset := 0
	if p := best[0]; p > 0 && p < half-1 {
		a, b, c := xcorr[p-1], xcorr[p], xcorr[p+1]
		if c-a > 0.7*(b-a) {
			offset = 1
		} else if a-c > 0.7*(b-c) {
			offset = -1
		}
	}
	return 2*best[0] - offset
}

func abs(v int) int { return max(v, -v) }
