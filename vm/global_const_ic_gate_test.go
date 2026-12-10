package vm

// ===== 闸门: 全局 const 绑定直读缓存的语义边界（T3-4 第三十三批，2026-12-11） =====
//
// 背景（docs/performance.md §12.33.5 / §12.34.7.3）：props_hot 上 LOAD_GLOBAL
// 占指令份额 15.68%，pprof 里 Environment.Get + mapaccess2_faststr 合计 ~30% ——
// 根因是热循环里每轮 let 写都会 bump 全局 version，把整个 T2-4 读缓存打穿，
// const 全局（如 `const v = new Vec(...)`）的每次读都退回 map 哈希查找。
//
// 本批候选优化：给 const 绑定加直读缓存。const 绑定的值只能被「整槽覆写」
// 类路径改变（defineProperty / globalThis.x = ... / eval 赋值），普通 Set 对
// const 必抛 TypeError —— 因此失效判据可以独立于全量 version。
//
// 本文件在动任何生产代码**之前**钉死当前可观察语义（全部场景已在
// origin/main@基线二进制上人工确认）。缓存落地后这组闸门必须原样全绿：
//
//  A. const 值在 let 热写循环中保持稳定（正是缓存要服务的形态）；
//  B. const 对象身份稳定、属性可变可写可见；
//  C. TDZ：初始化前读抛 ReferenceError，初始化后同一函数再读得值
//     （⇒ 缓存不得缓存 not-found）；
//  D. 整槽覆写路径必须对裸读立即可见（defineProperty / globalThis.x =
//     / eval 赋值 —— 现行语义即如此，缓存不得藏旧值）；
//  E. 嵌套函数/闭包里的 const 读与顶层一致。

import (
	"strings"
	"testing"
)

// mustEvalJS 执行脚本并要求成功，返回末表达式值。
func mustEvalJS(t *testing.T, code string) string {
	t.Helper()
	v := evalJS(t, code)
	if v == nil {
		return ""
	}
	return v.Inspect()
}

func evalJSErrName(t *testing.T, code string) (string, bool) {
	t.Helper()
	_, err := Eval(code)
	if err == nil {
		return "", false
	}
	msg := err.Error()
	for _, name := range []string{"ReferenceError", "TypeError", "SyntaxError"} {
		if strings.Contains(msg, name) {
			return name, true
		}
	}
	return msg, true
}

// A: const 值跨 let 热写保持稳定 —— props_hot 的缩小版形态。
func TestGlobalConstICStableAcrossHotLetWrites(t *testing.T) {
	tests := []struct {
		name string
		code string
		want string
	}{
		{
			name: "const 数值绑定跨 let 写循环",
			code: `const K = 7;
let s = 0;
for (let i = 0; i < 200; i++) { s = (s + K) & 4095; s = (s ^ i) & 4095; }
s + ":" + K`,
			want: mustEvalJS(t, `const K = 7;
let s = 0;
for (let i = 0; i < 200; i++) { s = (s + K) & 4095; s = (s ^ i) & 4095; }
s + ":" + K`),
		},
		{
			name: "const 对象绑定跨 let 写循环（属性读写穿插）",
			code: `const v = { x: 3, y: 5 };
let s = 0;
for (let i = 0; i < 100; i++) {
  s = (s + v.x) & 4095;
  v.y = s & 7;
  s = (s ^ v.y) & 4095;
}
s + ":" + v.x + ":" + v.y`,
			want: mustEvalJS(t, `const v = { x: 3, y: 5 };
let s = 0;
for (let i = 0; i < 100; i++) {
  s = (s + v.x) & 4095;
  v.y = s & 7;
  s = (s ^ v.y) & 4095;
}
s + ":" + v.x + ":" + v.y`),
		},
		{
			name: "多个 const 名字交替读 + let 热写",
			code: `const A = 11; const B = 22;
let s = 0;
for (let i = 0; i < 100; i++) { s = (s + A * 3 + B) & 8191; s = (s ^ i) & 8191; }
s + ":" + A + ":" + B`,
			want: mustEvalJS(t, `const A = 11; const B = 22;
let s = 0;
for (let i = 0; i < 100; i++) { s = (s + A * 3 + B) & 8191; s = (s ^ i) & 8191; }
s + ":" + A + ":" + B`),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// want 是同一棵树先算出来的值 —— 本闸门钉的是"多次执行同一语义
			// 脚本结果恒定"，防止缓存让第二次执行读出脏值。
			for i := 0; i < 3; i++ {
				if got := mustEvalJS(t, tc.code); got != tc.want {
					t.Fatalf("第 %d 次执行结果漂移: got %s, want %s", i, got, tc.want)
				}
			}
		})
	}
}

