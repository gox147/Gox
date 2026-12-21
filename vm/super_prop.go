package vm

import (
	"github.com/14752222/Gox/object"
)

// super 属性访问的 receiver 感知实现 (规范 MakeSuperPropertyReference:
// base = home.[[GetPrototypeOf]](), 真正的接收者 receiver 是当前 this)。
// 旧实现直接用 base 自身作为 receiver (OP_GET_PROP / OP_SET_INDEX), 导致
// super.x 的 getter/setter 里 this 错成父类原型; 写入也落在 base 而不是
// this 上 (prop-dot-obj-ref-this / prop-dot-cls-ref-this /
// prop-dot-obj-ref-strict / setter-super-prop 等族)。

// superGetterReceiver 找到 base 上 name 的读取入口, 以 receiver 作为 getter
// 的 this。优先走带 receiver 的实现 (*object.Object 的 GetPropertyWithReceiver)。
func (vm *VM) getSuperProperty(base, receiver, key object.Value, name string, computed bool) (object.Value, bool, error) {
	if computed {
		nk := vm.normalizeIndexKey(key)
		if err := vm.checkCallbackErr(); err != nil {
			return nil, false, err
		}
		name = toJSString(nk)
	}
	if proxy, ok := base.(*object.Proxy); ok {
		v, err := vm.proxyGet(proxy, name, receiver)
		if err != nil {
			return nil, false, err
		}
		return v, true, nil
	}
	if gr, ok := base.(interface {
		GetPropertyWithReceiver(string, object.Value) (object.Value, bool)
	}); ok {
		v, found := gr.GetPropertyWithReceiver(name, receiver)
		if found {
			if terr := namespaceThrowError(v); terr != nil {
				return nil, false, terr
			}
		}
		return v, found, nil
	}
	// 其余类型: 退回普通属性读取 (base 当 receiver 的近似)。
	v, found, err := vm.getPropProtoAware(base, name)
	if err != nil {
		return nil, false, err
	}
	return v, found, nil
}

// setSuperProperty 实现 super 属性写入的 [[Set]](base, key, val, receiver):
// 先在 base 的原型链上找自有描述符 (OrdinarySetWithOwnDescriptor):
//   - 访问器: 以 receiver 为 this 调 setter; 无 setter → 失败;
//   - 数据属性: 不可写 → 失败; 可写 → 在 receiver 上创建/更新数据属性;
//   - 未找到: 在 receiver 上创建数据属性 (不可扩展 → 失败)。
//
// 返回值 ok 表示 [[Set]] 是否成功; 严格模式下失败由调用方抛 TypeError。
func (vm *VM) setSuperProperty(base, receiver, key, val object.Value, name string, computed bool) (bool, error) {
	if computed {
		nk := vm.normalizeIndexKey(key)
		if err := vm.checkCallbackErr(); err != nil {
			return false, err
		}
		name = toJSString(nk)
	}
	cur := base
	var desc object.PropertyDescriptor
	found := false
	for cur != nil {
		if p, ok := cur.(*object.Proxy); ok {
			return vm.proxySetResult(p, name, val, receiver)
		}
		if store, ok := cur.(object.OwnPropertyStore); ok {
			if d, ok2 := store.OwnDescriptor(name); ok2 && !d.Deleted {
				desc = d
				found = true
				break
			}
		}
		cur = object.ProtoOf(cur)
	}
	if found {
		if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
			if acc.Setter != nil && object.IsCallable(acc.Setter) {
				object.CallFunction(acc.Setter, receiver, val)
				return true, nil
			}
			return false, nil
		}
		if !desc.Writable {
			return false, nil
		}
	}
	// 在 receiver 上创建/更新数据属性。
	// receiver 自有属性是命名空间未初始化绑定时, [[GetOwnProperty]] 的
	// 值读取抛 ReferenceError (super-access-to-tdz-binding 族)。
	if store, isStore := receiver.(object.OwnPropertyStore); isStore {
		if rd, ok := store.OwnDescriptor(name); ok && !rd.Deleted {
			if terr := namespaceThrowError(rd.Value); terr != nil {
				return false, terr
			}
		}
	}
	if sr, ok := receiver.(interface {
		SetPropertyResult(string, object.Value) bool
	}); ok {
		return sr.SetPropertyResult(name, val), nil
	}
	receiver.SetProperty(name, val)
	return true, nil
}
