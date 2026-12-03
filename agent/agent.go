// Package agent 提供 Gox 的「被控端」能力: 系统级截屏 + 输入注入。
//
// 设计取向与 gfx/native.go 保持一致:
//   - 零 cgo: Linux 走 xgb/xtest 纯协议, Windows 走 syscall, 其余平台诚实降级;
//   - 平台差异压进 Backend 接口, JS 侧只认一套 API;
//   - 能力缺失不返回假数据 —— canIUse() 事前判, 调用失败带 errCode。
//
// JS 侧模块名: gx/agent
package agent

import (
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"

	"github.com/14752222/Gox/object"
)

// ===== 常量: 能力 ID =====

const (
	CapScreen    = "screen.capture"   // 系统级截屏
	CapMouse     = "input.mouse"      // 鼠标移动 / 按键 / 滚轮
	CapKeyboard  = "input.keyboard"   // 键盘按下 / 抬起
	CapDisplay   = "display.info"     // 屏幕尺寸查询
)

// CaptureOptions 是 captureScreen 的选项。
type CaptureOptions struct {
	Format     string // "jpeg" (默认) 或 "png"
	Quality    int    // JPEG 质量 1-100, 默认 75
	MaxWidth   int    // >0 时按宽度等比缩放, 0 表示原尺寸
	MaxHeight  int    // >0 时按高度等比缩放 (与 MaxWidth 同时给时取较小缩放比)
}

// Backend 是各平台必须实现的契约。
//
// 与 gfx.NativeHost 不同, 这里不需要 Pending/Resolve 回填通道: 截屏与输入
// 注入都是同步可得的系统调用, 异步只发生在 JS 层 (重编码放 goroutine)。
type Backend interface {
	Capabilities() []string
	Available() bool
	ScreenSize() (int, int, error)
	Capture(opts CaptureOptions) ([]byte, error) // 返回已编码的 JPEG/PNG 字节
	// CaptureRaw 返回原始 BGRX (X11 LSBFirst TrueColor 原生布局) 像素,
	// 供 ffmpeg bgr0 直接消费 —— 视频流管线跳过 Go 层 RGBA 转换的关键。
	// 各平台应尽量返回 w*h*4 字节; 不够则上层丢弃该帧。
	CaptureRaw(w, h int) ([]byte, error)
	// CaptureRawInto 把帧写入调用方提供的缓冲 (不足则扩容返回新切片)。
	// 视频流热路径用它复用缓冲, 消除每帧 8-33MB 的 Go 堆分配。
	CaptureRawInto(dst []byte, w, h int) ([]byte, error)
	MouseMove(x, y int) error
	MouseMoveRel(dx, dy int) error               // 相对位移 —— FPS 游戏指针锁定场景必需
	MouseButton(button string, down bool) error // "left"/"middle"/"right"/"wheelup"/"wheeldown"
	Wheel(delta int) error                       // 正数向上, 负数向下
	KeyDown(key string) error
	KeyUp(key string) error
	Flush() error                                // 显式同步; 游戏循环不必调用
}

var backend = newPlatformBackend()

func init() {
	object.RegisterBuiltinModule("gx/agent", func() map[string]object.Value {
		return map[string]object.Value{
			"capabilities":      object.NewBuiltin("capabilities", jsCapabilities),
			"canIUse":           object.NewBuiltin("canIUse", jsCanIUse),
			"screenSize":        object.NewBuiltin("screenSize", jsScreenSize),
			"captureScreen":     object.NewBuiltin("captureScreen", jsCaptureScreen),
			"captureScreenSync": object.NewBuiltin("captureScreenSync", jsCaptureScreenSync),
			"encoderInfo":       object.NewBuiltin("encoderInfo", jsEncoderInfo),
			"createVideoStream": object.NewBuiltin("createVideoStream", jsCreateVideoStream),
			"createImageDecoder": object.NewBuiltin("createImageDecoder", jsCreateImageDecoder),
			"mouseMove":         object.NewBuiltin("mouseMove", jsMouseMove),
			"mouseMoveRel":      object.NewBuiltin("mouseMoveRel", jsMouseMoveRel),
			"flushInput":        object.NewBuiltin("flushInput", jsFlushInput),
			"mouseClick":        object.NewBuiltin("mouseClick", jsMouseClick),
			"mouseDown":         object.NewBuiltin("mouseDown", jsMouseDown),
			"mouseUp":           object.NewBuiltin("mouseUp", jsMouseUp),
			"wheel":             object.NewBuiltin("wheel", jsWheel),
			"keyPress":          object.NewBuiltin("keyPress", jsKeyPress),
			"keyDown":           object.NewBuiltin("keyDown", jsKeyDown),
			"keyUp":             object.NewBuiltin("keyUp", jsKeyUp),
			"typeText":          object.NewBuiltin("typeText", jsTypeText),
			"inputBatch":        object.NewBuiltin("inputBatch", jsInputBatch),
		}
	})
}

