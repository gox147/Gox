package object

import "errors"

// errNoRealmBridge 在 vm 未加载 (纯 object 单测) 时返回, 调用方按 TypeError 处理。
var errNoRealmBridge = errors.New("ShadowRealm: realm execution bridge unavailable")

// ShadowRealm 的 object 层支撑: 实例内部槽 + 两个跨包桥。
//
// stdlib 负责装配 ShadowRealm 构造器/原型与 evaluate/importValue 语义,
// vm 负责"在给定 realm 的全局环境里编译执行源码"与"以给定 realm 调用
// 闭包"。stdlib 不能 import vm (vm→stdlib 已存在), object 不能 import
// runtime (runtime→object 已存在), 故两侧都经 object 包的函数桥对接,
// 环境/状态统一以 interface{} 传递, 由注册方 (vm) 类型断言。

// StoreShadowRealmSlot 把 ShadowRealm 执行上下文寄存到 obj (通常是普通
// *Object 实例)。obj 非 *Object 时返回 false。
func StoreShadowRealmSlot(obj Value, state interface{}) bool {
	o, ok := obj.(*Object)
	if !ok {
		return false
	}
	o.shadowRealmSlot = state
	return true
}

// LoadShadowRealmSlot 读取 obj 上寄存的 ShadowRealm 执行上下文 (无则 nil)。
func LoadShadowRealmSlot(obj Value) interface{} {
	if o, ok := obj.(*Object); ok {
		return o.shadowRealmSlot
	}
	return nil
}

// ShadowRealmState 是一个 ShadowRealm 实例的执行上下文。
// Env 由 stdlib 填 *runtime.Environment (以 interface{} 承载避免循环依赖),
// Registry 是 object 自有的 realm 注册表, vm 调用期据此切换当前 realm。
type ShadowRealmState struct {
	Env      interface{}
	Registry *RealmRegistry
}

// RealmExecFunc 在给定 realm 状态里执行源码。
// 返回 (完成值, 运行期错误, 是否为语法错误):
//   - 语法/编译错误: value=nil, syntax=true (调用方抛 SyntaxError)
//   - 运行期抛出: value=nil, err!=nil, syntax=false (调用方抛 TypeError)
//   - 正常完成: value=完成值 (可能 nil→undefined), err=nil
type RealmExecFunc func(state interface{}, source string) (Value, error, bool)

var realmExecFunc RealmExecFunc

// SetRealmExec 由 vm 包 init 注册执行桥。
func SetRealmExec(f RealmExecFunc) { realmExecFunc = f }

// RunInRealm 经 vm 桥在给定 realm 状态里执行源码。桥未注册时返回错误。
func RunInRealm(state interface{}, source string) (Value, error, bool) {
	if realmExecFunc == nil {
		return nil, errNoRealmBridge, false
	}
	return realmExecFunc(state, source)
}

// CallInRealmFunc 在给定 realm 状态里调用一个可调用对象。
// 实现负责在调用期间把当前 VM 的 globals/realm 临时切到目标 realm,
// 返回后恢复 —— 保证被调闭包里的全局引用解析到它自己的 realm。
type CallInRealmFunc func(state interface{}, fn Value, args []Value) (Value, error)

var callInRealmFunc CallInRealmFunc

// SetCallInRealm 由 vm 包 init 注册调用桥。
func SetCallInRealm(f CallInRealmFunc) { callInRealmFunc = f }

// CallInRealm 经 vm 桥在给定 realm 状态里调用可调用对象。
func CallInRealm(state interface{}, fn Value, args []Value) (Value, error) {
	if callInRealmFunc == nil {
		return nil, errNoRealmBridge
	}
	return callInRealmFunc(state, fn, args)
}

// ImportValueFunc 在给定 realm 中加载模块并读取具名导出。
// basePath 是调用方 VM 的模块基准路径, specifier/exportName 已是 JS 字符串。
type ImportValueFunc func(state interface{}, basePath, specifier, exportName string) (Value, error)

var importValueFunc ImportValueFunc

// SetImportValue 由 vm 包 init 注册模块导入桥。
func SetImportValue(f ImportValueFunc) { importValueFunc = f }

// ImportValueInRealm 经 vm 桥在给定 realm 中加载模块导出。
func ImportValueInRealm(state interface{}, basePath, specifier, exportName string) (Value, error) {
	if importValueFunc == nil {
		return nil, errNoRealmBridge
	}
	return importValueFunc(state, basePath, specifier, exportName)
}

var currentModuleBase func() string

// SetCurrentModuleBase 由 vm 包 init 注册: 返回当前 VM 的模块基准路径。
func SetCurrentModuleBase(f func() string) { currentModuleBase = f }

// CurrentModuleBase 返回当前 VM 的模块基准路径 (未注册时空串)。
func CurrentModuleBase() string {
	if currentModuleBase == nil {
		return ""
	}
	return currentModuleBase()
}
