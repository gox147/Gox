package parser

import (
	"testing"
)

// ===== 持续攻坚 round46: generator 体内 yield 作标识符引用的操作数早错 =====
//
// 规范 (sec-identifiers-static-semantics-early-errors): IdentifierReference ::
// Identifier 带 [Yield] 参数时, StringValue 为 "yield" 是 SyntaxError。
// 即 generator/async-generator 体里 yield 是保留字, 只能构成 YieldExpression;
// 而 YieldExpression 属 AssignmentExpression 层, 只能出现在赋值表达式允许的
// 位置。当 yield 落到一元 / 二元 / 调用 / 成员表达式的操作数位置时, 它只能被
// 解析成 IdentifierReference —— 在 [+Yield] 语境下这是早错。
//
// 典型形态 (test262 yield-as-identifier-reference / yield-weak-binding 一族,
// 28 例, 跨 function/class/object/generator 各类 generator 方法):
//   void yield;
//   yield 3 + yield 4;   // 第二个 yield 落在 ADD 操作数位置
//   3 + yield 4;
// 而以下合法形态必须放行 (见 parser/yield_empty_expression_test.go):
//   return yield + 1;    // yield 的操作数是 +1, 整体是 YieldExpression
//   yield; / yield* gen(); / f(yield); / [yield]; / yield, yield;

// TestYieldAsIdentifierOperandInGenerator 覆盖 generator 各类宿主里 yield
// 落在非法操作数位置时必须在解析期报 SyntaxError。
func TestYieldAsIdentifierOperandInGenerator(t *testing.T) {
	invalid := []string{
		`function* g() { void yield; }`,
		`function* g() { typeof yield; }`,
		`function* g() { !yield; }`,
		`function* g() { -yield; }`,
		`function* g() { yield 3 + yield 4; }`,
		`function* g() { 3 + yield 4; }`,
		`function* g() { yield + yield; }`,
		`async function *g() { void yield; }`,
		`var g = function*() { void yield; };`,
		`var g = async function *() { void yield; };`,
		`var obj = { *m() { void yield; } };`,
		`var obj = { async *m() { void yield; } };`,
		`var obj = { *m() { yield 3 + yield 4; } };`,
		`class C { *m() { void yield; } }`,
		`class C { static *m() { void yield; } }`,
		`class C { async *m() { void yield; } }`,
		`class C { *#m() { void yield; } }`,
		`class C { static async *#m() { void yield; } }`,
		`var C = class { *m() { void yield; } };`,
	}
	for _, src := range invalid {
		t.Run(src, func(t *testing.T) {
			if _, ok := parseSrc(t, src); ok {
				t.Errorf("generator 语境下 yield 作标识符引用应报 SyntaxError, 但静默通过\nsrc: %s", src)
			}
		})
	}
}

// TestYieldExpressionOperandPositionsStayValid 反向守卫: yield 在赋值表达式
// 允许的位置仍须放行, 不能被上面的早错误伤。
func TestYieldExpressionOperandPositionsStayValid(t *testing.T) {
	valid := []string{
		`function* g() { return yield + 1; }`,
		`function* g() { yield; }`,
		`function* g() { yield* gen(); }`,
		`function* g() { f(yield); }`,
		`function* g() { f(yield, 1); }`,
		`function* g() { [yield]; }`,
		`function* g() { return (yield); }`,
		`function* g() { yield, yield; }`,
		`function* g() { var x = yield; }`,
		`function* g() { x = yield; }`,
		`function* g() { x = yield 3; }`,
		`function* g() { return x ? yield : 1; }`,
		`function* g() { return { [yield]: 1 }; }`,
		`function* g() { return [...yield]; }`,
		`function* g() { return { a: yield }; }`,
		"function* g() { yield\n+1; }",
	}
	for _, src := range valid {
		t.Run(src, func(t *testing.T) {
			if _, ok := parseSrc(t, src); !ok {
				t.Errorf("yield 在赋值表达式允许位置应合法, 但报了语法错误\nsrc: %s", src)
			}
		})
	}
}