// ===== JS 绑定 =====

func jsCapabilities(args ...object.Value) object.Value {
	caps := backend.Capabilities()
	// 视频流 = 系统截屏 + ffmpeg 编码器; 两者都具备才宣告可用。
	if backend.Available() && len(probeCodecs()) > 0 {
		caps = append(caps, CapVideoStream)
	}
	vals := make([]object.Value, 0, len(caps))
	for _, c := range caps {
		vals = append(vals, object.NewString(c))
	}
	return object.NewArray(vals)
}

func jsCanIUse(args ...object.Value) object.Value {
	if len(args) == 0 {
		return object.NewBoolean(backend.Available())
	}
	name := strings.ToLower(strings.TrimSpace(valueStr(args[0])))
	if name == "" {
		return object.FalseSingleton
	}
	for _, c := range backend.Capabilities() {
		if c == name || strings.HasPrefix(c, name+".") {
			return object.TrueSingleton
		}
	}
	return object.FalseSingleton
}

func jsScreenSize(args ...object.Value) object.Value {
	w, h, err := backend.ScreenSize()
	if err != nil {
		return agentErr("unavailable", "screenSize: %v", err)
	}
	o := object.NewObject()
	o.SetProperty("width", object.NewNumber(float64(w)))
	o.SetProperty("height", object.NewNumber(float64(h)))
	return o
}

// jsCaptureScreen 异步截屏: 编码在 goroutine 里做, 结果经 0ms 定时器投回主线程。
// 之所以不让 goroutine 直接 Resolve: Promise.Resolve 会同步跑 then 回调,
// 而 JS 只能在主线程执行 (与 gfx/native.go 的线程纪律同源)。
func jsCaptureScreen(args ...object.Value) object.Value {
	p := object.NewPromise()
	opts := parseCaptureOptions(args)
	go func() {
		data, err := backend.Capture(opts)
		postToLoop(func() {
			if err != nil {
				p.Reject(jsAgentErr("platform-error", "captureScreen: %v", err))
				return
			}
			p.Resolve(object.NewString(base64.StdEncoding.EncodeToString(data)))
		})
	}()
	return p
}

// jsCaptureScreenSync 是同步版本 (脚本不想等 Promise 时用, 会阻塞 GUI 线程)。
func jsCaptureScreenSync(args ...object.Value) object.Value {
	opts := parseCaptureOptions(args)
	data, err := backend.Capture(opts)
	if err != nil {
		return agentErr("platform-error", "captureScreenSync: %v", err)
	}
	return object.NewString(base64.StdEncoding.EncodeToString(data))
}

func jsMouseMove(args ...object.Value) object.Value {
	x, y := valueInt(arg(args, 0)), valueInt(arg(args, 1))
	if err := backend.MouseMove(x, y); err != nil {
		return agentErr("platform-error", "mouseMove: %v", err)
	}
	return object.TrueSingleton
}

// jsMouseMoveRel 相对位移。游戏 (指针锁定 / FPS) 必须用它 ——
// 绝对坐标在游戏里会被指针锁定吞掉或造成准星跳变。
func jsMouseMoveRel(args ...object.Value) object.Value {
	dx, dy := valueInt(arg(args, 0)), valueInt(arg(args, 1))
	if err := backend.MouseMoveRel(dx, dy); err != nil {
		return agentErr("platform-error", "mouseMoveRel: %v", err)
	}
	return object.TrueSingleton
}

// jsFlushInput 把已投递的输入请求刷到系统 (仅在需要确认送达时用;
// 游戏热路径不要调 —— 它至少花一个 X round-trip)。
func jsFlushInput(args ...object.Value) object.Value {
	if err := backend.Flush(); err != nil {
		return agentErr("platform-error", "flushInput: %v", err)
	}
	return object.TrueSingleton
}

func jsMouseClick(args ...object.Value) object.Value {
	btn := "left"
	if a := arg(args, 0); a != nil {
		btn = strings.ToLower(valueStr(a))
	}
	downErr := backend.MouseButton(btn, true)
	upErr := backend.MouseButton(btn, false)
	if downErr != nil {
		return agentErr("platform-error", "mouseClick: %v", downErr)
	}
	if upErr != nil {
		return agentErr("platform-error", "mouseClick: %v", upErr)
	}
	return object.TrueSingleton
}

