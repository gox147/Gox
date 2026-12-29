package stdlib

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// setupObjectGlobal 创建 Object 构造器。
//
// 与 Array 同理，返回 *object.BuiltinFunction: Object 的 typeof 必须是
// "function"，且 Object() / new Object() 必须可调用。
func setupObjectGlobal() *object.BuiltinFunction {
	var o *object.BuiltinFunction
	o = object.NewBuiltin("Object", func(args ...object.Value) object.Value {
		// 规范 20.1.1.1 步骤 1: NewTarget 既非 undefined 也非活跃函数 (Object
		// 自身) 时, 返回 OrdinaryCreateFromConstructor(NewTarget, "%Object.prototype%")
		// —— 派生类 super() / Reflect.construct(Object, ..., NewTarget) 建新对象
		// 且原型取 NewTarget.prototype/GetFunctionRealm (subclass-object-arg /
		// proto-from-ctor-realm)。
		if object.IsConstructCall() {
			if nt := object.PendingConstructTarget(); nt != nil && nt != object.UndefinedSingleton && nt != object.Value(o) {
				if proto, ev := errorNewTargetProto(nt, "Object", object.GetObjectPrototype()); ev != nil {
					return ev
				} else if proto != nil && object.IsObjectValue(proto) {
					return object.NewObjectWithProto(proto)
				}
			}
		}
		// Object() / Object(null) / Object(undefined) → 新的空对象。
		// 规范 OrdinaryObjectCreate(%Object.prototype%): 必须挂 Object.prototype,
		// 否则 new Object() 得不到 toString/valueOf/hasOwnProperty
		// (String.prototype.split 的 instance-is-object 等用例经 ToString 失败)。
		newPlainObject := func() object.Value {
			if op := object.GetObjectPrototype(); op != nil {
				return object.NewObjectWithProto(op)
			}
			return object.NewObject()
		}
		if len(args) == 0 {
			return newPlainObject()
		}
		v := args[0]
		switch v.(type) {
		case *object.Null, *object.Undefined:
			return newPlainObject()
		case *object.Object, *object.Array, *object.Map, *object.Set,
			*object.RegExp, *object.Promise, *object.Error, *object.Proxy,
			*object.Closure, *object.CompiledFunction,
			*object.BuiltinFunction, *object.BuiltinMethod,
			*object.PrimitiveObject:
			// 已是对象: 原样返回
			return v
		}
		// 原始值: 规范 ToObject —— 返回对应的包装对象, 使其 instanceof
		// 对应对构造器为真 (Array.prototype.map 等泛型算法的第三个回调
		// 参数 obj === ToObject(this), test262 大量用例据此断言)。
		return toObjectValue(v)
	})
	// Object(x) 从不抛异常: 传入 Error 对象时它是"值"而非异常
	// (否则 Object(Error()) 会被 VM 当成 throw，call-error 用例失败)。
	o.ReturnIsValue = true
	o.SetProperty("name", object.NewString("Object"))

	// Object.keys(obj): 自有可枚举属性的键
	o.SetProperty("keys", object.NewBuiltin("keys", func(args ...object.Value) object.Value {
		keys, errVal := ownKeysArg(args, "Object.keys")
		if errVal != nil {
			return errVal
		}
		result := make([]object.Value, len(keys))
		for i, k := range keys {
			result[i] = object.NewString(k)
		}
		return object.NewArray(result)
	}))

	// Object.values(obj): 规范 EnumerableOwnProperties(obj, value) ——
	// 逐键 [[GetOwnProperty]] 动态复核 enumerable (getter 可能增删键) 再 Get。
	o.SetProperty("values", object.NewBuiltin("values", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewTypeError("Cannot convert undefined or null to object")
		}
		return enumerableOwnProperties(args[0], 1)
	}))

	// Object.entries(obj): 规范 EnumerableOwnProperties(obj, key+value)。
	o.SetProperty("entries", object.NewBuiltin("entries", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewTypeError("Cannot convert undefined or null to object")
		}
		return enumerableOwnProperties(args[0], 2)
	}))

	// Object.assign(target, ...sources) — 规范 19.1.2.1:
	//   1. to = ? ToObject(target) (undefined/null → TypeError)
	//   2. 对每个 source: undefined/null 跳过; from = ! ToObject(source);
	//      keys = ? from.[[OwnPropertyKeys]](); 按序逐键:
	//      desc = ? from.[[GetOwnProperty]](key) (Proxy trap 分发/抛错传播);
	//      desc 存在且 enumerable → propValue = ? Get(from, key) →
	//      ? Set(to, key, propValue, true) (写入失败 → TypeError)。
	oAssign := object.NewBuiltin("assign", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return throwFromCtor(object.NewTypeError("Object.assign: target cannot be undefined"))
		}
		to, errVal := assignToObject(args[0])
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		for i := 1; i < len(args); i++ {
			src := args[i]
			if src == object.UndefinedSingleton || src == object.NullSingleton {
				continue
			}
			from, ferr := assignToObject(src)
			if ferr != nil {
				return throwFromCtor(ferr)
			}
			keys, kerr := assignOwnPropertyKeys(from)
			if kerr != nil {
				return throwFromCtor(kerr)
			}
			for _, key := range keys {
				enumerable, exists, derr := assignGetOwnPropertyEnumerable(from, key)
				if derr != nil {
					return throwFromCtor(derr)
				}
				if !exists || !enumerable {
					continue
				}
				val, gerr := assignGetValue(from, key)
				if gerr != nil {
					return throwFromCtor(gerr)
				}
				if serr := assignSetValue(to, key, val); serr != nil {
					return throwFromCtor(serr)
				}
			}
		}
		return to
	})
	oAssign.ReturnIsValue = true
	o.SetProperty("assign", oAssign)

	// Object.freeze(obj): 不可扩展，且所有自有数据属性变为不可写、不可配置。
	// 经 object.FreezeProperties 统一处理 *Object 与 *Array —— 数组的索引
	// 是隐式数据属性, 需要补写显式描述符才能真的变成只读 (否则 freeze 后
	// arr.push(1) 仍写得进去)。
	// proxy: freeze 走 [[PreventExtensions]] trap; trap 报 false → TypeError
	// (freeze/throws-when-false)。
	oFreeze := object.NewBuiltin("freeze", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.UndefinedSingleton
		}
		// Proxy: 规范 SetIntegrityLevel (7.3.15) —— preventExtensions trap →
		// ownKeys trap → 逐键 [[GetOwnProperty]] (仅 frozen) → defineProperty
		// trap 传部分描述符。无 trap 时转发 target 的 [[OwnPropertyKeys]] 等。
		if _, isProxy := args[0].(*object.Proxy); isProxy {
			if errVal := proxySetIntegrityLevel(args[0], true); errVal != nil {
				return throwFromCtor(errVal)
			}
			return args[0]
		}
		if res, handled, errVal := proxyTrapDispatch(args[0], "preventExtensions"); errVal != nil {
			return throwFromCtor(errVal)
		} else if handled {
			if !object.IsTruthyValue(res) {
				return throwFromCtor(object.NewTypeError("'preventExtensions' trap returned false"))
			}
		}
		freezeTarget := innermostTargetOf(args[0])
		if o, ok := freezeTarget.(*object.Object); ok && o.Namespace != nil {
			// SetIntegrityLevel(ns): [[PreventExtensions]] true 后逐属性
			// [[DefineOwnProperty]]({writable:false}) 对可写导出失败 → 抛 TypeError。
			return throwFromCtor(object.NewTypeError("Cannot freeze module namespace object"))
		}
		if ta, ok := freezeTarget.(*object.TypedArray); ok && ta.Buffer != nil && ta.Buffer.MaxByteLength >= 0 {
			// resizable ArrayBuffer 后备的 TypedArray 不能冻结
			// (freeze/typedarray-backed-by-resizable-buffer)。
			return throwFromCtor(object.NewTypeError("Cannot freeze a TypedArray backed by a resizable ArrayBuffer"))
		}
		object.FreezeProperties(freezeTarget, true)
		return args[0]
	})
	oFreeze.ReturnIsValue = true
	o.SetProperty("freeze", oFreeze)

	// Object.isFrozen(obj): 不可扩展且所有自有属性均不可写、不可配置
	o.SetProperty("isFrozen", object.NewBuiltin("isFrozen", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewBoolean(true)
		}
		// Proxy: TestIntegrityLevel (7.3.16) 经 [[IsExtensible]] → ownKeys →
		// 逐键 [[GetOwnProperty]] (isFrozen/proxy-no-ownkeys-returned-keys-order)。
		if _, isProxy := args[0].(*object.Proxy); isProxy {
			r, errVal := proxyTestIntegrityLevel(args[0], true)
			if errVal != nil {
				return errVal
			}
			return object.NewBoolean(r)
		}
		if !object.IsExtensible(args[0]) {
			return object.NewBoolean(!object.HasWritableOrConfigurableOwn(args[0]))
		}
		return object.NewBoolean(false)
	}))

	// Object.seal(obj): 不可扩展，所有自有属性不可配置 (但保持可写)。
	// proxy: seal 走 [[PreventExtensions]] trap; trap 报 false → TypeError
	// (seal/throws-when-false)。
	oSeal := object.NewBuiltin("seal", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.UndefinedSingleton
		}
		if _, isProxy := args[0].(*object.Proxy); isProxy {
			if errVal := proxySetIntegrityLevel(args[0], false); errVal != nil {
				return throwFromCtor(errVal)
			}
			return args[0]
		}
		if res, handled, errVal := proxyTrapDispatch(args[0], "preventExtensions"); errVal != nil {
			return throwFromCtor(errVal)
		} else if handled {
			if !object.IsTruthyValue(res) {
				return throwFromCtor(object.NewTypeError("'preventExtensions' trap returned false"))
			}
		}
		sealTarget := innermostTargetOf(args[0])
		if o, ok := sealTarget.(*object.Object); ok && o.Namespace != nil {
			// 命名空间所有导出已不可配置, SetIntegrityLevel(seal) 本身成功;
			// 不可在冻结路径改写描述符表, 原样返回命名空间。
			return args[0]
		}
		object.FreezeProperties(sealTarget, false)
		return args[0]
	})
	oSeal.ReturnIsValue = true
	o.SetProperty("seal", oSeal)

	// Object.isSealed(obj): 不可扩展且所有自有属性均不可配置
	o.SetProperty("isSealed", object.NewBuiltin("isSealed", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewBoolean(true)
		}
		if _, isProxy := args[0].(*object.Proxy); isProxy {
			r, errVal := proxyTestIntegrityLevel(args[0], false)
			if errVal != nil {
				return errVal
			}
			return object.NewBoolean(r)
		}
		if !object.IsExtensible(args[0]) {
			return object.NewBoolean(!object.HasConfigurableOwn(args[0]))
		}
		return object.NewBoolean(false)
	}))

	// Object.create(proto)
	o.SetProperty("create", object.NewBuiltin("create", func(args ...object.Value) object.Value {
		// 19.1.2.2 Object.create(O, P)
		if len(args) == 0 {
			return object.NewTypeError("Object.create: prototype argument is required")
		}
		var proto object.Value
		if _, isNull := args[0].(*object.Null); isNull {
			proto = object.NullSingleton
		} else if !object.IsObjectValue(args[0]) {
			// 规范: Type(O) 不是 Object 也不是 null → TypeError
			// (rFXXbq: Object/create "undefined is not an object" 族)。
			return object.NewTypeError("Object prototype may only be an Object or null: %s", toStr(args[0]))
		} else {
			proto = args[0]
		}
		obj := object.NewObjectWithProto(proto)
		// properties 参数: ToObject(P) 后对每个自有可枚举键取描述符并
		// CreateDataPropertyOrThrow (经 defineOneProperty, 与 defineProperties
		// 同一收口)。规范 ObjectDefineProperties step 2: props = ToObject(P) ——
		// null → TypeError (15.2.3.5-4-3); 非空字符串包装的每个码元都是
		// 非对象 descObj → ToPropertyDescriptor TypeError
		// (properties-arg-to-object-non-empty-string); 其余原始值包装无
		// 自有可枚举属性, 按空处理 (可观测行为一致)。
		if len(args) > 1 {
			if _, isUndef := args[1].(*object.Undefined); !isUndef {
				if _, isNull2 := args[1].(*object.Null); isNull2 {
					return object.NewTypeError("Object.create: properties argument cannot be null")
				}
				if s, isStr := args[1].(*object.String); isStr {
					if object.UTF16Len(s.Value) > 0 {
						return object.NewTypeError("Property description must be an object")
					}
					// 空字符串: 包装对象无可枚举自有属性 → 空描述符集。
				} else if store, ok := args[1].(object.OwnPropertyStore); ok {
					for _, key := range store.EnumerableOwnKeys() {
						descVal, found := args[1].GetProperty(key)
						if !found {
							continue
						}
						if errVal := defineOneProperty(obj, obj, key, descVal); errVal != nil {
							return errVal
						}
					}
				}
				// 其余原始值 (number/boolean/symbol): ToObject 后无自有可枚举属性 → 空处理。
			}
		}
		return obj
	}))

	// Object.getPrototypeOf(obj)
	o.SetProperty("getPrototypeOf", object.NewBuiltin("getPrototypeOf", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewTypeError("Object.getPrototypeOf requires an argument")
		}
		// 规范 19.1.2.9 step 2-3: RequireObjectCoercible + ToObject —— 原始值
		// 装箱后取其 [[Prototype]]; null/undefined 抛 TypeError
		// (15.2.3.2-0-3 / 15.2.3.2-1 / 15.2.3.2-1-2 / 15.2.3.2-1-3, B8 rm4Zcc)。
		switch args[0].(type) {
		case *object.Null, *object.Undefined:
			return object.NewTypeError("Object.getPrototypeOf: called on null or undefined")
		case *object.Number:
			return object.NumberProto
		case *object.String:
			return object.StringProto
		case *object.Boolean:
			return object.GetBooleanProto()
		case *object.Symbol:
			return object.GetSymbolProto()
		case *object.BigInt:
			return object.GetBigIntProto()
		}
		// proxy: getPrototypeOf trap 分发 (T5); 结果必须是对象或 null
		if res, handled, errVal := proxyTrapDispatch(args[0], "getPrototypeOf"); errVal != nil {
			return errVal
		} else if handled {
			if res == nil || res == object.UndefinedSingleton || res == object.NullSingleton {
				res = object.NullSingleton
			} else if !object.IsObjectLike(res) {
				return object.NewTypeError("'getPrototypeOf' trap must return an object or null")
			}
			// 不变式 (10.5.4 step 13): target 不可扩展且 trap 结果与 target
			// 实际 [[Prototype]] 不同 → TypeError
			// (not-extensible-not-same-proto-throws / instanceof- 变体)。
			if p, isP := args[0].(*object.Proxy); isP && p.Target != nil {
				if ext, ev := targetIsExtensibleOf(p.Target); ev != nil {
					return ev
				} else if !ext {
					tp, ev2 := targetProtoOf(p.Target)
					if ev2 != nil {
						return ev2
					}
					if res != tp {
						return object.NewTypeError("'getPrototypeOf' trap must return the same value as the [[GetPrototypeOf]] of the proxy target")
					}
				}
			}
			return res
		}
		// 无 trap: proxy 沿 target 链取最内层真实对象的 [[Prototype]]
		// (getPrototypeOf/trap-is-undefined 族: type-switch 不识别 *Proxy,
		// 此前误回 null)。
		if _, isP := args[0].(*object.Proxy); isP {
			proto, ev := targetProtoOf(args[0])
			if ev != nil {
				return ev
			}
			return proto
		}
		if g, ok := args[0].(*object.GlobalObject); ok {
			if g.Proto != nil {
				return g.Proto
			}
			return object.NullSingleton
		}
		if obj, ok := args[0].(*object.Object); ok {
			if obj.Proto != nil {
				return obj.Proto
			}
			return object.NullSingleton
		}
		// Error 实例: [[Prototype]] = 按 Name 解析的 NativeError.prototype
		// (B1 rwjnvX) —— TypeError 实例返回 %TypeError.prototype%, 不再恒
		// 回 %Error.prototype%; 未注册的 Name 回落旧口径 (B8 rm4Zcc,
		// 15.2.3.2-2-27)。
		if e, isErr := args[0].(*object.Error); isErr {
			if p := object.ErrorProtoOf(e); p != nil {
				return p
			}
			if ep := currentStdlibErrorProto(); ep != nil {
				return ep
			}
			return object.NullSingleton
		}
		if arr, ok := args[0].(*object.Array); ok {
			if p := arr.GetProto(); p != nil {
				return p
			}
			return object.NullSingleton
		}
		// TypedArray 实例: [[Prototype]] = 本类型 prototype (派生类实例则
		// 是 ProtoOverride —— super() 回填的派生类原型)。
		if ta, ok := args[0].(*object.TypedArray); ok {
			if p := ta.GetProto(); p != nil {
				return p
			}
			return object.NullSingleton
		}
		// Date 实例的 [[Prototype]] 取自包级注册表 (object.DateProto),
		// 与 Temporal 各类型同法 —— 缺这条分支会退化成 null, 于是
		// `Object.getPrototypeOf(new Date()) === Date.prototype` 为 false
		// (ryGXAJ)。
		if d, ok := args[0].(*object.Date); ok {
			if p := d.GetProto(); p != nil {
				return p
			}
			return object.NullSingleton
		}
		// RegExp 实例的 [[Prototype]] = %RegExp.prototype% (rEXjyz)。
		// *RegExp 的原型放在包级注册表 (object.RegExpProto), 缺这条分支会
		// 退化成 null, 于是 `Object.getPrototypeOf(/a/) === RegExp.prototype`
		// 为 false —— 与 *Date 同法。
		if re, ok := args[0].(*object.RegExp); ok {
			if p := re.GetProto(); p != nil {
				return p
			}
			return object.NullSingleton
		}
		// Promise 实例的 [[Prototype]] = %Promise.prototype% (rj9MwH)。
		// *Promise 的原型同样在包级注册表 (object.PromiseProto), 缺这条分支
		// 会退化成 null —— 于是 `Object.getPrototypeOf(Promise.resolve())
		// === Promise.prototype` 为 false。与 *Date / *RegExp 同法。
		if pr, ok := args[0].(*object.Promise); ok {
			if p := pr.GetProto(); p != nil {
				return p
			}
			return object.NullSingleton
		}
		// async generator 实例的 [[Prototype]] = 该 async generator 函数
		// 自己的 .prototype 对象 (其 [[Prototype]] 才是 %AsyncGeneratorPrototype%)。
		if ag, ok := args[0].(*object.AsyncGenerator); ok {
			if ag.Proto != nil {
				return ag.Proto
			}
			return object.NullSingleton
		}
		// TypedArray 各具体构造器: [[Prototype]] = %TypedArray%
		// (test262 harness 经 Object.getPrototypeOf(Int8Array) 取它)。
		if bf, ok := args[0].(*object.BuiltinFunction); ok {
			if _, isTA := object.LookupTAKind(bf.Name); isTA {
				if p := object.GetTypedArrayCtorProto(); p != nil {
					return p
				}
			}
		}
		// 函数对象: [[Prototype]] 按种类指向 Function/GeneratorFunction/
		// AsyncFunction/AsyncGeneratorFunction.prototype。
		if fp := object.FuncPrototypeOf(args[0]); fp != nil {
			return fp
		}
		// 兜底: 任意实现了鸭子类型入口 `GetProto() Value` 的内建实例
		// (Temporal 各类型等)。缺这条分支会退化成 null, 于是
		// `Object.getPrototypeOf(new Temporal.PlainDate(...))
		//   === Temporal.PlainDate.prototype` 为 false。
		if ph, ok := args[0].(interface{ GetProto() object.Value }); ok {
			if p := ph.GetProto(); p != nil {
				return p
			}
		}
		return object.NullSingleton
	}))

	// Object.entries already above

	// Object.fromEntries(iterable)
	o.SetProperty("fromEntries", object.NewBuiltin("fromEntries", func(args ...object.Value) object.Value {
		// RequireObjectCoercible(iterable): 缺参/null/undefined → TypeError
		// (requires-argument)。
		if len(args) == 0 {
			return object.NewTypeError("Object.fromEntries requires an iterable")
		}
		if _, isUndef := args[0].(*object.Undefined); isUndef {
			return object.NewTypeError("Object.fromEntries requires an iterable")
		}
		if _, isNull := args[0].(*object.Null); isNull {
			return object.NewTypeError("Object.fromEntries requires an iterable")
		}
		obj := object.NewPlainObject()
		addEntry := func(entry object.Value) object.Value {
			// AddEntriesFromIterable: entry = ToObject(value) —— null/
			// undefined/原始值一律 TypeError (iterator-closed-for-null-entry /
			// string-entry-primitive-throws).
			if !object.IsObjectValue(entry) {
				return object.NewTypeError("Object.fromEntries: entry is not an object")
			}
			// 求值顺序: 先读 "0", 再读 "1", 最后 ToPropertyKey(key)
			// (evaluation-order 用例)。
			keyVal, _ := entry.GetProperty("0")
			if ev := callbackThrown(); ev != nil {
				return ev
			}
			val, _ := entry.GetProperty("1")
			if ev := callbackThrown(); ev != nil {
				return ev
			}
			keyObj, errVal := toPropertyKeyValue(keyVal)
			if errVal != nil {
				return errVal
			}
			if sym, isSym := keyObj.(*object.Symbol); isSym {
				obj.DefineOwnSymbolProperty(sym, object.PropertyDescriptor{
					Value:        val,
					Writable:     true,
					Enumerable:   true,
					Configurable: true,
				})
				return nil
			}
			// CreateDataPropertyOnObject: 走 [[DefineOwnProperty]] 而非用户
			// 赋值 (不经原型 setter / __proto__ 访问器)。
			obj.DefineOwn(toStr(keyObj), object.DataProperty(val))
			return nil
		}
		closeIterator := func(iterator object.Value) {
			retFn, found := iterator.GetProperty("return")
			if found && retFn != nil && object.IsCallable(retFn) {
				object.CallFunction(retFn, iterator)
				object.TakeThrownValue() // 关闭期错误按规范吞掉 (双槽成对清空)
			}
		}
		runIterator := func(iterator object.Value) object.Value {
			for {
				nextFn, found := iterator.GetProperty("next")
				if !found || nextFn == nil || !object.IsCallable(nextFn) {
					// next 不可调用: 直接 TypeError, 不关闭迭代器
					// (iterator-not-closed-for-uncallable-next)。
					return object.NewTypeError("Object.fromEntries: iterator has no callable next")
				}
				result := object.CallFunction(nextFn, iterator)
				if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
					return ev // next 抛错: 按规范不关闭, 原样上抛
				}
				if !object.IsObjectValue(result) {
					// next 返回非对象: TypeError 且不关闭
					// (iterator-not-closed-for-next-returning-non-object)。
					return object.NewTypeError("Object.fromEntries: iterator result is not an object")
				}
				doneVal, _ := result.GetProperty("done")
				if ev := callbackThrown(); ev != nil {
					return ev // done getter 抛错: 不关闭迭代器, 原样上抛
				}
				if doneVal != nil && object.IsTruthyValue(doneVal) {
					return nil // done → 正常结束, 不调用 return
				}
				entry, _ := result.GetProperty("value")
				if errVal := addEntry(entry); errVal != nil {
					// 体内失败: 关闭迭代器后上抛 (iterator-closed-for-*-entry)。
					closeIterator(iterator)
					return errVal
				}
			}
		}
		// 数组快路径: 元素逐个走同一 addEntry 校验 (['ab'] 字符串项 → TypeError)。
		if arr, ok := args[0].(*object.Array); ok {
			for _, entry := range arr.Elements {
				if errVal := addEntry(entry); errVal != nil {
					return errVal
				}
			}
			return obj
		}
		// GetIterator: @@iterator 缺失/nullish → TypeError "not iterable";
		// 存在但不可调用 → TypeError; 调用结果非对象 → TypeError。
		sym := object.GetGlobalSymbol("Symbol.iterator")
		var iterFn object.Value
		if sym != nil {
			if sp, ok := args[0].(object.SymbolPropertyStore); ok {
				if v, found := sp.GetSymbolProperty(sym); found && v != nil &&
					v != object.UndefinedSingleton && v != object.NullSingleton {
					iterFn = v
				}
			}
		}
		if iterFn == nil {
			return object.NewTypeError("Object.fromEntries: argument is not iterable")
		}
		if !object.IsCallable(iterFn) {
			return object.NewTypeError("Object.fromEntries: [Symbol.iterator] is not a function")
		}
		iterator := object.CallFunction(iterFn, args[0])
		if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
			return ev
		}
		if !object.IsObjectValue(iterator) {
			return object.NewTypeError("Object.fromEntries: iterator is not an object")
		}
		if errVal := runIterator(iterator); errVal != nil {
			return errVal
		}
		return obj
	}))

	// Object.is(a, b): 同值相等比较 (缺省参数按 undefined 处理:
	// Object.is() === Object.is(undefined, undefined) === true)
	o.SetProperty("is", object.NewBuiltin("is", func(args ...object.Value) object.Value {
		a := object.Value(object.UndefinedSingleton)
		b := a
		if len(args) > 0 {
			a = args[0]
		}
		if len(args) > 1 {
			b = args[1]
		}
		return object.NewBoolean(objectIs(a, b))
	}))

	// Object.hasOwn(obj, prop): 检查对象是否有自身属性
	o.SetProperty("hasOwn", object.NewBuiltin("hasOwn", func(args ...object.Value) object.Value {
		if len(args) < 2 {
			return object.NewBoolean(false)
		}
		// RequireObjectCoercible(O) 先于 ToPropertyKey(P): undefined/null
		// 抛 TypeError 且不得触发 key 的 toString/valueOf
		// (toobject_null / toobject_before_topropertykey)。
		if _, isUndef := args[0].(*object.Undefined); isUndef {
			return object.NewTypeError("Object.hasOwn called on non-object")
		}
		if _, isNull := args[0].(*object.Null); isNull {
			return object.NewTypeError("Object.hasOwn called on non-object")
		}
		// ToPropertyKey: 经 @@toPrimitive 可能返回 Symbol 或 String。
		keyVal, keyErr := toPropertyKeyValue(args[1])
		if keyErr != nil {
			return keyErr
		}
		// Symbol 键: 查 SymbolPropertyStore 的符号键槽 (字符串键查询不覆盖)。
		if sym, isSym := keyVal.(*object.Symbol); isSym {
			if sp, ok := args[0].(object.SymbolPropertyStore); ok {
				_, found := sp.GetSymbolPropertyDescriptor(sym)
				return object.NewBoolean(found)
			}
			return object.NewBoolean(false)
		}
		key := object.ToString(keyVal)
		// 统一自有属性接口: 普通对象 / globalThis / 数组 / 函数类一视同仁
		// (数组索引与 length、函数的 name/length/prototype 都是自有属性)。
		if store, ok := args[0].(object.OwnPropertyStore); ok {
			// 越界 TypedArray 的整数索引查询按规范抛 TypeError。
			v, errVal := ownPropResult(func() bool { return store.HasOwn(key) })
			if errVal != nil {
				return errVal
			}
			return object.NewBoolean(v)
		}
		return object.NewBoolean(false)
	}))

	// Object.defineProperty(obj, prop, descriptor)
	// 规范返回首参 O (可以是 Error 对象) —— ReturnIsValue 让合法的 Error
	// 返回值不被当作抛出信号; 真正的异常经 throwFromCtor/throwSignal 标记。
	objDefineProperty := object.NewBuiltin("defineProperty", func(args ...object.Value) object.Value {
		// 规范: O/P/Attributes 缺一不可 —— 缺参 → ToObject/ToPropertyKey/
		// ToPropertyDescriptor 链上必然 TypeError (15.2.3.6 族)。
		if len(args) < 3 {
			return throwFromCtor(object.NewTypeError("Object.defineProperty called on non-object"))
		}
		// Type(O) 不是 Object → TypeError (ES5 15.2.3.6 step 1 至今保留;
		// 15.2.3.6-1-x 族: undefined/null/number/string/boolean 全抛)。
		if !object.IsObjectValue(args[0]) {
			return throwFromCtor(object.NewTypeError("Object.defineProperty called on non-object"))
		}
		// ToPropertyKey 先于描述符解析 (15.2.3.6-2-47: P 是既无 toString
		// 又无有效 valueOf 的对象 → TypeError)。
		if _, isSym := args[1].(*object.Symbol); !isSym {
			if key, errVal := toPropertyKey(args[1]); errVal != nil {
				return throwFromCtor(errVal)
			} else {
				args[1] = object.NewString(key)
			}
		}
		// ToPropertyDescriptor: 非对象/混用访问器与数据字段/访问器不可调用
		// → TypeError (15.2.3.6-3-x, 在 trap 分发与 target 落点之前)。
		parsed, errVal := toPropertyDescriptor(args[2])
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		// globalThis: 在全局环境上定义自有属性 (var/函数声明之外的新绑定)。
		if g, ok := args[0].(*object.GlobalObject); ok {
			if _, isSym := args[1].(*object.Symbol); isSym {
				return args[0] // 全局环境无符号键绑定，静默忽略
			}
			desc := parsedToDesc(parsed)
			g.DefineGlobal(toStr(args[1]), desc)
			return args[0]
		}
		// proxy: defineProperty trap 分发 (T5); falsy → TypeError (始终严格语义)
		if res, handled, errVal := proxyTrapDispatch(args[0], "defineProperty", args[1], args[2]); errVal != nil {
			return throwFromCtor(errVal)
		} else if handled {
			if !object.IsTruthyValue(res) {
				return throwFromCtor(object.NewTypeError("'defineProperty' trap returned false"))
			}
			// [[DefineOwnProperty]] 不变式 (Proxy/defineProperty targetdesc-*):
			// trap 报 true 后仍须对 target 描述符做兼容性校验。
			return throwSignal(proxyDefinePropertyInvariant(args[0], args[1], parsed))
		}
		// 无 trap: 解包 target 走下方 OwnPropertyStore 通道 (此前 *Proxy 非
		// OwnPropertyStore, 静默 no-op —— trap-is-undefined 转发族)。
		// target 仍是 proxy (trap-is-null-target-is-proxy 族) 时逐层试 trap。
		for {
			p, isProxy := args[0].(*object.Proxy)
			if !isProxy || p.Target == nil {
				break
			}
			if res, handled, errVal := proxyTrapDispatch(args[0], "defineProperty", args[1], args[2]); errVal != nil {
				return throwFromCtor(errVal)
			} else if handled {
				if !object.IsTruthyValue(res) {
					return throwFromCtor(object.NewTypeError("'defineProperty' trap returned false"))
				}
				return throwSignal(proxyDefinePropertyInvariant(args[0], args[1], parsed))
			}
			args[0] = p.Target
		}
		// 统一自有属性接口: 普通对象 / 数组 / 函数类都经 OwnPropertyStore
		// 落地描述符 —— 数组索引访问器、函数 name/length 重定义等此前进
		// 非 *Object 分支一律静默 no-op, 现在走各类型自己的描述符通道。
		if store, ok := args[0].(object.OwnPropertyStore); ok {
			if sym, isSym := args[1].(*object.Symbol); isSym {
				// Symbol 键: *Object 有 SymbolProperties; *Array/*TypedArray
				// 经 SymbolPropertyStore 亦有符号键槽。其余实现
				// OwnPropertyStore 的类型 (函数类等) 无符号键属性, 静默忽略。
				if sp, ok := args[0].(object.SymbolPropertyStore); ok {
					if errVal := defineOneSymbolProperty(sp, sym, args[2], args[0]); errVal != nil {
						return throwFromCtor(errVal)
					}
				}
				return args[0]
			}
			if errVal := defineOneProperty(args[0], store, toStr(args[1]), args[2]); errVal != nil {
				return throwFromCtor(errVal)
			}
			return args[0]
		}
		// Date/Map/Set 等无属性槽位的对象类型: 保持 no-op (Gox 对象模型
		// 残余 —— 与赋值语义 d.foo=1 的现状一致, 待独立开单)。
		return args[0]
	})
	objDefineProperty.ReturnIsValue = true
	o.SetProperty("defineProperty", objDefineProperty)

	// Object.getOwnPropertyDescriptor(obj, prop)
	o.SetProperty("getOwnPropertyDescriptor", object.NewBuiltin("getOwnPropertyDescriptor", func(args ...object.Value) object.Value {
		// Proxy: [[GetOwnProperty]] 走 trap 分发 (9.5.5), 支持规范不变式
		// 校验 (rFXXbq: Proxy/getOwnPropertyDescriptor 回归族)。
		// 缺第二参按 undefined 属性键处理 (null-handler.js: revoked proxy
		// 的单参调用必须经 [[GetOwnProperty]] 抛 TypeError)。
		if pxy, ok := args[0].(*object.Proxy); ok {
			prop := object.Value(object.UndefinedSingleton)
			if len(args) > 1 {
				prop = args[1]
			}
			return proxyGetOwnPropertyDescriptor(pxy, prop)
		}
		if len(args) < 2 {
			return object.UndefinedSingleton
		}
		// ToPropertyKey(prop): 对象键经 @@toPrimitive / toString / valueOf
		// 转换, 转换失败 (两者都不返回原始值) 必须抛 TypeError
		// (15.2.3.3-2-46)。
		keyVal := args[1]
		if isObjectLikeValue(keyVal) {
			if kv, errv := toPropertyKeyValue(keyVal); errv != nil {
				return errv
			} else if kv != nil {
				keyVal = kv
			}
		}
		// globalThis: 自有属性来自全局环境记录 (顶层 var/函数声明/隐式赋值/
		// 内建全局); 顶层 let/const/class 只存在于词法环境，不是自有属性。
		if g, ok := args[0].(*object.GlobalObject); ok {
			if _, isSym := keyVal.(*object.Symbol); isSym {
				return object.UndefinedSingleton // 全局环境无符号键绑定
			}
			desc, exists := g.OwnDescriptor(toStr(keyVal))
			if !exists {
				return object.UndefinedSingleton
			}
			return describeProperty(desc)
		}
		// Symbol 键: *Object 与 *Array/*TypedArray 经 SymbolPropertyStore 查到
		// 各自符号键描述符; 其余实现 OwnPropertyStore 的类型无符号键槽, 按
		// 规范返回 undefined (而非 TypeError)。
		if sym, isSym := keyVal.(*object.Symbol); isSym {
			if sobj, ok := args[0].(object.SymbolPropertyStore); ok {
				sdesc, found := sobj.GetSymbolPropertyDescriptor(sym)
				if !found {
					return object.UndefinedSingleton
				}
				return describeProperty(sdesc)
			}
			if _, ok := args[0].(object.OwnPropertyStore); ok {
				return object.UndefinedSingleton
			}
			// undefined/null (含 Symbol 键) 仍按 ToObject 抛 TypeError。
			if _, isUndef := args[0].(*object.Undefined); isUndef {
				return object.NewTypeError("Object.getOwnPropertyDescriptor called on non-object")
			}
			if _, isNull := args[0].(*object.Null); isNull {
				return object.NewTypeError("Object.getOwnPropertyDescriptor called on non-object")
			}
			// 规范 (ES2017+): 其它非对象返回 undefined, 不再抛 TypeError。
			return object.UndefinedSingleton
		}
		// 字符串键: 统一走自有属性接口 —— 普通对象查 Properties, 数组查
		// 索引/length/defineProperty 描述符, 函数查 name/length/prototype。
		if store, ok := args[0].(object.OwnPropertyStore); ok {
			desc, exists := store.OwnDescriptor(toStr(keyVal))
			if !exists {
				return object.UndefinedSingleton
			}
			if e, isErr := desc.Value.(*object.Error); isErr && e.ForceThrow {
				return e
			}
			return describeProperty(desc)
		}
		// 规范: ToObject(O) —— undefined/null 抛 TypeError (ES5 15.2.3.3-1-1/2
		// 亦然); 其余原始值经包装对象查找自有属性。String 包装的索引字符与
		// length 是真实的自有属性 (不可写/可枚举/不可配置), 必须描述出来
		// 而非一律 undefined。
		if _, isUndef := args[0].(*object.Undefined); isUndef {
			return object.NewTypeError("Object.getOwnPropertyDescriptor called on non-object")
		}
		if _, isNull := args[0].(*object.Null); isNull {
			return object.NewTypeError("Object.getOwnPropertyDescriptor called on non-object")
		}
		// BigInt 不包装: Gox 的 BigInt 包装对象缺 [[BigIntData]] 内部槽语义,
		// 包装会改变 Object.prototype.toString 等标签判定 (实测回归), 且
		// BigInt 包装对象没有自有属性, 直接返回 undefined 即为正确结果。
		if _, isBig := args[0].(*object.BigInt); isBig {
			return object.UndefinedSingleton
		}
		wrapped := toObjectValue(args[0])
		if store, ok := wrapped.(object.OwnPropertyStore); ok {
			desc, exists := store.OwnDescriptor(toStr(keyVal))
			if !exists {
				return object.UndefinedSingleton
			}
			if e, isErr := desc.Value.(*object.Error); isErr && e.ForceThrow {
				return e
			}
			return describeProperty(desc)
		}
		return object.UndefinedSingleton
	}))

	// Object.setPrototypeOf(obj, proto)
	oSetPrototypeOf := object.NewBuiltin("setPrototypeOf", func(args ...object.Value) object.Value {
		// RequireObjectCoercible(O): undefined/null → TypeError
		// (o-not-obj-coercible)。
		if len(args) == 0 || isUndefinedValue(args[0]) || isNullValue(args[0]) {
			return throwFromCtor(object.NewTypeError("Object.setPrototypeOf called on null or undefined"))
		}
		// Type(proto) ∈ {Object, Null} 先校验 (proto-not-obj)。
		protoArg := argOrNil(args, 1)
		_, protoIsNull := protoArg.(*object.Null)
		if !protoIsNull && !object.IsObjectValue(protoArg) {
			return throwFromCtor(object.NewTypeError("Object.setPrototypeOf: proto must be an object or null"))
		}
		// 非对象 O 直接原样返回 (规范 step 3)。
		if !object.IsObjectValue(args[0]) {
			return args[0]
		}
		proto := protoArg
		if protoIsNull {
			proto = object.NullSingleton
		}
		status, errVal := setPrototypeViaInternal(args[0], proto)
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		if !status {
			return throwFromCtor(object.NewTypeError("Object.setPrototypeOf: [[SetPrototypeOf]] returned false"))
		}
		return args[0]
	})
	oSetPrototypeOf.ReturnIsValue = true
	o.SetProperty("setPrototypeOf", oSetPrototypeOf)

	// Object.getOwnPropertyNames(obj)
	o.SetProperty("getOwnPropertyNames", object.NewBuiltin("getOwnPropertyNames", func(args ...object.Value) object.Value {
		// RequireObjectCoercible: undefined/null → TypeError
		// (15.2.3.4-1-2 / -1-3)。
		if len(args) == 0 {
			return object.NewTypeError("Cannot convert undefined or null to object")
		}
		if _, isUndef := args[0].(*object.Undefined); isUndef {
			return object.NewTypeError("Object.getOwnPropertyNames called on non-object")
		}
		if _, isNull := args[0].(*object.Null); isNull {
			return object.NewTypeError("Object.getOwnPropertyNames called on non-object")
		}
		if g, ok := args[0].(*object.GlobalObject); ok {
			ks := g.OwnKeys()
			result := make([]object.Value, len(ks))
			for i, k := range ks {
				result[i] = object.NewString(k)
			}
			return object.NewArray(result)
		}
		// proxy: ownKeys trap 分发 + 不变式校验 (T6), 按键类型过滤字符串键。
		if p, ok := args[0].(*object.Proxy); ok {
			keys, errVal := proxyOwnKeysInvariant(p)
			if errVal != nil {
				return errVal
			}
			result := make([]object.Value, 0, len(keys))
			for _, k := range keys {
				if _, isSym := k.(*object.Symbol); !isSym {
					result = append(result, k)
				}
			}
			return object.NewArray(result)
		}
		// 统一自有属性接口: 普通对象 / 数组 (索引+length+defineProperty 键) /
		// 函数类 (length/name/prototype/静态成员) 一视同仁。
		v := args[0]
		if !object.IsObjectValue(v) {
			v = toObjectValue(v)
		}
		if store, ok := v.(object.OwnPropertyStore); ok {
			ks := store.OwnKeys()
			result := make([]object.Value, len(ks))
			for i, k := range ks {
				result[i] = object.NewString(k)
			}
			return object.NewArray(result)
		}
		return object.NewArray([]object.Value{})
	}))

	// Object.getOwnPropertyDescriptors(obj)
	o.SetProperty("getOwnPropertyDescriptors", object.NewBuiltin("getOwnPropertyDescriptors", func(args ...object.Value) object.Value {
		// RequireObjectCoercible: undefined/null → TypeError
		// (exception-not-object-coercible)。
		if len(args) == 0 {
			return object.NewTypeError("Cannot convert undefined or null to object")
		}
		if _, isUndef := args[0].(*object.Undefined); isUndef {
			return object.NewTypeError("Object.getOwnPropertyDescriptors called on non-object")
		}
		if _, isNull := args[0].(*object.Null); isNull {
			return object.NewTypeError("Object.getOwnPropertyDescriptors called on non-object")
		}
		result := object.NewPlainObject()
		// Proxy: ownKeys trap + 每键 [[GetOwnProperty]] trap (ownKeys 顺序
		// 与逐键 trap 副作用均须可观测)。
		if p, ok := args[0].(*object.Proxy); ok {
			keys, errVal := proxyOwnKeysInvariant(p)
			if errVal != nil {
				return throwFromCtor(errVal)
			}
			for _, k := range keys {
				d := proxyGetOwnPropertyDescriptor(p, k)
				if e, isErr := d.(*object.Error); isErr {
					return throwFromCtor(e)
				}
				if d == nil || d == object.UndefinedSingleton {
					continue
				}
				if sym, isSym := k.(*object.Symbol); isSym {
					result.DefineOwnSymbolProperty(sym, object.DataProperty(d))
				} else {
					result.SetProperty(toStr(k), d)
				}
			}
			return result
		}
		if g, ok := args[0].(*object.GlobalObject); ok {
			for _, k := range g.OwnKeys() {
				if d, ok := g.OwnDescriptor(k); ok {
					result.SetProperty(k, describeProperty(d))
				}
			}
			return result
		}
		// 原始值 (字符串等) 按规范 ToObject 后取自有属性描述符。
		v := args[0]
		if !object.IsObjectValue(v) {
			v = toObjectValue(v)
		}
		if store, ok := v.(object.OwnPropertyStore); ok {
			for _, k := range store.OwnKeys() {
				d, ok := store.OwnDescriptor(k)
				if !ok {
					continue
				}
				if e, isErr := d.Value.(*object.Error); isErr && e.ForceThrow {
					return e
				}
				result.SetProperty(k, describeProperty(d))
			}
		}
		if sp, ok := v.(object.SymbolPropertyStore); ok {
			for _, sym := range sp.SymbolKeys() {
				if d, ok := sp.GetSymbolPropertyDescriptor(sym); ok {
					result.DefineOwnSymbolProperty(sym, object.DataProperty(describeProperty(d)))
				}
			}
		}
		return result
	}))

	// Object.isExtensible(obj)
	// 经 object.IsExtensible 统一分发: *Object 与 *Array 承载真实状态,
	// 其余对象类型 (函数/代理/async generator 等) 按可扩展处理 ——
	// 之前只认 *Object, 于是 Object.isExtensible(AsyncGeneratorFunction)
	// 误报 false (built-ins/AsyncGeneratorFunction/extensibility.js),
	// Object.isExtensible(数组) 又读不到 preventExtensions 的效果。
	o.SetProperty("isExtensible", object.NewBuiltin("isExtensible", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewBoolean(false)
		}
		// proxy: isExtensible trap 分发 (T5)
		if res, handled, errVal := proxyTrapDispatch(args[0], "isExtensible"); errVal != nil {
			return errVal
		} else if handled {
			r := object.IsTruthyValue(res)
			// 不变式 (10.5.3 step 9): trap 结果必须与 target 的 [[Extensible]]
			// 一致, 否则 TypeError (return-is-different-from-target)。
			if p, isP := args[0].(*object.Proxy); isP && p.Target != nil {
				if ext, ev := targetIsExtensibleOf(p.Target); ev != nil {
					return ev
				} else if ext != r {
					return object.NewTypeError("'isExtensible' trap result is inconsistent with the extensibility of the proxy target")
				}
			}
			return object.NewBoolean(r)
		}
		// 无 trap: 沿 target 链落到最内层真实对象取 Extensible
		// (嵌套 proxy 只解一层会拿到 *Proxy, IsExtensible 恒 true)。
		if _, isP := args[0].(*object.Proxy); isP {
			return object.NewBoolean(object.IsExtensible(innermostTargetOf(args[0])))
		}
		return object.NewBoolean(object.IsExtensible(args[0]))
	}))

	// Object.preventExtensions(obj)
	oPreventExtensions := object.NewBuiltin("preventExtensions", func(args ...object.Value) object.Value {
		if len(args) > 0 {
			// proxy: preventExtensions trap 分发 (T5); falsy → TypeError
			if res, handled, errVal := proxyTrapDispatch(args[0], "preventExtensions"); errVal != nil {
				return throwFromCtor(errVal)
			} else if handled {
				if !object.IsTruthyValue(res) {
					return throwFromCtor(object.NewTypeError("'preventExtensions' trap returned false"))
				}
				// 不变式 (10.5.2 step 15-18): 先把 target 置为不可扩展, 若
				// trap 返回 true 但 target 原本可扩展 → TypeError
				// (return-true-target-is-extensible)。
				if p, isP := args[0].(*object.Proxy); isP && p.Target != nil {
					if ext, ev := targetIsExtensibleOf(p.Target); ev != nil {
						return throwFromCtor(ev)
					} else if ext {
						object.PreventExtensions(p.Target)
						return throwFromCtor(object.NewTypeError("'preventExtensions' trap returned true but the proxy target is extensible"))
					}
				}
				return args[0]
			}
			// 无 trap: 沿 target 链落到最内层真实对象落地
			// PreventExtensions (嵌套 proxy 只解一层时 *Proxy 无
			// extensibility 槽位, 状态不会变)。
			if _, isP := args[0].(*object.Proxy); isP {
				object.PreventExtensions(innermostTargetOf(args[0]))
				return args[0]
			}
			object.PreventExtensions(args[0])
			return args[0]
		}
		return object.UndefinedSingleton
	})
	oPreventExtensions.ReturnIsValue = true
	o.SetProperty("preventExtensions", oPreventExtensions)

	// Object.defineProperties(obj, descriptors) (ES5)
	// 批量 defineProperty: descriptors 的每个自有属性 {value, get, set...}
	// 都定义到 obj 上，返回 obj。
	oDefineProperties := object.NewBuiltin("defineProperties", func(args ...object.Value) object.Value {
		// 规范: Type(O) 非 Object → TypeError (15.2.3.7 step 1); 属性不足
		// 一样过不了校验链。
		if len(args) < 2 || !object.IsObjectValue(args[0]) {
			return throwFromCtor(object.NewTypeError("Object.defineProperties called on non-object"))
		}
		// Properties = ToObject(props): null/undefined → TypeError
		// (15.2.3.7-2-1/-2-2); 非空字符串包装的每个码元都是非对象 descObj →
		// ToPropertyDescriptor TypeError; 其余原始值包装无可枚举自有属性 → 空处理。
		if _, isUndef := args[1].(*object.Undefined); isUndef {
			return throwFromCtor(object.NewTypeError("Object.defineProperties: properties cannot be undefined"))
		}
		if _, isNull := args[1].(*object.Null); isNull {
			return throwFromCtor(object.NewTypeError("Object.defineProperties: properties cannot be null"))
		}
		var propsStore object.OwnPropertyStore
		if s, isStr := args[1].(*object.String); isStr {
			if object.UTF16Len(s.Value) > 0 {
				return throwFromCtor(object.NewTypeError("Property description must be an object"))
			}
			return args[0] // 空字符串: 无可枚举自有属性
		} else if _, isProxy := args[1].(*object.Proxy); isProxy {
			// Proxy Properties 在下方 ownKeys 分支单独处理
		} else if store, ok := args[1].(object.OwnPropertyStore); ok {
			propsStore = store
		} else {
			return args[0] // number/boolean/symbol 等原始值: 包装无自有可枚举属性
		}
		// 统一自有属性接口: 普通对象 / 数组 / 函数类都可作 target。
		store, ok := args[0].(object.OwnPropertyStore)
		if !ok {
			return throwFromCtor(object.NewTypeError("Object.defineProperties: target must be an object"))
		}
		// Proxy Properties: 规范 ObjectDefineProperties step 4 ——
		// props.[[OwnPropertyKeys]]() (ownKeys trap/转发按 OrdinaryOwnPropertyKeys
		// 次序: 数组索引 → 字符串创建序 → 符号创建序) 后逐键
		// props.[[GetOwnProperty]](key) 过滤 enumerable 再取 descObj
		// (defineProperties/proxy-no-ownkeys-returned-keys-order)。
		if p, isP := args[1].(*object.Proxy); isP {
			keys, errVal := proxyOwnKeysInvariant(p)
			if errVal != nil {
				return throwFromCtor(errVal)
			}
			for _, k := range keys {
				d := proxyGetOwnPropertyDescriptor(p, k)
				if e, isErr := d.(*object.Error); isErr {
					return throwFromCtor(e)
				}
				if d == nil || d == object.UndefinedSingleton {
					continue
				}
				if !object.IsObjectValue(d) {
					return throwFromCtor(object.NewTypeError("Proxy 'getOwnPropertyDescriptor' trap must return an Object or undefined"))
				}
				if !resDescBool(d, "enumerable") {
					if ev := callbackThrown(); ev != nil {
						return throwFromCtor(ev)
					}
					continue
				}
				if sym, isSym := k.(*object.Symbol); isSym {
					// 符号键取值需要 [[Get]] symbol 语义, 当前 Proxy 无符号
					// GetProperty 通道; 无 gOPD 返回值的用例不受影响。
					_ = sym
					continue
				} else if descVal, found := args[1].GetProperty(toStr(k)); found {
					if errVal := defineOneProperty(args[0], store, toStr(k), descVal); errVal != nil {
						return throwFromCtor(errVal)
					}
				}
			}
			return args[0]
		}
		for _, key := range propsStore.EnumerableOwnKeys() {
			descVal, found := args[1].GetProperty(key)
			if !found {
				continue
			}
			if errVal := defineOneProperty(args[0], store, key, descVal); errVal != nil {
				return throwFromCtor(errVal)
			}
		}
		return args[0]
	})
	oDefineProperties.ReturnIsValue = true
	o.SetProperty("defineProperties", oDefineProperties)

	// Object.getOwnPropertySymbols(obj) (ES6): 返回 Symbol 自有键
	o.SetProperty("getOwnPropertySymbols", object.NewBuiltin("getOwnPropertySymbols", func(args ...object.Value) object.Value {
		// RequireObjectCoercible: undefined/null → TypeError
		// (non-object-argument-invalid)。
		if len(args) == 0 {
			return object.NewTypeError("Object.getOwnPropertySymbols called on non-object")
		}
		if _, isUndef := args[0].(*object.Undefined); isUndef {
			return object.NewTypeError("Object.getOwnPropertySymbols called on non-object")
		}
		if _, isNull := args[0].(*object.Null); isNull {
			return object.NewTypeError("Object.getOwnPropertySymbols called on non-object")
		}
		result := []object.Value{}
		// proxy: ownKeys trap 分发 + 不变式校验 (T6), 按键类型过滤符号键。
		if p, ok := args[0].(*object.Proxy); ok {
			keys, errVal := proxyOwnKeysInvariant(p)
			if errVal != nil {
				return errVal
			}
			for _, k := range keys {
				if sym, isSym := k.(*object.Symbol); isSym {
					result = append(result, sym)
				}
			}
			return object.NewArray(result)
		}
		if obj, ok := args[0].(object.SymbolPropertyStore); ok {
			for _, sym := range obj.SymbolKeys() {
				result = append(result, sym)
			}
		}
		return object.NewArray(result)
	}))

	// Object.groupBy(items, callback) (ES2024): 按回调返回的键分组
	o.SetProperty("groupBy", object.NewBuiltin("groupBy", func(args ...object.Value) object.Value {
		return groupByImpl(args, false)
	}))

	return o
}

