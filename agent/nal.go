package agent

// Annex-B access unit 分包器。
//
// H.264 码流由起始码 (0x000001 / 0x00000001) 分隔的 NAL 单元组成。
// ffmpeg stdout 的 Read 边界与帧边界无关 —— 按 Read 边界回调会让解码器
// 拿到半帧或多帧。本分包器按"下一个 VCL NAL 开始处切帧", 保留 SPS/PPS。
//
// 算法: 维护累积 buf。从左往右找 NAL 起始码; 每定位到一个 VCL NAL
// (type 1/5), 若它之前已有一个 VCL 的 NAL, 则在当前位置切出前一个 AU。
// 这样每个 AU = [SPS/PPS/SEI...] + [一个或多个 VCL slice]。

func startCodeLen(b []byte, i int) int {
	if i+3 <= len(b) && b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
		return 3
	}
	if i+4 <= len(b) && b[i] == 0 && b[i+1] == 0 && b[i+2] == 0 && b[i+3] == 1 {
		return 4
	}
	return 0
}

func nalTypeAt(b []byte, i int) byte {
	n := startCodeLen(b, i)
	if n == 0 || i+n >= len(b) {
		return 0
	}
	return b[i+n] & 0x1f
}

func isVCL(t byte) bool { return t == 1 || t == 5 }

// auSplitter 累积字节并按 access unit 回调。
type auSplitter struct {
	buf    []byte
	maxBuf int
	onUnit func([]byte)
}

func newAUSplitter(onUnit func([]byte)) *auSplitter {
	return &auSplitter{
		buf:    make([]byte, 0, 256*1024),
		maxBuf: 16 * 1024 * 1024,
		onUnit: onUnit,
	}
}

// nalAt 描述一个 NAL 在 buf 中的位置与类型。
type nalAt struct {
	pos  int
	 typ byte
}

func (s *auSplitter) nalPositions() []nalAt {
	var out []nalAt
	for i := 0; i+3 <= len(s.buf); {
		if n := startCodeLen(s.buf, i); n > 0 {
			out = append(out, nalAt{i, nalTypeAt(s.buf, i)})
			i += n
		} else {
			i++
		}
	}
	return out
}

func (s *auSplitter) scan(final bool) {
	// 去掉首个起始码前的垃圾字节
	nals := s.nalPositions()
	if len(nals) > 0 && nals[0].pos > 0 {
		s.buf = append([]byte(nil), s.buf[nals[0].pos:]...)
		nals = s.nalPositions()
	}
	if len(nals) == 0 {
		return
	}

	// 找第二个 VCL 的位置 -> 它是新帧的开始。
	// 切点要回退到紧邻该 VCL 之前的 SPS/PPS/SEI/AUD (type 6/7/8/9),
	// 让这些头信息跟着新帧走 —— 否则新帧缺 SPS/PPS 解不出。
	cut := -1
	vclSeen := false
	for idx, nal := range nals {
		if isVCL(nal.typ) {
			if vclSeen {
				cut = nal.pos
				// 回退: 把紧邻此 VCL 前的参数集 NAL 归入新帧
				for j := idx - 1; j >= 0; j-- {
					t := nals[j].typ
					if t == 6 || t == 7 || t == 8 || t == 9 {
						cut = nals[j].pos
					} else {
						break
					}
				}
				break
			}
			vclSeen = true
		}
	}
	if cut > 0 {
		unit := append([]byte(nil), s.buf[:cut]...)
		s.emit(unit)
		s.buf = append([]byte(nil), s.buf[cut:]...)
		// 继续扫描剩余 (剩余里可能还有完整帧)
		s.scan(false)
		return
	}

	if final && len(s.buf) > 0 {
		s.emit(append([]byte(nil), s.buf...))
		s.buf = s.buf[:0]
	}
}

func (s *auSplitter) Push(data []byte) {
	s.buf = append(s.buf, data...)
	if len(s.buf) > s.maxBuf {
		s.buf = s.buf[len(s.buf)/2:]
	}
	s.scan(false)
}

func (s *auSplitter) Flush() { s.scan(true) }

func (s *auSplitter) emit(unit []byte) {
	if len(unit) > 0 && len(unit) <= s.maxBuf {
		s.onUnit(unit)
	}
}
