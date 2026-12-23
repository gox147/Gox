package object

// realm.go —— Realm 注册表 + 解析器桥（T2-0a 第二批基础设施，加法式改动）。
//
// 目标（docs/performance.md §12.43）：Worker 并发建域时 stdlib.SetupGlobals
// 不得覆写本包的包级 proto 全局 —— 那些写与运行中 VM 的执行期读取构成数据
// 竞争。方案是把 proto 的"读"入口 realm 感知化：
//
//   - 每个内建原型槽位在 RealmRegistry 里有一份独立副本；
//   - 当前正在执行的 VM 若挂有 realm（vm 层注册解析器 CurrentRealm 返回之），
//     读走 realm 槽位；解析不到（主路径单 VM、无 Worker）回落包级变量 ——
//     主路径行为与改前逐字节一致；
//   - 本批只落"读"通路与注册表骨架；"写"通路（SetupGlobalsRealm 建域期把
//     Set* 写进 registry 而不是包级变量）与 stdlib 拆分在下一批落地，
//     见 docs/performance.md §12.44 的边界说明。
//
// 解析器模式与回调桥同款：object 层不反向依赖 vm 层，由 vm 包 init 注册
// SetRealmResolver；解析器必须无锁可重入（当前实现读 state.current 的
// RLock 字段，热路径安全）。

// RealmRegistry 一个独立全局域（realm）的内建原型槽位集合。
// 字段为 nil 表示该槽位未注册 —— 读取时回落包级全局（主 realm 的值）。
// 结构体本身不自带锁：写只发生在建域期（单 goroutine 顺序构建，见
// SetupGlobalsRealm，下批落地），读发生在执行期且注册表在建域完成后
// 不再被写（safe publication 由建域方与执行方之间的 happens-before 保证，
// Worker 场景即"建域完成后才把 VM 交给消息泵"）。
type RealmRegistry struct {
	// ===== 函数对象原型链（object/funcproto.go）=====
	ObjectProto                 Value // %Object.prototype%
	FunctionProto               Value // %Function.prototype%
	GeneratorFunctionProto      Value // %GeneratorFunction.prototype%
	AsyncFunctionProto          Value // %AsyncFunction.prototype%
	AsyncGeneratorFunctionProto Value // %AsyncGeneratorFunction.prototype%
	GeneratorProto              Value // %GeneratorPrototype%

	// ===== 基础类型原型 =====
	ArrayProto             Value
	StringProto            Value
	NumberProto            Value
	BooleanProto           Value
	SymbolProto            Value
	BigIntProto            Value
	DateProto              Value
	DataViewProto          Value
	ArrayBufferProto       Value
	SharedArrayBufferProto Value

	// ===== 迭代与异步 =====
	IteratorProto       Value
	AsyncIteratorProto  Value
	AsyncGeneratorProto Value
	PromiseProto        Value
	RegExpProto         Value

	// ===== 集合 =====
	MapProto Value
	SetProto Value

	// T2-0a 补落库二（写通路）：stdlib 建域期额外写入的 stdlib 侧槽位。
	// 与上面的 object 包槽位同批由 SetupGlobalsRealm 填充；nil 表示回落
	// 包级全局（stdlibErrorProto / promiseCtor / promiseProtoThen）。
	StdlibErrorProto Value // Error.prototype（eval/object_methods 运行期读）
	PromiseCtor      Value // %Promise% 构造器（PromiseResolve 的 C）
	PromiseProtoThen Value // %Promise.prototype%.then 内建方法值

	// TypedArray 家族（stdlib/typedarray.go 建域期注册，原为带锁包级 map）。
	TAProtos    map[string]Value // 类型名 → prototype
	TACtorProto Value            // %TypedArray% 构造器

	// Temporal 各类型的 prototype，按 ObjectType 键（object/temporal_types.go）。
	TemporalProtos map[ObjectType]Value

	// ===== 规范内建（round16）=====
	// ThrowTypeError 是 %ThrowTypeError% —— 每次建域唯一、冻结、无可扩展槽位的
	// 内建函数（10.2.4.1）。Function.prototype.caller/arguments 的访问器
	// get/set 均为它；非严格 arguments 对象的 callee 也是该 realm 的它。
	ThrowTypeError Value

	// NativeErrorProtos 是本 realm 的原生错误原型（"TypeError" →
	// %TypeError.prototype% 等）。内建函数跨 realm 被调用时抛出的
	// NewTypeError/NewRangeError 须挂到**该内建函数所属 realm** 的错误原型，
	// 使 assert.throws(other.TypeError, ...) 的 .constructor 身份比较成立。
	NativeErrorProtos map[string]Value
}

