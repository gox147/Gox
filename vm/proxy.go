package vm

import (
	"fmt"

	"github.com/14752222/Gox/object"
)

// typeErrorThrow 构造**可被 try/catch 捕获**的 TypeError 抛出信号。
// 之前 proxy 路径的合成错误用裸 fmt.Errorf 直接 return —— 那是 Go error
// 而非 JS 异常, 会绕过 handleThrow 逃出 try/catch (vm error 直达顶层)。
// 包装成 *ThrowError 后, 调用点的 rethrowBridgeError 会走 handleThrow
// 正常匹配 try 处理器。
func typeErrorThrow(format string, a ...any) error {
	return &ThrowError{Value: object.NewErrorWithName("TypeError", fmt.Sprintf(format, a...))}
}

// namespaceThrowError 把命名空间 exotic 未初始化绑定读取产生的
// ForceThrow *Error 值转成可被 try/catch 捕获的 *ThrowError 信号。
// 调用点经 rethrowBridgeError 消费 → handleThrow 正常匹配 try 处理器。
func namespaceThrowError(v object.Value) error {
	if e, ok := v.(*object.Error); ok && e.ForceThrow {
		return &ThrowError{Value: e}
	}
	return nil
}

// proxyTrap 按 trapName 分发代理 trap (规范 Proxy 内部方法共用的前段)。
// 返回 (result, handled, err):
//   - revoked proxy → TypeError (所有内部方法共享的校验, T5 r8dXes);
//   - trap 存在但不可调用 → TypeError "'%s' trap must be callable"
//     (GetMethod 语义; 此前 GetProxyTrap 把这种形态静默降级为"无 trap",
//     trap-is-not-callable 一族应抛的 TypeError 全部吞掉);
//   - trap 不存在 / undefined / null → (nil, false, nil): 调用方转发 target;
//   - trap 存在且可调用 → 调用 trap (this 绑 handler), 返回结果。
func (vm *VM) proxyTrap(proxy *object.Proxy, trapName string, args []object.Value) (object.Value, bool, error) {
	// 已撤销的代理: 所有操作抛 TypeError
	if proxy.IsRevoked {
		return nil, true, typeErrorThrow("Cannot perform '%s' on a proxy that has been revoked", trapName)
	}
	handler := proxy.Handler
	if handler == nil {
		return nil, false, nil
	}
	trap, present := object.GetProxyTrapMethod(handler, trapName)
	if !present {
		return nil, false, nil
	}
	if !object.IsCallable(trap) {
		return nil, true, typeErrorThrow("'%s' trap must be callable", trapName)
	}
	// 调用 trap，this 绑定为 handler
	result, err := vm.callFunction(trap, handler, args)
	if err != nil {
		return nil, true, err
	}
	return result, true, nil
}

// proxyForwardGet 无 get trap 时对 target 转发 [[Get]]。
// target 本身是 proxy 时必须递归走 trap 分发 (trap-is-undefined-target-is-proxy
// 族: 嵌套代理的每一层都要经过自己 handler 的 trap), 不能直接读 target 属性。
// receiver != target 时按 OrdinaryGet (9.1.7) 先读 receiver 自有访问器
// (get/trap-is-undefined-receiver 族: receiver 上的 getter 以 receiver 为
// this 调用, 而不是 target 的 getter)。
func (vm *VM) proxyForwardGet(target object.Value, key string, receiver object.Value) (object.Value, error) {
	if tp, ok := target.(*object.Proxy); ok {
		return vm.proxyGet(tp, key, receiver)
	}
	// OrdinaryGet: target 自有访问器必须以 receiver 为 this 调用
	// (get/trap-is-undefined-receiver 族: target 的 getter `return this`
	// 必须拿到 receiver, 不是 target)。
	if store, ok := target.(object.OwnPropertyStore); ok {
		if d, found := store.OwnDescriptor(key); found && !d.Deleted {
			if acc, isAcc := d.Value.(*object.Accessor); isAcc {
				if acc.Getter != nil && object.IsCallable(acc.Getter) {
					return object.CallFunction(acc.Getter, receiver), nil
				}
				return object.UndefinedSingleton, nil
			}
			return d.Value, nil
		}
	}
	val, found := target.GetProperty(key)
	if !found || val == nil {
		return object.UndefinedSingleton, nil
	}
	return val, nil
}

// protoChainHasProxy 报告对象原型链上是否出现 Proxy。
func protoChainHasProxy(v object.Value) bool {
	o, ok := v.(*object.Object)
	if !ok {
		return false
	}
	for cur := o; cur != nil; {
		p := cur.Proto
		if p == nil {
			return false
		}
		if _, isP := p.(*object.Proxy); isP {
			return true
		}
		cp, ok2 := p.(*object.Object)
		if !ok2 {
			return false
		}
		cur = cp
	}
	return false
}

