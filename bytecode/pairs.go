package bytecode

// ===== 指令配对关系 (T3-4 第三十三批) =====
//
// 有些指令按语法**总是成对出现** —— 最常见的是"存储前 DUP 留一份表达式结果,
// 语句结束再 POP 掉"。旧代码靠 VM 里每个存储指令自己的 clearPending 来维护
// "这一次存储的值是否已被消费"的状态, 代价是**每存储一次就多一次字段写**,
// 而读到那个状态的只有紧邻的一条 POP。
//
// 改成静态属性: 某条指令的下一条是不是它的配对 POP, 编译期就能看出来
// (指令长度固定 3 字节, 配对 POP 在 offset+3)。VM 据此把 DUP/POP 与存储
// 合成一条, 不必运行时记账。
//
// 严谨性: 如果 DUP 与 POP 之间被插入了一条跳转目标 (也就是 Pop 不是"紧邻"),
// 合成会把 DUP 与 POP 一并吃掉, 而跳转落点若落在 POP 上就会少弹一个值。
// 所以 ContainsJumpTarget 把"中间是否有跳转目标"也算进来 —— 有就保守地不合成。

// isStoreLike 报告 op 是否会消费栈顶的值 (存储族: 弹出值写进某个绑定/槽/属性)。
//
// 只列出 VM 里"存储后**可能**保留表达式结果"的指令; 多列不会有正确性问题
// (多列的后果只是多一条 IsPairedStorePop 返回 false), 漏列才会让
// STORE_LEXICAL_GLOBAL 回到逐次记账的旧路径。
func isStoreLike(op Opcode) bool {
	switch op {
	case OP_STORE, OP_STORE_GLOBAL, OP_STORE_LEXICAL, OP_STORE_LEXICAL_GLOBAL,
		OP_STORE_UNDECLARED, OP_SET_PROP, OP_SET_INDEX:
		return true
	}
	return false
}

// IsPairedStorePop 报告 ins 在 offset 处是否是一条存储指令、且紧邻 (offset+3)
// 是它的配对 POP —— 也就是"该存储的值随后立刻被丢弃"。
//
// 返回值只回答形态, 不回答值是否相等: 值是否相等由 VM 运行时判
// (Identity 比较, 与 §12.35 的"同一个值"口径一致)。
func IsPairedStorePop(ins Instructions, offset int) bool {
	if offset < 0 || offset+2*InstructionSize > len(ins) {
		return false
	}
	op := Opcode(ins[offset])
	if !isStoreLike(op) {
		return false
	}
	nxt := Opcode(ins[offset+InstructionSize])
	if nxt != OP_POP || ins[offset+InstructionSize+1] != 0 || ins[offset+InstructionSize+2] != 0 {
		return false
	}
	return !ContainsJumpTarget(ins, offset+InstructionSize)
}

// ContainsJumpTarget 扫描 ins, 报告 [0, offset) 之内是否出现过跳转指令,
// 且其目标恰好等于 offset。
//
// 这是 O(n) 的线性扫描: 只在"准备合成"的位置调用一次, 而调用点是编译产物
// 里固定的几个形态 (每个循环体的存储处各一次), 不在热循环里。
//
// 为什么不用"整表预扫": 那要改编译器的输出结构 (每个函数体带一份跳转目标表),
// 与本批范围不对等; 线性扫描在带合成条件的函数体里通常 < 1KB。
func ContainsJumpTarget(ins Instructions, offset int) bool {
	if offset <= 0 {
		return false
	}
	for pc := 0; pc+InstructionSize <= len(ins); pc += InstructionSize {
		op := Opcode(ins[pc])
		var target int
		switch op {
		case OP_JUMP, OP_JUMP_IF_FALSE, OP_JUMP_IF_TRUE, OP_JUMP_IF_NULL,
			OP_JUMP_IF_NOT_NULL, OP_JUMP_IF_TRUE_POP, OP_LOOP:
			target = int(uint16(ins[pc+1])<<8 | uint16(ins[pc+2]))
		default:
			continue
		}
		if target == offset {
			return true
		}
	}
	return false
}

// IsPairedConstLoad 报告 ins 在 offset 处是否是一条 CONST, 且紧邻 (offset+3)
// 是一条 DUP (即"加载常量后立刻复制", 循环体里最常见的搬运形态)。
// 仅作为诊断与后续批次使用, 语义同 IsPairedStorePop。
func IsPairedConstLoad(ins Instructions, offset int) bool {
	if offset < 0 || offset+2*InstructionSize > len(ins) {
		return false
	}
	if Opcode(ins[offset]) != OP_CONST {
		return false
	}
	if Opcode(ins[offset+InstructionSize]) != OP_DUP {
		return false
	}
	return !ContainsJumpTarget(ins, offset+InstructionSize)
}

// IsTerminator 报告 op 是否是"无条件离开当前基本块"的指令。用于合成判定:
// 配对 POP 若是前面某条无条件跳转的落点, 正常路径已经把它吃掉, 跳转落点再
// 来执行一次就会少弹一个值 —— 所以这种形态不许合成。
//
// 跳转目标是否真的落在 POP 上由 ContainsJumpTarget 回答; 这里只回答"前面
// 有没有可能跳过来"的必要条件 (有 JUMP/LOOP 才有)。
func IsTerminator(op Opcode) bool {
	switch op {
	case OP_JUMP, OP_LOOP, OP_RETURN, OP_RETURN_VOID:
		return true
	}
	return false
}
