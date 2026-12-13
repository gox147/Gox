//go:build gpu && linux

package gpu

// Swapchain 端到端 X11 点亮测试 (A 路径硬前提 #2 的**接线级**验证)。
//
// ## 这块验证缺口从哪来
//
// G-1 三轨核销 (docs/gpu-track-audit.md) 一直有一条「swapchain 真机点亮
// 待做」——因为此前所有验证都停在两层: gate 语义用伪句柄钉 (fakeNativeSurface,
// 建链必失败走降级), 离屏像素用 Readback 钉 (TestGPUPresentPixelExact)。
// 中间那层——**真平台窗口 + 真 swapchain 建链 + Present 后像素真的落到
// 窗口上**——无头沙箱验不到, 被整体划进了「真机」。
//
// 实际上它不该整块划过去: wgpu 软件后端在 Linux 上原生支持 Xlib window
// target (hal/software/blit_linux.go, XPutImage 经 goffi dlopen libX11),
// 也就是说**有 X server 就能真点亮**, 只不过走的是软件适配器。本测试把这
// 层接缝在 Xvfb 下钉住: 真窗口 → gpu.New 建链 → Show → XGetImage 读回
// **窗口上**的像素逐点比对。
//
// ## 口径纪律 (与 gpu-track-audit.md 同源)
//
// 本测试证明的是**接线正确性** (建链不降级 + 像素逐点一致), 不是性能:
// 适配器是软件的, 性能口径仍归硬件闸门 (bench-present-4k.sh 硬件行),
// 本测试不产生任何可对外引用的帧率/耗时数字。真机三平台点亮 (win32/
// cocoa 侧, Metal/HWND 句柄形态) 仍属 G-3 硬件覆盖项 —— 本测试只把
// x11 这一行从「纯真机待办」里拆出来。
//
// ## 跳过语义 (G-4 同款纪律)
//
// 无 DISPLAY (无 X server) / 无窗口工厂 / 无适配器 → skip, 不是 pass:
// CI 无 X 环境时本测试不存在, 有 Xvfb 的 job 才算数。

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"os"
	"testing"
	"time"
	"unsafe"

	"github.com/14752222/Gox/gfx"
	_ "github.com/14752222/Gox/gfx/x11" // 注册默认窗口工厂 (init 副作用)
	"github.com/go-webgpu/goffi/ffi"
	"github.com/go-webgpu/goffi/types"
)

// xImageReadback 是 XGetImage 返回的 XImage 结构里测试关心的字段子集,
// 布局对齐 amd64 Linux (LP64) 的 Xlib.h _XImage —— 与 wgpu hal/software
// blit_linux.go 的 ximage 同源 (那边还要 funcs 子结构, 读回侧用不到)。
type xImageReadback struct {
	width          int32          // 0
	height         int32          // 4
	xoffset        int32          // 8
	format         int32          // 12
	data           unsafe.Pointer // 16 (char*) —— 与 uintptr 同布局 (LP64)
	byteOrder      int32          // 24
	bitmapUnit     int32          // 28
	bitmapBitOrder int32          // 32
	bitmapPad      int32          // 36
	depth          int32          // 40
	bytesPerLine   int32          // 44
	bitsPerPixel   int32          // 48
	_pad0          int32          // 52 (对齐 unsigned long)
	redMask        uint64         // 56 (unsigned long on LP64)
	greenMask      uint64         // 64
	blueMask       uint64         // 72
	obdata         uintptr        // 80
}

const (
	ximgZPixmap = 2 // ZPixmap (Xlib.h)
)

// x11TestConn 是测试自己的 Xlib 连接 (与 wgpu blit / xgb 的连接互相独立;
// X 资源 id 服务端全局, 跨客户端引用同一窗口合法)。lib 是 dlopen 库句柄
// (GetSymbol 用它, **不是** Display* —— 两者都是指针但语义无关)。
type x11TestConn struct {
	lib  unsafe.Pointer
	disp uintptr
}

// open 打开 Xlib 显示连接; 失败返回 false (调用方 skip)。
func (c *x11TestConn) open() bool {
	h, err := ffi.LoadLibrary("libX11.so.6")
	if err != nil || h == nil {
		return false
	}
	c.lib = h
	var name unsafe.Pointer // NULL → 读 DISPLAY
	openD := bindX11Fn(h, "XOpenDisplay", types.PointerTypeDescriptor,
		[]*types.TypeDescriptor{types.PointerTypeDescriptor})
	if openD == nil {
		return false
	}
	_, err = ffi.CallFunction(&openD.cif, openD.fn,
		unsafe.Pointer(&c.disp), []unsafe.Pointer{unsafe.Pointer(&name)})
	return err == nil && c.disp != 0
}