// objectIs 实现同值相等 (Object.is)。
func objectIs(a, b object.Value) bool {
	if a == nil || b == nil {
		return a == b
	}
	// 处理 NaN: Object.is(NaN, NaN) === true
	if aNum, ok := a.(*object.Number); ok {
		if bNum, ok := b.(*object.Number); ok {
			if isNaN(aNum.Value) && isNaN(bNum.Value) {
				return true
			}
			// 处理 +0 和 -0: Object.is(+0, -0) === false
			if aNum.Value == 0 && bNum.Value == 0 {
				return signbit(aNum.Value) == signbit(bNum.Value)
			}
			return aNum.Value == bNum.Value
		}
	}
	return strictEqualValues(a, b)
}

// isNaN 检查是否为 NaN
func isNaN(f float64) bool {
	return f != f
}

// signbit 检查符号位
func signbit(f float64) bool {
	return f < 0 || (f == 0 && 1/f < 0)
}

// setOrThrow 实现 Set(O, P, V, true): 写失败 (只读数据属性/访问器无 setter
// 拒绝的不可扩展新属性) → TypeError —— Object.assign 的规范落点
// (target-set-not-writable / target-is-frozen-* / target-is-sealed-* 族)。
func setOrThrow(target *object.Object, key string, val object.Value) object.Value {
	desc, exists := target.OwnDescriptor(key)
	if exists {
		if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
			if acc.Setter != nil && object.IsCallable(acc.Setter) {
				object.CallFunction(acc.Setter, target, val)
				// 成对消费双槽: 只取 value 槽会让 error 槽残留, 调用方
				// 经返回值抛出后残留槽在后续 checkCallbackErr 再次触发,
				// catch 之后的下一条语句复抛同一个异常 (target-set-user-error)。
				if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
					return ev
				}
			}
			return nil // 有访问器: setter 缺失/未定义按规范静默成功
		}
		if !desc.Writable {
			return object.NewTypeError("Cannot assign to read only property '%s' of object", key)
		}
		nd := desc
		nd.Value = val
		target.DefineOwn(key, nd)
		return nil
	}
	if !target.Extensible {
		return object.NewTypeError("Cannot add property '%s', object is not extensible", key)
	}
	target.DefineOwn(key, object.PropertyDescriptor{Value: val, Writable: true, Enumerable: true, Configurable: true})
	return nil
}

