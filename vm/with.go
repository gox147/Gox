package vm

import (
	"fmt"

	"github.com/14752222/Gox/bytecode"
	"github.com/14752222/Gox/object"
)

// referenceErrorThrow 构造**可被 try/catch 捕获**的 ReferenceError 抛出信号
// (与 typeErrorThrow 同口径 —— 裸 fmt.Errorf 会被 vm 当成内部错误逃出 try)。
func referenceErrorThrow(format string, a ...any) error {
	return &ThrowError{Value: object.NewErrorWithName("ReferenceError", fmt.Sprintf(format, a...))}
}

func withRefOf(frame *Frame, operand uint16) *bytecode.WithRef {
	ref, _ := frame.Constants.Get(operand).(*bytecode.WithRef)
	return ref
}

// withHasProperty 对 with 绑定对象做 [[HasProperty]]:
//   - Proxy 走 vm.proxyHas (has trap + 不变量校验, 键为字符串原值);
//   - 其余值走 object.HasPropertyOf (逐层查自有描述符, 不触发 getter)。
func (vm *VM) withHasProperty(owner object.Value, name string) (bool, error) {
	if p, ok := owner.(*object.Proxy); ok {
		return vm.proxyHas(p, name)
	}
	return object.HasPropertyOf(owner, name), nil
}

// unscopablesExcludesValue 对 Get(bindingObject, @@unscopables) 的返回值做
// 规范 9.1.1.2.1 HasBinding step 5-7 的判定: 不是对象 → 不排除;
// 是对象 → 读其 name 属性, 真值即排除 (可能是 Proxy / 数组 / 普通对象)。

func (vm *VM) unscopablesExcludesValue(un object.Value, name string) (bool, error) {
	if un == nil || !object.IsObjectValue(un) {
		return false, nil
	}
	var v object.Value
	var found bool
	if p, ok := un.(*object.Proxy); ok {
		var err error
		v, err = vm.proxyGet(p, name, p)
		if err != nil {
			return false, err
		}
		found = true
	} else {
		v, found = un.GetProperty(name)
		if err := vm.checkCallbackErr(); err != nil {
			return false, err
		}
	}
	if found && v != nil && v.IsTruthy() {
		return true, nil
	}
	return false, nil
}

// unscopablesBlocked 判断对象 o 的 @@unscopables 是否把 name 排除出 with 作用域。
// 仅在属性已确认存在后调用 (规范: HasBinding 先 HasProperty 再读 @@unscopables)。

func (vm *VM) unscopablesBlocked(o *object.Object, name string) (bool, error) {
	un, found := object.LookupSymbolProperty(o, object.GetGlobalSymbol("Symbol.unscopables"))
	if !found {
		return false, nil
	}
	// LookupSymbolProperty 返回原始访问器, 需显式调用其 getter (可能抛异常)。
	if acc, isAcc := un.(*object.Accessor); isAcc {
		if acc.Getter == nil || !object.IsCallable(acc.Getter) {
			un = object.UndefinedSingleton
		} else {
			un = object.CallFunction(acc.Getter, o)
			if err := vm.checkCallbackErr(); err != nil {
				return false, err
			}
		}
	}
	return vm.unscopablesExcludesValue(un, name)
}

