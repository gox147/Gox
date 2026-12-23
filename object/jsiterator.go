package object

import "strconv"

// JSIterator 是 JS 层可见的迭代器对象。
//
// Array.prototype.keys/values/entries、ES2025 Iterator helpers、
// for...of 与展开运算符都基于它。核心是一个 NextFn 闭包:
// 每次调用返回 (value, done)。
//
// GetProperty("next") 返回符合迭代器协议的结果对象 {value, done}，
// GetProperty("Symbol(Symbol.iterator)") 返回自身，使迭代器天然可迭代。
// Iterator helper 的 GeneratorState 取值（见 JSIterator.genState）。
const (
	genSuspendedStart uint8 = iota // 尚未产出任何值（首次 next 未调用）
	genSuspendedYield              // 已 yield 至少一次，停在产出点
	genExecuting                   // return() 正在恢复执行（不可重入）
	genCompleted                   // 迭代已终结
)

type JSIterator struct {
	Name string
	// NextFn 返回 (value, done)。done 为 true 时迭代结束，value 应为 undefined。
	NextFn func() (Value, bool)
	// closed 标记 return() 已被调用 (提前终止)。
	closed bool
	// ReturnHook 非 nil 时, return() 魔法方法在关闭自身前调用它 ——
	// helper 派生迭代器借此把 return() 转发给底层迭代器
	// (return-is-forwarded-to-underlying-iterator 族)。exhausted 置真后
	// 不再转发 (return-is-not-forwarded-after-exhaustion)。返回非 nil 表示
	// 关闭期间抛出的错误值（由 VM 还原原始抛值）。
	ReturnHook func() Value
	// exhausted 标记底层迭代器已走完 (此后 return() 不再转发)。
	exhausted bool
	// PendingErr 非 nil 时, 下一次 next() 返回它 (由 OP_CALL 的
	// throwIfError 转为抛出) —— 底层 next 抛错经回调桥暂存于此,
	// helper 迭代器借此把错误从 NextFn (无错误通道) 带出。
	PendingErr Value

	// IsHelper 标记该实例是否 ES2025/ES2026 Iterator Helper 派生迭代器
	// (map/filter/take/drop/... 与 Iterator.concat/zip 的返回值)。这类
	// 实例的 [[Prototype]] 是 %IteratorHelperPrototype%, 共享同一个
	// next/return 方法对象与 @@toStringTag "Iterator Helper"; Iterator.from
	// 的包装迭代器虽然也有 ReturnHook, 但不是 helper。
	IsHelper bool

	// genState 模拟 %IteratorHelperPrototype% 的 GeneratorState（规范
	// 27.1.2.1 / 27.5.3）。仅 helper 派生迭代器（ReturnHook != nil）使用,
	// 驱动 suspended-start / suspended-yield / executing / completed 的重入
	// 语义。取值 0=suspended-start, 1=suspended-yield, 2=executing,
	// 3=completed。普通内建迭代器（数组/字符串等, ReturnHook==nil）忽略。
	genState uint8

	// bag 承载实例的普通自有属性 (expando / defineProperty)。
	bag           PropBag
	nonExtensible bool
}

func (it *JSIterator) Type() ObjectType { return ITERATOR_OBJ }

// IteratorInstanceProto 是内建迭代器实例的直接原型 (规范中
// %ArrayIteratorPrototype% 等各自独立, 这里用统一一层中间对象占位),
// 其 [[Prototype]] 为 Iterator.prototype —— 保证
// Object.getPrototypeOf(Object.getPrototypeOf([][Symbol.iterator]())) ===
// Iterator.prototype 的规范原型链层级 (Iterator/prototype/Symbol.* 与
// constructor 测试族依赖这一层)。
var IteratorInstanceProto Value

// SetIteratorInstanceProto 注册迭代器实例的直接原型。
func SetIteratorInstanceProto(p Value) { IteratorInstanceProto = p }

// IteratorHelperProto 是 %IteratorHelperPrototype% (23/27): helper 派生
// 迭代器与 Iterator.concat/zip 返回值的直接原型, 其 [[Prototype]] 为
// %Iterator.prototype%, 自己持有 next / return 与 @@toStringTag =
// "Iterator Helper"。
var IteratorHelperProto Value

// SetIteratorHelperProto 注册 %IteratorHelperPrototype%。
func SetIteratorHelperProto(p Value) { IteratorHelperProto = p }

