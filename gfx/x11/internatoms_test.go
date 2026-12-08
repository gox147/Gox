//go:build linux

package x11

// internAtoms2 的语义闸门 (T3-5 第二十八批)。
//
// 流水化是个**不含语义变化**的重构: 两个原子名、两种失败路径都必须与逐个
// internAtom 一致。所以这里不是"测它快", 而是"测它没变":
//
//	1. 与逐个调用的结果**逐位相同** (真实 X server; 有两个不同的原子);
//	2. 同一名字 intern 两次得到同一原子 (X 的 onlyIfExists=false 语义);
//	3. 连不上时返回 (0, 0) —— 调用方靠 0 跳过属性写入, 不能拿到半成品。
//
// 真实连接拿不到时, 用 xgb.NewConn 顶一个"写进去就会失败"的连接来验证 3;
// 连这个都拿不到就跳过 (CI 无头环境不造假 X)。

import (
	"os"
	"testing"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func TestInternAtoms2MatchesIndividual(t *testing.T) {
	if os.Getenv("DISPLAY") == "" {
		t.Skip("无 DISPLAY, 原子名只在真实 X server 上才有意义")
	}
	// 自己连一条 (用完即关): Prewarm 的连接是全局槽, 借它会把槽位占掉。
	c, err := xgb.NewConn()
	if err != nil {
		t.Skipf("连不上当前 DISPLAY: %v", err)
	}
	conn := c
	t.Cleanup(func() { conn.Close() })
	// Xvfb 的内置原子表只到 68 号 (WM_NAME=39, WM_PROTOCOLS=68),
	// WM_DELETE_WINDOW 与 _NET_* 一律由服务端现场分配。用这两个名字测
	// "两次流水化请求都真的到了服务端并拿回各自的回复"更有分辨力:
	// 若实现漏发/错配, 它们的回复会变成 0 或彼此相等。
	vs := xproto.Setup(conn).Vendor
	t.Logf("X server: %s", vs)

	// 用例表: 建窗实际用的那一对 + "两个都是服务端新分配"的一对 (后者能
	// 同时验证"两条请求各自拿到正确回复", 避免回应错配的实现蒙混过关)。
	cases := []struct{ a, b string }{
		{"WM_PROTOCOLS", "WM_DELETE_WINDOW"},
		{"WM_DELETE_WINDOW", "_NET_WM_STATE"},
	}
	for _, c := range cases {
		t.Run(c.a+"+"+c.b, func(t *testing.T) {
			wantA := internAtom(conn, c.a)
			wantB := internAtom(conn, c.b)
			if wantA == 0 || wantB == 0 {
				t.Fatalf("逐个 intern 失败: %q=%d %q=%d", c.a, wantA, c.b, wantB)
			}
			if wantA == wantB {
				t.Fatalf("两个不同的名字拿到了同一个原子 %d —— 用例失去分辨力", wantA)
			}
			gotA, gotB := internAtoms2(conn, c.a, c.b)
			if gotA != wantA || gotB != wantB {
				t.Fatalf("流水化结果 (%d,%d) ≠ 逐个结果 (%d,%d)", gotA, gotB, wantA, wantB)
			}
			// 幂等: 再跑一遍必须拿到同一对 (含两条流水化请求顺序颠倒的情形)。
			if rA, rB := internAtoms2(conn, c.a, c.b); rA != wantA || rB != wantB {
				t.Fatalf("重复 intern 结果漂移 (%d,%d) ≠ (%d,%d)", rA, rB, wantA, wantB)
			}
		})
	}
}

func TestInternAtoms2ZeroOnBrokenConn(t *testing.T) {
	if os.Getenv("DISPLAY") == "" {
		t.Skip("无 DISPLAY, 连不上也就无所谓'连上再断'")
	}
	var conn *xgb.Conn
	for i := 0; i < 10; i++ {
		c, err := xgb.NewConn()
		if err == nil {
			conn = c
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if conn == nil {
		t.Skip("连不上当前 DISPLAY")
	}
	conn.Close() // 复用 xgb 错误路径: 已关闭的连接上发请求必然失败

	a, b := internAtoms2(conn, "WM_PROTOCOLS", "WM_DELETE_WINDOW")
	if a != 0 || b != 0 {
		t.Fatalf("连接已断却返回了 (%d,%d) —— 调用方会拿半成品去写属性", a, b)
	}
}
