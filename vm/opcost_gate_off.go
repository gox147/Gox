//go:build !opcost

package vm

import "github.com/14752222/Gox/bytecode"

// opcodeTickMaybe 在默认构建里是空函数 (内联后零指令)。
//
// 为什么不做成运行期开关: 单条指令上加"一次 atomic 读 + 一次分支"的成本
// 落在二进制布局噪声（±4%）里, 在本机根本量不出"确认为零"—— 而解释器热路径
// 不允许"大概没慢"。编译期开关是唯一可以断言零成本的形态,
// 所以尺子只在 `-tags opcost` 构建里存在。
const opcostBuilt = false

func opcodeTickMaybe(op bytecode.Opcode) {}
