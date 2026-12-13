package vm

// ===== 闸门: GET_PROP 方法读单态 IC 的语义边界（T3-4 第三十五批，2026-12-11） =====
//
// 背景（docs/performance.md §12.39.5 靶子 1）：pprof（props/calls 探针负载）
// 里 getPropProtoAware 合计 ~6.2%（GetProperty 5.44% + protoChainHasProxy
// 0.78%），其中属性 map 哈希是主头。本批候选：对 *object.Object 接收者的
// GET_PROP 加单态直读缓存（(接收者, 属性名) → 解析结果），命中路径免 map
// 哈希与原型链扫描；失效判据是对象级属性纪元（任何属性变更与 Proto 重挂
// 都 bump）。
//
// 本文件在动任何生产代码**之前**钉死当前可观察语义（全部场景已在
// origin/main@基线二进制上人工确认）。IC 落地后这组闸门必须原样全绿：
//
//  A. 稳定方法读（正是缓存要服务的形态：v.len2 / o.m）跨热写循环结果稳定；
//  B. 同属性覆写立即可见（值写 → 读得新值）；
//  C. 别的属性写不打穿本属性缓存（props_hot 的 v.x / v.y 穿插形态）；
//  D. delete 自有属性后回落原型链；
//  E. defineProperty 覆写数据属性 / 改访问器可见；
//  F. 访问器（getter）每次都执行——getter 有副作用时缓存不得藏值；
//  G. __proto__ / setPrototypeOf 重挂后新链方法立即可见；
//  H. 原型链上的方法重定义可见（owner 纪元失效）;
//  I. not-found 之后补定义可见（缓存不得藏 undefined）;
//  J. 原型链含 Proxy 时 trap 仍生效（IC 不得绕过）;
//  K. 类实例 + 继承方法（构造器模式，props_hot Vec 形态）。

import (
	"strings"
	"testing"
)

func getPropGateEval(t *testing.T, code string) string {
	t.Helper()
	v := evalJS(t, code)
	if v == nil {
		return ""
	}
	return v.Inspect()
}