// GetProto 返回实例 [[Prototype]]。经鸭子类型入口参与
// Object.getPrototypeOf / 原型链查找 —— 此前缺失导致
// StringIteratorPrototype/ancestry.js 一族退化为 null === null 假通过
// (getPrototypeOf(null) 现按规范抛 TypeError 后暴露, T5/B8 夜批)。
// iteratorKindProtos 按迭代器种类缓存直接原型 (%ArrayIteratorPrototype% /
// %MapIteratorPrototype% / %SetIteratorPrototype% / %StringIteratorPrototype% /
// %RegExpStringIteratorPrototype%)。每种原型自带 @@toStringTag 数据属性
// (writable:false, enumerable:false, configurable:true) 且 [[Prototype]]
// 为 %Iterator.prototype% —— Object.prototype.toString 的
// symbol-tag-*-builtin 用例会覆写/删除该属性并验证回落 "Iterator"。
var iteratorKindProtos map[string]Value

func iteratorProtoForKind(name string) Value {
	switch name {
	case "Array", "Map", "Set", "String", "RegExp String Iterator":
	default:
		return nil
	}
	if p, ok := iteratorKindProtos[name]; ok && p != nil {
		return p
	}
	base := IteratorInstanceProto
	if inst, ok := base.(*Object); ok && inst.Proto != nil {
		base = inst.Proto
	}
	if base == nil {
		base = IteratorProto
	}
	p := NewObject()
	p.Proto = base
	tag := name + " Iterator"
	if name == "RegExp String Iterator" {
		tag = name
	}
	if sym := GetGlobalSymbol("Symbol.toStringTag"); sym != nil {
		p.SetBuiltinSymbolProperty(sym, NewString(tag))
	}
	// 规范: 每种迭代器原型自带 next 方法对象 (length 0, name "next",
	// 数据属性 {writable:true, enumerable:false, configurable:true})。
	// 此前原型上没有 next, Object.getOwnPropertyDescriptor(proto,"next")
	// 报 "called on non-object" (ArrayIteratorPrototype/next/length.js 等 11 条)。
	kind := name
	p.SetBuiltinProperty("next", NewBuiltinMethod("next", func(this Value, args ...Value) Value {
		it, ok := this.(*JSIterator)
		if !ok || it.Name != kind {
			return NewTypeError("Method %sIteratorPrototype.next called on incompatible receiver", kind)
		}
		fn, ok := it.GetProperty("next")
		if !ok {
			return NewTypeError("Method %sIteratorPrototype.next is not available", kind)
		}
		return CallFunction(fn, it, args...)
	}))
	if iteratorKindProtos == nil {
		iteratorKindProtos = make(map[string]Value)
	}
	iteratorKindProtos[name] = p
	return p
}

func (it *JSIterator) GetProto() Value {
	if it.IsHelper && IteratorHelperProto != nil {
		return IteratorHelperProto
	}
	if p := iteratorProtoForKind(it.Name); p != nil {
		return p
	}
	if IteratorInstanceProto != nil {
		return IteratorInstanceProto
	}
	return IteratorProto
}
func (it *JSIterator) Inspect() string {
	if it.Name != "" {
		return "[object " + it.Name + " Iterator]"
	}
	return "[object Iterator]"
}
func (it *JSIterator) IsTruthy() bool { return true }

// Next 执行一次迭代，内部使用 (供 runtime 直接驱动)。
//
// 走完即锁死 (exhausted): 规范里 Array/Map/Set 迭代器在返回 done 的那一刻
// 清空 [[IteratedObject]] / [[Map]] / [[Set]] 内部槽, 此后再 next() 恒为
// done —— 即使源数组/集合随后又长了新元素 (Array|Map|SetIteratorPrototype
// /next/iteration-mutable 族)。此前只按 index < len 判定, 源复活就"复活"
// 迭代器, 违反规范且是 7 条同类用例的同一根因。
// 不走 ReturnHook (helper 迭代器): 它们的完成态由 genState completed 维护,
// exhausted 另有转发语义 (return() 不再转发底层), 不在此处连带置位。
func (it *JSIterator) Next() (Value, bool) {
	if it.closed || it.NextFn == nil || it.exhausted {
		return UndefinedSingleton, true
	}
	v, done := it.NextFn()
	if v == nil {
		v = UndefinedSingleton
	}
	if done && it.ReturnHook == nil {
		it.exhausted = true
	}
	return v, done
}

