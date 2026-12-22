package runtime

import (
	"unicode/utf8"

	"github.com/14752222/Gox/object"
)

// Iterator 表示 JavaScript 的迭代器协议。
// 任何具有 [Symbol.iterator] 方法的对象都可以产生迭代器。
// for...of 循环使用迭代器协议遍历可迭代对象。
type Iterator struct {
	// target 是被迭代的对象
	target object.Value
	// index 是当前迭代位置 (用于数组和字符串)
	index int
	// keys 是对象属性的键列表 (用于 Object.keys 迭代)
	keys []string
	// kind 表示迭代类型: "array", "string", "object", "callback"
	kind string
	// nextFn 用于 "callback" 型迭代器，直接驱动 JS 层迭代器
	nextFn func() (object.Value, bool)
	// stepFn 用于可报告 JS 抛出值的 callback 型迭代器 (JSIterator 适配器):
	// 返回 (value, done, thrownValue)。thrownValue 非 nil 表示底层 next()
	// 抛错/返回错误值, 由 VM 调用点走正常抛异常流程 (try/catch 可捕获)。
	// NextStep 优先使用它; 旧的 nextFn 路径保持兼容 (无错误通道)。
	stepFn func() (object.Value, bool, object.Value)
}

// NewJSIteratorAdapter 把 JS 层 JSIterator 适配为 runtime.Iterator。
// 普通内置迭代器 (ReturnHook == nil) 走 NextFn 快路径; Iterator helper
// 派生迭代器经 JS 可见的 next() 方法驱动, 保证 PendingErr / genState /
// 重入校验等语义与直接调用 iterator.next() 完全一致 (for...of 此前用
// 原始 NextFn, 会吞掉 helper 的延迟错误)。
func NewJSIteratorAdapter(it *object.JSIterator) *Iterator {
	out := &Iterator{kind: "jsiterator"}
	out.stepFn = func() (object.Value, bool, object.Value) {
		if it.ReturnHook == nil && it.PendingErr == nil {
			v, done := it.Next()
			if it.PendingErr != nil {
				ev := it.PendingErr
				it.PendingErr = nil
				return object.UndefinedSingleton, true, ev
			}
			if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
				return object.UndefinedSingleton, true, ev
			}
			return v, done, nil
		}
		nextFn, found := it.GetProperty("next")
		if !found || !object.IsCallable(nextFn) {
			return object.UndefinedSingleton, true,
				object.NewTypeError("iterator has no callable next()")
		}
		res := object.CallFunction(nextFn, it)
		if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
			return object.UndefinedSingleton, true, ev
		}
		step, ok := res.(*object.Object)
		if !ok {
			return object.UndefinedSingleton, true,
				object.NewTypeError("iterator next() must return an object")
		}
		doneVal, _ := step.GetProperty("done")
		if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
			return object.UndefinedSingleton, true, ev
		}
		if doneVal != nil && doneVal.IsTruthy() {
			return object.UndefinedSingleton, true, nil
		}
		val, _ := step.GetProperty("value")
		if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
			return object.UndefinedSingleton, true, ev
		}
		if val == nil {
			val = object.UndefinedSingleton
		}
		return val, false, nil
	}
	return out
}

// NextStep 步进一次并携带可能抛出的 JS 异常值 (无异常时第三返回值为 nil)。
func (it *Iterator) NextStep() (object.Value, bool, object.Value) {
	if it.stepFn != nil {
		return it.stepFn()
	}
	v, d := it.Next()
	return v, d, nil
}

// NewArrayIterator 创建数组迭代器
func NewArrayIterator(arr *object.Array) *Iterator {
	return &Iterator{
		target: arr,
		index:  0,
		kind:   "array",
	}
}

// NewStringIterator 创建字符串迭代器
func NewStringIterator(s *object.String) *Iterator {
	return &Iterator{
		target: s,
		index:  0,
		kind:   "string",
	}
}

