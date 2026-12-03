//go:build linux

package agent

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math/bits"
	"os"
	"sync"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// linuxBackend 用 xgb 纯协议连接 X server (零 cgo, 与 gfx/x11 同一依赖)。
//
// 进程级单例连接: X 连接本身线程安全 (xgb.Conn 内部有锁),
// 但初始化只做一次, 避免每个脚本调用都 XOpenDisplay。
type linuxBackend struct {
	once    sync.Once
	conn    *xgb.Conn
	setup   *xproto.SetupInfo
	screen  *xproto.ScreenInfo
	err     error
	xtestOK bool

	keyOnce sync.Once
	keyMap  map[uint32]byte // keysym -> keycode
}

func newPlatformBackend() Backend { return &linuxBackend{} }

// scaleBufPool 复用缩放目标缓冲。视频流按 1080p/1440p 输出时,
// 每帧原本要 make 一个 8-16MB 切片, 30fps 下 GC 压力极大。
// 用后归还; 调用方必须在使用期间独占 (写入 ffmpeg 后才归还)。
var scaleBufPool = sync.Pool{
	New: func() interface{} {
		b := make([]byte, 0, 8*1024*1024)
		return &b
	},
}

func getScaleBuf(n int) []byte {
	p := scaleBufPool.Get().(*[]byte)
	if cap(*p) < n {
		*p = make([]byte, n)
	} else {
		*p = (*p)[:n]
	}
	return *p
}

func putScaleBuf(b []byte) {
	if cap(b) >= 1024*1024 {
		scaleBufPool.Put(&b)
	}
}

func (b *linuxBackend) init() error {
	b.once.Do(func() {
		display := os.Getenv("DISPLAY")
		if display == "" {
			b.err = fmt.Errorf("DISPLAY 环境变量未设置")
			return
		}
		c, err := xgb.NewConn()
		if err != nil {
			b.err = fmt.Errorf("连接 X server (%s) 失败: %w", display, err)
			return
		}
		setup := xproto.Setup(c)
		if setup == nil || len(setup.Roots) == 0 {
			c.Close()
			b.err = fmt.Errorf("X server 未报告任何屏幕")
			return
		}
		b.conn, b.setup, b.screen = c, setup, &setup.Roots[0]
		// XTEST 失败不致命: 截屏仍可用, 输入注入会报 unsupported。
		b.xtestOK = xtest.Init(c) == nil
	})
	return b.err
}

func (b *linuxBackend) Capabilities() []string {
	caps := []string{CapDisplay}
	if b.init() == nil {
		caps = append(caps, CapScreen)
		if b.xtestOK {
			caps = append(caps, CapMouse, CapKeyboard)
		}
	}
	return caps
}

func (b *linuxBackend) Available() bool { return b.init() == nil }

func (b *linuxBackend) ScreenSize() (int, int, error) {
	if err := b.init(); err != nil {
		return 0, 0, err
	}
	return int(b.screen.WidthInPixels), int(b.screen.HeightInPixels), nil
}

// CaptureRaw 抓 BGRX 原始帧, 不做任何转换 —— 视频流管线专用。
// X11 LSBFirst TrueColor 32bpp 的字节布局就是 B,G,R,X, 与 ffmpeg 的
// bgr0 像素格式逐字节一致, 省掉 4K 下约 30ms 的 Go 层转换。
// 若请求尺寸与屏幕不同, 用最近邻采样直接写入目标缓冲。
func (b *linuxBackend) CaptureRaw(w, h int) ([]byte, error) {
	return b.CaptureRawInto(nil, w, h)
}

