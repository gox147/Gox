//go:build windows

package agent

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"strings"
	"syscall"
	"unsafe"
)

// windowsBackend 用 syscall 直调 user32/gdi32 (零 cgo, 与 gfx/win32 同一范式)。
type windowsBackend struct{}

func newPlatformBackend() Backend { return &windowsBackend{} }

var (
	modUser32 = syscall.NewLazyDLL("user32.dll")
	modGdi32  = syscall.NewLazyDLL("gdi32.dll")

	procGetDC          = modUser32.NewProc("GetDC")
	procReleaseDC      = modUser32.NewProc("ReleaseDC")
	procGetSystemMet   = modUser32.NewProc("GetSystemMetrics")
	procGetDeviceCaps  = modGdi32.NewProc("GetDeviceCaps")
	procCreateCompDC   = modGdi32.NewProc("CreateCompatibleDC")
	procCreateBitmap   = modGdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject   = modGdi32.NewProc("SelectObject")
	procBitBlt         = modGdi32.NewProc("BitBlt")
	procGetDIBits      = modGdi32.NewProc("GetDIBits")
	procDeleteObject   = modGdi32.NewProc("DeleteObject")
	procDeleteDC       = modGdi32.NewProc("DeleteDC")
	procSendInput      = modUser32.NewProc("SendInput")
)

const (
	srcCopy      = 0x00cc0020
	dibRGBHeader = 40
	biRGB        = 0

	inputMouse    = 0
	inputKeyboard = 1

	mouseeventfMove      = 0x0001
	mouseeventfAbsolute  = 0x8000
	mouseeventfLeftDown  = 0x0002
	mouseeventfLeftUp    = 0x0004
	mouseeventfRightDown = 0x0008
	mouseeventfRightUp   = 0x0010
	mouseeventfMiddleDown = 0x0020
	mouseeventfMiddleUp   = 0x0040
	mouseeventfWheel      = 0x0800
	keyeventfKeyUp        = 0x0002

	smCxScreen = 0
	smCyScreen = 1
)

type bitmapInfoHeader struct {
	Size          uint32
	Width         int32
	Height        int32
	Planes        uint16
	BitCount      uint16
	Compression   uint32
	SizeImage     uint32
	XPelsPerMeter int32
	YPelsPerMeter int32
	ClrUsed       uint32
	ClrImportant  uint32
}

type mouseInput struct {
	Dx, Dy    int32
	MouseData uint32
	DwFlags   uint32
	Time      uint32
	ExtraInfo uintptr
}

type keybdInput struct {
	WVk       uint16
	WScan     uint16
	DwFlags   uint32
	Time      uint32
	ExtraInfo uintptr
}

type inputUnion struct {
	Mi mouseInput
	Ki keybdInput
}

type winInput struct {
	Type  uint32
	Union inputUnion
}

func (b *windowsBackend) Capabilities() []string {
	return []string{CapDisplay, CapScreen, CapMouse, CapKeyboard}
}

func (b *windowsBackend) Available() bool { return true }

func (b *windowsBackend) ScreenSize() (int, int, error) {
	w, _, _ := procGetSystemMet.Call(uintptr(smCxScreen))
	h, _, _ := procGetSystemMet.Call(uintptr(smCyScreen))
	if w == 0 || h == 0 {
		return 0, 0, fmt.Errorf("GetSystemMetrics 返回无效尺寸 %dx%d", w, h)
	}
	return int(w), int(h), nil
}