// bindX11Fn 与 gfx/x11 的 xlibBind 同款 (测试包不能 import 未导出符号, 照抄)。
func bindX11Fn(h unsafe.Pointer, name string, ret *types.TypeDescriptor,
	args []*types.TypeDescriptor) *struct {
	cif types.CallInterface
	fn  unsafe.Pointer
} {
	sym, err := ffi.GetSymbol(h, name)
	if err != nil || sym == nil {
		return nil
	}
	var cif types.CallInterface
	if err := ffi.PrepareCallInterface(&cif, types.DefaultCall, ret, args); err != nil {
		return nil
	}
	return &struct {
		cif types.CallInterface
		fn  unsafe.Pointer
	}{cif: cif, fn: sym}
}

// windowPixels 用 XGetImage 把窗口 (0,0,w,h) 的像素读回成 RGBA。
// 软件后端 blit 落到窗口的是 BGRA (RGBA→BGRA swizzle + ZPixmap), 这里
// 按 XImage 自带的 masks 解码, 不硬编码字节序。
func windowPixels(lib unsafe.Pointer, disp, win uintptr, w, h int) (*image.RGBA, bool) {
	// 注意: GetSymbol 的第一个参数是 **dlopen 库句柄**, 不是 Display*。
	getImage := bindX11Fn(lib, "XGetImage", types.PointerTypeDescriptor,
		[]*types.TypeDescriptor{
			types.PointerTypeDescriptor, // Display*
			types.PointerTypeDescriptor, // Drawable —— 64 位整型实参按 wgpu blit_linux 同款走 8 字节存储
			types.SInt32TypeDescriptor,  // src_x
			types.SInt32TypeDescriptor,  // src_y
			types.UInt32TypeDescriptor,  // width
			types.UInt32TypeDescriptor,  // height
			types.PointerTypeDescriptor, // plane_mask (unsigned long)
			types.SInt32TypeDescriptor,  // format
		})
	if getImage == nil {
		return nil, false
	}
	var ximg unsafe.Pointer
	d := uintptr(win)
	pl := uintptr(0xFFFFFFFF)
	sx, sy := int32(0), int32(0)
	uw, uh := uint32(w), uint32(h)
	fmt := int32(ximgZPixmap)
	args := []unsafe.Pointer{
		unsafe.Pointer(&disp), unsafe.Pointer(&d),
		unsafe.Pointer(&sx), unsafe.Pointer(&sy),
		unsafe.Pointer(&uw), unsafe.Pointer(&uh),
		unsafe.Pointer(&pl), unsafe.Pointer(&fmt),
	}
	if _, err := ffi.CallFunction(&getImage.cif, getImage.fn,
		unsafe.Pointer(&ximg), args); err != nil || ximg == nil {
		return nil, false
	}
	xi := (*xImageReadback)(ximg)
	if xi.data == nil || xi.bytesPerLine <= 0 {
		return nil, false
	}
	out := image.NewRGBA(image.Rect(0, 0, int(xi.width), int(xi.height)))
	bpp := int(xi.bitsPerPixel) / 8
	if bpp < 3 {
		return nil, false
	}
	line := int(xi.bytesPerLine)
	shifts := func(m uint64) (uint8, uint8) { // (掩码有效位宽, 尾零数)
		s := uint8(0)
		for m != 0 && m&1 == 0 {
			m >>= 1
			s++
		}
		width := uint8(0)
		for m != 0 {
			m >>= 1
			width++
		}
		return width, s
	}
	rw, rs := shifts(xi.redMask)
	gw, gs := shifts(xi.greenMask)
	bw, bs := shifts(xi.blueMask)
	scale := func(v uint64, bits uint8) uint8 {
		if bits == 0 {
			return 0
		}
		max := (uint64(1) << bits) - 1
		return uint8(v * 0xFF / max)
	}
	for y := 0; y < int(xi.height); y++ {
		row := (*[1 << 24]byte)(unsafe.Add(xi.data, uintptr(y*line)))[:uw*uint32(bpp)]
		for x := 0; x < int(xi.width); x++ {
			var px uint64
			for i := 0; i < bpp; i++ {
				px |= uint64(row[x*bpp+i]) << (8 * i) // little-endian LSBFirst
			}
			out.SetRGBA(x, y, color.RGBA{
				R: scale((px&xi.redMask)>>rs, rw),
				G: scale((px&xi.greenMask)>>gs, gw),
				B: scale((px&xi.blueMask)>>bs, bw),
				A: 0xFF,
			})
		}
	}
	return out, true
}

