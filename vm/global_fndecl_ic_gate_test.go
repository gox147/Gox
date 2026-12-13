package vm

// ===== 闸门: 全局函数声明绑定直读缓存的语义边界（T3-4 第三十四批，2026-12-11） =====
//
// 背景（docs/performance.md §12.38.6 靶子 1）：calls_hot 上 `add` 是顶层函数
// 声明（IsFnDecl、非 const），不入第三十三批的 const 直读缓存；而热循环里
// `t = add(t, i)` 的每次 let 写都 bump 全局 version，把 T2-4 的 version-IC
// 打穿 ⇒ `add` 的每次读都退回 map 哈希（2M 次/run）。
//
// 本批候选优化：让 IsFnDecl 绑定比照 const 进入「绑定槽纪元」直读缓存。
// 与 const 的唯一语义差别：fn 声明绑定允许被普通赋值改写（`f = g` 合法，
// 走 Environment.Set），因此 Set 命中 IsFnDecl 槽时必须 bump 纪元，否则
// 缓存会藏旧函数值。fn 重定义（DeclareGlobal）与 defineProperty 路径
// 本来就 bump 纪元（第三十三批口径）。
//
// 本文件在动任何生产代码**之前**钉死当前可观察语义（全部场景已在
// origin/main@27e65f1 基线二进制上人工确认）。缓存落地后这组闸门必须
// 原样全绿：
//
//  A. fn 声明值跨 let 热写循环保持稳定（正是缓存要服务的形态）；
//  B. 同脚本 fn 重定义对后续读可见（提升语义，node 同结果）；
//  C. 普通赋值改写 fn 名对后续读可见（含嵌套函数里的读 —— Set 必须 bump 纪元）；
//  D. defineProperty(globalThis, "f", {value}) 覆写对裸读可见 —— **现行基线
//     语义即如此（与 node 不同：规范上 fn 声明属性不可配置，node 下覆写
//     静默失败返回旧值）。以基线为准，与 const 闸门同一口径，见 §12.38.3**；
//  E. globalThis.f = ... 覆写对裸读可见；
//  F. 嵌套函数/闭包里的 fn 读与顶层一致。

import (
	"testing"
)

// A: fn 声明值跨 let 热写保持稳定 —— calls_hot 的缩小版形态。
func TestGlobalFnDeclICStableAcrossHotLetWrites(t *testing.T) {
	base := mustEvalJS(t, `function add(a, b) { return a + b; }
let s = 0;
for (let i = 0; i < 300; i++) { s = (s + add(s, i)) & 4095; }
s`)
	code := `function add(a, b) { return a + b; }
let s = 0;
for (let i = 0; i < 300; i++) { s = (s + add(s, i)) & 4095; }
s`
	if got := mustEvalJS(t, code); got != base {
		t.Fatalf("fn 读跨 let 热写循环不稳定: got %s, want %s", got, base)
	}
}

// B: 同脚本 fn 重定义对后续读可见（两个调用点都拿到新值）。
func TestGlobalFnDeclICRedefinitionVisible(t *testing.T) {
	base := mustEvalJS(t, `function f() { return 1; }
let r1 = f();
function f() { return 2; }
let r2 = f();
r1 + ":" + r2`)
	code := `function f() { return 1; }
let r1 = f();
function f() { return 2; }
let r2 = f();
r1 + ":" + r2`
	if got := mustEvalJS(t, code); got != base {
		t.Fatalf("fn 重定义对后续读不可见: got %s, want %s", got, base)
	}
}

// C: 普通赋值改写 fn 名必须立即可见 —— 这是 fn 缓存与 const 缓存的
// 语义分界，若 Set 漏了 bump 纪元，此闸门会红（读到旧函数）。
func TestGlobalFnDeclICAssignmentVisible(t *testing.T) {
	base := mustEvalJS(t, `function f() { return 1; }
let r1 = f();
f = function () { return 2; };
let r2 = f();
let r3 = f();
r1 + ":" + r2 + ":" + r3`)
	code := `function f() { return 1; }
let r1 = f();
f = function () { return 2; };
let r2 = f();
let r3 = f();
r1 + ":" + r2 + ":" + r3`
	if got := mustEvalJS(t, code); got != base {
		t.Fatalf("赋值改写 fn 名对后续读不可见: got %s, want %s", got, base)
	}
}

