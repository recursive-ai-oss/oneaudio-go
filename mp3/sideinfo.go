package mp3

// channelInfo is the side information of one granule and channel.
type channelInfo struct {
	part23Length     int
	bigValues        int
	globalGain       int
	scalefacCompress int
	blockType        int // 0 normal, 1 start, 2 short, 3 stop
	mixed            bool
	tableSelect      [3]int
	subblockGain     [3]int
	region0, region1 int // region0_count and region1_count
	preflag          int
	scalefacScale    int
	count1Table      int
}

type sideInfo struct {
	mainDataBegin int
	scfsi         [2][4]bool
	gr            [2][2]channelInfo
}

// parse reads the side information, ISO/IEC 11172-3 2.4.1.7 and 13818-3
// 2.4.1.7. It reports false for values no stream may hold.
func (s *sideInfo) parse(h Header, data []byte) bool {
	r := bitReader{data: data}
	*s = sideInfo{}
	nch, mpeg1 := h.Channels(), h.Version == MPEG1
	granules := 1
	if mpeg1 {
		granules = 2
		s.mainDataBegin = r.read(9)
		r.read(7 - 2*nch) // private_bits
		for ch := range nch {
			for band := range 4 {
				s.scfsi[ch][band] = r.read(1) == 1
			}
		}
	} else {
		s.mainDataBegin = r.read(8)
		r.read(nch)
	}
	for gr := range granules {
		for ch := range nch {
			c := &s.gr[gr][ch]
			c.part23Length = r.read(12)
			c.bigValues = r.read(9)
			c.globalGain = r.read(8)
			if mpeg1 {
				c.scalefacCompress = r.read(4)
			} else {
				c.scalefacCompress = r.read(9)
			}
			if r.read(1) == 1 { // window_switching_flag
				c.blockType = r.read(2)
				c.mixed = r.read(1) == 1
				for i := range 2 {
					c.tableSelect[i] = r.read(5)
				}
				for i := range 3 {
					c.subblockGain[i] = r.read(3)
				}
				if c.blockType == 0 {
					return false
				}
				// The implicit region counts: region 2 is empty.
				c.region0, c.region1 = 7, 36
				if c.blockType == 2 && !c.mixed {
					c.region0 = 8
				}
			} else {
				for i := range 3 {
					c.tableSelect[i] = r.read(5)
				}
				c.region0 = r.read(4)
				c.region1 = r.read(3)
			}
			if mpeg1 {
				c.preflag = r.read(1)
			}
			c.scalefacScale = r.read(1)
			c.count1Table = r.read(1)
			if c.bigValues > 288 {
				return false
			}
			for _, t := range c.tableSelect {
				if unusedTable[t] {
					return false
				}
			}
		}
	}
	return true
}