// appendForInProtoKeys 按规范 sec-enumerate-object-properties 补上
// [[Prototype]] 链上的可枚举字符串键。接收者自有可枚举键由调用方传入
// (保持各类型的既有口径与顺序); 内层自有属性 (含不可枚举) 遮蔽外层同名键。
// 放在 runtime 层而非 runLoop 的 switch 里, 是为了不让 for-in 逻辑撑大
// VM 热分派 switch 影响 fib28 等无关路径的二进制布局/内联。
func appendForInProtoKeys(target object.Value, ownEnum []string) []string {
	shadowed := make(map[string]bool, len(ownEnum))
	if store, ok := target.(object.OwnPropertyStore); ok {
		for _, k := range store.OwnKeys() {
			shadowed[k] = true
		}
	}
	for _, k := range ownEnum {
		shadowed[k] = true
	}
	out := make([]string, 0, len(ownEnum)+4)
	for _, k := range ownEnum {
		if !object.IsPrivateHiddenKey(k) {
			out = append(out, k)
		}
	}
	cur := object.ProtoOf(target)
	for cur != nil && !object.IsFalsy(cur) {
		if store, ok := cur.(object.OwnPropertyStore); ok {
			for _, k := range store.OwnKeys() {
				if shadowed[k] || object.IsPrivateHiddenKey(k) {
					continue
				}
				shadowed[k] = true
				if d, ok := store.OwnDescriptor(k); ok && d.Enumerable {
					out = append(out, k)
				}
			}
		}
		cur = object.ProtoOf(cur)
	}
	return out
}

// NewObjectKeysIterator 创建对象键迭代器 (用于 for...in)。
func NewObjectKeysIterator(o *object.Object) *Iterator {
	return &Iterator{
		target: o,
		index:  0,
		keys:   appendForInProtoKeys(o, o.EnumerableKeys()),
		kind:   "object",
	}
}

// NewObjectKeysIteratorWithKeys 使用给定的键列表创建对象键迭代器。
// 用于数组的 for...in (索引键)，以及函数/包装对象等 OwnPropertyStore 分支。
func NewObjectKeysIteratorWithKeys(target object.Value, keys []string) *Iterator {
	return &Iterator{
		target: target,
		index:  0,
		keys:   appendForInProtoKeys(target, keys),
		kind:   "object",
	}
}

// NewCallbackIterator 用 next 回调创建迭代器 (包装 JS 层迭代器对象)。
func NewCallbackIterator(nextFn func() (object.Value, bool)) *Iterator {
	return &Iterator{kind: "callback", nextFn: nextFn}
}

// Next 返回迭代器的下一个值。
// 返回: (value, done)
// 当 done 为 true 时，迭代结束。
func (it *Iterator) Next() (object.Value, bool) {
	switch it.kind {
	case "array":
		arr, ok := it.target.(*object.Array)
		if !ok {
			return object.UndefinedSingleton, true
		}
		if it.index >= len(arr.Elements) {
			return object.UndefinedSingleton, true
		}
		val := arr.Elements[it.index]
		if val == nil {
			val = object.UndefinedSingleton
		}
		it.index++
		return val, false

	case "string":
		s, ok := it.target.(*object.String)
		if !ok {
			return object.UndefinedSingleton, true
		}
		if it.index >= len(s.Value) {
			return object.UndefinedSingleton, true
		}
		// 按 Unicode 码点迭代 (spec sec-string.prototype-@@iterator):
		// 此前 string(s.Value[it.index]) 按**字节**切片, 多字节 UTF-8
		// 字符被拆成 mojibake 单元 (for...of "×ã" 产出 0xC3/0x97...),
		// test262 property-escapes / String 迭代族因此整批失败。
		// utf8.RuneError 且宽度 1 时的原始字节保留 (lone surrogate 等
		// 非 UTF-8 序列在 JS 串里是合法码元序列, 逐字节产出近似)。
		r, size := utf8.DecodeRuneInString(s.Value[it.index:])
		if r == utf8.RuneError && size == 1 {
			// 无法解码的原始字节: 作为单码元产出
			ch := s.Value[it.index : it.index+1]
			it.index++
			return object.NewString(ch), false
		}
		it.index += size
		return object.NewString(string(r)), false

	case "object":
		// for...in: 遍历对象自有键
		if it.index >= len(it.keys) {
			return object.UndefinedSingleton, true
		}
		k := it.keys[it.index]
		it.index++
		return object.NewString(k), false

	case "callback":
		if it.nextFn == nil {
			return object.UndefinedSingleton, true
		}
		return it.nextFn()

	case "jsiterator":
		if it.stepFn != nil {
			v, d, _ := it.stepFn()
			return v, d
		}
		return object.UndefinedSingleton, true
	}

	return object.UndefinedSingleton, true
}