func (it *JSIterator) GetProperty(name string) (Value, bool) {
	if v, ok := it.bag.Get(name, it); ok {
		return v, true
	}
	// 槽检查: this 必须是同种迭代器对象 (拥有对应内部槽)。不同实例但
	// 同种 (如 map[Symbol.iterator]() 传给 map.values() 的 next) 不抛;
	// 原始值 / 普通对象 / 另一种迭代器抛 TypeError。测试面:
	// MapIteratorPrototype/next/does-not-have-mapiterator-internal-slots-map
	// 与 this-not-object-throw-values (末行合法跨实例调用)。
	sameSlots := func(this Value) bool {
		o, ok := this.(*JSIterator)
		return ok && o.Name == it.Name
	}
	switch name {
	case "next":
		// 规范 %Iterator.prototype%.next 有 [[Call]] 品牌检查: this 不是
		// 拥有对应内部槽的迭代器对象时抛 TypeError。测试面:
		// MapIteratorPrototype/next/does-not-have-mapiterator-internal-slots-map。
		if it.IsHelper {
			return IteratorHelperNextMethod(), true
		}
		return NewBuiltinMethod("next", func(this Value, args ...Value) Value {
			if !sameSlots(this) {
				return NewTypeError("Method Iterator.prototype.next called on incompatible receiver")
			}
			// GeneratorValidate（仅 helper 派生迭代器）: executing 状态不可重入
			// (return 恢复期间的 it.next() 必须抛 TypeError); completed 状态
			// 直接返回完成结果, 不再步进底层。
			if it.ReturnHook != nil {
				if it.genState == genExecuting {
					return NewTypeError("Generator is already executing")
				}
				if it.genState == genCompleted {
					return NewIteratorResult(UndefinedSingleton, true)
				}
			}
			if it.PendingErr != nil {
				err := it.PendingErr
				it.PendingErr = nil
				return err
			}
			// GeneratorResume: 恢复执行期间 GeneratorState 为 executing ——
			// 底层 next() 回调中重入的 it.next() 必须因 GeneratorValidate
			// 抛 TypeError，而不是递归重入导致栈溢出
			// (throws-typeerror-when-generator-is-running 族)。
			if it.ReturnHook != nil {
				it.genState = genExecuting
			}
			v, done := it.Next()
			// 推进 helper 的 GeneratorState: 产出值 → suspended-yield,
			// 迭代结束 → completed（suspended-start 首次成功产出即离开起点）。
			if it.ReturnHook != nil {
				if done {
					it.genState = genCompleted
				} else {
					it.genState = genSuspendedYield
				}
			}
			// NextFn 执行期间可能设置 PendingErr (回调桥抛错经 helper
			// 关闭底层后记入): 必须立即返回, 否则错误延后一步才抛,
			// 本次调用错误地返回 done 结果。
			if it.PendingErr != nil {
				err := it.PendingErr
				it.PendingErr = nil
				return err
			}
			if ev := TakeThrownValue(); ev != UndefinedSingleton {
				return ev // 底层 next 抛错: 经 throwIfError 转为抛出
			}
			return NewIteratorResult(v, done)
		}), true
	case "return":
		// 规范: %ArrayIteratorPrototype% / %MapIteratorPrototype% 等内建
		// 迭代器原型上**没有** return 方法 (includes/iterator-has-no-return
		// 族断言 `iterator.return === undefined`)。只有 helper 派生迭代器
		// (ReturnHook 非 nil, 转发语义) 才物化 return。
		if it.ReturnHook == nil {
			return nil, false
		}
		if it.IsHelper {
			return IteratorHelperReturnMethod(), true
		}
		return NewBuiltinMethod("return", func(this Value, args ...Value) Value {
			if !sameSlots(this) {
				return NewTypeError("Method Iterator.prototype.return called on incompatible receiver")
			}
			// GeneratorValidate: executing 状态（return 恢复期）不可重入。
			if it.genState == genExecuting {
				return NewTypeError("Generator is already executing")
			}
			// 完成态 (completed / exhausted / closed) 直接返回完成结果,
			// 不再转发底层 return (return-is-forwarded 族: 只转发一次)。
			if it.genState == genCompleted || it.exhausted || it.closed {
				return NewIteratorResult(UndefinedSingleton, true)
			}
			// 仅剩 suspended-start / suspended-yield 两态进入关闭流程。
			if it.genState == genSuspendedYield {
				// GeneratorResumeAbrupt: 恢复执行期间状态置 executing —— 底层
				// IteratorClose 中重入的 it.next()/it.return() 因
				// GeneratorValidate 抛 TypeError (suspended-yield-*-calls-* 族);
				// 恢复完成后置 completed。
				it.genState = genExecuting
				ev := it.ReturnHook()
				it.genState = genCompleted
				it.closed = true
				if ev != nil {
					return ev
				}
			} else {
				// suspended-start: 规范先置 completed 再 IteratorClose —— 期间
				// 重入的 it.next()/it.return() 见 completed 直接返回完成结果,
				// 不转发底层、不抛 TypeError (suspended-start-*-calls-* 族),
				// 避免递归关闭导致的栈溢出。
				it.genState = genCompleted
				ev := it.ReturnHook()
				it.closed = true
				if ev != nil {
					return ev
				}
			}
			return NewIteratorResult(UndefinedSingleton, true)
		}), true
	case NewSymbol("Symbol.iterator").Inspect():
		return NewBuiltin("[Symbol.iterator]", func(args ...Value) Value {
			return it
		}), true
	default:
		// ES2025/ES2026 Iterator helpers (map/filter/take/drop/flatMap/
		// reduce/toArray/forEach/some/every/find/includes/join/chunks/
		// windows): 统一走规范语义工厂 (iteratorhelpers.go)。
		if m := IteratorHelperMethod(name); m != nil {
			return m, true
		}
	}
	return nil, false
}

