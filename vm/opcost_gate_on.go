//go:build opcost

package vm

import "github.com/14752222/Gox/bytecode"

// opcodeTickMaybe 是 `-tags opcost` 构建里的计费点:
// 运行期再叠一层 GOX_OPCODE_PROFILE 开关, 让同一份二进制既能跑"干净耗时"
// 也能跑"逐 opcode 条数", 这样两张表的负载完全同源。
const opcostBuilt = true

func opcodeTickMaybe(op bytecode.Opcode) {
	if opProfileOn.Load() {
		opcodeTick(op)
	}
}
