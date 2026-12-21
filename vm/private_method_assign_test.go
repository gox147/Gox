package vm

import (
	"strings"
	"testing"
)

// ===== 私有方法/访问器赋值只读语义（持续攻坚 round44）=====
//
// 规范 sec-class-privateelements 的 PrivateSet: 私有字段可写; 私有方法和
// 访问器不可写 —— 对私有方法赋值 (含复合赋值 `this.#m &&= v` / `+= v`)
// 抛 TypeError; 有 setter 的私有 accessor 写入调用 setter (合法); 仅 getter
// 的 accessor 写入抛 TypeError。
//
// Gox 把私有名编译成 \x00 混编码键: 私有字段在构造期落实例自有属性, 私有
// 方法/访问器在类定义期落原型对象。此前 setIndex 对私有键一视同仁走普通
// [[Set]], 私有方法作为原型上的可写数据属性被静默改写 —— test262 的
// logical-assignment/compound-assignment left-hand-side-private-reference
// -method-* 族整片失败。privateWriteIsReadOnly 补齐"原型链数据属性 = 只读
// 私有方法"的判据, 同时不误伤实例自有字段与有 setter 的 accessor。

func TestPrivateMethodAssignmentReadOnly(t *testing.T) {
	got := evalOut(t, `
		// 私有方法: 简单赋值与复合赋值都应抛 TypeError
		class M {
			#m() { return 1; }
			simple() { this.#m = 1; }
			andAssign() { this.#m &&= 1; }
			addAssign() { this.#m += 1; }
		}
		var m = new M();
		try { m.simple(); __out.push("simple-no-throw"); } catch (e) { __out.push("simple:" + e.name); }
		try { m.andAssign(); __out.push("and-no-throw"); } catch (e) { __out.push("and:" + e.name); }
		try { m.addAssign(); __out.push("add-no-throw"); } catch (e) { __out.push("add:" + e.name); }
	`)
	want := "simple:TypeError\nand:TypeError\nadd:TypeError\n"
	if got != want {
		t.Errorf("私有方法赋值应抛 TypeError\nwant:\n%s\ngot:\n%s", want, got)
	}
}

func TestPrivateFieldAssignmentStillWritable(t *testing.T) {
	got := evalOut(t, `
		// 私有字段: 简单/复合赋值仍合法 (不被只读判据误伤)
		class F {
			#n = 1;
			inc() { this.#n += 2; return this.#n; }
			set(v) { this.#n = v; return this.#n; }
		}
		var f = new F();
		__out.push("inc:" + f.inc());
		__out.push("set:" + f.set(10));
	`)
	want := "inc:3\nset:10\n"
	if got != want {
		t.Errorf("私有字段赋值不应被误伤\nwant:\n%s\ngot:\n%s", want, got)
	}
}

func TestPrivateAccessorAssignment(t *testing.T) {
	got := evalOut(t, `
		// 有 setter 的私有 accessor: 写入调用 setter, 合法
		class S {
			#v = 0;
			set #x(v) { this.#v = v; }
			setX(v) { this.#x = v; }
			get() { return this.#v; }
		}
		var s = new S();
		try { s.setX(42); __out.push("setter-ok:" + s.get()); } catch (e) { __out.push("setter-threw:" + e.name); }
		// 仅 getter 的私有 accessor: 写入抛 TypeError (原路径已正确)
		class G {
			get #y() { return 1; }
			setY(v) { this.#y = v; }
		}
		var g = new G();
		try { g.setY(2); __out.push("getter-no-throw"); } catch (e) { __out.push("getter-threw:" + e.name); }
	`)
	if !strings.Contains(got, "setter-ok:42") {
		t.Errorf("有 setter 的私有 accessor 写入应合法: got %s", got)
	}
	if !strings.Contains(got, "getter-threw:TypeError") {
		t.Errorf("仅 getter 的私有 accessor 写入应抛 TypeError: got %s", got)
	}
}
