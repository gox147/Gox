//go:build linux || windows || darwin

package agent

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/14752222/Gox/object"
)

// 本文件实现 gx/agent 的「视频流」能力: 把屏幕帧交给 H.264/H.265 编码器,
// 输出 Annex-B 码流交给 JS (再由 WebSocket 发送)。解决 2K/4K 下逐帧 JPEG
// 的编码瓶颈 —— JPEG 4K 约 85ms/帧, H.264 硬编约 3-8ms, 软编约 30ms。

// ===== 能力 ID =====

const CapVideoStream = "video.stream" // H.264/H.265 低延迟视频流

// CodecInfo 描述可用的编码器。
type CodecInfo struct {
	Name     string // 内部编码器名 (ffmpeg), 如 h264_nvenc
	Codec    string // "h264" | "h265"
	Hardware bool   // 是否硬件加速
	Label    string // 人类可读描述
}

// availableCodecs 按优先级排序: 硬编 > 软编。
// 沙箱/无 GPU 环境会回退到 libopenh264, 速度仍显著优于 4K JPEG。
var availableCodecs = []CodecInfo{
	{"h264_nvenc", "h264", true, "NVIDIA NVENC (H.264)"},
	{"h264_qsv", "h264", true, "Intel Quick Sync (H.264)"},
	{"h264_vaapi", "h264", true, "VAAPI (H.264)"},
	{"h264_amf", "h264", true, "AMD AMF (H.264)"},
	{"hevc_nvenc", "h265", true, "NVIDIA NVENC (H.265)"},
	{"hevc_qsv", "h265", true, "Intel Quick Sync (H.265)"},
	{"hevc_vaapi", "h265", true, "VAAPI (H.265)"},
	{"libopenh264", "h264", false, "OpenH264 软编 (H.264)"},
	{"libx264", "h264", false, "x264 软编 (H.264)"},
}

// probeCodecs 探测实际可用的编码器。ffmpeg 编译配置各异, 必须实测。
// 结果缓存: 进程内 ffmpeg 的编码器列表不会变, 避免每次 createVideoStream
// 都 fork+exec 一次 ffmpeg (实测 ~15-30ms 的启动延迟)。
var codecCache struct {
	sync.Once
	list []CodecInfo
}

func probeCodecs() []CodecInfo {
	codecCache.Do(func() {
		cmd := exec.Command("ffmpeg", "-hide_banner", "-encoders")
		out, err := cmd.Output()
		if err != nil {
			return
		}
		text := string(out)
		for _, c := range availableCodecs {
			if !strings.Contains(text, c.Name) {
				continue
			}
			// 关键: "-encoders" 只列出编译进来的编码器, 不代表当前机器能用。
			// NVENC/QSV/VAAPI/AMF 需要对应 GPU 驱动/设备, 无 GPU 环境初始化会
			// 直接失败 (broken pipe), 若被选中则整条流零输出且不会回退 —— 这是
			// 之前 Xvfb 下 frames=0 的根因。对每个硬编做一次真实试编码来确认。
			// 软编 (libopenh264/libx264) 无需探测, 只要编译进来即可用。
			if c.Hardware && !encoderWorks(c) {
				continue
			}
			codecCache.list = append(codecCache.list, c)
		}
		// 极端情况: 硬编都不可用且系统只有硬编 —— 至少保留一个软编兜底。
		if len(codecCache.list) == 0 {
			for _, c := range availableCodecs {
				if !c.Hardware && strings.Contains(text, c.Name) {
					codecCache.list = append(codecCache.list, c)
					break
				}
			}
		}
	})
	return codecCache.list
}

// encoderWorks 用一帧最小 bgr0 输入实际试编码, 确认编码器在当前环境可用。
// 16x16 帧足够触发硬编初始化; 成功输出 >0 字节即认为可用。
func encoderWorks(c CodecInfo) bool {
	const w, h = 16, 16
	args := ffmpegArgs(c, w, h, 1, "100k", 0)
	cmd := exec.Command("ffmpeg", args...)
	in, err := cmd.StdinPipe()
	if err != nil {
		return false
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return false
	}
	// 一帧 bgr0: 每像素 4 字节
	frame := make([]byte, w*h*4)
	in.Write(frame)
	in.Close()
	if err := cmd.Wait(); err != nil {
		return false
	}
	return out.Len() > 0
}

