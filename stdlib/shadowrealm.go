package stdlib

// ShadowRealm (ES2025) 全局装配。
//
// 此前 built-ins/ShadowRealm 整族 64 例全部以 "ShadowRealm is not defined"
// 失败 (0/64)。本文件补齐构造器、原型、evaluate/importValue 与 WrappedFunction
// 边界语义: 每个实例持有一个独立 realm (SetupGlobalsRealm), evaluate 在该
// realm 里编译执行源码, 完成值跨越边界时按规范做类型检查与函数包装。
//
// 执行与跨 realm 调用经 object 包的两个桥落到 vm (stdlib 不能 import vm):
//   - object.RunInRealm(state, src): 在目标 realm 的全局环境执行源码
//   - object.CallInRealm(state, fn, args): 以目标 realm 为当前域调用闭包

import (
	"math"

	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// setupShadowRealm 注册 ShadowRealm 构造器与原型。
// ownerState 是本 realm 的上下文 (主 realm reg==nil) —— evaluate 返回的
// 可调用值要包成"属于本 realm"的 WrappedFunction, 构造期捕获到闭包里。
func setupShadowRealm(env *runtime.Environment, reg *object.RealmRegistry) {
	ownerState := &object.ShadowRealmState{Env: env, Registry: reg}

	proto := object.NewObject()
	// 规范: %ShadowRealm.prototype%.[[Prototype]] = %Object.prototype%
	// (未显式链接时实例上连 hasOwnProperty 都读不到)。
	if op := realmObjProto(reg); op != nil {
		proto.Proto = op
	}
	setToStringTag(proto, "ShadowRealm") // @@toStringTag: 不可写/不可枚举/可配置

	ctor := object.NewBuiltin("ShadowRealm", func(args ...object.Value) object.Value {
		if !object.IsConstructCall() {
			return object.NewTypeError("ShadowRealm is not a function")
		}
		// OrdinaryCreateFromConstructor(new.target, %ShadowRealm.prototype%)
		instProto := object.Value(proto)
		if nt := object.PendingConstructTarget(); nt != nil {
			if p, found := nt.GetProperty("prototype"); found && object.IsObjectValue(p) {
				instProto = p
			}
		}
		inst := object.NewObject()
		inst.Proto = instProto
		// 每个实例一个独立 realm: 独立 globalThis / 内建对象 / 全局绑定。
		// 建域会向 object 包登记该 realm 的 NativeError 构造器 (全局注册表);
		// 留快照并恢复, 保证调用 realm 里 err.constructor === TypeError 仍成立
		// (test262 assert.throws 靠该同一性判定)。
		errCtorSnap := object.SnapshotErrorConstructors()
		freshEnv, freshReg := SetupGlobalsRealm()
		object.RestoreErrorConstructors(errCtorSnap)
		object.StoreShadowRealmSlot(inst, &object.ShadowRealmState{Env: freshEnv, Registry: freshReg})
		return inst
	})
	ctor.RequiresNew = true
	if fp := realmFuncProto(reg); fp != nil {
		ctor.FuncPrototype = fp // [[Prototype]] = Function.prototype
	}
	setCtorPrototype(ctor, proto)
	proto.SetBuiltinProperty("constructor", ctor)

	// ---- evaluate(sourceText) ----
	evaluate := object.NewBuiltinMethod("evaluate", func(this object.Value, args ...object.Value) object.Value {
		st := shadowRealmStateOf(this)
		if st == nil {
			return realmError(ownerState, "TypeError", "ShadowRealm.prototype.evaluate called on incompatible receiver")
		}
		if len(args) == 0 {
			return realmError(ownerState, "TypeError", "ShadowRealm.prototype.evaluate: sourceText must be a string")
		}
		src, ok := args[0].(*object.String)
		if !ok {
			return realmError(ownerState, "TypeError", "ShadowRealm.prototype.evaluate: sourceText must be a string")
		}
		val, execErr, syntax := object.RunInRealm(st, src.Value)
		if syntax {
			// 源码语法错误直接暴露为调用 realm 的 SyntaxError (不包装)。
			return realmError(ownerState, "SyntaxError", "ShadowRealm.evaluate: invalid source")
		}
		if execErr != nil {
			// 规范: 内 realm 的任何运行期抛出都包装为调用 realm 的 TypeError。
			return realmError(ownerState, "TypeError", "ShadowRealm.evaluate: evaluation threw an exception")
		}
		if val == nil {
			return object.UndefinedSingleton
		}
		if object.IsCallable(val) {
			return wrapForRealm(val, st, ownerState)
		}
		if object.IsObjectValue(val) {
			return realmError(ownerState, "TypeError", "ShadowRealm.evaluate: result must be a primitive or callable")
		}
		return val // 原始值 (含 Symbol) 原样跨边界
	})
	proto.SetBuiltinProperty("evaluate", evaluate)

	// ---- importValue(specifier, exportName) ----
	// 返回 Promise: 在目标 realm 里按调用方 moduleBase 解析模块, 读取具名导出
	// 并跨界包装。任何加载/求值/导出缺失错误都以 TypeError 拒绝 (规范 §30.2.3.2)。
	importValue := object.NewBuiltinMethod("importValue", func(this object.Value, args ...object.Value) object.Value {
		st := shadowRealmStateOf(this)
		if st == nil {
			return realmError(ownerState, "TypeError", "ShadowRealm.prototype.importValue called on incompatible receiver")
		}
		// 规范顺序: 先 ToString(specifier) (可能 abrupt 抛出), 再校验 exportName。
		if len(args) == 0 {
			return realmError(ownerState, "TypeError", "ShadowRealm.prototype.importValue: specifier required")
		}
		specifier := toStr(args[0])
		if thrown := callbackThrown(); thrown != nil {
			return thrown
		}
		if len(args) < 2 {
			return realmError(ownerState, "TypeError", "ShadowRealm.prototype.importValue: exportName required")
		}
		exportName, ok := args[1].(*object.String)
		if !ok {
			// exportName 不做 ToString 强制: 非 String 直接同步 TypeError。
			return realmError(ownerState, "TypeError", "ShadowRealm.prototype.importValue: exportName must be a string")
		}
		p := object.NewPromise()
		v, err := object.ImportValueInRealm(st, object.CurrentModuleBase(), specifier, exportName.Value)
		if err != nil {
			p.Reject(realmError(ownerState, "TypeError", "ShadowRealm.importValue: "+err.Error()))
			return p
		}
		// 导出值跨界: callable 包成 WrappedFunction, 其它对象不可跨边界。
		if object.IsCallable(v) {
			p.Resolve(wrapForRealm(v, st, ownerState))
		} else if object.IsObjectValue(v) {
			p.Reject(realmError(ownerState, "TypeError", "ShadowRealm.importValue: non-callable object export"))
		} else {
			p.Resolve(v)
		}
		return p
	})
	proto.SetBuiltinProperty("importValue", importValue)

	env.Declare("ShadowRealm", ctor, false)
}

// shadowRealmStateOf 返回 v 上寄存的 ShadowRealm 执行上下文 (品牌检查)。
func shadowRealmStateOf(v object.Value) interface{} {
	return object.LoadShadowRealmSlot(v)
}

// realmError 创建属于给定 realm 的错误: 把该 realm 的 TypeError/SyntaxError
// 构造器写进实例自有 constructor 属性 (Error.GetProperty 优先读 Properties),
// 使跨 realm 的 assert.throws(OtherTypeError, ...) 同一性成立。
func realmError(state interface{}, name, msg string) object.Value {
	e := object.NewErrorWithName(name, msg)
	if sr, ok := state.(*object.ShadowRealmState); ok && sr.Env != nil {
		if env, ok := sr.Env.(*runtime.Environment); ok {
			if ctor, found := env.Get(name); found {
				if e.Properties == nil {
					e.Properties = make(map[string]object.Value)
				}
				e.Properties["constructor"] = ctor
			}
		}
	}
	return e
}

// wrapForRealm 把 target (属于 targetState 域的可调用对象) 包成属于
// intoState 域的 WrappedFunction。复制 name/length: 读取期间 getter 抛错
// 视为 TypeError (throws-typeerror-wrap-throwing 族)。
func wrapForRealm(target object.Value, targetState, intoState interface{}) object.Value {
	// 撤销的 Proxy 不可包装: 读它的 length/name 会触发 trap (已撤销 → TypeError),
	// 规范显式要求包装期就抛 TypeError。
	if p, ok := target.(*object.Proxy); ok && (p.IsRevoked || p.Target == nil) {
		return realmError(intoState, "TypeError", "ShadowRealm: cannot wrap a revoked proxy")
	}
	// CopyNameAndLength: length。
	length := 0.0
	if lv, found := target.GetProperty("length"); found && lv != nil {
		if _, isErr := lv.(*object.Error); isErr {
			object.TakeCallbackError()
			object.TakeCallbackErrorValue()
			return realmError(intoState, "TypeError", "ShadowRealm: reading function length threw")
		}
		if object.TakeCallbackError() != nil {
			object.TakeCallbackErrorValue() // 双槽成对消费, 否则残留值污染同分片后续用例
			return realmError(intoState, "TypeError", "ShadowRealm: reading function length threw")
		}
		if n, ok := lv.(*object.Number); ok {
			v := n.Value
			switch {
			case math.IsNaN(v), math.IsInf(v, -1):
				length = 0
			case math.IsInf(v, 1):
				length = math.Inf(1)
			default:
				length = math.Max(math.Trunc(v), 0)
			}
		}
	}
	// CopyNameAndLength: name (非 String 归空串)。
	name := ""
	if nv, found := target.GetProperty("name"); found && nv != nil {
		if _, isErr := nv.(*object.Error); isErr {
			object.TakeCallbackError()
			object.TakeCallbackErrorValue()
			return realmError(intoState, "TypeError", "ShadowRealm: reading function name threw")
		}
		if object.TakeCallbackError() != nil {
			object.TakeCallbackErrorValue() // 双槽成对消费
			return realmError(intoState, "TypeError", "ShadowRealm: reading function name threw")
		}
		if s, ok := nv.(*object.String); ok {
			name = s.Value
		}
	}

	wrapped := object.NewBuiltin("", func(args ...object.Value) object.Value {
		// 参数跨界: callable 可传入 (反向包进目标域), 其它对象一律 TypeError。
		crossed := make([]object.Value, 0, len(args))
		for _, arg := range args {
			switch {
			case object.IsCallable(arg):
				w := wrapForRealm(arg, intoState, targetState)
				if e, ok := w.(*object.Error); ok {
					return e
				}
				crossed = append(crossed, w)
			case object.IsObjectValue(arg):
				return realmError(intoState, "TypeError", "ShadowRealm: cannot pass a non-callable object across the boundary")
			default:
				crossed = append(crossed, arg)
			}
		}
		result, err := object.CallInRealm(targetState, target, crossed)
		if err != nil {
			return realmError(intoState, "TypeError", "ShadowRealm: wrapped function threw an exception")
		}
		if result == nil {
			return object.UndefinedSingleton
		}
		if object.IsCallable(result) {
			return wrapForRealm(result, targetState, intoState)
		}
		if object.IsObjectValue(result) {
			return realmError(intoState, "TypeError", "ShadowRealm: cannot return a non-callable object across the boundary")
		}
		return result
	})

	// 规范描述符: {writable:false, enumerable:false, configurable:true}。
	// 直接写 PropDescs 而非 SetFunctionLength —— 后者只收 int, 表示不了 Infinity。
	wrapped.PropDescs = map[string]object.PropertyDescriptor{
		"length": {Value: object.NewNumber(length), Writable: false, Enumerable: false, Configurable: true},
		"name":   {Value: object.NewString(name), Writable: false, Enumerable: false, Configurable: true},
	}
	// WrappedFunction 的 [[Prototype]] 来自它所在的 realm (caller realm)。
	if sr, ok := intoState.(*object.ShadowRealmState); ok {
		if fp, found := sr.Env.(*runtime.Environment); found {
			if fv, ok := fp.Get("Function"); ok {
				if p, ok := fv.GetProperty("prototype"); ok {
					wrapped.FuncPrototype = p
				}
			}
		}
	}
	return wrapped
}