// ===== Object.assign 规范辅助 (ToObject / OwnPropertyKeys / [[GetOwnProperty]]
// / Get / Set(Throw=true) 的通用落点, 覆盖普通对象、数组、包装对象、
// 类型化数组、函数类与 Proxy) =====

// assignToObject 实现规范 ToObject: undefined/null → TypeError; 是对象
// (含 Proxy/数组/函数/包装对象) 原样返回; 其余原始值包成对应包装对象。
func assignToObject(v object.Value) (object.Value, object.Value) {
	if v == nil || v == object.UndefinedSingleton || v == object.NullSingleton {
		return nil, object.NewTypeError("Cannot convert undefined or null to object")
	}
	switch v.(type) {
	case *object.Undefined, *object.Null:
		return nil, object.NewTypeError("Cannot convert undefined or null to object")
	}
	return toObjectValue(v), nil
}

// assignOwnPropertyKeys 实现 from.[[OwnPropertyKeys]]():
// Proxy 走 ownKeys trap + 不变式校验 (返回顺序与 trap 返回完全一致);
// 其余类型按 OrdinaryOwnPropertyKeys: 字符串键 (整数索引升序 → 字符串创建序)
// 由 OwnPropertyStore.OwnKeys 给出, 随后附 Symbol 键插入序。
func assignOwnPropertyKeys(from object.Value) ([]object.Value, object.Value) {
	if p, ok := from.(*object.Proxy); ok {
		keys, errVal := proxyOwnKeysInvariant(p)
		if errVal != nil {
			return nil, errVal
		}
		return keys, nil
	}
	keys := []object.Value{}
	if s, ok := from.(*object.String); ok {
		// 防御: 未经 ToObject 的原始字符串按 UTF-16 索引展开。
		n := object.UTF16Len(s.Value)
		for i := 0; i < n; i++ {
			keys = append(keys, object.NewString(strconv.Itoa(i)))
		}
	}
	if store, ok := from.(object.OwnPropertyStore); ok {
		for _, k := range store.OwnKeys() {
			keys = append(keys, object.NewString(k))
		}
	}
	if sp, ok := from.(object.SymbolPropertyStore); ok {
		for _, sym := range sp.SymbolKeys() {
			if sym != nil {
				keys = append(keys, sym)
			}
		}
	}
	return keys, nil
}

// assignGetOwnPropertyEnumerable 实现 from.[[GetOwnProperty]](key) 的
// enumerable 判定 (不存在按 false 返回)。Proxy 经 getOwnPropertyDescriptor
// trap + 不变式校验, 每个键恰好调用一次 trap (source-own-prop-desc-missing);
// trap 抛错原样作为错误值传播 (source-own-prop-error)。
func assignGetOwnPropertyEnumerable(from, key object.Value) (enumerable bool, exists bool, errVal object.Value) {
	if p, ok := from.(*object.Proxy); ok {
		res := proxyGetOwnPropertyDescriptor(p, key)
		if res == nil || res == object.UndefinedSingleton {
			return false, false, nil
		}
		if e, isErr := res.(*object.Error); isErr {
			return false, false, e
		}
		if !object.IsObjectValue(res) {
			return false, false, nil
		}
		en := resDescBool(res, "enumerable")
		if thrown := callbackThrown(); thrown != nil {
			return false, false, thrown
		}
		return en, true, nil
	}
	if sym, ok := key.(*object.Symbol); ok {
		sp, ok2 := from.(object.SymbolPropertyStore)
		if !ok2 {
			return false, false, nil
		}
		d, found := sp.GetSymbolPropertyDescriptor(sym)
		if !found || d.Deleted {
			return false, false, nil
		}
		return d.Enumerable, true, nil
	}
	s, ok := key.(*object.String)
	if !ok {
		return false, false, nil
	}
	store, ok := from.(object.OwnPropertyStore)
	if !ok {
		return false, false, nil
	}
	d, found := store.OwnDescriptor(s.Value)
	if !found || d.Deleted {
		return false, false, nil
	}
	if e, isErr := d.Value.(*object.Error); isErr && e.ForceThrow {
		return false, false, e
	}
	return d.Enumerable, true, nil
}

// assignGetValue 实现 Get(from, key) (含原型链与访问器; Proxy 经 get trap)。
// 访问器/trap 抛出的异常作为第二个返回值回传。
func assignGetValue(from, key object.Value) (object.Value, object.Value) {
	if p, ok := from.(*object.Proxy); ok {
		res, handled, errVal := proxyTrapDispatch(p, "get", key, p)
		if errVal != nil {
			return nil, errVal
		}
		if handled {
			if res == nil {
				return object.UndefinedSingleton, nil
			}
			return res, nil
		}
		return assignGetValueOrdinary(innermostTargetOf(p), key, p)
	}
	return assignGetValueOrdinary(from, key, from)
}

func assignGetValueOrdinary(v, key, receiver object.Value) (object.Value, object.Value) {
	if sym, ok := key.(*object.Symbol); ok {
		desc, found := object.LookupSymbolPropertyDescriptorChain(v, sym)
		if !found {
			return object.UndefinedSingleton, nil
		}
		if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
			if acc.Getter != nil && object.IsCallable(acc.Getter) {
				r := object.CallFunction(acc.Getter, receiver)
				if thrown := callbackThrown(); thrown != nil {
					return nil, thrown
				}
				if r == nil {
					return object.UndefinedSingleton, nil
				}
				return r, nil
			}
			return object.UndefinedSingleton, nil
		}
		if desc.Value == nil {
			return object.UndefinedSingleton, nil
		}
		if e, isErr := desc.Value.(*object.Error); isErr && e.ForceThrow {
			return nil, e
		}
		return desc.Value, nil
	}
	s, ok := key.(*object.String)
	if !ok {
		return object.UndefinedSingleton, nil
	}
	var val object.Value
	var found bool
	if o, isObj := v.(*object.Object); isObj && receiver != o {
		val, found = o.GetPropertyWithReceiver(s.Value, receiver)
	} else {
		// 走具体类型的 GetProperty: 包装对象的 String 虚拟索引字符/map 字段
		// 由各自 GetProperty 实现 (Object.GetPropertyWithReceiver 只看普通
		// Properties, 会漏掉 PrimitiveObject 的索引字符 → Source-String 失败)。
		val, found = v.GetProperty(s.Value)
	}
	if thrown := callbackThrown(); thrown != nil {
		return nil, thrown
	}
	if !found || val == nil {
		return object.UndefinedSingleton, nil
	}
	if e, isErr := val.(*object.Error); isErr && e.ForceThrow {
		return nil, e
	}
	return val, nil
}

// assignSetValue 实现 Set(to, key, value, true): 写入失败抛 TypeError;
// 访问器/setter 抛出的异常原样传播。字符串键与 Symbol 键分流。
func assignSetValue(to, key, val object.Value) object.Value {
	if sym, ok := key.(*object.Symbol); ok {
		return assignSetSymbol(to, sym, val)
	}
	s, ok := key.(*object.String)
	if !ok {
		return object.NewTypeError("Invalid property key")
	}
	if p, ok := to.(*object.Proxy); ok {
		res, handled, errVal := proxyTrapDispatch(p, "set", s, val, p)
		if errVal != nil {
			return errVal
		}
		if handled {
			if !object.IsTruthyValue(res) {
				return object.NewTypeError("Cannot assign to property '%s' of proxy", s.Value)
			}
			return nil
		}
		inner := innermostTargetOf(p)
		return assignOrdinarySetString(inner, s.Value, val, inner)
	}
	return assignOrdinarySetString(to, s.Value, val, to)
}

func assignSetSymbol(to object.Value, sym *object.Symbol, val object.Value) object.Value {
	if p, ok := to.(*object.Proxy); ok {
		res, handled, errVal := proxyTrapDispatch(p, "set", sym, val, p)
		if errVal != nil {
			return errVal
		}
		if handled {
			if !object.IsTruthyValue(res) {
				return object.NewTypeError("Cannot assign to read only symbol property of proxy")
			}
			return nil
		}
		inner := innermostTargetOf(p)
		return assignOrdinarySetSymbol(inner, sym, val, inner)
	}
	return assignOrdinarySetSymbol(to, sym, val, to)
}

func assignOrdinarySetSymbol(o object.Value, sym *object.Symbol, val, receiver object.Value) object.Value {
	sp, hasStore := o.(object.SymbolPropertyStore)
	if hasStore {
		if d, own := sp.GetSymbolPropertyDescriptor(sym); own && !d.Deleted {
			if acc, isAcc := d.Value.(*object.Accessor); isAcc {
				if acc.Setter == nil || !object.IsCallable(acc.Setter) {
					return object.NewTypeError("Cannot set symbol property which has only a getter")
				}
				object.CallFunction(acc.Setter, receiver, val)
				if thrown := callbackThrown(); thrown != nil {
					return thrown
				}
				return nil
			}
			if !d.Writable {
				return object.NewTypeError("Cannot assign to read only symbol property")
			}
			nd := d
			nd.Value = val
			if rsp, ok := receiver.(object.SymbolPropertyStore); ok {
				rsp.DefineOwnSymbolProperty(sym, nd)
			} else {
				sp.DefineOwnSymbolProperty(sym, nd)
			}
			return nil
		}
	}
	// 沿原型链查继承的 Symbol 访问器/数据属性。
	proto := object.ProtoOf(o)
	if proto != nil {
		if pp, isP := proto.(*object.Proxy); isP {
			res, handled, errVal := proxyTrapDispatch(pp, "set", sym, val, receiver)
			if errVal != nil {
				return errVal
			}
			if handled {
				if !object.IsTruthyValue(res) {
					return object.NewTypeError("Cannot assign to read only symbol property")
				}
				return nil
			}
			proto = innermostTargetOf(pp)
		}
		if d, found := object.LookupSymbolPropertyDescriptorChain(proto, sym); found {
			if acc, isAcc := d.Value.(*object.Accessor); isAcc {
				if acc.Setter == nil || !object.IsCallable(acc.Setter) {
					return object.NewTypeError("Cannot set symbol property which has only a getter")
				}
				object.CallFunction(acc.Setter, receiver, val)
				if thrown := callbackThrown(); thrown != nil {
					return thrown
				}
				return nil
			}
			if !d.Writable {
				return object.NewTypeError("Cannot assign to read only symbol property")
			}
		}
	}
	if !object.IsExtensible(o) {
		return object.NewTypeError("Cannot add symbol property, object is not extensible")
	}
	if rsp, ok := receiver.(object.SymbolPropertyStore); ok {
		rsp.DefineOwnSymbolProperty(sym, object.DataProperty(val))
	} else if hasStore {
		sp.DefineOwnSymbolProperty(sym, object.DataProperty(val))
	}
	return nil
}

// assignProtoChainSetString 沿原型链执行 OrdinarySet 的继承段:
// 命中访问器 (调用 setter, 缺 setter → TypeError) 或不可写数据属性 →
// 阻止在接收者新建自有属性。返回 (outcome, errVal): outcome 1 = 已处理完成,
// 2 = 错误 (errVal 非 nil), 0 = 继续在接收者创建自有数据属性。
func assignProtoChainSetString(proto object.Value, name string, val, receiver object.Value) (int, object.Value) {
	for cur := proto; cur != nil; {
		if pp, isP := cur.(*object.Proxy); isP {
			res, handled, errVal := proxyTrapDispatch(pp, "set", object.NewString(name), val, receiver)
			if errVal != nil {
				return 2, errVal
			}
			if handled {
				if !object.IsTruthyValue(res) {
					return 2, object.NewTypeError("Cannot assign to read only property '%s'", name)
				}
				return 1, nil
			}
			cur = innermostTargetOf(pp)
			if cur == nil {
				return 0, nil
			}
		}
		store, ok := cur.(object.OwnPropertyStore)
		if !ok {
			return 0, nil
		}
		if d, found := store.OwnDescriptor(name); found && !d.Deleted {
			if acc, isAcc := d.Value.(*object.Accessor); isAcc {
				if acc.Setter == nil || !object.IsCallable(acc.Setter) {
					return 2, object.NewTypeError("Cannot set property '%s' which has only a getter", name)
				}
				object.CallFunction(acc.Setter, receiver, val)
				if thrown := callbackThrown(); thrown != nil {
					return 2, thrown
				}
				return 1, nil
			}
			if !d.Writable {
				return 2, object.NewTypeError("Cannot assign to read only property '%s'", name)
			}
			return 0, nil
		}
		cur = object.ProtoOf(cur)
	}
	return 0, nil
}

func assignOrdinarySetString(o object.Value, name string, val, receiver object.Value) object.Value {
	// 数组: length / 索引 / 显式描述符 / ExtraProps 的 exotic 语义。
	if a, ok := o.(*object.Array); ok {
		return assignArraySetString(a, name, val, receiver)
	}
	// 类型化数组: [[Set]] 走整数索引 exotic + OrdinarySet 自有路径。
	if ta, ok := o.(*object.TypedArray); ok {
		okSet, errv := ta.SetOwnE(name, val)
		if errv != nil {
			return errv
		}
		if !okSet {
			return object.NewTypeError("Cannot assign to read only property '%s' of object", name)
		}
		return nil
	}
	// 模块命名空间 [[Set]] 恒 false → 严格 Set(Throw=true) 抛 TypeError。
	if obj, ok := o.(*object.Object); ok && obj.Namespace != nil {
		return object.NewTypeError("Cannot assign to read only property '%s' of object", name)
	}
	store, ok := o.(object.OwnPropertyStore)
	if !ok {
		// 无自有属性接口的类型 (Map/Set/Date 等): 尽力写落, 无法表达 Throw。
		o.SetProperty(name, val)
		return nil
	}
	if d, own := store.OwnDescriptor(name); own && !d.Deleted {
		if acc, isAcc := d.Value.(*object.Accessor); isAcc {
			if acc.Setter == nil || !object.IsCallable(acc.Setter) {
				return object.NewTypeError("Cannot set property '%s' which has only a getter", name)
			}
			object.CallFunction(acc.Setter, receiver, val)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
			return nil
		}
		if !d.Writable {
			return object.NewTypeError("Cannot assign to read only property '%s' of object", name)
		}
		nd := d
		nd.Value = val
		store.DefineOwn(name, nd)
		return nil
	}
	if outcome, errVal := assignProtoChainSetString(object.ProtoOf(o), name, val, receiver); outcome != 0 {
		return errVal
	}
	if !object.IsExtensible(o) {
		return object.NewTypeError("Cannot add property '%s', object is not extensible", name)
	}
	store.DefineOwn(name, object.DataProperty(val))
	return nil
}