// StreamOptions 是 createVideoStream 的配置。
type StreamOptions struct {
	Width   int    // 输出宽度, 0 = 全屏原生
	Height  int    // 输出高度, 0 = 等比
	Codec   string // "h264" / "h265" / 具体编码器名; 空 = 自动
	Bitrate string // 如 "8M", "12M"; 空按分辨率估算
	FPS     int    // 目标帧率, 默认 30
	Quality int    // CRF/quantizer 提示 1-51, 越小越好; 默认 26
}

// VideoStream 持有一条编码管线。
//
// 数据流: 抓帧 goroutine -> ffmpeg stdin -> stdout -> 分包 goroutine -> JS 回调
// 抓帧与编码并行, 不阻塞 JS 主线程; 回调经 postToLoop 投递。
type VideoStream struct {
	opts StreamOptions

	mu       sync.Mutex
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	cancel   chan struct{}
	started  bool
	closed   bool
	onPacket object.Value // JS 回调函数

	// 统计
	frames     atomic.Int64
	bytes      atomic.Int64
	dropFrames atomic.Int64
	startAt    time.Time
	codecUsed  string
	hwUsed     bool
	errMsg     string
}

var streamRegistry struct {
	sync.Mutex
	next int
	m    map[int]*VideoStream
}

func init() {
	streamRegistry.m = make(map[int]*VideoStream)
}

// selectCodec 选一个实际可用的编码器。
func selectCodec(want string, available []CodecInfo) (CodecInfo, error) {
	if len(available) == 0 {
		return CodecInfo{}, fmt.Errorf("未找到 ffmpeg 或没有任何可用编码器")
	}
	if want != "" {
		for _, c := range available {
			if strings.EqualFold(c.Name, want) || strings.EqualFold(c.Codec, want) {
				return c, nil
			}
		}
		return CodecInfo{}, fmt.Errorf("编码器 %q 不可用", want)
	}
	// 默认优先 H.264 硬编; 没有硬编时选 H.264 软编 (兼容性最好)
	for _, c := range available {
		if c.Codec == "h264" && c.Hardware {
			return c, nil
		}
	}
	for _, c := range available {
		if c.Codec == "h264" {
			return c, nil
		}
	}
	return available[0], nil
}

// estimateBitrate 按分辨率给个合理默认 (H.264 游戏画面)。
func estimateBitrate(w, h, fps int) string {
	px := float64(w*h*fps) / (1920 * 1080 * 30)
	mbps := 4 * px
	if mbps < 2 {
		mbps = 2
	}
	if mbps > 60 {
		mbps = 60
	}
	return fmt.Sprintf("%.0fM", mbps)
}

// ffmpegArgs 构造低延迟编码命令。
func ffmpegArgs(c CodecInfo, w, h, fps int, bitrate string, quality int) []string {
	pixFmt := "bgr0" // X11 LSBFirst TrueColor 32bpp 的内存布局就是 B,G,R,X
	args := []string{
		"-hide_banner", "-loglevel", "error",
		"-f", "rawvideo", "-pix_fmt", pixFmt,
		"-s", fmt.Sprintf("%dx%d", w, h),
		"-framerate", fmt.Sprintf("%d", fps),
		"-i", "pipe:0",
		"-an",
		"-c:v", c.Name,
		"-preset", "ultrafast", // 低延迟优先; NVENC/QSV 会保留该参数
		"-tune", "zerolatency",
		"-bf", "0",
		"-g", fmt.Sprintf("%d", fps*2),
		"-pix_fmt", "yuv420p",
	}
	if bitrate != "" {
		args = append(args, "-b:v", bitrate, "-maxrate", bitrate, "-bufsize", bitrate)
	} else if quality > 0 {
		args = append(args, "-crf", fmt.Sprintf("%d", quality))
	}
	// VAAPI/QSV 需要显式设备; 失败时上层会尝试下一个编码器。
	args = append(args, "-f", "h264", "pipe:1")
	_ = c
	return args
}