// C2: 赋值改写后，嵌套函数里的读同样必须拿到新值（缓存命中路径最深处）。
func TestGlobalFnDeclICAssignmentVisibleInClosure(t *testing.T) {
	base := mustEvalJS(t, `function f() { return 1; }
function reader() { return f(); }
let r1 = reader();
f = function () { return 7; };
let r2 = reader();
let r3 = reader();
r1 + ":" + r2 + ":" + r3`)
	code := `function f() { return 1; }
function reader() { return f(); }
let r1 = reader();
f = function () { return 7; };
let r2 = reader();
let r3 = reader();
r1 + ":" + r2 + ":" + r3`
	if got := mustEvalJS(t, code); got != base {
		t.Fatalf("赋值改写后嵌套函数里的 fn 读不一致: got %s, want %s", got, base)
	}
}

// C3: 赋值改写发生在热循环内（每轮 bump 纪元），读值仍须逐轮正确 ——
// 防止「纪元 bump 后缓存重填旧值」的实现走样。
func TestGlobalFnDeclICAssignmentInsideHotLoop(t *testing.T) {
	base := mustEvalJS(t, `function f() { return 0; }
let s = 0;
for (let i = 0; i < 50; i++) {
  f = function () { return i; };
  s = (s * 2 + f()) & 65535;
}
s`)
	code := `function f() { return 0; }
let s = 0;
for (let i = 0; i < 50; i++) {
  f = function () { return i; };
  s = (s * 2 + f()) & 65535;
}
s`
	if got := mustEvalJS(t, code); got != base {
		t.Fatalf("热循环内改写 fn 名读值不一致: got %s, want %s", got, base)
	}
}

// D: defineProperty 覆写 fn 名对裸读可见 —— 以基线现行语义为准
// （与 node 不同，见文件头说明 D）。
func TestGlobalFnDeclICDefinePropertyVisible(t *testing.T) {
	base := mustEvalJS(t, `function f() { return 1; }
let s = f();
Object.defineProperty(globalThis, "f", { value: function () { return 100; } });
let after = f();
s + ":" + after`)
	code := `function f() { return 1; }
let s = f();
Object.defineProperty(globalThis, "f", { value: function () { return 100; } });
let after = f();
s + ":" + after`
	if got := mustEvalJS(t, code); got != base {
		t.Fatalf("defineProperty 覆写 fn 名不可见: got %s, want %s", got, base)
	}
}

// E: globalThis.f = ... 覆写对裸读可见。
func TestGlobalFnDeclICGlobalThisWriteVisible(t *testing.T) {
	base := mustEvalJS(t, `function f() { return 1; }
let r1 = f();
globalThis.f = function () { return 2; };
let r2 = f();
r1 + ":" + r2`)
	code := `function f() { return 1; }
let r1 = f();
globalThis.f = function () { return 2; };
let r2 = f();
r1 + ":" + r2`
	if got := mustEvalJS(t, code); got != base {
		t.Fatalf("globalThis.f 覆写不可见: got %s, want %s", got, base)
	}
}

// F: 嵌套函数 / 闭包里的 fn 读与顶层一致（含互相递归形态）。
func TestGlobalFnDeclICNestedConsistency(t *testing.T) {
	base := mustEvalJS(t, `function fib(n) { if (n < 2) return n; return fib(n - 1) + fib(n - 2); }
let a = fib(15);
function fib2(n) { if (n < 2) return n; return fib2(n - 1) + fib2(n - 2); }
fib2 = fib;
let b = fib2(15);
a + ":" + b`)
	code := `function fib(n) { if (n < 2) return n; return fib(n - 1) + fib(n - 2); }
let a = fib(15);
function fib2(n) { if (n < 2) return n; return fib2(n - 1) + fib2(n - 2); }
fib2 = fib;
let b = fib2(15);
a + ":" + b`
	if got := mustEvalJS(t, code); got != base {
		t.Fatalf("嵌套/递归 fn 读与顶层不一致: got %s, want %s", got, base)
	}
}
