//go:build linux

package agent

import (
	"bytes"
	"encoding/base64"
	"os/exec"
	"runtime"
	"testing"
	"time"
)

// TestDecodePipelineStability 验证解码管线长时间运行无内存泄漏。
// 反复走 编码->解码->RGBA 链路, 每轮强制 GC 后采样 HeapAlloc,
// 对比前后期的稳态堆占用, 确认不随帧数线性增长。
func TestDecodePipelineStability(t *testing.T) {
	requireFFmpeg(t)
	lb := &linuxBackend{}
	if err := lb.init(); err != nil {
		t.Skipf("X server 不可用: %v", err)
	}
	w, h := 640, 360
	const rounds = 6
	const framesPerRound = 8

	// 预生成一段 H.264 码流 (复用, 专注测解码端内存)
	var h264 bytes.Buffer
	enc := exec.Command("ffmpeg", ffmpegArgs(CodecInfo{Name: "libopenh264", Codec: "h264"}, w, h, 15, "500k", 0)...)
	encIn, _ := enc.StdinPipe()
	enc.Stdout = &h264
	enc.Start()
	for i := 0; i < framesPerRound; i++ {
		f, _ := lb.CaptureRawInto(nil, w, h)
		encIn.Write(f)
	}
	encIn.Close()
	enc.Wait()
	if h264.Len() == 0 {
		t.Fatal("编码无输出")
	}

	var samples []uint64
	for r := 0; r < rounds; r++ {
		d := &VideoDecoder{width: w, height: h}
		got := 0
		d.emitFn = func(rgba []byte, fw, fh int) { got++ }
		if err := d.Start(); err != nil {
			t.Fatal(err)
		}
		b64 := base64.StdEncoding.EncodeToString(h264.Bytes())
		for i := 0; i < framesPerRound; i++ {
			d.Write(b64)
		}
		// 等解码管线消化完
		deadline := time.Now().Add(2 * time.Second)
		for d.frames.Load() < int64(framesPerRound) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		d.Stop()

		runtime.GC()
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		samples = append(samples, m.HeapAlloc)
		decoded := int(d.frames.Load())
		t.Logf("round %d: decoded=%d/%d HeapAlloc=%.2fMB",
			r, decoded, framesPerRound, float64(m.HeapAlloc)/(1024*1024))
		if decoded < framesPerRound/2 {
			t.Errorf("第 %d 轮解码帧过少: %d/%d", r, decoded, framesPerRound)
		}
	}

	// 稳态对比: 后 3 轮平均堆不应显著高于前 3 轮 (>2x 视为泄漏迹象)
	var early, late uint64
	for i := 0; i < 3; i++ {
		early += samples[i]
		late += samples[rounds-1-i]
	}
	early /= 3
	late /= 3
	t.Logf("稳态 HeapAlloc: 前期=%.2fMB 后期=%.2fMB",
		float64(early)/(1024*1024), float64(late)/(1024*1024))
	if late > early*2 && late > early+(4<<20) {
		t.Errorf("疑似内存泄漏: 后期堆 %.2fMB > 前期 %.2fMB 两倍",
			float64(late)/(1024*1024), float64(early)/(1024*1024))
	}
}

// TestCaptureRawIntoReusesBuffer 验证 CaptureRawInto 复用缓冲:
// 传入足够大的 dst 时不再分配新帧 (4K 下每帧省 66MB)。
func TestCaptureRawIntoReusesBuffer(t *testing.T) {
	lb := &linuxBackend{}
	if err := lb.init(); err != nil {
		t.Skipf("X server 不可用: %v", err)
	}
	w, h := 640, 360
	dst := make([]byte, w*h*4)
	got, err := lb.CaptureRawInto(dst, w, h)
	if err != nil {
		t.Fatal(err)
	}
	if &got[0] != &dst[0] {
		t.Errorf("CaptureRawInto 未复用传入缓冲 (got=%p dst=%p)", &got[0], &dst[0])
	}
	t.Logf("CaptureRawInto 复用缓冲成功: %dx%d, buf=%p", w, h, &dst[0])
}