// Start 启动编码管线。
func (s *VideoStream) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started {
		return fmt.Errorf("VideoStream 已启动")
	}
	if s.closed {
		return fmt.Errorf("VideoStream 已关闭")
	}

	w, h := s.opts.Width, s.opts.Height
	if w <= 0 || h <= 0 {
		sw, sh, err := backend.ScreenSize()
		if err != nil {
			return err
		}
		if w > 0 {
			sw = w
			sh = w * sh / sw
		} else if h > 0 {
			sh = h
			sw = h * sw / sh
		}
		w, h = sw, sh
	}
	// H.264 要求偶数尺寸
	w &= ^1
	h &= ^1
	if w <= 0 || h <= 0 {
		return fmt.Errorf("无效输出尺寸 %dx%d", w, h)
	}
	// 更新回 opts 供读帧用
	s.opts.Width, s.opts.Height = w, h

	available := probeCodecs()
	codec, err := selectCodec(s.opts.Codec, available)
	if err != nil {
		return err
	}
	bitrate := s.opts.Bitrate
	if bitrate == "" {
		bitrate = estimateBitrate(w, h, s.opts.FPS)
	}
	args := ffmpegArgs(codec, w, h, s.opts.FPS, bitrate, s.opts.Quality)

	cmd := exec.Command("ffmpeg", args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("创建 ffmpeg stdin: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdin.Close()
		return fmt.Errorf("创建 ffmpeg stdout: %w", err)
	}
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		stdin.Close()
		return fmt.Errorf("启动 ffmpeg: %w", err)
	}

	s.cmd = cmd
	s.stdin = stdin
	s.cancel = make(chan struct{})
	s.started = true
	s.startAt = time.Now()
	s.codecUsed = codec.Name
	s.hwUsed = codec.Hardware

	// 抓帧 -> stdin
	go s.captureLoop(w, h)
	// stdout -> JS 回调
	go s.readLoop(stdout)
	return nil
}

// captureLoop 反复抓原始 BGRX 帧写入 ffmpeg。
// 注意: 不在这里做 RGBA 转换 —— X11 原生 BGRX 就是 ffmpeg 的 bgr0 格式,
// 省掉 4K 下约 31ms 的 Go 层逐像素转换。
func (s *VideoStream) captureLoop(w, h int) {
	interval := time.Second / time.Duration(s.opts.FPS)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// 复用缩放缓冲: 1080p/1440p 输出时每帧省下 8-16MB 分配。
	var buf []byte
	defer func() {
		if len(buf) > 0 {
			putScaleBuf(buf)
		}
	}()

	for {
		select {
		case <-s.cancel:
			return
		default:
		}

		var err error
		buf, err = backend.CaptureRawInto(buf, w, h)
		if err != nil {
			s.setErr(err.Error())
			return
		}
		if len(buf) < w*h*4 {
			s.dropFrames.Add(1)
			<-ticker.C
			continue
		}
		if _, err := s.stdin.Write(buf[:w*h*4]); err != nil {
			s.setErr(err.Error())
			return
		}
		s.frames.Add(1)
		<-ticker.C
	}
}

// readLoop 从 ffmpeg stdout 读 Annex-B 码流, 按 access unit 分包回调 JS。
// 注意: buf 在流生命周期内只分配一次 (不是每帧), 池化无收益。
// emit 里的 base64 字符串是跨线程投递必需的独立拷贝 —— 真正的分配削减
// 要靠传输层改用二进制帧 (见 docs/agent-guide.md "传输层优化")。
func (s *VideoStream) readLoop(r io.Reader) {
	buf := make([]byte, 256*1024)
	// 关键: 按 Annex-B access unit 分包。ffmpeg stdout 的 Read 边界与帧
	// 边界无关, 直接 emit 会让解码器拿到半帧 -> 控制端解不出画面。
	splitter := newAUSplitter(func(unit []byte) {
		s.bytes.Add(int64(len(unit)))
		s.emit(unit)
	})
	for {
		n, err := r.Read(buf)
		if n > 0 {
			splitter.Push(buf[:n])
		}
		if err != nil {
			if err == io.EOF {
				splitter.Flush()
			} else if !s.isClosed() {
				s.setErr(err.Error())
			}
			return
		}
	}
}

// emit 把码流投递回 JS 主线程。
func (s *VideoStream) emit(pkt []byte) {
	s.mu.Lock()
	cb := s.onPacket
	closed := s.closed
	s.mu.Unlock()
	if cb == nil || closed {
		return
	}
	data := base64.StdEncoding.EncodeToString(pkt)
	postToLoop(func() {
		object.CallFunction(cb, object.UndefinedSingleton,
			object.NewString(data),
		)
	})
}

func (s *VideoStream) setErr(msg string) {
	s.mu.Lock()
	s.errMsg = msg
	s.mu.Unlock()
}

func (s *VideoStream) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Stop 停止管线并回收进程。
func (s *VideoStream) Stop() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	if s.cancel != nil {
		close(s.cancel)
	}
	stdin := s.stdin
	cmd := s.cmd
	s.mu.Unlock()

	if stdin != nil {
		stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}
}

