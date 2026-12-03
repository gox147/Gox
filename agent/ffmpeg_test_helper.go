//go:build linux

package agent

import (
	"os/exec"
	"testing"
)

// requireFFmpeg 在 ffmpeg 不可用 gracefully 跳过依赖它的测试。
//
// CI runner (windows/macos/ubuntu 公共镜像) 不保证预装 ffmpeg, 而本仓库的
// 视频编解码测试需要它。测试应在缺依赖时 skip 而不是 fail —— 功能由
// decoder.go / stream.go 在运行时负责探测与降级, 测试只是验证管线正确性。
func requireFFmpeg(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg 不在 PATH, 跳过视频编解码测试")
	}
}
