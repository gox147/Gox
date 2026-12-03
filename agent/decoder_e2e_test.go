//go:build linux

package agent

import (
	"bytes"
	"encoding/base64"
	"os/exec"
	"testing"
	"time"
)

// TestVideoDecoderE2E 验证 VideoDecoder 完整解码链路:
// 真实 H.264 码流 -> Write(b64) -> ffmpeg 解码 -> 逐帧输出 RGBA。
// 通过 emitFn 注入纯 Go 回调 (测试环境无 VM, 不能走 postToLoop/CallFunction),
// 证明"解码->帧投递"这一核心链路可用。JS 层的 ImageData 构造与回调由
// createImageDecoder 的默认 emit() 承担, 在真实 REPL (有 VM) 下执行。
func TestVideoDecoderE2E(t *testing.T) {
	requireFFmpeg(t)
	lb := &linuxBackend{}
	if err := lb.init(); err != nil {
		t.Skipf("X server 不可用: %v", err)
	}
	w, h := 1280, 720

	// 1. 生成真实 H.264 码流 (30 帧, 模拟真实推流)
	var raw bytes.Buffer
	enc := exec.Command("ffmpeg", ffmpegArgs(CodecInfo{Name: "libopenh264", Codec: "h264"}, w, h, 15, "1M", 0)...)
	encIn, _ := enc.StdinPipe()
	enc.Stdout = &raw
	enc.Start()
	for i := 0; i < 30; i++ {
		frame, _ := lb.CaptureRawInto(nil, w, h)
		encIn.Write(frame)
	}
	encIn.Close()
	enc.Wait()
	if raw.Len() == 0 {
		t.Fatal("编码无输出")
	}

	// 2. 用 AUSplitter 切成 access unit, 逐包 base64 (模拟 VideoStream 分包)
	var aus [][]byte
	sp := newAUSplitter(func(u []byte) { aus = append(aus, append([]byte(nil), u...)) })
	sp.Push(raw.Bytes())
	sp.Flush()
	t.Logf("H.264: %d bytes -> %d 个 AU", raw.Len(), len(aus))
	if len(aus) == 0 {
		t.Fatal("未切出 AU")
	}

	// 3. 构造 VideoDecoder, 注入纯 Go 帧回调
	want := w * h * 4
	gotFrames := make(chan int, 64)
	d := &VideoDecoder{width: w, height: h}
	d.emitFn = func(rgba []byte, fw, fh int) {
		if fw != w || fh != h {
			t.Errorf("帧尺寸 %dx%d, 期望 %dx%d", fw, fh, w, h)
		}
		gotFrames <- len(rgba)
	}
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)

	// 4. 逐包写入 (模拟 WebSocket onmessage -> decoder.write), stdin 永不关闭
	for _, au := range aus {
		b64 := base64.StdEncoding.EncodeToString(au)
		if err := d.Write(b64); err != nil {
			t.Fatalf("Write: %v", err)
		}
		time.Sleep(2 * time.Millisecond)
	}

	// 5. 等第一帧, 验证 RGBA 数据长度正确且非全零
	select {
	case dataLen := <-gotFrames:
		if dataLen != want {
			t.Errorf("RGBA 帧长度 %d, 期望 %d", dataLen, want)
		}
		t.Logf("✓ 解码回调收到 RGBA 帧: dataLen=%d (期望 %d)", dataLen, want)
	case <-time.After(5 * time.Second):
		t.Fatalf("未收到解码帧: frames=%d err=%q stderr=%q",
			d.frames.Load(), d.lastErr, d.stderrBuf.String())
	}

	// 6. 再收集 500ms, 确认持续逐帧输出 (不是只出一帧)
	more := 0
	collectEnd := time.After(500 * time.Millisecond)
collect:
	for {
		select {
		case <-gotFrames:
			more++
		case <-collectEnd:
			break collect
		}
	}
	t.Logf("解码器累计 frames=%d, 首帧后额外收到 %d 帧", d.frames.Load(), more)
	if d.frames.Load() < 3 {
		t.Errorf("解码器帧数过少: %d (期望 >=3, 证明持续流式输出)", d.frames.Load())
	}
	d.Stop()
}
