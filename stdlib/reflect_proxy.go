package stdlib

import (
	"math"
	"strconv"

	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// unwrapProxyChain 沿 [[ProxyTarget]] 链剥到最内层真实对象。
// reflectProxyTrap 已确认整条链上均无对应 trap (且无 revoked / 不可调用
// trap), 此时规范语义是把操作转发给最内层 target —— 只剥一层会把内层
// Proxy 误当普通对象直接读属性, 漏掉其自身 [[GetOwnProperty]]/[[Set]] 等
// 内部方法 (trap-is-missing/null/undefined-target-is-proxy 族)。
func unwrapProxyChain(v object.Value) object.Value {
	for {
		p, ok := v.(*object.Proxy)
		if !ok || p.Target == nil {
			return v
		}
		v = p.Target
	}
}

// setupReflectProxy 设置 Reflect 全局对象和 Proxy 构造器。
//
// Reflect: 提供与 Proxy trap 对应的反射方法，直接操作目标对象。
//   - Reflect.get / set / has / deleteProperty
//   - Reflect.getPrototypeOf / setPrototypeOf
//   - Reflect.ownKeys / isExtensible
//   - Reflect.apply / construct
//
// Proxy: 包装目标对象，通过 handler 上的 trap 拦截操作。
//
//	这里只负责创建代理。trap 的转发由 vm 包在属性访问/调用时完成。
func setupReflectProxy(env *runtime.Environment, reg *object.RealmRegistry) {
	// ===== Proxy =====
	proxyFn := object.NewBuiltin("Proxy", func(args ...object.Value) object.Value {
		if len(args) < 2 {
			return object.NewTypeError("Proxy constructor requires 2 arguments")
		}
		target := args[0]
		handler := args[1]
		if target == nil || handler == nil {
			return object.NewTypeError("Cannot create proxy with a non-object as target or handler")
		}
		p, err := object.NewProxy(target, handler)
		if err != nil {
			return err
		}
		return p
	})

	// Proxy.revocable(target, handler): 返回 { proxy, revoke }
	proxyFn.Properties = map[string]object.Value{
		"revocable": object.NewBuiltin("revocable", func(args ...object.Value) object.Value {
			if len(args) < 2 {
				return object.NewTypeError("Proxy.revocable requires 2 arguments")
			}
			p, err := object.NewProxy(args[0], args[1])
			if err != nil {
				return err
			}
			// 简化: revoke 标记代理已撤销，撤销后操作抛 TypeError。
			// revocation function 是匿名内建: name="" 且无 [[Construct]]
			// (revocation-function-name / -not-a-constructor 族, T4/T5)。
			// 名单按 "revoke" 登记, 注册名先用它匹配名单再清空 Name。
			revoke := object.NewBuiltin("revoke", func(args ...object.Value) object.Value {
				p.IsRevoked = true
				return object.UndefinedSingleton
			})
			revoke.Name = ""
			res := object.NewObject()
			res.SetProperty("proxy", p)
			res.SetProperty("revoke", revoke)
			return res
		}),
	}

	env.Declare("Proxy", proxyFn, false)

	// ===== Reflect =====
	reflectObj := object.NewObject()
	setNamespaceProto(reflectObj, reg)
	// %Reflect%[@@toStringTag] = "Reflect" —— 命名空间对象的品牌标签。
	setToStringTag(reflectObj, "Reflect")
	//
	// 下面 13 个方法用**裸名**注册 (NewBuiltin("get") 而非
	// "Reflect.get")。BuiltinFunction.Name 就是函数对象的 name 自有属性,
	// 规范里 Reflect.* 的 name 是裸名 ("get"/"set"/...), 限定名只用于错误
	// 文案 (下方 reflectTargetArg 的字面量仍是 "Reflect.get", 不受影响)。
	// 此前用限定名导致 13 个 Reflect/*/name.js 用例退潮。NewBuiltin 的
	// nonConstructableBuiltins 名单按裸名登记且支持 "'." 后缀回退, 两种
	// 写法的 [[Construct]] 判定一致, 改裸名不改变可构造性。

	// ===== proxy trap 分发公共段 (T5 r8dXes) =====
	// reflectProxyTrap 对 proxy 目标做 GetMethod(handler, trapName) 语义分发:
	//   非 proxy            → (nil, false, nil): 调用方走原有 target 路径;
	//   revoked             → TypeError (所有内部方法共享);
	//   trap 存在不可调用   → TypeError "'%s' trap must be callable"
	//                         (trap-is-not-callable 族此前被静默吞掉);
	//   trap 不存在         → (nil, false, nil): 调用方转发 target;
	//   trap 可调用         → 调用 trap (this 绑 handler), trap 内异常经
	//                         回调桥由 VM 的 checkCallbackErr 重抛。
	// 注意: 这里不做不变式校验 (invariant 族单列), 只做 GetMethod + 转发。
	// trap 的首参一律是 [[ProxyTarget]] (规范 Proxy 内部方法语义) ——
	// 由 helper 注入, 调用点只传其余参数。此前调用点误传 proxy 本身,
	// trap 里再操作 proxy 会无限递归 (not-extensible-target-same-target-
	// prototype 退潮的直接根因)。
	//
	// 嵌套 target 转发 (trap-is-null/undefined/missing-target-is-proxy 族):
	// 外层 trap 缺失且 target 仍是 proxy 时, 逐层深入内层 handler —— trap
	// 首参始终是**当场那层** proxy 的 target。循环出口: 非 proxy (调用方走
	// 原 target 路径) / 某层 trap 命中 / 某层 revoked。
	reflectProxyTrap := func(v object.Value, trapName string, args ...object.Value) (object.Value, bool, object.Value) {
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
			if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
				return nil, true, ev
			}
			return res, true, nil
		}
	}

	// Reflect.get(target, key, receiver?) — 读取目标属性
	reflectObj.SetBuiltinProperty("get", object.NewBuiltin("get", func(args ...object.Value) object.Value {
		target, errVal := reflectTargetArg(args, "Reflect.get")
		if errVal != nil {
			return errVal
		}
		if len(args) < 2 {
			return object.NewTypeError("Reflect.get: property key is required")
		}
		// 规范 26.1.6 step 2: ? ToPropertyKey(propertyKey) —— 对象键的
		// @@toPrimitive/toString 抛出必须原样传播 (Symbol 保留为符号键)。
		keyVal, errVal := toPropertyKeyValue(args[1])
		if errVal != nil {
			return errVal
		}
		key := reflectKeyString(keyVal)
		var receiver object.Value = args[0]
		if len(args) > 2 {
			receiver = args[2]
		}
		// proxy: get trap 分发 (GetMethod 语义); 无 trap 时沿 target 转发
		if res, handled, errVal := reflectProxyTrap(target, "get", keyVal, receiver); errVal != nil {
			return errVal
		} else if handled {
			if res == nil {
				return object.UndefinedSingleton
			}
			return res
		}
		// 代理通过 VM 转发 get trap；这里 Reflect 直接读取目标
		if _, ok := target.(*object.Proxy); ok {
			target = unwrapProxyChain(target)
		}
		// Symbol 键: GetProperty 只接受字符串键, 必须走符号链查找
		// (LookupSymbolPropertyDescriptorChain), 否则 Reflect.get(obj, Symbol.iterator)
		// 会按 "Symbol(Symbol.iterator)" 字符串查不到而返回 undefined ——
		// proxy get trap 中 Reflect.get(target, propKey, receiver) 的常规写法
		// 会因此把 Symbol 属性全部读丢 (Iterator/zipKeyed iterables-iteration 等)。
		if sym, isSym := keyVal.(*object.Symbol); isSym {
			desc, found := object.LookupSymbolPropertyDescriptorChain(target, sym)
			if !found || desc.Value == nil {
				return object.UndefinedSingleton
			}
			if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
				if acc.Getter != nil && object.IsCallable(acc.Getter) {
					v := object.CallFunction(acc.Getter, receiver)
					if thr := callbackThrown(); thr != nil {
						return thr
					}
					if v == nil {
						return object.UndefinedSingleton
					}
					return v
				}
				return object.UndefinedSingleton
			}
			return desc.Value
		}
		var val object.Value
		var found bool
		if gr, ok := target.(interface {
			GetPropertyWithReceiver(string, object.Value) (object.Value, bool)
		}); ok {
			val, found = gr.GetPropertyWithReceiver(key, receiver)
		} else {
			val, found = target.GetProperty(key)
		}
		if !found {
			return object.UndefinedSingleton
		}
		// 模块命名空间未初始化绑定: NamespaceGet 返回 ForceThrow ReferenceError
		// 值, 必须作为错误抛出而不是当成属性值返回。
		if e, isErr := val.(*object.Error); isErr && e.ForceThrow {
			return e
		}
		return val
	}))

	// Reflect.set(target, key, value, receiver?) — 写入目标属性
	reflectObj.SetBuiltinProperty("set", object.NewBuiltin("set", func(args ...object.Value) object.Value {
		target, errVal := reflectTargetArg(args, "Reflect.set")
		if errVal != nil {
			return errVal
		}
		if len(args) < 2 {
			return object.NewTypeError("Reflect.set: property key is required")
		}
		// 规范 26.1.13 step 2: key = ? ToPropertyKey(propertyKey)
		keyVal, errVal := toPropertyKeyValue(args[1])
		if errVal != nil {
			return errVal
		}
		key := reflectKeyString(keyVal)
		// V 可省略 (缺省 undefined): Reflect.set(obj, key) 合法。
		val := object.Value(object.UndefinedSingleton)
		if len(args) > 2 {
			val = args[2]
		}
		var receiver object.Value = args[0]
		if len(args) > 3 {
			receiver = args[3]
		}
		// proxy: set trap 分发; trap 返回 falsy → Reflect.set 返回 false
		if res, handled, errVal := reflectProxyTrap(target, "set", keyVal, val, receiver); errVal != nil {
			return errVal
		} else if handled {
			return object.NewBoolean(object.IsTruthyValue(res))
		}
		if _, ok := target.(*object.Proxy); ok {
			target = unwrapProxyChain(target)
		}
		// TypedArray: [[Set]] (10.7.8.5)。receiver 不是 target 时走
		// OrdinarySet 语义: 无效规范数值索引直接返回 true (不转换值,
		// 也不写 receiver/prototype); 有效索引按 receiver 的类型创建/更新
		// 自有属性。
		if ta, ok := target.(*object.TypedArray); ok {
			if sym, isSym := keyVal.(*object.Symbol); isSym {
				if receiver == object.Value(ta) {
					return object.NewBoolean(ta.SetSymbolPropertyResult(sym, val))
				}
				okSet, errVal := reflectSetDataOnReceiver(keyVal, val, receiver)
				if errVal != nil {
					return errVal
				}
				return object.NewBoolean(okSet)
			} else if f, isCanonical := object.CanonicalNumericIndexString(key); isCanonical {
				// ES2026 immutable buffer: 规范 [[Set]] 在区分 receiver 之前
				// 就返回 false (不做值转换、不写 receiver)。
				if ta.Buffer != nil && ta.Buffer.Immutable {
					return object.FalseSingleton
				}
				if receiver == object.Value(ta) {
					okSet, errVal := ta.SetOwnE(key, val)
					if errVal != nil {
						return errVal
					}
					return object.NewBoolean(okSet)
				}
				if !ta.IsValidIntegerIndex(f) {
					return object.TrueSingleton
				}
				okSet, errVal := reflectSetDataOnReceiver(keyVal, val, receiver)
				if errVal != nil {
					return errVal
				}
				return object.NewBoolean(okSet)
			}
			if receiver != object.Value(ta) {
				okSet, errVal := reflectSetDataOnReceiver(keyVal, val, receiver)
				if errVal != nil {
					return errVal
				}
				return object.NewBoolean(okSet)
			}
			okSet, errVal := ta.SetOwnE(key, val)
			if errVal != nil {
				return errVal
			}
			return object.NewBoolean(okSet)
		}
		// 普通对象/数组/函数类: 规范 9.1.9 OrdinarySet(O, P, V, Receiver)。
		okSet, errVal2 := reflectOrdinarySet(target, keyVal, val, receiver)
		if errVal2 != nil {
			return errVal2
		}
		return object.NewBoolean(okSet)
	}))

	// Reflect.has(target, key) — 检查属性是否存在 (含原型链)
	reflectObj.SetBuiltinProperty("has", object.NewBuiltin("has", func(args ...object.Value) object.Value {
		target, errVal := reflectTargetArg(args, "Reflect.has")
		if errVal != nil {
			return errVal
		}
		if len(args) < 2 {
			return object.NewTypeError("Reflect.has: property key is required")
		}
		keyVal, errVal := toPropertyKeyValue(args[1])
		if errVal != nil {
			return errVal
		}
		key := reflectKeyString(keyVal)
		// proxy: has trap 分发
		if res, handled, errVal := reflectProxyTrap(target, "has", keyVal); errVal != nil {
			return errVal
		} else if handled {
			return object.NewBoolean(object.IsTruthyValue(res))
		}
		if _, ok := target.(*object.Proxy); ok {
			target = unwrapProxyChain(target)
		}
		// TypedArray: [[HasProperty]] —— 规范数值索引按 IsValidIntegerIndex
		// 裁决 (越界/-0/非整数 → false), 其余键 Ordinary 自有 + 原型链。
		if ta, ok := target.(*object.TypedArray); ok {
			if sym, isSym := keyVal.(*object.Symbol); isSym {
				_, found := ta.GetSymbolPropertyDescriptor(sym)
				return object.NewBoolean(found)
			}
			return object.NewBoolean(ta.HasProperty(key))
		}
		// 模块命名空间: 导出的字符串键恒 has (含未初始化绑定), 符号键只有
		// @@toStringTag 存在; 不能走 GetProperty (会提前触发 ReferenceError)。
		if o, ok := target.(*object.Object); ok && o.Namespace != nil {
			if sym, isSym := keyVal.(*object.Symbol); isSym {
				return object.NewBoolean(o.HasOwnSymbolProperty(sym))
			}
			_, found, _ := o.Namespace.NamespaceLookup(key)
			return object.NewBoolean(found)
		}
		// Symbol 键: 沿原型链查符号属性 (含原型链上的内建符号成员)。
		if sym, isSym := keyVal.(*object.Symbol); isSym {
			_, found := object.LookupSymbolPropertyDescriptorChain(target, sym)
			return object.NewBoolean(found)
		}
		_, found := target.GetProperty(key)
		// Array.GetProperty 对任意数字索引都返回 (undefined, true)，
		// 会让 Reflect.has(arr, "999") 恒为 true。需按索引范围修正。
		if found {
			if arr, ok := target.(*object.Array); ok {
				if idx, err := strconv.Atoi(key); err == nil {
					found = idx >= 0 && idx < len(arr.Elements)
				}
			}
		}
		return object.NewBoolean(found)
	}))

	// Reflect.deleteProperty(target, key) — 删除自有属性
	reflectObj.SetBuiltinProperty("deleteProperty", object.NewBuiltin("deleteProperty", func(args ...object.Value) object.Value {
		target, errVal := reflectTargetArg(args, "Reflect.deleteProperty")
		if errVal != nil {
			return errVal
		}
		if len(args) < 2 {
			return object.NewTypeError("Reflect.deleteProperty: property key is required")
		}
		keyVal, errVal := toPropertyKeyValue(args[1])
		if errVal != nil {
			return errVal
		}
		key := reflectKeyString(keyVal)
		// proxy: deleteProperty trap 分发
		if res, handled, errVal := reflectProxyTrap(target, "deleteProperty", keyVal); errVal != nil {
			return errVal
		} else if handled {
			// [[Delete]] 不变量 (10.5.7 step 14-15): trap 报 true 但 target
			// 自有属性不可配置 → TypeError。
			if p, isP := target.(*object.Proxy); isP && object.IsTruthyValue(res) {
				if sym, isSym := keyVal.(*object.Symbol); isSym {
					if sp, ok2 := p.Target.(object.SymbolPropertyStore); ok2 {
						if td, found := sp.GetSymbolPropertyDescriptor(sym); found && !td.Configurable {
							return object.NewTypeError("proxy 'deleteProperty': target property is non-configurable")
						}
					}
				} else if store, ok2 := p.Target.(object.OwnPropertyStore); ok2 {
					if td, found := store.OwnDescriptor(key); found && !td.Configurable {
						return object.NewTypeError("proxy 'deleteProperty': target property is non-configurable")
					}
				}
			}
			return object.NewBoolean(object.IsTruthyValue(res))
		}
		if _, ok := target.(*object.Proxy); ok {
			target = unwrapProxyChain(target)
		}
		// Symbol 键: 按 [[Delete]] 语义查自有描述符 (不存在 → true;
		// 不可配置 → false; 可配置 → 删除符号槽)。
		if sym, isSym := keyVal.(*object.Symbol); isSym {
			if o, ok := target.(*object.Object); ok {
				return object.NewBoolean(o.DeleteSymbolProperty(sym))
			}
			if dec, ok := target.(interface {
				DeleteSymbolProperty(*object.Symbol) bool
			}); ok {
				// 类型化数组符号键恒可配置 (规范 10.7.8.6)。
				if sp, ok2 := target.(object.SymbolPropertyStore); ok2 {
					if d, found := sp.GetSymbolPropertyDescriptor(sym); found && !d.Configurable {
						return object.FalseSingleton
					}
				}
				return object.NewBoolean(dec.DeleteSymbolProperty(sym))
			}
			if _, ok := target.(object.SymbolPropertyStore); ok {
				return object.TrueSingleton
			}
			return object.TrueSingleton
		}
		// 走 DeleteProperty 而不是直接 delete map: 后者会漏掉
		// Object.InsertOrder 的清理，导致键重新加入后顺序错乱。
		switch t := target.(type) {
		case *object.Object:
			return object.NewBoolean(t.DeleteProperty(key))
		case *object.Array:
			if idx, err := strconv.Atoi(key); err == nil &&
				idx >= 0 && idx < len(t.Elements) {
				t.Elements[idx] = object.UndefinedSingleton
			}
			return object.TrueSingleton
		case *object.TypedArray:
			return object.NewBoolean(t.DeleteOwn(key))
		}
		return object.TrueSingleton
	}))

	// Reflect.getPrototypeOf(target) — 获取原型
	reflectObj.SetBuiltinProperty("getPrototypeOf", object.NewBuiltin("getPrototypeOf", func(args ...object.Value) object.Value {
		if len(args) < 1 {
			return object.NullSingleton
		}
		target := args[0]
		// 规范 26.1.8 step 2: ? RequireObjectCoercible; step 3: 若 Type(target)
		// 非 Object 抛 TypeError —— Reflect 不做 ToObject (与 Object.getPrototypeOf
		// 的分野; target-is-not-object-throws / target-is-symbol-throws, B8 rm4Zcc)。
		switch target.(type) {
		case *object.Null, *object.Undefined, *object.Number, *object.String,
			*object.Boolean, *object.Symbol, *object.BigInt:
			return object.NewTypeError("Reflect.getPrototypeOf: target must be an object")
		}
		// proxy: getPrototypeOf trap 分发; 结果必须是对象或 null
		if res, handled, errVal := reflectProxyTrap(target, "getPrototypeOf"); errVal != nil {
			return errVal
		} else if handled {
			if res == nil || res == object.UndefinedSingleton || res == object.NullSingleton {
				return object.NullSingleton
			}
			if !object.IsObjectLike(res) {
				return object.NewTypeError("'getPrototypeOf' trap must return an object or null")
			}
			return res
		}
		if _, ok := target.(*object.Proxy); ok {
			target = unwrapProxyChain(target)
		}
		switch t := target.(type) {
		case *object.Object:
			return t.Proto
		case *object.Array:
			return t.GetProto()
		// Promise 实例的 [[Prototype]] = %Promise.prototype% (rj9MwH)。
		// 与 Object.getPrototypeOf 同一缺口: 缺这条分支会退化成 null。
		case *object.Promise:
			return t.GetProto()
		}
		// 函数对象 (Closure/BuiltinFunction/BuiltinMethod) 的 [[Prototype]]。
		if fp := object.FuncPrototypeOf(target); fp != nil {
			return fp
		}
		// 兜底: 鸭子类型入口 `GetProto() Value` (Temporal 各类型等)。
		if ph, ok := target.(interface{ GetProto() object.Value }); ok {
			if p := ph.GetProto(); p != nil {
				return p
			}
		}
		return object.NullSingleton
	}))

	// Reflect.setPrototypeOf(target, proto) — 设置原型
	reflectObj.SetBuiltinProperty("setPrototypeOf", object.NewBuiltin("setPrototypeOf", func(args ...object.Value) object.Value {
		if len(args) < 2 || !object.IsObjectValue(args[0]) {
			return object.NewTypeError("Reflect.setPrototypeOf called on non-object")
		}
		proto := args[1]
		if _, isNull := proto.(*object.Null); !isNull && !object.IsObjectValue(proto) {
			return object.NewTypeError("Reflect.setPrototypeOf: proto must be an object or null")
		}
		if proto == nil || isNullValue(proto) {
			proto = object.NullSingleton
		}
		status, errVal := setPrototypeViaInternal(args[0], proto)
		if errVal != nil {
			return errVal
		}
		return object.NewBoolean(status)
	}))

	// Reflect.ownKeys(target) — 返回自有属性键数组
	reflectObj.SetBuiltinProperty("ownKeys", object.NewBuiltin("ownKeys", func(args ...object.Value) object.Value {
		// 规范 26.1.11 step 1: Type(target) 非 Object → TypeError。
		target, errVal := reflectTargetArg(args, "Reflect.ownKeys")
		if errVal != nil {
			return errVal
		}
		// proxy: ownKeys trap 分发; 结果 CreateListFromArrayLike
		if res, handled, errVal := reflectProxyTrap(target, "ownKeys"); errVal != nil {
			return errVal
		} else if handled {
			if arr, ok := res.(*object.Array); ok {
				return object.NewArray(arr.Elements)
			}
			return object.NewTypeError("'ownKeys' trap must return an array")
		}
		if _, ok := target.(*object.Proxy); ok {
			target = unwrapProxyChain(target)
		}
		var keys []object.Value
		switch t := target.(type) {
		case *object.Object:
			for _, k := range t.Keys() {
				keys = append(keys, object.NewString(k))
			}
		default:
			// 统一自有属性接口: 数组 (跳过洞、索引升序 + length + 额外键)、
			// 原始值包装 (String 索引/length)、函数类与全局对象。
			if store, ok := target.(object.OwnPropertyStore); ok {
				for _, k := range store.OwnKeys() {
					keys = append(keys, object.NewString(k))
				}
			}
		}
		// Symbol 键按插入顺序附在字符串键之后 (OrdinaryOwnPropertyKeys 末段)。
		if sp, ok := target.(object.SymbolPropertyStore); ok {
			for _, sym := range sp.SymbolKeys() {
				keys = append(keys, sym)
			}
		}
		return object.NewArray(keys)
	}))

	// Reflect.isExtensible(target) — 检查是否可扩展
	reflectObj.SetBuiltinProperty("isExtensible", object.NewBuiltin("isExtensible", func(args ...object.Value) object.Value {
		// 规范 26.1.10 step 1: Type(target) 非 Object → TypeError。
		target, errVal := reflectTargetArg(args, "Reflect.isExtensible")
		if errVal != nil {
			return errVal
		}
		// proxy: isExtensible trap 分发
		if res, handled, errVal := reflectProxyTrap(target, "isExtensible"); errVal != nil {
			return errVal
		} else if handled {
			return object.NewBoolean(object.IsTruthyValue(res))
		}
		if _, ok := target.(*object.Proxy); ok {
			target = unwrapProxyChain(target)
		}
		return object.NewBoolean(object.IsExtensible(target))
	}))

	// Reflect.apply(fn, thisArg, argsArray) — 以 thisArg 调用 fn
	reflApply := object.NewBuiltin("apply", func(args ...object.Value) object.Value {
		// 规范 26.1.1 step 1: IsCallable(target) 为假 → TypeError。
		if len(args) < 1 || !object.IsCallable(args[0]) {
			return throwFromCtor(object.NewTypeError("Reflect.apply: target is not callable"))
		}
		fn := args[0]
		var thisArg object.Value = object.UndefinedSingleton
		if len(args) > 1 {
			thisArg = args[1]
		}
		var argsListArg object.Value = object.UndefinedSingleton
		if len(args) > 2 {
			argsListArg = args[2]
		}
		// 规范 step 3: CreateListFromArrayLike(argumentsList) —— 类数组对象
		// (函数/包装对象/带 length getter 的对象) 也要逐索引读取。
		callArgs, errVal := createListFromArrayLike(argsListArg)
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		res := object.CallFunction(fn, thisArg, callArgs...)
		if thrown := callbackThrown(); thrown != nil {
			return throwFromCtor(thrown)
		}
		return res
	})
	// 目标可合法返回 Error 对象 (如 Reflect.apply(Error, undefined, ['x']))
	reflApply.ReturnIsValue = true
	reflectObj.SetBuiltinProperty("apply", reflApply)

	// Reflect.construct(target, argsArray[, newTarget]) — 以构造方式调用
	// ReturnIsValue: 合法构造结果可以是 *Error 对象 (跨 realm / 自定义
	// newTarget 构造 Error 族), 不能当作抛出信号; 真正的错误一律经
	// throwFromCtor 打 ForceThrow 标记 (或解包回调桥原始抛值)。
	reflConstruct := object.NewBuiltin("construct", func(args ...object.Value) object.Value {
		if len(args) < 1 || !object.IsConstructor(args[0]) {
			return throwFromCtor(object.NewTypeError("Reflect.construct: target is not a constructor"))
		}
		fn := args[0]
		// newTarget 省略时等于 target (规范 26.1.2 step 2-3: IsConstructor 校验在
		// CreateListFromArrayLike 之前)。
		newTarget := fn
		if len(args) > 2 && args[2] != nil && !isUndefinedValue(args[2]) {
			// 规范 sec-reflect.construct 第 3 步: newTarget 必须实现
			// [[Construct]] (IsConstructor)，否则抛 TypeError。
			// 这条校验正是 harness isConstructor() 的判据，漏掉它会让
			// 内建函数一律被误判为可构造 (parseInt 等 not-a-constructor 族)。
			if !object.IsConstructor(args[2]) {
				return throwFromCtor(object.NewTypeError("Reflect.construct: newTarget is not a constructor"))
			}
			newTarget = args[2]
		}
		var argsListArg object.Value = object.UndefinedSingleton
		if len(args) > 1 {
			argsListArg = args[1]
		}
		// 规范 step 4: CreateListFromArrayLike(argumentsList)。
		ctorArgs, errVal := createListFromArrayLike(argsListArg)
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		// 规范 sec-reflect.construct 步骤 2: IsConstructor(newTarget) 为假抛
		// TypeError。isConstructor harness 正是靠这一步判定原型方法 (无
		// [[Construct]] 的 BuiltinMethod) 不可 new。
		if !object.IsConstructor(newTarget) {
			return throwFromCtor(object.NewTypeError("Reflect.construct: newTarget is not a constructor"))
		}

		// 绑定函数 [[Construct]]: 前置 BoundArguments；若 SameValue(F, newTarget)
		// 则 newTarget 归为 target (bound-function-exotic-objects-construct)。
		for {
			b, isBound := fn.(*object.BuiltinFunction)
			if !isBound || b.BoundTarget == nil {
				break
			}
			if len(b.BoundArgs) > 0 {
				na := make([]object.Value, 0, len(b.BoundArgs)+len(ctorArgs))
				na = append(na, b.BoundArgs...)
				na = append(na, ctorArgs...)
				ctorArgs = na
			}
			if newTarget == fn {
				newTarget = b.BoundTarget
			}
			fn = b.BoundTarget
		}

		// proxy 构造分发 ([[Construct]], trap-is-null/undefined-target-is-proxy
		// 族): 外层 trap 缺失 → 转发 target 逐层深入; trap 命中 → 以
		// (target, argsArray, newTarget) 三参调用, 结果必须是对象。
		for {
			p, isProxy := fn.(*object.Proxy)
			if !isProxy {
				break
			}
			if p.IsRevoked {
				return throwFromCtor(object.NewTypeError("Cannot perform 'construct' on a proxy that has been revoked"))
			}
			trap, present := object.GetProxyTrapMethod(p.Handler, "construct")
			if !present {
				fn = p.Target
				continue
			}
			if !object.IsCallable(trap) {
				return throwFromCtor(object.NewTypeError("'construct' trap must be callable"))
			}
			trapArgs := []object.Value{p.Target, object.NewArray(ctorArgs), newTarget}
			res := object.CallFunction(trap, p.Handler, trapArgs...)
			if thrown := callbackThrown(); thrown != nil {
				return throwFromCtor(thrown)
			}
			if !object.IsObjectLike(res) {
				return throwFromCtor(object.NewTypeError("'construct' trap must return an object"))
			}
			return res
		}
		if !object.IsConstructor(fn) {
			return throwFromCtor(object.NewTypeError("Reflect.construct: target is not a constructor"))
		}

		// 1) 创建新对象并绑定原型到 newTarget.prototype
		// 旧实现直接 new Object()，丢失了原型绑定，且把构造器返回值
		// 原样返回 (构造器不返回对象时应返回新对象)，导致结果为 undefined。
		obj := object.NewObject()
		// 自解析原型的 RequiresNew 构造器 (ArrayBuffer/SharedArrayBuffer) 在
		// 构造器体内按规范顺序处理: 先做参数/内部槽校验, 再由
		// OrdinaryCreateFromConstructor 按 newTarget 解析原型。若在此处抢先
		// Get(newTarget, "prototype"), 本应优先抛出的 RangeError 会被原型
		// getter 的异常掩盖 (options-maxbytelength-compared-before-object-creation)。
		skipPreProto := false
		if bfn, isBuiltin := fn.(*object.BuiltinFunction); isBuiltin && bfn.ResolvesNewTargetProto {
			skipPreProto = true
		}
		if !skipPreProto {
			if proto, pev := object.ConstructProtoFromNewTarget(newTarget, object.GetObjectPrototype()); pev != nil {
				return throwFromCtor(pev)
			} else if proto != nil && object.IsObjectLike(proto) {
				obj.Proto = proto
			}
		}

		// 2) 以新对象为 this 调用构造器
		// new.target 经闭包携带传入: VM 的 callClosure 在无 pending 构造目标时
		// 取闭包自带的 NewTarget 写入帧, 于是构造器内的 `new.target` 即规范要求的
		// newTarget 参数 (sec-reflect.construct, 缺省为 target)。闭包按值复制一份,
		// 避免污染原函数对象 (原闭包 NewTarget 恒 nil)。
		callTarget := fn
		if c, ok := fn.(*object.Closure); ok {
			c2 := *c
			c2.NewTarget = newTarget
			callTarget = &c2
		}
		// Reflect.construct 是规范意义上的 [[Construct]], 对 RequiresNew 内建
		// (Temporal 构造器) 须视为"经 new 调用" —— 否则 tgCtorGuard 会误判。
		// 同时把 new.target 写入构造窗口: 内建构造器 (DisposableStack 等) 依
		// OrdinaryCreateFromConstructor(new.target, ...) 取新实例原型, 此前
		// 只 EnterConstructCall 未置 target, 导致自定义 newTarget 的原型路径
		// 一律回落到内建默认原型。保存旧值并在调用后恢复, 避免污染外层构造。
		prevTarget := object.PendingConstructTarget()
		object.EnterConstructCall()
		object.SetPendingConstructTarget(newTarget)
		result := object.CallFunction(callTarget, obj, ctorArgs...)
		object.LeaveConstructCall()
		object.SetPendingConstructTarget(prevTarget)
		// 与 r6OWbQ 同口径: 优先回传**原始抛出值** (保住错误类型与 catch 侧
		// === 语义), 并**同时消费值槽** —— 过去只消费错误槽, 残留的原值会
		// 污染之后任意一次桥错误的抛出值 (rr1O8P)。
		if thrown := callbackThrown(); thrown != nil {
			return throwFromCtor(thrown)
		}

		// 3) 构造器返回对象时用返回值，否则用新创建的对象
		if result != nil && object.IsObjectLike(result) {
			return result
		}
		return obj
	})
	reflConstruct.ReturnIsValue = true
	reflectObj.SetBuiltinProperty("construct", reflConstruct)

	// Reflect.defineProperty(target, key, desc) — 定义属性, 返回布尔。
	// 此前未注册 (T4 r8DmKW: Reflect/defineProperty/not-a-constructor 族
	// 直接 ReferenceError)。
	reflectObj.SetBuiltinProperty("defineProperty", object.NewBuiltin("defineProperty", func(args ...object.Value) object.Value {
		target, errVal := reflectTargetArg(args, "Reflect.defineProperty")
		if errVal != nil {
			return errVal
		}
		if len(args) < 2 {
			return object.NewTypeError("Reflect.defineProperty: property key is required")
		}
		// 规范 26.1.3 step 2: key = ? ToPropertyKey(propertyKey) 先于描述符
		// 解析 (return-abrupt-from-property-key: 对象键 toString 抛
		// Test262Error 须原样传播, 不能被缺参 TypeError 抢先)。
		keyVal, errVal := toPropertyKeyValue(args[1])
		if errVal != nil {
			return errVal
		}
		key := reflectKeyString(keyVal)
		var descVal object.Value = object.UndefinedSingleton
		if len(args) > 2 {
			descVal = args[2]
		}
		parsed, descErr := toPropertyDescriptor(descVal)
		if descErr != nil {
			return descErr
		}
		// proxy: defineProperty trap 分发 (trap 收到规范化键与原始描述符对象);
		// trap 返回 falsy → false
		if res, handled, errVal := reflectProxyTrap(target, "defineProperty", keyVal, descVal); errVal != nil {
			return errVal
		} else if handled {
			return object.NewBoolean(object.IsTruthyValue(res))
		}
		if _, ok := target.(*object.Proxy); ok {
			// 无 trap: 解包 target 链继续走普通定义路径
			target = unwrapProxyChain(target)
		}
		// Symbol 键: 按符号槽的 [[DefineOwnProperty]] 落位 (含校验, 失败 → false)。
		if sym, isSym := keyVal.(*object.Symbol); isSym {
			// 模块命名空间符号键: 走 NamespaceDefineOwnSymbol。
			if o, isObj := target.(*object.Object); isObj && o.Namespace != nil {
				okDef, errV := o.NamespaceDefineOwnSymbol(sym, parsed.hasValue, parsed.desc.Value,
					parsed.hasWritable, parsed.desc.Writable, parsed.hasEnumerable, parsed.desc.Enumerable,
					parsed.hasConfigurable, parsed.desc.Configurable, parsed.isAccessor())
				if errV != nil {
					return errV
				}
				return object.NewBoolean(okDef)
			}
			sp, ok := target.(object.SymbolPropertyStore)
			if !ok {
				return object.FalseSingleton
			}
			return object.NewBoolean(reflectDefineOwnSymbol(sp, sym, parsed, target))
		}
		store, ok := target.(object.OwnPropertyStore)
		if !ok {
			return object.FalseSingleton
		}
		if o, isObj := target.(*object.Object); isObj && o.Namespace != nil {
			okDef, errV := o.NamespaceDefineOwnString(key, parsed.hasValue, parsed.desc.Value,
				parsed.hasWritable, parsed.desc.Writable, parsed.hasEnumerable, parsed.desc.Enumerable,
				parsed.hasConfigurable, parsed.desc.Configurable, parsed.isAccessor())
			if errV != nil {
				return errV
			}
			return object.NewBoolean(okDef)
		}
		// TypedArray 规范数值索引键: exotic [[DefineOwnProperty]], 失败按
		// Reflect.defineProperty 规范返回 false。
		if ta, isTA := target.(*object.TypedArray); isTA {
			if f, isCanonical := object.CanonicalNumericIndexString(key); isCanonical {
				okSet, errV := ta.DefineOwnIndexedE(f, taDescFromParsed(parsed))
				if errV != nil {
					return errV
				}
				return object.NewBoolean(okSet)
			}
		}
		// Array "length": ArraySetLength (规范 10.4.2.1), 非法值抛 RangeError,
		// 不可配置/不可扩展等兼容性拒绝按 [[DefineOwnProperty]] 返回 false。
		if arr, isArr := target.(*object.Array); isArr && key == "length" {
			if errV := defineArrayLengthDesc(arr, descVal); errV != nil {
				if e, isErr := errV.(*object.Error); isErr && e.Name == "RangeError" {
					return errV
				}
				return object.FalseSingleton
			}
			return object.TrueSingleton
		}
		final, valErr := validateAndApplyDesc(target, store, key, parsed)
		if valErr != nil {
			return object.FalseSingleton
		}
		return object.NewBoolean(store.DefineOwn(key, final))
	}))

	// Reflect.getOwnPropertyDescriptor(target, key) — 自有属性描述符。
	// proxy 走 getOwnPropertyDescriptor trap (含不变式校验, 见
	// proxyGetOwnPropertyDescriptor, 与 Object.getOwnPropertyDescriptor 同路)。
	reflectObj.SetBuiltinProperty("getOwnPropertyDescriptor", object.NewBuiltin("getOwnPropertyDescriptor", func(args ...object.Value) object.Value {
		target, errVal := reflectTargetArg(args, "Reflect.getOwnPropertyDescriptor")
		if errVal != nil {
			return errVal
		}
		if len(args) < 2 {
			return object.NewTypeError("Reflect.getOwnPropertyDescriptor: property key is required")
		}
		// 规范 26.1.7 step 2: key = ? ToPropertyKey(propertyKey)。
		keyVal, errVal := toPropertyKeyValue(args[1])
		if errVal != nil {
			return errVal
		}
		if pxy, ok := target.(*object.Proxy); ok {
			return proxyGetOwnPropertyDescriptor(pxy, keyVal)
		}
		if sym, isSym := keyVal.(*object.Symbol); isSym {
			if sp, ok := target.(object.SymbolPropertyStore); ok {
				if d, exists := sp.GetSymbolPropertyDescriptor(sym); exists {
					return describeProperty(d)
				}
			}
			return object.UndefinedSingleton
		}
		if store, ok := target.(object.OwnPropertyStore); ok {
			key := reflectKeyString(keyVal)
			if d, exists := store.OwnDescriptor(key); exists {
				if e, isErr := d.Value.(*object.Error); isErr && e.ForceThrow {
					return e
				}
				return describeProperty(d)
			}
		}
		return object.UndefinedSingleton
	}))

	// Reflect.preventExtensions(target) — 阻止扩展, 返回布尔
	reflectObj.SetBuiltinProperty("preventExtensions", object.NewBuiltin("preventExtensions", func(args ...object.Value) object.Value {
		target, errVal := reflectTargetArg(args, "Reflect.preventExtensions")
		if errVal != nil {
			return errVal
		}
		// proxy: preventExtensions trap 分发
		if res, handled, errVal := reflectProxyTrap(target, "preventExtensions"); errVal != nil {
			return errVal
		} else if handled {
			return object.NewBoolean(object.IsTruthyValue(res))
		}
		if _, ok := target.(*object.Proxy); ok {
			target = unwrapProxyChain(target)
		}
		return object.NewBoolean(object.PreventExtensions(target))
	}))

	env.Declare("Reflect", reflectObj, false)
}

