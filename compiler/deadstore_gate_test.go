package compiler

import (
	"strings"
	"testing"

	"github.com/14752222/Gox/bytecode"
	"github.com/14752222/Gox/lexer"
	"github.com/14752222/Gox/parser"
)

// T3-4 第三十六批 (死值对消除) 的语义闸门:
// 表达式语句顶层的标识符赋值不再发射 DUP + 语句级 POP (每条赋值语句省 2 条
// 指令, POP/DUP 合计份额 21%, docs/performance.md §12.38.1); 而赋值值真实
// 被消费的所有形态 (链式赋值、逻辑赋值、成员赋值、with 路径) 必须原样保留
// DUP, 否则栈失衡。生产改动落地前本闸门以基线语义为准 —— 消除形态断言
// "无 DUP/POP", 保留形态断言 "有 DUP", 两个方向都钉死。

// disasm 把主指令流反汇编为多行文本 (每条指令一行)。
func disasm(t *testing.T, c *Compiler) string {
	t.Helper()
	ins := c.Bytes()
	var b strings.Builder
	for off := 0; off < len(ins); off += bytecode.InstructionSize {
		op, operand := bytecode.ReadInstruction(ins, off)
		b.WriteString(op.Name())
		b.WriteString(" ")
		b.WriteString(itoa(int(operand)))
		b.WriteString("\n")
	}
	return b.String()
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

func compileSrc(t *testing.T, src string) *Compiler {
	t.Helper()
	p := parser.New(lexer.New(src))
	program := p.ParseProgram()
	if p.Errors().HasErrors() {
		t.Fatalf("parser errors: %s", p.Errors().String())
	}
	c := New()
	if err := c.Compile(program); err != nil {
		t.Fatalf("compiler error: %v", err)
	}
	return c
}

func mustContain(t *testing.T, asm, want string, src string) {
	t.Helper()
	if !strings.Contains(asm, want) {
		t.Fatalf("缺少 %s:\n源码: %s\n指令:\n%s", want, src, asm)
	}
}

func mustNotContain(t *testing.T, asm, banned string, src string) {
	t.Helper()
	if strings.Contains(asm, banned) {
		t.Fatalf("不应出现 %s:\n源码: %s\n指令:\n%s", banned, src, asm)
	}
}

// A: 语句级简单赋值 —— DUP 与语句级 POP 均应消除。
func TestDeadStoreElimSimpleAssign(t *testing.T) {
	src := "var s; s = s + 1;"
	asm := disasm(t, compileSrc(t, src))
	mustNotContain(t, asm, "DUP ", src)
	mustNotContain(t, asm, "POP ", src)
}

// A2: 语句级复合赋值 —— 同样消除。
func TestDeadStoreElimCompoundAssign(t *testing.T) {
	src := "var s = 1; s += 2;"
	asm := disasm(t, compileSrc(t, src))
	// 注意: var s = 1 的声明初始化不是赋值语句; s += 2 是。
	// 声明初始化 STORE 之前无 DUP; 语句级 += 也无 DUP/POP。
	mustNotContain(t, asm, "DUP ", src)
	mustNotContain(t, asm, "POP ", src)
}

// B: 链式赋值 x = (y = 1) —— 内层赋值值被外层消费, 内层 DUP 必须保留;
// 外层赋值在语句级 discard 下消除自己的 DUP, 且不再发射语句级 POP
// (栈平衡: CONST, DUP, STORE y, STORE x)。
func TestDeadStoreKeepChainedAssign(t *testing.T) {
	src := "var x, y; x = (y = 1);"
	asm := disasm(t, compileSrc(t, src))
	mustContain(t, asm, "DUP ", src)
	mustNotContain(t, asm, "POP ", src)
}

// C: 成员赋值语句 —— SET_INDEX 结果留在栈上, 语句级 POP 必须在。
func TestDeadStoreKeepMemberAssign(t *testing.T) {
	src := "var o = {}; o.p = 1;"
	asm := disasm(t, compileSrc(t, src))
	mustContain(t, asm, "SET_INDEX ", src)
	mustContain(t, asm, "POP ", src)
}

// D: 逻辑赋值语句 —— 短路语义下赋值值留栈, POP 必须在。
func TestDeadStoreKeepLogicalAssign(t *testing.T) {
	src := "var x; x ||= 1;"
	asm := disasm(t, compileSrc(t, src))
	mustContain(t, asm, "POP ", src)
}

// E: 解构赋值语句 —— 独立编译路径, 语句级 POP 照旧。
func TestDeadStoreKeepDestructureAssign(t *testing.T) {
	src := "var a, b; [a, b] = [1, 2];"
	asm := disasm(t, compileSrc(t, src))
	mustContain(t, asm, "POP ", src)
}

// F: 函数调用语句 —— 与赋值无关, 照常 POP。
func TestDeadStoreKeepCallStmt(t *testing.T) {
	src := "function f() {} f();"
	asm := disasm(t, compileSrc(t, src))
	mustContain(t, asm, "POP ", src)
}