// getPropProtoAware 普通对象属性读取, 原型链上的 Proxy 经其 [[Get]] 分发
// 且 receiver 保持原 obj (get/trap-is-undefined-receiver 族: receiver 上的
// 访问器 / target 访问器必须以 receiver 为 this)。
func (vm *VM) getPropProtoAware(obj object.Value, name string) (object.Value, bool, error) {
	if !protoChainHasProxy(obj) {
		v, found := obj.GetProperty(name)
		if found {
			if terr := namespaceThrowError(v); terr != nil {
				return object.UndefinedSingleton, false, terr
			}
		}
		return v, found, nil
	}
	o := obj.(*object.Object)
	for cur := o; cur != nil; {
		if d, found := cur.OwnDescriptor(name); found && !d.Deleted {
			if terr := namespaceThrowError(d.Value); terr != nil {
				return object.UndefinedSingleton, false, terr
			}
			if acc, isAcc := d.Value.(*object.Accessor); isAcc {
				if acc.Getter != nil && object.IsCallable(acc.Getter) {
					return object.CallFunction(acc.Getter, obj), true, nil
				}
				return object.UndefinedSingleton, true, nil
			}
			return d.Value, true, nil
		}
		p := cur.Proto
		if p == nil {
			return object.UndefinedSingleton, false, nil
		}
		if pp, isP := p.(*object.Proxy); isP {
			v, err := vm.proxyGet(pp, name, obj)
			if err != nil {
				return object.UndefinedSingleton, false, err
			}
			return v, true, nil
		}
		cp, ok2 := p.(*object.Object)
		if !ok2 {
			break
		}
		cur = cp
	}
	v, found := obj.GetProperty(name)
	if found {
		if terr := namespaceThrowError(v); terr != nil {
			return object.UndefinedSingleton, false, terr
		}
	}
	return v, found, nil
}

// setPropProtoAware 普通对象属性写入, 原型链上的 Proxy 经其 [[Set]] 分发
// (receiver 保持原 obj; set/trap-is-null-receiver 族: target 的 setter 必须以
// receiver 为 this)。返回 [[Set]] 是否成功 —— 严格模式下 false 由调用方
// (OP_SET_PROP / setIndex) 抛 TypeError (6.2.3.2 PutValue step 6.b)。
func (vm *VM) setPropProtoAware(obj object.Value, name string, val object.Value) (bool, error) {
	if !protoChainHasProxy(obj) {
		switch o := obj.(type) {
		case *object.Object:
			return o.SetPropertyResult(name, val), nil
		case *object.Array:
			return o.SetPropertyResult(name, val), nil
		case *object.Closure:
			return o.SetPropertyResult(name, val), nil
		case *object.BuiltinFunction:
			return o.SetPropertyResult(name, val), nil
		case *object.PrimitiveObject:
			return o.SetPropertyResult(name, val), nil
		case *object.GlobalObject:
			return o.SetPropertyResult(name, val), nil
		default:
			obj.SetProperty(name, val)
			return true, nil
		}
	}
	o := obj.(*object.Object)
	for cur := o; cur != nil; {
		if d, found := cur.OwnDescriptor(name); found && !d.Deleted {
			if acc, isAcc := d.Value.(*object.Accessor); isAcc {
				if acc.Setter != nil && object.IsCallable(acc.Setter) {
					object.CallFunction(acc.Setter, obj, val)
					return true, nil
				}
				return false, nil
			}
			return cur.SetPropertyResult(name, val), nil
		}
		p := cur.Proto
		if p == nil {
			break
		}
		if pp, isP := p.(*object.Proxy); isP {
			return vm.proxySetResult(pp, name, val, obj)
		}
		cp, ok2 := p.(*object.Object)
		if !ok2 {
			break
		}
		cur = cp
	}
	return o.SetPropertyResult(name, val), nil
}

// proxyTargetDescOf 读 proxy target (沿 [[ProxyTarget]] 链解到最内层真实
// 对象) 的自有属性描述符。不变量校验的事实来源 (trap-is-null-target-is-proxy
// 族 target 也可能是 proxy, 需沿链落地)。
func proxyTargetDescOf(proxy *object.Proxy, key string) (object.PropertyDescriptor, bool) {
	v := proxy.Target
	for {
		p, ok := v.(*object.Proxy)
		if !ok {
			break
		}
		if p.Target == nil {
			return object.PropertyDescriptor{}, false
		}
		v = p.Target
	}
	store, ok := v.(object.OwnPropertyStore)
	if !ok {
		return object.PropertyDescriptor{}, false
	}
	return store.OwnDescriptor(key)
}