// iteratorHelperNextImpl 实现 %IteratorHelperPrototype%.next 的
// GeneratorResume 流程 (品牌校验由调用方完成)。
func iteratorHelperNextImpl(it *JSIterator) Value {
	if it.ReturnHook != nil {
		if it.genState == genExecuting {
			return NewTypeError("Generator is already executing")
		}
		if it.genState == genCompleted {
			return NewIteratorResult(UndefinedSingleton, true)
		}
	}
	if it.PendingErr != nil {
		err := it.PendingErr
		it.PendingErr = nil
		return err
	}
	if it.ReturnHook != nil {
		it.genState = genExecuting
	}
	v, done := it.Next()
	if it.ReturnHook != nil {
		if done {
			it.genState = genCompleted
		} else {
			it.genState = genSuspendedYield
		}
	}
	if it.PendingErr != nil {
		err := it.PendingErr
		it.PendingErr = nil
		return err
	}
	if ev := TakeThrownValue(); ev != UndefinedSingleton {
		return ev
	}
	return NewIteratorResult(v, done)
}

// iteratorHelperReturnImpl 实现 %IteratorHelperPrototype%.return。
func iteratorHelperReturnImpl(it *JSIterator) Value {
	if it.genState == genExecuting {
		return NewTypeError("Generator is already executing")
	}
	if it.genState == genCompleted || it.exhausted || it.closed {
		return NewIteratorResult(UndefinedSingleton, true)
	}
	if it.genState == genSuspendedYield {
		it.genState = genExecuting
		ev := it.ReturnHook()
		it.genState = genCompleted
		it.closed = true
		if ev != nil {
			return ev
		}
	} else {
		it.genState = genCompleted
		ev := it.ReturnHook()
		it.closed = true
		if ev != nil {
			return ev
		}
	}
	return NewIteratorResult(UndefinedSingleton, true)
}

var iteratorHelperNextFn *BuiltinMethod
var iteratorHelperReturnFn *BuiltinMethod

// IteratorHelperNextMethod 返回共享的 %IteratorHelperPrototype%.next 方法
// 对象 (同一 realm 内所有 helper 实例与原型共享同一函数对象)。
func IteratorHelperNextMethod() *BuiltinMethod {
	if iteratorHelperNextFn == nil {
		iteratorHelperNextFn = NewBuiltinMethod("next", func(this Value, args ...Value) Value {
			it, ok := this.(*JSIterator)
			if !ok || !it.IsHelper {
				return NewTypeError("Method Iterator Helper.prototype.next called on incompatible receiver")
			}
			return iteratorHelperNextImpl(it)
		})
	}
	return iteratorHelperNextFn
}

// IteratorHelperReturnMethod 返回共享的 %IteratorHelperPrototype%.return。
func IteratorHelperReturnMethod() *BuiltinMethod {
	if iteratorHelperReturnFn == nil {
		iteratorHelperReturnFn = NewBuiltinMethod("return", func(this Value, args ...Value) Value {
			it, ok := this.(*JSIterator)
			if !ok || !it.IsHelper {
				return NewTypeError("Method Iterator Helper.prototype.return called on incompatible receiver")
			}
			return iteratorHelperReturnImpl(it)
		})
	}
	return iteratorHelperReturnFn
}

