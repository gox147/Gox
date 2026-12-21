package object

// ProtoOf 返回任意值的 [[Prototype]] (原型链上一环), 取不到时返回 nil。
//
// 这是原型链遍历的**收敛点**: instanceof 运算符 (vm.instanceOf) 与
// %Function.prototype%[@@hasInstance] (stdlib.ordinaryHasInstance) 都走
// 这里 —— 两处若各写一份类型穷举, 迟早会在某个类型上分叉, 出现
// `x instanceof C` 与 `C[Symbol.hasInstance](x)` 结论不一致的怪事。
//
// 此前该函数只存在于 vm 包 (vm.protoOf), stdlib 无从复用, 于是
// @@hasInstance 要么无法实现、要么只能另写一份残缺的遍历。
func ProtoOf(v Value) Value {
	switch t := v.(type) {
	case *Object:
		return t.Proto
	case *PrimitiveObject:
		return t.Proto
	case *Boolean:
		return GetBooleanProto()
	case *Number:
		return NumberProto
	case *String:
		return StringProto
	case *Symbol:
		return GetSymbolProto()
	case *BigInt:
		return GetBigIntProto()
	case *Array:
		return t.GetProto()
	// JSIterator (Array/Map/Set/String/RegExp 内建迭代器 + Iterator helpers
	// 派生迭代器): 实例 [[Prototype]] 在类型注册表 (IteratorProto) 里,
	// GetProto 是唯一事实来源。缺此分支时 instanceof / @@hasInstance 沿链
	// 查找直接断在第一步, 退化为 matchBuiltinType 名称兜底 —— 对 Iterator
	// 全局无匹配, `helper() instanceof Iterator` 恒 false
	// (Iterator/prototype/*/result-is-iterator 与 Iterator/concat|zip|
	// zipKeyed/result-is-iterator 族)。GetProperty 的鸭子类型入口虽然
	// 返回同一原型, 但那是属性查找, 不能代替原型链遍历。
	case *JSIterator:
		return t.GetProto()
	// Map/Set (含 WeakMap/WeakSet): 实例级原型字段优先 —— WeakMap 复用
	// *Map 存储但绑定独立原型, 缺此分支时 instanceof 退化为名称匹配,
	// `new WeakMap() instanceof WeakMap` 失准 (rFXXbq)。
	case *Map:
		return t.GetProto()
	case *Set:
		return t.GetProto()
	// DisposableStack / AsyncDisposableStack 实例的原型在类型注册表里
	// (见 object.SetDisposableStackProto), 实现了 GetProto()。缺此分支时
	// instanceof 与 move() 返回的新栈退化成名称匹配, 恒 false。
	case *DisposableStack:
		return t.GetProto()
	// TypedArray 实例的原型在类型注册表里 (或派生类实例的 ProtoOverride),
	// 见 object.SetTypedArrayProto / TypedArray.GetProto。缺此分支 instanceof
	// 会退化成名称匹配, `x instanceof Uint8Array` 对派生类实例失准。
	case *TypedArray:
		return t.GetProto()
	case *ArrayBuffer:
		return t.GetProto()
	// 函数对象的 [[Prototype]] 按种类指向内建原型 (Function/GeneratorFunction/
	// AsyncFunction/AsyncGeneratorFunction.prototype)，用于 instanceof 等沿链查找。
	case *Closure:
		return FuncPrototypeOf(t)
	case *BuiltinFunction:
		return FuncPrototypeOf(t)
	case *BuiltinMethod:
		return FuncPrototypeOf(t)
	// Temporal 类型把原型放在类型注册表里 (见 object.SetTemporalProto)，
	// 各自实现了 GetProto()。缺了这些分支，instanceof 会退化成名称匹配，
	// 而构造器名 ("Instant") 与类型标识并不对应。
	case *TemporalInstant:
		return t.GetProto()
	case *TemporalPlainDateTime:
		return t.GetProto()
	case *TemporalPlainDate:
		return t.GetProto()
	case *TemporalPlainTime:
		return t.GetProto()
	case *TemporalPlainYearMonth:
		return t.GetProto()
	case *TemporalPlainMonthDay:
		return t.GetProto()
	case *TemporalZonedDateTime:
		return t.GetProto()
	case *TemporalDuration:
		return t.GetProto()
	case *TemporalTimeZone:
		return t.GetProto()
	case *TemporalCalendar:
		return t.GetProto()
	// Date 的原型同样放在类型注册表里 (见 object.SetDateProto)。
	case *Date:
		return t.GetProto()
	case *Generator:
		return t.GetProto()
	case *AsyncGenerator:
		if t.Proto != nil {
			return t.Proto
		}
		return GetAsyncGeneratorProto()
	case *Promise:
		return t.GetProto()
	case *WeakRef:
		return t.GetProto()
	// DataView 的原型在类型注册表里 (object.DataViewProto, 见 dataview.go)。
	case *DataView:
		return t.GetProto()
	// RegExp 的原型同样在类型注册表里 (object.RegExpProto, 见 rEXjyz)。
	case *RegExp:
		return t.GetProto()
	// 错误实例按 Name 解析 NativeError.prototype (B1 rwjnvX): TypeError
	// 实例的原型必须是 %TypeError.prototype% 而非 %Error.prototype%。
	// 未注册的 Name 返回 nil, 由调用方回落既有口径。
	case *Error:
		return ErrorProtoOf(t)
	}
	return nil
}

// SetInstanceProto 覆盖**实例级** [[Prototype]]，返回是否命中可写的槽位。
//
// 与 SetXxxProto（包级/realm 默认原型）不同，这里只改单个对象：派生类
// super() 返回的内建实例必须把 [[Prototype]] 换成 new.target.prototype，
// 不能改全局默认原型。各内建类型的实例原型槽位此前散落在 vm/callback.go
// 的 if/else 链里，每加一种类型就要改一处；统一收敛到这里，缺槽位的类型
// 返回 false（调用方仍可把结果绑为 this，只是原型保持构造器给的值）。
func SetInstanceProto(v, p Value) bool {
	if p == nil {
		return false
	}
	switch o := v.(type) {
	case *Object:
		o.Proto = p
	case *PrimitiveObject:
		o.Proto = p
	case *Array:
		o.SetProto(p)
	case *Date:
		o.SetProto(p)
	case *Map:
		o.SetProto(p)
	case *Set:
		o.SetProto(p)
	case *DataView:
		o.SetProto(p)
	case *ArrayBuffer:
		o.Proto = p
	case *Error:
		o.Proto = p
	case *RegExp:
		o.ProtoOverride = p
	case *TypedArray:
		o.ProtoOverride = p
	case *Closure:
		o.FuncPrototype = p
	case *BuiltinFunction:
		o.FuncPrototype = p
	case *BuiltinMethod:
		o.FuncPrototype = p
	case *Generator:
		o.Proto = p
	case *AsyncGenerator:
		o.Proto = p
	case *DisposableStack:
		o.SetProto(p)
	case *Promise:
		o.SetProto(p)
	case *WeakRef:
		o.SetProto(p)
	default:
		return false
	}
	return true
}
