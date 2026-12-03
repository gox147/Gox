//go:build !linux && !windows

package agent

import "fmt"

// stubBackend 在未实现平台 (macOS / Android / iOS / 鸿蒙 / 其它) 上诚实降级:
// canIUse 全 false, 同步 API 报 unsupported, 不返回假数据。
//
// macOS 的截屏/输入注入需要 CoreGraphics (CGDisplayCreateImage / CGEvent),
// 走 purego 是可行路径, 但当前未提供 —— 留作后续按平台后端范式补齐。
type stubBackend struct{}

func newPlatformBackend() Backend { return &stubBackend{} }

func (b *stubBackend) Capabilities() []string { return nil }
func (b *stubBackend) Available() bool        { return false }

func (b *stubBackend) ScreenSize() (int, int, error) {
	return 0, 0, fmt.Errorf("当前平台未实现截屏能力")
}
func (b *stubBackend) Capture(CaptureOptions) ([]byte, error) {
	return nil, fmt.Errorf("当前平台未实现截屏能力")
}
func (b *stubBackend) CaptureRaw(int, int) ([]byte, error) {
	return nil, fmt.Errorf("当前平台未实现截屏能力")
}
func (b *stubBackend) CaptureRawInto([]byte, int, int) ([]byte, error) {
	return nil, fmt.Errorf("当前平台未实现截屏能力")
}
func (b *stubBackend) MouseMove(int, int) error { return fmt.Errorf("当前平台未实现输入注入") }
func (b *stubBackend) MouseMoveRel(int, int) error {
	return fmt.Errorf("当前平台未实现输入注入")
}
func (b *stubBackend) Flush() error { return fmt.Errorf("当前平台未实现输入注入") }
func (b *stubBackend) MouseButton(string, bool) error {
	return fmt.Errorf("当前平台未实现输入注入")
}
func (b *stubBackend) Wheel(int) error       { return fmt.Errorf("当前平台未实现输入注入") }
func (b *stubBackend) KeyDown(string) error  { return fmt.Errorf("当前平台未实现输入注入") }
func (b *stubBackend) KeyUp(string) error    { return fmt.Errorf("当前平台未实现输入注入") }