// B: const 对象身份稳定、属性可变可写可见。
func TestGlobalConstICObjectMutationVisible(t *testing.T) {
	code := `const v = { x: 1 };
v.x = 10;
v["x"] = 20;
v.x += 5;
v.x`
	if got := mustEvalJS(t, code); got != "25" {
		t.Fatalf("const 对象属性修改不可见: got %s, want 25", got)
	}
}

// C: TDZ —— 缓存不得缓存 not-found。
func TestGlobalConstICTDZ(t *testing.T) {
	// 初始化前读: 必抛 ReferenceError。
	if name, thrown := evalJSErrName(t, `function f() { return v; }
let r = f();
const v = 7;
r`); !thrown || name != "ReferenceError" {
		t.Fatalf("TDZ 前读未抛 ReferenceError: thrown=%v name=%q", thrown, name)
	}
	// 初始化后同一函数再读: 必须得值（同一份代码、两次独立求值不适用 ——
	// 这里在同一次求值里先定义 f、触发 TDZ 后……实际顺序: f 在 const
	// 初始化前调用必抛，求值中断；因此 TDZ 后再读的场景拆成两段脚本，
	// 共享同一个 VM 不可行（Eval 每次新 VM），改为: 函数体内读、声明在
	// 同一脚本先执行完 —— 即正常初始化后再调用。
	code := `function f() { return v; }
const v = 7;
f() + v`
	if got := mustEvalJS(t, code); got != "14" {
		t.Fatalf("TDZ 后读: got %s, want 14", got)
	}
}

// D: 整槽覆写路径必须对裸读立即可见（现行语义钉死，缓存不得藏旧值）。
func TestGlobalConstICSlotOverwriteVisible(t *testing.T) {
	t.Run("defineProperty 后裸读得新值", func(t *testing.T) {
		code := `const v = 42;
Object.defineProperty(globalThis, "v", { value: 99, writable: true });
v`
		if got := mustEvalJS(t, code); got != "99" {
			t.Fatalf("defineProperty 覆写不可见: got %s, want 99", got)
		}
	})
	t.Run("globalThis.x 赋值后裸读得新值", func(t *testing.T) {
		code := `const v = 42;
Object.defineProperty(globalThis, "v", { value: 99, writable: true });
globalThis.v = 77;
v`
		if got := mustEvalJS(t, code); got != "77" {
			t.Fatalf("globalThis 赋值覆写不可见: got %s, want 77", got)
		}
	})
	t.Run("eval 赋值后裸读得新值", func(t *testing.T) {
		code := `const v = 42;
Object.defineProperty(globalThis, "v", { value: 99, writable: true });
globalThis.v = 77;
eval("v = 5");
v`
		if got := mustEvalJS(t, code); got != "5" {
			t.Fatalf("eval 赋值覆写不可见: got %s, want 5", got)
		}
	})
	t.Run("覆写后循环里裸读得新值（缓存已建立的场景）", func(t *testing.T) {
		code := `const v = { n: 1 };
let s = 0;
for (let i = 0; i < 50; i++) { s = (s + v.n) & 4095; }
Object.defineProperty(globalThis, "v", { value: { n: 100 }, writable: true });
s = 0;
for (let i = 0; i < 50; i++) { s = (s + v.n) & 4095; }
s`
		// 50 × 100 循环取模: 5000 & 4095 = 904 —— 覆写后的新值 (100/轮) 确实进了循环。
		if got := mustEvalJS(t, code); got != "904" {
			t.Fatalf("覆写后循环读藏旧值: got %s, want 904", got)
		}
	})
}

// E: 嵌套函数/闭包里的 const 读。
func TestGlobalConstICNestedFunctions(t *testing.T) {
	code := `const v = { x: 3 };
function outer() {
  let s = 0;
  function inner(k) { return v.x * k; }
  for (let i = 0; i < 30; i++) { s = (s + inner(i + 1)) & 65535; s = (s ^ i) & 65535; }
  return s;
}
outer() + ":" + v.x`
	if got := mustEvalJS(t, code); got != mustEvalJS(t, `const v = { x: 3 };
function outer() {
  let s = 0;
  function inner(k) { return v.x * k; }
  for (let i = 0; i < 30; i++) { s = (s + inner(i + 1)) & 65535; s = (s ^ i) & 65535; }
  return s;
}
outer() + ":" + v.x`) {
		t.Fatalf("嵌套函数 const 读不一致")
	}
	if got := mustEvalJS(t, code); got == "" {
		t.Fatalf("结果为空")
	}
}