func (it *JSIterator) SetProperty(name string, val Value) {
	BagSetProperty(&it.bag, &it.nonExtensible, it, name, val)
}

// ===== 自有属性存储 (OwnPropertyStore) =====

func (it *JSIterator) OwnKeys() []string           { return it.bag.OwnKeys() }
func (it *JSIterator) EnumerableOwnKeys() []string { return it.bag.EnumerableOwnKeys() }
func (it *JSIterator) HasOwn(name string) bool     { return it.bag.HasOwn(name) }
func (it *JSIterator) OwnDescriptor(n string) (PropertyDescriptor, bool) {
	return it.bag.OwnDescriptor(n)
}
func (it *JSIterator) DefineOwn(name string, desc PropertyDescriptor) bool {
	return it.bag.DefineOwn(name, desc)
}
func (it *JSIterator) DeleteOwn(name string) bool   { return it.bag.DeleteOwn(name) }
func (it *JSIterator) IsExtensible() bool           { return !it.nonExtensible }
func (it *JSIterator) PreventExtensions()           { it.nonExtensible = true }
func (it *JSIterator) freezeProperties(freeze bool) { it.bag.Freeze(freeze) }

// MarkExhausted 标记底层迭代器已走完 (此后 return() 不再转发)。
func (it *JSIterator) MarkExhausted() { it.exhausted = true }

// IsExhausted 报告迭代器是否已走完 (跨包只读访问)。
func (it *JSIterator) IsExhausted() bool { return it.exhausted }

// NewIteratorResult 构造迭代器协议的结果对象 {value, done}。
func NewIteratorResult(v Value, done bool) *Object {
	// CreateIterResultObject (ECMA-262 7.4.8): OrdinaryObjectCreate(%Object.prototype%)
	// + CreateDataPropertyOrThrow value/done —— [[Prototype]] 必须是
	// Object.prototype (不是 null proto), 属性描述符全 true。
	// 测试面: Iterator/zip|zipKeyed 的 assertIteratorResult (getPrototypeOf
	// === Object.prototype, ownKeys === ["value","done"])。
	o := NewPlainObject()
	o.SetProperty("value", v)
	o.SetProperty("done", NewBoolean(done))
	return o
}

// NewArrayIterator 迭代数组元素。
func NewArrayIterator(arr *Array) *JSIterator {
	i := 0
	return &JSIterator{Name: "Array", NextFn: func() (Value, bool) {
		if i >= len(arr.Elements) {
			return UndefinedSingleton, true
		}
		v := arr.Elements[i]
		i++
		if v == nil {
			v = UndefinedSingleton
		}
		return v, false
	}}
}

// NewArrayIndexIterator 迭代数组索引 (Array.prototype.keys)。
func NewArrayIndexIterator(arr *Array) *JSIterator {
	i := 0
	return &JSIterator{Name: "Array", NextFn: func() (Value, bool) {
		if i >= len(arr.Elements) {
			return UndefinedSingleton, true
		}
		v := NewInt(int64(i))
		i++
		return v, false
	}}
}

// NewArrayEntryIterator 迭代 [index, element] 对 (Array.prototype.entries)。
func NewArrayEntryIterator(arr *Array) *JSIterator {
	i := 0
	return &JSIterator{Name: "Array", NextFn: func() (Value, bool) {
		if i >= len(arr.Elements) {
			return UndefinedSingleton, true
		}
		v := NewArray([]Value{NewInt(int64(i)), arr.Elements[i]})
		i++
		return v, false
	}}
}

// NewMapEntryIterator 迭代 Map 的 [key, value] 对。
func NewMapEntryIterator(m *Map) *JSIterator {
	i := 0
	return &JSIterator{Name: "Map", NextFn: func() (Value, bool) {
		m.mu.RLock()
		defer m.mu.RUnlock()
		if i >= len(m.Entries) {
			return UndefinedSingleton, true
		}
		e := m.Entries[i]
		v := NewArray([]Value{e.Key, e.Value})
		i++
		return v, false
	}}
}

// NewMapKeyIterator 迭代 Map 的键。
func NewMapKeyIterator(m *Map) *JSIterator {
	i := 0
	return &JSIterator{Name: "Map", NextFn: func() (Value, bool) {
		m.mu.RLock()
		defer m.mu.RUnlock()
		if i >= len(m.Entries) {
			return UndefinedSingleton, true
		}
		v := m.Entries[i].Key
		i++
		return v, false
	}}
}

