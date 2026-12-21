package parser

import "testing"

// ===== 严格模式 eval/arguments 绑定名与赋值目标早错 (持续攻坚 round43) =====
//
// 规范 (ES2023): 严格模式代码里 eval / arguments 不得作 BindingIdentifier
// (var/let/const/for-in/for-of/catch) 或赋值目标 (简单/复合/逻辑赋值、++/--)。
// 非严格代码里这些都是合法的 (sloppy / Annex B 语义), 不得误伤。

func TestStrictEvalArgumentsEarlyErrors(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr bool
	}{
		// ---- 绑定名 (var / let / const) ----
		{"var eval", `"use strict"; var eval;`, true},
		{"var arguments", `"use strict"; var arguments = 1;`, true},
		{"var 多声明含 eval", `"use strict"; var a = 1, eval = 2;`, true},
		{"let eval", `"use strict"; let eval;`, true},
		{"const arguments", `"use strict"; const arguments = 1;`, true},
		{"函数体 use strict 内的 var eval", `function f() { "use strict"; var eval; }`, true},
		// ---- for-in / for-of 头绑定 ----
		{"for-in var eval", `"use strict"; for (var eval in {}) {}`, true},
		{"for-of let arguments", `"use strict"; for (let arguments of []) {}`, true},
		// ---- catch 参数 ----
		{"catch eval", `"use strict"; try {} catch (eval) {}`, true},
		{"catch arguments", `"use strict"; try {} catch (arguments) {}`, true},
		// ---- 赋值目标 (简单 / 复合 / 逻辑) ----
		{"简单赋值 eval", `"use strict"; eval = 1;`, true},
		{"复合赋值 arguments", `"use strict"; arguments += 1;`, true},
		{"逻辑与赋值 eval", `"use strict"; eval &&= 1;`, true},
		{"逻辑或赋值 arguments", `"use strict"; arguments ||= 1;`, true},
		{"空值赋值 eval", `"use strict"; eval ??= 1;`, true},
		// ---- 更新目标 ++/-- ----
		{"后缀 eval++", `"use strict"; eval++;`, true},
		{"前缀 ++arguments", `"use strict"; ++arguments;`, true},
		{"后缀 arguments--", `"use strict"; arguments--;`, true},
		{"前缀 --eval", `"use strict"; --eval;`, true},
		// ---- 非严格: 全部合法, 绝不能误伤 ----
		{"sloppy var eval", `var eval;`, false},
		{"sloppy var arguments", `var arguments = 1;`, false},
		{"sloppy 赋值 eval", `eval = 1;`, false},
		{"sloppy eval++", `eval++;`, false},
		{"sloppy catch arguments", `try {} catch (arguments) {}`, false},
		{"sloppy for-in var eval", `for (var eval in {}) {}`, false},
		// ---- 严格模式合法用法: eval/arguments 作引用/属性名/调用 ----
		{"严格 eval 作调用引用", `"use strict"; eval("1");`, false},
		{"严格 arguments 作引用", `"use strict"; function f() { return arguments[0]; }`, false},
		{"严格 obj.eval 属性名", `"use strict"; obj.eval = 1;`, false},
		{"严格 obj.arguments 属性名", `"use strict"; obj.arguments++;`, false},
		{"严格 {eval} 简写属性", `"use strict"; var eval = 1; var o = { eval };`, true}, // 简写键 eval 本身在严格下也是绑定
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
