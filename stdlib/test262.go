package stdlib

import (
	"fmt"
	"strings"

	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// SetupTest262Globals 注入 test262 宿主约定需要但语言标准不提供的全局对象。
//
// 目前只提供 $262 —— 官方 test262 runner 要求宿主实现它 (见
// test262/INTERPRETING.md 的 "Host-Defined Algorithms")。Gox 的
// cmd/gox/cmd_test262.go 在拼装用例源码时调用本函数，把 $262 声明进全局
// 环境，从而让 harness/detachArrayBuffer.js 的 $DETACHBUFFER 可用。
//
// 只补语言层无对应能力的成员:
//   - detachArrayBuffer(ab): ArrayBuffer.prototype 没有标准方法能分离缓冲区
//     (ES2024 起只能由宿主分离)，故必须由宿主提供。这是 133 条 detached-buffer
//     用例的唯一依赖。
//   - createRealm(): 语言层无"创建新全局域"的表达式; 宿主提供独立 realm 装配
//     (SetupGlobalsRealm), 返回 { global }。ShadowRealm 的跨 realm 与 test262
//     宿主约定用例依赖它。
//
// 未实现的成员 (evalScript / gc / agent 等) 一律不声明 ——
// 声明了却抛 "未实现" 只会把 runner 侧的覆盖短板伪装成引擎缺陷。
func SetupTest262Globals(env *runtime.Environment) {
	dollar := object.NewObject()
	dollar.SetBuiltinProperty("detachArrayBuffer", object.NewBuiltin("detachArrayBuffer", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewTypeError("$262.detachArrayBuffer: 缺少 ArrayBuffer 参数")
		}
		buf, ok := args[0].(*object.ArrayBuffer)
		if !ok {
			return object.NewTypeError("$262.detachArrayBuffer: 参数必须是 ArrayBuffer")
		}
		buf.DetachNow()
		return object.UndefinedSingleton
	}))
	dollar.SetBuiltinProperty("createRealm", object.NewBuiltin("createRealm", func(args ...object.Value) object.Value {
		// 建域会注册该 realm 的一套 NativeError 构造器 (object 包全局表);
		// 留快照并恢复, 保持调用 realm 的 err.constructor 同一性。
		errCtorSnap := object.SnapshotErrorConstructors()
		newEnv, _ := SetupGlobalsRealm()
		object.RestoreErrorConstructors(errCtorSnap)
		g, _ := newEnv.Get("globalThis")
		holder := object.NewObject()
		holder.SetBuiltinProperty("global", g)
		return holder
	}))
	// AbstractModuleSource: ES2026 source-phase imports 规范定义的宿主 intrinsic
	// (%AbstractModuleSource%), 由 test262 宿主经 $262 暴露。构造器不能直接调用
	// 或 new (抛 TypeError); prototype 对象的 @@toStringTag getter 对无
	// [[ModuleSourceClassName]] 内部槽的接收者返回 undefined。
	absModSrc := object.NewBuiltin("AbstractModuleSource", func(args ...object.Value) object.Value {
		return object.NewTypeError("AbstractModuleSource cannot be called directly")
	})
	absModSrc.SetFunctionLength(0)
	absModProto := object.NewPlainObject()
	absModProto.SetBuiltinProperty("constructor", absModSrc)
	object.SetWellKnownSymbolAccessor(absModProto, object.GetGlobalSymbol("Symbol.toStringTag"),
		object.NewBuiltinMethod("get Symbol.toStringTag", func(this object.Value, args ...object.Value) object.Value {
			return object.UndefinedSingleton
		}))
	absModSrc.PropDescs = map[string]object.PropertyDescriptor{
		"prototype": {
			Value:        absModProto,
			Writable:     false,
			Enumerable:   false,
			Configurable: false,
		},
	}
	dollar.SetBuiltinProperty("AbstractModuleSource", absModSrc)

	env.Declare("$262", dollar, false)
	// 宿主约定的 print: test262 用例来自各宿主 (如 V8 d8), 少量用例会引用
	// print 作为宿主调试函数 (如 built-ins/RegExp/.../coerce-global.js 里的
	// `Array.print = print;`)。只做字符串化输出, 不参与语言语义。
	env.Declare("print", object.NewBuiltin("print", func(args ...object.Value) object.Value {
		parts := make([]string, len(args))
		for i, a := range args {
			parts[i] = object.ToString(a)
		}
		fmt.Println(strings.Join(parts, " "))
		return object.UndefinedSingleton
	}), false)
}