// grabBGRX 抓全屏为 BGRX 原始字节 (Windows 32bpp DIB 的原生布局,
// 与 ffmpeg bgr0 逐字节一致)。Capture 与 CaptureRaw 共用。
func (b *windowsBackend) grabBGRX() (int, int, []byte, error) {
	w, h, err := b.ScreenSize()
	if err != nil {
		return 0, 0, nil, err
	}
	hdc, _, _ := procGetDC.Call(0)
	if hdc == 0 {
		return 0, 0, nil, fmt.Errorf("GetDC(0) 失败")
	}
	defer procReleaseDC.Call(0, hdc)

	memDC, _, _ := procCreateCompDC.Call(hdc)
	if memDC == 0 {
		return 0, 0, nil, fmt.Errorf("CreateCompatibleDC 失败")
	}
	defer procDeleteDC.Call(memDC)
	hbm, _, _ := procCreateBitmap.Call(hdc, uintptr(w), uintptr(h))
	if hbm == 0 {
		return 0, 0, nil, fmt.Errorf("CreateCompatibleBitmap 失败")
	}
	defer procDeleteObject.Call(hbm)
	old, _, _ := procSelectObject.Call(memDC, hbm)
	defer procSelectObject.Call(memDC, old)

	ok, _, _ := procBitBlt.Call(memDC, 0, 0, uintptr(w), uintptr(h), hdc, 0, 0, uintptr(srcCopy))
	if ok == 0 {
		return 0, 0, nil, fmt.Errorf("BitBlt 失败")
	}

	bi := bitmapInfoHeader{
		Size: dibRGBHeader, Width: int32(w), Height: -int32(h), // 负数 = 自上而下
		Planes: 1, BitCount: 32, Compression: biRGB,
	}
	buf := make([]byte, w*h*4)
	got, _, _ := procGetDIBits.Call(memDC, hbm, 0, uintptr(h),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&bi)), 0)
	if got == 0 {
		return 0, 0, nil, fmt.Errorf("GetDIBits 失败")
	}
	return w, h, buf, nil
}

// CaptureRaw 返回 BGRX 原始帧供 ffmpeg 直用, 跳过 RGBA 转换。
func (b *windowsBackend) CaptureRaw(w, h int) ([]byte, error) {
	return b.CaptureRawInto(nil, w, h)
}

func (b *windowsBackend) CaptureRawInto(dst []byte, w, h int) ([]byte, error) {
	sw, sh, buf, err := b.grabBGRX()
	if err != nil {
		return nil, err
	}
	if w == sw && h == sh {
		return buf, nil
	}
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
			d := (y*w + x) * 4
			copy(dst[d:d+4], buf[(sy*sw+sx)*4:(sy*sw+sx)*4+4])
		}
	}
	return dst, nil
}

func (b *windowsBackend) Capture(opts CaptureOptions) ([]byte, error) {
	_, _, buf, err := b.grabBGRX()
	if err != nil {
		return nil, err
	}
	w, h, _ := b.ScreenSize()

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := (y*w + x) * 4
			// Windows 32bpp DIB 是 B,G,R,X (小端)
			img.SetRGBA(x, y, color.RGBA{B: buf[i], G: buf[i+1], R: buf[i+2], A: 255})
		}
	}

	tw, th := w, h
	if opts.MaxWidth > 0 && tw > opts.MaxWidth {
		th = th * opts.MaxWidth / tw
		tw = opts.MaxWidth
	}
	if opts.MaxHeight > 0 && th > opts.MaxHeight {
		tw = tw * opts.MaxHeight / th
		th = opts.MaxHeight
	}
	if tw != w || th != h {
		img = scaleNearestWindows(img, tw, th)
	}

	var out bytes.Buffer
	if opts.Format == "png" {
		err = png.Encode(&out, img)
	} else {
		q := opts.Quality
		if q < 1 || q > 100 {
			q = 75
		}
		err = jpeg.Encode(&out, img, &jpeg.Options{Quality: q})
	}
	if err != nil {
		return nil, fmt.Errorf("编码 %s 失败: %w", opts.Format, err)
	}
	return out.Bytes(), nil
}

func scaleNearestWindows(src *image.RGBA, nw, nh int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	for y := 0; y < nh; y++ {
		sy := y * sh / nh
		for x := 0; x < nw; x++ {
			dst.SetRGBA(x, y, src.RGBAAt(x*sw/nw, sy))
		}
	}
	return dst
}

func sendInputOne(in winInput) error {
	n, _, callErr := procSendInput.Call(1, uintptr(unsafe.Pointer(&in)), uintptr(unsafe.Sizeof(in)))
	if n == 0 {
		if callErr != nil && callErr.Error() != "The operation completed successfully." {
			return fmt.Errorf("SendInput: %v", callErr)
		}
		return fmt.Errorf("SendInput 失败")
	}
	return nil
}