// proxyTargetExtensibleOf 报告 target (沿链解到最内层) 的 [[Extensible]]。
func proxyTargetExtensibleOf(proxy *object.Proxy) bool {
	v := proxy.Target
	for {
		p, ok := v.(*object.Proxy)
		if !ok {
			break
		}
		if p.Target == nil {
			return true
		}
		v = p.Target
	}
	return object.IsExtensible(v)
}

// proxyGet 处理对代理的属性读取。
// receiver 是接收者 (通常就是代理本身)。

func (vm *VM) proxyGet(proxy *object.Proxy, key string, receiver object.Value) (object.Value, error) {
	res, handled, err := vm.proxyTrap(proxy, "get", []object.Value{proxy.Target, object.NewString(key), receiver})
	if err != nil {
		return nil, err
	}
	if !handled {
		// 无 trap: 转发到目标
		return vm.proxyForwardGet(proxy.Target, key, receiver)
	}
	if res == nil {
		res = object.UndefinedSingleton
	}
	// [[Get]] 不变量 (10.5.4 step 21-23): target 自有描述符
	//   - 访问器且不可配置且 getter 缺失 → trap 不能拿走 getter 语义;
	//   - 数据且不可配置不可写 → trap 结果必须与 target 值 SameValue。
	if td, found := proxyTargetDescOf(proxy, key); found {
		if acc, isAcc := td.Value.(*object.Accessor); isAcc {
			if !td.Configurable && (acc.Getter == nil || !object.IsCallable(acc.Getter)) {
				return nil, typeErrorThrow("proxy 'get': target property is a non-configurable accessor with an undefined getter")
			}
		} else if !td.Configurable && !td.Writable && !strictEquals(res, td.Value) {
			return nil, typeErrorThrow("proxy 'get': non-configurable non-writable target property has a different value")
		}
	}
	return res, nil
}

// proxyGetSymbol 处理对代理的 **Symbol 键**属性读取。
// 规范 [[Get]] 的键是 property key —— Symbol 必须以原值传给 get trap,
// 不能 Inspect 字符串化 (否则 trap 内 `key === s` 永远 false,
// trap-is-null-target-is-proxy / get-with-symbol 族, T5 r8dXes)。
func (vm *VM) proxyGetSymbol(proxy *object.Proxy, sym *object.Symbol, receiver object.Value) (object.Value, error) {
	res, handled, err := vm.proxyTrap(proxy, "get", []object.Value{proxy.Target, sym, receiver})
	if err != nil {
		return nil, err
	}
	if !handled {
		// 无 trap: 转发到 target (target 是 proxy 时递归走其 get trap)
		if tp, ok := proxy.Target.(*object.Proxy); ok {
			return vm.proxyGetSymbol(tp, sym, receiver)
		}
		desc, found := object.LookupSymbolPropertyDescriptorChain(proxy.Target, sym)
		if !found || desc.Value == nil {
			return object.UndefinedSingleton, nil
		}
		if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
			if acc.Getter != nil && object.IsCallable(acc.Getter) {
				return object.CallFunction(acc.Getter, receiver), nil
			}
			return object.UndefinedSingleton, nil
		}
		return desc.Value, nil
	}
	if res == nil {
		return object.UndefinedSingleton, nil
	}
	return res, nil
}

// proxyHasSymbol 处理对代理的 Symbol 键 `in` 检查 (has trap, 键传原值)。
func (vm *VM) proxyHasSymbol(proxy *object.Proxy, sym *object.Symbol) (bool, error) {
	res, handled, err := vm.proxyTrap(proxy, "has", []object.Value{proxy.Target, sym})
	if err != nil {
		return false, err
	}
	if !handled {
		if tp, ok := proxy.Target.(*object.Proxy); ok {
			return vm.proxyHasSymbol(tp, sym)
		}
		if proxy.Target == nil {
			return false, nil
		}
		_, found := object.LookupSymbolPropertyDescriptorChain(proxy.Target, sym)
		return found, nil
	}
	return object.IsTruthyValue(res), nil
}

// proxySetSymbol 处理对代理的 Symbol 键属性写入 (set trap, 键传原值)。
func (vm *VM) proxySetSymbol(proxy *object.Proxy, sym *object.Symbol, val, receiver object.Value) error {
	res, handled, err := vm.proxyTrap(proxy, "set", []object.Value{proxy.Target, sym, val, receiver})
	if err != nil {
		return err
	}
	if !handled {
		if tp, ok := proxy.Target.(*object.Proxy); ok {
			return vm.proxySetSymbol(tp, sym, val, receiver)
		}
		if o, ok := proxy.Target.(*object.Object); ok {
			o.SetSymbolProperty(sym, val)
		}
		return nil
	}
	_ = res
	return nil
}

