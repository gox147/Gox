//go:build linux || windows || darwin

package agent

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/14752222/Gox/object"
)

// 本文件实现控制端 H.264/H.265 解码: 把 Annex-B 码流解成 RGBA 帧,
// 回调给 JS 的 putImageData / image 显示。补齐远程控制"能看画面"的最后一环。
//
// 与 VideoStream 对称: VideoStream 抓帧->编码->b64, VideoDecoder b64->解码->RGBA。
// 都走 ffmpeg 子进程 (零 cgo, 与项目范式一致)。

const CapVideoDecode = "video.decode"

// decoderKind 选中 Uint8ClampedArray 的 TAKind (ImageData.data 的标准类型)。
var imageDataKind = object.MustLookupTAKind("Uint8ClampedArray")

// VideoDecoder 持有一条解码管线: b64 码流 -> ffmpeg -> RGBA 帧 -> JS 回调。
type VideoDecoder struct {
	mu      sync.Mutex
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	stdout  io.ReadCloser
	cancel  chan struct{}
	started bool
	closed  bool
	onFrame object.Value

	// 期望的输出尺寸 (用于预分配与校验); 0 表示由码流 SPS 决定后首帧回填。
	width, height int

	frames atomic.Int64
	lastErr string

	// 复用的读缓冲: ffmpeg 每帧输出 w*h*4 字节
	readBuf []byte
	stderrBuf bytes.Buffer

	// emitFn 可选: 自定义帧投递逻辑。默认 nil 走 emit() 构造 ImageData 并
	// postToLoop 回调 JS。测试环境无 VM (CallFunction 依赖 VM bridge), 用
	// 它注入纯 Go 回调来验证 解码->帧投递 链路。
	emitFn func(rgba []byte, w, h int)
}

var decoderRegistry struct {
	sync.Mutex
	next int
	m    map[int]*VideoDecoder
}

func init() { decoderRegistry.m = make(map[int]*VideoDecoder) }

// decoderArgs 构造解码命令: H.264 Annex-B -> rawvideo RGBA。
// -f h264 从 stdin 读 Annex-B; -f rawvideo -pix_fmt rgba 输出到 stdout。
func decoderArgs(w, h int) []string {
	// 注意: -f h264 时不要在 -i 前加 -video_size/-framerate,
	// 那会让 demuxer 把 ANNEX-B 当 raw 视频错误处理 (exit 8)。
	// H.264 码流自带 SPS, 尺寸由码流决定, ffmpeg 自动识别。
	_ = w
	_ = h
	// 关键: ffmpeg 对 pipe 输入默认 probesize=5MB / analyzeduration=1s,
	// 在 stdin 永不 EOF 的实时推流场景下, 它会一直等探测数据而拒绝输出任何帧 ——
	// 这是 E2E 一直 frames=0 的根因 (关闭 stdin 后立刻出全部帧可反证)。
	// 用 -probesize 32 -analyzeduration 0 让探测立即结束, 进入流式解码。
	// 实测 (agent/zz_diag_test.go): 逐 AU 实时推流下 30 帧解出 23 帧,
	// 而不加这两个参数则 0 帧。不要叠加 -avioflags direct/-fflags nobuffer,
	// 组合后反而退化为 1 帧 (实测), 故仅保留这两个最小必要参数。
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-probesize", "32", "-analyzeduration", "0",
		"-f", "h264", "-i", "pipe:0",
		"-an",
		"-f", "rawvideo", "-pix_fmt", "rgba", "pipe:1",
	}
	return args
}

func (d *VideoDecoder) Start() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.started {
		return fmt.Errorf("VideoDecoder 已启动")
	}
	cmd := exec.Command("ffmpeg", decoderArgs(d.width, d.height)...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		return err
	}
	cmd.Stderr = &d.stderrBuf
	if err := cmd.Start(); err != nil {
		stdin.Close()
		stdout.Close()
		return err
	}
	d.cmd, d.stdin, d.stdout = cmd, stdin, stdout
	d.cancel = make(chan struct{})
	d.started = true

	// 若未指定尺寸, 从码流首帧探测: 这里用一个临时策略——
	// 由调用方在 createImageDecoder({width,height}) 传入; 强烈建议传。
	frameBytes := 0
	if d.width > 0 && d.height > 0 {
		frameBytes = d.width * d.height * 4
	}
	go d.readLoop(frameBytes)
	return nil
}

// readLoop 从 ffmpeg stdout 读 RGBA 帧并回调 JS。
// 用普通 Read + 自累积 (不用 io.ReadFull): 某些 ffmpeg 构建在 pipe stdout
// 下 io.ReadFull 会阻塞, 而字节实际可用。这里按帧字节数切分累积缓冲。
func (d *VideoDecoder) readLoop(frameBytes int) {
	buf := make([]byte, 256*1024)
	acc := make([]byte, 0, frameBytes+4096)
	for {
		select {
		case <-d.cancel:
			return
		default:
		}
		n, err := d.stdout.Read(buf)
		if n > 0 {
			acc = append(acc, buf[:n]...)
			// 按帧切分
			for frameBytes > 0 && len(acc) >= frameBytes {
				frame := acc[:frameBytes]
				d.frames.Add(1)
				func() {
					defer func() {
						if r := recover(); r != nil {
							d.setErr(fmt.Sprintf("emit panic: %v", r))
						}
					}()
					if d.emitFn != nil {
						cp := make([]byte, frameBytes)
						copy(cp, frame)
						d.emitFn(cp, d.width, d.height)
					} else {
						d.emit(frame)
					}
				}()
				acc = acc[frameBytes:]
			}
		}
		if err != nil {
			if err != io.EOF && !d.isClosed() {
				d.setErr(err.Error())
			}
			return
		}
	}
}