func (b *linuxBackend) CaptureRawInto(dst []byte, w, h int) ([]byte, error) {
	if err := b.init(); err != nil {
		return nil, err
	}
	sw, sh := int(b.screen.WidthInPixels), int(b.screen.HeightInPixels)
	if sw <= 0 || sh <= 0 {
		return nil, fmt.Errorf("屏幕尺寸无效: %dx%d", sw, sh)
	}
	cookie := xproto.GetImage(b.conn, xproto.ImageFormatZPixmap,
		xproto.Drawable(b.screen.Root), 0, 0,
		uint16(sw), uint16(sh), 0xffffffff)
	reply, err := cookie.Reply()
	if err != nil {
		return nil, fmt.Errorf("XGetImage: %w", err)
	}
	need := sw * sh * 4
	if len(reply.Data) < need {
		return nil, fmt.Errorf("XGetImage 数据不足: 需要 %d, 实得 %d", need, len(reply.Data))
	}
	src := reply.Data[:need]
	if w == sw && h == sh {
		// 零拷贝: 直接返回 X 层数据 (dst 无法复用, 因为源就是完整帧)
		return src, nil
	}
	// 需要缩放: 按目标尺寸最近邻采样 BGRX (4 字节/像素)
	sz := w * h * 4
	if cap(dst) < sz {
		dst = make([]byte, sz)
	} else {
		dst = dst[:sz]
	}
	for y := 0; y < h; y++ {
		sy := y * sh / h
		for x := 0; x < w; x++ {
			sx := x * sw / w
			so, do := (sy*sw+sx)*4, (y*w+x)*4
			copy(dst[do:do+4], src[so:so+4])
		}
	}
	return dst, nil
}

// Capture 从根窗口抓全屏, 解码为 RGBA, 按需缩放后编码。
func (b *linuxBackend) Capture(opts CaptureOptions) ([]byte, error) {
	if err := b.init(); err != nil {
		return nil, err
	}
	sw, sh := int(b.screen.WidthInPixels), int(b.screen.HeightInPixels)
	if sw <= 0 || sh <= 0 {
		return nil, fmt.Errorf("屏幕尺寸无效: %dx%d", sw, sh)
	}

	cookie := xproto.GetImage(b.conn, xproto.ImageFormatZPixmap,
		xproto.Drawable(b.screen.Root), 0, 0,
		uint16(sw), uint16(sh), 0xffffffff)
	reply, err := cookie.Reply()
	if err != nil {
		return nil, fmt.Errorf("XGetImage: %w", err)
	}
	if reply == nil || len(reply.Data) == 0 {
		return nil, fmt.Errorf("XGetImage 返回空数据")
	}

	// ZPixmap 的像素格式由 depth + ImageByteOrder + visual 掩码决定。
	// 常见桌面 (含 Xvfb) 是 depth 24/32, TrueColor, LSBFirst, 4 BPP。
	bpp := 32
	for _, f := range b.setup.PixmapFormats {
		if int(f.Depth) == int(reply.Depth) && f.BitsPerPixel > 0 {
			bpp = int(f.BitsPerPixel)
			break
		}
	}
	if bpp != 32 && bpp != 16 && bpp != 8 {
		return nil, fmt.Errorf("不支持的像素深度: depth=%d bpp=%d", reply.Depth, bpp)
	}
	img, err := decodeZPixmap(reply.Data, sw, sh, bpp,
		b.setup.ImageByteOrder == xproto.ImageOrderMSBFirst,
		b.screen.RootVisual, b)
	if err != nil {
		return nil, err
	}

	// 等比缩放 (目标尺寸都给时取缩放比更大者, 即结果更小)。
	tw, th := sw, sh
	if opts.MaxWidth > 0 && tw > opts.MaxWidth {
		th = th * opts.MaxWidth / tw
		tw = opts.MaxWidth
	}
	if opts.MaxHeight > 0 && th > opts.MaxHeight {
		tw = tw * opts.MaxHeight / th
		th = opts.MaxHeight
	}
	if tw != sw || th != sh {
		img = scaleNearest(img, tw, th)
	}

	var buf bytes.Buffer
	if opts.Format == "png" {
		err = png.Encode(&buf, img)
	} else {
		if opts.Quality < 1 || opts.Quality > 100 {
			opts.Quality = 75
		}
		err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: opts.Quality})
	}
	if err != nil {
		return nil, fmt.Errorf("编码 %s 失败: %w", opts.Format, err)
	}
	return buf.Bytes(), nil
}

// visualMasks 取根 visual 的 RGB 掩码。X11 TrueColor 的标准掩码:
// red=0xff0000 green=0x00ff00 blue=0x0000ff。xgb 的 SetupInfo 不直接给
// visual 详情, 这里从 AllowedDepths 里按 RootVisual 查。
func (b *linuxBackend) visualMasks() (uint32, uint32, uint32) {
	for _, d := range b.screen.AllowedDepths {
		for _, v := range d.Visuals {
			if uint32(v.VisualId) == uint32(b.screen.RootVisual) {
				return uint32(v.RedMask), uint32(v.GreenMask), uint32(v.BlueMask)
			}
		}
	}
	return 0xff0000, 0x00ff00, 0x0000ff
}

