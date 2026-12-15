package compiler

import "github.com/14752222/Gox/bytecode"

// Emitter 是字节码发射辅助器。
// 提供便捷的方法来生成指令、管理跳转标签和回填。
type Emitter struct {
	instructions bytecode.Instructions // 累积的字节码
}

// NewEmitter 创建新的发射器。
func NewEmitter() *Emitter {
	return &Emitter{
		instructions: bytecode.Instructions{},
	}
}

// Emit 发射一条指令。
func (e *Emitter) Emit(op bytecode.Opcode, operand uint16) int {
	// T3-4 第三十八批: OP_PUSH_SCOPE / OP_POP_SCOPE 在 VM 侧自 slot 管理
	// 引入起就是运行期纯 NOP（vm/exec.go 作用域 case 仅 continue），但编译器
	// 一直在每个块/循环头尾发射 —— fib28 每 run 61.4 万次 PUSH + 10 万次 POP、
	// props_hot 各 630 万次，全是无语义的取指分派（fib28 占总指令 4.8%、
	// props_hot 占 6.9%）。发射器在此统一跳过：不写入即不前进 Pos()，所有
	// 跳转偏移天然保持一致，无需改动任何调用点。回归闸门
	// compiler/scope_nop_gate_test.go；语义面由 TDZ / for-of 每轮绑定
	// （真正的机制是 OP_ITER_BOUNDARY 槽位克隆）/ try 解退既有测试承接。
	if op == bytecode.OP_PUSH_SCOPE || op == bytecode.OP_POP_SCOPE {
		return len(e.instructions)
	}
	pos := len(e.instructions) // 记录指令位置
	e.instructions = append(e.instructions, bytecode.Make(op, operand)...)
	return pos
}

// EmitNoOperand 发射一条无操作数指令。
func (e *Emitter) EmitNoOperand(op bytecode.Opcode) int {
	return e.Emit(op, 0)
}

// Bytes 返回已发射的字节码。
func (e *Emitter) Bytes() bytecode.Instructions {
	return e.instructions
}

// Pos 返回当前字节码长度 (即下一条指令的位置)。
func (e *Emitter) Pos() int {
	return len(e.instructions)
}

// ReplaceJumpTarget 回填跳转指令的目标地址。
// pos 是跳转指令的位置，target 是目标地址。
func (e *Emitter) ReplaceJumpTarget(pos int, target uint16) {
	e.instructions.ReplaceOperand(pos, target)
}

// EmitJump 发射一条跳转指令，返回指令位置 (用于后续回填)。
func (e *Emitter) EmitJump(op bytecode.Opcode) int {
	return e.Emit(op, 0) // 暂时填 0，后续回填
}

// PatchJump 回填跳转目标。
func (e *Emitter) PatchJump(pos int) {
	target := uint16(e.Pos())
	e.ReplaceJumpTarget(pos, target)
}
