package flac

// The frame header ends in a CRC-8 and the frame in a CRC-16 (RFC 9639 9.1.8,
// 9.3), both most significant bit first and starting from zero.

var (
	crc8Table  [256]uint8
	crc16Table [8][256]uint16
)

func init() {
	for i := range 256 {
		c8, c16 := uint8(i), uint16(i)<<8
		for range 8 {
			c8 = c8<<1 ^ 0x07*(c8>>7)
			c16 = c16<<1 ^ 0x8005*(c16>>15)
		}
		crc8Table[i], crc16Table[0][i] = c8, c16
	}
	for k := 1; k < 8; k++ {
		for i := range 256 {
			c := crc16Table[k-1][i]
			crc16Table[k][i] = c<<8 ^ crc16Table[0][c>>8]
		}
	}
}

func crc8(b []byte) (c uint8) {
	for _, x := range b {
		c = crc8Table[c^x]
	}
	return c
}

func crc16(b []byte) (c uint16) {
	t := &crc16Table
	for ; len(b) >= 8; b = b[8:] {
		c = t[7][b[0]^uint8(c>>8)] ^ t[6][b[1]^uint8(c)] ^ t[5][b[2]] ^ t[4][b[3]] ^
			t[3][b[4]] ^ t[2][b[5]] ^ t[1][b[6]] ^ t[0][b[7]]
	}
	for _, x := range b {
		c = c<<8 ^ t[0][uint8(c>>8)^x]
	}
	return c
}
