//go:build linux

package x11

// ===== 首帧"同步往返条数"闸门 (T3-5 第二十八批, 2026-12-09 夜批) =====
//
// 为什么判条数而不是判毫秒 (§12.27.2 的实测教训):
//
//	建窗段 (mount.enter → create_done) 整段 1.248ms, 其中 1.161ms 是**同步往返**,
//	每次 ~11µs。但段耗时本身在安静机器上就会漂 (±0.3ms, X server 调度抖动),
//	拿它 A/B 判 2% 量级不可靠。往返**条数**是代码结构决定的, 与负载无关 ——
//	它守的是"有人又往首帧链路上加了一次同步往返"这类退化, 这才是冷启动线上
//	最常见的浪费形态 (流水化 / 批量化 / 惰性化都能减少它, 而毫秒看不出来)。
//
// 口径 (与 §12.27.2 的分解一一对应):
//
//	命中预热连接        0 次   (xgb.NewConn 的 dial + 握手不计 —— 预热已优化过, §12.18)
//	setup               0 次   (xproto.Setup 解析握手回复, 纯内存)
//	internAtom 流水化   1 次   (WM_PROTOCOLS + WM_DELETE_WINDOW 两次请求共用一次 Sync)
//	键盘映射            1 次   (首帧不需要, 见 §12.27.5 的靶子表; 本批不动)
//	RandR 选事件        0 次   (QueryExtension 在首帧之前已由屏表枚举做掉,
//	                            SelectInput 是 Checked 请求 —— 只发不等)
//	MapWindow + Sync    1 次
//	合计                3 次   (本轮之前是 4 次, 见 TestWindowCreateInternAtomsPipeline)
//
// 纪律: 没有 DISPLAY 就跳过 (与 prewarm_test.go 同一条: CI 无头环境不造"假 X")。

import (
	"os"
	"testing"
	"time"

	"github.com/14752222/Gox/gfx"
)

// createSurfaceOrSkip 在探针开着的前提下建一个窗口, 返回本次建窗的往返条数。
func createSurfaceOrSkip(t *testing.T) int {
	t.Helper()
	if os.Getenv("DISPLAY") == "" {
		t.Skip("无 DISPLAY, 建窗往返条数无对象")
	}
	if !gfx.PrewarmDisplay() {
		// 连不上: 给 X server 一点清理时间再试 (与 prewarm_test 的 ensureWarmOrSkip 同因)
		time.Sleep(30 * time.Millisecond)
		if !gfx.PrewarmDisplay() {
			t.Skip("连不上当前 DISPLAY, 跳过")
		}
	}

	gfx.EnableStartupPhase()
	defer gfx.EnableStartupPhase() // 探针是进程级开关, 保持开着不影响别的用例的输出断言
	gfx.ResetPhaseRoundtripCountForTest()

	s, err := newSurface(gfx.WindowConfig{Width: 320, Height: 200, Title: "roundtrip-gate"})
	if err != nil {
		t.Fatalf("newSurface: %v", err)
	}
	n := gfx.PhaseRoundtripCount()
	if sf, ok := s.(*surface); ok && sf.conn != nil {
		sf.conn.Close() // 关掉连接: 让读事件 goroutine 随 WaitForEvent 报错退出
	}
	return n
}

// TestWindowCreateRoundtripBudget 钉住建窗的同步往返条数上限。
//
// 3 是"已优化到位的形态"。加一次往返就会红 —— 那时要么把它流水化/惰性化,
// 要么在这里显式改上限并在 docs/performance.md 里写清为什么值得。
func TestWindowCreateRoundtripBudget(t *testing.T) {
	n := createSurfaceOrSkip(t)
	const budget = 3
	if n > budget {
		t.Fatalf("建窗用了 %d 次同步往返, 超过预算 %d —— 首帧链路每多一次往返约 +11µs。"+
			"先看能否流水化 (像 InternAtom 那样 Checked 批量发 + 一次 Sync), 或惰性化到首帧之后 (像键盘映射);"+
			"确属必要再改预算, 并在 docs/performance.md 记一笔。见 x11.go newSurface 的往返台账", n, budget)
	}
	if n == 0 {
		t.Fatalf("一次往返都没记到 —— 计数接口没接上 (PhaseRoundtrip); 闸门空转比没有闸门更糟")
	}
	t.Logf("建窗同步往返 %d 次 (预算 %d)", n, budget)
}