// NewMapValueIterator 迭代 Map 的值。
func NewMapValueIterator(m *Map) *JSIterator {
	i := 0
	return &JSIterator{Name: "Map", NextFn: func() (Value, bool) {
		m.mu.RLock()
		defer m.mu.RUnlock()
		if i >= len(m.Entries) {
			return UndefinedSingleton, true
		}
		v := m.Entries[i].Value
		i++
		return v, false
	}}
}

// NewSetIterator 迭代 Set 的值。
func NewSetIterator(s *Set) *JSIterator {
	i := 0
	return &JSIterator{Name: "Set", NextFn: func() (Value, bool) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		if i >= len(s.Values) {
			return UndefinedSingleton, true
		}
		v := s.Values[i]
		i++
		return v, false
	}}
}

// NewSetEntryIterator 迭代 Set 的 [value, value] 对 (Set.prototype.entries)。
func NewSetEntryIterator(s *Set) *JSIterator {
	i := 0
	return &JSIterator{Name: "Set", NextFn: func() (Value, bool) {
		s.mu.RLock()
		defer s.mu.RUnlock()
		if i >= len(s.Values) {
			return UndefinedSingleton, true
		}
		v := s.Values[i]
		i++
		return NewArray([]Value{v, v}), false
	}}
}

// NewStringCodePointIterator 按码点迭代字符串 (for...of 的语义)。
func NewStringCodePointIterator(s *String) *JSIterator {
	runes := []rune(s.Value)
	i := 0
	return &JSIterator{Name: "String", NextFn: func() (Value, bool) {
		if i >= len(runes) {
			return UndefinedSingleton, true
		}
		v := NewString(string(runes[i]))
		i++
		return v, false
	}}
}

// Iterate 返回一个驱动任意 JS 可迭代值的 next 闭包。
// 支持 Array/String/Map/Set/JSIterator 以及实现 [Symbol.iterator] 的对象。
// 不可迭代时 ok 为 false。
func Iterate(v Value) (next func() (Value, bool), ok bool) {
	switch t := v.(type) {
	case *Array:
		it := NewArrayIterator(t)
		return it.Next, true
	case *String:
		it := NewStringCodePointIterator(t)
		return it.Next, true
	case *Map:
		it := NewMapEntryIterator(t)
		return it.Next, true
	case *Set:
		it := NewSetIterator(t)
		return it.Next, true
	case *JSIterator:
		return t.Next, true
	case *Generator:
		// 生成器实例: @@iterator/next 由 Generator.GetProperty 显式兜底
		// (不沿原型链)。已关闭的生成器 next() 返回 done —— 不得再调 return()。
		if fn, found := t.GetProperty(NewSymbol("Symbol.iterator").Inspect()); found && IsCallable(fn) {
			if next, ok2 := IteratorNextFrom(CallFunction(fn, v)); ok2 {
				return next, true
			}
		}
		if fn, found := t.GetProperty("next"); found && IsCallable(fn) {
			return IteratorNextFrom(v)
		}
		return nil, false
	case *TypedArray:
		it := NewArrayIterator(t.ToArray())
		return it.Next, true
	case *Object:
		// 用户对象经 obj[Symbol.iterator] = fn 实现迭代协议:
		// 符号键属性在 SymbolProperties 槽, 不在字符串键空间。
		if sym := GetGlobalSymbol("Symbol.iterator"); sym != nil {
			if fn, found := t.GetSymbolProperty(sym); found && IsCallable(fn) {
				if next, ok2 := IteratorNextFrom(CallFunction(fn, v)); ok2 {
					return next, true
				}
			}
		}
		if fn, found := t.GetProperty(NewSymbol("Symbol.iterator").Inspect()); found && IsCallable(fn) {
			if next, ok2 := IteratorNextFrom(CallFunction(fn, v)); ok2 {
				return next, true
			}
		}
	default:
		// 原始值 (Number/Boolean/BigInt/Symbol) 按规范沿其内建原型查找
		// @@iterator —— 测试面: Number.prototype[Symbol.iterator] 赋值后
		// Array.from(5) / for...of 原始值仍可迭代 (Iterator/prototype/
		// flatMap/iterable-primitives-are-not-flattened)。
		if sym := GetGlobalSymbol("Symbol.iterator"); sym != nil {
			var proto Value
			switch v.(type) {
			case *Number:
				proto = GetNumberProto()
			case *Boolean:
				proto = GetBooleanProto()
			case *BigInt:
				proto = GetBigIntProto()
			case *Symbol:
				proto = GetSymbolProto()
			}
			if proto != nil {
				if desc, found := LookupSymbolPropertyDescriptorChain(proto, sym); found {
					method := desc.Value
					if acc, isAcc := method.(*Accessor); isAcc {
						if acc.Getter != nil && IsCallable(acc.Getter) {
							method = CallFunction(acc.Getter, v)
						} else {
							method = UndefinedSingleton
						}
					}
					if method != nil && method != UndefinedSingleton && method != NullSingleton && IsCallable(method) {
						if next, ok2 := IteratorNextFrom(CallFunction(method, v)); ok2 {
							return next, true
						}
					}
				}
			}
		}
	}
	return nil, false
}