func (r *RealmRegistry) SetNativeErrorProto(name string, proto Value) {
	if r.NativeErrorProtos == nil {
		r.NativeErrorProtos = map[string]Value{}
	}
	r.NativeErrorProtos[name] = proto
}

func (r *RealmRegistry) GetNativeErrorProto(name string) Value {
	if r == nil {
		return nil
	}
	return r.NativeErrorProtos[name]
}

// SetStdlibErrorProto / SetPromiseCtor / SetPromiseProtoThen —— stdlib 侧槽位。
func (r *RealmRegistry) SetStdlibErrorProto(v Value) { r.StdlibErrorProto = v }
func (r *RealmRegistry) SetPromiseCtor(v Value)      { r.PromiseCtor = v }
func (r *RealmRegistry) SetPromiseProtoThen(v Value) { r.PromiseProtoThen = v }

// GetStdlibErrorProto / GetPromiseCtor / GetPromiseProtoThen。
func (r *RealmRegistry) GetStdlibErrorProto() Value { return r.StdlibErrorProto }
func (r *RealmRegistry) GetPromiseCtor() Value      { return r.PromiseCtor }
func (r *RealmRegistry) GetPromiseProtoThen() Value { return r.PromiseProtoThen }

// SetTypedArrayProto / GetTypedArrayProto —— TypedArray 家族 prototype 表（per-realm）。
func (r *RealmRegistry) SetTypedArrayProto(name string, proto Value) {
	if r.TAProtos == nil {
		r.TAProtos = map[string]Value{}
	}
	r.TAProtos[name] = proto
}

func (r *RealmRegistry) GetTypedArrayProto(name string) Value { return r.TAProtos[name] }

// SetTypedArrayCtorProto / GetTypedArrayCtorProto —— %TypedArray% 构造器槽位。
func (r *RealmRegistry) SetTypedArrayCtorProto(v Value) { r.TACtorProto = v }
func (r *RealmRegistry) GetTypedArrayCtorProto() Value  { return r.TACtorProto }

// realmResolver 返回"当前正在执行的 VM"所属的 realm；无则 nil。
// vm 包在 init 里注册（与回调桥同款模式）。
var realmResolver func() *RealmRegistry

// SetRealmResolver 注册 realm 解析器。仅 vm 包 init 调用一次；
// f 为 nil 表示解除注册（测试用）。热路径每次 proto 读取都会调用，
// 因此 f 必须无锁争用或只做 RLock 读。
func SetRealmResolver(f func() *RealmRegistry) { realmResolver = f }

// CurrentRealm 返回当前执行语境的 realm（无则 nil）。
// getter 的标准用法：
//
//	if r := CurrentRealm(); r != nil && r.XxxProto != nil { return r.XxxProto }
//	return 包级全局
func CurrentRealm() *RealmRegistry {
	if realmResolver == nil {
		return nil
	}
	return realmResolver()
}

// NewRealmRegistry 创建空注册表。
func NewRealmRegistry() *RealmRegistry {
	return &RealmRegistry{TemporalProtos: map[ObjectType]Value{}}
}

// ===== RealmRegistry 的写/读方法 =====
//
// 建域方（stdlib.SetupGlobalsRealm，下批）通过 Set* 把新造的原型写进
// registry；执行期 object 包的 Get* 经 CurrentRealm 解析后读取。
// 与包级 Set*/Get* 同名成对，方便下批把 stdlib 的 object.SetX(...) 机械
// 改写为 reg.SetX(...)。