// proxyDeleteSymbol 处理对代理的 Symbol 键 delete (deleteProperty trap, 键传原值)。
func (vm *VM) proxyDeleteSymbol(proxy *object.Proxy, sym *object.Symbol) (bool, error) {
	res, handled, err := vm.proxyTrap(proxy, "deleteProperty", []object.Value{proxy.Target, sym})
	if err != nil {
		return false, err
	}
	if !handled {
		if tp, ok := proxy.Target.(*object.Proxy); ok {
			return vm.proxyDeleteSymbol(tp, sym)
		}
		if o, ok := proxy.Target.(*object.Object); ok {
			return o.DeleteSymbolProperty(sym), nil
		}
		return true, nil
	}
	return object.IsTruthyValue(res), nil
}

// proxyForwardSet 无 set trap 时对 target 转发 [[Set]], 并返回规范
// [[Set]] 的布尔结果 (false 时严格模式赋值须抛 TypeError)。
// receiver != target 时按 OrdinarySetWithOwnDescriptor (9.1.8.1): 先读
// target 自有描述符定分派语义, 再经 receiver 的 [[GetOwnProperty]] /
// [[DefineOwnProperty]] 落地 —— receiver 是 proxy 时即触发其 gOPD /
// defineProperty trap (trap-is-missing-receiver-multiple-calls 族)。
func (vm *VM) proxyForwardSet(target object.Value, key string, val, receiver object.Value) (bool, error) {
	if tp, ok := target.(*object.Proxy); ok {
		return vm.proxySetResult(tp, key, val, receiver)
	}
	if strictEquals(receiver, target) {
		// receiver === target 时按 target 自身 [[Set]] 语义执行: 不可写数据
		// 属性 / 无 setter 的访问器必须返回 false。此前一律调 void SetProperty
		// 吞掉结果, 严格模式赋值漏抛 TypeError (set/trap-is-missing-target-is-proxy
		// 族的 `"use strict"; plainObjectProxy.foo = 2` 即由此失败)。
		var okSet bool
		if sr, has := target.(interface {
			SetPropertyResult(string, object.Value) bool
		}); has {
			okSet = sr.SetPropertyResult(key, val)
		} else {
			target.SetProperty(key, val)
			okSet = true
		}
		if err := vm.checkCallbackErr(); err != nil {
			return false, err
		}
		return okSet, nil
	}
	// OrdinarySetWithOwnDescriptor (10.1.9.1): 先在 target 及其原型链上找
	// 第一个自有描述符 ([GetOwnProperty])。此前只看 target 自身, 导致
	// 无 set trap 的 proxy 赋值完全绕过 target 原型链上的 setter ——
	// __proto__ setter、用户自定义原型 setter 均不执行 (set-abrupt 族)。
	var ownDesc object.PropertyDescriptor
	ownFound := false
	cur := target
	for depth := 0; depth < 4096; depth++ {
		// TypedArray 的 [[Set]] 对规范数值索引键先于 OrdinarySet 裁决:
		// 无效索引直接返回 true (不建属性、不查原型链上的同名 setter);
		// immutable buffer 直接返回 false。
		if ta, isTA := cur.(*object.TypedArray); isTA {
			if f, canon := object.CanonicalNumericIndexString(key); canon {
				if ta.Buffer != nil && ta.Buffer.Immutable {
					return false, nil
				}
				if !ta.IsValidIntegerIndex(f) {
					return true, nil
				}
			}
		}
		if store, ok := cur.(object.OwnPropertyStore); ok {
			if d, found := store.OwnDescriptor(key); found {
				ownDesc, ownFound = d, true
				break
			}
		}
		var next object.Value
		if gp, ok := cur.(interface{ GetProto() object.Value }); ok {
			next = gp.GetProto()
		}
		if next == nil || next == object.NullSingleton {
			break
		}
		// 原型链上一环是 Proxy: 规范 OrdinarySetWithOwnDescriptor 取父对象后
		// 递归 parent.[[Set]](P, V, Receiver)。
		if np, isProxy := next.(*object.Proxy); isProxy {
			return vm.proxySetResult(np, key, val, receiver)
		}
		cur = next
	}
	if ownFound {
		if acc, isAcc := ownDesc.Value.(*object.Accessor); isAcc {
			if acc.Setter != nil && object.IsCallable(acc.Setter) {
				object.CallFunction(acc.Setter, receiver, val)
				if err := vm.checkCallbackErr(); err != nil {
					return false, err
				}
				return true, nil
			}
			return false, nil
		}
		if !ownDesc.Writable {
			return false, nil // 静默失败 (非严格语义); 严格模式由调用方抛 TypeError
		}
	}
	// 2. receiver 自有描述符检查 (CreateDataProperty 前置条件)。
	// receiver 是 proxy 时须经其 [[GetOwnProperty]] (gOPD trap) 读旧描述符,
	// [[DefineOwnProperty]] (defineProperty trap) 落地 —— Proxy 不实现
	// OwnPropertyStore, 直接 DefineOwn 会静默丢失 (trap-is-undefined /
	// trap-is-missing-receiver-multiple-calls 族)。
	if rp, isProxyRecv := receiver.(*object.Proxy); isProxyRecv {
		recDesc, recFound, derr := vm.proxyReceiverOwnDesc(rp, key)
		if derr != nil {
			return false, derr
		}
		if recFound {
			if _, isAcc := recDesc.Value.(*object.Accessor); isAcc {
				return false, nil
			}
			if !recDesc.Writable {
				return false, nil
			}
			// 规范 10.1.9.1 step 2.e.iv: Receiver.[[DefineOwnProperty]](P,
			// { [[Value]]: V }) —— 只更新值, 保留已有描述符标志。
			if err := vm.proxyReceiverDefineValue(rp, key, val); err != nil {
				return false, err
			}
			return true, nil
		}
		// step 2.e.ii: CreateDataProperty(Receiver, P, V) 用全 true 描述符。
		if err := vm.proxyReceiverDefine(rp, key, object.DataProperty(val)); err != nil {
			return false, err
		}
		return true, nil
	}
	if rs, ok := receiver.(object.OwnPropertyStore); ok {
		recDesc, recFound := rs.OwnDescriptor(key)
		if recFound {
			if _, isAcc := recDesc.Value.(*object.Accessor); isAcc {
				return false, nil
			}
			if !recDesc.Writable {
				return false, nil
			}
		}
		// 3. CreateDataProperty(receiver, key, val)
		rs.DefineOwn(key, object.DataProperty(val))
	}
	return true, nil
}

