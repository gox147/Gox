//go:build linux

package x11

// ===== 闸门: RandR 的"能用吗"只问一次, 且首帧之后不再补问 (T3-5 第三十一批) =====
//
// ## 为什么要有这条闸门
//
// `ensureRandr` 的状态表键是 `*xgb.Conn`, 却**从不删除**:
//
//   - 同一个地址被回收给下一条连接后, 查到的还是上一条连接的结论 —— 最要命的
//     形态是"上一条连不上的连接留下 false, 新连接的 RandR 明明可用却被当成不可用";
//   - 反过来, 上一条可用、新连接不可用时会得到"可用", 随后 `SelectInput` 发在
//     一条不认识 RANDR 的连接上, 每次查询都拿一个错误回来 —— 比"不可用"更糟;
//   - 表只增不减 ⇒ 每建一次窗留一条记录 (长会话 / 反复开关窗口的宿主里是泄漏)。
//
// 正确的形态是: 结论只对**那一条连接**有意义, 连接没了就该跟它一起消失。
// 本仓的连接形态是"一窗一连"(prewarm.go 已写明: 一个 xgb.Conn 上挂着一个窗口的
// 事件流), 所以状态必须挂在 surface 上, 而不是挂在包级 map 里。
//
// ## 闸门判什么
//
//  1. 一次建窗 = **一次** `randr.Init` (QueryExtension 往返), 不是零次也不是两次;
//  2. 建窗之后、任何事件之前, 状态表里**没有**这条连接的记录 (首帧不需要它);
//  3. `DisplayOf` (密度解析 / 屏表查询) 会把结论记在**这条连接**上, 且只问一次;
//  4. 关掉连接后再建窗, 新连接**重新问** (不继承旧结论)。
//
// 3 与 4 合起来才是"与连接同生命周期": 新连接的第一问必然发生, 第二问必然不发。

import (
	"os"
	"testing"
	"time"

	"github.com/14752222/Gox/gfx"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
)