func decodeZPixmap(data []byte, w, h, bpp int, bigEndian bool, visual xproto.Visualid, b *linuxBackend) (*image.RGBA, error) {
	bytesPerPixel := bpp / 8
	need := w * h * bytesPerPixel
	if len(data) < need {
		return nil, fmt.Errorf("XGetImage 数据不足: 需要 %d 字节, 实得 %d", need, len(data))
	}
	rm, gm, bm := uint32(0xff0000), uint32(0x00ff00), uint32(0x0000ff)
	if b != nil {
		rm, gm, bm = b.visualMasks()
	}
	readU32 := binary.LittleEndian.Uint32
	readU16 := binary.LittleEndian.Uint16
	if bigEndian {
		readU32 = binary.BigEndian.Uint32
		readU16 = binary.BigEndian.Uint16
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	rShift, gShift, bShift := bits.TrailingZeros32(rm), bits.TrailingZeros32(gm), bits.TrailingZeros32(bm)

	// 快速路径: 标准 TrueColor 32bpp (占 99% 桌面), 直接写 img.Pix,
	// 避免 830 万次 SetRGBA 的边界检查 + color.RGBA 中间结构。
	if bytesPerPixel == 4 && rm == 0xff0000 && gm == 0x00ff00 && bm == 0x0000ff {
		for i := 0; i < w*h; i++ {
			px := readU32(data[i*4:])
			d := i * 4
			img.Pix[d] = byte(px >> rShift)
			img.Pix[d+1] = byte(px >> gShift)
			img.Pix[d+2] = byte(px >> bShift)
			img.Pix[d+3] = 255
		}
		_ = visual
		return img, nil
	}

	// 通用路径: 非常见掩码 / 低 bpp。
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			off := (y*w + x) * bytesPerPixel
			var px uint32
			switch bytesPerPixel {
			case 4:
				px = readU32(data[off:])
			case 2:
				px = uint32(readU16(data[off:]))
			case 1:
				px = uint32(data[off])
			}
			d := (y*w + x) * 4
			img.Pix[d] = byte((px & rm) >> rShift)
			img.Pix[d+1] = byte((px & gm) >> gShift)
			img.Pix[d+2] = byte((px & bm) >> bShift)
			img.Pix[d+3] = 255
		}
	}
	_ = visual
	return img, nil
}

// scaleNearest 最近邻缩放 (零新依赖; 远程桌面场景下足够, 保留像素边缘)。
func scaleNearest(src *image.RGBA, nw, nh int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	for y := 0; y < nh; y++ {
		sy := y * sh / nh
		for x := 0; x < nw; x++ {
			sx := x * sw / nw
			dst.SetRGBA(x, y, src.RGBAAt(sx, sy))
		}
	}
	return dst
}

// Flush 用一个有回复的请求做 round-trip, 确保前面的 void 请求已被服务器处理。
// 只在需要"确认送达"时调用 —— 它会花掉一个 X round-trip, 不进游戏热路径。
func (b *linuxBackend) Flush() error {
	if err := b.init(); err != nil {
		return err
	}
	if _, err := xproto.QueryPointer(b.conn, b.screen.Root).Reply(); err != nil {
		return err
	}
	return nil
}

func (b *linuxBackend) requireXTest(api string) error {
	if err := b.init(); err != nil {
		return err
	}
	if !b.xtestOK {
		return fmt.Errorf("%s: XTEST 扩展不可用", api)
	}
	return nil
}

func (b *linuxBackend) MouseMove(x, y int) error {
	if err := b.init(); err != nil {
		return err
	}
	if x < 0 || y < 0 || x >= int(b.screen.WidthInPixels) || y >= int(b.screen.HeightInPixels) {
		return fmt.Errorf("坐标越界: (%d,%d)", x, y)
	}
	xproto.WarpPointer(b.conn, 0, b.screen.Root,
		0, 0, 0, 0, int16(x), int16(y))
	// 游戏热路径不做同步往返 —— 请求由 xgb 后台 goroutine 批量写出。
	// 需要确认送达时由脚本显式调 flushInput()。
	return nil
}