// proxyReceiverOwnDesc 经 receiver proxy 的 getOwnPropertyDescriptor trap
// 读 [[GetOwnProperty]] (嵌套 proxy 沿 target 链递归)。
func (vm *VM) proxyReceiverOwnDesc(rp *object.Proxy, key string) (object.PropertyDescriptor, bool, error) {
	res, handled, err := vm.proxyTrap(rp, "getOwnPropertyDescriptor", []object.Value{rp.Target, object.NewString(key)})
	if err != nil {
		return object.PropertyDescriptor{}, false, err
	}
	if !handled {
		if tp, ok := rp.Target.(*object.Proxy); ok {
			return vm.proxyReceiverOwnDesc(tp, key)
		}
		if store, ok := rp.Target.(object.OwnPropertyStore); ok {
			d, found := store.OwnDescriptor(key)
			return d, found && !d.Deleted, nil
		}
		return object.PropertyDescriptor{}, false, nil
	}
	if res == nil || res == object.UndefinedSingleton {
		return object.PropertyDescriptor{}, false, nil
	}
	d, ok := descFromValue(res)
	return d, ok, nil
}

// proxyReceiverDefine 经 receiver proxy 的 defineProperty trap 落地
// [[DefineOwnProperty]] (嵌套 proxy 沿 target 链递归), 用于
// CreateDataProperty(Receiver, P, V) —— desc 携带完整属性标志。
func (vm *VM) proxyReceiverDefine(rp *object.Proxy, key string, desc object.PropertyDescriptor) error {
	return vm.proxyReceiverDefineDesc(rp, key, desc, false)
}

// proxyReceiverDefineValue 实现 OrdinarySetWithOwnDescriptor step 2.e.iv:
// 只传 PropertyDescriptor { [[Value]]: V }, 不覆盖已有属性的
// writable/enumerable/configurable 标志 (否则函数 prototype 的
// configurable:false 会被冲成 true)。
func (vm *VM) proxyReceiverDefineValue(rp *object.Proxy, key string, val object.Value) error {
	return vm.proxyReceiverDefineDesc(rp, key, object.PropertyDescriptor{Value: val}, true)
}