// withHasBinding 实现对象环境记录 HasBinding (规范 9.1.1.2.1):
// 先 HasProperty, 为真再读 @@unscopables 判定是否被排除。
func (vm *VM) withHasBinding(owner object.Value, name string) (bool, error) {
	switch o := owner.(type) {
	case *object.Proxy:
		found, err := vm.proxyHas(o, name)
		if err != nil || !found {
			return false, err
		}
		un, err := vm.proxyGetSymbol(o, object.GetGlobalSymbol("Symbol.unscopables"), o)
		if err != nil {
			return false, err
		}
		blocked, err := vm.unscopablesExcludesValue(un, name)
		if err != nil {
			return false, err
		}
		return !blocked, nil
	case *object.Object:
		found, err := vm.withHasProperty(o, name)
		if err != nil || !found {
			return false, err
		}
		blocked, err := vm.unscopablesBlocked(o, name)
		if err != nil {
			return false, err
		}
		return !blocked, nil
	case *object.GlobalObject:
		found, err := vm.withHasProperty(o, name)
		if err != nil || !found {
			return false, err
		}
		// globalThis 的 @@unscopables 存在符号键槽里, 同时在 with(globalThis)
		// 下必须按对象环境记录 HasBinding 判定 (规范 9.1.1.2.1)。
		un, has := object.LookupSymbolPropertyDescriptorChain(o, object.GetGlobalSymbol("Symbol.unscopables"))
		if !has {
			return true, nil
		}
		val := un.Value
		if acc, isAcc := val.(*object.Accessor); isAcc {
			if acc.Getter == nil || !object.IsCallable(acc.Getter) {
				val = object.UndefinedSingleton
			} else {
				val = object.CallFunction(acc.Getter, o)
				if err := vm.checkCallbackErr(); err != nil {
					return false, err
				}
			}
		}
		blocked, err := vm.unscopablesExcludesValue(val, name)
		if err != nil {
			return false, err
		}
		return !blocked, nil
	default:
		return vm.withHasProperty(owner, name)
	}
}

// withResolveSlot 按 with 对象槽位链 (内层在前) 做 ResolveBinding:
// 返回第一个 HasBinding 为真的 with 对象; 全部未命中返回 (nil, false)。
func (vm *VM) withResolveSlot(frame *Frame, ref *bytecode.WithRef) (object.Value, bool, error) {
	for _, slot := range ref.Slots {
		if slot < 0 || slot >= len(frame.Locals) {
			continue
		}
		obj := frame.Locals[slot]
		if obj == nil || obj == object.UndefinedSingleton || obj == object.NullSingleton {
			continue
		}
		found, err := vm.withHasBinding(obj, ref.Name)
		if err != nil {
			return nil, false, err
		}
		if found {
			return obj, true, nil
		}
	}
	return nil, false, nil
}

// withGetBindingValue 在已解析的对象环境记录上实现 GetBindingValue
// (规范 9.1.1.2.6): 先再查一次 HasProperty, 不存在时 strict 抛
// ReferenceError、sloppy 返回 undefined (不回退外层); 存在则 Get 该对象。

func (vm *VM) withGetBindingValue(owner object.Value, ref *bytecode.WithRef) (object.Value, error) {
	stillExists, err := vm.withHasProperty(owner, ref.Name)
	if err != nil {
		return nil, err
	}
	if !stillExists {
		if ref.Strict {
			return nil, referenceErrorThrow("%s is not defined", ref.Name)
		}
		return object.UndefinedSingleton, nil
	}
	if p, ok := owner.(*object.Proxy); ok {
		v, err := vm.proxyGet(p, ref.Name, p)
		if err != nil {
			return nil, err
		}
		if v == nil {
			v = object.UndefinedSingleton
		}
		return v, nil
	}
	v, _ := owner.GetProperty(ref.Name)
	if err := vm.checkCallbackErr(); err != nil {
		return nil, err
	}
	if v == nil {
		v = object.UndefinedSingleton
	}
	return v, nil
}

// ordinarySetFails 预测普通对象写入是否会失败 (用于 SetMutableBinding 严格模式
// 的 TypeError 判定): 自有/继承数据属性不可写、访问器无 setter、或需新建属性
// 但对象不可扩展。
func ordinarySetFails(o *object.Object, name string) bool {
	for cur := o; cur != nil; {
		if d, found := cur.Properties[name]; found && !d.Deleted {
			if acc, isAcc := d.Value.(*object.Accessor); isAcc {
				return acc.Setter == nil || !object.IsCallable(acc.Setter)
			}
			if cur == o {
				return !d.Writable
			}
			if !d.Writable {
				return true
			}
			return !o.Extensible
		}
		p := cur.Proto
		if p == nil {
			break
		}
		po, ok := p.(*object.Object)
		if !ok {
			// 原型是 Proxy / 内建等: 无法静态预测, 交给实际写入通路。
			return false
		}
		cur = po
	}
	return !o.Extensible
}

