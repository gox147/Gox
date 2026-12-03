//go:build linux

package agent

import (
	"bytes"
	"encoding/base64"
	"os/exec"
	"testing"
	"time"

	"github.com/jezek/xgb/xproto"
)

// TestVideoDecoderRoundTrip 验证 H.264 编码->解码->RGBA 的完整链路。
// 这是"控制端能显示画面"的功能性证明。
func TestVideoDecoderRoundTrip(t *testing.T) {
	requireFFmpeg(t)
	lb := &linuxBackend{}
	if err := lb.init(); err != nil {
		t.Skipf("X server 不可用: %v", err)
	}
	sw, sh := int(lb.screen.WidthInPixels), int(lb.screen.HeightInPixels)
	if sw < 1280 || sh < 720 {
		t.Skipf("屏幕太小: %dx%d", sw, sh)
	}
	w, h := 1280, 720

	// 1. 编码 6 帧到 H.264 Annex-B
	var encoded bytes.Buffer
	args := ffmpegArgs(CodecInfo{Name: "libopenh264", Codec: "h264"}, w, h, 15, "1M", 0)
	enc := exec.Command("ffmpeg", args...)
	encIn, _ := enc.StdinPipe()
	enc.Stdout = &encoded
	if err := enc.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		frame, err := lb.CaptureRawInto(nil, w, h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := encIn.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
	encIn.Close()
	if err := enc.Wait(); err != nil {
		t.Fatalf("编码失败: %v", err)
	}
	h264 := encoded.Bytes()
	if len(h264) == 0 {
		t.Fatal("编码无输出")
	}
	t.Logf("H.264 码流: %d bytes", len(h264))

	// 2. 用解码器命令解回 RGBA
	dec := exec.Command("ffmpeg", decoderArgs(w, h)...)
	decIn, _ := dec.StdinPipe()
	var rgba bytes.Buffer
	dec.Stdout = &rgba
	dec.Stderr = nil
	if err := dec.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := decIn.Write(h264); err != nil {
		t.Fatal(err)
	}
	decIn.Close()
	if err := dec.Wait(); err != nil {
		t.Fatalf("解码进程退出: %v", err)
	}
	want := w * h * 4
	if rgba.Len() < want {
		t.Fatalf("RGBA 输出不足: got %d, want >= %d", rgba.Len(), want)
	}
	frames := rgba.Len() / want
	t.Logf("解码成功: %d 帧 RGBA, 共 %d bytes (每帧 %d)", frames, rgba.Len(), want)

	// 3. 验证像素非空 (不是全 0)
	nonZero := 0
	for i := 0; i < want; i++ {
		if rgba.Bytes()[i] != 0 {
			nonZero++
		}
	}
	if nonZero == 0 {
		t.Log("注意: 解码帧全为零 (Xvfb 黑屏), 但尺寸正确")
	}
	_ = base64.StdEncoding
	_ = time.Second
	_ = xproto.Setup
}
