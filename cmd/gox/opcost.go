package main

import (
	"fmt"
	"os"

	"github.com/14752222/Gox/vm"
)

// initOpcodeProfile 把「逐 opcode 成本表」接到 CLI 边界 (T3-4 第三批的尺子)。
//
// 与 GOX_STARTUP_PHASE / GOX_PPROF 同一条纪律: 库自己不读环境变量,
// 由 CLI 决定是否打开, 默认关闭。返回的函数在正常退出时吐表。
//
// 用法:
//
//	GOX_OPCODE_PROFILE=1 gox bench.js            # 表打到 stderr
//	GOX_OPCODE_PROFILE=1 GOX_OPCODE_PROFILE_TOP=20 gox bench.js
//	GOX_OPCODE_PROFILE=1 GOX_OPCODE_PROFILE_OUT=/tmp/ops.txt gox bench.js
//
// 已知边界: 只覆盖"正常返回"这条路径 —— 脚本抛错走 os.Exit(1),
// 表不会输出 (与 initPprof 的 defer 限制同源, 见 docs/performance.md §12.33)。
func initOpcodeProfile() func() {
	if os.Getenv("GOX_OPCODE_PROFILE") == "" {
		return func() {}
	}
	if !vm.OpcodeProfileBuilt() {
		fmt.Fprintln(os.Stderr, "gox: GOX_OPCODE_PROFILE 需要 `-tags opcost` 构建的二进制（默认构建零成本，故未编译计数点）")
		return func() {}
	}
	vm.EnableOpcodeProfile()

	top := 15
	if v := os.Getenv("GOX_OPCODE_PROFILE_TOP"); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n >= 0 {
			top = n
		}
	}
	out := os.Stderr
	if path := os.Getenv("GOX_OPCODE_PROFILE_OUT"); path != "" {
		f, err := os.Create(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "gox: opcode profile: %v (回落到 stderr)\n", err)
		} else {
			out = f
			defer func() { _ = f.Close() }()
		}
	}
	return func() {
		if err := vm.DumpOpcodeProfile(out, top); err != nil {
			fmt.Fprintf(os.Stderr, "gox: opcode profile dump: %v\n", err)
		}
	}
}