func assignArraySetString(a *object.Array, name string, val, receiver object.Value) object.Value {
	if name == "length" {
		if a.NonWritableLength {
			return object.NewTypeError("Cannot assign to read only property 'length' of array")
		}
		a.SetProperty("length", val)
		return nil
	}
	if d, ok := a.PropDescs[name]; ok && !d.Deleted {
		if acc, isAcc := d.Value.(*object.Accessor); isAcc {
			if acc.Setter == nil || !object.IsCallable(acc.Setter) {
				return object.NewTypeError("Cannot set property '%s' which has only a getter", name)
			}
			object.CallFunction(acc.Setter, receiver, val)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
			return nil
		}
		if !d.Writable {
			return object.NewTypeError("Cannot assign to read only property '%s' of array", name)
		}
		nd := d
		nd.Value = val
		a.DefineOwn(name, nd)
		return nil
	}
	if object.IsArrayIndexKey(name) {
		idx, _ := strconv.Atoi(name)
		own := idx >= 0 && idx < len(a.Elements) && a.Elements[idx] != nil
		if !own {
			if a.NonExtensible {
				return object.NewTypeError("Cannot add property '%s', array is not extensible", name)
			}
			for len(a.Elements) <= idx {
				a.Elements = append(a.Elements, nil)
			}
		}
		a.Elements[idx] = val
		return nil
	}
	if a.ExtraProps != nil {
		if _, exists := a.ExtraProps[name]; exists {
			a.ExtraProps[name] = val
			return nil
		}
	}
	if outcome, errVal := assignProtoChainSetString(a.GetProto(), name, val, receiver); outcome != 0 {
		return errVal
	}
	if a.NonExtensible {
		return object.NewTypeError("Cannot add property '%s', array is not extensible", name)
	}
	if a.ExtraProps == nil {
		a.ExtraProps = make(map[string]object.Value)
	}
	if _, exists := a.ExtraProps[name]; !exists {
		a.RecordExtraKey(name)
	}
	a.ExtraProps[name] = val
	return nil
}

// sameProto 比较 [[Prototype]] 槽位 (nil 与 nil 算同值)。
func sameProto(a, b object.Value) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a == b
}

// ownKeysArg 解析 Object.keys/values/entries 的参数并返回键列表。
// 参数为 undefined/null 时抛 TypeError (规范要求)。
func ownKeysArg(args []object.Value, api string) ([]string, object.Value) {
	if len(args) == 0 {
		return nil, object.NewTypeError("%s: undefined cannot be converted to an object", api)
	}
	return ownKeys(args[0])
}

// proxyOwnKeysInvariant 实现 Proxy [[OwnPropertyKeys]] (10.5.8):
// trap 分发 + 规范不变式校验 (keys/names/symbols 的 proxy-invariant-* 族):
//   - trap 结果必须是数组, 元素必须是 string/symbol, 不得重复;
//   - target 每个"不可配置"的自有键 (字符串与符号) 都必须出现在 trap 结果里;
//   - target 不可扩展时, trap 结果必须与 target 自有键集合完全一致。
//
// 无 trap → 转发 target 的 OwnPropertyStore。
func proxyOwnKeysInvariant(p *object.Proxy) ([]object.Value, object.Value) {
	if p.IsRevoked {
		return nil, object.NewTypeError("Cannot perform 'ownKeys' on a proxy that has been revoked")
	}
	type keyInfo struct {
		val          object.Value
		configurable bool
	}
	targetKeys := map[string]keyInfo{}
	targetSyms := map[*object.Symbol]keyInfo{}
	// 规范 10.5.8 [[OwnPropertyKeys]] step 12-13: target 的键集合与可扩展性
	// 必须在 trap 执行**之后**采集 —— trap 自身可能改变 target (如 import defer
	// 延迟命名空间在 ownKeys trap 内触发求值并填充导出属性), trap 前采集会
	// 误判 "keys that do not match the non-extensible target"。
	collectTargetKeys := func() {
		for k := range targetKeys {
			delete(targetKeys, k)
		}
		for sym := range targetSyms {
			delete(targetSyms, sym)
		}
		var store object.OwnPropertyStore
		if s, ok := p.Target.(object.OwnPropertyStore); ok {
			store = s
		} else if wrapped, ok := toObjectValue(p.Target).(object.OwnPropertyStore); ok {
			store = wrapped
		}
		if store != nil {
			for _, k := range store.OwnKeys() {
				d, found := store.OwnDescriptor(k)
				targetKeys[k] = keyInfo{val: object.NewString(k), configurable: found && d.Configurable}
			}
		}
		if sp, ok := p.Target.(object.SymbolPropertyStore); ok {
			for _, sym := range sp.SymbolKeys() {
				d, found := sp.GetSymbolPropertyDescriptor(sym)
				targetSyms[sym] = keyInfo{val: sym, configurable: found && d.Configurable}
			}
		}
	}
	res, handled, errVal := proxyTrapDispatch(p, "ownKeys")
	if errVal != nil {
		return nil, errVal
	}
	if !handled {
		// target 仍是 proxy → 递归深入内层 ownKeys (trap-is-missing/
		// null/undefined-target-is-proxy 族)。
		if tp, isProxy := p.Target.(*object.Proxy); isProxy {
			return proxyOwnKeysInvariant(tp)
		}
		var out []object.Value
		var fwdStore object.OwnPropertyStore
		if store, ok := p.Target.(object.OwnPropertyStore); ok {
			fwdStore = store
		} else if wrapped, ok := toObjectValue(p.Target).(object.OwnPropertyStore); ok {
			fwdStore = wrapped
		}
		if fwdStore != nil {
			for _, k := range fwdStore.OwnKeys() {
				out = append(out, object.NewString(k))
			}
		}
		if sp, ok := p.Target.(object.SymbolPropertyStore); ok {
			for _, sym := range sp.SymbolKeys() {
				out = append(out, sym)
			}
		}
		if out == nil {
			out = []object.Value{}
		}
		return out, nil
	}
	collectTargetKeys()
	// CreateListFromArrayLike: trap 结果可以是任意对象 (不限于 Array),
	// 按 length + 0..length-1 索引读取 (proxy-keys 族: 类数组对象带 getter,
	// 读取顺序 length → 0 → 1 → ... 可观测)。
	var list []object.Value
	if arr, isArr := res.(*object.Array); isArr {
		list = arr.Elements
	} else {
		if !object.IsObjectValue(res) {
			return nil, object.NewTypeError("'ownKeys' trap must return an object")
		}
		lenVal, _ := res.GetProperty("length")
		if ev := callbackThrown(); ev != nil {
			return nil, ev
		}
		n := toLength(lenVal)
		if ev := callbackThrown(); ev != nil {
			return nil, ev
		}
		list = make([]object.Value, 0, n)
		for i := int64(0); i < n; i++ {
			el, _ := res.GetProperty(strconv.FormatInt(i, 10))
			if ev := callbackThrown(); ev != nil {
				return nil, ev
			}
			if el == nil {
				el = object.UndefinedSingleton
			}
			list = append(list, el)
		}
	}
	seen := map[string]bool{}
	seenSym := map[*object.Symbol]bool{}
	result := make([]object.Value, 0, len(list))
	for _, el := range list {
		switch k := el.(type) {
		case *object.String:
			if seen[k.Value] {
				return nil, object.NewTypeError("'ownKeys' trap returned duplicate entries")
			}
			seen[k.Value] = true
			result = append(result, k)
		case *object.Symbol:
			if seenSym[k] {
				return nil, object.NewTypeError("'ownKeys' trap returned duplicate entries")
			}
			seenSym[k] = true
			result = append(result, k)
		default:
			return nil, object.NewTypeError("'ownKeys' trap must return string or symbol entries")
		}
	}
	// 不变式 1: 不可配置 target 键必须出现。
	for _, info := range targetKeys {
		if !info.configurable {
			s := toStr(info.val)
			if !seen[s] {
				return nil, object.NewTypeError("'ownKeys' trap must include the non-configurable target key '%s'", s)
			}
		}
	}
	for _, info := range targetSyms {
		if !info.configurable && !seenSym[info.val.(*object.Symbol)] {
			return nil, object.NewTypeError("'ownKeys' trap must include the non-configurable target symbol key")
		}
	}
	// 不变式 2: target 不可扩展 → 结果与 target 键集合一致。
	if !object.IsExtensible(p.Target) {
		if len(result) != len(targetKeys)+len(targetSyms) {
			return nil, object.NewTypeError("'ownKeys' trap returned keys that do not match the non-extensible target")
		}
		for _, info := range targetKeys {
			if !seen[toStr(info.val)] {
				return nil, object.NewTypeError("'ownKeys' trap returned keys that do not match the non-extensible target")
			}
		}
		for _, info := range targetSyms {
			if !seenSym[info.val.(*object.Symbol)] {
				return nil, object.NewTypeError("'ownKeys' trap returned keys that do not match the non-extensible target")
			}
		}
	}
	return result, nil
}

// enumerableOwnProperties 实现 EnumerableOwnProperties (7.3.22):
// kind=1 返回值列表 (Object.values), kind=2 返回 [key, value] 对列表
// (Object.entries)。逐键调用 [[GetOwnProperty]] 后即时判定 enumerable,
// 因此枚举过程中 getter 增删/改写后续键可见 (values/entries getter-* 族);
// 取值走 [[Get]] 以触发访问器。
func enumerableOwnProperties(arg object.Value, kind int) object.Value {
	if arg == object.UndefinedSingleton || arg == object.NullSingleton {
		return object.NewTypeError("Cannot convert undefined or null to object")
	}
	result := []object.Value{}
	appendPair := func(key string, val object.Value) {
		if kind == 1 {
			result = append(result, val)
		} else {
			result = append(result, object.NewArray([]object.Value{object.NewString(key), val}))
		}
	}
	// Proxy: ownKeys trap → 逐键 gOPD trap 过滤 enumerable → get trap 取值。
	if p, ok := arg.(*object.Proxy); ok {
		keys, errVal := proxyOwnKeysInvariant(p)
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		for _, k := range keys {
			if _, isSym := k.(*object.Symbol); isSym {
				continue
			}
			d := proxyGetOwnPropertyDescriptor(p, k)
			if e, isErr := d.(*object.Error); isErr {
				return throwFromCtor(e)
			}
			if d == nil || d == object.UndefinedSingleton || !object.IsObjectValue(d) {
				continue
			}
			en := resDescBool(d, "enumerable")
			if thrown := callbackThrown(); thrown != nil {
				return throwFromCtor(thrown)
			}
			if !en {
				continue
			}
			val, gerr := assignGetValue(p, k)
			if gerr != nil {
				return throwFromCtor(gerr)
			}
			appendPair(toStr(k), val)
		}
		return object.NewArray(result)
	}
	v := arg
	if !object.IsObjectValue(v) {
		v = toObjectValue(v)
	}
	keys := []string{}
	if store, ok := v.(object.OwnPropertyStore); ok {
		keys = store.OwnKeys()
	}
	for _, k := range keys {
		desc, ok := ownDescriptorForObject(v, k)
		if !ok {
			continue
		}
		if e, isErr := desc.Value.(*object.Error); isErr && e.ForceThrow {
			return e
		}
		if !desc.Enumerable {
			continue
		}
		val, gerr := assignGetValueOrdinary(v, object.NewString(k), v)
		if gerr != nil {
			return throwFromCtor(gerr)
		}
		appendPair(k, val)
	}
	return object.NewArray(result)
}

// ownDescriptorForObject 取 v 的自有字符串键描述符 (仅 OwnPropertyStore)。
func ownDescriptorForObject(v object.Value, key string) (object.PropertyDescriptor, bool) {
	if store, ok := v.(object.OwnPropertyStore); ok {
		return store.OwnDescriptor(key)
	}
	return object.PropertyDescriptor{}, false
}

// ownKeys 返回值的自有可枚举键列表，顺序遵循 OrdinaryOwnPropertyKeys。
// 支持普通对象、数组、函数 (Closure/BuiltinFunction/BuiltinMethod) 与字符串
// (字符串按 UTF-16 码元索引展开)。
// 对象型一律优先走 OwnPropertyStore 统一接口 —— 与 defineProperty /
// getOwnPropertyDescriptor / hasOwnProperty 同一收口点, 不再按类型穷举。
// EnumerableOwnPropertyNames 返回值的自有可枚举字符串键 (规范
// EnumerableOwnPropertyNames(v, key)); 出错时返回第二个非 nil 的 JS 抛错值。
// 供 VM 的 Import Attributes 第二实参枚举使用。
func EnumerableOwnPropertyNames(v object.Value) ([]string, object.Value) {
	keys, errVal := ownKeys(v)
	if errVal != nil {
		if e, ok := errVal.(*object.Error); ok && e.Original != nil {
			return nil, e.Original
		}
	}
	return keys, errVal
}

func ownKeys(v object.Value) ([]string, object.Value) {
	switch v.(type) {
	case *object.Undefined, *object.Null:
		return nil, object.NewTypeError("Cannot convert undefined or null to object")
	case *object.String:
		// 规范: Object.keys("ab") === ["0", "1"]
		s := v.(*object.String)
		n := object.UTF16Len(s.Value)
		keys := make([]string, n)
		for i := 0; i < n; i++ {
			keys[i] = strconv.Itoa(i)
		}
		return keys, nil
	}
	// proxy: ownKeys trap 分发 + 不变式校验; Object.keys 语义是"自有键 ∩
	// 可枚举", 故经 [[GetOwnProperty]] (proxyGetOwnPropertyDescriptor)
	// 逐键过滤 (keys/proxy-non-enumerable-prop-invariant-* 族)。
	if p, ok := v.(*object.Proxy); ok {
		keys, errVal := proxyOwnKeysInvariant(p)
		if errVal != nil {
			return nil, errVal
		}
		var out []string
		for _, k := range keys {
			if _, isSym := k.(*object.Symbol); isSym {
				continue
			}
			descVal := proxyGetOwnPropertyDescriptor(p, k)
			if descVal == nil || descVal == object.UndefinedSingleton || !object.IsObjectValue(descVal) {
				continue
			}
			if resDescBool(descVal, "enumerable") {
				out = append(out, toStr(k))
			}
		}
		return out, nil
	}
	// 模块命名空间: 导出名都属于 [[OwnPropertyKeys]], 可枚举 = 全部导出名;
	// 未初始化绑定在 OwnPropertyKeys 层就要抛 ReferenceError
	// (Object.keys / values / entries 共用此入口)。
	if o, ok := v.(*object.Object); ok && o.Namespace != nil {
		names := o.Keys()
		if errV := o.NamespaceUninitError(names); errV != nil {
			return nil, errV
		}
		return names, nil
	}
	// 统一接口: 普通对象 / 数组 / 函数类 / globalThis 都实现 OwnPropertyStore。
	if store, ok := v.(object.OwnPropertyStore); ok {
		return store.EnumerableOwnKeys(), nil
	}
	return nil, nil
}

// getOwnProperty 取值的自有属性，未找到时返回 undefined。
// 只查自有 (不沿原型链): 数组的索引/length/defineProperty 描述符、
// globalThis 的非词法绑定、函数的 Props/描述符、字符串的码元索引。
func getOwnProperty(v object.Value, key string) (object.Value, bool) {
	switch val := v.(type) {
	case *object.GlobalObject:
		if _, ok := val.OwnDescriptor(key); !ok {
			return object.UndefinedSingleton, false
		}
		got, found := val.GetProperty(key)
		if !found || got == nil {
			return object.UndefinedSingleton, true
		}
		return got, true
	case *object.Object:
		if val.Namespace != nil {
			v2, found, uninit := val.Namespace.NamespaceLookup(key)
			if !found {
				return object.UndefinedSingleton, false
			}
			if uninit {
				return object.NamespaceReferenceError(key), true
			}
			if v2 == nil {
				return object.UndefinedSingleton, true
			}
			return v2, true
		}
		if desc, ok := val.Properties[key]; ok {
			if desc.Value == nil {
				return object.UndefinedSingleton, true
			}
			return desc.Value, true
		}
		return object.UndefinedSingleton, false
	case *object.Array:
		// defineProperty 定义过的描述符优先: 访问器调 getter,
		// 数据属性取描述符值 (此时 Elements 同步占位, 不能直接读)。
		if d, ok := val.PropDescs[key]; ok {
			if acc, isAcc := d.Value.(*object.Accessor); isAcc {
				if acc.Getter != nil && object.IsCallable(acc.Getter) {
					return object.CallFunction(acc.Getter, val), true
				}
				return object.UndefinedSingleton, true
			}
			if d.Value == nil {
				return object.UndefinedSingleton, true
			}
			return d.Value, true
		}
		if i, err := strconv.Atoi(key); err == nil && i >= 0 && i < len(val.Elements) {
			if e := val.Elements[i]; e != nil {
				return e, true
			}
			return object.UndefinedSingleton, true
		}
		return object.UndefinedSingleton, false
	case *object.String:
		if i, err := strconv.Atoi(key); err == nil {
			if ch, ok := object.CharAtUTF16(val.Value, i); ok {
				return object.NewString(ch), true
			}
		}
		return object.UndefinedSingleton, false
	}
	// 函数类 (Closure/BuiltinFunction/BuiltinMethod): 有自有描述符即取值,
	// 访问器描述符调 getter。取不到按未找到处理 (不暴露 undefined 自有)。
	if store, ok := v.(object.OwnPropertyStore); ok {
		if _, has := store.OwnDescriptor(key); has {
			got, found := v.(interface {
				GetProperty(string) (object.Value, bool)
			}).GetProperty(key)
			if !found || got == nil {
				return object.UndefinedSingleton, true
			}
			return got, true
		}
	}
	return object.UndefinedSingleton, false
}

// toStringViaPrimitive 对对象做规范的 ToPrimitive(string hint) → ToString:
// 先 toString 后 valueOf, 钩子抛错原样传播, 结果为 Symbol 抛 TypeError。
func toStringViaPrimitive(v object.Value) (string, object.Value) {
	for _, m := range []string{"toString", "valueOf"} {
		fn, ok := v.GetProperty(m)
		if thr := callbackThrown(); thr != nil {
			return "", thr
		}
		if !ok || !object.IsCallable(fn) {
			continue
		}
		r := object.CallFunction(fn, v)
		if t := callbackThrown(); t != nil {
			return "", t
		}
		if r != nil && !isObjectLikeValue(r) {
			if _, isSym := r.(*object.Symbol); isSym {
				return "", object.NewTypeError("Cannot convert a Symbol value to a string")
			}
			return object.ToString(r), nil
		}
	}
	return "", object.NewTypeError("Cannot convert object to primitive value")
}

// isObjectLikeValue 判定值是否为规范意义上的对象 (包装对象/内建对象/函数不在
// 原始值六类之列)。
func isObjectLikeValue(v object.Value) bool {
	if v == nil {
		return false
	}
	return object.IsObjectLike(v)
}

// ===== 错误构造器公共辅助 =====

// throwFromCtor 把回调桥/内部转换上报的异常以"抛出信号"返回给 VM。
// Error 一族构造器带 ReturnIsValue=true (返回的 *Error 是构造结果),
// 因此抛出信号必须打 ForceThrow 标记才会被 vm.throwIfError 识别为异常;
// 非 *Error 的原始抛值包一层 Error 并挂 Original, VM 抛出时还原身份。
func throwFromCtor(ev object.Value) object.Value {
	if ev == nil {
		return object.UndefinedSingleton
	}
	if e, ok := ev.(*object.Error); ok {
		e.ForceThrow = true
		return e
	}
	w := object.NewErrorWithName("Error", object.ToString(ev))
	w.Original = ev
	w.ForceThrow = true
	return w
}

// throwSignal 给 *Error 打 ForceThrow 标记 (供 ReturnIsValue 的"可返回对象"
// 内建把真正的异常与合法返回的 Error 值区分开); 非 Error 原样返回。
func throwSignal(v object.Value) object.Value {
	if e, ok := v.(*object.Error); ok {
		e.ForceThrow = true
	}
	return v
}

// errorValueToString 实现规范 ToString (错误构造器 message 参数用):
// Symbol 抛 TypeError; 对象先 ToPrimitive(string 提示) (@@toPrimitive 优先,
// 其次 toString → valueOf, 结果必须是原始值), 钩子异常原样传播。
func errorValueToString(v object.Value) (string, object.Value) {
	if v == nil {
		return "undefined", nil
	}
	u := object.UnwrapPrimitive(v)
	if w, ok := u.(*object.PrimitiveObject); ok {
		if _, isSym := w.Primitive.(*object.Symbol); isSym {
			return "", object.NewTypeError("Cannot convert a Symbol value to a string")
		}
	}
	if _, isSym := u.(*object.Symbol); isSym {
		return "", object.NewTypeError("Cannot convert a Symbol value to a string")
	}
	if !isObjectLikeValue(u) {
		return object.ToString(u), nil
	}
	prim, errV := errorToPrimitiveString(v)
	if errV != nil {
		return "", errV
	}
	if _, isSym := prim.(*object.Symbol); isSym {
		return "", object.NewTypeError("Cannot convert a Symbol value to a string")
	}
	return object.ToString(prim), nil
}

// errorToPrimitiveString 实现 ToPrimitive(v, string):
// @@toPrimitive 优先, 其次 OrdinaryToPrimitive 的 toString → valueOf。
func errorToPrimitiveString(v object.Value) (object.Value, object.Value) {
	if sym := object.GetGlobalSymbol("Symbol.toPrimitive"); sym != nil {
		m, errV := getMethodViaSymbol(v, sym)
		if errV != nil {
			return nil, errV
		}
		if m != nil {
			r := object.CallFunction(m, v, object.NewString("string"))
			if thr := callbackThrown(); thr != nil {
				return nil, thr
			}
			if r == nil || isObjectLikeValue(r) {
				return nil, object.NewTypeError("Cannot convert object to primitive value")
			}
			return r, nil
		}
	}
	for _, name := range []string{"toString", "valueOf"} {
		fn, ok := v.GetProperty(name)
		if thr := callbackThrown(); thr != nil {
			return nil, thr
		}
		if !ok || !object.IsCallable(fn) {
			continue
		}
		r := object.CallFunction(fn, v)
		if thr := callbackThrown(); thr != nil {
			return nil, thr
		}
		if r != nil && !isObjectLikeValue(r) {
			return r, nil
		}
	}
	return nil, object.NewTypeError("Cannot convert object to primitive value")
}

// errorGetProperty 读取 v 的属性并捕获回调桥异常 (含 Proxy get trap / getter 抛错)。
func errorGetProperty(v object.Value, name string) (object.Value, object.Value) {
	if v == nil {
		return object.UndefinedSingleton, nil
	}
	val, found := v.GetProperty(name)
	if thr := callbackThrown(); thr != nil {
		return nil, thr
	}
	if !found || val == nil {
		return object.UndefinedSingleton, nil
	}
	return val, nil
}

// errorProxyTrap 是 proxyTrapDispatch 的错误安全版本: 通过 callbackThrown 消费
// 回调桥双槽 (不残留 callbackError), 并把 trap 抛出的非 Error 值包成带 Original
// 的 *Error (VM 抛出时还原原始抛值身份)。
func errorProxyTrap(v object.Value, trapName string, args ...object.Value) (object.Value, bool, object.Value) {
	for {
		p, ok := v.(*object.Proxy)
		if !ok {
			return nil, false, nil
		}
		if p.IsRevoked {
			return nil, true, object.NewTypeError("Cannot perform '%s' on a proxy that has been revoked", trapName)
		}
		trap, present := object.GetProxyTrapMethod(p.Handler, trapName)
		if !present {
			if tp, isP := p.Target.(*object.Proxy); isP {
				v = tp
				continue
			}
			return nil, false, nil
		}
		if !object.IsCallable(trap) {
			return nil, true, object.NewTypeError("'%s' trap must be callable", trapName)
		}
		trapArgs := make([]object.Value, 0, len(args)+1)
		trapArgs = append(trapArgs, p.Target)
		trapArgs = append(trapArgs, args...)
		res := object.CallFunction(trap, p.Handler, trapArgs...)
		if thr := callbackThrown(); thr != nil {
			return nil, true, thr
		}
		return res, true, nil
	}
}