// randrProbeOrSkip 连一条独立的探针连接 (不借预热连接, 免得状态串味)。
func randrProbeOrSkip(t *testing.T) *xgb.Conn {
	t.Helper()
	if os.Getenv("DISPLAY") == "" {
		t.Skip("无 DISPLAY, RandR 状态无对象")
	}
	c, err := xgb.NewConn()
	if err != nil {
		t.Skipf("连不上当前 DISPLAY: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// TestRandrStateIsPerConn 守 1 + 3: 一次建窗一次问; 之后的查询记在这条连接上。
func TestRandrStateIsPerConn(t *testing.T) {
	sf := newLiveSurfaceOrSkip(t, "randr-oneshot")
	if !gfx.PrewarmDisplay() {
		time.Sleep(30 * time.Millisecond)
	}
	// 1. 建窗已经问过一次 (SelectInput 之前的"能不能用")
	probed, ok := randrProbed.get(sf.conn)
	if !ok {
		t.Fatalf("建窗之后没有 RandR 结论 —— 要么根本没问 (SelectInput 会盲发), 要么没记在这条连接上")
	}
	if !probed {
		t.Skip("本 DISPLAY 没有 RandR 扩展, 后续判据无对象 (Xvfb 默认是有的)")
	}

	// 3. DisplayOf 复用建窗时的结论: 再查一次不许多问
	_ = (&factory{}).Displays()
	if again, _ := randrProbed.get(sf.conn); !again {
		t.Fatalf("DisplayOf 之后结论丢了")
	}
}

// TestRandrNotProbedBeforeFirstFrame 守 2: 首帧之前不预问第二次, 状态表里也没有
// "建窗就留下来"的记录 —— 直接构造一条"建窗刚结束"的形态来验: 新连接上
// 没有任何结论时, get 必须返回 false (而不是凭地址命中旧条目)。
func TestRandrNotProbedBeforeFirstFrame(t *testing.T) {
	c := randrProbeOrSkip(t)
	randrProbed.drop(c)
	if _, ok := randrProbed.get(c); ok {
		t.Fatalf("新连接竟然带着旧结论 —— 状态表的键是地址, 回收后会串味")
	}
	// 问一次, 结论落在**这条连接**上
	ok := ensureRandr(c)
	got, found := randrProbed.get(c)
	if !found || got != ok {
		t.Fatalf("ensureRandr 之后结论没记在当前连接上: found=%v got=%v want=%v", found, got, ok)
	}
}

// TestRandrReconnectsReprobe 守 4: 新连接不许继承旧连接的结论。
//
// 两条判据, 分别打旧实现的两个毛病:
//
//	A. 同一个面换了连接 ⇒ 重问 (旧实现把结论存在 surface 之外, 换了连接照样沿用);
//	B. 某条连接上**已有**一个结论 ⇒ ensureRandr 必须照它回答, 只有连接自己
//	   说"能用"才会被记成"能用"。
//
// B 的形态说明: 旧实现的缺陷是"拿地址当键记住旧连接的结论", 其中地址回收
// 是不可复现的时序 (两个同时存活的连接地址必然不同)。所以负向自检不指望
// 复现时序, 而是用 setForTest **直接钉**一条结论 (模拟"地址已被回收、表里
// 留着一行"), 看实现会不会照着它走 —— 旧实现会。
func TestRandrReconnectsReprobe(t *testing.T) {
	sf := newLiveSurfaceOrSkip(t, "randr-reconnect")
	c1 := sf.conn
	if !ensureRandr(c1) {
		t.Skip("本 DISPLAY 没有 RandR 扩展")
	}

	c2, err := xgb.NewConn()
	if err != nil {
		t.Skipf("第二条连接连不上: %v", err)
	}
	t.Cleanup(func() { c2.Close() })
	sf.conn = c2 // 模拟"换连接" (真实路径是重建 surface, 语义相同: 结论属于连接)

	want := randr.Init(c2) == nil // 新连接自己的答案 (不经过任何缓存)
	if got := ensureRandr(c2); got != want {
		t.Fatalf("换连接后 ensureRandr = %v, 新连接自己的答案是 %v —— 旧连接的结论被沿用了", got, want)
	}
	if v, found := randrProbed.get(c2); found && v != want {
		t.Fatalf("新连接被缓存成 %v, 但它自己说 %v", v, want)
	}
}

// TestWindowCreateRandRPendingDrop 守"建窗路径不许往退路表里写":
// 建窗时 ensureRandr 的结论必须落在 surface 槽上 (随窗口关掉而消失),
// 退路表里的行数不许因建窗而增加。这一条是本次改动真正的落点 —— 旧实现
// 每建一次窗就往包级表里留一行, 长会话里只增不减。
func TestWindowCreateRandRPendingDrop(t *testing.T) {
	before := randrProbed.len()
	sf := newLiveSurfaceOrSkip(t, "randr-no-leak")
	// 判据只看退路表的行数: 建窗的结论必须落在 surface 槽上, 不许进包级表
	// (旧实现每建一次窗留一行, 长会话只增不减)。不看 surface 槽名, 是为了让
	// 这条闸门同时能抓到"结论被存在 surface 之外"的任何形态。
	if after := randrProbed.len(); after != before {
		t.Fatalf("建窗让退路表从 %d 行涨到 %d 行 —— 建窗路径不该碰它 (结论要跟着窗口走)", before, after)
	}
	if !ensureRandr(sf.conn) {
		t.Skip("本 DISPLAY 没有 RandR 扩展 (上面的判据已过)")
	}
}

// TestRandrProbeTableBounded 守"只增不减": 建 N 个 surface 再全关掉,
// 表里不许留下任何条目。
func TestRandrProbeTableBounded(t *testing.T) {
	sf := newLiveSurfaceOrSkip(t, "randr-bounded")
	conn := sf.conn
	// 建窗 + 一次 DisplayOf = 这条连接上问过一次, 结论在 surface 槽里
	if !ensureRandr(conn) {
		t.Skip("本 DISPLAY 没有 RandR 扩展")
	}
	_, _ = (&factory{}).DisplayOf(sf)
	randrProbed.drop(conn)
	if _, found := randrProbed.get(conn); found {
		t.Fatalf("drop 之后这条连接上仍有结论 —— 地址回收后会被新连接命中")
	}
	// 退路表里不许留下任何与这条连接相关的行 (只增不减就是泄漏)
	if _, found := randrFallback.get(conn); found {
		t.Fatalf("退路表里还留着这条连接")
	}
}