// IteratorNextFrom 把 @@iterator 的返回值适配为 next 闭包:
// 支持 *JSIterator 与用户自建迭代器对象 ({ next() {...} })。
// next() 返回 {value, done} 时按协议拆包; 直接返回值则视为 value。
func IteratorNextFrom(res Value) (func() (Value, bool), bool) {
	if jit, isIt := res.(*JSIterator); isIt {
		return jit.Next, true
	}
	if _, ok := res.GetProperty("next"); ok {
		next := func() (Value, bool) {
			nv, found := res.GetProperty("next")
			if !found || !IsCallable(nv) {
				return UndefinedSingleton, true
			}
			r := CallFunction(nv, res)
			if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
				// next() 抛错: 迭代必须**异常完成** (done=true), 错误值留在
				// 回调桥由消费方 (Array.from / groupBy 等) 取出传播。此前
				// 抛错被吞掉后返回 (r=nil → value 分支) 恒 (值, not-done),
				// 消费方无限循环 (iter-next-error / iter-adv-err /
				// iterator-next-throws 族全部挂死)。
				SetCallbackErrorValue(ev)
				return UndefinedSingleton, true
			}
			if r == nil {
				return UndefinedSingleton, true
			}
			if dv, dok := r.GetProperty("done"); dok && dv != nil && dv.IsTruthy() {
				return UndefinedSingleton, true
			}
			if vv, vok := r.GetProperty("value"); vok {
				if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
					// value getter 抛错 (iter-get-iter-val-err 族): 同上,
					// 异常完成 + 错误值留桥。
					SetCallbackErrorValue(ev)
					return UndefinedSingleton, true
				}
				return vv, false
			}
			return r, false
		}
		return next, true
	}
	return nil, false
}