func getPropGateErrName(t *testing.T, code string) (string, bool) {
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

// A: 稳定方法读跨热写循环（calls_hot o.m 的缩小版）。
func TestGetPropICMethodReadStable(t *testing.T) {
	code := `function add(a, b) { return a + b; }
const o = { bias: 3, m(a) { return a + this.bias; } };
let t = 0;
for (let i = 0; i < 500; i++) { t = add(t, i) & 65535; }
for (let i = 0; i < 500; i++) { t = o.m(t) & 65535; }
"calls=" + t`
	want := getPropGateEval(t, code)
	if !strings.HasPrefix(want, "calls=") {
		t.Fatalf("脚本自身失败: %v", want)
	}
	if got := getPropGateEval(t, code); got != want {
		t.Fatalf("重复执行结果漂移: want %s, got %s", want, got)
	}
}

// B: 同属性覆写立即可见。
func TestGetPropICOverwriteVisible(t *testing.T) {
	code := `const o = { v: 1 };
let a = o.v;
o.v = 42;
let b = o.v;
o.v = a + b + 1;
"res=" + (a + "," + b + "," + o.v)`
	if got := getPropGateEval(t, code); got != "res=1,42,44" {
		t.Fatalf("覆写不可见: %s", got)
	}
}

// C: 其它属性的写不打穿本属性缓存（props_hot v.x/v.y 穿插形态）。
func TestGetPropICOtherSlotWriteNoStale(t *testing.T) {
	code := `const v = { x: 3, y: 5 };
let s = 0;
for (let i = 0; i < 100; i++) {
  s = (s + v.x) & 4095;
  v.y = s & 7;
  s = (s ^ v.y) & 4095;
}
"res=" + (s + ":" + v.x + ":" + v.y)`
	want := getPropGateEval(t, code)
	if !strings.HasPrefix(want, "res=") {
		t.Fatalf("脚本自身失败: %v", want)
	}
	if got := getPropGateEval(t, code); got != want {
		t.Fatalf("穿插读写结果漂移: want %s, got %s", want, got)
	}
}

// D: delete 自有属性后回落原型链。
func TestGetPropICDeleteFallsBackToProto(t *testing.T) {
	code := `const proto = { m() { return "proto-m"; } };
const o = Object.create(proto);
o.m = function () { return "own-m"; };
const a = o.m();
delete o.m;
const b = o.m();
"a=" + a + ",b=" + b`
	if got := getPropGateEval(t, code); got != "a=own-m,b=proto-m" {
		t.Fatalf("delete 回落不对: %s", got)
	}
}

// E: defineProperty 覆写数据属性 / 改访问器可见。
func TestGetPropICDefinePropertyVisible(t *testing.T) {
	code := `const o = { v: 1 };
const a = o.v;
Object.defineProperty(o, "v", { value: 99, writable: true, enumerable: true, configurable: true });
const b = o.v;
Object.defineProperty(o, "v", { get: function () { return "acc"; } });
const c = o.v;
"a=" + a + ",b=" + b + ",c=" + c`
	if got := getPropGateEval(t, code); got != "a=1,b=99,c=acc" {
		t.Fatalf("defineProperty 不可见: %s", got)
	}
}

// F: 访问器 getter 有副作用时每次读都必须执行——缓存不得藏 getter 结果。
func TestGetPropICGetterSideEffectEachRead(t *testing.T) {
	code := `let n = 0;
const o = { get v() { n++; return n; } };
const a = o.v;
const b = o.v;
const c = o.v;
"a=" + a + ",b=" + b + ",c=" + c`
	if got := getPropGateEval(t, code); got != "a=1,b=2,c=3" {
		t.Fatalf("getter 副作用被藏: %s", got)
	}
}

// G: __proto__ / setPrototypeOf 重挂后新链方法立即可见。
func TestGetPropICProtoReassignVisible(t *testing.T) {
	code := `const p1 = { m() { return "p1"; } };
const p2 = { m() { return "p2"; } };
const o = Object.create(p1);
const a = o.m();
o.__proto__ = p2;
const b = o.m();
Object.setPrototypeOf(o, p1);
const c = o.m();
"a=" + a + ",b=" + b + ",c=" + c`
	if got := getPropGateEval(t, code); got != "a=p1,b=p2,c=p1" {
		t.Fatalf("原型重挂不可见: %s", got)
	}
}

// H: 原型链上的方法重定义可见（owner 纪元失效面）。
func TestGetPropICProtoMethodRedefinedVisible(t *testing.T) {
	code := `function Vec() {}
Vec.prototype.len2 = function () { return 1; };
const v = new Vec();
const a = v.len2();
Vec.prototype.len2 = function () { return 7; };
const b = v.len2();
delete Vec.prototype.len2;
Vec.prototype.len2 = function () { return 13; };
const c = v.len2();
"a=" + a + ",b=" + b + ",c=" + c`
	if got := getPropGateEval(t, code); got != "a=1,b=7,c=13" {
		t.Fatalf("原型方法重定义不可见: %s", got)
	}
}

// I: not-found 之后补定义可见（缓存不得藏 undefined）。
func TestGetPropICNotFoundThenDefined(t *testing.T) {
	code := `const o = {};
let a = typeof o.missing;
o.missing = 41;
let b = o.missing;
delete o.missing;
let c = typeof o.missing;
"a=" + a + ",b=" + b + ",c=" + c`
	if got := getPropGateEval(t, code); got != "a=undefined,b=41,c=undefined" {
		t.Fatalf("not-found→定义 转换不对: %s", got)
	}
}

// J: 原型链含 Proxy 时 trap 仍生效（IC 不得绕过）。
func TestGetPropICProtoChainProxyStillTraps(t *testing.T) {
	code := `const target = { m() { return "plain"; } };
const viaProxy = new Proxy(target, {
  get(tg, key) { if (key === "m") return function () { return "trapped"; }; return tg[key]; }
});
const o = Object.create(viaProxy);
"a=" + o.m() + ",b=" + target.m()`
	if got := getPropGateEval(t, code); got != "a=trapped,b=plain" {
		t.Fatalf("Proxy trap 被 IC 绕过: %s", got)
	}
}

// K: 类实例 + 继承方法（props_hot Vec 形态）。
func TestGetPropICClassInstancePattern(t *testing.T) {
	code := `class Vec {
  constructor(x, y) { this.x = x; this.y = y; }
  len2() { return this.x * this.x + this.y * this.y; }
}
const v = new Vec(3, 4);
let s = 0;
for (let i = 0; i < 100; i++) {
  v.y = i & 7;
  s = (s + v.len2()) & 1048575;
}
"res=" + (s + ":" + v.len2())`
	want := getPropGateEval(t, code)
	if !strings.HasPrefix(want, "res=") {
		t.Fatalf("脚本自身失败: %v", want)
	}
	if got := getPropGateEval(t, code); got != want {
		t.Fatalf("类实例模式结果漂移: want %s, got %s", want, got)
	}
}

// L: TypeError 语义不受影响（null/undefined 读属性仍抛）。
func TestGetPropICNullReadStillThrows(t *testing.T) {
	if name, ok := getPropGateErrName(t, `const n = null; n.x;`); !ok || name != "TypeError" {
		t.Fatalf("null 读属性未抛 TypeError: %v (%v)", name, ok)
	}
	if name, ok := getPropGateErrName(t, `const u = undefined; u.m;`); !ok || name != "TypeError" {
		t.Fatalf("undefined 读属性未抛 TypeError: %v (%v)", name, ok)
	}
}
