package vm

import "testing"

// ===== eval 语句完成值 (Completion value, 规范 sec-performeval / ScriptEvaluation) =====
//
// 规范要求 eval 返回其源码 ScriptBody 的语句完成值 (Completion value), 而不是
// 恒 undefined。落点:
//   - compiler: 最外层 eval 包装函数分配隐藏 completionSlot; 表达式语句把值写入
//     槽 (不丢弃); 控制语句 (if/while/do/switch/try/with/for/for-in/for-of) 入口
//     复位为 undefined (对应规范 UpdateEmpty); 块语句不复位; try 的 finally 体
//     与 for 头 init 关闭追踪 (规范 13.15.8 / ForStatement 语义);
//   - stdlib/eval.go: 多语句源码走 EvalCompletionValue 编译桥, 单表达式仍走
//     `return (expr)`; 声明语句开头的源码不得走表达式包装;
//   - stdlib/eval.go: 类字段初始化器内的直接 eval, new.target 允许出现但值为
//     undefined (初始化器在构造器帧内联编译, 不能把构造器的 new.target 带进去)。

// TestEvalCompletionValueMultiStatement 多语句源码的完成值取最后一条产生值的语句。
func TestEvalCompletionValueMultiStatement(t *testing.T) {
	_, res := runEvalVM(t, `eval("1; 2;") === 2`)
	assertBoolean(t, res, true)

	_, res = runEvalVM(t, `eval("var x = 1; x + 1") === 2`)
	assertBoolean(t, res, true)

	// var 声明本身不产生值: 前面的表达式值保留。
	_, res = runEvalVM(t, `eval("41; var y = 1;") === 41`)
	assertBoolean(t, res, true)

	// 空语句/空源码: undefined。
	_, res = runEvalVM(t, `eval("") === undefined`)
	assertBoolean(t, res, true)

	_, res = runEvalVM(t, `eval("1; ;") === 1`)
	assertBoolean(t, res, true)
}

// TestEvalCompletionValueBlocks 块语句不重置完成值, 空块保留前值。
func TestEvalCompletionValueBlocks(t *testing.T) {
	_, res := runEvalVM(t, `eval("1; { }") === 1`)
	assertBoolean(t, res, true)

	_, res = runEvalVM(t, `eval("1; { 2; }") === 2`)
	assertBoolean(t, res, true)
}

// TestEvalCompletionValueControlStatements 控制语句按规范 UpdateEmpty 语义:
// 入口先视为 empty (无值), 空分支结果回退为 undefined, 而非保留更早的值。
func TestEvalCompletionValueControlStatements(t *testing.T) {
	cases := []string{
		`eval("1; if (false) 2;") === undefined`,
		`eval("1; if (true) 2;") === 2`,
		`eval("1; if (false) 2; else 3;") === 3`,
		`eval("1; while (false) 2;") === undefined`,
		`eval("1; for (; false;) 2;") === undefined`,
		`eval("1; do { 2; } while (false)") === 2`,
		`eval("1; switch (1) { case 1: break; }") === undefined`,
		`eval("1; switch (1) { case 1: 3; }") === 3`,
		`eval("1; with ({}) { }") === undefined`,
		`eval("1; with ({}) { 2; }") === 2`,
		`eval("1; for (var i = 0; i < 1; i++) { 7; }") === 7`,
		`eval("1; for (var k in {a:1}) { }") === undefined`,
	}
	for _, c := range cases {
		_, res := runEvalVM(t, c)
		assertBoolean(t, res, true)
	}
}

// TestEvalCompletionValueTry try/catch/finally:
//   - try 块的完成值在正常路径保留;
//   - catch 体入口重置 (catch 为空 → undefined), 体尾表达式值生效;
//   - finally 体的值不影响最终完成值 (规范 13.15.8), 正常完成时保留 try/catch 值。
func TestEvalCompletionValueTry(t *testing.T) {
	cases := []string{
		`eval("1; try { 2; } finally { }") === 2`,
		`eval("1; try { 2; } finally { 3; }") === 2`,
		`eval("1; try { throw 5; } catch (e) { 6; }") === 6`,
		`eval("1; try { throw 5; } catch (e) { }") === undefined`,
		`eval("1; try { throw 5; } catch (e) { } finally { 9; }") === undefined`,
	}
	for _, c := range cases {
		_, res := runEvalVM(t, c)
		assertBoolean(t, res, true)
	}
}

// TestEvalCompletionValueDeclarationStart 以声明语句开头的源码不能走
// `return (expr)` 表达式包装 (否则 class/function 声明被解析成表达式、返回值非法)。
func TestEvalCompletionValueDeclarationStart(t *testing.T) {
	cases := []string{
		`eval("1; function f() {}") === 1`,
		`eval("1; class C {}") === 1`,
		`eval("1; var a = 2;") === 1`,
		`eval("1; let b = 2;") === 1`,
		`eval("1; async function f2() {}") === 1`,
	}
	for _, c := range cases {
		_, res := runEvalVM(t, c)
		assertBoolean(t, res, true)
	}
}

// TestEvalCompletionValueStrictInjection 严格调用者注入的 "use strict" 指令
// 不属于用户源码, 不得成为完成值; 调用者严格且源码无指令时 eval("1+1") 仍为 2。
func TestEvalCompletionValueStrictInjection(t *testing.T) {
	_, res := runEvalVM(t, `(function(){ "use strict"; return eval("1 + 1"); })() === 2`)
	assertBoolean(t, res, true)

	// 用户源码自带指令: 指令本身是表达式语句, 保留其值 (与 node 一致)。
	_, res = runEvalVM(t, `eval("\"use strict\";") === "use strict"`)
	assertBoolean(t, res, true)

	_, res = runEvalVM(t, `eval("\"use strict\"; 1;") === 1`)
	assertBoolean(t, res, true)
}

// TestEvalNewTargetInClassFieldInitializer 类字段初始化器内直接 eval:
// new.target 允许出现且值为 undefined (Node 实测一致), 不能泄漏构造器的 new.target;
// 构造器内直接 eval 的 new.target 仍为构造目标。
func TestEvalNewTargetInClassFieldInitializer(t *testing.T) {
	_, res := runEvalVM(t, `
		var executed = false;
		class C { x = eval("executed = true; new.target;"); y = eval("new.target"); }
		var c = new C();
		executed === true && c.x === undefined && c.y === undefined`)
	assertBoolean(t, res, true)

	_, res = runEvalVM(t, `
		class D { constructor(){ this.z = eval("new.target"); } }
		new D().z === D`)
	assertBoolean(t, res, true)
}
