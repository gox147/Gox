package compiler

import (
	"strings"
	"testing"

	"github.com/14752222/Gox/bytecode"
	"github.com/14752222/Gox/lexer"
	"github.com/14752222/Gox/parser"
)

// TestNoScopeNopEmission —— T3-4 第三十八批闸门。
//
// OP_PUSH_SCOPE / OP_POP_SCOPE 自 VM 引入 slot 管理起就是运行期纯 NOP
// （vm/exec.go 作用域 case 仅 continue），但编译器仍在每个块/循环头尾
// 发射它们。fib28 每 run 61.4 万次 PUSH + 10 万次 POP、props_hot 各
// 630 万次 —— 全是无语义的取指分派成本（fib28 占总指令 4.8%，
// props_hot 占 6.9%）。
//
// 本闸门钉住两条：
//  1. 编译产物不得再出现这两条 NOP（发射器统一跳过）；
//  2. 逐条发射仍被允许的唯一途径是显式 Emit 直调 —— 若未来恢复发射，
//     本闸门立即红。
//
// 语义回归由既有测试面承接：TDZ（vm/vm_test.go）、for-of/const 每轮
// 独立绑定（真正的机制是 OP_ITER_BOUNDARY 的槽位克隆，不是
// PUSH_SCOPE）、try/finally 解退（vm/vm_test.go try 系列）。
func TestNoScopeNopEmission(t *testing.T) {
	src := `
		let s = 0;
		for (let i = 0; i < 3; i = i + 1) {
			let j = i * 2;
			{
				let k = j + 1;
				s = s + k;
			}
		}
		for (const [n] of [[1], [2]]) { s = s + n; }
		while (s > 100) { s = s - 1; }
		do { s = s + 1; } while (false);
		switch (s) { case 1: s = 9; break; default: break; }
		try { throw 1; } catch (e) { s = s + e; } finally { s = s + 1; }
		{
			let x = 1;
			function inner() { return x; }
			s = s + inner();
		}
		s;
	`
	l := lexer.New(src)
	p := parser.New(l)
	program := p.ParseProgram()
	if p.Errors().HasErrors() {
		t.Fatalf("parser errors: %s", p.Errors().String())
	}
	c := New()
	if err := c.Compile(program); err != nil {
		t.Fatalf("compiler error: %v", err)
	}
	ins := c.Bytes()
	dis := bytecode.Disassemble(ins, nil)
	for _, op := range []string{"PUSH_SCOPE", "POP_SCOPE"} {
		if strings.Contains(dis, op) {
			t.Errorf("编译产物包含运行期 NOP 指令 %s —— 第三十八批闸门红线:\n%s", op, dis)
		}
	}
}