// errorHasProperty 实现规范 HasProperty (OrdinaryHasProperty + Proxy has trap),
// 不触发 getter (InstallErrorCause 用)。
func errorHasProperty(v object.Value, name string) (bool, object.Value) {
	for {
		if v == nil {
			return false, nil
		}
		if p, ok := v.(*object.Proxy); ok {
			res, handled, errV := errorProxyTrap(p, "has", object.NewString(name))
			if errV != nil {
				return false, errV
			}
			if handled {
				return res != nil && object.IsTruthyValue(res), nil
			}
			v = p.Target
			continue
		}
		if st, ok := v.(object.OwnPropertyStore); ok {
			if st.HasOwn(name) {
				return true, nil
			}
		}
		var next object.Value
		if gp, ok := v.(interface{ GetProto() object.Value }); ok {
			next = gp.GetProto()
		} else {
			next = object.ProtoOf(v)
		}
		if next == nil || next == object.NullSingleton || next == object.UndefinedSingleton {
			return false, nil
		}
		v = next
	}
}

// installErrorCause 实现 InstallErrorCause (20.5.8.1):
// options 为对象且 HasProperty(options, "cause") 为真时, 取 cause 并定义
// 非枚举自有数据属性 cause。返回非 nil 表示应抛出的错误值。
func installErrorCause(e *object.Error, options object.Value) object.Value {
	if options == nil || options == object.UndefinedSingleton || !isObjectLikeValue(options) {
		return nil
	}
	has, errV := errorHasProperty(options, "cause")
	if errV != nil {
		return errV
	}
	if !has {
		return nil
	}
	cause, errV := errorGetProperty(options, "cause")
	if errV != nil {
		return errV
	}
	e.DefineOwn("cause", object.BuiltinProperty(cause))
	return nil
}

// errorProxyGetOwnPropertyDescriptor 实现 Proxy [[GetOwnProperty]] 的
// "原样返回 trap 结果" 版本 (供 stack setter 观测 gOPD trap; 与标准不变式
// 校验版的区别是返回原始描述符对象而非 describeProperty 重建)。
// 返回 (descriptor-or-undefined, errVal)。
func errorProxyGetOwnPropertyDescriptor(p *object.Proxy, name string) (object.Value, object.Value) {
	res, handled, errVal := errorProxyTrap(p, "getOwnPropertyDescriptor", object.NewString(name))
	if errVal != nil {
		return nil, errVal
	}
	if handled {
		if res == nil || res == object.UndefinedSingleton || res == object.NullSingleton {
			return object.UndefinedSingleton, nil
		}
		if !isObjectLikeValue(res) {
			return nil, object.NewTypeError("'getOwnPropertyDescriptor' trap must return an Object or undefined")
		}
		return res, nil
	}
	t := innermostTargetOf(p)
	var store object.OwnPropertyStore
	if st, ok := t.(object.OwnPropertyStore); ok {
		store = st
	} else if wrapped, ok := toObjectValue(t).(object.OwnPropertyStore); ok {
		store = wrapped
	}
	if store != nil {
		if d, found := store.OwnDescriptor(name); found {
			return describeProperty(d), nil
		}
	}
	return object.UndefinedSingleton, nil
}

// errorProxySetFallback 处理 Proxy 无 set trap 时 [[Set]] 转发到 target 的
// 普通路径 (receiver 仍是 proxy)。
func errorProxySetFallback(tgt object.Value, name string, val, receiver object.Value) object.Value {
	if tgt == nil {
		return object.NewTypeError("Cannot set property '%s' of proxy target", name)
	}
	st, ok := tgt.(object.OwnPropertyStore)
	if !ok {
		return object.NewTypeError("Cannot set property '%s'", name)
	}
	if desc, exists := st.OwnDescriptor(name); exists {
		if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
			if acc.Setter != nil && object.IsCallable(acc.Setter) {
				object.CallFunction(acc.Setter, receiver, val)
				if thr := callbackThrown(); thr != nil {
					return thr
				}
				return object.UndefinedSingleton
			}
			return object.NewTypeError("Cannot set property '%s' which has only a getter", name)
		}
		if !desc.Writable {
			return object.NewTypeError("Cannot assign to read only property '%s'", name)
		}
		desc.Value = val
		st.DefineOwn(name, desc)
		return object.UndefinedSingleton
	}
	if !object.IsExtensible(tgt) {
		return object.NewTypeError("Cannot define property '%s': object is not extensible", name)
	}
	st.DefineOwn(name, object.DataProperty(val))
	return object.UndefinedSingleton
}

// errorNewTargetProto 实现 GetPrototypeFromConstructor:
// 读 newTarget.prototype, 非对象时按 GetFunctionRealm(newTarget) 取该 realm
// 的 intrinsicDefaultProto (闭包经 Env 取构造器; Proxy 解包到 target);
// 都不可得时回落 defaultProto (当前 realm 装配好的原型)。
// 返回 (proto, errVal)。
func errorNewTargetProto(nt object.Value, ctorName string, defaultProto object.Value) (object.Value, object.Value) {
	if nt == nil || nt == object.UndefinedSingleton || nt == object.NullSingleton {
		return defaultProto, nil
	}
	pv, found := nt.GetProperty("prototype")
	if thr := callbackThrown(); thr != nil {
		return nil, thr
	}
	if found && isObjectLikeValue(pv) {
		return pv, nil
	}
	// GetFunctionRealm 回落
	cur := nt
	for cur != nil {
		if p, isProxy := cur.(*object.Proxy); isProxy {
			if p.Target == nil {
				break
			}
			cur = p.Target
			continue
		}
		if c, isClosure := cur.(*object.Closure); isClosure && c.Env != nil {
			// 规范的 intrinsicDefaultProto 随构造器而异 (%MapPrototype% /
			// %SetPrototype% / %WeakMapPrototype% / %WeakSetPrototype%)，
			// 先按 ctorName 取该 realm 的同名构造器；取不到再回落 Object
			// (闭包构造器的缺省原型是 %Object.prototype%)。
			for _, name := range []string{ctorName, "Object"} {
				cv, ok := c.Env.Get(name)
				if !ok || cv == nil {
					continue
				}
				p, found2 := cv.GetProperty("prototype")
				if thr := callbackThrown(); thr != nil {
					return nil, thr
				}
				if found2 && isObjectLikeValue(p) {
					return p, nil
				}
			}
		}
		break
	}
	return defaultProto, nil
}

// iterableToList 实现规范 IterableToList (7.4.3) + GetIterator/IteratorStepValue:
// GetMethod(errors, @@iterator) 缺失/不可调用 → TypeError; 调用结果非对象 →
// TypeError; next 非可调用 → TypeError; IteratorResult 非对象 → TypeError;
// 任一突发完成原样传播。
func iterableToList(v object.Value) ([]object.Value, object.Value) {
	// 字符串原始值: 规范经 String.prototype[@@iterator] 按码点迭代
	if s, ok := v.(*object.String); ok {
		var out []object.Value
		for _, r := range s.Value {
			out = append(out, object.NewString(string(r)))
		}
		return out, nil
	}
	sym := object.GetGlobalSymbol("Symbol.iterator")
	var method object.Value
	if sym != nil {
		m, errV := getMethodViaSymbol(v, sym)
		if errV != nil {
			return nil, errV
		}
		method = m
	}
	if method == nil {
		return nil, object.NewTypeError("AggregateError: argument is not iterable")
	}
	iter := object.CallFunction(method, v)
	if thr := callbackThrown(); thr != nil {
		return nil, thr
	}
	if iter == nil || !isObjectLikeValue(iter) {
		return nil, object.NewTypeError("AggregateError: iterator is not an object")
	}
	nextFn, errV := errorGetProperty(iter, "next")
	if errV != nil {
		return nil, errV
	}
	if nextFn == nil || !object.IsCallable(nextFn) {
		return nil, object.NewTypeError("AggregateError: iterator next is not a function")
	}
	var list []object.Value
	for {
		res := object.CallFunction(nextFn, iter)
		if thr := callbackThrown(); thr != nil {
			return nil, thr
		}
		if res == nil || !isObjectLikeValue(res) {
			return nil, object.NewTypeError("AggregateError: iterator result is not an object")
		}
		doneV, errV := errorGetProperty(res, "done")
		if errV != nil {
			return nil, errV
		}
		if doneV != nil && object.IsTruthyValue(doneV) {
			break
		}
		valV, errV := errorGetProperty(res, "value")
		if errV != nil {
			return nil, errV
		}
		if valV == nil {
			valV = object.UndefinedSingleton
		}
		list = append(list, valV)
	}
	return list, nil
}

// stdlibErrorProto 是 Error.prototype 对象, 供后置装配的错误子类型
// (AggregateError) 挂原型链 (setupErrorTypes 先于 setupEvalAndMisc 执行)。
var stdlibErrorProto *object.Object

// setupErrorTypes 设置 Error / NativeErrors / SuppressedError 构造器、
// Error.prototype 家族 (含 ES2026 Error.prototype.stack 访问器) 到全局环境。
func setupErrorTypes(env *runtime.Environment, reg *object.RealmRegistry) {
	// 每 realm 的错误原型 (构造器闭包在装配完成后才被调用, 变量先声明后赋值)
	var errorProto *object.Object
	nativeProtos := map[string]*object.Object{}

	// realmErrorFor 创建属于本 realm 的错误 (原型取自本 realm 的同名构造器)。
	// Error.prototype.stack 访问器属于各自的 realm, 跨 realm 调用时抛出的
	// TypeError 必须是访问器所属 realm 的类型 (setter-cross-realm)。
	realmErrorFor := func(name, msg string) object.Value {
		e := object.NewErrorWithName(name, msg)
		if cv, ok := env.Get(name); ok && cv != nil {
			if pv, ok2 := cv.GetProperty("prototype"); ok2 && object.IsObjectLike(pv) {
				e.Proto = pv
			}
		}
		return e
	}

	// makeErrorCtor 构造 (message[, options]) 形态的标准错误构造器:
	//   - message 非 undefined → ToString → 非枚举自有 message 数据属性;
	//   - InstallErrorCause(options) → 非枚举自有 cause;
	//   - new.target 原型解析 (跨 realm / 自定义 newTarget / super())。
	makeErrorCtor := func(name string, defaultProto func() object.Value) *object.BuiltinFunction {
		f := object.NewBuiltin(name, func(args ...object.Value) object.Value {
			e := &object.Error{Name: name}
			if len(args) > 0 && args[0] != nil && args[0] != object.UndefinedSingleton {
				msg, errV := errorValueToString(args[0])
				if errV != nil {
					return throwFromCtor(errV)
				}
				e.Message = msg
				e.DefineOwn("message", object.BuiltinProperty(object.NewString(msg)))
			}
			if len(args) > 1 && args[1] != nil && args[1] != object.UndefinedSingleton {
				if errV := installErrorCause(e, args[1]); errV != nil {
					return throwFromCtor(errV)
				}
			}
			proto := defaultProto()
			if nt := object.PendingConstructTarget(); nt != nil && nt != object.UndefinedSingleton {
				p, errV := errorNewTargetProto(nt, name, proto)
				if errV != nil {
					return throwFromCtor(errV)
				}
				proto = p
			}
			e.Proto = proto
			return e
		})
		f.ReturnIsValue = true
		f.SetFunctionLength(1)
		object.RegisterErrorConstructor(name, f)
		return f
	}

	// Error
	errCtor := makeErrorCtor("Error", func() object.Value { return errorProto })
	env.Declare("Error", errCtor, false)
	// Error.isError(arg) (ES2025): 品牌校验 —— 实际是 *Error 才为 true。
	errCtor.SetProperty("isError", object.NewBuiltin("isError", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.FalseSingleton
		}
		_, ok := args[0].(*object.Error)
		return object.NewBoolean(ok)
	}))

	// NativeErrors + SuppressedError 构造器
	nativeNames := []string{"TypeError", "RangeError", "ReferenceError", "SyntaxError", "URIError", "SuppressedError", "EvalError"}
	for _, n := range nativeNames {
		name := n
		var f *object.BuiltinFunction
		if name == "SuppressedError" {
			// SuppressedError(error, suppressed, message) (length 3):
			// message 非 undefined → ToString; error/suppressed/message 均非枚举数据属性。
			f = object.NewBuiltin(name, func(args ...object.Value) object.Value {
				e := &object.Error{Name: "SuppressedError"}
				var errV object.Value = object.UndefinedSingleton
				var supV object.Value = object.UndefinedSingleton
				if len(args) > 0 && args[0] != nil {
					errV = args[0]
				}
				if len(args) > 1 && args[1] != nil {
					supV = args[1]
				}
				// 规范 20.5.7.1.1 步骤 3-5: 先序列化 message 并定义自有
				// message, 再定义 error / suppressed —— 属性顺序是
				// message → error → suppressed (order-of-args-evaluation)。
				if len(args) > 2 && args[2] != nil && args[2] != object.UndefinedSingleton {
					msg, msgErr := errorValueToString(args[2])
					if msgErr != nil {
						return throwFromCtor(msgErr)
					}
					e.Message = msg
					e.DefineOwn("message", object.BuiltinProperty(object.NewString(msg)))
				}
				e.DefineOwn("error", object.BuiltinProperty(errV))
				e.DefineOwn("suppressed", object.BuiltinProperty(supV))
				proto := object.Value(nativeProtos[name])
				if nt := object.PendingConstructTarget(); nt != nil && nt != object.UndefinedSingleton {
					p, errV2 := errorNewTargetProto(nt, name, proto)
					if errV2 != nil {
						return throwFromCtor(errV2)
					}
					proto = p
				}
				e.Proto = proto
				return e
			})
			f.ReturnIsValue = true
			f.SetFunctionLength(3)
			object.RegisterErrorConstructor(name, f)
		} else {
			f = makeErrorCtor(name, func() object.Value { return nativeProtos[name] })
		}
		env.Declare(name, f, false)
	}

	// ===== Error.prototype 原型链 (规范 19.5.3, rFXXbq batch26) =====
	// 每个错误构造器挂一个普通对象作 prototype: name (各型专名) /
	// message ("") / constructor 回引 / toString; NativeError.prototype
	// 的 [[Prototype]] 是 Error.prototype, Error.prototype 的是
	// Object.prototype。
	op := object.GetObjectPrototype()
	errorProto = object.NewObject()
	errorProto.Proto = op
	errorProto.SetBuiltinProperty("name", object.NewString("Error"))
	errorProto.SetBuiltinProperty("message", object.NewString(""))
	errorProto.SetBuiltinProperty("toString", object.NewBuiltinMethod("toString", func(this object.Value, args ...object.Value) object.Value {
		// 规范 Error.prototype.toString 第 1 步: O 不是对象抛 TypeError
		// (invalid-receiver 族: undefined/null/number/string/Symbol)。
		if !isObjectLikeValue(this) {
			return object.NewTypeError("Function.prototype.toString: 'this' is not an Object")
		}
		name := "Error"
		if n, ok := this.GetProperty("name"); ok && n != object.UndefinedSingleton && n != nil {
			if thrown := object.TakeThrownValue(); thrown != object.UndefinedSingleton {
				return thrown // getter 抛错原样传播 (tostring-message-throws-*)
			}
			name = toStr(n)
		}
		msg := ""
		if mv, ok := this.GetProperty("message"); ok && mv != object.UndefinedSingleton && mv != nil {
			if thrown := object.TakeThrownValue(); thrown != object.UndefinedSingleton {
				return thrown // getter 抛错原样传播
			}
			if _, isSym := mv.(*object.Symbol); isSym {
				// ToString(Symbol) 是 TypeError (tostring-message-throws-symbol)
				return object.NewTypeError("Cannot convert a Symbol value to a string")
			}
			if obj, isObj := mv.(*object.Object); isObj {
				// 对象 message: ToString 先走 ToPrimitive(string hint),
				// 钩子抛错原样传播 (tostring-message-throws-toprimitive)
				s, errV := toStringViaPrimitive(obj)
				if errV != nil {
					return errV
				}
				msg = s
			} else {
				msg = toStr(mv)
			}
		}
		// 规范: name 为空串 → 直接返回 msg; msg 为空串 → 返回 name
		if name == "" {
			return object.NewString(msg)
		}
		if msg == "" {
			return object.NewString(name)
		}
		return object.NewString(name + ": " + msg)
	}))

	// ===== ES2026 Error.prototype.stack 访问器 (sec-get-error.prototype.stack /
	// sec-set-error.prototype.stack) =====
	// getter: this 非对象 → TypeError; this 无 [[ErrorData]] → undefined;
	// 仅 *object.Error 实例返回实现定义的栈字符串。
	getStack := object.NewBuiltinMethod("get stack", func(this object.Value, args ...object.Value) object.Value {
		if this == nil || !isObjectLikeValue(this) {
			return realmErrorFor("TypeError", "Error.prototype.stack getter called on non-object")
		}
		e, ok := this.(*object.Error)
		if !ok {
			return object.UndefinedSingleton
		}
		return object.NewString(e.Inspect())
	})
	getStack.SetFunctionLength(0)

	// setter: 实现 SetterThatIgnoresPrototypeProperties(this, %Error.prototype%,
	// "stack", v):
	//   this 非对象 / v 非 String → TypeError;
	//   this === %Error.prototype% → TypeError;
	//   desc = this.[[GetOwnProperty]]("stack"):
	//     undefined → CreateDataPropertyOrThrow(this, "stack", {w:true,e:true,c:true});
	//     否则 → Set(this, "stack", v, true) (非可写/无 setter 抛 TypeError)。
	// Proxy receiver 的 gOPD / defineProperty / set 均经对应 trap 观测。
	setStack := object.NewBuiltinMethod("set stack", func(this object.Value, args ...object.Value) object.Value {
		if this == nil || !isObjectLikeValue(this) {
			return realmErrorFor("TypeError", "Error.prototype.stack setter called on non-object")
		}
		var v object.Value = object.UndefinedSingleton
		if len(args) > 0 && args[0] != nil {
			v = args[0]
		}
		strVal, isStr := v.(*object.String)
		if !isStr {
			return realmErrorFor("TypeError", "Error.prototype.stack setter requires a String value")
		}
		if this == object.Value(errorProto) {
			return realmErrorFor("TypeError", "Cannot set property stack of Error.prototype")
		}
		val := object.NewString(strVal.Value)

		if p, isProxy := this.(*object.Proxy); isProxy {
			descVal, errV := errorProxyGetOwnPropertyDescriptor(p, "stack")
			if errV != nil {
				return errV
			}
			if descVal == nil || descVal == object.UndefinedSingleton {
				// CreateDataPropertyOrThrow → [[DefineOwnProperty]] (defineProperty trap)
				descObj := object.NewPlainObject()
				descObj.SetProperty("value", val)
				descObj.SetProperty("writable", object.TrueSingleton)
				descObj.SetProperty("enumerable", object.TrueSingleton)
				descObj.SetProperty("configurable", object.TrueSingleton)
				res, handled, errTrap := errorProxyTrap(p, "defineProperty", object.NewString("stack"), descObj)
				if errTrap != nil {
					return errTrap
				}
				if handled {
					if res == nil || !object.IsTruthyValue(res) {
						return realmErrorFor("TypeError", "'defineProperty' trap returned false")
					}
					return object.UndefinedSingleton
				}
				tgt := innermostTargetOf(p)
				if !object.IsExtensible(tgt) {
					return realmErrorFor("TypeError", "Cannot define property stack: object is not extensible")
				}
				if st, ok := tgt.(object.OwnPropertyStore); ok {
					if !st.DefineOwn("stack", object.DataProperty(val)) {
						return realmErrorFor("TypeError", "Cannot define property stack")
					}
				}
				return object.UndefinedSingleton
			}
			// 已有自有描述符 → Set(this, "stack", v, true) (set trap)
			res, handled, errTrap := errorProxyTrap(p, "set", object.NewString("stack"), val, this)
			if errTrap != nil {
				return errTrap
			}
			if handled {
				if res == nil || !object.IsTruthyValue(res) {
					return realmErrorFor("TypeError", "'set' trap returned false")
				}
				return object.UndefinedSingleton
			}
			return errorProxySetFallback(innermostTargetOf(p), "stack", val, this)
		}

		store, ok := this.(object.OwnPropertyStore)
		if !ok {
			// 无自有属性存储槽的内建对象 (Map/Date/...): 无自有 stack,
			// 直接按 CreateDataProperty 语义赋值。
			if !object.IsExtensible(this) {
				return realmErrorFor("TypeError", "Cannot define property stack: object is not extensible")
			}
			this.SetProperty("stack", val)
			if thr := callbackThrown(); thr != nil {
				return thr
			}
			return object.UndefinedSingleton
		}
		desc, exists := store.OwnDescriptor("stack")
		if !exists {
			if !object.IsExtensible(this) {
				return realmErrorFor("TypeError", "Cannot define property stack: object is not extensible")
			}
			if !store.DefineOwn("stack", object.DataProperty(val)) {
				return realmErrorFor("TypeError", "Cannot define property stack")
			}
			return object.UndefinedSingleton
		}
		// 已有自有描述符 → Set(this, "stack", v, true)
		if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
			if acc.Setter != nil && object.IsCallable(acc.Setter) {
				object.CallFunction(acc.Setter, this, val)
				if thr := callbackThrown(); thr != nil {
					return thr
				}
				return object.UndefinedSingleton
			}
			return realmErrorFor("TypeError", "Cannot set property 'stack' which has only a getter")
		}
		if !desc.Writable {
			return realmErrorFor("TypeError", "Cannot assign to read only property 'stack'")
		}
		desc.Value = val
		store.DefineOwn("stack", desc)
		return object.UndefinedSingleton
	})
	setStack.SetFunctionLength(1)

	errorProto.DefineNonEnumerableAccessor("stack", getStack, setStack)

	attachPrototype(env, "Error", errorProto)
	setRealmStdlibErrorProto(reg, errorProto)
	if reg != nil {
		reg.SetNativeErrorProto("Error", errorProto)
	}

	for _, n := range nativeNames {
		np := object.NewObject()
		np.Proto = errorProto
		np.SetBuiltinProperty("name", object.NewString(n))
		np.SetBuiltinProperty("message", object.NewString(""))
		if tv, ok := errorProto.GetProperty("toString"); ok {
			np.SetBuiltinProperty("toString", tv)
		}
		nativeProtos[n] = np
		if reg != nil {
			reg.SetNativeErrorProto(n, np)
		}
		attachPrototype(env, n, np)
		// 规范 19.5.6.2: NativeError 构造器自身的 [[Prototype]] 是 %Error%
		// (不是 %Function.prototype%)。此前回落默认 Function.prototype,
		// NativeErrors/*/proto.js 与 15.2.3.2-2-12..17 一族直接断言
		// Object.getPrototypeOf(TypeError) === Error, 全数失败 (B8 rm4Zcc)。
		if errCtor, ok := env.Get("Error"); ok {
			if eb, isB := errCtor.(*object.BuiltinFunction); isB {
				if cv, ok2 := env.Get(n); ok2 {
					if cb, isB2 := cv.(*object.BuiltinFunction); isB2 {
						cb.FuncPrototype = eb
					}
				}
			}
		}
	}
}

// newParseIntBuiltin 构造 parseInt 内建函数。
// 全局 parseInt 与 Number.parseInt 共用同一份实现，避免两处语义漂移。
func newParseIntBuiltin() *object.BuiltinFunction {
	return object.NewBuiltin("parseInt", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewNumber(math.NaN())
		}
		radix := 0 // 0 表示调用方未指定基数
		if len(args) > 1 {
			radix = int(toInt(args[1]))
		}
		result, ok := parseIntString(toStr(args[0]), radix)
		if !ok {
			return object.NewNumber(math.NaN())
		}
		return object.NewNumber(float64(result))
	})
}