func (r *RealmRegistry) SetObjectPrototype(v Value)            { r.ObjectProto = v }
func (r *RealmRegistry) SetFunctionPrototype(v Value)          { r.FunctionProto = v }
func (r *RealmRegistry) SetGeneratorFunctionPrototype(v Value) { r.GeneratorFunctionProto = v }
func (r *RealmRegistry) SetAsyncFunctionPrototype(v Value)     { r.AsyncFunctionProto = v }
func (r *RealmRegistry) SetAsyncGeneratorFunctionPrototype(v Value) {
	r.AsyncGeneratorFunctionProto = v
}
func (r *RealmRegistry) SetGeneratorPrototype(v Value)     { r.GeneratorProto = v }
func (r *RealmRegistry) SetArrayProto(p Value)             { r.ArrayProto = p }
func (r *RealmRegistry) SetStringProto(p Value)            { r.StringProto = p }
func (r *RealmRegistry) SetNumberProto(p Value)            { r.NumberProto = p }
func (r *RealmRegistry) SetBooleanProto(p Value)           { r.BooleanProto = p }
func (r *RealmRegistry) SetSymbolProto(p Value)            { r.SymbolProto = p }
func (r *RealmRegistry) SetBigIntProto(p Value)            { r.BigIntProto = p }
func (r *RealmRegistry) SetDateProto(p Value)              { r.DateProto = p }
func (r *RealmRegistry) SetDataViewProto(p Value)          { r.DataViewProto = p }
func (r *RealmRegistry) SetArrayBufferProto(p Value)       { r.ArrayBufferProto = p }
func (r *RealmRegistry) SetSharedArrayBufferProto(p Value) { r.SharedArrayBufferProto = p }
func (r *RealmRegistry) SetIteratorProto(p Value)          { r.IteratorProto = p }
func (r *RealmRegistry) SetAsyncIteratorProto(v Value)     { r.AsyncIteratorProto = v }
func (r *RealmRegistry) SetAsyncGeneratorProto(v Value)    { r.AsyncGeneratorProto = v }
func (r *RealmRegistry) SetPromiseProto(p Value)           { r.PromiseProto = p }
func (r *RealmRegistry) SetRegExpProto(p Value)            { r.RegExpProto = p }
func (r *RealmRegistry) SetMapProto(p Value)               { r.MapProto = p }
func (r *RealmRegistry) SetSetProto(p Value)               { r.SetProto = p }

func (r *RealmRegistry) GetObjectPrototype() Value            { return r.ObjectProto }
func (r *RealmRegistry) GetFunctionPrototype() Value          { return r.FunctionProto }
func (r *RealmRegistry) GetGeneratorFunctionPrototype() Value { return r.GeneratorFunctionProto }
func (r *RealmRegistry) GetAsyncFunctionPrototype() Value     { return r.AsyncFunctionProto }
func (r *RealmRegistry) GetAsyncGeneratorFunctionPrototype() Value {
	return r.AsyncGeneratorFunctionProto
}
func (r *RealmRegistry) GetGeneratorPrototype() Value     { return r.GeneratorProto }
func (r *RealmRegistry) GetArrayProto() Value             { return r.ArrayProto }
func (r *RealmRegistry) GetStringProto() Value            { return r.StringProto }
func (r *RealmRegistry) GetNumberProto() Value            { return r.NumberProto }
func (r *RealmRegistry) GetBooleanProto() Value           { return r.BooleanProto }
func (r *RealmRegistry) GetSymbolProto() Value            { return r.SymbolProto }
func (r *RealmRegistry) GetBigIntProto() Value            { return r.BigIntProto }
func (r *RealmRegistry) GetDateProto() Value              { return r.DateProto }
func (r *RealmRegistry) GetDataViewProto() Value          { return r.DataViewProto }
func (r *RealmRegistry) GetArrayBufferProto() Value       { return r.ArrayBufferProto }
func (r *RealmRegistry) GetSharedArrayBufferProto() Value { return r.SharedArrayBufferProto }
func (r *RealmRegistry) GetIteratorProto() Value          { return r.IteratorProto }
func (r *RealmRegistry) GetAsyncIteratorProto() Value     { return r.AsyncIteratorProto }
func (r *RealmRegistry) GetAsyncGeneratorProto() Value    { return r.AsyncGeneratorProto }
func (r *RealmRegistry) GetPromiseProto() Value           { return r.PromiseProto }
func (r *RealmRegistry) GetRegExpProto() Value            { return r.RegExpProto }
func (r *RealmRegistry) GetMapProto() Value               { return r.MapProto }
func (r *RealmRegistry) GetSetProto() Value               { return r.SetProto }

// ===== 包级 realm 感知 getter（此前只有 SetX 无 GetX 的槽位）=====
//
// ArrayProto / PromiseProto / RegExpProto / DataViewProto / MapProto /
// SetProto 过去只有包级变量（部分有 SetX 无 GetX），实例回退路径直接读
// 包级变量。realm 感知化后实例回退也随当前 VM 的 realm 解析。