// reflectTargetArg 校验 Reflect API 的 target 参数。
// 规范: target 必须是对象，否则抛 TypeError (旧实现静默返回默认值)。
func reflectTargetArg(args []object.Value, api string) (object.Value, object.Value) {
	if len(args) < 1 || !object.IsObjectLike(args[0]) {
		return nil, object.NewTypeError("%s called on non-object", api)
	}
	return args[0], nil
}

// reflectKeyString 把规范化后的 Property Key (*String / *Symbol) 转成字符串
// 形态的存储键 (Symbol 只用于不区分符号槽的兜底路径)。
func reflectKeyString(key object.Value) string {
	switch k := key.(type) {
	case *object.String:
		return k.Value
	case *object.Symbol:
		return k.Inspect()
	}
	if key == nil {
		return "undefined"
	}
	return object.ToString(key)
}

// reflectSetDataOnReceiver 实现 OrdinarySet 在目标自有数据描述符可写后
// 对 receiver 的落盘: receiver 已有自有属性则按现有描述符改值 (访问器/
// 不可写 → false), 没有则要求 receiver 可扩展并 CreateDataProperty。
// TypedArray receiver 走 Integer-Indexed exotic 的索引有效性/元素写入
// (转换异常经第二个返回值传播)。key 为 ToPropertyKey 结果 (*String/*Symbol)。
func reflectSetDataOnReceiver(keyVal object.Value, val, receiver object.Value) (bool, object.Value) {
	if !object.IsObjectLike(receiver) {
		return false, nil
	}
	// receiver 是 Proxy: 规范 10.1.9.2 step 5 要求经 receiver.[[GetOwnProperty]]
	// 与 receiver.[[DefineOwnProperty]] 落地 (不是 [[Set]], 不能触发 set trap
	// 递归)。Proxy 不实现 OwnPropertyStore, 必须走 gOPD/defineProperty trap。
	if rp, isProxy := receiver.(*object.Proxy); isProxy {
		return reflectProxyReceiverSet(rp, keyVal, val)
	}
	if sym, isSym := keyVal.(*object.Symbol); isSym {
		sp, ok := receiver.(object.SymbolPropertyStore)
		if !ok {
			return false, nil
		}
		if desc, exists := sp.GetSymbolPropertyDescriptor(sym); exists {
			if _, isAcc := desc.Value.(*object.Accessor); isAcc {
				return false, nil
			}
			if !desc.Writable {
				return false, nil
			}
			nd := desc
			nd.Value = val
			sp.DefineOwnSymbolProperty(sym, nd)
			return true, nil
		}
		if !object.IsExtensible(receiver) {
			return false, nil
		}
		sp.DefineOwnSymbolProperty(sym, object.DataProperty(val))
		return true, nil
	}
	key := reflectKeyString(keyVal)
	if rta, ok := receiver.(*object.TypedArray); ok {
		f, isCanonical := object.CanonicalNumericIndexString(key)
		if !isCanonical {
			return rta.SetOwnE(key, val)
		}
		if !rta.IsValidIntegerIndex(f) {
			return false, nil
		}
		if errv := rta.SetElementAt(f, val); errv != nil {
			return false, errv
		}
		return true, nil
	}
	store, ok := receiver.(object.OwnPropertyStore)
	if !ok {
		return false, nil
	}
	if desc, exists := store.OwnDescriptor(key); exists {
		if _, isAcc := desc.Value.(*object.Accessor); isAcc {
			return false, nil
		}
		if !desc.Writable {
			return false, nil
		}
		nd := desc
		nd.Value = val
		return store.DefineOwn(key, nd), nil
	}
	if !object.IsExtensible(receiver) {
		return false, nil
	}
	return store.DefineOwn(key, object.DataProperty(val)), nil
}

