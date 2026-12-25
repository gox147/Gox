package compiler

import "github.com/14752222/Gox/bytecode"

// 本文件是 eval「语句完成值」(Completion value) 的编译期支撑。
//
// 规范 sec-performeval: eval 源码按 Script 求值, 返回值是脚本语句表的
// 完成值 —— 单个表达式包装 (`return (expr)`) 只覆盖了单表达式源码; 多语句
// 源码此前一律返回 undefined (function 体的隐式返回), 导致 test262
// language/statements/**/cptn-* 一族 (try / if / while / switch / for-in /
// for-of / with ... 的完成值) 全部失配。
//
// 机制: 为最外层 eval 包装函数分配一个隐藏局部槽 (c.completionSlot), 语句
// 级写入点只有「表达式语句」(值写入该槽)。控制语句 (if / 循环 / switch /
// try / with) 在**入口**把槽复位为 undefined, 之后其体内表达式语句自然写入
// —— 与规范「控制语句自身完成值从 undefined 起算、体内非空值覆盖、空值
// 保留」的 UpdateEmpty 语义一致; 块语句不复位 (空块不覆盖外层已有值)。
// try 的 finally 体不参与完成值 (规范 13.15.8: finally 的 completion 值被
// 丢弃), 编译时临时关闭追踪; catch 体入口复位 (catch 的完成值独立起算)。
// 函数边界 (含箭头/类方法) 一律关闭追踪并保存/恢复: 函数体的隐式返回恒为
// undefined, 不泄漏外层 eval 的完成值槽。

// SetEvalCompletion 开启本编译单元的 eval 多语句包装完成值追踪。
// 必须在 Compile 之前调用。
func (c *Compiler) SetEvalCompletion(v bool) { c.evalCompletion = v }

// SetEvalWrapper 标记本编译单元是 eval 的顶层包装函数 (见 Compiler.evalWrapper)。
func (c *Compiler) SetEvalWrapper(v bool) { c.evalWrapper = v }

// SetEvalInheritsArguments 标记直接 eval 的顶层包装函数应分配 arguments 槽,
// 由 VM 装入调用者帧的 arguments 对象 (见 Compiler.evalInheritsArguments)。
func (c *Compiler) SetEvalInheritsArguments(v bool) { c.evalInheritsArguments = v }

// emitCompletionReset 发射「完成值槽 = undefined」(仅追踪开启时)。
// 用于控制语句入口: 覆写外层先前语句留下的完成值 (规范: 控制语句若无值则
// 整体完成值为 undefined, 不回退保留外层值)。
func (c *Compiler) emitCompletionReset() {
	if c.completionSlot < 0 {
		return
	}
	c.emitter.EmitNoOperand(bytecode.OP_UNDEFINED)
	c.emitter.Emit(bytecode.OP_STORE, uint16(c.completionSlot))
}

// withoutCompletion 在临时关闭完成值追踪的情况下执行 fn (用于 finally 体:
// 其完成值不参与 eval 的完成值)。保存/恢复当前槽位, 支持嵌套。
func (c *Compiler) withoutCompletion(fn func() error) error {
	prev := c.completionSlot
	c.completionSlot = -1
	err := fn()
	c.completionSlot = prev
	return err
}