// newParseFloatBuiltin 构造 parseFloat 内建函数。
// 全局 parseFloat 与 Number.parseFloat 共用同一份实现。
func newParseFloatBuiltin() *object.BuiltinFunction {
	return object.NewBuiltin("parseFloat", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewNumber(math.NaN())
		}
		f, ok := parseFloatString(toStr(args[0]))
		if !ok {
			return object.NewNumber(math.NaN())
		}
		return object.NewNumber(f)
	})
}

// setupNumberFunctions 设置全局数字相关函数。
func setupNumberFunctions(env *runtime.Environment) {
	// 规范 sec-number.parseint/parsefloat: Number.parseInt / Number.parseFloat
	// 与全局 parseInt / parseFloat 是**同一函数对象**。此前两处各自 new,
	// Number/parseInt.js 与 Number/parseFloat.js 断言 === 失败 (B8 rm4Zcc)。
	globalParseInt := newParseIntBuiltin()
	globalParseFloat := newParseFloatBuiltin()
	env.Declare("parseInt", globalParseInt, false)
	env.Declare("parseFloat", globalParseFloat, false)
	if nv, ok := env.Get("Number"); ok {
		nv.SetProperty("parseInt", globalParseInt)
		nv.SetProperty("parseFloat", globalParseFloat)
	}

	env.Declare("isNaN", object.NewBuiltin("isNaN", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewBoolean(true)
		}
		v, errVal := globalToNumber(args[0])
		if errVal != nil {
			return errVal
		}
		return object.NewBoolean(v != v)
	}), false)

	env.Declare("isFinite", object.NewBuiltin("isFinite", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewBoolean(false)
		}
		v, errVal := globalToNumber(args[0])
		if errVal != nil {
			return errVal
		}
		// NaN 与 ±Infinity 都不是有限数
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return object.NewBoolean(false)
		}
		return object.NewBoolean(true)
	}), false)
}

// setupGlobalFunctions 设置全局函数。
//
// 这里是 String / Number / Boolean 三个构造器的**唯一注册点**。
// 过去 stdlib.go 会先用 setupStringGlobal/setupNumberGlobal/setupBooleanGlobal
// 注册一次，这里再注册一次，而 Environment.Declare 是覆盖写，导致前者的
// primitiveWrapperForNewTarget 让 Boolean/Number/String 构造器满足
// ES2024 §20.3.1.1 / §21.1.1.1 / §22.1.1.1: 作为函数调用返回原语，
// 作为构造器调用（含派生类 super()）必须返回包装对象，其 [[Prototype]]
// 取 GetPrototypeFromConstructor(new.target)。此前三个构造器一律返回原语，
// 于是 `new Boolean(false).valueOf()` 与 `class C extends Boolean{}` 的
// 派生实例都拿到原语，原型方法 brand 校验全部失败。
func primitiveWrapperForNewTarget(prim object.Value, defaultProto object.Value) object.Value {
	if !object.IsConstructCall() {
		return prim
	}
	nt := object.PendingConstructTarget()
	if nt == nil || nt == object.UndefinedSingleton {
		return prim
	}
	proto := defaultProto
	if ctor, ok := nt.(interface {
		GetProperty(string) (object.Value, bool)
	}); ok {
		if pv, found := ctor.GetProperty("prototype"); found && object.IsObjectValue(pv) {
			proto = pv
		}
	}
	return object.NewPrimitiveObject(prim, proto)
}

// 静态成员 (Number.MAX_VALUE、Number.parseInt 等) 全部丢失。
func setupGlobalFunctions(env *runtime.Environment, reg *object.RealmRegistry) {
	// ===== String() 构造器 =====
	strFn := object.NewBuiltin("String", func(args ...object.Value) object.Value {
		var prim object.Value = object.NewString("")
		if len(args) > 0 {
			v := args[0]
			// 规范 22.1.1.1: String(sym) 返回 SymbolDescriptiveString (不抛);
			// 对象走 ToString (= ToPrimitive(string) 后若仍是 Symbol 则 TypeError)。
			if sym, ok := v.(*object.Symbol); ok {
				prim = object.NewString(sym.Inspect())
			} else if object.IsPrimitiveValue(v) {
				prim = object.NewString(toStr(v))
			} else {
				converted, errv := object.ToPrimitive(v, "string")
				if errv != nil {
					return errv
				}
				if _, ok := converted.(*object.Symbol); ok {
					return object.NewTypeError("Cannot convert a Symbol value to a string")
				}
				prim = object.NewString(object.ToString(converted))
			}
		}
		return primitiveWrapperForNewTarget(prim, object.GetStringProto())
	})
	strFn.SetProperty("name", object.NewString("String"))
	// String.fromCharCode(...codes) — 规范 §22.1.2.1: 每个参数 ToUint16
	// (ToNumber 异常如 BigInt/Symbol/用户钩子抛错必须传播; 非有限数 → +0)。
	// 码元按 UTF-16 序列写出, 由 FromUTF16 合并代理对。
	strFn.SetProperty("fromCharCode", object.NewBuiltin("fromCharCode", func(args ...object.Value) object.Value {
		units := make([]uint16, 0, len(args))
		for _, arg := range args {
			cu, errVal := toUint16E(arg)
			if errVal != nil {
				return errVal
			}
			units = append(units, cu)
		}
		return object.NewString(object.FromUTF16(units))
	}))
	// String.fromCodePoint(...codePoints) — 规范 §22.1.2.2: ToNumber 后必须是
	// 0..0x10FFFF 的整数, 否则 RangeError; 补充平面码位写成代理对。
	strFn.SetProperty("fromCodePoint", object.NewBuiltin("fromCodePoint", func(args ...object.Value) object.Value {
		units := make([]uint16, 0, len(args))
		for _, arg := range args {
			f, errVal := toFloatE(arg)
			if errVal != nil {
				return errVal
			}
			if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > 0x10FFFF || math.Trunc(f) != f {
				return object.NewRangeError("Invalid code point %v", f)
			}
			cp := int64(f)
			if cp <= 0xFFFF {
				units = append(units, uint16(cp))
			} else {
				cp -= 0x10000
				units = append(units, uint16(0xD800+(cp>>10)), uint16(0xDC00+(cp&0x3FF)))
			}
		}
		return object.NewString(object.FromUTF16(units))
	}))
	// String.raw(template, ...substitutions) — 规范 §22.1.2.4:
	// ToObject(template) → Get raw → ToObject(raw) → ToLength(Get(raw,"length"))
	// → 逐索引 Get(raw, toString(i)) → ToString, 在每个非末段后拼接对应
	// substitution (多余实参忽略), 任一步骤异常原样传播。
	strFn.SetProperty("raw", object.NewBuiltin("raw", func(args ...object.Value) object.Value {
		if len(args) == 0 || args[0] == nil || args[0] == object.UndefinedSingleton || args[0] == object.NullSingleton {
			return object.NewTypeError("String.raw: template must not be null or undefined")
		}
		cooked := toObjectValue(args[0])
		rawVal, errVal := assignGetValue(cooked, object.NewString("raw"))
		if errVal != nil {
			return errVal
		}
		if rawVal == nil || rawVal == object.UndefinedSingleton || rawVal == object.NullSingleton {
			return object.NewTypeError("String.raw: 'raw' must not be null or undefined")
		}
		rawObj := toObjectValue(rawVal)
		lengthVal, errVal := assignGetValue(rawObj, object.NewString("length"))
		if errVal != nil {
			return errVal
		}
		literalSegments, errVal := reflectToLength(lengthVal)
		if errVal != nil {
			return errVal
		}
		if literalSegments <= 0 {
			return object.NewString("")
		}
		numberOfSubstitutions := len(args) - 1
		var b strings.Builder
		for i := int64(0); i < literalSegments; i++ {
			segVal, errVal := assignGetValue(rawObj, object.NewString(strconv.FormatInt(i, 10)))
			if errVal != nil {
				return errVal
			}
			seg, errVal := jsonToStringArg(segVal)
			if errVal != nil {
				return errVal
			}
			b.WriteString(seg)
			if i+1 == literalSegments {
				break
			}
			if int(i) < numberOfSubstitutions {
				sub, errVal := jsonToStringArg(args[int(i)+1])
				if errVal != nil {
					return errVal
				}
				b.WriteString(sub)
			}
		}
		return object.NewString(b.String())
	}))
	env.Declare("String", strFn, false)

	// ===== Number() 构造器 =====
	numFn := object.NewBuiltin("Number", func(args ...object.Value) object.Value {
		var prim object.Value = object.NewNumber(0)
		if len(args) > 0 {
			// 规范 sec-number-constructor 走 ToNumeric: 先 ? ToPrimitive(value,
			// number), 结果若是 BigInt 才按 BigInt→Number 转换, 其余走 ToNumber。
			// 之前直接 UnwrapPrimitive 判 BigInt 会绕过用户 valueOf/toString /
			// @@toPrimitive 钩子 (Object(1n) 上覆写的 valueOf 不生效, 钩子全失效
			// 时也误返回数字而非 TypeError — wrapper-object-ordinary-toprimitive)。
			primVal, errVal := object.ToPrimitive(args[0], "number")
			if errVal != nil {
				return errVal
			}
			if bi, ok := primVal.(*object.BigInt); ok {
				prim = object.NewNumber(bi.ToFloat64())
			} else {
				f, errVal := toFloatE(primVal)
				if errVal != nil {
					return errVal
				}
				prim = object.NewNumber(f)
			}
		}
		return primitiveWrapperForNewTarget(prim, object.GetNumberProto())
	})
	numFn.SetProperty("name", object.NewString("Number"))
	numFn.DefineOwn("MAX_SAFE_INTEGER", object.PropertyDescriptor{Value: object.NewNumber(9007199254740991), Writable: false, Enumerable: false, Configurable: false})
	numFn.DefineOwn("MIN_SAFE_INTEGER", object.PropertyDescriptor{Value: object.NewNumber(-9007199254740991), Writable: false, Enumerable: false, Configurable: false})
	numFn.DefineOwn("MAX_VALUE", object.PropertyDescriptor{Value: object.NewNumber(math.MaxFloat64), Writable: false, Enumerable: false, Configurable: false})
	numFn.DefineOwn("MIN_VALUE", object.PropertyDescriptor{Value: object.NewNumber(5e-324), Writable: false, Enumerable: false, Configurable: false})
	numFn.DefineOwn("POSITIVE_INFINITY", object.PropertyDescriptor{Value: object.NewNumber(math.Inf(1)), Writable: false, Enumerable: false, Configurable: false})
	numFn.DefineOwn("NEGATIVE_INFINITY", object.PropertyDescriptor{Value: object.NewNumber(math.Inf(-1)), Writable: false, Enumerable: false, Configurable: false})
	numFn.DefineOwn("NaN", object.PropertyDescriptor{Value: object.NewNumber(math.NaN()), Writable: false, Enumerable: false, Configurable: false})
	numFn.DefineOwn("EPSILON", object.PropertyDescriptor{Value: object.NewNumber(2.220446049250313e-16), Writable: false, Enumerable: false, Configurable: false})
	// 以下 isXxx 方法遵循规范: 非 Number 类型的参数一律返回 false
	numFn.SetProperty("isInteger", object.NewBuiltin("isInteger", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewBoolean(false)
		}
		num, ok := args[0].(*object.Number)
		if !ok {
			return object.NewBoolean(false)
		}
		if math.IsNaN(num.Value) || math.IsInf(num.Value, 0) {
			return object.NewBoolean(false)
		}
		return object.NewBoolean(num.Value == math.Trunc(num.Value))
	}))
	numFn.SetProperty("isSafeInteger", object.NewBuiltin("isSafeInteger", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewBoolean(false)
		}
		num, ok := args[0].(*object.Number)
		if !ok {
			return object.NewBoolean(false)
		}
		if math.IsNaN(num.Value) || math.IsInf(num.Value, 0) {
			return object.NewBoolean(false)
		}
		if num.Value != math.Trunc(num.Value) {
			return object.NewBoolean(false)
		}
		return object.NewBoolean(math.Abs(num.Value) <= 9007199254740991)
	}))
	numFn.SetProperty("isFinite", object.NewBuiltin("isFinite", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewBoolean(false)
		}
		num, ok := args[0].(*object.Number)
		if !ok {
			return object.NewBoolean(false)
		}
		return object.NewBoolean(!math.IsNaN(num.Value) && !math.IsInf(num.Value, 0))
	}))
	numFn.SetProperty("isNaN", object.NewBuiltin("isNaN", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewBoolean(false)
		}
		num, ok := args[0].(*object.Number)
		if !ok {
			return object.NewBoolean(false)
		}
		return object.NewBoolean(math.IsNaN(num.Value))
	}))
	// Number.parseInt / Number.parseFloat: 由 setupNumberFunctions 用与全局
	// 同一函数对象补挂 (规范要求同一性, 见该函数 B8 rm4Zcc 注释)。
	env.Declare("Number", numFn, false)

	// ===== Boolean() 构造器 =====
	boolFn := object.NewBuiltin("Boolean", func(args ...object.Value) object.Value {
		var prim object.Value = object.NewBoolean(false)
		if len(args) > 0 {
			prim = object.NewBoolean(toBool(args[0]))
		}
		return primitiveWrapperForNewTarget(prim, object.GetBooleanProto())
	})
	boolFn.SetProperty("name", object.NewString("Boolean"))
	// Boolean.prototype: Boolean 原始值没有自有属性，属性访问 (含
	// @@toStringTag) 一律沿它查找。规范里它**没有** @@toStringTag，
	// 因此 toString.call(true) 的 "Boolean" 标签来自 builtinTag。
	boolProto := object.NewObjectWithProto(realmObjProto(reg))
	boolProto.SetBuiltinProperty("constructor", boolFn)
	// Boolean.prototype.toString / valueOf (ES2024 20.3.3.2 / 20.3.3.3)：
	// 此前原型上只有 constructor，`true.toString()` 因此取不到方法。
	boolProto.SetBuiltinProperty("toString", object.NewBuiltinMethod("toString", func(this object.Value, args ...object.Value) object.Value {
		if b, ok := object.UnwrapPrimitive(this).(*object.Boolean); ok {
			if b.Value {
				return object.NewString("true")
			}
			return object.NewString("false")
		}
		return object.NewTypeError("Boolean.prototype.toString requires that 'this' be a Boolean")
	}))
	boolProto.SetBuiltinProperty("valueOf", object.NewBuiltinMethod("valueOf", func(this object.Value, args ...object.Value) object.Value {
		if b, ok := object.UnwrapPrimitive(this).(*object.Boolean); ok {
			return b
		}
		return object.NewTypeError("Boolean.prototype.valueOf requires that 'this' be a Boolean")
	}))
	setCtorPrototype(boolFn, boolProto)
	setRealmBooleanProto(reg, boolProto)
	env.Declare("Boolean", boolFn, false)

	// Function() 构造器已移至 setupFunctionIntrinsics (stdlib/function_proto.go)，
	// 因为它要参与函数对象 [[Prototype]] 链的早期装配。

	// NaN, Infinity, undefined 全局常量
	env.Declare("NaN", object.NewNumber(math.NaN()), true)
	env.Declare("Infinity", object.NewNumber(math.Inf(1)), true)
	env.Declare("undefined", object.UndefinedSingleton, true)
}

// dynamicFuncKind 是 CreateDynamicFunction 的函数种类。
type dynamicFuncKind int

const (
	dynFuncNormal         dynamicFuncKind = iota // Function
	dynFuncGenerator                             // GeneratorFunction
	dynFuncAsync                                 // AsyncFunction
	dynFuncAsyncGenerator                        // AsyncGeneratorFunction
)

// newDynamicFunction 实现 CreateDynamicFunction: Function / GeneratorFunction /
// AsyncFunction / AsyncGeneratorFunction 共用的动态函数构造。
// 规范语义: 除最后一个参数外都是形参名，最后一个参数是函数体源码；
// 将 (形参, 函数体) 拼成对应种类的函数表达式源码，经 object.CompileSource 桥
// 编译 (vm 包注册实现)，取顶层包装函数构建闭包。
//
// 闭包的 Env 是全局环境 (动态函数只访问全局作用域)；[[Prototype]] 按编译出的
// 函数种类装配 (FuncPrototypeForCompiled)，故造出的 GeneratorFunction 实例
// 继承 %GeneratorFunction.prototype%、其 .prototype 的 [[Prototype]] 指向
// %GeneratorPrototype% —— 与静态声明完全一致。
func newDynamicFunction(env *runtime.Environment, args []object.Value, kind dynamicFuncKind) object.Value {
	params := make([]string, 0, len(args))
	body := ""
	for i, a := range args {
		if i < len(args)-1 {
			params = append(params, toStr(a))
		} else {
			body = toStr(a)
		}
	}
	// 基本合法性检查: 形参不能含 ) { 等破坏结构的内容 (node 实测此类为 SyntaxError)。
	// 逗号**不在**此列 —— 它是合法的形参分隔符 (Function('a, b') 就是两个形参),
	// 误拒会让 Function/GeneratorFunction/AsyncGeneratorFunction 的多形参形式挂。
	for _, p := range params {
		for _, ch := range p {
			if ch == ')' || ch == '{' || ch == '}' || ch == '[' || ch == ']' {
				return object.NewErrorWithName("SyntaxError", fmt.Sprintf("Unexpected character %q in argument list", string(ch)))
			}
		}
	}
	var head string
	switch kind {
	case dynFuncGenerator:
		head = "function* anonymous"
	case dynFuncAsync:
		head = "async function anonymous"
	case dynFuncAsyncGenerator:
		head = "async function* anonymous"
	default:
		head = "function anonymous"
	}
	// 规范 CreateDynamicFunction 的合成源码: 参数表与 ')' 之间有换行 ——
	// 末位形参里的行注释 (//) 不能吞掉 ')', 且 toString 的 [[SourceText]]
	// 必须是**不带外层括号**的 "function anonymous(...) {\n<body>\n}"。
	// (test262 Function/prototype/toString/Function.js 精确断言该串。)
	paramText := strings.Join(params, ",")
	src := "(" + head + "(" + paramText + "\n) {\n" + body + "\n})"
	srcText := head + "(" + paramText + "\n) {\n" + body + "\n}"

	fn, err := object.CompileSource(src)
	if err != nil {
		return object.NewErrorWithName("SyntaxError", err.Error())
	}
	fn.SourceText = srcText
	return &object.Closure{
		Fn:            fn,
		Env:           env,
		FuncPrototype: object.FuncPrototypeForCompiled(fn),
	}
}

// proxyTrapDispatch 实现 proxy trap 的 GetMethod 分发 (T5 r8dXes):
//
//	非 proxy          → (nil, false, nil): 调用方走原有路径;
//	revoked           → TypeError;
//	trap 存在不可调用 → TypeError "'%s' trap must be callable";
//	trap 不存在       → (nil, false, nil): 调用方转发 target;
//	trap 可调用       → 调用 trap (this 绑 handler), 异常经回调桥重抛。
//
// 只做 GetMethod + 分发, 不做不变式校验 (invariant 族单列)。
func proxyTrapDispatch(v object.Value, trapName string, args ...object.Value) (object.Value, bool, object.Value) {
	for {
		p, ok := v.(*object.Proxy)
		if !ok {
			return nil, false, nil
		}
		if p.IsRevoked {
			return nil, true, object.NewTypeError("Cannot perform '%s' on a proxy that has been revoked", trapName)
		}
		trap, present := object.GetProxyTrapMethod(p.Handler, trapName)
		if !present {
			// trap 缺失且 target 仍是 proxy → 逐层深入内层 handler
			// (trap-is-null/undefined/missing-target-is-proxy 族)。
			if tp, isProxy := p.Target.(*object.Proxy); isProxy {
				v = tp
				continue
			}
			return nil, false, nil
		}
		if !object.IsCallable(trap) {
			return nil, true, object.NewTypeError("'%s' trap must be callable", trapName)
		}
		trapArgs := make([]object.Value, 0, len(args)+1)
		trapArgs = append(trapArgs, p.Target)
		trapArgs = append(trapArgs, args...)
		res := object.CallFunction(trap, p.Handler, trapArgs...)
		// 用 TakeThrownValue 成对消费错误/值双槽: trap 抛出非 Error 值
		// (如 harness 的 Test262Error 普通对象) 时包装为带 Original 的
		// Error, 传给调用方按 ForceThrow 抛出并在 VM 层还原原始抛值。
		if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
			return nil, true, ev
		}
		return res, true, nil
	}
}

// innermostTargetOf 沿 [[ProxyTarget]] 链解到最内层非 proxy 的真实对象。
// 规范语义: trap 缺失时 target.[[内部方法]]() 会沿 target 链逐层递归 ——
// proxyTrapDispatch 已在 trap 查找层递归过, 但各 builtin 的"无 trap 回落
// 分支"此前只解包一层, 嵌套 proxy 的最终落地对象不是真实 target
// (trap-is-null/undefined/missing-target-is-proxy 全族, T5 r8dXes)。
func innermostTargetOf(v object.Value) object.Value {
	for {
		p, ok := v.(*object.Proxy)
		if !ok || p.Target == nil {
			return v
		}
		v = p.Target
	}
}

// targetProtoOf 取任意值的实际 [[Prototype]] (支持嵌套 proxy: 无 trap 时沿
// target 转发, 有 trap 时结果必须是对象或 null)。返回 (proto, errVal)。
func targetProtoOf(v object.Value) (object.Value, object.Value) {
	for {
		p, ok := v.(*object.Proxy)
		if !ok {
			break
		}
		res, handled, errVal := proxyTrapDispatch(v, "getPrototypeOf")
		if errVal != nil {
			return nil, errVal
		}
		if !handled {
			v = p.Target
			continue
		}
		if res == nil || res == object.NullSingleton {
			return object.NullSingleton, nil
		}
		if res == object.UndefinedSingleton || !object.IsObjectLike(res) {
			// 规范 10.5.4: trap 返回 undefined 也要 TypeError
			// (trap-result-neither-object-nor-null-throws-undefined 族)。
			return nil, object.NewTypeError("'getPrototypeOf' trap must return an object or null")
		}
		return res, nil
	}
	switch t := v.(type) {
	case *object.GlobalObject:
		if t.Proto != nil {
			return t.Proto, nil
		}
		return object.NullSingleton, nil
	case *object.Object:
		if t.Proto != nil {
			return t.Proto, nil
		}
		return object.NullSingleton, nil
	case *object.Array:
		if p := t.GetProto(); p != nil {
			return p, nil
		}
		return object.NullSingleton, nil
	}
	if gp, ok := v.(interface{ GetProto() object.Value }); ok {
		if p := gp.GetProto(); p != nil {
			return p, nil
		}
	}
	if p := object.ProtoOf(v); p != nil {
		return p, nil
	}
	return object.NullSingleton, nil
}