func (vm *VM) proxyReceiverDefineDesc(rp *object.Proxy, key string, desc object.PropertyDescriptor, partial bool) error {
	descObj := object.NewObject()
	if desc.Value != nil {
		descObj.SetProperty("value", desc.Value)
	}
	if !partial {
		descObj.SetProperty("writable", object.NewBoolean(desc.Writable))
		descObj.SetProperty("enumerable", object.NewBoolean(desc.Enumerable))
		descObj.SetProperty("configurable", object.NewBoolean(desc.Configurable))
	}
	_, handled, err := vm.proxyTrap(rp, "defineProperty", []object.Value{rp.Target, object.NewString(key), descObj})
	if err != nil {
		return err
	}
	if !handled {
		if tp, ok := rp.Target.(*object.Proxy); ok {
			return vm.proxyReceiverDefineDesc(tp, key, desc, partial)
		}
		if store, ok := rp.Target.(object.OwnPropertyStore); ok {
			if partial {
				if d, found := store.OwnDescriptor(key); found && !d.Deleted {
					// 仅更新 [[Value]], 保留原有全部属性标志。
					if sr, has := rp.Target.(interface {
						SetPropertyResult(string, object.Value) bool
					}); has {
						sr.SetPropertyResult(key, desc.Value)
					} else {
						d.Value = desc.Value
						store.DefineOwn(key, d)
					}
					return nil
				}
			}
			store.DefineOwn(key, desc)
		}
	}
	return nil
}

// descFromValue 把 trap 返回的描述符对象折成 PropertyDescriptor。
// 缺失字段按规范 undefined 处理 (数据属性 writable/enumerable/configurable
// 缺省为 false —— 数据属性在此路径只用于写语义判定, 默认 false 保守安全)。
func descFromValue(v object.Value) (object.PropertyDescriptor, bool) {
	store, ok := v.(object.OwnPropertyStore)
	if !ok {
		return object.PropertyDescriptor{}, false
	}
	var d object.PropertyDescriptor
	if dv, found := store.OwnDescriptor("value"); found && !dv.Deleted {
		d.Value = dv.Value
	}
	if wv, found := store.OwnDescriptor("writable"); found && !wv.Deleted {
		d.Writable = object.IsTruthyValue(wv.Value)
	}
	if ev, found := store.OwnDescriptor("enumerable"); found && !ev.Deleted {
		d.Enumerable = object.IsTruthyValue(ev.Value)
	}
	if cv, found := store.OwnDescriptor("configurable"); found && !cv.Deleted {
		d.Configurable = object.IsTruthyValue(cv.Value)
	}
	return d, true
}

// proxySet 处理对代理的属性写入。

func (vm *VM) proxySet(proxy *object.Proxy, key string, val, receiver object.Value) error {
	_, err := vm.proxySetResult(proxy, key, val, receiver)
	return err
}

// proxySetResult 同 proxySet, 但额外报告 [[Set]] 是否成功 (trap 返回 falsy
// 时严格模式赋值须抛 TypeError, 见 SetMutableBinding / 严格模式 PutValue)。
func (vm *VM) proxySetResult(proxy *object.Proxy, key string, val, receiver object.Value) (bool, error) {
	res, handled, err := vm.proxyTrap(proxy, "set", []object.Value{proxy.Target, object.NewString(key), val, receiver})
	if err != nil {
		return false, err
	}
	if !handled {
		// 无 trap: 转发到目标, 保留 [[Set]] 成功/失败结果
		return vm.proxyForwardSet(proxy.Target, key, val, receiver)
	}
	// 有 trap: falsy → 静默失败; true 后须做 [[Set]] 不变量校验
	// (10.5.6 step 20-23):
	//   - target 访问器且不可配置且 setter 缺失 (receiver != target) → TypeError;
	//   - target 数据且不可配置不可写且 V 与 target 值不同 → TypeError。
	if !object.IsTruthyValue(res) {
		return false, nil
	}
	if td, found := proxyTargetDescOf(proxy, key); found {
		if acc, isAcc := td.Value.(*object.Accessor); isAcc {
			if !td.Configurable && (acc.Setter == nil || !object.IsCallable(acc.Setter)) && !strictEquals(receiver, proxy.Target) {
				return true, typeErrorThrow("proxy 'set': non-configurable accessor property without a setter on a different receiver")
			}
		} else if !td.Configurable && !td.Writable && !strictEquals(val, td.Value) {
			return true, typeErrorThrow("proxy 'set': non-configurable non-writable target property cannot be changed")
		}
	}
	return true, nil
}