// Type 返回迭代器类型标识
func (it *Iterator) Type() object.ObjectType { return object.ITERATOR_OBJ }

// Inspect 返回迭代器的字符串表示
func (it *Iterator) Inspect() string {
	return "[Iterator]"
}

// IsTruthy 返回迭代器的布尔值
func (it *Iterator) IsTruthy() bool { return true }

// GetProperty 获取迭代器属性
func (it *Iterator) GetProperty(name string) (object.Value, bool) {
	return nil, false
}

// SetProperty 设置迭代器属性 (不允许)
func (it *Iterator) SetProperty(name string, val object.Value) {}

// GetIterable 判断值是否可迭代，并返回对应的迭代器。
// 在 JavaScript 中，Array/String/Map/Set 及任何实现了 [Symbol.iterator]
// 的对象都是可迭代的。
func GetIterable(val object.Value) (*Iterator, bool) {
	switch v := val.(type) {
	case *object.Array:
		return NewArrayIterator(v), true
	case *object.String:
		return NewStringIterator(v), true
	case *object.TypedArray:
		it := object.NewArrayIterator(v.ToArray())
		return &Iterator{kind: "callback", nextFn: func() (object.Value, bool) {
			return it.Next()
		}}, true
	case *object.JSIterator:
		// JS 层迭代器 (arr.keys() / Iterator helpers 的产物):
		// 错误感知适配器 —— helper 的 next() 抛错经 NextStep 交给 VM 抛出。
		return NewJSIteratorAdapter(v), true
	case *object.Map:
		// for...of over Map 按规范迭代 [key, value] 对
		it := object.NewMapEntryIterator(v)
		return &Iterator{kind: "callback", nextFn: func() (object.Value, bool) {
			return it.Next()
		}}, true
	case *object.Set:
		it := object.NewSetIterator(v)
		return &Iterator{kind: "callback", nextFn: func() (object.Value, bool) {
			return it.Next()
		}}, true
	case *object.Object:
		// 实现了 [Symbol.iterator] 的普通对象: 调用该方法并适配其结果。
		// 注意: 用户代码的 Symbol 键存在 SymbolProperties (按 sym.ID),
		// 必须走 LookupSymbolProperty 查找; 字符串键 "Symbol(Symbol.iterator)"
		// 只有 JSIterator 等内置类型的 GetProperty 特判支持。
		// 生成器方法返回的 *object.Generator 无法在此驱动 (需 VM 帧),
		// 由 VM 的 OP_GET_ITERATOR/OP_ARRAY_SPREAD 预先拦截。
		if sym := object.GetGlobalSymbol("Symbol.iterator"); sym != nil {
			if fn, found := object.LookupSymbolProperty(v, sym); found && object.IsCallable(fn) {
				res := object.CallFunction(fn, v)
				switch r := res.(type) {
				case *object.JSIterator:
					return NewJSIteratorAdapter(r), true
				}
			}
		}
	}
	return nil, false
}