// setPrototypeViaInternal 实现规范的 [[SetPrototypeOf]](V):
//   - Proxy: setPrototypeOf trap + 不变式 (10.5.5);
//   - 不可变原型 exotic (%Object.prototype%, 9.4.7.1): 仅允许 V == current(null);
//   - OrdinarySetPrototypeOf (9.1.2.1): 同原型成功; 不可扩展失败; 环检测失败。
//
// 返回 (status, errVal): errVal 非 nil 表示 trap 抛错或不变式 TypeError,
// 调用方按各自的 API 口径处理 (Object.setPrototypeOf 抛 TypeError,
// Reflect.setPrototypeOf 传播异常, __proto__ setter 抛 TypeError)。
func setPrototypeViaInternal(target, proto object.Value) (bool, object.Value) {
	if proto == nil || isNullValue(proto) {
		proto = object.NullSingleton
	}
	if p, ok := target.(*object.Proxy); ok {
		res, handled, errVal := proxyTrapDispatch(target, "setPrototypeOf", proto)
		if errVal != nil {
			return false, errVal
		}
		if handled {
			if !object.IsTruthyValue(res) {
				return false, nil
			}
			// 不变式 (10.5.5 step 26): target 不可扩展且 proto 与 target 实际
			// [[Prototype]] 不同 → TypeError。
			if p.Target != nil {
				ext, ev := targetIsExtensibleOf(p.Target)
				if ev != nil {
					return false, ev
				}
				if !ext {
					tp, ev2 := targetProtoOf(p.Target)
					if ev2 != nil {
						return false, ev2
					}
					if tp == nil {
						tp = object.NullSingleton
					}
					if tp != proto {
						return false, object.NewTypeError("'setPrototypeOf' trap: proxy target is non-extensible but the prototype does not match the target's prototype")
					}
				}
			}
			return true, nil
		}
		if p.Target == nil {
			return false, nil
		}
		return setPrototypeViaInternal(p.Target, proto)
	}
	// 不可变原型 exotic object: %Object.prototype% 的 [[Prototype]] 恒为 null,
	// [[SetPrototypeOf]] 仅当 V 与 current 相同才返回 true (9.4.7.1)。
	if target == object.GetObjectPrototype() {
		if isNullValue(proto) {
			return true, nil
		}
		return false, nil
	}
	current, errVal := targetProtoOf(target)
	if errVal != nil {
		return false, errVal
	}
	if current == nil {
		current = object.NullSingleton
	}
	if current == proto {
		return true, nil
	}
	switch t := target.(type) {
	case *object.Object:
		if !t.Extensible {
			return false, nil
		}
		if protoChainContains(proto, target) {
			return false, nil
		}
		if isNullValue(proto) {
			t.Proto = nil
		} else {
			t.Proto = proto
		}
		return true, nil
	case *object.Array:
		if t.NonExtensible {
			return false, nil
		}
		if protoChainContains(proto, target) {
			return false, nil
		}
		if isNullValue(proto) {
			t.SetProto(nil)
		} else {
			t.SetProto(proto)
		}
		return true, nil
	// 函数对象 (*Closure / *BuiltinFunction / *BuiltinMethod) 的
	// [[SetPrototypeOf]] 同样是普通对象的语义: 改的是函数自身的
	// FuncPrototype (与实例侧 .prototype 不同)。此前缺这三个分支, 导致
	// Object.setPrototypeOf(fn, ...) 一律报 [[SetPrototypeOf]] returned false
	// (Function/prototype/bind/instance-length-default-value.js)。
	case *object.Closure:
		if protoChainContains(proto, target) {
			return false, nil
		}
		t.FuncPrototype = proto
		return true, nil
	case *object.BuiltinFunction:
		if !t.IsExtensible() {
			return false, nil
		}
		if protoChainContains(proto, target) {
			return false, nil
		}
		t.FuncPrototype = proto
		return true, nil
	case *object.BuiltinMethod:
		if protoChainContains(proto, target) {
			return false, nil
		}
		t.FuncPrototype = proto
		return true, nil
	}
	// 其余对象类型 (包装对象 / TypedArray / 内建实例等): OrdinarySetPrototypeOf
	// —— 可扩展即可改, 需环检测; 写入槽位由 object.SetInstanceProto 统一负责。
	// 此前这些类型一律落到末尾返回 false, 导致 Object.setPrototypeOf(new String(""), ta)
	// 等报 "[[SetPrototypeOf]] returned false"。
	if isNullValue(proto) {
		proto = object.NullSingleton
	}
	if !object.IsExtensible(target) {
		return false, nil
	}
	if protoChainContains(proto, target) {
		return false, nil
	}
	if object.SetInstanceProto(target, proto) {
		return true, nil
	}
	return false, nil
}

// protoChainContains 报告 proto 的原型链 (按普通 [[GetPrototypeOf]] 走) 中
// 是否出现 target (OrdinarySetPrototypeOf 环检测)。遇到 Proxy (非普通
// [[GetPrototypeOf]]) 即停止 —— 规范允许, 不视为环。
func protoChainContains(start, target object.Value) bool {
	cur := start
	for i := 0; i < 4096; i++ {
		if cur == nil || isNullValue(cur) {
			return false
		}
		if cur == target {
			return true
		}
		if _, isProxy := cur.(*object.Proxy); isProxy {
			return false
		}
		cur = object.ProtoOf(cur)
	}
	return false
}

// targetIsExtensibleOf 取任意值的实际 [[Extensible]] (嵌套 proxy 沿 trap
// 转发)。返回 (extensible, errVal)。
func targetIsExtensibleOf(v object.Value) (bool, object.Value) {
	for {
		p, ok := v.(*object.Proxy)
		if !ok {
			break
		}
		res, handled, errVal := proxyTrapDispatch(v, "isExtensible")
		if errVal != nil {
			return false, errVal
		}
		if !handled {
			v = p.Target
			continue
		}
		return object.IsTruthyValue(res), nil
	}
	return object.IsExtensible(v), nil
}

// proxySetIntegrityLevel 实现 SetIntegrityLevel(O, level) 的 Proxy 路径
// (7.3.15): [[PreventExtensions]] → [[OwnPropertyKeys]] → (frozen) 逐键
// [[GetOwnProperty]] → DefinePropertyOrThrow → defineProperty trap 传部分
// 描述符 (seal: {configurable:false}; freeze 数据: 加 {writable:false};
// freeze 访问器: 仅 {configurable:false})。trap 报 falsy / 不变式失败 →
// TypeError。返回错误值 (nil 表示成功)。
func proxySetIntegrityLevel(v object.Value, frozen bool) object.Value {
	p, ok := v.(*object.Proxy)
	if !ok {
		return nil
	}
	if p.IsRevoked {
		return object.NewTypeError("Cannot perform 'preventExtensions' on a proxy that has been revoked")
	}
	// [[PreventExtensions]] + 10.5.2 不变式
	if res, handled, errVal := proxyTrapDispatch(v, "preventExtensions"); errVal != nil {
		return errVal
	} else if handled {
		if !object.IsTruthyValue(res) {
			return object.NewTypeError("'preventExtensions' trap returned false")
		}
		if p.Target != nil {
			if ext, ev := targetIsExtensibleOf(p.Target); ev != nil {
				return ev
			} else if ext {
				object.PreventExtensions(p.Target)
				return object.NewTypeError("'preventExtensions' trap returned true but the proxy target is extensible")
			}
		}
	} else {
		object.PreventExtensions(innermostTargetOf(v))
	}
	keys, errVal := proxyOwnKeysInvariant(p)
	if errVal != nil {
		return errVal
	}
	for _, k := range keys {
		descObj := object.NewPlainObject()
		descObj.SetProperty("configurable", object.NewBoolean(false))
		if frozen {
			d := proxyGetOwnPropertyDescriptor(p, k)
			if e, isErr := d.(*object.Error); isErr {
				return e
			}
			if d == nil || d == object.UndefinedSingleton {
				continue
			}
			if !object.IsObjectValue(d) {
				return object.NewTypeError("Proxy 'getOwnPropertyDescriptor' trap must return an Object or undefined")
			}
			// IsAccessorDescriptor: 有 [[Get]]/[[Set]] 字段的访问器
			pd, perr := toPropertyDescriptor(d)
			if perr != nil {
				return perr
			}
			if !pd.isAccessor() {
				descObj.SetProperty("writable", object.NewBoolean(false))
			}
		}
		res, handled, errVal := proxyTrapDispatch(v, "defineProperty", k, descObj)
		if errVal != nil {
			return errVal
		}
		if handled {
			if !object.IsTruthyValue(res) {
				return object.NewTypeError("'defineProperty' trap returned false")
			}
			parsed, perr := toPropertyDescriptor(descObj)
			if perr != nil {
				return perr
			}
			if err := proxyDefinePropertyInvariant(v, k, parsed); err != nil {
				if e, isErr := err.(*object.Error); isErr {
					return e
				}
			}
			continue
		}
		// 无 defineProperty trap: 落到最内层 target 的 [[DefineOwnProperty]]
		t := innermostTargetOf(v)
		if store, ok2 := t.(object.OwnPropertyStore); ok2 {
			if sym, isSym := k.(*object.Symbol); isSym {
				if sp, ok3 := t.(object.SymbolPropertyStore); ok3 {
					if errVal := defineOneSymbolProperty(sp, sym, descObj, t); errVal != nil {
						return errVal
					}
				}
			} else if errVal := defineOneProperty(t, store, toStr(k), descObj); errVal != nil {
				return errVal
			}
		}
	}
	return nil
}

// proxyTestIntegrityLevel 实现 TestIntegrityLevel(O, level) 的 Proxy 路径
// (7.3.16): [[IsExtensible]] → false 才继续; [[OwnPropertyKeys]] → 逐键
// [[GetOwnProperty]]: 可配置 → false; frozen 且数据描述符可写 → false。
func proxyTestIntegrityLevel(v object.Value, frozen bool) (bool, object.Value) {
	p, ok := v.(*object.Proxy)
	if !ok {
		return false, nil
	}
	if p.IsRevoked {
		return false, object.NewTypeError("Cannot perform 'isExtensible' on a proxy that has been revoked")
	}
	var ext bool
	if res, handled, errVal := proxyTrapDispatch(v, "isExtensible"); errVal != nil {
		return false, errVal
	} else if handled {
		ext = object.IsTruthyValue(res)
		if p.Target != nil {
			if te, ev := targetIsExtensibleOf(p.Target); ev != nil {
				return false, ev
			} else if te != ext {
				return false, object.NewTypeError("'isExtensible' trap result is inconsistent with the extensibility of the proxy target")
			}
		}
	} else {
		ext = object.IsExtensible(innermostTargetOf(v))
	}
	if ext {
		return false, nil
	}
	keys, errVal := proxyOwnKeysInvariant(p)
	if errVal != nil {
		return false, errVal
	}
	for _, k := range keys {
		d := proxyGetOwnPropertyDescriptor(p, k)
		if e, isErr := d.(*object.Error); isErr {
			return false, e
		}
		if d == nil || d == object.UndefinedSingleton {
			continue
		}
		if !object.IsObjectValue(d) {
			return false, object.NewTypeError("Proxy 'getOwnPropertyDescriptor' trap must return an Object or undefined")
		}
		if resDescBool(d, "configurable") {
			return false, nil
		}
		if frozen && resDescBool(d, "writable") {
			return false, nil
		}
	}
	return true, nil
}

// ProxyEnumerableOwnKeys 计算 proxy 的 for-in 键集 (规范
// EnumerateObjectProperties 13.7.5.15 的等价实现): ownKeys trap (嵌套转发)
// 收集自有键, 每个键经 [[GetOwnProperty]] (gOPD trap/转发) 过滤 enumerable
// 位; 符号键被排除 (for-in 仅字符串键)。出错 (不变式 TypeError) 返回空集。
func ProxyEnumerableOwnKeys(v object.Value) []string {
	p, ok := v.(*object.Proxy)
	if !ok {
		return nil
	}
	keys, errVal := proxyOwnKeysInvariant(p)
	if errVal != nil {
		return []string{}
	}
	out := []string{}
	for _, k := range keys {
		s, isStr := k.(*object.String)
		if !isStr {
			continue // for-in 仅枚举字符串键
		}
		d := proxyGetOwnPropertyDescriptor(p, k)
		if e, isErr := d.(*object.Error); isErr {
			_ = e // 不变式错误按空集处理 (for-in 不抛)
			return []string{}
		}
		if d == nil || d == object.UndefinedSingleton {
			continue
		}
		if resDescBool(d, "enumerable") {
			out = append(out, s.Value)
		}
	}
	return out
}

// proxyGetOwnPropertyDescriptor 实现 Proxy [[GetOwnProperty]] (9.5.5):
// trap 分发 + 规范不变式校验。错误以 *Error 值返回 (builtin throw 语义)。
// GetMethod 语义: trap 为 undefined/null → 视同缺失, 转发 target;
// trap 存在且不可调用 → TypeError; target 仍是 proxy → 逐层深入
// (trap-is-null/undefined[-target-is-proxy] 族)。
func proxyGetOwnPropertyDescriptor(pxy *object.Proxy, prop object.Value) object.Value {
	for {
		if pxy.IsRevoked {
			return object.NewTypeError("Cannot perform 'getOwnPropertyDescriptor' on a proxy that has been revoked")
		}
		trapVal, found := pxy.Handler.GetProperty("getOwnPropertyDescriptor")
		if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
			return ev
		}
		trapMissing := !found || trapVal == nil ||
			trapVal == object.UndefinedSingleton || trapVal == object.NullSingleton
		// GetMethod: 属性存在但不可调用 (且非 undefined/null) → TypeError
		// (trap-is-not-callable)。
		if found && !trapMissing && !object.IsCallable(trapVal) {
			return object.NewTypeError("'getOwnPropertyDescriptor' trap must be callable")
		}
		// 规范 10.5.5 [[GetOwnProperty]] step 9: target 描述符必须在 trap
		// 执行**之后**读取 —— trap 自身可能改变 target (如 import defer
		// 延迟命名空间在 gOPD trap 内触发求值并填充导出属性), trap 前读取
		// 会把合法的非可配置描述符误判为 "configurable (or absent) target property"。
		// 原始值 target (String 包装等) 先 ToObject: 索引字符与 length 是真实
		// 自有属性 (trap-is-missing/undefined-target-is-proxy 的 String 变体)。
		loadTargetDesc := func() *object.PropertyDescriptor {
			var targetDesc *object.PropertyDescriptor
			var targetStore object.OwnPropertyStore
			if store, ok := pxy.Target.(object.OwnPropertyStore); ok {
				targetStore = store
			} else if wrapped, ok := toObjectValue(pxy.Target).(object.OwnPropertyStore); ok {
				targetStore = wrapped
			}
			if sym, isSym := prop.(*object.Symbol); isSym {
				if sp, ok := pxy.Target.(object.SymbolPropertyStore); ok {
					if d, exists := sp.GetSymbolPropertyDescriptor(sym); exists {
						td := d
						targetDesc = &td
					}
				}
			} else if targetStore != nil {
				if d, exists := targetStore.OwnDescriptor(toStr(prop)); exists {
					td := d
					targetDesc = &td
				}
			}
			return targetDesc
		}
		if trapMissing {
			// 无 trap → 转发 target; target 仍是 proxy → 深入内层
			// (trap-is-undefined/null/missing-target-is-proxy 族)。
			if tp, isProxy := pxy.Target.(*object.Proxy); isProxy {
				pxy = tp
				continue
			}
			if targetDesc := loadTargetDesc(); targetDesc != nil {
				return describeProperty(*targetDesc)
			}
			return object.UndefinedSingleton
		}
		res := object.CallFunction(trapVal, pxy.Handler, pxy.Target, prop)
		if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
			return ev
		}
		targetDesc := loadTargetDesc()
		if res == nil || res == object.UndefinedSingleton {
			// trap 结果 undefined: target 该属性不可配置或 target 不可扩展
			// → TypeError。
			if targetDesc != nil && !targetDesc.Configurable {
				return object.NewTypeError("Proxy 'getOwnPropertyDescriptor': trap returned undefined for a non-configurable target property")
			}
			if _, isSym := prop.(*object.Symbol); !isSym && !object.IsExtensible(pxy.Target) {
				if _, exists := pxyTargetOwnKeysContains(pxy, toStr(prop)); exists {
					return object.NewTypeError("Proxy 'getOwnPropertyDescriptor': trap returned undefined for a property of a non-extensible target")
				}
			}
			return object.UndefinedSingleton
		}
		if !object.IsObjectValue(res) {
			return object.NewTypeError("Proxy 'getOwnPropertyDescriptor' trap must return an Object or undefined")
		}
		if !resDescBool(res, "configurable") {
			if targetDesc == nil || targetDesc.Configurable {
				return object.NewTypeError("Proxy 'getOwnPropertyDescriptor': trap reported non-configurable for a configurable (or absent) target property")
			}
			// 规范 10.5.5 step 14.b-c: resultDesc 不可配置且 (声明不可写 或
			// 是访问器描述符), 而 targetDesc 是可写数据描述符 → TypeError。
			// trap 可能刚刚把 target 改成可写数据属性, 因此必须在 trap 之后
			// 读到 targetDesc 再校验 (resultdesc-is-not-configurable-not-writable-
			// targetdesc-is-writable 族)。
			if _, isAcc := targetDesc.Value.(*object.Accessor); !isAcc && targetDesc.Writable {
				_, hasWritable := res.GetProperty("writable")
				_, hasValue := res.GetProperty("value")
				nonWritableData := hasWritable && !resDescBool(res, "writable")
				accessorResult := !hasWritable && !hasValue
				if nonWritableData || accessorResult {
					return object.NewTypeError("Proxy 'getOwnPropertyDescriptor': non-configurable non-writable result descriptor for a writable target property")
				}
			}
		}
		if targetDesc == nil && !object.IsExtensible(pxy.Target) {
			return object.NewTypeError("Proxy 'getOwnPropertyDescriptor': trap reported a new property on a non-extensible target")
		}
		// 描述符字段直接透传 trap 结果 (value/get/set/enumerable/configurable)。
		return res
	}
}

// pxyTargetOwnKeysContains 判断 target 自有字符串键是否包含给定键。
func pxyTargetOwnKeysContains(pxy *object.Proxy, key string) (struct{}, bool) {
	if store, ok := pxy.Target.(object.OwnPropertyStore); ok {
		for _, k := range store.OwnKeys() {
			if k == key {
				return struct{}{}, true
			}
		}
	}
	return struct{}{}, false
}

// resDescBool 读取 trap 结果对象上的布尔描述符字段 (缺失按 false)。
func resDescBool(v object.Value, key string) bool {
	val, found := v.GetProperty(key)
	if !found || val == nil {
		return false
	}
	return val.IsTruthy()
}

// describeProperty 把内部 PropertyDescriptor 转成 JS 描述符对象
// (Object.getOwnPropertyDescriptor 的返回形态)。
func describeProperty(desc object.PropertyDescriptor) object.Value {
	// 必须是"普通对象" ([[Prototype]] = Object.prototype): test262 大量用例
	// 在 gOPD 结果上调 hasOwnProperty/toString 等原型方法
	// (NewObject 的 Proto 是 null, 会得到 "undefined is not a function")。
	// 键顺序按规范 6.2.4.4 FromPropertyDescriptor:
	//   数据描述符: value, writable, enumerable, configurable
	//   访问器描述符: get, set, enumerable, configurable
	result := object.NewPlainObject()
	if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
		if acc.Getter != nil {
			result.SetProperty("get", acc.Getter)
		} else {
			result.SetProperty("get", object.UndefinedSingleton)
		}
		if acc.Setter != nil {
			result.SetProperty("set", acc.Setter)
		} else {
			result.SetProperty("set", object.UndefinedSingleton)
		}
		result.SetProperty("enumerable", object.NewBoolean(desc.Enumerable))
		result.SetProperty("configurable", object.NewBoolean(desc.Configurable))
		return result
	}
	result.SetProperty("value", desc.Value)
	result.SetProperty("writable", object.NewBoolean(desc.Writable))
	result.SetProperty("enumerable", object.NewBoolean(desc.Enumerable))
	result.SetProperty("configurable", object.NewBoolean(desc.Configurable))
	return result
}

// defineOneSymbolProperty 按 property descriptor 定义一个 Symbol 键自有属性。
// 与 defineOneProperty 同一套 ToPropertyDescriptor 语义, 但落点在持有者的符号
// 键存储 (*Object.SymbolProperties 或 *Array/*TypedArray 同构槽), 与字符串键
// 空间隔离。
// toPropertyKey 实现 ToPropertyKey: Symbol 直接 TypeError, 对象先
// ToPrimitive (toString/valueOf, 两者都不产出原始值 → TypeError,
// 15.2.3.6-2-47 族), 其余 ToString。
func toPropertyKey(v object.Value) (string, object.Value) {
	if _, isSym := v.(*object.Symbol); isSym {
		return "", object.NewTypeError("Cannot convert a Symbol value to a property key")
	}
	if object.IsObjectValue(v) {
		return toStringViaPrimitive(v)
	}
	return object.ToString(v), nil
}

// parsedDesc 是 ToPropertyDescriptor 的解析结果: 描述符 + 各字段是否
// 显式存在。ValidateAndApply 的合并与兼容性校验都需要"存在"标记 ——
// 裸 PropertyDescriptor 无法区分"显式 false"与"缺省"。
type parsedDesc struct {
	desc            object.PropertyDescriptor
	hasEnumerable   bool
	hasConfigurable bool
	hasValue        bool
	hasWritable     bool
	hasGet          bool
	hasSet          bool
	getter, setter  object.Value // 访问器字段原始值 (已过 callable 校验)
}

// isAccessor 报告描述符是否为访问器描述符 (有 get 或 set 字段)。
func (p *parsedDesc) isAccessor() bool { return p.hasGet || p.hasSet }

// taDescFromParsed 把解析后的描述符转成 TypedArray.DefineOwnIndexed 需要的
// 字段视图 (保留 has 标记, exotic [[DefineOwnProperty]] 用它区分部分描述符)。
func taDescFromParsed(p parsedDesc) object.TypedArrayDesc {
	return object.TypedArrayDesc{
		IsAccessor:      p.isAccessor(),
		HasWritable:     p.hasWritable,
		Writable:        p.desc.Writable,
		HasEnumerable:   p.hasEnumerable,
		Enumerable:      p.desc.Enumerable,
		HasConfigurable: p.hasConfigurable,
		Configurable:    p.desc.Configurable,
		HasValue:        p.hasValue,
		Value:           p.desc.Value,
	}
}

// toPropertyDescriptor 实现 ToPropertyDescriptor (6.2.6.1) 的完整校验:
//  1. 非对象 → TypeError;
//  2. enumerable/configurable → ToBoolean;
//  3. value/writable → 数据字段;
//  4. get/set → 访问器字段: undefined 合法 (空访问器), 不可调用 → TypeError;
//  5. 访问器字段与数据字段混用 → TypeError (step 9.a —— 15.2.3.6-3-x /
//     defineProperties -5-b-26x / create -4-30x 族的根因)。
func toPropertyDescriptor(descVal object.Value) (parsedDesc, object.Value) {
	if !object.IsObjectValue(descVal) {
		return parsedDesc{}, object.NewTypeError("Property description must be an object")
	}
	get := func(n string) (object.Value, bool) { return descVal.GetProperty(n) }
	p := parsedDesc{}
	if v, found := get("enumerable"); found {
		p.desc.Enumerable = toBool(v)
		p.hasEnumerable = true
	}
	if v, found := get("configurable"); found {
		p.desc.Configurable = toBool(v)
		p.hasConfigurable = true
	}
	if v, found := get("value"); found {
		p.desc.Value = v
		p.hasValue = true
	}
	if v, found := get("writable"); found {
		p.desc.Writable = toBool(v)
		p.hasWritable = true
	}
	if v, found := get("get"); found {
		p.hasGet = true
		p.getter = v
		if v != nil && !isUndefinedValue(v) && !object.IsCallable(v) {
			return p, object.NewTypeError("Getter must be a function")
		}
	}
	if v, found := get("set"); found {
		p.hasSet = true
		p.setter = v
		if v != nil && !isUndefinedValue(v) && !object.IsCallable(v) {
			return p, object.NewTypeError("Setter must be a function")
		}
	}
	if p.isAccessor() && (p.hasValue || p.hasWritable) {
		return p, object.NewTypeError("Invalid property descriptor. Cannot both specify accessors and a value or writable attribute")
	}
	return p, nil
}