// proxyForwardHas 无 has trap 时对 target 转发 [[HasProperty]]。
// 不能直接用 target.GetProperty: 数组越界/洞在 [[Get]] 语义下返回
// (undefined, true), 而 [[HasProperty]] 必须返回 false
// (has/trap-is-undefined-target-is-proxy 族的 `2 in Proxy([1,2], {})`)。
// 复用 inOperator 的普通对象 [[HasProperty]] 语义 (含原型链 Proxy 分发)。
func (vm *VM) proxyForwardHas(target object.Value, key string) (bool, error) {
	if tp, ok := target.(*object.Proxy); ok {
		return vm.proxyHas(tp, key)
	}
	res := vm.inOperator(target, object.NewString(key))
	if errObj, isErr := res.(*object.Error); isErr {
		return false, &ThrowError{Value: errObj}
	}
	return object.IsTruthyValue(res), nil
}

// proxyHas 处理对代理的属性存在性检查 (in 操作符)。

func (vm *VM) proxyHas(proxy *object.Proxy, key string) (bool, error) {
	res, handled, err := vm.proxyTrap(proxy, "has", []object.Value{proxy.Target, object.NewString(key)})
	if err != nil {
		return false, err
	}
	if !handled {
		// 无 trap: 转发到目标
		return vm.proxyForwardHas(proxy.Target, key)
	}
	// [[HasProperty]] 不变量 (9.5.7 step 11 / 10.5.8): trap 报 false 时,
	// 只有 target 自有属性描述符存在才进一步校验:
	//   - targetDesc.[[Configurable]] 为 false → TypeError;
	//   - target 不可扩展 → TypeError。
	// 若 targetDesc 不存在, 即使 target 不可扩展, 报 false 也是合法的
	// (import defer 延迟命名空间对未导出键的 "in" 探测即依赖此点)。
	if !object.IsTruthyValue(res) {
		if td, found := proxyTargetDescOf(proxy, key); found {
			if !td.Configurable {
				return false, typeErrorThrow("proxy 'has': target property is non-configurable")
			}
			if !proxyTargetExtensibleOf(proxy) {
				return false, typeErrorThrow("proxy 'has': trap returned false for a non-extensible target")
			}
		}
	}
	return object.IsTruthyValue(res), nil
}

// proxyForwardDelete 无 deleteProperty trap 时对 target 转发 [[Delete]]。
func (vm *VM) proxyForwardDelete(target object.Value, key string) (bool, error) {
	if tp, ok := target.(*object.Proxy); ok {
		return vm.proxyDelete(tp, key)
	}
	if o, ok := target.(*object.Object); ok {
		return o.DeleteProperty(key), nil
	}
	if arr, ok := target.(*object.Array); ok {
		return arr.DeleteOwn(key), nil
	}
	// 函数类 (length/name/prototype)、GlobalObject、TypedArray 等通过
	// PropDeleter 落自有属性删除 (见 OP_DELETE 同款分支)。此前只认
	// *Object / *Array, 导致 `delete Proxy(function(){}, {}) 的 length`
	// 返回 true 却未真正删除 (deleteProperty/trap-is-missing-target-is-proxy)。
	if ds, ok := target.(object.PropDeleter); ok {
		return ds.DeleteOwn(key), nil
	}
	return true, nil
}

// proxyDelete 处理对代理的 delete 操作 (deleteProperty trap, T5 r8dXes)。
// 此前 OP_DELETE 对 proxy 无分支 —— trap 存在时既不分发也不校验可调用性。

func (vm *VM) proxyDelete(proxy *object.Proxy, key string) (bool, error) {
	res, handled, err := vm.proxyTrap(proxy, "deleteProperty", []object.Value{proxy.Target, object.NewString(key)})
	if err != nil {
		return false, err
	}
	if !handled {
		// 无 trap: 转发到目标
		return vm.proxyForwardDelete(proxy.Target, key)
	}
	// [[Delete]] 不变量 (10.5.7 step 14-15): trap 报 true 但 target 自有
	// 属性不可配置 → TypeError。
	if object.IsTruthyValue(res) {
		if td, found := proxyTargetDescOf(proxy, key); found && !td.Configurable {
			return false, typeErrorThrow("proxy 'deleteProperty': target property is non-configurable")
		}
	}
	return object.IsTruthyValue(res), nil
}

// proxyApply 处理对代理的调用 (apply trap)。

func (vm *VM) proxyApply(proxy *object.Proxy, thisArg object.Value, args []object.Value) (object.Value, error) {
	res, handled, err := vm.proxyTrap(proxy, "apply", []object.Value{proxy.Target, thisArg, object.NewArray(args)})
	if err != nil {
		return nil, err
	}
	if !handled {
		// 无 trap: 转发调用目标; target 是嵌套 proxy 时递归走其 apply trap
		if tp, ok := proxy.Target.(*object.Proxy); ok {
			return vm.proxyApply(tp, thisArg, args)
		}
		if !object.IsCallable(proxy.Target) {
			return nil, typeErrorThrow("%s is not a function", proxy.Target.Inspect())
		}
		return vm.callFunction(proxy.Target, thisArg, args)
	}
	return res, nil
}

