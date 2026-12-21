package parser

import (
	"testing"
)

// ===== 持续攻坚 round49: 单语句位置声明早错 (Annex B 分区) 根因簇 =====
//
// 规范 (sec-if-statement / sec-iteration-statements / sec-labelled-statements /
// sec-with-statement 的早期错误 + Annex B):
//   - Statement 产生式不含 Declaration ⇒ let/const/class 在单语句位置一律早错;
//   - 普通 function 声明仅在 sloppy 的 if 子句 (B.3.4) 与标签体 (B.3.2) 合法,
//     严格模式一律非法; 循环体 (while/for/for-in/for-of/do-while) 无豁免;
//   - generator / async / async-generator 函数声明无 Annex B 豁免, 一律非法;
//   - IsLabelledFunction(Statement) (标签链最内层是函数声明) 在 if/循环/with
//     的 Statement 位置一律非法。
func TestSingleStatementPositionDeclarations(t *testing.T) {
	invalid := []string{
		// 循环体函数声明 (sloppy 也非法)
		`while (false) function f() {}`,
		`for (; false; ) function f() {}`,
		`for (x in {}) function f() {}`,
		`for (x of []) function f() {}`,
		`do function f() {} while (false)`,
		// 循环体生成器/async 声明
		`while (false) function* g() {}`,
		`while (false) async function f() {}`,
		`for (; false; ) async function* g() {}`,
		// if 子句里的生成器/async (Annex B 只覆盖普通 function)
		`if (true) function* g() {}`,
		`if (true) async function f() {}`,
		`if (true) async function* g() {}`,
		`if (true) ; else function* g() {}`,
		`if (true) function f() {} else function* g() {}`,
		// if/循环 下的带标签函数声明 (IsLabelledFunction)
		`if (false) label1: label2: function f() {}`,
		`while (false) label: function f() {}`,
		`for (; false; ) label1: label2: function f() {}`,
		`with ({}) label1: label2: function f() {}`,
		// 标签体: 词法/class/generator/async 声明
		`label: let x;`,
		`label: const x = null;`,
		`label: class C {}`,
		`label: function* g() {}`,
		`label: async function f() {}`,
		`label: async function* g() {}`,
		// 标签体普通函数在严格模式非法
		`"use strict"; label: function g() {}`,
		// 严格模式 if 子句普通函数非法
		`"use strict"; if (true) function f() {}`,
	}
	for _, src := range invalid {
		t.Run("invalid/"+src, func(t *testing.T) {
			if _, ok := parseSrc(t, src); ok {
				t.Errorf("期望早错但 ParseProgram 静默通过: %s", src)
			}
		})
	}

	valid := []string{
		// Annex B B.3.4: sloppy 的 if 子句普通函数声明合法
		`if (true) function f() {}`,
		`if (false) ; else function f() {}`,
		`if (true) function f() {} else function g() {}`,
		// Annex B B.3.2: sloppy 的标签体普通函数声明合法 (含嵌套标签)
		`label: function g() {}`,
		`label1: label2: function f() {}`,
		// 块 / 语句表中声明合法
		`if (true) { function f() {} const x = 1; }`,
		// var 是 VariableStatement, 在单语句位置合法
		`if (true) var x = 1;`,
		`while (false) var x = 1;`,
	}
	for _, src := range valid {
		t.Run("valid/"+src, func(t *testing.T) {
			if _, ok := parseSrc(t, src); !ok {
				t.Errorf("期望合法但报错: %s", src)
			}
		})
	}
}
