package parser

import "testing"

// ===== 表达式静态语义早期错误 (持续攻坚 round62) =====
//
// 覆盖指数左一元、?? 与 &&/|| 混用、可选链 tagged template、对象字面量
// PropertyDefinition/MethodDefinition 早错。重点验证「括号隔离」与
// 「sloppy 合法」两类反例，防止过度拦截。

func TestExpressionEarlyErrors(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr bool
	}{
		// ---- `**` 左一元运算符 ----
		{"-3 ** 2", `-3 ** 2;`, true},
		{"~3 ** 2", `~3 ** 2;`, true},
		{"!x ** 2", `!x ** 2;`, true},
		{"delete x.y ** 2", `delete x.y ** 2;`, true},
		{"typeof x ** 2", `typeof x ** 2;`, true},
		{"void 0 ** 2", `void 0 ** 2;`, true},
		{"+3 ** 2", `+3 ** 2;`, true},
		{"括号 -1n ** -1n", `(-1n) ** -1n;`, false},
		{"右操作数一元 1n ** -1n", `1n ** -1n;`, false},
		{"UpdateExpression 前缀 ++x ** 2", `++x ** 2;`, false},
		{"普通 2 ** 3", `2 ** 3;`, false},

		// ---- ?? 与 &&/|| 混用 ----
		{"0 && 0 ?? true", `0 && 0 ?? true;`, true},
		{"0 || 0 ?? true", `0 || 0 ?? true;`, true},
		{"0 ?? 0 && true", `0 ?? 0 && true;`, true},
		{"0 ?? 0 || true", `0 ?? 0 || true;`, true},
		{"(0 && 0) ?? true", `(0 && 0) ?? true;`, false},
		{"0 ?? (0 && true)", `0 ?? (0 && true);`, false},
		{"纯 ?? 链", `a ?? b ?? c;`, false},
		{"纯 && 链", `a && b && c;`, false},

		// ---- 可选链 tagged template ----
		{"null?.fn`hello`", "null?.fn`hello`;", true},
		{"a?.b()`x`", "a?.b()`x`;", true},
		{"(null?.fn)`hello`", "(null?.fn)`hello`;", false},
		{"普通 tagged template", "tag`hello`;", false},

		// ---- 对象字面量 shorthand ----
		{"strict implements 简写", `"use strict"; var implements = 1; var o = { implements };`, true},
		{"strict static 简写", `"use strict"; var static = 1; var o = { static };`, true},
		{"sloppy implements 简写", `var implements = 1; var o = { implements };`, false},
		{"计算名简写 ({[x]})", `var x = "y"; var o = { [x] };`, true},
		{"数字键简写 ({0})", `var o = { 0 };`, true},
		{"星号前缀 ({* foo})", `var o = { * foo };`, true},
		{"正常 shorthand", `var x = 1; var o = { x };`, false},
		{"正常方法简写", `var o = { *foo() {} };`, false},

		// ---- 重复 __proto__ ----
		{"重复 __proto__", `var o = { __proto__: null, '__proto__': null };`, true},
		{"单个 __proto__", `var o = { __proto__: null, a: 1 };`, false},
		{"__proto__ 方法不冲突", `var o = { __proto__: null, __proto__() {} };`, false},
		{"解构赋值模式重复 __proto__ 合法", `var value = {}, x, y; ({ __proto__: x, __proto__: y } = value);`, false},

		// ---- 访问器 / 方法形参 ----
		{"getter 带参数", `var o = { get a(x = 1) {} };`, true},
		{"setter 零参数", `var o = { set a() {} };`, true},
		{"setter 两参数", `var o = { set a(x, y) {} };`, true},
		{"setter rest 参数", `var o = { set a(...x) {} };`, true},
		{"正常 getter/setter", `var o = { get a() {}, set a(x) {} };`, false},
		{"对象方法重复形参", `var o = { foo(a, a) {} };`, true},
		{"async 对象方法重复形参", `var o = { async foo(a, a) {} };`, true},
		{"对象生成器私有名", `var o = { * #m() {} };`, true},

		// ---- strict FutureReservedWord 赋值目标 ----
		{"strict public = 42", `"use strict"; public = 42;`, true},
		{"strict static = 42", `"use strict"; static = 42;`, true},
		{"sloppy public = 42", `public = 42;`, false},
		{"strict obj.public = 42", `"use strict"; obj.public = 42;`, false},
		{"getter 体内 strict public = 42", `var o = { get x() { "use strict"; public = 42; } };`, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := parseSrc(t, tc.src)
			if ok == tc.wantErr {
				t.Errorf("wantErr=%v 但 ok=%v\nsrc: %s", tc.wantErr, ok, tc.src)
			}
		})
	}
}
