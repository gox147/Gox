package vm

import (
	"testing"

	"github.com/14752222/Gox/bytecode"
	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// T2-0a 第二批·闸门（vm 侧）：realm 解析器桥在 VM 语境下的行为。
//
// vm 包 init 注册的解析器按 state.current() 解析 realm：
//   - 无 VM 在执行 → nil → object 层 getter 回落包级全局（主路径零行为变化）；
//   - 当前 VM 挂有 realm → 解析到该 realm；
//   - swap 恢复后回落。

func TestRealmResolverNoCurrentVM(t *testing.T) {
	// restore: 保证测试退出后 currentVM 状态与进入时一致
	restore := state.swap(nil)
	defer restore()

	if r := object.CurrentRealm(); r != nil {
		t.Fatalf("无 VM 执行时应解析到 nil (回落包级)，实际 %v", r)
	}
}

func TestRealmResolverCurrentVMRealm(t *testing.T) {
	reg := object.NewRealmRegistry()
	realmObj := object.NewObject()
	reg.SetObjectPrototype(realmObj)

	globals := runtime.NewEnvironment()
	vm := NewWithRealm(bytecode.Instructions{}, bytecode.NewConstantPool(), 0, globals, reg)

	restore := state.swap(vm)
	defer restore()

	if r := object.CurrentRealm(); r != reg {
		t.Fatalf("当前 VM 挂有 realm 时应解析到该 realm")
	}
	if got := object.GetObjectPrototype(); got != object.Value(realmObj) {
		t.Fatalf("proto 读取应走当前 VM 的 realm 槽位")
	}
}

func TestRealmResolverMainVMFallsBack(t *testing.T) {
	// 主路径 VM (NewWithGlobals) 不挂 realm → getter 回落包级全局。
	globals := runtime.NewEnvironment()
	vm := NewWithGlobals(bytecode.Instructions{}, bytecode.NewConstantPool(), 0, globals)

	restore := state.swap(vm)
	defer restore()

	if r := object.CurrentRealm(); r != nil {
		t.Fatalf("主路径 VM 不应解析出 realm")
	}
}