// MouseMoveRel 用 XTEST MotionNotify 注入相对位移 —— 游戏指针锁定
// (pointer lock) 下 FPS 准星控制所需的语义; 绝对 WarpPointer 会被锁定吞掉。
//
// XTEST 协议细节 (2026-12-03 在 Xvfb 上实测钉死, 别按直觉改):
//
//	detail = 0  -> RootX/RootY 是**绝对**根坐标
//	detail != 0 -> RootX/RootY 是**相对**增量 (屏幕号写 detail, 通常 1)
//	root       -> 指针所在屏幕的根窗口
//
// Node-x11 的 XTEST 文档与 libXtst 的 XTestFakeRelativeMotionEvent 一致。
func (b *linuxBackend) MouseMoveRel(dx, dy int) error {
	if err := b.requireXTest("MouseMoveRel"); err != nil {
		return err
	}
	if dx < -32768 || dx > 32767 || dy < -32768 || dy > 32767 {
		return fmt.Errorf("相对位移超出 int16 范围: (%d,%d)", dx, dy)
	}
	xtest.FakeInput(b.conn, 6 /* MotionNotify */, 1 /* 非零 = 相对 */, 0,
		b.screen.Root, int16(dx), int16(dy), 0)
	return nil
}

var buttonDetail = map[string]byte{
	"left": 1, "middle": 2, "right": 3,
	"wheelup": 4, "wheeldown": 5,
}

func (b *linuxBackend) MouseButton(button string, down bool) error {
	if err := b.requireXTest("MouseButton"); err != nil {
		return err
	}
	detail, ok := buttonDetail[button]
	if !ok {
		return fmt.Errorf("未知鼠标键 %q (可用: left/middle/right/wheelup/wheeldown)", button)
	}
	eventType := byte(5) // ButtonRelease
	if down {
		eventType = 4 // ButtonPress
	}
	xtest.FakeInput(b.conn, eventType, detail, 0, b.screen.Root, 0, 0, 0)
	return nil
}

func (b *linuxBackend) Wheel(delta int) error {
	button := "wheelup"
	if delta < 0 {
		button = "wheeldown"
	}
	// 滚轮也是按键: 必须 press + release 成对注入, 否则客户端一直认为键按着。
	if err := b.MouseButton(button, true); err != nil {
		return err
	}
	return b.MouseButton(button, false)
}

func (b *linuxBackend) KeyDown(key string) error {
	return b.keyEvent(key, 2) // KeyPress
}

func (b *linuxBackend) KeyUp(key string) error {
	return b.keyEvent(key, 3) // KeyRelease
}

func (b *linuxBackend) keyEvent(key string, eventType byte) error {
	if err := b.requireXTest("KeyEvent"); err != nil {
		return err
	}
	sym, err := keysymFor(key)
	if err != nil {
		return err
	}
	code, ok := b.keycodeFor(sym)
	if !ok {
		return fmt.Errorf("键 %q (keysym 0x%x) 在当前键盘布局上无对应键位", key, sym)
	}
	xtest.FakeInput(b.conn, eventType, code, 0, b.screen.Root, 0, 0, 0)
	return nil
}

// keycodeFor 从服务器键盘映射反查 keysym 对应的 keycode (惰性缓存整张表)。
func (b *linuxBackend) keycodeFor(sym uint32) (byte, bool) {
	b.keyOnce.Do(func() {
		b.keyMap = make(map[uint32]byte)
		first, last := b.setup.MinKeycode, b.setup.MaxKeycode
		if last < first {
			return
		}
		reply, err := xproto.GetKeyboardMapping(b.conn, first, byte(last-first+1)).Reply()
		if err != nil || reply == nil {
			return
		}
		per := int(reply.KeysymsPerKeycode)
		if per <= 0 {
			per = 1
		}
		for i, ks := range reply.Keysyms {
			if ks == 0 {
				continue
			}
			code := byte(int(first) + i/per)
			if _, exists := b.keyMap[uint32(ks)]; !exists {
				b.keyMap[uint32(ks)] = code
			}
		}
	})
	code, ok := b.keyMap[sym]
	return code, ok
}