// TestSwapchainX11WindowE2E —— x11 swapchain 真点亮 + 窗口像素逐点验证。
func TestSwapchainX11WindowE2E(t *testing.T) {
	// 进程隔离闸门 (2026-11-19 实测钉住的硬约束): 本测试与其它 gfx/gpu
	// 测试**同进程运行**时, 无论走到哪一段 (哪怕只 goffi LoadLibrary
	// libX11 + 一次失败的 XOpenDisplay), 后续测试必触发 wgpu-software
	// 段错误 (crash 在 cgo/FFI 层, 无 Go 栈; 单独进程连跑 5 次全绿)。
	// 属上游 goffi/wgpu 交互缺陷, 本仓不可修 —— CI 与本地都用独立进程
	// 专跑本测试 (见 gpu-present.yml e2e step), 其余套件进程里恒 skip。
	if os.Getenv("GOX_GPU_X11_E2E") != "1" {
		t.Skip("专用进程测试: 需 GOX_GPU_X11_E2E=1 (独立进程, 不与其它测试同跑)")
	}
	if os.Getenv("DISPLAY") == "" {
		t.Skip("无 X server (DISPLAY 未设) —— 需 Xvfb 环境 (xvfb-run) 或真机")
	}
	if !Available() {
		t.Skip("GPU 呈现路径不可用 (无适配器)")
	}
	// X server 可达性是**环境** (DISPLAY 可能指向死掉的服务器), 探测不到
	// 就 skip; 但可达之后建窗失败是**后端回归**, 必须 Fatal —— 否则 x11
	// 轨建窗逻辑坏了会静默 skip, 闸门失明。
	conn := &x11TestConn{}
	if !conn.open() {
		t.Skip("X server 不可达 / 无 libX11 —— 需 Xvfb (xvfb-run) 或真机")
	}
	f := gfx.DefaultFactory()
	if f == nil {
		t.Skip("无窗口工厂 (gfx/x11 未注册)")
	}

	const wW, wH = 256, 192
	inner, err := f.Create(gfx.WindowConfig{Title: "gox-gpu-swapchain-e2e", Width: wW, Height: wH})
	if err != nil {
		t.Fatalf("建真窗口失败 (X server 可达): %v", err)
	}

	// 1. 建链: 真平台窗口 + 软件适配器 (Xvfb) 应成功, 不许静默降级。
	s, err := New(inner)
	if err != nil {
		t.Fatalf("gpu.New 失败: %v", err)
	}
	if !s.PresentsToWindow() {
		t.Fatalf("swapchain 未建链 (PresentsToWindow=false) —— x11 接线断了: " +
			"软件适配器支持 Xlib window target, 有 X server 就不该降级")
	}

	// 2. 一帧四象限纯色 (四象限纯色帧, 象限中心采样, 避开任何边缘效应)。
	w, h := inner.Size()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	midX, midY := w/2, h/2
	quads := []struct {
		rect  image.Rectangle
		color color.RGBA
	}{
		{image.Rect(0, 0, midX, midY), color.RGBA{R: 0xFF, A: 0xFF}},                   // 左上 红
		{image.Rect(midX, 0, w, midY), color.RGBA{G: 0xFF, A: 0xFF}},                   // 右上 绿
		{image.Rect(0, midY, midX, h), color.RGBA{B: 0xFF, A: 0xFF}},                   // 左下 蓝
		{image.Rect(midX, midY, w, h), color.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0xFF}}, // 右下 白
	}
	for _, q := range quads {
		fillRect(img, q.rect, q.color)
	}

	// 3. GPU 合成 + Present 到原生窗口。
	s.Show(img)

	// 4. 从窗口读回像素逐点比对 (软件后端 Present 同步 XPutImage; 保守起见
	//    留一小段重试窗, 防异步时序 —— 全绿则一次即过)。连接已建 (第 0 步)。
	// 从平台 inner 拿真窗口句柄 (与建链用的同一个): 走 NativeWindowProvider。
	type nwp interface {
		NativeWindowTarget() (gfx.NativeWindowTarget, bool)
	}
	prov, ok := inner.(nwp)
	if !ok {
		t.Fatalf("平台 surface 未实现 NativeWindowProvider —— 接线回归")
	}
	tgt, ok := prov.NativeWindowTarget()
	if !ok || tgt.Display == 0 || tgt.Window == 0 {
		t.Fatalf("平台交不出句柄: tgt=%+v ok=%v", tgt, ok)
	}

	points := []struct {
		pt   image.Point
		want color.RGBA
		name string
	}{
		{image.Pt(midX/2, midY/2), color.RGBA{R: 0xFF, A: 0xFF}, "左上/红"},
		{image.Pt(midX+midX/2, midY/2), color.RGBA{G: 0xFF, A: 0xFF}, "右上/绿"},
		{image.Pt(midX/2, midY+midY/2), color.RGBA{B: 0xFF, A: 0xFF}, "左下/蓝"},
		{image.Pt(midX+midX/2, midY+midY/2), color.RGBA{R: 0xFF, G: 0xFF, B: 0xFF, A: 0xFF}, "右下/白"},
	}
	var got *image.RGBA
	deadline := time.Now().Add(2 * time.Second)
	for {
		var ok bool
		got, ok = windowPixels(conn.lib, tgt.Display, tgt.Window, w, h)
		if ok && snapshotMatches(got, quads) {
			break // 像素已落窗且比对通过
		}
		if time.Now().After(deadline) {
			if got != nil {
				for _, p := range points {
					t.Logf("采样 @%s (%d,%d): 窗口=%v 期望=%v", p.name, p.pt.X, p.pt.Y,
						got.RGBAAt(p.pt.X, p.pt.Y), p.want)
				}
			}
			t.Fatalf("窗口像素读回/比对超时 (2s): ok=%v, got=%v", ok, got != nil)
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, p := range points {
		c := got.RGBAAt(p.pt.X, p.pt.Y)
		if c != p.want {
			t.Fatalf("窗口像素不一致 @%s (%d,%d): 窗口上=%v 期望=%v (整帧见失败输出)",
				p.name, p.pt.X, p.pt.Y, c, p.want)
		}
	}
	// 抽查全帧: 四象限边界内侧逐行扫 32 个点, 防止「采样点恰好对、整帧错」。
	for _, q := range quads {
		cx, cy := (q.rect.Min.X+q.rect.Max.X)/2, (q.rect.Min.Y+q.rect.Max.Y)/2
		for _, off := range []int{-32, -16, 0, 16, 32} {
			x, y := cx+off, cy
			if !image.Pt(x, y).In(q.rect) {
				continue
			}
			if c := got.RGBAAt(x, y); c != q.color {
				t.Fatalf("整帧抽查不一致 @(%d,%d) [象限中心 (%d,%d)]: 窗口上=%v 期望=%v",
					x, y, cx, cy, c, q.color)
			}
		}
	}

	// 5. 呈现后仍在窗口化模式 (不许这一帧触发降级)。
	if !s.PresentsToWindow() {
		t.Fatalf("Show 后 PresentsToWindow=false —— present 过程发生 swapchain 降级")
	}

	// ── 阶段 2: 脏区 ShowRegions 真窗口上屏 (2026-12-09 接入) ──
	//
	// 为什么必须钉这一段: 生产路径走的是 ShowRegions (脏矩形) 而非全帧
	// Show。窗口化脏区路径的合成语义是「LoadOp:Load 保留交换链纹理旧内容 +
	// 逐脏区 scissor 重绘」(backend_wgpu.go ShowRegions) —— 它隐含一个此前
	// 真机口径下没人验过的假设: **Present 后交换链纹理的旧内容在下一帧
	// acquire 时仍然有效**。GPU swapchain 多缓冲轮转下这个假设可能不成立
	// (脏区外的区域会显示另一块 backbuffer 的陈旧内容)。离屏像素 A/B
	// (TestGPUPresentPixelExact) 用的是稳定离屏 target, 钉不到这一层;
	// 只有真窗口读回能验。
	//
	// 口径纪律同阶段 1: 钉接线正确性, 不产生性能数字; 软件适配器兜底口径。
	// 失败表现如果是「脏区外像素陈旧」, 修复方向是把窗口化路径也走全帧
	// 重绘 (或脏区前补一次全帧 blit), 而不是放宽本测试。
	//
	// 帧构造: 保持左上红/右上绿/左下蓝不变, 只把右下白→黄, 用脏区
	// Rect(midX, midY, w, h) 呈现。真窗口上四个象限必须全部正确。
	img2 := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img2, img2.Bounds(), img, img.Bounds().Min, draw.Src) // 继承阶段 1 整帧
	dirty := image.Rect(midX, midY, w, h)
	yellow := color.RGBA{R: 0xFF, G: 0xFF, A: 0xFF}
	fillRect(img2, dirty, yellow)
	s.ShowRegions(img2, []image.Rectangle{dirty})

	var got2 *image.RGBA
	deadline2 := time.Now().Add(2 * time.Second)
	for {
		var ok bool
		got2, ok = windowPixels(conn.lib, tgt.Display, tgt.Window, w, h)
		if ok && frameEquals(got2, img2) {
			break
		}
		if time.Now().After(deadline2) {
			if got2 != nil {
				t.Logf("阶段2窗口读回 @脏区中心(%d,%d): 窗口=%v 期望=%v",
					(midX+w)/2, (midY+h)/2, got2.RGBAAt((midX+w)/2, (midY+h)/2),
					yellow)
				t.Logf("阶段2窗口读回 @未变更区(%d,%d): 窗口=%v 期望=红",
					midX/2, midY/2, got2.RGBAAt(midX/2, midY/2))
			}
			t.Fatalf("脏区 ShowRegions 真窗口像素比对超时 (2s): ok=%v —— 脏区外陈旧内容 = swapchain LoadOp:Load 假设在多缓冲下不成立", ok)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !frameEquals(got2, img2) {
		t.Fatalf("脏区 ShowRegions 真窗口像素不一致 (整帧见失败输出)")
	}
	if !s.PresentsToWindow() {
		t.Fatalf("脏区 present 后 PresentsToWindow=false —— swapchain 降级")
	}

	// ── 阶段 3: resize 重配真窗口上屏 (2026-12-09 接入) ──
	//
	// 为什么必须钉这一段: 窗口化路径的 resize 语义是两段联动的——
	// ① ensureTargets 按 img 新尺寸重建帧缓冲纹理镜像与合成目标
	//    (backend_wgpu.go, 旧 targetView 释放 → 新视图交接);
	// ② acquireSwap 发现 swapW/swapH 与请求尺寸不一致 → Unconfigure +
	//    Configure 重建交换链 (backend_wgpu.go acquireSwap)。
	// ②这条分支此前的真窗口验证从未触达: 阶段 1/2 全程同一尺寸,
	// swapchain 只 Configure 过一次。运行期 resize 是生产窗口的常态
	// (拖拽边缘 / 编程式 ResizeClient), 这条分支若坏了, 表现是 resize
	// 后窗口黑屏或陈旧帧 —— 只能靠真窗口读回验出。
	//
	// 路径: x11 surface 实现 windowController.ResizeClient (ConfigureWindow
	// → ConfigureNotify → s.w/s.h 更新); 事件泵确认新尺寸落地后, Show 一帧
	// 新尺寸图 → swapchain 必须走重配分支 (而非降级) → 真窗口读回整帧。
	//
	// 口径纪律同阶段 1/2: 钉接线正确性, 不产生性能数字; 软件适配器兜底口径。
	// 失败表现若是「PresentsToWindow 变 false」= 重配分支炸了走永久降级
	// (swapBroken), 修复方向是修 acquireSwap 重配, 不许放宽本测试。
	type resizer interface {
		ResizeClient(w, h int)
	}
	resz, ok := inner.(resizer)
	if !ok {
		t.Fatalf("平台 surface 未实现 ResizeClient (windowController) —— x11 接线回归")
	}
	const newW, newH = 200, 150
	resz.ResizeClient(newW, newH)
	// 事件泵: ConfigureNotify 只在有人消费 x11 事件队列时才落到 s.w/s.h
	// (读协程只进 evch, 翻译要等主循环的 waitEvents)。测试没有 gfx 主循环,
	// 自己驱动 WaitEventsWake (waker 可选能力, x11 surface 实现)。
	wkr, hasWaker := inner.(interface {
		WaitEventsWake(time.Duration, <-chan struct{}) bool
	})
	// 等 ConfigureNotify 落地 (x11 事件泵维护 s.w/s.h); 超时说明事件链断了,
	// 是 x11 后端回归, 不是本测试的耐心问题。
	deadline3 := time.Now().Add(2 * time.Second)
	for {
		if hasWaker {
			wkr.WaitEventsWake(2*time.Millisecond, nil)
		}
		cw, ch := inner.Size()
		if cw == newW && ch == newH {
			break
		}
		if time.Now().After(deadline3) {
			t.Fatalf("ResizeClient(%d,%d) 后 inner.Size() 仍是 (%d,%d) —— ConfigureNotify 链路断",
				newW, newH, cw, ch)
		}
		time.Sleep(20 * time.Millisecond)
	}
	// 新尺寸整帧: 上半 青 / 下半 品红 (与阶段 1/2 的四象限颜色区分开,
	// 读回比对不可能被旧帧内容恰好蒙混)。
	img3 := image.NewRGBA(image.Rect(0, 0, newW, newH))
	cyan := color.RGBA{R: 0x00, G: 0xFF, B: 0xFF, A: 0xFF}
	magenta := color.RGBA{R: 0xFF, G: 0x00, B: 0xFF, A: 0xFF}
	fillRect(img3, image.Rect(0, 0, newW, newH/2), cyan)
	fillRect(img3, image.Rect(0, newH/2, newW, newH), magenta)
	s.Show(img3) // 新尺寸 → ensureTargets 重建 + acquireSwap 重配分支

	var got3 *image.RGBA
	deadline4 := time.Now().Add(2 * time.Second)
	for {
		var ok bool
		got3, ok = windowPixels(conn.lib, tgt.Display, tgt.Window, newW, newH)
		if ok && frameEquals(got3, img3) {
			break
		}
		if time.Now().After(deadline4) {
			if got3 != nil {
				t.Logf("阶段3窗口读回 @(%d,%d): 窗口=%v 期望=青",
					newW/2, newH/4, got3.RGBAAt(newW/2, newH/4))
				t.Logf("阶段3窗口读回 @(%d,%d): 窗口=%v 期望=品红",
					newW/2, newH-newH/4, got3.RGBAAt(newW/2, newH-newH/4))
			}
			t.Fatalf("resize 后真窗口像素比对超时 (2s): ok=%v, 读回尺寸=%v",
				ok, func() string {
					if got3 == nil {
						return "nil"
					}
					b := got3.Bounds()
					return fmt.Sprintf("%dx%d", b.Dx(), b.Dy())
				}())
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !frameEquals(got3, img3) {
		t.Fatalf("resize 后真窗口像素不一致 (整帧见失败输出)")
	}
	if !s.PresentsToWindow() {
		t.Fatalf("resize 后 PresentsToWindow=false —— swapchain 重配分支炸了走永久降级 (swapBroken)")
	}

	// ── 阶段 4: swapBroken 运行期永久降级后续帧真窗口 CPU blit 持续出图 ──
	//
	// 为什么必须钉这一段: 4b80e27 的接线硬化承诺「swapBroken 置位后, 之后
	// 每一帧都整帧委托 inner (CPU blit), 不许走离屏渲染 + 空 present 把真
	// 窗口冻在陈旧帧上」。单测 TestSwapchainBrokenFallback 用伪 inner 钉
	// 的是**委托语义** (帧数/帧缓冲同一/脏区无损); 本阶段把同一承诺钉到
	// **真窗口像素**上: 置位降级后连续推两帧内容互换的图, XGetImage 必须
	// 读到后一帧 —— 若降级后续帧没有真上屏, 读回的会是降级前残留或零帧
	// 更新, 逐像素比对必炸。
	//
	// 注入方式: 测试与 backend 同包, 直接置 s.swapBroken = true 并调
	// degradeSwapchain —— 与 acquireSwap 失败分支完全等价 (该分支除置位 +
	// 降级收拾外不做任何其它状态变更; x11 无 NativeWindowCommit,
	// degradeSwapchain 是 no-op, 为语义完整仍调用)。
	//
	// 口径纪律同阶段 1~3: 钉接线正确性, 不产生性能数字; 软件适配器兜底口径。
	s.swapBroken = true
	s.degradeSwapchain()
	if !s.PresentsToWindow() {
		t.Fatalf("降级后 PresentsToWindow=false —— swapBroken 语义是「每帧委托 inner」" +
			"而非拆除 swapchain (回归: wgpuSurf 被意外置 nil)")
	}
	// 降级帧 1: 左半 橙 / 右半 黑; 降级帧 2: 左右互换 —— 两帧内容互换,
	// 排除「读回的恰好是降级前残留 (阶段 3 的青/品红或阶段 2 的黄)」的
	// 蒙混: 只有降级后 CPU blit 真的持续出图, 读回才会等于帧 2。
	// 两半都填**不透明**实色 (A=0xFF): XGetImage 读回窗口像素恒不透明,
	// 若帧缓冲留 alpha=0 透明黑, 逐像素比对会被自家帧构造炸掉 (既有
	// 阶段 1~3 的 quads/fillRect 全部整帧铺满同款纪律)。
	orange := color.RGBA{R: 0xFF, G: 0xA5, A: 0xFF}
	black := color.RGBA{A: 0xFF}
	img4 := image.NewRGBA(image.Rect(0, 0, newW, newH))
	fillRect(img4, image.Rect(0, 0, newW/2, newH), orange)
	fillRect(img4, image.Rect(newW/2, 0, newW, newH), black)
	img5 := image.NewRGBA(image.Rect(0, 0, newW, newH))
	fillRect(img5, image.Rect(0, 0, newW/2, newH), black)
	fillRect(img5, image.Rect(newW/2, 0, newW, newH), orange)
	s.Show(img4) // 降级帧 1: 早退分支委托 inner
	s.Show(img5) // 降级帧 2: 同上, 且内容与帧 1 互换

	var got4 *image.RGBA
	deadline5 := time.Now().Add(2 * time.Second)
	for {
		var ok bool
		got4, ok = windowPixels(conn.lib, tgt.Display, tgt.Window, newW, newH)
		if ok && frameEquals(got4, img5) {
			break
		}
		if time.Now().After(deadline5) {
			if got4 != nil {
				t.Logf("阶段4窗口读回 @左半(%d,%d): 窗口=%v 期望=橙",
					newW/4, newH/2, got4.RGBAAt(newW/4, newH/2))
				t.Logf("阶段4窗口读回 @右半(%d,%d): 窗口=%v 期望=黑",
					newW-newW/4, newH/2, got4.RGBAAt(newW-newW/4, newH/2))
			}
			t.Fatalf("降级后真窗口像素比对超时 (2s): ok=%v —— swapBroken 后续帧没有经 CPU blit 真上屏, 窗口冻在陈旧帧", ok)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !frameEquals(got4, img5) {
		t.Fatalf("降级后真窗口像素不一致 (整帧见失败输出) —— 后续帧未持续出图")
	}
}

// frameEquals 整帧逐像素相等 (RGBAAt, 含边界内全部点)。
func frameEquals(a, b *image.RGBA) bool {
	if a.Bounds() != b.Bounds() {
		return false
	}
	for y := a.Bounds().Min.Y; y < a.Bounds().Max.Y; y++ {
		for x := a.Bounds().Min.X; x < a.Bounds().Max.X; x++ {
			if a.RGBAAt(x, y) != b.RGBAAt(x, y) {
				return false
			}
		}
	}
	return true
}

// fillRect 纯色填充 (不引 image/draw 的遮罩语义, 颜色逐字节确定)。
func fillRect(img *image.RGBA, r image.Rectangle, c color.RGBA) {
	for y := r.Min.Y; y < r.Max.Y; y++ {
		for x := r.Min.X; x < r.Max.X; x++ {
			img.SetRGBA(x, y, c)
		}
	}
}

// snapshotMatches 全帧比对: 四象限逐像素相等 (软件路径无抗锯齿/亚像素,
// 纯色上传 → 全帧逐点一致是唯一正确口径)。
func snapshotMatches(got *image.RGBA, quads []struct {
	rect  image.Rectangle
	color color.RGBA
}) bool {
	for _, q := range quads {
		for y := q.rect.Min.Y; y < q.rect.Max.Y; y++ {
			for x := q.rect.Min.X; x < q.rect.Max.X; x++ {
				if got.RGBAAt(x, y) != q.color {
					return false
				}
			}
		}
	}
	return true
}