func jsMouseDown(args ...object.Value) object.Value {
	return mouseButtonWith(args, true, "mouseDown")
}

func jsMouseUp(args ...object.Value) object.Value {
	return mouseButtonWith(args, false, "mouseUp")
}

func mouseButtonWith(args []object.Value, down bool, api string) object.Value {
	btn := "left"
	if a := arg(args, 0); a != nil {
		btn = strings.ToLower(valueStr(a))
	}
	if err := backend.MouseButton(btn, down); err != nil {
		return agentErr("platform-error", "%s: %v", api, err)
	}
	return object.TrueSingleton
}

func jsWheel(args ...object.Value) object.Value {
	delta := valueInt(arg(args, 0))
	if delta == 0 {
		delta = 1
	}
	if err := backend.Wheel(delta); err != nil {
		return agentErr("platform-error", "wheel: %v", err)
	}
	return object.TrueSingleton
}

func jsKeyDown(args ...object.Value) object.Value {
	key := strings.TrimSpace(valueStr(arg(args, 0)))
	if key == "" {
		return agentErr("invalid-arg", "keyDown: 缺少键名")
	}
	if err := backend.KeyDown(key); err != nil {
		return agentErr("platform-error", "keyDown(%q): %v", key, err)
	}
	return object.TrueSingleton
}

func jsKeyUp(args ...object.Value) object.Value {
	key := strings.TrimSpace(valueStr(arg(args, 0)))
	if key == "" {
		return agentErr("invalid-arg", "keyUp: 缺少键名")
	}
	if err := backend.KeyUp(key); err != nil {
		return agentErr("platform-error", "keyUp(%q): %v", key, err)
	}
	return object.TrueSingleton
}

func jsKeyPress(args ...object.Value) object.Value {
	key := strings.TrimSpace(valueStr(arg(args, 0)))
	seq := splitKeyCombo(key)
	if len(seq) == 0 {
		return agentErr("invalid-arg", "keyPress: 缺少键名")
	}
	for _, k := range seq {
		if err := backend.KeyDown(k); err != nil {
			return agentErr("platform-error", "keyPress(%q): %v", key, err)
		}
	}
	for i := len(seq) - 1; i >= 0; i-- {
		if err := backend.KeyUp(seq[i]); err != nil {
			return agentErr("platform-error", "keyPress(%q): %v", key, err)
		}
	}
	return object.TrueSingleton
}

// jsInputBatch 批量执行输入事件: 一次跨语言调用完成 N 个操作,
// 适合高频游戏输入 (鼠标移动 + 按键) —— 避免每个事件都过一次 JS→Go 边界。
//
// 用法: inputBatch([
//   {op:"mouseMoveRel", dx:10, dy:-3},
//   {op:"keyDown", key:"w"},
//   {op:"keyUp", key:"w"},
// ])
// 返回 true; 遇错立即返回 TypeError (已执行的操作不可回滚)。
func jsInputBatch(args ...object.Value) object.Value {
	arr, ok := arg(args, 0).(*object.Array)
	if !ok {
		return agentErr("invalid-arg", "inputBatch: 需要一个数组")
	}
	for i := 0; i < len(arr.Elements); i++ {
		item, ok := arr.Elements[i].(*object.Object)
		if !ok {
			return agentErr("invalid-arg", "inputBatch[%d]: 需要对象", i)
		}
		op := strings.ToLower(valueStr(prop(item, "op")))
		var err error
		switch op {
		case "mousemove":
			err = backend.MouseMove(valueInt(prop(item, "x")), valueInt(prop(item, "y")))
		case "mousemoverel":
			err = backend.MouseMoveRel(valueInt(prop(item, "dx")), valueInt(prop(item, "dy")))
		case "mousedown":
			err = backend.MouseButton(strings.ToLower(valueStr(prop(item, "button"))), true)
		case "mouseup":
			err = backend.MouseButton(strings.ToLower(valueStr(prop(item, "button"))), false)
		case "click":
			btn := strings.ToLower(valueStr(prop(item, "button")))
			if btn == "" {
				btn = "left"
			}
			if e := backend.MouseButton(btn, true); e != nil {
				err = e
			} else {
				err = backend.MouseButton(btn, false)
			}
		case "wheel":
			err = backend.Wheel(valueInt(prop(item, "delta")))
		case "keydown":
			err = backend.KeyDown(strings.ToLower(valueStr(prop(item, "key"))))
		case "keyup":
			err = backend.KeyUp(strings.ToLower(valueStr(prop(item, "key"))))
		case "flush":
			err = backend.Flush()
		default:
			return agentErr("invalid-arg", "inputBatch[%d]: 未知 op %q", i, op)
		}
		if err != nil {
			return agentErr("platform-error", "inputBatch[%d] (%s): %v", i, op, err)
		}
	}
	return object.TrueSingleton
}

