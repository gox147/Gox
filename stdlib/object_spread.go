package stdlib

import (
	"strconv"

	"github.com/14752222/Gox/object"
)

// SpreadCopyDataProperties 实现对象字面量展开 CopyDataProperties(target, source)
// (ECMA-262 14.3.3.3 / 13.2.5.5): 按 source.[[OwnPropertyKeys]] 的顺序，
// 只复制可枚举自有属性，并通过 [[Get]] 取访问器值，用 CreateDataProperty
// 写到 target (恒为字面量新建的普通对象)。
//
// 返回 nil 表示成功；非 nil 是将要抛出的异常值 (可被 VM handleThrow 捕获)。
func SpreadCopyDataProperties(dst *object.Object, src object.Value) object.Value {
	if dst == nil || src == nil || src == object.UndefinedSingleton || src == object.NullSingleton {
		return nil
	}
	// 字符串原始值: ToObject 后自有可枚举键为 UTF-16 码元索引。
	if s, ok := src.(*object.String); ok {
		n := object.UTF16Len(s.Value)
		for i := 0; i < n; i++ {
			ch, _ := object.CharAtUTF16(s.Value, i)
			dst.DefineOwnProperty(strconv.Itoa(i), object.DataProperty(object.NewString(ch)))
		}
		return nil
	}
	if _, ok := src.(*object.Number); ok {
		return nil
	}
	if _, ok := src.(*object.Boolean); ok {
		return nil
	}
	if _, ok := src.(*object.Symbol); ok {
		return nil
	}
	if _, ok := src.(*object.BigInt); ok {
		return nil
	}

	// Proxy: [[OwnPropertyKeys]] 走 ownKeys trap + 不变式；逐键先经
	// [[GetOwnProperty]] 取描述符 (滤掉不可枚举键，避免对它们触发 get trap)，
	// 再经 [[Get]] 取原值。
	if p, ok := src.(*object.Proxy); ok {
		keys, errV := proxyOwnKeysInvariant(p)
		if errV != nil {
			return errV
		}
		for _, keyVal := range keys {
			descVal := proxyGetOwnPropertyDescriptor(p, keyVal)
			if descVal == nil || descVal == object.UndefinedSingleton {
				continue
			}
			if errV, isErr := descVal.(*object.Error); isErr {
				return errV
			}
			if !object.IsObjectValue(descVal) {
				continue
			}
			if !resDescBool(descVal, "enumerable") {
				continue
			}
			val, errV := spreadGet(src, keyVal)
			if errV != nil {
				return errV
			}
			spreadDefine(dst, keyVal, val)
		}
		return nil
	}

	// 普通对象/数组/函数/内建实例: [[OwnPropertyKeys]] = 字符串自有键
	// (整数索引升序 + 插入序) 后接 Symbol 自有键 (插入序)。
	var keys []object.Value
	if store, ok := src.(object.OwnPropertyStore); ok {
		for _, k := range store.OwnKeys() {
			keys = append(keys, object.NewString(k))
		}
	}
	if sp, ok := src.(object.SymbolPropertyStore); ok {
		for _, sym := range sp.SymbolKeys() {
			keys = append(keys, sym)
		}
	}
	for _, keyVal := range keys {
		var d object.PropertyDescriptor
		var found bool
		if sym, isSym := keyVal.(*object.Symbol); isSym {
			if sp, ok := src.(object.SymbolPropertyStore); ok {
				d, found = sp.GetSymbolPropertyDescriptor(sym)
			}
		} else {
			if store, ok := src.(object.OwnPropertyStore); ok {
				d, found = store.OwnDescriptor(keyVal.(*object.String).Value)
			}
		}
		if !found || d.Deleted || !d.Enumerable {
			continue
		}
		val, errV := spreadGet(src, keyVal)
		if errV != nil {
			return errV
		}
		spreadDefine(dst, keyVal, val)
	}
	return nil
}

func spreadDefine(dst *object.Object, keyVal, val object.Value) {
	if sym, isSym := keyVal.(*object.Symbol); isSym {
		dst.DefineOwnSymbolProperty(sym, object.DataProperty(val))
		return
	}
	if s, isStr := keyVal.(*object.String); isStr {
		dst.DefineOwnProperty(s.Value, object.DataProperty(val))
	}
}

// spreadGet 实现 Get(src, key) (key 为已规范化的字符串或 Symbol 值)。
// Proxy 走 get trap，无 trap 沿 target 链转发 (receiver 始终是最外层代理)。
func spreadGet(src object.Value, keyVal object.Value) (object.Value, object.Value) {
	receiver := src
	cur := src
	for {
		p, ok := cur.(*object.Proxy)
		if !ok {
			break
		}
		res, handled, errV := proxyTrapDispatch(p, "get", keyVal, receiver)
		if errV != nil {
			return nil, errV
		}
		if handled {
			if res == nil {
				return object.UndefinedSingleton, nil
			}
			return res, nil
		}
		cur = p.Target
	}

	if sym, isSym := keyVal.(*object.Symbol); isSym {
		desc, found := object.LookupSymbolPropertyDescriptorChain(cur, sym)
		if !found {
			return object.UndefinedSingleton, nil
		}
		if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
			if acc.Getter != nil && object.IsCallable(acc.Getter) {
				v := object.CallFunction(acc.Getter, receiver)
				if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
					return nil, ev
				}
				if v == nil {
					return object.UndefinedSingleton, nil
				}
				return v, nil
			}
			return object.UndefinedSingleton, nil
		}
		if desc.Value == nil {
			return object.UndefinedSingleton, nil
		}
		return desc.Value, nil
	}

	key, ok := keyVal.(*object.String)
	if !ok {
		return object.UndefinedSingleton, nil
	}
	// 字符串原始值: 按码元索引取值。
	if s, isStr := cur.(*object.String); isStr {
		if i, err := strconv.Atoi(key.Value); err == nil {
			if ch, ok := object.CharAtUTF16(s.Value, i); ok {
				return object.NewString(ch), nil
			}
		}
		return object.UndefinedSingleton, nil
	}
	var val object.Value
	var found bool
	if gr, ok := cur.(interface {
		GetPropertyWithReceiver(string, object.Value) (object.Value, bool)
	}); ok {
		val, found = gr.GetPropertyWithReceiver(key.Value, receiver)
	} else {
		val, found = cur.GetProperty(key.Value)
	}
	if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
		return nil, ev
	}
	if !found {
		return object.UndefinedSingleton, nil
	}
	if val == nil {
		return object.UndefinedSingleton, nil
	}
	if e, isErr := val.(*object.Error); isErr && e.ForceThrow {
		return nil, e
	}
	return val, nil
}
