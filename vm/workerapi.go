package vm

import "github.com/14752222/Gox/object"

// Invoke 从 Go 侧以本 VM 为当前执行上下文调用一个 JS 函数值。
//
// 这是回调桥的对外入口：object.CallFunction 的包级桥依赖
// runtimeState.currentVM 定位「当前 VM」，而 execute() 只在执行期间
// 登记、退出即恢复 —— Run 返回后外部直接 object.CallFunction 会得到
// nil 当前 VM 并静默丢弃调用。本方法在调用期间显式 swap 本 VM，
// 供 Worker 等消息驱动的外部宿主使用（任务 rdx7WK 原型）。
//
// 与 execute 期间相同的并发纪律：同一时刻只允许一个 goroutine 处于
// 某个 VM 的执行/调用段内（调用方负责，如 Worker 的 execMu）。
func (vm *VM) Invoke(fn object.Value, this object.Value, args []object.Value) (object.Value, error) {
	restore := state.swap(vm)
	defer restore()
	return vm.callFunction(fn, this, args)
}