func GetArrayProto() Value {
	if r := CurrentRealm(); r != nil && r.ArrayProto != nil {
		return r.ArrayProto
	}
	return ArrayProto
}

func GetPromiseProto() Value {
	if r := CurrentRealm(); r != nil && r.PromiseProto != nil {
		return r.PromiseProto
	}
	return PromiseProto
}

func GetRegExpProto() Value {
	if r := CurrentRealm(); r != nil && r.RegExpProto != nil {
		return r.RegExpProto
	}
	return RegExpProto
}

func GetDataViewProto() Value {
	if r := CurrentRealm(); r != nil && r.DataViewProto != nil {
		return r.DataViewProto
	}
	return DataViewProto
}

func GetArrayBufferProto() Value {
	if r := CurrentRealm(); r != nil && r.ArrayBufferProto != nil {
		return r.ArrayBufferProto
	}
	return ArrayBufferProto
}

func GetSharedArrayBufferProto() Value {
	if r := CurrentRealm(); r != nil && r.SharedArrayBufferProto != nil {
		return r.SharedArrayBufferProto
	}
	return SharedArrayBufferProto
}

func GetMapProto() Value {
	if r := CurrentRealm(); r != nil && r.MapProto != nil {
		return r.MapProto
	}
	return MapProto
}

func GetSetProto() Value {
	if r := CurrentRealm(); r != nil && r.SetProto != nil {
		return r.SetProto
	}
	return SetProto
}

// SetTemporalProto / GetTemporalProto —— Temporal 原型表。
func (r *RealmRegistry) SetTemporalProto(t ObjectType, p Value) {
	if r.TemporalProtos == nil {
		r.TemporalProtos = map[ObjectType]Value{}
	}
	r.TemporalProtos[t] = p
}

func (r *RealmRegistry) GetTemporalProto(t ObjectType) Value {
	return r.TemporalProtos[t]
}

// SetThrowTypeError / GetThrowTypeError —— %ThrowTypeError% 槽位（per-realm）。
func (r *RealmRegistry) SetThrowTypeError(v Value) { r.ThrowTypeError = v }
func (r *RealmRegistry) GetThrowTypeError() Value  { return r.ThrowTypeError }

// GetThrowTypeError 取当前语境的 %ThrowTypeError%（realm 感知；无则包级）。
func GetThrowTypeError() Value {
	if r := CurrentRealm(); r != nil && r.ThrowTypeError != nil {
		return r.ThrowTypeError
	}
	return throwTypeErrorIntrinsic
}

// SetThrowTypeError 写包级 %ThrowTypeError%（主 realm 建域时调用）。
func SetThrowTypeError(v Value) { throwTypeErrorIntrinsic = v }

var throwTypeErrorIntrinsic Value

// GetThrowTypeErrorForRealm 取指定 realm 的 %ThrowTypeError%（nil → 主 realm）。
func GetThrowTypeErrorForRealm(r *RealmRegistry) Value {
	if r != nil && r.ThrowTypeError != nil {
		return r.ThrowTypeError
	}
	return GetThrowTypeError()
}

// builtinRealmResolver 返回"当前正在执行的内建函数"所属的 realm；nil 表示
// 主 realm 或当前执行的是 JS 代码。vm 包在 init 注册解析器桥（与 realmResolver
// 同款模式）：内建函数体经 NewTypeError 等抛错时据此把错误原型绑到自身 realm。
var builtinRealmResolver func() *RealmRegistry

// SetBuiltinRealmResolver 注册内建函数 realm 解析器。仅 vm 包 init 调用一次。
func SetBuiltinRealmResolver(f func() *RealmRegistry) { builtinRealmResolver = f }

// CurrentBuiltinRealm 返回当前执行中的内建函数所属 realm（无则 nil）。
func CurrentBuiltinRealm() *RealmRegistry {
	if builtinRealmResolver == nil {
		return nil
	}
	return builtinRealmResolver()
}

// RealmOfEnvironment 沿对象环境链查找所属 realm 注册表 (无则 nil)。
func RealmOfEnvironment(env Environment) *RealmRegistry {
	for i := 0; env != nil && i < 64; i++ {
		if ra, ok := env.(interface{ RealmRegistry() *RealmRegistry }); ok {
			if r := ra.RealmRegistry(); r != nil {
				return r
			}
		}
		env = env.Outer()
	}
	return nil
}
