//go:build linux

package agent

import (
	"encoding/base64"
	"image/jpeg"
	"testing"

	"github.com/jezek/xgb/xproto"
)

// 这些基准建立可复现的性能基线。运行:
//   DISPLAY=:100 go test ./agent/ -run '^$' -bench 'Benchmark(Frame|Capture)' -benchtime=5x -benchmem

func benchEnv(b *testing.B) (*linuxBackend, int, int) {
	lb := &linuxBackend{}
	if err := lb.init(); err != nil {
		b.Skipf("X server 不可用: %v", err)
	}
	return lb, int(lb.screen.WidthInPixels), int(lb.screen.HeightInPixels)
}

// BenchmarkFrameCaptureRaw 测原始帧抓取的分配与耗时 (4K ~33MB/帧)。
func BenchmarkFrameCaptureRaw(b *testing.B) {
	lb, w, h := benchEnv(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		frame, err := lb.CaptureRaw(w, h)
		if err != nil {
			b.Fatal(err)
		}
		_ = frame
	}
}

// BenchmarkFrameGetImage 直接测 xproto.GetImage, 对照 CaptureRaw 看封装开销。
func BenchmarkFrameGetImage(b *testing.B) {
	lb, w, h := benchEnv(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		reply, err := xproto.GetImage(lb.conn, xproto.ImageFormatZPixmap,
			xproto.Drawable(lb.screen.Root), 0, 0, uint16(w), uint16(h), 0xffffffff).Reply()
		if err != nil {
			b.Fatal(err)
		}
		_ = reply.Data
	}
}

// BenchmarkFrameJPEG4K 测完整 JPEG 编码管线 (抓帧+转换+编码)。
func BenchmarkFrameJPEG4K(b *testing.B) {
	lb, _, _ := benchEnv(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := lb.Capture(CaptureOptions{Format: "jpeg", Quality: 60}); err != nil {
			b.Fatal(err)
		}
	}
	_ = jpeg.Options{}
}

// BenchmarkFrameBase64 测 256KB 视频包 base64 编码 (H.264 回调路径热点)。
func BenchmarkFrameBase64(b *testing.B) {
	payload := make([]byte, 256*1024)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = base64.StdEncoding.EncodeToString(payload)
	}
}

// BenchmarkFrameDecodeZPixmap 测 4K 原始像素 -> RGBA 转换 (历史瓶颈)。
func BenchmarkFrameDecodeZPixmap(b *testing.B) {
	lb, w, h := benchEnv(b)
	frame, err := lb.CaptureRaw(w, h)
	if err != nil {
		b.Skip(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		img, err := decodeZPixmap(frame, w, h, 32, false, lb.screen.RootVisual, lb)
		if err != nil {
			b.Fatal(err)
		}
		_ = img
	}
}