// esIteratorHelper 在 JSIterator 上查找 ES2025 Iterator helper 方法时调用。
// fnName 不是 helper 方法名时返回 ok=false。
func (it *JSIterator) esIteratorHelper(name string) (Value, bool) {
	switch name {
	case "map":
		return NewBuiltin("map", func(args ...Value) Value {
			fn := args[0]
			i := 0
			return &JSIterator{Name: "Map", NextFn: func() (Value, bool) {
				v, done := it.Next()
				if done {
					return v, true
				}
				return CallFunction(fn, UndefinedSingleton, v, NewInt(int64(i))), false
			}}
		}), true
	case "filter":
		return NewBuiltin("filter", func(args ...Value) Value {
			fn := args[0]
			i := 0
			return &JSIterator{Name: "Filter", NextFn: func() (Value, bool) {
				for {
					v, done := it.Next()
					if done {
						return v, true
					}
					keep := CallFunction(fn, UndefinedSingleton, v, NewInt(int64(i)))
					i++
					if keep != nil && keep != UndefinedSingleton && keep != NullSingleton &&
						keep != FalseSingleton && keep.IsTruthy() {
						return v, false
					}
				}
			}}
		}), true
	case "take":
		return NewBuiltin("take", func(args ...Value) Value {
			limit := int(valueToF64(args[0]))
			if limit < 0 {
				return NewRangeError("Iterator.prototype.take: limit must be >= 0, got %d", limit)
			}
			taken := 0
			return &JSIterator{Name: "Take", NextFn: func() (Value, bool) {
				if taken >= limit {
					return UndefinedSingleton, true
				}
				taken++
				return it.Next()
			}}
		}), true
	case "drop":
		return NewBuiltin("drop", func(args ...Value) Value {
			limit := int(valueToF64(args[0]))
			if limit < 0 {
				return NewRangeError("Iterator.prototype.drop: limit must be >= 0, got %d", limit)
			}
			dropped := 0
			return &JSIterator{Name: "Drop", NextFn: func() (Value, bool) {
				for dropped < limit {
					dropped++
					if _, done := it.Next(); done {
						return UndefinedSingleton, true
					}
				}
				return it.Next()
			}}
		}), true
	case "flatMap":
		return NewBuiltin("flatMap", func(args ...Value) Value {
			fn := args[0]
			innerNext := func() (Value, bool) { return UndefinedSingleton, true }
			var inner Value
			return &JSIterator{Name: "FlatMap", NextFn: func() (Value, bool) {
				for {
					if inner != nil {
						if v, done := innerNext(); !done {
							return v, false
						}
						inner = nil
					}
					v, done := it.Next()
					if done {
						return v, true
					}
					r := CallFunction(fn, UndefinedSingleton, v)
					next, ok := Iterate(r)
					if !ok {
						return NewTypeError("Iterator.prototype.flatMap: callback must return an iterable"), true
					}
					inner, innerNext = r, next
				}
			}}
		}), true
	case "reduce":
		return NewBuiltin("reduce", func(args ...Value) Value {
			fn := args[0]
			var acc Value
			if len(args) > 1 {
				acc = args[1]
			} else {
				var done bool
				if acc, done = it.Next(); done {
					return NewTypeError("Iterator.prototype.reduce: no initial value")
				}
			}
			i := 0
			for {
				v, done := it.Next()
				if done {
					return acc
				}
				acc = CallFunction(fn, UndefinedSingleton, acc, v, NewInt(int64(i)))
				i++
			}
		}), true
	case "toArray":
		return NewBuiltin("toArray", func(args ...Value) Value {
			var out []Value
			for {
				v, done := it.Next()
				if done {
					return NewArray(out)
				}
				out = append(out, v)
			}
		}), true
	case "forEach":
		return NewBuiltin("forEach", func(args ...Value) Value {
			fn := args[0]
			i := 0
			for {
				v, done := it.Next()
				if done {
					return UndefinedSingleton
				}
				CallFunction(fn, UndefinedSingleton, v, NewInt(int64(i)))
				i++
			}
		}), true
	case "some":
		return NewBuiltin("some", func(args ...Value) Value {
			fn := args[0]
			i := 0
			for {
				v, done := it.Next()
				if done {
					return FalseSingleton
				}
				if CallFunction(fn, UndefinedSingleton, v, NewInt(int64(i))).IsTruthy() {
					return TrueSingleton
				}
				i++
			}
		}), true
	case "every":
		return NewBuiltin("every", func(args ...Value) Value {
			fn := args[0]
			i := 0
			for {
				v, done := it.Next()
				if done {
					return TrueSingleton
				}
				if !CallFunction(fn, UndefinedSingleton, v, NewInt(int64(i))).IsTruthy() {
					return FalseSingleton
				}
				i++
			}
		}), true
	case "find":
		return NewBuiltin("find", func(args ...Value) Value {
			fn := args[0]
			i := 0
			for {
				v, done := it.Next()
				if done {
					return UndefinedSingleton
				}
				if CallFunction(fn, UndefinedSingleton, v, NewInt(int64(i))).IsTruthy() {
					return v
				}
				i++
			}
		}), true
	}
	return nil, false
}

// valueToF64 将值转换为 float64 (Iterator helper 的数值参数用)。
func valueToF64(v Value) float64 {
	switch t := v.(type) {
	case *Number:
		return t.Value
	case *Boolean:
		if t.Value {
			return 1
		}
		return 0
	case *String:
		return strToFloat(t.Value)
	}
	return 0
}

func strToFloat(s string) float64 {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0
	}
	return f
}

// NewNextOnlyIterator 包装一个只有 next 方法的对象为增强迭代器
// (Iterator.from 的类迭代器路径)。
func NewNextOnlyIterator(target Value, nextFn Value) *JSIterator {
	return &JSIterator{NextFn: func() (Value, bool) {
		r := CallFunction(nextFn, target)
		res, ok := r.(*Object)
		if !ok {
			return UndefinedSingleton, true
		}
		if dv, found := res.GetProperty("done"); found {
			if b, isB := dv.(*Boolean); isB && b.Value {
				return UndefinedSingleton, true
			}
		}
		if vv, found := res.GetProperty("value"); found {
			return vv, false
		}
		return UndefinedSingleton, false
	}}
}

// ApplyIteratorHelper 在 JSIterator 实例上应用 ES2025 helper 方法。
// 供 Iterator.prototype 上的同名方法委托调用 (this 必须是 *JSIterator)。
func ApplyIteratorHelper(recv Value, name string, args []Value) (Value, bool) {
	it, ok := recv.(*JSIterator)
	if !ok {
		return nil, false
	}
	return it.esIteratorHelper(name)
}