func (b *windowsBackend) MouseMove(x, y int) error {
	w, h, err := b.ScreenSize()
	if err != nil {
		return err
	}
	if x < 0 || y < 0 || x >= w || y >= h {
		return fmt.Errorf("坐标越界: (%d,%d)", x, y)
	}
	in := winInput{Type: inputMouse}
	in.Union.Mi = mouseInput{
		Dx:      int32(x * 65535 / (w - 1)),
		Dy:      int32(y * 65535 / (h - 1)),
		DwFlags: mouseeventfMove | mouseeventfAbsolute,
	}
	return sendInputOne(in)
}

var winButtons = map[string]struct{ down, up uint32 }{
	"left":   {mouseeventfLeftDown, mouseeventfLeftUp},
	"right":  {mouseeventfRightDown, mouseeventfRightUp},
	"middle": {mouseeventfMiddleDown, mouseeventfMiddleUp},
}

func (b *windowsBackend) MouseButton(button string, down bool) error {
	if strings.HasPrefix(button, "wheel") {
		delta := int32(120)
		if button == "wheeldown" {
			delta = -120
		}
		in := winInput{Type: inputMouse}
		in.Union.Mi = mouseInput{MouseData: uint32(delta), DwFlags: mouseeventfWheel}
		return sendInputOne(in)
	}
	spec, ok := winButtons[button]
	if !ok {
		return fmt.Errorf("未知鼠标键 %q", button)
	}
	in := winInput{Type: inputMouse}
	if down {
		in.Union.Mi.DwFlags = spec.down
	} else {
		in.Union.Mi.DwFlags = spec.up
	}
	return sendInputOne(in)
}

// MouseMoveRel 相对位移 (SendInput 不带 MOUSEEVENTF_ABSOLUTE 时 Dx/Dy 即相对量)。
// 游戏指针锁定场景必须用这个, 绝对定位会被吞掉。
func (b *windowsBackend) MouseMoveRel(dx, dy int) error {
	in := winInput{Type: inputMouse}
	in.Union.Mi = mouseInput{Dx: int32(dx), Dy: int32(dy), DwFlags: mouseeventfMove}
	return sendInputOne(in)
}

// Flush: SendInput 本身是同步系统调用, 无需额外 round-trip。
func (b *windowsBackend) Flush() error { return nil }

func (b *windowsBackend) Wheel(delta int) error {
	button := "wheelup"
	if delta < 0 {
		button = "wheeldown"
	}
	return b.MouseButton(button, true)
}

func vkFor(key string) (uint16, error) {
	k := strings.ToLower(strings.TrimSpace(key))
	if v, ok := winNamedVK[k]; ok {
		return v, nil
	}
	if len(k) == 1 {
		c := k[0]
		if c >= 'a' && c <= 'z' {
			return uint16(c - 'a' + 'A'), nil
		}
		if c >= '0' && c <= '9' {
			return uint16(c), nil
		}
	}
	return 0, fmt.Errorf("未知键名 %q", key)
}

var winNamedVK = map[string]uint16{
	"space": 0x20, "backspace": 0x08, "tab": 0x09, "enter": 0x0d, "return": 0x0d,
	"shift": 0x10, "ctrl": 0x11, "control": 0x11, "alt": 0x12,
	"esc": 0x1b, "escape": 0x1b, "insert": 0x2d, "delete": 0x2e,
	"home": 0x24, "end": 0x23, "pageup": 0x21, "pagedown": 0x22,
	"up": 0x26, "down": 0x28, "left": 0x25, "right": 0x27,
	"capslock": 0x14, "numlock": 0x90, "scrolllock": 0x91,
}

func (b *windowsBackend) KeyDown(key string) error { return b.keyEvent(key, false) }
func (b *windowsBackend) KeyUp(key string) error   { return b.keyEvent(key, true) }

func (b *windowsBackend) keyEvent(key string, up bool) error {
	vk, err := vkFor(key)
	if err != nil {
		return err
	}
	in := winInput{Type: inputKeyboard}
	in.Union.Ki.WVk = vk
	if up {
		in.Union.Ki.DwFlags = keyeventfKeyUp
	}
	return sendInputOne(in)
}

// F1-F12 (与 keysym.go 同名映射对齐, Windows VK_F1=0x70)。
func init() {
	for i := 1; i <= 12; i++ {
		winNamedVK[fmt.Sprintf("f%d", i)] = uint16(0x70 + i - 1)
	}
}