// Stats 返回运行统计。
func (s *VideoStream) Stats() map[string]object.Value {
	s.mu.Lock()
	defer s.mu.Unlock()
	elapsed := time.Since(s.startAt).Seconds()
	fps := float64(0)
	if elapsed > 0 {
		fps = float64(s.frames.Load()) / elapsed
	}
	return map[string]object.Value{
		"frames":    object.NewNumber(float64(s.frames.Load())),
		"bytes":     object.NewNumber(float64(s.bytes.Load())),
		"dropped":   object.NewNumber(float64(s.dropFrames.Load())),
		"fps":       object.NewNumber(fps),
		"codec":     object.NewString(s.codecUsed),
		"hardware":  object.NewBoolean(s.hwUsed),
		"width":     object.NewNumber(float64(s.opts.Width)),
		"height":    object.NewNumber(float64(s.opts.Height)),
		"running":   object.NewBoolean(s.started && !s.closed),
		"error":     object.NewString(s.errMsg),
	}
}

// ===== JS 绑定 =====

func jsEncoderInfo(args ...object.Value) object.Value {
	codecs := probeCodecs()
	arr := make([]object.Value, 0, len(codecs))
	for _, c := range codecs {
		o := object.NewObject()
		o.SetProperty("name", object.NewString(c.Name))
		o.SetProperty("codec", object.NewString(c.Codec))
		o.SetProperty("hardware", object.NewBoolean(c.Hardware))
		o.SetProperty("label", object.NewString(c.Label))
		arr = append(arr, o)
	}
	o := object.NewObject()
	o.SetProperty("available", object.NewBoolean(len(codecs) > 0))
	o.SetProperty("ffmpeg", object.NewBoolean(hasFFmpeg()))
	o.SetProperty("codecs", object.NewArray(arr))
	return o
}

func hasFFmpeg() bool {
	_, err := exec.LookPath("ffmpeg")
	return err == nil
}

func jsCreateVideoStream(args ...object.Value) object.Value {
	opts := StreamOptions{FPS: 30}
	if a := arg(args, 0); a != nil {
		if o, ok := a.(*object.Object); ok {
			if v, ok := o.GetProperty("width"); ok {
				opts.Width = valueInt(v)
			}
			if v, ok := o.GetProperty("height"); ok {
				opts.Height = valueInt(v)
			}
			if v, ok := o.GetProperty("fps"); ok {
				if n := valueInt(v); n > 0 && n <= 120 {
					opts.FPS = n
				}
			}
			if v, ok := o.GetProperty("codec"); ok {
				opts.Codec = strings.ToLower(valueStr(v))
			}
			if v, ok := o.GetProperty("bitrate"); ok {
				opts.Bitrate = valueStr(v)
			}
			if v, ok := o.GetProperty("quality"); ok {
				if n := valueInt(v); n >= 1 && n <= 51 {
					opts.Quality = n
				}
			}
		}
	}

	s := &VideoStream{opts: opts}
	streamRegistry.Lock()
	streamRegistry.next++
	id := streamRegistry.next
	streamRegistry.m[id] = s
	streamRegistry.Unlock()

	// 对象方法用闭包捕获 *VideoStream (Gox 的 BuiltinMethod 语义)
	obj := object.NewObject()
	obj.SetProperty("id", object.NewNumber(float64(id)))
	obj.SetProperty("onPacket", object.NewBuiltin("onPacket", func(a ...object.Value) object.Value {
		if len(a) == 0 {
			return object.UndefinedSingleton
		}
		s.mu.Lock()
		s.onPacket = a[0]
		s.mu.Unlock()
		return object.TrueSingleton
	}))
	obj.SetProperty("start", object.NewBuiltin("start", func(a ...object.Value) object.Value {
		if err := s.Start(); err != nil {
			return agentErr("stream-error", "%v", err)
		}
		return object.TrueSingleton
	}))
	obj.SetProperty("stop", object.NewBuiltin("stop", func(a ...object.Value) object.Value {
		s.Stop()
		return object.TrueSingleton
	}))
	obj.SetProperty("stats", object.NewBuiltin("stats", func(a ...object.Value) object.Value {
		m := s.Stats()
		o := object.NewObject()
		for k, v := range m {
			o.SetProperty(k, v)
		}
		return o
	}))
	return obj
}