// accField 归一化访问器字段: nil/undefined 统一为 undefined 单例。
func accField(v object.Value) object.Value {
	if v == nil || isUndefinedValue(v) {
		return object.UndefinedSingleton
	}
	return v
}

// validateAndApplyDesc 实现 ValidateAndApplyPropertyDescriptor (6.2.6.3):
//   - 属性不存在: target 不可扩展 → TypeError; 否则按缺省值 (false/undefined)
//     落最终描述符 (规范 step 3);
//   - 属性存在且不可配置: 逐条兼容性校验 (step 2.a.i-vi), 任一违反 → TypeError;
//   - 合并 (step 3): Desc 缺省的字段保留 current 原值 —— 访问器部分重定义
//     不再丢掉另一个访问器 (此前 NewAccessor(nil, s) 的实现缺陷)。
func validateAndApplyDesc(target object.Value, store object.OwnPropertyStore, key string, parsed parsedDesc) (object.PropertyDescriptor, object.Value) {
	existing, exists := store.OwnDescriptor(key)
	reject := object.NewTypeError("Cannot redefine property: %s", key)
	if !exists {
		if !object.IsExtensible(target) {
			return object.PropertyDescriptor{}, object.NewTypeError("Cannot define property %s: object is not extensible", key)
		}
		final := object.PropertyDescriptor{}
		if parsed.isAccessor() {
			final.Value = object.NewAccessor(accField(parsed.getter), accField(parsed.setter))
			final.Writable = false
		} else {
			if parsed.hasValue {
				final.Value = parsed.desc.Value
			} else {
				final.Value = object.UndefinedSingleton
			}
			final.Writable = parsed.desc.Writable
		}
		final.Enumerable = parsed.desc.Enumerable
		final.Configurable = parsed.desc.Configurable
		return final, nil
	}
	current := existing
	curAcc, curIsAcc := current.Value.(*object.Accessor)
	if !current.Configurable {
		if parsed.hasConfigurable && parsed.desc.Configurable {
			return current, reject
		}
		if parsed.hasEnumerable && parsed.desc.Enumerable != current.Enumerable {
			return current, reject
		}
		descIsAccessor := parsed.isAccessor()
		descIsGeneric := !descIsAccessor && !parsed.hasValue && !parsed.hasWritable
		if !descIsGeneric && curIsAcc != descIsAccessor {
			return current, reject
		}
		if !curIsAcc {
			if !current.Writable {
				if parsed.hasWritable && parsed.desc.Writable {
					return current, reject
				}
				if parsed.hasValue && !objectIs(parsed.desc.Value, current.Value) {
					return current, reject
				}
			}
		} else {
			// current 是访问器: get/set 只在 Desc 显式给出时才比较。
			if parsed.hasGet && !objectIs(accField(parsed.getter), accField(curAcc.Getter)) {
				return current, reject
			}
			if parsed.hasSet && !objectIs(accField(parsed.setter), accField(curAcc.Setter)) {
				return current, reject
			}
		}
	}
	// step 3: 以 current 为底, Desc 显式字段覆盖。
	final := current
	if parsed.isAccessor() {
		var g, s object.Value
		if curIsAcc {
			g, s = accField(curAcc.Getter), accField(curAcc.Setter)
		} else {
			g, s = object.UndefinedSingleton, object.UndefinedSingleton
		}
		if parsed.hasGet {
			g = accField(parsed.getter)
		}
		if parsed.hasSet {
			s = accField(parsed.setter)
		}
		final.Value = object.NewAccessor(g, s)
		final.Writable = false
	} else {
		if parsed.hasValue {
			final.Value = parsed.desc.Value
		}
		if parsed.hasWritable {
			final.Writable = parsed.desc.Writable
		}
	}
	if parsed.hasEnumerable {
		final.Enumerable = parsed.desc.Enumerable
	}
	if parsed.hasConfigurable {
		final.Configurable = parsed.desc.Configurable
	}
	return final, nil
}

// defineOneSymbolProperty 在符号键槽上按描述符定义一个属性。与字符串键
// 同一套 ToPropertyDescriptor / ValidateAndApply 校验 (T6)。
func defineOneSymbolProperty(obj object.SymbolPropertyStore, sym *object.Symbol, descVal object.Value, target object.Value) object.Value {
	parsed, errVal := toPropertyDescriptor(descVal)
	if errVal != nil {
		return errVal
	}
	existing, exists := obj.GetSymbolPropertyDescriptor(sym)
	nd := existing
	if !exists {
		nd = object.PropertyDescriptor{}
		if !object.IsExtensible(target) {
			return object.NewTypeError("Cannot define property: object is not extensible")
		}
	}
	reject := object.NewTypeError("Cannot redefine property: %s", sym.Description)
	existingAcc, existingIsAcc := nd.Value.(*object.Accessor)
	parsedAcc := parsed.isAccessor()
	if exists && !nd.Configurable {
		if parsed.hasConfigurable && parsed.desc.Configurable {
			return reject
		}
		if parsed.hasEnumerable && parsed.desc.Enumerable != nd.Enumerable {
			return reject
		}
		descIsGeneric := !parsedAcc && !parsed.hasValue && !parsed.hasWritable
		if !descIsGeneric && existingIsAcc != parsedAcc {
			return reject
		}
		if !existingIsAcc {
			if !nd.Writable {
				if parsed.hasWritable && parsed.desc.Writable {
					return reject
				}
				if parsed.hasValue && !objectIs(parsed.desc.Value, nd.Value) {
					return reject
				}
			}
		} else {
			if parsed.hasGet && !objectIs(accField(parsed.getter), accField(existingAcc.Getter)) {
				return reject
			}
			if parsed.hasSet && !objectIs(accField(parsed.setter), accField(existingAcc.Setter)) {
				return reject
			}
		}
	}
	if parsed.isAccessor() {
		var g, s object.Value
		if existingIsAcc {
			g, s = accField(existingAcc.Getter), accField(existingAcc.Setter)
		} else {
			g, s = object.UndefinedSingleton, object.UndefinedSingleton
		}
		if parsed.hasGet {
			g = accField(parsed.getter)
		}
		if parsed.hasSet {
			s = accField(parsed.setter)
		}
		nd.Value = object.NewAccessor(g, s)
		nd.Writable = false
	} else {
		if parsed.hasValue {
			nd.Value = parsed.desc.Value
		} else if !exists {
			nd.Value = object.UndefinedSingleton
		}
		if parsed.hasWritable {
			nd.Writable = parsed.desc.Writable
		}
	}
	if parsed.hasEnumerable {
		nd.Enumerable = parsed.desc.Enumerable
	}
	if parsed.hasConfigurable {
		nd.Configurable = parsed.desc.Configurable
	}
	obj.DefineOwnSymbolProperty(sym, nd)
	return nil
}

// defineOneProperty 按 property descriptor 定义一个属性。
// 访问器描述符 (get/set) 注册为访问器；数据描述符 (value/writable)
// 注册为数据属性。供 defineProperty / defineProperties 共用。
// descriptorFromJS 把 JS 描述符对象解析为内部 PropertyDescriptor
// (Object.defineProperty(globalThis, ...) 与 Reflect.defineProperty 用)。
// 非对象描述符抛 TypeError; 字段校验与混用拒绝统一走 toPropertyDescriptor。
func descriptorFromJS(descVal object.Value) (object.PropertyDescriptor, object.Value) {
	parsed, errVal := toPropertyDescriptor(descVal)
	if errVal != nil {
		return object.PropertyDescriptor{}, errVal
	}
	return parsedToDesc(parsed), nil
}

// parsedToDesc 把解析结果落成内部 PropertyDescriptor: 访问器描述符把
// getter/setter 打包进 Value; 数据描述符缺省 value 补 undefined。
func parsedToDesc(parsed parsedDesc) object.PropertyDescriptor {
	desc := parsed.desc
	if parsed.isAccessor() {
		desc.Value = object.NewAccessor(accField(parsed.getter), accField(parsed.setter))
		desc.Writable = false
	} else if !parsed.hasValue {
		desc.Value = object.UndefinedSingleton
	}
	return desc
}

// proxyDefinePropertyInvariant 校验 [[DefineOwnProperty]] trap 报 true 后
// 的 target 兼容性不变式 (10.5.7 step 25-29, targetdesc-* 族):
//   - target 无该属性且不可扩展 → TypeError;
//   - target 属性存在: 对 targetDesc 跑 ValidateAndApply (不落地),
//     任一违反 (不可配置属性报 configurable true / 值或访问器字段不兼容)
//     → TypeError。
func proxyDefinePropertyInvariant(p object.Value, key object.Value, parsed parsedDesc) object.Value {
	pxy, ok := p.(*object.Proxy)
	if !ok || pxy.Target == nil {
		return p
	}
	if sym, isSym := key.(*object.Symbol); isSym {
		if sp, ok2 := pxy.Target.(object.SymbolPropertyStore); ok2 {
			if _, exists := sp.GetSymbolPropertyDescriptor(sym); !exists {
				if !object.IsExtensible(pxy.Target) {
					return object.NewTypeError("Proxy 'defineProperty': trap reported a new property on a non-extensible target")
				}
				return p
			}
			// 符号键 target 描述符兼容性: 与字符串键同一校验逻辑,
			// 经字符串化路径不可用 —— 这里只校验"不可配置 → 报 true"。
			if td, exists2 := sp.GetSymbolPropertyDescriptor(sym); exists2 && !td.Configurable {
				if parsed.hasConfigurable && parsed.desc.Configurable {
					return object.NewTypeError("Proxy 'defineProperty': trap reported configurable true for a non-configurable target property")
				}
			}
		}
		return p
	}
	keyStr := toStr(key)
	store, ok2 := pxy.Target.(object.OwnPropertyStore)
	if !ok2 {
		return p
	}
	// settingConfigFalse: Desc 显式给出 configurable:false
	// (10.5.6 不变量的关键判据, 与 ValidateAndApplyOwnPropertyDescriptor
	// 的 settingConfigFalse 参数同义)。
	settingConfigFalse := parsed.hasConfigurable && !parsed.desc.Configurable
	td, exists := store.OwnDescriptor(keyStr)
	if !exists {
		if !object.IsExtensible(pxy.Target) {
			return object.NewTypeError("Proxy 'defineProperty': trap reported a new property on a non-extensible target")
		}
		if settingConfigFalse {
			return object.NewTypeError("Proxy 'defineProperty': trap reported a new non-configurable property on an extensible target")
		}
		return p
	}
	if settingConfigFalse && td.Configurable {
		return object.NewTypeError("Proxy 'defineProperty': trap reported configurable false for a configurable target property")
	}
	// settingConfigFalse 特例 (ValidateAndApply 6.2.6.1 step 2.c.v.2):
	// target 数据属性不可配置但可写时, Desc 显式把 writable 降为 false 仍
	// 是被禁的兼容性变更 (targetdesc-not-configurable-writable-desc-not-
	// writable 族)。
	if _, errVal := validateAndApplyDesc(pxy.Target, store, keyStr, parsed); errVal != nil {
		return object.NewTypeError("Proxy 'defineProperty': trap result is incompatible with the target property descriptor")
	}
	if settingConfigFalse {
		if _, tdIsAcc := td.Value.(*object.Accessor); !tdIsAcc && !td.Configurable && td.Writable && parsed.hasWritable && !parsed.desc.Writable {
			return object.NewTypeError("Proxy 'defineProperty': trap result is incompatible with the target property descriptor")
		}
	}
	return p
}

// defineOneProperty 按 property descriptor 在任意 OwnPropertyStore 上定义
// 一个属性: 访问器描述符 (get/set) 注册为访问器；数据描述符
// (value/writable) 注册为数据属性。供 defineProperty / defineProperties
// 共用 (普通对象 / 数组 / 函数类一视同仁 —— 各类型的描述符落点由
// OwnPropertyStore.DefineOwn 负责)。
// 完整走 ToPropertyDescriptor (字段校验/混用拒绝) + ValidateAndApply
// (不可配置兼容性、±0 SameValue、不可扩展新属性) —— T6 的两处规范收口。
// target 用于可扩展性判定 (store 自身可能不带该状态)。
func defineOneProperty(target object.Value, store object.OwnPropertyStore, key string, descVal object.Value) object.Value {
	// 数组专属: "length" 走 ArraySetLength (规范 10.4.2.1); 越界索引要求
	// 数组可扩展且 length 可写 (rFXXbq: defineProperty length/索引族)。
	if arr, ok := store.(*object.Array); ok {
		if key == "length" {
			return defineArrayLengthDesc(arr, descVal)
		}
		if idx, err := strconv.Atoi(key); err == nil && idx >= 0 && idx >= len(arr.Elements) {
			if !arr.IsExtensible() || arr.NonWritableLength {
				return object.NewTypeError("Cannot define property %s: array length is non-writable or array is non-extensible", key)
			}
			// 定义索引 >= len 会按规范把 length 增长到 idx+1 —— 密实表示
			// 无法物化超过实现上限的长度 (无稀疏数组), 如实报 RangeError
			// 快失败 (15.2.3.6-4-183 / 15.2.3.7-6-a-179 族此前在此挂死)。
			if idx >= object.MaxDenseArrayElements {
				return object.NewRangeError("array index %s exceeds implementation limit", key)
			}
		}
	}
	if !object.IsObjectValue(descVal) {
		// 规范: ToPropertyDescriptor 对非对象 (原始值) 抛 TypeError。
		return object.NewTypeError("Property description must be an object")
	}
	parsed, errVal := toPropertyDescriptor(descVal)
	if errVal != nil {
		return errVal
	}
	// TypedArray 规范数值索引键: exotic [[DefineOwnProperty]] (10.7.8.3) ——
	// 无效索引 / 访问器描述符 / 收窄 writable-enumerable-configurable →
	// 失败 (Object.defineProperty 转 TypeError, Reflect.defineProperty 转
	// false); 这类键绝不落普通描述符存储。非规范索引键 ("1.0"/"+1"/"foo")
	// 继续走下方普通流程。
	if ta, ok := store.(*object.TypedArray); ok {
		if f, isCanonical := object.CanonicalNumericIndexString(key); isCanonical {
			okSet, errV := ta.DefineOwnIndexedE(f, taDescFromParsed(parsed))
			if errV != nil {
				return errV
			}
			if !okSet {
				return object.NewTypeError("Cannot define property %s: invalid descriptor for typed array element", key)
			}
			return nil
		}
	}
	final, errVal := validateAndApplyDesc(target, store, key, parsed)
	if errVal != nil {
		return errVal
	}
	if !store.DefineOwn(key, final) {
		// 实现了 OwnPropertyStore 却拒绝该键: 函数类内部字段等 —— 规范的
		// [[DefineOwnProperty]] 对普通对象不会失败, 这里如实上抛。
		return object.NewTypeError("Cannot redefine property: %s", key)
	}
	return nil
}

// toUint32Float 实现 ToUint32 (供数组 length 校验)。
func toUint32Float(f float64) float64 {
	if math.IsNaN(f) {
		return 0
	}
	if f <= -1e18 || f >= 1e18 {
		// 超出精度/巨大值: 规范用 int32 位模式取模, 这里用 2^32 取模近似
		// (对 2^53 内的整数值精确)。
		m := math.Mod(math.Trunc(f), 4294967296)
		if m < 0 {
			m += 4294967296
		}
		return m
	}
	m := math.Mod(math.Trunc(f), 4294967296)
	if m < 0 {
		m += 4294967296
	}
	return m
}

// defineArrayLengthDesc 实现 ArraySetLength: Object.defineProperty(arr,
// "length", desc) 的语义 (截断/增长/RangeError/不可写 length)。
// get 为描述符字段读取器 (HasProperty+Get 语义)。
func defineArrayLengthDesc(arr *object.Array, descVal object.Value) object.Value {
	oldLen := len(arr.Elements)
	newLen := oldLen
	hasNewLen := false
	// ToPropertyDescriptor/ArraySetLength: value 字段存在 (即使 undefined)
	// 即触发长度变更; ToUint32(value) ≠ ToNumber(value) → RangeError。
	if v, found := descVal.GetProperty("value"); found {
		num, errVal := toNumberViaPrimitive(v)
		if errVal != nil {
			return errVal
		}
		u := toUint32Float(num)
		if u != num {
			return object.NewRangeError("Invalid array length")
		}
		newLen = int(u)
		hasNewLen = true
	}
	// length 恒不可配置、不可枚举: 显式写 true → TypeError。
	if v, found := descVal.GetProperty("enumerable"); found && toBool(v) {
		return object.NewTypeError("Cannot redefine property: length")
	}
	if v, found := descVal.GetProperty("configurable"); found && toBool(v) {
		return object.NewTypeError("Cannot redefine property: length")
	}
	// 访问器描述符: length 是不可配置的数据属性 → TypeError
	if _, hasGet := descVal.GetProperty("get"); hasGet {
		return object.NewTypeError("Cannot redefine property: length")
	}
	if _, hasSet := descVal.GetProperty("set"); hasSet {
		return object.NewTypeError("Cannot redefine property: length")
	}
	newWritable := !arr.NonWritableLength
	if v, found := descVal.GetProperty("writable"); found {
		newWritable = toBool(v)
	}
	// 现存 length 不可写时, 新描述符也不得把它改回可写。
	if v, found := descVal.GetProperty("writable"); found && toBool(v) && arr.NonWritableLength {
		return object.NewTypeError("Cannot redefine property: length")
	}
	if !hasNewLen {
		arr.NonWritableLength = !newWritable
		return nil
	}
	if newLen >= oldLen {
		// 增长: 现存 length 不可写时 newLen > oldLen 失败; 相等允许
		// (规范 15.2.3.6-4-163)。
		if arr.NonWritableLength && newLen > oldLen {
			return object.NewTypeError("Cannot redefine property: length")
		}
		// 密实表示无法物化超过实现上限的长度 (没有稀疏数组), 如实报
		// RangeError 快失败 (15.2.3.6-4-154 族此前在此 append 亿级元素挂死)。
		if newLen > object.MaxDenseArrayElements {
			return object.NewRangeError("array length exceeds implementation limit")
		}
		for len(arr.Elements) < newLen {
			arr.Elements = append(arr.Elements, nil) // 增长产生空洞而非 undefined 属性
		}
		arr.NonWritableLength = !newWritable
		return nil
	}
	// 收缩: 现存 length 不可写 → TypeError (规范 15.2.3.6-4-164);
	// 从高位向低位逐个 [[Delete]]; 遇到不可配置元素停在 j+1 ——
	// 规范 OrdinaryDefineOwnProperty (数组 length 派生) 的 newLenFail:
	// 删除失败一律 reject (TypeError), 且不得把 length 写成不可写
	// (15.2.3.6-4-116 / -4-168 族: 此前静默部分截断且强写 NonWritableLength)。
	if arr.NonWritableLength {
		return object.NewTypeError("Cannot redefine property: length")
	}
	limit := newLen
	newLenFail := false
	for j := oldLen - 1; j >= newLen; j-- {
		if !arr.DeleteOwn(strconv.Itoa(j)) {
			limit = j + 1
			newLenFail = true
			break
		}
	}
	arr.TruncateTo(limit)
	arr.DropDescsFrom(limit)
	if newLenFail {
		return object.NewTypeError("Cannot redefine property: length")
	}
	arr.NonWritableLength = !newWritable
	return nil
}

// groupByImpl 实现 Object.groupBy / Map.groupBy 的共同逻辑。
// useMap=false 返回普通对象 (键经 ToString)，true 返回 Map (键保持原值)。
func groupByImpl(args []object.Value, useMap bool) object.Value {
	if len(args) < 2 || !object.IsCallable(args[1]) {
		return object.NewTypeError("groupBy: callback must be a function")
	}
	callback := args[1]
	result := object.NewMap()
	if !useMap {
		result = object.NewMap() // 先收集到 Map，最后按需转为对象
	}
	var iterObj object.Value = args[0]
	var next func() (object.Value, bool)
	var ok bool
	// 保留迭代器对象本身 (IteratorClose 必须在 iterator 而非 iterable 上调
	// return, groupBy/closes-iterator 族)。
	if o, isObj := args[0].(*object.Object); isObj {
		if sym := object.GetGlobalSymbol("Symbol.iterator"); sym != nil {
			if fn, found := o.GetSymbolProperty(sym); found && object.IsCallable(fn) {
				it := object.CallFunction(fn, o)
				if thrown := callbackThrown(); thrown != nil {
					return thrown
				}
				if object.IsObjectValue(it) {
					if n2, ok2 := object.IteratorNextFrom(it); ok2 {
						iterObj, next, ok = it, n2, true
					}
				}
			}
		}
	}
	if !ok {
		next, ok = object.Iterate(args[0])
		iterObj = args[0]
	}
	if !ok {
		return object.NewTypeError("groupBy: first argument is not iterable")
	}
	i := 0
	for {
		item, done := next()
		// next()/value getter 抛错 (iterator-next-throws 族): IteratorClose
		// 后如实上抛, 此前抛错被吞成 done, 用例假通过; 无限循环时挂死。
		if thrown := callbackThrown(); thrown != nil {
			object.CloseIterator(iterObj)
			return thrown
		}
		if done {
			break
		}
		key := object.CallFunction(callback, object.UndefinedSingleton, item, object.NewInt(int64(i)))
		if thrown := callbackThrown(); thrown != nil {
			object.CloseIterator(iterObj)
			return thrown
		}
		i++
		// 追加到该键的组
		entryMap := result
		var groupKey object.Value = key
		if !useMap {
			kv, errVal := toPropertyKeyValue(key)
			if errVal != nil {
				object.CloseIterator(iterObj)
				return errVal
			}
			groupKey = kv
		}
		existing, found := entryMap.Get(groupKey)
		if found {
			if arr, isArr := existing.(*object.Array); isArr {
				arr.Elements = append(arr.Elements, item)
				continue
			}
		}
		entryMap.Set(groupKey, object.NewArray([]object.Value{item}))
	}
	if useMap {
		return result
	}
	// Map → 普通对象 (Object.groupBy 结果 [[Prototype]] 为 null, 19.2.1.2)
	obj := object.NewObject()
	for _, entry := range result.Entries {
		obj.SetProperty(toStr(entry.Key), entry.Value)
	}
	return obj
}

// toUint16E 实现规范 ToUint16 (§7.1.7): ToNumber 异常传播; NaN / ±0 / ±∞
// 结果为 +0; 其余截断后对 2^16 取模 (负数落入 [0, 65535])。
func toUint16E(v object.Value) (uint16, object.Value) {
	f, errVal := toFloatE(v)
	if errVal != nil {
		return 0, errVal
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f == 0 {
		return 0, nil
	}
	m := math.Mod(math.Trunc(f), 65536)
	if m < 0 {
		m += 65536
	}
	return uint16(m), nil
}
