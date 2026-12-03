//go:build linux

package agent

import (
	"bytes"
	"image/jpeg"
	"image/png"
	"os"
	"testing"

	"github.com/jezek/xgb/xproto"
)

func testBackend(t *testing.T) *linuxBackend {
	t.Helper()
	if os.Getenv("DISPLAY") == "" {
		t.Skip("未设置 DISPLAY, 跳过 X11 端到端测试")
	}
	b := newPlatformBackend().(*linuxBackend)
	if err := b.init(); err != nil {
		t.Skipf("X server 不可用: %v", err)
	}
	return b
}

func TestLinuxScreenSize(t *testing.T) {
	b := testBackend(t)
	w, h, err := b.ScreenSize()
	if err != nil {
		t.Fatalf("ScreenSize: %v", err)
	}
	if w <= 0 || h <= 0 {
		t.Fatalf("屏幕尺寸无效: %dx%d", w, h)
	}
	t.Logf("Xvfb 屏幕: %dx%d", w, h)
}

func TestLinuxCaptureJPEG(t *testing.T) {
	b := testBackend(t)
	data, err := b.Capture(CaptureOptions{Format: "jpeg", Quality: 60, MaxWidth: 320})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("JPEG 解码失败: %v", err)
	}
	if img.Bounds().Dx() > 320 {
		t.Errorf("缩放后宽度 %d > 320", img.Bounds().Dx())
	}
	t.Logf("JPEG %d 字节, 尺寸 %dx%d", len(data), img.Bounds().Dx(), img.Bounds().Dy())
}

func TestLinuxCapturePNG(t *testing.T) {
	b := testBackend(t)
	data, err := b.Capture(CaptureOptions{Format: "png"})
	if err != nil {
		t.Fatalf("Capture: %v", err)
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("PNG 解码失败: %v", err)
	}
	if img.Bounds().Dx() <= 0 {
		t.Error("PNG 尺寸无效")
	}
}

func TestLinuxKeyMapping(t *testing.T) {
	b := testBackend(t)
	for _, key := range []string{"a", "ctrl", "enter", "f1"} {
		sym, err := keysymFor(key)
		if err != nil {
			t.Fatal(err)
		}
		code, ok := b.keycodeFor(sym)
		if !ok {
			t.Errorf("键 %q 无对应键码 (Xvfb 键盘映射可能为空?)", key)
			continue
		}
		t.Logf("键 %q -> keysym 0x%x -> keycode %d", key, sym, code)
	}
}

func TestLinuxMouseMove(t *testing.T) {
	b := testBackend(t)
	x, y := 64, 48
	if err := b.MouseMove(x, y); err != nil {
		t.Fatalf("MouseMove: %v", err)
	}
	if err := b.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	reply, err := xproto.QueryPointer(b.conn, b.screen.Root).Reply()
	if err != nil {
		t.Fatalf("QueryPointer: %v", err)
	}
	if int(reply.RootX) != x || int(reply.RootY) != y {
		t.Errorf("鼠标位置 = (%d,%d), 期望 (%d,%d)", reply.RootX, reply.RootY, x, y)
	}
}

// 相对位移是游戏 (指针锁定) 的核心: root=None 时 rootX/rootY 是增量而非绝对坐标。
func TestLinuxMouseMoveRel(t *testing.T) {
	b := testBackend(t)
	if err := b.MouseMove(200, 200); err != nil {
		t.Fatal(err)
	}
	if err := b.Flush(); err != nil {
		t.Fatal(err)
	}
	before, err := xproto.QueryPointer(b.conn, b.screen.Root).Reply()
	if err != nil {
		t.Fatal(err)
	}
	dx, dy := 37, -19
	if err := b.MouseMoveRel(dx, dy); err != nil {
		t.Fatalf("MouseMoveRel: %v", err)
	}
	if err := b.Flush(); err != nil {
		t.Fatal(err)
	}
	after, err := xproto.QueryPointer(b.conn, b.screen.Root).Reply()
	if err != nil {
		t.Fatal(err)
	}
	if int(after.RootX)-int(before.RootX) != dx || int(after.RootY)-int(before.RootY) != dy {
		t.Errorf("相对位移实际 = (%d,%d), 期望 (%d,%d)",
			int(after.RootX)-int(before.RootX), int(after.RootY)-int(before.RootY), dx, dy)
	}
}
