package agent

import (
	"bytes"
	"os/exec"
	"testing"
	"time"
)

func TestProbeCodecs(t *testing.T) {
	codecs := probeCodecs()
	if len(codecs) == 0 {
		t.Skip("环境无 ffmpeg 编码器")
	}
	t.Logf("可用编码器 (%d):", len(codecs))
	for _, c := range codecs {
		t.Logf("  %-16s codec=%-5s hw=%v", c.Name, c.Codec, c.Hardware)
	}
	// 自动选择应优先 H.264
	got, err := selectCodec("", codecs)
	if err != nil {
		t.Fatal(err)
	}
	if got.Codec != "h264" {
		t.Errorf("默认编码器 = %s, 期望 h264", got.Name)
	}
}

func TestEstimateBitrate(t *testing.T) {
	cases := []struct {
		w, h, fps int
		wantUnit  string
	}{
		{1920, 1080, 30, "M"},
		{3840, 2160, 30, "M"},
		{2560, 1440, 60, "M"},
	}
	for _, c := range cases {
		got := estimateBitrate(c.w, c.h, c.fps)
		if got == "" || got[len(got)-1] != 'M' {
			t.Errorf("estimateBitrate(%d,%d,%d) = %q", c.w, c.h, c.fps, got)
		}
		t.Logf("%dx%d@%d -> %s", c.w, c.h, c.fps, got)
	}
}

// TestVideoStream4K 在 Xvfb 4K 环境下验证完整管线出码流。
func TestVideoStream4K(t *testing.T) {
	codecs := probeCodecs()
	if len(codecs) == 0 {
		t.Skip("环境无 ffmpeg 编码器")
	}
	sw, sh, err := backend.ScreenSize()
	if err != nil || sw < 3840 {
		t.Skipf("需要 4K X server, 当前 %dx%d: %v", sw, sh, err)
	}

	s := &VideoStream{opts: StreamOptions{
		Width: 3840, Height: 2160, FPS: 30, Codec: "libopenh264", Bitrate: "8M",
	}}
	// 用 Go 通道代替 JS 回调捕获码流
	pkts := make(chan []byte, 100)
	chosen, err := selectCodec("libopenh264", codecs)
	if err != nil {
		t.Skip("无 libopenh264")
	}
	_ = chosen

	// 直接测试底层管线而非 JS 回调 (回调需要 JS 运行时)
	args := ffmpegArgs(CodecInfo{Name: "libopenh264", Codec: "h264"}, 3840, 2160, 30, "8M", 0)
	cmd := exec.Command("ffmpeg", args...)
	stdin, _ := cmd.StdinPipe()
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	const n = 3
	for i := 0; i < n; i++ {
		frame, err := backend.CaptureRaw(3840, 2160)
		if err != nil {
			t.Fatal(err)
		}
		if len(frame) < 3840*2160*4 {
			t.Fatalf("帧数据不足: %d", len(frame))
		}
		if _, err := stdin.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
	stdin.Close()
	cmd.Wait()
	elapsed := time.Since(start)

	if out.Len() == 0 {
		t.Fatal("ffmpeg 未输出任何码流")
	}
	// 验证 H.264 Annex-B start code
	if !bytes.Contains(out.Bytes()[:min(64, out.Len())], []byte{0x00, 0x00, 0x00, 0x01}) &&
		!bytes.Contains(out.Bytes()[:min(64, out.Len())], []byte{0x00, 0x00, 0x01}) {
		t.Fatal("输出不是 H.264 Annex-B 码流")
	}
	t.Logf("4K H.264: %d 帧 / %v = %.1f ms/帧, 输出 %d bytes",
		n, elapsed, float64(elapsed.Milliseconds())/float64(n), out.Len())
	_ = s
	_ = pkts
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
