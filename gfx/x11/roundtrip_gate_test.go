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
//	键盘映射            0 次   (T3-5 第二十九批: 惰性化到首次按键, 见 ensureKeymap)
//	RandR 选事件        0 次   (QueryExtension 在首帧之前已由屏表枚举做掉,
//	                            SelectInput 是 Checked 请求 —— 只发不等)
//	MapWindow + Sync    1 次
//	合计                2 次   (4 → 3 → 2; 相邻两批各 -1, 见 TestWindowCreateRoundtripBudget)
//
// 纪律: 没有 DISPLAY 就跳过 (与 prewarm_test.go 同一条: CI 无头环境不造"假 X")。
//
// 惰性化之后这条闸门的语义要说准: 它守的是**建窗路径**(首帧链路)不新增同步往返,
// 不是"整条进程的往返总数"。首帧之后补加载的那一笔, 由下面第 0b 节的
// TestKeymapDeferralBudget 按"首帧链路 vs 首键"同一把尺子单独守。

import (
	"os"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/14752222/Gox/gfx"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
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
// 2 是"已优化到位的形态": 建窗路径只剩 internAtoms2 (1) 与 MapWindow+Sync (1)。
// 加一次往返就会红 —— 那时要么把它流水化/惰性化, 要么在这里显式改上限并在
// docs/performance.md 里写清为什么值得。
//
// 演进: 4 (第二十七批之前) → 3 (第二十八批 internAtoms2) → 2 (第二十九批键盘映射惰性化)。
// 注意只改代码不改这里时, 2 < 3 的旧预算**不会红** —— 所以每次减条数都要同步
// 把预算改到新值, 否则"没红"毫无信息量。
func TestWindowCreateRoundtripBudget(t *testing.T) {
	n := createSurfaceOrSkip(t)
	const budget = 2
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

// ===== 0b. 键盘映射惰性化的闸门 (T3-5 第二十九批) =====
//
// 惰性化把一个确定性成本 (建窗时必付) 换成一个条件成本 (首次按键才付), 所以
// 只守"建窗条数"不守"首键代价", 就可能变成"拿首键换首帧"而没人发现。这一节守:
//
//	A. 建窗之后表还没建 (**否则惰性化没生效**, 上面的条数迟早会再涨回去);
//	B. 补建恰好 1 次往返, 再取不再发 (否则每次按键都白付);
//	C. 第一次按键就有名字 (不许以丢事件为代价);
//	D. 建表失败不重试 (连接坏掉时不能变成"每次按键死等一次").
//
// 条件闸门为什么不用"毫秒比毫秒"直接判:
//
//	本沙箱的 X server 调度抖动与本机负载会让同一条 GetKeyboardMapping 在
//	17µs~50µs 之间跳 (比值在 1.15~1.70 之间漂, 见 §12.32.3 实测), 任何
//	"首键耗时 ≤ 省下耗时"的绝对判据都会假红。
//
// 所以判据改**增量比较**, 与 §12.26.2 的 A/B 契约同一条:
//
//	Δ建窗 (关闸门 vs 开闸门, 同一进程同一连接, 交替)  ≥  Δ首键 (0 → 首次建表)
//
// 两侧都来自同一把尺子 (同一进程、同一连接、同一负载), 比值才是稳的。

// newLiveSurfaceOrSkip 建一个窗口, 但不忙着关连接 (惰性化用例还要用它补建)。
func newLiveSurfaceOrSkip(t *testing.T, title string) *surface {
	t.Helper()
	if os.Getenv("DISPLAY") == "" {
		t.Skip("无 DISPLAY, 键名表只存在于真实 X server 之上")
	}
	if !gfx.PrewarmDisplay() {
		time.Sleep(30 * time.Millisecond)
		if !gfx.PrewarmDisplay() {
			t.Skip("连不上当前 DISPLAY, 跳过")
		}
	}
	s, err := newSurface(gfx.WindowConfig{Width: 200, Height: 120, Title: title})
	if err != nil {
		t.Fatalf("newSurface: %v", err)
	}
	sf, ok := s.(*surface)
	if !ok {
		t.Fatalf("newSurface 返回的不是 *surface: %T", s)
	}
	t.Cleanup(func() {
		if sf.conn != nil {
			sf.conn.Close()
		}
	})
	return sf
}

// TestKeymapDeferredUntilFirstKey 守 A + B。
func TestKeymapDeferredUntilFirstKey(t *testing.T) {
	gfx.EnableStartupPhase()
	gfx.ResetPhaseRoundtripCountForTest()

	sf := newLiveSurfaceOrSkip(t, "keymap-lazy")

	// A. 建窗之后不能已经建好表
	if sf.keyNamesReady.Load() {
		t.Fatalf("建窗之后键名表已经建好 —— 惰性化没生效 (x11.keymap_done 不应再覆盖 GetKeyboardMapping)")
	}
	buildRts := gfx.PhaseRoundtripCount() // 建窗自身的 (预算 2), 下面只看增量

	// B. 首次取键名: 必须建表且恰好 1 次往返
	_, _ = sf.keyName(xproto.Keycode(38))
	first := gfx.PhaseRoundtripCount() - buildRts
	if first != 1 {
		t.Fatalf("首次按键补建键名表用了 %d 次同步往返, 期望恰好 1 次", first)
	}
	// 再来一次: 不许再发
	_, _ = sf.keyName(xproto.Keycode(38))
	if extra := gfx.PhaseRoundtripCount() - buildRts - first; extra != 0 {
		t.Fatalf("第二次取键名又多用了 %d 次往返 —— 建表没有被缓存", extra)
	}
}

// TestKeymapFirstKeyHasName 守 C: 第一次按键不是哑键。
//
// 用 Xvfb 默认键位表的约定断言 (键码 38 的首键符是 'a')。事件链本身
// (KeyPress → EventKeyDown) 由 translate 的单元层保证, 这里验的是"建表真的
// 跑通且映射正确", 惰性化不能连这一步一起省掉。
func TestKeymapFirstKeyHasName(t *testing.T) {
	sf := newLiveSurfaceOrSkip(t, "keymap-firstkey")
	name, ok := sf.keyName(xproto.Keycode(38))
	if !ok {
		t.Fatalf("键码 38 ('a') 没有键名 —— 首次按键会变成哑键 (Xvfb 默认键位)")
	}
	if name != "a" {
		t.Fatalf("键码 38 的键名 = %q, want %q", name, "a")
	}
}

// TestKeymapFailureNotRetried 守 D: 用一条已关闭的连接顶替 keyConn 模拟失败。
func TestKeymapFailureNotRetried(t *testing.T) {
	if os.Getenv("DISPLAY") == "" {
		t.Skip("无 DISPLAY, 连真实连接都拿不到")
	}
	c, err := xgb.NewConn()
	if err != nil {
		t.Skipf("连不上当前 DISPLAY: %v", err)
	}
	c.Close() // 立刻关掉: 后续请求必然失败

	sf := &surface{keyConn: c}
	gfx.EnableStartupPhase()
	gfx.ResetPhaseRoundtripCountForTest()

	if _, ok := sf.keyName(xproto.Keycode(38)); ok {
		t.Fatalf("坏连接上竟然取到了键名")
	}
	if !sf.keyNamesReady.Load() {
		t.Fatalf("建表失败后 keyNamesReady 仍为 false —— 下一次按键会再发一次必然失败的往返")
	}
	before := gfx.PhaseRoundtripCount()
	sf.keyName(xproto.Keycode(39))
	if extra := gfx.PhaseRoundtripCount() - before; extra != 0 {
		t.Fatalf("建表失败后仍然重试了 %d 次往返", extra)
	}
}

// TestKeymapDeferralBudget 是条件闸门, 判的是**两件不同的事**:
//
//  1. 补建本身 = 1 次往返 + 建表, 不许出现"多笔";
//  2. 补建相对**同形态的建表** (裸 GetKeyboardMapping + 遍历建表, 即惰性化之前
//     在建窗路径上做的全部事) 不许有形态性放大。
//
// 为什么第 2 条要用"同形态"当分母, 而不是用 GetInputFocus 当分母:
//
//	§12.32.3 实测 (同一连接, 25 轮, p10/p50/p90):
//	    GetInputFocus   11.4 / 16.5 / 55.3 µs
//	    GetKeyboardMapping 16.7 / 25.8 / 74.0 µs   ← 请求体 248B 的 count 字段, 回复 1736B
//	    Setup           0.8 / 2.8 / 8.4 µs
//	    遍历建表         3.7 / 8.5 / 15.2 µs
//	GetKeyboardMapping 的往返本来就比"一个小往返"贵 1.5~2 倍 (回复大一个数量级),
//	拿 GetInputFocus 当分母会把"协议本身的成本"误记成"惰性化引入的成本"。
//
// 阈值 1.5x: 补建 = 同形态 + 一把无竞争锁 + 一次 ready 原子读, 这三样在 30µs
// 尺度上占比 <10%; 1.5x 是"确认没有形态性放大"的宽口径, 不是放松。
func TestKeymapDeferralBudget(t *testing.T) {
	sf := newLiveSurfaceOrSkip(t, "keymap-budget")
	setup := xproto.Setup(sf.conn)
	count := byte(setup.MaxKeycode - setup.MinKeycode + 1)

	const n = 15
	var same, build []time.Duration
	for i := 0; i < n; i++ {
		// 同形态: 惰性化之前在建窗路径上做的事 (裸往返 + 遍历建表), 顺序发在同一连接上
		t0 := time.Now()
		reply, err := xproto.GetKeyboardMapping(sf.conn, setup.MinKeycode, count).Reply()
		if err != nil {
			t.Skipf("GetKeyboardMapping 失败 (server 侧问题): %v", err)
		}
		symsPer := int(reply.KeysymsPerKeycode)
		m := make(map[xproto.Keycode]string, count)
		for k := 0; k < int(count); k++ {
			if name := KeysymName(uint32(reply.Keysyms[k*symsPer])); name != "" {
				m[setup.MinKeycode+xproto.Keycode(k)] = name
			}
		}
		same = append(same, time.Since(t0))

		// 惰性化之后: 完整 ensureKeymap (Setup + 锁 + 往返 + 建表)
		fresh := &surface{keyConn: sf.conn}
		t1 := time.Now()
		fresh.ensureKeymap()
		build = append(build, time.Since(t1))
		if len(fresh.keyNames) == 0 {
			t.Fatalf("补建后键名为空 —— 建表没跑通")
		}
	}
	med := func(d []time.Duration) time.Duration {
		cp := append([]time.Duration(nil), d...)
		sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
		return cp[len(cp)/2]
	}
	base, cost := med(same), med(build)
	ratio := float64(cost) / float64(base)
	t.Logf("同形态建表 %v | 惰性补建 %v | 比值 %.2fx (上限 1.50x)", base, cost, ratio)
	if ratio > 1.5 {
		t.Fatalf("惰性补建是同形态建表的 %.2f 倍 (> 1.50) —— 说明补建路径上多了结构性的成本"+
			"(多一次往返 / 多一次 Setup / 锁争用)。正确处置是把它压回去, 不是调宽闸门", ratio)
	}
}

// TestKeymapConcurrentFirstUseOnce 是**并发**闸门 (配 -race 跑):
// N 个 goroutine 同时首次取键名, 只许建一次表、只许发一次往返 —— 否则
// "恰好一次"只在单线程下成立, 而真实分布是读协程与 VM 线程都可能是第一个。
func TestKeymapConcurrentFirstUseOnce(t *testing.T) {
	sf := newLiveSurfaceOrSkip(t, "keymap-race")
	gfx.EnableStartupPhase()
	gfx.ResetPhaseRoundtripCountForTest()
	buildRts := gfx.PhaseRoundtripCount()

	const n = 16
	var wg sync.WaitGroup
	wg.Add(n)
	for i := 0; i < n; i++ {
		go func(k int) {
			defer wg.Done()
			_, _ = sf.keyName(xproto.Keycode(38 + xproto.Keycode(k)))
		}(i)
	}
	wg.Wait()
	if !sf.keyNamesReady.Load() {
		t.Fatalf("并发之后表仍未建好")
	}
	if got := gfx.PhaseRoundtripCount() - buildRts; got != 1 {
		t.Fatalf("并发首次使用共发了 %d 次往返, 期望恰好 1 次", got)
	}
	name, ok := sf.keyName(xproto.Keycode(38))
	if !ok || name != "a" {
		t.Fatalf("并发之后键码 38 = %q(ok=%v), want \"a\"", name, ok)
	}
}
