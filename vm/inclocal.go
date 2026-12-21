package vm

// ===== 超指令: `i++`/`i--` 五连合成 (T3-4 第三十七批) =====
//
// 语句级后缀自增编译为五条指令, 每次循环迭代执行一遍:
//
//	LOAD slot; DUP; INC|DEC; STORE|STORE_LEXICAL(同 slot); POP
//
// POP/DUP 份额是热点负载上最大的固定搬运成本 (§12.35.1 / §12.38.1), 这条
// 五连是其中形态最规整的一段: 合成后 5 次分派 → 1 次, 4 次栈推拉 → 0 次。
// 形态判定与保守条件在 bytecode.IsIncLocalShape (同槽位 / POP 非跳转落点 /
// DUP·POP 无 operand); 本文件只负责**逐字段复刻**被吃掉的每条指令的语义。
//
// 与第三十三批「存储自消配对 POP」同一条纪律: 旋钮 GOX_SUPERINSN 默认关,
// 闸门 (vm/superinsn_gate_test.go 扩展语料 ⑪~⑰ + INC 变异自检) 在旋钮开/
// 关两侧要求 stdout 与错误文本逐字节一致。
//
// 逐字段复刻的对应关系 (改任何一处都要两侧同步):
//
//	步骤 1 权威读 + TDZ       → OP_LOAD (vm/exec.go)
//	步骤 2 数值步骤           → OP_INC / OP_DEC (含 BigInt 与 mutant 钩子)
//	步骤 3 写回四步           → OP_STORE / OP_STORE_LEXICAL (vm/exec.go)
//	步骤 4 lastPopped         → OP_POP
//
// lexical 形态的 TDZ 预检查的是本帧 Locals 快照 (不是权威 cell), 与
// OP_STORE_LEXICAL 逐字段一致 —— 两处检查看似冗余, 是刻意保真。

import (
	"github.com/14752222/Gox/object"
)

// execIncLocal 执行五连合成体。delta = +1 (INC) / -1 (DEC)。
// 返回 error 表示合成体内抛了 JS 异常 (TDZ / ToNumeric 失败), 与逐条执行
// 的错误面一致; 返回 nil 表示合成完成, 调用方把 PC 推进过被吃掉的四条。
func (vm *VM) execIncLocal(frame *Frame, slot int, delta int64, lexical bool) error {
	// 1. 权威读 (OP_LOAD): 外层绑定 (slot < len(SharedCells)) 的权威值在
	//    活 binding cell 里 —— 兄弟闭包在嵌套调用期间对本帧外层变量的修改
	//    只回流到 SharedCells, 不回写本帧 call 时拷贝的 Locals 快照。
	val := frame.Locals[slot]
	if slot < len(frame.SharedCells) && frame.SharedCells[slot] != nil {
		val = frame.SharedCells[slot]
	}
	if val == nil {
		// TDZ (OP_LOAD 同款)
		return vm.throwJSError(&jsThrow{
			"ReferenceError",
			"Cannot access lexical declaration before initialization",
		})
	}
	// OP_STORE_LEXICAL 的 TDZ 预检: 检查本帧 Locals 快照。
	if lexical && frame.Locals[slot] == nil {
		return vm.throwJSError(&jsThrow{
			"ReferenceError",
			"Cannot access lexical declaration before initialization",
		})
	}

	// 2. 数值步骤 (OP_INC / OP_DEC 逐字段复刻): ToNumeric(old) ± 1。
	//    BigInt 走 BigInt ± 1n (禁止与 Number 混合), 其余走 double。
	if incMutantForTest {
		delta = -delta // 变异自检钩子, 与 OP_INC 路径同款 (闸门自证用)
	}
	var newVal object.Value
	if bi, ok := val.(*object.BigInt); ok {
		newVal = bi.Add(object.NewBigIntInt64(delta))
	} else {
		num, err := vm.toNumberValue(val)
		if err != nil {
			// OP_INC 同款错误面: rethrowBridgeError 可能已把异常交给 try/catch
			// (返回 nil ⇒ 当作已处理, 剩余 STORE/POP 不再执行 —— 与逐条
			// 执行"抛在 INC 上"的栈效应一致, catch 会把栈截回 try 基线)。
			if terr := vm.rethrowBridgeError(err); terr != nil {
				return terr
			}
			return nil
		}
		newVal = object.NewNumber(num.(*object.Number).Value + float64(delta))
	}

	// 3. 写回四步 (OP_STORE / OP_STORE_LEXICAL 的 0~3 步逐字段复刻)
	// 0. 写回共享 binding cell (兄弟闭包与后续调用据此观察到新值)
	frame.Locals[slot] = newVal
	if slot < len(frame.SharedCells) {
		frame.SharedCells[slot] = newVal
	}
	// 1. 更新当前帧闭包的捕获变量 (closure → 同一闭包下次调用)
	if frame.Closure != nil && slot < len(frame.Closure.CapturedLocals) {
		frame.Closure.CapturedLocals[slot] = newVal
	}
	// 2. 向本帧创建的子闭包传播外层变量修改 (outer → closure)。
	//    判据见 Frame.cellFloor: 共享绑定传播给全部已创建闭包; 迭代边界的
	//    尾段 slot 只传播给同一轮次的闭包 (floor)。
	floor := frame.cellFloor(slot)
	for _, c := range frame.CreatedClosures {
		if floor >= 0 && c.IterEpoch < floor {
			continue // 更早轮次的闭包已定版, 不回溯
		}
		if slot < len(c.CapturedLocals) {
			c.CapturedLocals[slot] = newVal
		}
	}
	// 3. 标记 slot 为已修改 (用于 popFrame 时向上一帧传播)
	if frame.ModifiedSlots == nil {
		frame.ModifiedSlots = make(map[int]bool)
	}
	frame.ModifiedSlots[slot] = true

	// 4. 被吃掉的 OP_POP 的可观察面: lastPopped 记录被丢弃的旧值
	vm.lastPopped = val
	return nil
}
