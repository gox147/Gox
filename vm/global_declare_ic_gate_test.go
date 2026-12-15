package vm

// ===== 闸门: 顶层 let/const 声明必须让此前的 not-found 读"复活" (第三十七批) =====
//
// ## 抓出的真 bug (2026-12-15 夜批)
//
// T2-4 的全局读取内联缓存按 (名字, 版本) 缓存 val+found —— **found=false 也
// 入缓存**。而 runtime.DeclareGlobal (OP_DECLARE / OP_DECLARE_CONST /
// OP_DECLARE_FUNC 的落点) 历史上**刻意不 bump 整体 version** (注释写明
// "保持 T2-4 全局 IC 的既有失效行为不变")。两者合起来:
//
//	function w() { try { return y; } catch (e) { return e.constructor.name; } }
//	console.log(w());   // ReferenceError —— not-found 入 version-IC
//	let y = 2;
//	console.log(w());   // 修复前: 仍是 ReferenceError (负缓存投毒)
//
// 声明前的任何 not-found 读会把 (名字, false) 钉在 IC 里, 声明不 bump
// version ⇒ 负条目永不失效 ⇒ **let/const/class 顶层声明之后这个名字在
// 全 VM 生命周期内都读不到** (同调用点两次 ReferenceError 复现)。
//
// T2-4 之前每次读都走活查询, 不存在此 bug —— 这是 IC 引入时的潜伏回归。
// 修复: DeclareGlobal 与 Declare / DeclareLazy / DeclareImplicit / delete
// 对齐, 补 bumpVersion (绑定集合成员变化属于 version 的失效契约)。
//
// ## 闸门形态
//
// 复用 superinsn 闸门的进程级 stdout 捕获, 每个场景断言声明后的读必须得
// 值。node 对照语义: 声明前读抛 ReferenceError (TDZ/未定义), 声明后同名读
// 得值 —— 这是 ECMAScript 的绑定实例化语义, 与 IC 无关, 不许被缓存吃掉。

import (
	"strings"
	"testing"
)

// TestGlobalDeclareAfterNotFoundRead 钉死: 声明前的 not-found 读不许毒化
// 声明后的同名读。每条都是修复前必红的形态。
func TestGlobalDeclareAfterNotFoundRead(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		// ① 同调用点: 声明前 not-found, 声明后同名函数再读必须得值
		{"same-site-fn", `
function w() { try { return y; } catch (e) { return e.constructor.name; } }
console.log("1:" + w());
let y = 2;
console.log("2:" + w());
`, "1:ReferenceError\n2:2\n"},
		// ② 跨调用点: 主帧的读也不许被函数内的负缓存投毒
		{"cross-site-main", `
function w() { try { y; } catch (e) { } }
w();
let y = 2;
console.log("y=" + y);
`, "y=2\n"},
		// ③ const 顶层声明同路径 (OP_DECLARE_CONST → DeclareGlobal)
		{"const-decl", `
function w() { try { return k; } catch (e) { return e.constructor.name; } }
console.log("1:" + w());
const k = 7;
console.log("2:" + w());
`, "1:ReferenceError\n2:7\n"},
		// ④ 循环里声明后多次读 (IC 重填路径, version bump 后须能重填成功)
		{"loop-after-decl", `
function w() { try { return y; } catch (e) { return e.constructor.name; } }
w();
let y = 2;
let s = "";
for (let i = 0; i < 3; i++) { s += w() + ";"; }
console.log(s);
`, "2;2;2;\n"},
		// ⑤ var 提升 + 声明前赋值路径 (DeclareGlobalVar 本就 bump, 对照组
		// 确认修复不破坏 var 语义)
		{"var-hoist-ctrl", `
function w() { return v; }
w();
var v = 5;
console.log("v=" + w());
`, "v=5\n"},
		// ⑥ TDZ 与 not-found 的区分不许被投毒抹平: 声明前在**同帧**读
		// let 名字报 TDZ 类错误, 声明后得值
		{"tdz-then-value", `
let out = "";
try { y; } catch (e) { out += e.name + ";"; }
let y = 2;
out += y;
console.log(out);
`, "ReferenceError;2\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var s superInsnSandbox
			s.run(t, tc.src, false) // 旋钮关: 本闸门与超指令无关, 复用跑管线
			if s.err != nil {
				t.Fatalf("脚本执行出错 (语义回归): %v\nstdout: %q", s.err, s.out.String())
			}
			if !strings.Contains(s.out.String(), tc.want) {
				t.Fatalf("输出不符 (修复前 not-found 形态必红):\n  期望含 %q\n  实际 %q", tc.want, s.out.String())
			}
			// 语料必须有输出 —— 闸门空转比没有闸门更糟
			if s.out.Len() == 0 {
				t.Fatalf("语料没有任何输出")
			}
		})
	}
}