// reflectProxyReceiverSet 处理 OrdinarySet 中 receiver 为 Proxy 的落地:
// 按规范 10.1.9.2 step 5 先做 receiver.[[GetOwnProperty]] (拒绝访问器或
// 不可写), 再以完整数据描述符调用 receiver.[[DefineOwnProperty]]。
// trap 缺失时转发到最内层 target 的普通属性槽 (嵌套 proxy 不重复查 trap)。
func reflectProxyReceiverSet(rp *object.Proxy, keyVal object.Value, val object.Value) (bool, object.Value) {
	// 1. receiver.[[GetOwnProperty]]
	found := false
	res, handled, errv := proxyTrapDispatch(rp, "getOwnPropertyDescriptor", keyVal)
	if errv != nil {
		return false, errv
	}
	if handled {
		if res != nil && res != object.UndefinedSingleton {
			parsed, perr := toPropertyDescriptor(res)
			if perr != nil {
				return false, perr
			}
			if parsed.isAccessor() {
				return false, nil
			}
			if !parsed.hasWritable || !parsed.desc.Writable {
				return false, nil
			}
			found = true
		}
	} else {
		base := innermostTargetOf(rp)
		if sym, isSym := keyVal.(*object.Symbol); isSym {
			if sp, ok := base.(object.SymbolPropertyStore); ok {
				if d, exists := sp.GetSymbolPropertyDescriptor(sym); exists {
					if _, isAcc := d.Value.(*object.Accessor); isAcc {
						return false, nil
					}
					if !d.Writable {
						return false, nil
					}
					found = true
				}
			}
		} else if store, ok := base.(object.OwnPropertyStore); ok {
			if d, exists := store.OwnDescriptor(reflectKeyString(keyVal)); exists {
				if _, isAcc := d.Value.(*object.Accessor); isAcc {
					return false, nil
				}
				if !d.Writable {
					return false, nil
				}
				found = true
			}
		}
	}
	if !found && !object.IsExtensible(innermostTargetOf(rp)) {
		return false, nil
	}
	// 2. receiver.[[DefineOwnProperty]](P, {value, writable:true,
	//    enumerable:true, configurable:true}) —— 规范 OrdinarySet step 5.f。
	descObj := object.NewObject()
	descObj.SetProperty("value", val)
	descObj.SetProperty("writable", object.TrueSingleton)
	descObj.SetProperty("enumerable", object.TrueSingleton)
	descObj.SetProperty("configurable", object.TrueSingleton)
	dres, dhandled, derr := proxyTrapDispatch(rp, "defineProperty", keyVal, descObj)
	if derr != nil {
		return false, derr
	}
	if dhandled {
		return object.IsTruthyValue(dres), nil
	}
	base := innermostTargetOf(rp)
	if sym, isSym := keyVal.(*object.Symbol); isSym {
		if sp, ok := base.(object.SymbolPropertyStore); ok {
			sp.DefineOwnSymbolProperty(sym, object.DataProperty(val))
			return true, nil
		}
		return false, nil
	}
	if store, ok := base.(object.OwnPropertyStore); ok {
		return store.DefineOwn(reflectKeyString(keyVal), object.DataProperty(val)), nil
	}
	return false, nil
}