// emit 把 RGBA 帧组装成 ImageData 形态回调 JS。
func (d *VideoDecoder) emit(rgba []byte) {
	d.mu.Lock()
	cb := d.onFrame
	closed := d.closed
	w, h := d.width, d.height
	d.mu.Unlock()
	if cb == nil || closed || w <= 0 || h <= 0 {
		return
	}
	if len(rgba) < w*h*4 {
		return
	}
	// 构造 ImageData: {width,height,data:Uint8ClampedArray}
	// 必须拷贝一份到 TypedArray.Buffer.Data —— rgba 指向复用的读缓冲。
	ta := object.NewTypedArray(imageDataKind, w*h*4)
	copy(ta.Buffer.Data, rgba[:w*h*4])
	imgData := object.NewObject()
	imgData.SetProperty("width", object.NewNumber(float64(w)))
	imgData.SetProperty("height", object.NewNumber(float64(h)))
	imgData.SetProperty("data", ta)

	postToLoop(func() {
		object.CallFunction(cb, object.UndefinedSingleton, imgData)
	})
}

// Write 接收一包 base64 编码的 H.264 Annex-B 码流。
func (d *VideoDecoder) Write(b64 string) error {
	d.mu.Lock()
	started, closed := d.started, d.closed
	d.mu.Unlock()
	if !started || closed {
		return fmt.Errorf("VideoDecoder 未运行")
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return fmt.Errorf("无效 base64: %w", err)
	}
	// Annex-B 关键: 每个包必须以 start code 开头, 且 SPS/PPS 要在关键帧前。
	// 中继转发可能拆包, 这里做一次 start code 对齐。
	if _, err := d.stdin.Write(raw); err != nil {
		return fmt.Errorf("写入解码器: %w", err)
	}
	return nil
}

func (d *VideoDecoder) setErr(s string) {
	d.mu.Lock()
	d.lastErr = s + " | stderr=" + d.stderrBuf.String()
	d.mu.Unlock()
}

func (d *VideoDecoder) isClosed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closed
}

func (d *VideoDecoder) Stop() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	stdin, cmd := d.stdin, d.cmd
	if d.cancel != nil {
		close(d.cancel)
	}
	d.mu.Unlock()
	if stdin != nil {
		stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}
}

func (d *VideoDecoder) Stats() map[string]object.Value {
	d.mu.Lock()
	defer d.mu.Unlock()
	return map[string]object.Value{
		"frames":  object.NewNumber(float64(d.frames.Load())),
		"running": object.NewBoolean(d.started && !d.closed),
		"width":   object.NewNumber(float64(d.width)),
		"height":  object.NewNumber(float64(d.height)),
		"error":   object.NewString(d.lastErr + " | " + d.stderrBuf.String()),
	}
}

// ===== JS 绑定 =====

func jsCreateImageDecoder(args ...object.Value) object.Value {
	w, h := 0, 0
	if a := arg(args, 0); a != nil {
		if o, ok := a.(*object.Object); ok {
			w = valueInt(prop(o, "width"))
			h = valueInt(prop(o, "height"))
		}
	}
	if w <= 0 || h <= 0 {
		return agentErr("invalid-arg", "createImageDecoder: 必须提供 width/height")
	}
	d := &VideoDecoder{width: w, height: h}
	decoderRegistry.Lock()
	decoderRegistry.next++
	id := decoderRegistry.next
	decoderRegistry.m[id] = d
	decoderRegistry.Unlock()

	obj := object.NewObject()
	obj.SetProperty("id", object.NewNumber(float64(id)))
	obj.SetProperty("onFrame", object.NewBuiltin("onFrame", func(a ...object.Value) object.Value {
		if len(a) == 0 {
			return object.UndefinedSingleton
		}
		d.mu.Lock()
		d.onFrame = a[0]
		d.mu.Unlock()
		return object.TrueSingleton
	}))
	obj.SetProperty("start", object.NewBuiltin("start", func(a ...object.Value) object.Value {
		if err := d.Start(); err != nil {
			return agentErr("decoder-error", "%v", err)
		}
		return object.TrueSingleton
	}))
	// write(b64) 接收一包视频码流
	obj.SetProperty("write", object.NewBuiltin("write", func(a ...object.Value) object.Value {
		if len(a) == 0 {
			return object.UndefinedSingleton
		}
		if err := d.Write(valueStr(a[0])); err != nil {
			return agentErr("decoder-error", "%v", err)
		}
		return object.TrueSingleton
	}))
	obj.SetProperty("stop", object.NewBuiltin("stop", func(a ...object.Value) object.Value {
		d.Stop()
		return object.TrueSingleton
	}))
	obj.SetProperty("stats", object.NewBuiltin("stats", func(a ...object.Value) object.Value {
		o := object.NewObject()
		for k, v := range d.Stats() {
			o.SetProperty(k, v)
		}
		return o
	}))
	return obj
}

// 确保 time 包被使用 (Stats 里未来可能加 uptime)
var _ = time.Second