// withSet 在已解析的对象环境记录上实现 SetMutableBinding (规范 9.1.1.2.5):
// 先 HasProperty 得到 stillExists, 为假且 strict 抛 ReferenceError; 然后
// 执行 Set (严格模式写入失败抛 TypeError)。

func (vm *VM) withSet(owner object.Value, ref *bytecode.WithRef, val object.Value) error {
	stillExists, err := vm.withHasProperty(owner, ref.Name)
	if err != nil {
		return err
	}
	if !stillExists && ref.Strict {
		return referenceErrorThrow("%s is not defined", ref.Name)
	}
	switch o := owner.(type) {
	case *object.Proxy:
		okSet, err := vm.proxySetResult(o, ref.Name, val, o)
		if err != nil {
			return err
		}
		if !okSet && ref.Strict {
			return typeErrorThrow("'set' on proxy: trap returned falsish for property '%s'", ref.Name)
		}
		return nil
	case *object.Object:
		if ref.Strict && ordinarySetFails(o, ref.Name) {
			return typeErrorThrow("Cannot assign to read only property '%s' of object", ref.Name)
		}
		o.SetProperty(ref.Name, val)
		if err := vm.checkCallbackErr(); err != nil {
			return err
		}
		return nil
	default:
		owner.SetProperty(ref.Name, val)
		if err := vm.checkCallbackErr(); err != nil {
			return err
		}
		return nil
	}
}

// withDelete 删除 with 对象上的 name 属性 (对象环境记录 DeleteBinding)。
// 返回 [[Delete]] 的结果 (不可配置属性删除失败为 false)。
func (vm *VM) withDelete(owner object.Value, name string) (bool, error) {
	switch o := owner.(type) {
	case *object.Proxy:
		return vm.proxyDelete(o, name)
	case *object.Object:
		return o.DeleteProperty(name), nil
	default:
		if del, ok := owner.(interface{ DeleteOwn(string) bool }); ok {
			return del.DeleteOwn(name), nil
		}
		return true, nil
	}
}

// withFallbackLoad: with 链未命中时的回退读 (局部槽 / 全局按名)。
func (vm *VM) withFallbackLoad(frame *Frame, ref *bytecode.WithRef) (object.Value, error) {
	if !ref.LocalFallback {
		if gv, ok := vm.globals.Get(ref.Name); ok {
			return gv, nil
		}
		return nil, referenceErrorThrow("%s is not defined", ref.Name)
	}
	if ref.FallbackSlot >= 0 && ref.FallbackSlot < len(frame.Locals) && frame.Locals[ref.FallbackSlot] != nil {
		return frame.Locals[ref.FallbackSlot], nil
	}
	return nil, referenceErrorThrow("Cannot access lexical declaration '%s' before initialization", ref.Name)
}

// withFallbackStore: with 链未命中时的回退写 (局部槽 / 全局按名)。
func (vm *VM) withFallbackStore(frame *Frame, ref *bytecode.WithRef, val object.Value) error {
	if !ref.LocalFallback {
		if vm.globals.IsConst(ref.Name) {
			return typeErrorThrow("Assignment to constant variable: %s", ref.Name)
		}
		if _, exists := vm.globals.Get(ref.Name); exists {
			vm.globals.Set(ref.Name, val)
			return nil
		}
		if ref.Strict {
			return referenceErrorThrow("%s is not defined", ref.Name)
		}
		// 隐式赋值创建的全局: globalThis 的自有可配置属性。
		vm.globals.DeclareImplicit(ref.Name, val)
		return nil
	}
	if ref.IsConst {
		return typeErrorThrow("Assignment to constant variable: %s", ref.Name)
	}
	vm.storeLocalSlot(frame, ref.FallbackSlot, val)
	return nil
}