// reflectOrdinarySet 实现规范 9.1.9 OrdinarySet(O, P, V, Receiver):
// 沿 target 原型链找自有描述符, 访问器调用 setter(this=receiver), 数据
// 描述符检查 writable 后把值落到 receiver 的自有属性 (而非 target)。
func reflectOrdinarySet(target object.Value, keyVal object.Value, val, receiver object.Value) (bool, object.Value) {
	// 模块命名空间 [[Set]] 恒 false (只读视图)。
	if o, ok := target.(*object.Object); ok && o.Namespace != nil {
		return false, nil
	}
	cur := target
	for depth := 0; cur != nil && depth < 64; depth++ {
		// 原型链上遇到 TypedArray: 规范数值索引键走 Integer-Indexed [[Set]]
		// (receiver 与 TA 相同则转换并写元素; 否则无效索引直接 true、有效索引
		// 在 receiver 上建数据属性)。
		if ta, isTA := cur.(*object.TypedArray); isTA {
			if _, isSym := keyVal.(*object.Symbol); !isSym {
				if f, canon := object.CanonicalNumericIndexString(reflectKeyString(keyVal)); canon {
					if ta.Buffer != nil && ta.Buffer.Immutable {
						return false, nil
					}
					if receiver == object.Value(ta) {
						if errv := ta.SetElementAt(f, val); errv != nil {
							return false, errv
						}
						return true, nil
					}
					if !ta.IsValidIntegerIndex(f) {
						return true, nil
					}
					return reflectSetDataOnReceiver(keyVal, val, receiver)
				}
			}
		}
		d, found := reflectOwnDesc(cur, keyVal)
		if !found {
			parent := object.ProtoOf(cur)
			if parent == nil || isNullValue(parent) || isUndefinedValue(parent) {
				// 规范 step 4.d: 缺省数据描述符 {writable:true, enumerable:true, configurable:true}
				d = object.PropertyDescriptor{
					Value:        object.UndefinedSingleton,
					Writable:     true,
					Enumerable:   true,
					Configurable: true,
				}
				found = true
			} else {
				cur = parent
				continue
			}
		}
		if acc, isAcc := d.Value.(*object.Accessor); isAcc {
			if acc.Setter == nil || !object.IsCallable(acc.Setter) {
				return false, nil
			}
			object.CallFunction(acc.Setter, receiver, val)
			if thrown := callbackThrown(); thrown != nil {
				return false, thrown
			}
			return true, nil
		}
		// 数据描述符 step 5
		if !d.Writable {
			return false, nil
		}
		if !object.IsObjectLike(receiver) {
			return false, nil
		}
		rd, rexists := reflectOwnDesc(receiver, keyVal)
		if rexists {
			if _, isAcc := rd.Value.(*object.Accessor); isAcc {
				return false, nil
			}
			if !rd.Writable {
				return false, nil
			}
		} else if !object.IsExtensible(receiver) {
			return false, nil
		}
		return reflectSetDataOnReceiver(keyVal, val, receiver)
	}
	return false, nil
}

