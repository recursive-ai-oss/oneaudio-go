package flac

// header is a frame header (RFC 9639 9.1).
type header struct {
	variable   bool  // number counts samples rather than frames
	number     int64 // coded number
	blockSize  int
	sampleRate int // 0: as in STREAMINFO
	assignment int // channel assignment bits
	channels   int
	bps        int // 0: as in STREAMINFO
	size       int // bytes, CRC-8 included
}

type status uint8

const (
	ok        status = iota
	shortData        // the data ends inside the frame
	corrupt
	invalid // a frame with a good checksum that cannot be decoded
)

var (
	sampleRates = [12]int{0, 88200, 176400, 192000, 8000, 16000, 22050, 24000, 32000, 44100, 48000, 96000}
	sampleSizes = [8]int{0, 8, 12, -1, 16, 20, 24, 32}
)

// syncs reports whether b starts with the frame sync code, the reserved bit
// after it being zero.
func syncs(b []byte) bool { return len(b) >= 2 && b[0] == 0xff && b[1]&0xfe == 0xf8 }

func parseHeader(b []byte, h *header) status {
	if len(b) < 5 {
		if len(b) >= 2 && !syncs(b) {
			return corrupt
		}
		return shortData
	}
	if !syncs(b) || b[3]&1 != 0 {
		return corrupt
	}
	sizeCode, rateCode := int(b[2]>>4), int(b[2]&15)
	h.variable = b[1]&1 != 0
	h.assignment = int(b[3] >> 4)
	h.bps = sampleSizes[b[3]>>1&7]
	if sizeCode == 0 || rateCode == 15 || h.assignment > 10 || h.bps < 0 {
		return corrupt
	}
	h.channels = 2
	if h.assignment < 8 {
		h.channels = h.assignment + 1
	}

	// The coded number uses the UTF-8 scheme, extended to seven bytes (9.1.5).
	first := b[4]
	ones := 0
	for first&(0x80>>ones) != 0 {
		ones++
		if ones == 8 {
			return corrupt
		}
	}
	if ones == 1 {
		return corrupt
	}
	n := 4 + max(ones, 1)
	if len(b) < n {
		return shortData
	}
	number := int64(first & (0xff >> ones))
	for _, c := range b[5:n] {
		if c&0xc0 != 0x80 {
			return corrupt
		}
		number = number<<6 | int64(c&0x3f)
	}
	h.number = number

	extra := 0
	switch sizeCode {
	case 6:
		extra = 1
	case 7:
		extra = 2
	}
	switch rateCode {
	case 12:
		extra++
	case 13, 14:
		extra += 2
	}
	if len(b) < n+extra+1 {
		return shortData
	}
	switch {
	case sizeCode == 1:
		h.blockSize = 192
	case sizeCode <= 5:
		h.blockSize = 144 << sizeCode
	case sizeCode == 6:
		h.blockSize = int(b[n]) + 1
		n++
	case sizeCode == 7:
		h.blockSize = int(b[n])<<8 + int(b[n+1]) + 1
		n += 2
	default:
		h.blockSize = 1 << sizeCode
	}
	if h.blockSize > maxBlockSize {
		return corrupt
	}
	switch rateCode {
	case 12:
		h.sampleRate = int(b[n]) * 1000
		n++
	case 13:
		h.sampleRate = int(b[n])<<8 | int(b[n+1])
		n += 2
	case 14:
		h.sampleRate = (int(b[n])<<8 | int(b[n+1])) * 10
		n += 2
	default:
		h.sampleRate = sampleRates[rateCode]
	}
	if crc8(b[:n]) != b[n] {
		return corrupt
	}
	h.size = n + 1
	return ok
}