// proxyConstruct 处理对代理的 new 调用。
// 注意: OP_NEW 侧已先校验 IsConstructor(proxy) (target 可构造), 因此带
// construct trap 的 proxy 只要 target 不可构造就不会走到这里。
// newTarget 是规范 [[Construct]] 的第三参 (EvaluateNew: newTarget = 被构造的
// 代理本身; Reflect.construct 显式传入) —— 此前 trap 拿不到它,
// construct/call-parameters-new-target 族失败。

func (vm *VM) proxyConstruct(proxy *object.Proxy, args []object.Value, newTarget object.Value) (object.Value, error) {
	res, handled, err := vm.proxyTrap(proxy, "construct", []object.Value{proxy.Target, object.NewArray(args), newTarget})
	if err != nil {
		return nil, err
	}
	if !handled {
		// 无 trap: 以 new 方式调用目标; target 是嵌套 proxy 时递归
		// (newTarget 保持不变, 规范 [[Construct]] step 6.a)。
		if tp, ok := proxy.Target.(*object.Proxy); ok {
			return vm.proxyConstruct(tp, args, newTarget)
		}
		newObj := object.NewObject()
		// 规范 target.[[Construct]](args, newTarget) → OrdinaryCreateFrom-
		// Constructor(newTarget) → GetPrototypeFromConstructor:
		// Get(newTarget, "prototype") 对 proxy newTarget 须经其 get trap
		// (trap 可在读取中撤销代理); 原型非对象时 GetFunctionRealm(newTarget)
		// 对 revoked proxy 抛 TypeError (base-ctor-revoked-proxy 族, T5 r8dXes)。
		// 仅 proxy newTarget 走此路径, 其余 newTarget 保持既有口径。
		if ntp, isProxy := newTarget.(*object.Proxy); isProxy {
			proto, perr := vm.proxyGet(ntp, "prototype", newTarget)
			if perr != nil {
				return nil, perr
			}
			if object.IsObjectLike(proto) {
				newObj = object.NewObjectWithProto(proto)
			} else if ntp.IsRevoked || ntp.Target == nil {
				return nil, typeErrorThrow("Cannot construct a proxy that has been revoked")
			}
		}
		result, err := vm.callFunction(proxy.Target, newObj, args)
		if err != nil {
			return nil, err
		}
		// 构造语义: 若构造器返回对象则用之，否则用新对象
		if result != nil && object.IsObjectLike(result) {
			return result, nil
		}
		return newObj, nil
	}
	// 规范 Construct: trap 结果必须是对象, 否则 TypeError
	if res != nil && !object.IsObjectLike(res) {
		return nil, typeErrorThrow("proxy [[Construct]] must return an object")
	}
	return res, nil
}

// findTypedArrayInProtoChain 返回 obj 原型链上的首个 TypedArray (不含 obj 自身)。
// 普通接收者 (Object/Array/String 包装等) 赋值时, 规范 OrdinarySet 会沿原型链
// 走到 TypedArray 的 [[Set]] (Integer-Indexed exotic)。
func findTypedArrayInProtoChain(obj object.Value) *object.TypedArray {
	cur := object.ProtoOf(obj)
	for i := 0; cur != nil && i < 64; i++ {
		if ta, ok := cur.(*object.TypedArray); ok {
			return ta
		}
		cur = object.ProtoOf(cur)
	}
	return nil
}

// typedArrayProtoSet 处理赋值落到原型链上 TypedArray 的规范数值索引键的情形:
//   - immutable buffer → false (不建属性; 严格模式由调用方抛 TypeError);
//   - 无效索引 → true, 不建属性、不转换值;
//   - 有效索引 → handled=false, 交回既有路径在 receiver 上建数据属性 (不转换值)。
func typedArrayProtoSet(receiver object.Value, ta *object.TypedArray, name string, val object.Value) (handled bool, ok bool) {
	f, canon := object.CanonicalNumericIndexString(name)
	if !canon {
		return false, false
	}
	if st, isStore := receiver.(object.OwnPropertyStore); isStore {
		if _, own := st.OwnDescriptor(name); own {
			return false, false
		}
	}
	if ta.Buffer != nil && ta.Buffer.Immutable {
		return true, false
	}
	if !ta.IsValidIntegerIndex(f) {
		return true, true
	}
	return false, false
}