// reflectOwnDesc 查值自身 (不沿原型链) 的 Property Key 描述符。
func reflectOwnDesc(v object.Value, keyVal object.Value) (object.PropertyDescriptor, bool) {
	if sym, isSym := keyVal.(*object.Symbol); isSym {
		if sp, ok := v.(object.SymbolPropertyStore); ok {
			return sp.GetSymbolPropertyDescriptor(sym)
		}
		return object.PropertyDescriptor{}, false
	}
	name := reflectKeyString(keyVal)
	if store, ok := v.(object.OwnPropertyStore); ok {
		return store.OwnDescriptor(name)
	}
	if v != nil {
		if val, found := v.GetProperty(name); found {
			return object.DataProperty(val), true
		}
	}
	return object.PropertyDescriptor{}, false
}

// reflectDefineOwnSymbol 按 ValidateAndApplyPropertyDescriptor 语义在符号槽
// 上定义属性, 失败 (不可扩展/不可配置兼容性违反) 返回 false 而非抛错 ——
// Reflect.defineProperty 的规范返回值。
func reflectDefineOwnSymbol(sp object.SymbolPropertyStore, sym *object.Symbol, parsed parsedDesc, target object.Value) bool {
	existing, exists := sp.GetSymbolPropertyDescriptor(sym)
	nd := existing
	if !exists {
		if !object.IsExtensible(target) {
			return false
		}
		nd = object.PropertyDescriptor{Value: object.UndefinedSingleton}
	}
	existingAcc, existingIsAcc := nd.Value.(*object.Accessor)
	parsedAcc := parsed.isAccessor()
	if exists && !nd.Configurable {
		if parsed.hasConfigurable && parsed.desc.Configurable {
			return false
		}
		if parsed.hasEnumerable && parsed.desc.Enumerable != nd.Enumerable {
			return false
		}
		descIsGeneric := !parsedAcc && !parsed.hasValue && !parsed.hasWritable
		if !descIsGeneric && existingIsAcc != parsedAcc {
			return false
		}
		if !existingIsAcc {
			if !nd.Writable {
				if parsed.hasWritable && parsed.desc.Writable {
					return false
				}
				if parsed.hasValue && !objectIs(parsed.desc.Value, nd.Value) {
					return false
				}
			}
		} else {
			if parsed.hasGet && !objectIs(accField(parsed.getter), accField(existingAcc.Getter)) {
				return false
			}
			if parsed.hasSet && !objectIs(accField(parsed.setter), accField(existingAcc.Setter)) {
				return false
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
	sp.DefineOwnSymbolProperty(sym, nd)
	return true
}

// createListFromArrayLike 实现规范 7.3.17 CreateListFromArrayLike(obj):
// 非对象 → TypeError; 读 length (getter 异常传播), 逐索引 Get 收集元素。
func createListFromArrayLike(v object.Value) ([]object.Value, object.Value) {
	if v == nil || !object.IsObjectLike(v) {
		return nil, object.NewTypeError("CreateListFromArrayLike called on non-object")
	}
	lengthVal, found := v.GetProperty("length")
	if thrown := callbackThrown(); thrown != nil {
		return nil, thrown
	}
	if !found || lengthVal == nil {
		lengthVal = object.UndefinedSingleton
	}
	n, errVal := reflectToLength(lengthVal)
	if errVal != nil {
		return nil, errVal
	}
	list := make([]object.Value, 0, minInt64(n, 1024))
	for i := int64(0); i < n; i++ {
		val, ok := v.GetProperty(strconv.FormatInt(i, 10))
		if thrown := callbackThrown(); thrown != nil {
			return nil, thrown
		}
		if !ok || val == nil {
			val = object.UndefinedSingleton
		}
		list = append(list, val)
	}
	return list, nil
}

// reflectToLength 将 length 字段值转为 [0, 2^53-1] 的整数 (ToLength 语义,
// 转换异常经第二个返回值传播)。
func reflectToLength(v object.Value) (int64, object.Value) {
	if v == nil {
		return 0, nil
	}
	f, errVal := toNumberViaPrimitive(v)
	if errVal != nil {
		return 0, errVal
	}
	if math.IsNaN(f) || f <= 0 {
		return 0, nil
	}
	if f >= 9007199254740991 {
		return 9007199254740991, nil
	}
	return int64(math.Trunc(f)), nil
}

func minInt64(a, b int64) int64 {
	if a < b {
		return a
	}
	return b
}