// prop 从对象取属性, 缺失返回 nil (valueStr/valueInt 已能安全处理 nil)。
func prop(o *object.Object, name string) object.Value {
	v, _ := o.GetProperty(name)
	return v
}

func jsTypeText(args ...object.Value) object.Value {
	text := valueStr(arg(args, 0))
	for _, r := range text {
		key := string(r)
		if r == ' ' {
			key = "space"
		}
		if err := backend.KeyDown(key); err != nil {
			return agentErr("platform-error", "typeText: 无法输入 %q: %v", key, err)
		}
		if err := backend.KeyUp(key); err != nil {
			return agentErr("platform-error", "typeText: 无法输入 %q: %v", key, err)
		}
	}
	return object.TrueSingleton
}

// ===== 辅助 =====

// splitKeyCombo 把 "ctrl+shift+a" 拆成按键序列; 保留 "+" 本身作为独立键。
func splitKeyCombo(key string) []string {
	if key == "" {
		return nil
	}
	parts := strings.Split(strings.ToLower(key), "+")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func parseCaptureOptions(args []object.Value) CaptureOptions {
	opts := CaptureOptions{Format: "jpeg", Quality: 75}
	if len(args) == 0 {
		return opts
	}
	o, ok := args[0].(*object.Object)
	if !ok {
		return opts
	}
	if v, ok := o.GetProperty("format"); ok {
		f := strings.ToLower(valueStr(v))
		if f == "jpeg" || f == "jpg" || f == "png" {
			opts.Format = f
		}
	}
	if v, ok := o.GetProperty("quality"); ok {
		q := valueInt(v)
		if q >= 1 && q <= 100 {
			opts.Quality = q
		}
	}
	if v, ok := o.GetProperty("maxWidth"); ok {
		if n := valueInt(v); n > 0 {
			opts.MaxWidth = n
		}
	}
	if v, ok := o.GetProperty("maxHeight"); ok {
		if n := valueInt(v); n > 0 {
			opts.MaxHeight = n
		}
	}
	return opts
}

func arg(args []object.Value, i int) object.Value {
	if i < len(args) {
		return args[i]
	}
	return nil
}

func valueStr(v object.Value) string {
	switch x := v.(type) {
	case *object.String:
		return x.Value
	case *object.Number:
		return strconv.FormatFloat(x.Value, 'f', -1, 64)
	case *object.Boolean:
		if x.Value {
			return "true"
		}
		return "false"
	case *object.Null:
		return "null"
	case *object.Undefined:
		return "undefined"
	}
	return ""
}

func valueInt(v object.Value) int {
	switch x := v.(type) {
	case *object.Number:
		return int(x.Value)
	case *object.String:
		n, _ := strconv.Atoi(x.Value)
		return n
	case *object.Boolean:
		if x.Value {
			return 1
		}
		return 0
	}
	return 0
}

// agentErr 造一个同步抛出的错误 (与 stdlib 的 NewTypeError 同一约定)。
func agentErr(code, format string, args ...interface{}) object.Value {
	return object.NewTypeError("gx/agent [%s]: %s", code, fmt.Sprintf(format, args...))
}

// jsAgentErr 造一个 Promise.reject 的错误对象 (形状与 gfx.NativeError.toJS 一致)。
func jsAgentErr(code, format string, args ...interface{}) object.Value {
	o := object.NewObject()
	msg := fmt.Sprintf(format, args...)
	o.SetProperty("errCode", object.NewString(code))
	o.SetProperty("errMsg", object.NewString(msg))
	o.SetProperty("name", object.NewString(code))
	o.SetProperty("message", object.NewString(msg))
	return o
}

// postToLoop 把回调投递回 JS 主线程 (0ms 定时器, 与 WebSocket 模块同构)。
func postToLoop(fn func()) {
	object.GlobalScheduler().SetTimeout(object.NewBuiltin("__agent_post", func(args ...object.Value) object.Value {
		fn()
		return object.UndefinedSingleton
	}), 0)
}
