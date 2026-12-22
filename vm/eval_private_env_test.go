package vm

import (
	"strings"
	"testing"
)

// ===== 直接 eval 继承调用者 PrivateEnvironment (私有名可见性) =====
//
// 规范 18.2.1.1.1 PerformEval / MakePrivateReference: 直接 eval 代码的
// PrivateEnvironment 是调用点的 PrivateEnvironment, 因此类方法/字段初始化器
// 内的直接 eval 可以访问包围类的私有字段/方法/访问器, 且私有键沿用本次类
// 求值的 brand (别的类里同名私有成员不可越权访问)。间接 eval / 全局 eval
// 没有私有环境, 引用 #name 是 SyntaxError。
//
// Gox 的 eval 是独立编译单元 (stdlib 侧经编译桥解析), 无法 OP_LOAD 外层帧
// 的私有键前缀槽。故:
//   - 编译器把每层词法私有环境 (槽号 + 声明的私有裸名) 写进 FunctionMetadata;
//   - VM 在直接 eval 调用点从当前帧读出这些槽, 拼出私有名 → per-evaluation
//     运行时键映射, 经 object 桥传给 eval 内建;
//   - eval 单元 parser 在栈底压入调用点可见私有名 (早错校验), compiler 用
//     这些运行时键内联私有访问 (brand 与外层一致)。
func TestDirectEvalPrivateNameVisibility(t *testing.T) {
	got := evalOut(t, `
		class C {
			#m = 44;
			get #g() { return this.#m + 1; }
			set #s(v) { this.#m = v; }
			#meth() { return this.#m + 2; }
			static #sm = 7;
			static #smeth() { return 8; }

			field() { return eval('this.#m'); }
			init = eval('this.#m');
			getter() { return eval('this.#g'); }
			setter() { return eval('this.#s = 50'); }
			method() { return eval('this.#meth()'); }
			static staticField() { return eval('this.#sm'); }
			static staticMethod() { return eval('this.#smeth()'); }
		}
		class D {
			#m = 99;
			get #g() { return 99; }
			set #s(v) { throw new Error('setter of D'); }
			#meth() { return 99; }
			static #sm = 99;
			static #smeth() { return 99; }
		}
		let c = new C();
		__out.push('field:' + c.field());
		__out.push('init:' + c.init);
		__out.push('getter:' + c.getter());
		c.setter();
		__out.push('setter:' + c.field());
		__out.push('method:' + c.method());
		__out.push('staticField:' + C.staticField());
		__out.push('staticMethod:' + C.staticMethod());
		// brand check: 传入 D 的实例必须抛 TypeError, 而非读/写 D 的同名私有成员
		try { c.field.call(new D()); __out.push('brand:no-throw'); }
		catch (e) { __out.push('brand:' + e.name); }
		try { c.getter.call(new D()); __out.push('brandG:no-throw'); }
		catch (e) { __out.push('brandG:' + e.name); }
		try { C.staticField.call(D); __out.push('brandS:no-throw'); }
		catch (e) { __out.push('brandS:' + e.name); }
	`)
	want := []string{
		"field:44", "init:44", "getter:45", "setter:50", "method:52",
		"staticField:7", "staticMethod:8",
		"brand:TypeError", "brandG:TypeError", "brandS:TypeError",
	}
	gotLines := strings.Split(strings.TrimSpace(got), "\n")
	if len(gotLines) != len(want) {
		t.Fatalf("expected %d lines, got %d: %q", len(want), len(gotLines), got)
	}
	for i := range want {
		if gotLines[i] != want[i] {
			t.Errorf("line %d: want %q, got %q", i, want[i], gotLines[i])
		}
	}
}

// TestIndirectEvalCannotSeePrivateName 间接 eval / 全局 eval 没有私有环境:
// 引用 #m 必须是 SyntaxError (不得继承调用点私有名)。
func TestIndirectEvalCannotSeePrivateName(t *testing.T) {
	assertJSThrows(t, `(function(){
		class C { #m = 1; get() { var e = eval; return e('this.#m'); } }
		return new C().get();
	})()`, "SyntaxError")
	assertJSThrows(t, `eval('this.#m')`, "SyntaxError")
}
