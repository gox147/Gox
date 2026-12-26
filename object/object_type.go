package object

import (
	"sort"
	"strconv"
)

// PropertyDescriptor 描述对象属性的元数据。
// 与 ECMAScript 的属性描述符对齐 (数据属性: Value/Writable/Enumerable/
// Configurable; 访问器属性: Value 存 *Accessor)。插入顺序由 Object.InsertOrder
// 单独维护。
type PropertyDescriptor struct {
	Value        Value
	Writable     bool // 是否可写 (const 属性为 false)
	Enumerable   bool // 是否参与 for-in / Object.keys / JSON 枚举
	Configurable bool // 是否可删除 / 可改描述符
	// Deleted 是函数类自有属性的"墓碑"标记: delete 一个可配置属性后,
	// 该键在 PropDescs 里留下 { Deleted: true } 占位。因为函数对象的
	// length/name 的事实来源是结构体字段 (Fn.NumParameters / Fn.Name),
	// 单从 PropDescs 删除条目无法让 OwnDescriptor / hasOwnProperty / 属性
	// 读取"看不见"它 —— 墓碑让这几处显式跳过硬编码的结构性回退。
	Deleted bool
}

// DataProperty 创建一个普通的"赋值语义"数据属性描述符: 全 true。
// 这是 `o.x = v` 的默认形态。
func DataProperty(val Value) PropertyDescriptor {
	return PropertyDescriptor{Value: val, Writable: true, Enumerable: true, Configurable: true}
}

// BuiltinProperty 创建内建属性的描述符: writable:true, enumerable:false,
// configurable:true。这是规范中绝大多数内建属性 (原型方法 / 构造器静态方法 /
// 命名空间成员, 如 Math.abs、Object.prototype.toString、Array.prototype.push)
// 的形态。与 DataProperty (用户赋值语义, 全 true) 相对。
func BuiltinProperty(val Value) PropertyDescriptor {
	return PropertyDescriptor{Value: val, Writable: true, Enumerable: false, Configurable: true}
}

// BuiltinConstProperty 创建内建常量的描述符: writable:false, enumerable:false,
// configurable:false。对应 Math.PI / Number.MAX_VALUE / Symbol.iterator 这类
// 规范里"不可写不可删"的常量属性。
func BuiltinConstProperty(val Value) PropertyDescriptor {
	return PropertyDescriptor{Value: val, Writable: false, Enumerable: false, Configurable: false}
}

// BuiltinSymbolProperty 创建 Symbol 键内建属性的描述符: writable:false,
// enumerable:false, configurable:true。
//
// 这是规范中 @@toStringTag 这类 well-known symbol 属性的标准形态 —— 它既
// 不可写也不可枚举，但可配置 (因此 `delete X.prototype[Symbol.toStringTag]`
// 能成功)。用户赋值 `o[Symbol.toStringTag] = v` 仍走 DataProperty (全 true)。
func BuiltinSymbolProperty(val Value) PropertyDescriptor {
	return PropertyDescriptor{Value: val, Writable: false, Enumerable: false, Configurable: true}
}

// BuiltinSymbolMethodProperty 创建 Symbol 键内建方法属性的描述符:
// writable:true, enumerable:false, configurable:true。
// 与 BuiltinSymbolProperty (writable:false) 相对, 详见
// SetBuiltinSymbolMethodProperty 的注释。
func BuiltinSymbolMethodProperty(val Value) PropertyDescriptor {
	return PropertyDescriptor{Value: val, Writable: true, Enumerable: false, Configurable: true}
}

// NamespaceProvider 是模块命名空间对象 (Module Namespace Exotic Object,
// ECMA-262 10.4.6) 背后的动态导出视图。Gox 的模块导出在执行期逐步登记,
// 因此命名空间不能是构造时快照, 而是每次内部方法调用都回源查询。
type NamespaceProvider interface {
	// NamespaceExportNames 返回已导出字符串名的升序 (UTF-16 code unit) 列表。
	NamespaceExportNames() []string
	// NamespaceLookup 解析导出名: found=false 表示未导出; uninit=true 表示
	// 已导出但绑定尚未初始化 (TDZ), 读取必须抛 ReferenceError。
	NamespaceLookup(name string) (value Value, found bool, uninit bool)
	// NamespaceTag 返回 @@toStringTag 值 ("Module" / "Deferred Module")。
	NamespaceTag() string
}

// Object 表示 JavaScript 的对象类型。
// 对象是一组键值对的集合，通过 Proto 字段实现原型链。
type Object struct {
	Properties map[string]PropertyDescriptor
	// SymbolProperties 存储以 Symbol 为键的属性 (键为 Symbol 的唯一 ID)。
	SymbolProperties map[uint64]PropertyDescriptor
	Proto            Value // 原型对象 (null 表示没有原型)
	// Extensible 表示对象是否可以添加新属性
	Extensible bool
	// InsertOrder 记录字符串键的插入顺序，供 Keys() 按 ECMAScript 的
	// OrdinaryOwnPropertyKeys 顺序返回。
	// 为 nil 时 (例如直接以字面量构造的 Object) Keys() 回退到排序行为，
	// 保证与旧行为兼容。
	InsertOrder []string
	// SymbolKeyList 按插入顺序记录 Symbol 键，供 getOwnPropertySymbols 枚举。
	SymbolKeyList []*Symbol
	// temporalSlot 寄存派生类 (extends Temporal.X) 实例的内部槽:
	// 派生实例本身是普通 *Object, super() 返回的 Temporal 内建实例存于此,
	// 供 asDuration/asInstant 等品牌检查读取 (规范内建方法忽略子类构造)。
	temporalSlot Value
	// disposableSlot 寄存派生类 (extends DisposableStack / AsyncDisposableStack)
	// 实例的内部槽: 派生实例本身是普通 *Object, super() 返回的 DisposableStack
	// 内建实例存于此, 供 move() 等品牌检查读取 (规范内建方法忽略子类构造)。
	disposableSlot Value
	// shadowRealmSlot 寄存 ShadowRealm 实例的执行上下文 (env/registry)。
	// 具体类型是 stdlib 包内的 *shadowRealmState, 以 interface{} 承载避免
	// object→runtime / object→stdlib 的循环依赖; 品牌检查即"该槽非 nil"。
	// 派生类 (extends ShadowRealm) 实例同样靠此槽被内建方法认出。
	shadowRealmSlot interface{} // Namespace 非 nil 表示本对象是 Module Namespace Exotic Object
	// rawJSONText 非空表示对象带 [[IsRawJSON]] 内部槽 (JSON.rawJSON 产物),
	// JSON.stringify 直接输出该原始文本。内部槽不可被 JS 枚举/观察。
	rawJSONText string
	// (ECMA-262 10.4.6): 自带 exotic 内部方法 (动态查询导出、排序键、恒不可
	// 扩展/原型为 null、[[Set]] 恒 false、未初始化绑定抛 ReferenceError)。
	Namespace NamespaceProvider
	// builtinSymbolOriginals 记录原型安装的"原始内建 @@方法" (用户覆写后
	// 仍能凭 identity 区分引擎自带与覆盖版本)。挂在对象自身上, 随对象一起
	// 回收 —— 不能用全局 map[*Object] 做注册表, 否则每个新建 Realm 的原型
	// 都会被全局表永久引用, 造成长跑内存漂移 (tools/memdrift)。
	builtinSymbolOriginals map[uint64]Value
	// privateMethodKeys 记录本对象上以私有键 (\x00<prefix>:<name>) 定义的
	// **私有方法/访问器** (不含私有字段)。私有字段在实例/构造器上经
	// OP_DEFINE_PRIVATE_FIELD 以普通数据属性落盘, 与静态私有方法同挂
	// 构造器函数对象且都不可枚举, 单靠描述符无法区分; 于是由
	// OP_SET_METHOD_DYN 在定义私有方法时登记, 供 PrivateSet 只读判定
	// (privateWriteIsReadOnly) 查询。按需分配, 普通对象不付成本。
	privateMethodKeys map[string]bool
}

// MarkPrivateMethod 登记 pk 为私有方法键 (由 OP_SET_METHOD_DYN 在定义私有
// 方法/访问器时调用)。pk 为编译器混编码私有键。
func (o *Object) MarkPrivateMethod(pk string) {
	if o == nil || pk == "" {
		return
	}
	if o.privateMethodKeys == nil {
		o.privateMethodKeys = make(map[string]bool)
	}
	o.privateMethodKeys[pk] = true
}

// IsPrivateMethod 报告 pk 是否被登记为私有方法键。
func (o *Object) IsPrivateMethod(pk string) bool {
	if o == nil || o.privateMethodKeys == nil {
		return false
	}
	return o.privateMethodKeys[pk]
}

// SetBuiltinSymbolOriginal 登记内建原型安装的原始 @@方法函数对象。
func (o *Object) SetBuiltinSymbolOriginal(sym *Symbol, v Value) {
	if o == nil || sym == nil {
		return
	}
	if o.builtinSymbolOriginals == nil {
		o.builtinSymbolOriginals = make(map[uint64]Value)
	}
	o.builtinSymbolOriginals[sym.ID] = v
}

// BuiltinSymbolOriginal 取登记的原始 @@方法 (未登记返回 nil)。
func (o *Object) BuiltinSymbolOriginal(sym *Symbol) Value {
	if o == nil || sym == nil || o.builtinSymbolOriginals == nil {
		return nil
	}
	return o.builtinSymbolOriginals[sym.ID]
}

func (o *Object) Type() ObjectType { return OBJECT_OBJ }

// IsExtensible / PreventExtensions 让 *Object 满足 extensibility 接口,
// 供 object.IsExtensible / PreventExtensions 统一分发 (与 *Array 同构)。
func (o *Object) IsExtensible() bool { return o.Extensible }

// SetRawJSONText 标记对象带有 [[IsRawJSON]] 内部槽并记录原始 JSON 文本。
func (o *Object) SetRawJSONText(s string) {
	if o != nil {
		o.rawJSONText = s
	}
}

// RawJSONText 返回 [[IsRawJSON]] 内部槽文本; 无该槽时 ok=false。
func (o *Object) RawJSONText() (string, bool) {
	if o == nil || o.rawJSONText == "" {
		return "", false
	}
	return o.rawJSONText, true
}

// IsToStringTagSymbol 报告 sym 是否是全局 Symbol.toStringTag。
func IsToStringTagSymbol(sym *Symbol) bool {
	if sym == nil {
		return false
	}
	ts := GetGlobalSymbol("Symbol.toStringTag")
	return ts != nil && ts.ID == sym.ID
}

// NamespaceReferenceError 构造命名空间未初始化绑定读取的 ReferenceError
// 抛出信号 (ForceThrow 使其即便经 ReturnIsValue 内建返回也会被 VM 抛出)。
func NamespaceReferenceError(name string) *Error {
	e := NewReferenceError("Cannot access '%s' before initialization", name)
	e.ForceThrow = true
	return e
}

// NamespaceUninitError 检查给定键中是否有已导出但未初始化的绑定;
// 返回第一个这样的键对应的 ReferenceError (无则返回 nil)。
func (o *Object) NamespaceUninitError(keys []string) Value {
	if o.Namespace == nil {
		return nil
	}
	for _, k := range keys {
		_, found, uninit := o.Namespace.NamespaceLookup(k)
		if found && uninit {
			return NamespaceReferenceError(k)
		}
	}
	return nil
}

// NamespaceDefineOwnString 实现命名空间 exotic [[DefineOwnProperty]] 的
// 字符串键分支。has* 标记描述符字段是否显式给出 (部分描述符需要区分)。
// 返回 (是否接受, 需抛出的异常值); 异常仅出现在读取未初始化绑定的值比较时。
func (o *Object) NamespaceDefineOwnString(name string, hasValue bool, value Value,
	hasWritable, writable, hasEnumerable, enumerable, hasConfigurable, configurable, isAccessor bool) (bool, Value) {
	if o.Namespace == nil {
		return false, nil
	}
	_, found, _ := o.Namespace.NamespaceLookup(name)
	if !found {
		return false, nil
	}
	if isAccessor {
		return false, nil
	}
	if hasConfigurable && configurable {
		return false, nil
	}
	if hasEnumerable && !enumerable {
		return false, nil
	}
	if hasWritable && !writable {
		return false, nil
	}
	if hasValue {
		cur, _, uninit := o.Namespace.NamespaceLookup(name)
		if uninit {
			return false, NamespaceReferenceError(name)
		}
		if !sameValueNS(cur, value) {
			return false, nil
		}
	}
	return true, nil
}

// NamespaceDefineOwnSymbol 实现命名空间 exotic [[DefineOwnProperty]] 的
// Symbol 键分支 (普通对象语义作用于 @@toStringTag 这一个不可配置符号属性)。
func (o *Object) NamespaceDefineOwnSymbol(sym *Symbol, hasValue bool, value Value,
	hasWritable, writable, hasEnumerable, enumerable, hasConfigurable, configurable, isAccessor bool) (bool, Value) {
	if o.Namespace == nil || !IsToStringTagSymbol(sym) {
		return false, nil
	}
	if isAccessor || (hasConfigurable && configurable) ||
		(hasEnumerable && enumerable) || (hasWritable && writable) {
		return false, nil
	}
	if hasValue {
		tag := NewString(o.Namespace.NamespaceTag())
		if !sameValueNS(tag, value) {
			return false, nil
		}
	}
	return true, nil
}

// sameValueNS 实现规范 SameValue 的简化版本: 0/-0 区分, NaN 相等。
func sameValueNS(a, b Value) bool {
	if a == nil || b == nil {
		return a == b
	}
	if an, ok := a.(*Number); ok {
		if bn, ok2 := b.(*Number); ok2 {
			if an.Value != bn.Value {
				return false
			}
			if an.Value == 0 && bn.Value == 0 {
				return (1/an.Value < 0) == (1/bn.Value < 0)
			}
			return true
		}
		return false
	}
	return a == b
}

// PreventExtensions 把对象置为不可扩展 (Object.preventExtensions 的落点)。
func (o *Object) PreventExtensions() { o.Extensible = false }

// freezeProperties 把自有属性改为不可配置 (seal), freeze 为真时再置不可写。
func (o *Object) freezeProperties(freeze bool) {
	for k, desc := range o.Properties {
		desc.Configurable = false
		if freeze {
			desc.Writable = false
		}
		o.Properties[k] = desc
	}
	// Symbol 键自有属性同样属于 SetIntegrityLevel 的遍历范围: 漏掉会让
	// Object.freeze/seal 后 Symbol 属性仍可写/可删, 破坏冻结目标上
	// Object.assign 的 Set(Throw=true) 语义。
	for id, desc := range o.SymbolProperties {
		desc.Configurable = false
		if freeze {
			desc.Writable = false
		}
		o.SymbolProperties[id] = desc
	}
}

// GetProto 返回对象的 [[Prototype]]。
//
// 原型链遍历的事实来源是鸭子类型入口 `interface{ GetProto() Value }`
// (见 LookupSymbolPropertyDescriptorChain / ProtoOf)。*Array / *Map / *Set /
// *String 都有 (或已补) 这个方法, 唯独 *Object 没有 —— 于是链在普通对象处
// **断掉**: `Object.create(AIP)[Symbol.asyncIterator]` 明明能从 AIP 继承,
// 却读回 undefined。补上与其它类型同构。
func (o *Object) GetProto() Value { return o.Proto }

// inspectMaxDepth 是 Inspect 递归打印的最大嵌套层数。
// 即便有环检测，超深结构仍可能拖慢输出，故再加一层深度兜底。
const inspectMaxDepth = 32

// inspectGuard 在 Inspect 递归过程中记录已访问的对象与数组，用于打破循环引用。
//
// 运行时中存在大量合法的环: Object.prototype.constructor 指回 Object 构造器，
// 而构造器又持有 prototype 属性。若不打断这条环，打印环上任一个对象都会
// 无限递归直至栈溢出 (在控制台打印内建对象时极易触发)。
type inspectGuard struct {
	objs  map[*Object]bool
	arrs  map[*Array]bool
	depth int
}

func newInspectGuard() *inspectGuard {
	return &inspectGuard{objs: make(map[*Object]bool), arrs: make(map[*Array]bool)}
}

// inspectValue 打印属性值: 容器类型走带环检测的内部实现，其余走各自的 Inspect。
func inspectValue(v Value, g *inspectGuard) string {
	if v == nil {
		return "null"
	}
	switch t := v.(type) {
	case *String:
		return `"` + t.Value + `"`
	case *Object:
		return t.inspect(g)
	case *Array:
		return t.inspect(g)
	default:
		return v.Inspect()
	}
}

func (o *Object) Inspect() string { return o.inspect(newInspectGuard()) }

func (o *Object) inspect(g *inspectGuard) string {
	if o.Properties == nil || len(o.Properties) == 0 {
		return "{}"
	}
	if g.objs[o] {
		return "[Circular]"
	}
	if g.depth >= inspectMaxDepth {
		return "{ ... }"
	}
	g.objs[o] = true
	g.depth++
	defer func() {
		delete(g.objs, o)
		g.depth--
	}()

	// 按键排序以保证输出稳定
	keys := make([]string, 0, len(o.Properties))
	for k := range o.Properties {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var pairs []string
	for _, k := range keys {
		val := o.Properties[k].Value
		if val == nil {
			val = UndefinedSingleton
		}
		pairs = append(pairs, k+": "+inspectValue(val, g))
	}
	return "{ " + joinStrings(pairs, ", ") + " }"
}

func (o *Object) IsTruthy() bool { return true }

func (o *Object) GetProperty(name string) (Value, bool) {
	// 沿原型链查找时保留原始接收者作为访问器 this (receiver)。
	// 例如: 实例 c 上访问 proto 的 getter 时, this 必须是 c 而非 proto。
	return o.getProperty(name, o)
}

// GetPropertyWithReceiver 以显式 receiver 沿原型链查找属性。
// 供带内部槽的内建实例 (如 DisposableStack) 委托原型查找用: 它们自身不是
// *Object, 但原型的 getter (如 disposed) 必须以该实例为 this 调用, 而非原型。
func (o *Object) GetPropertyWithReceiver(name string, receiver Value) (Value, bool) {
	return o.getProperty(name, receiver)
}

// getProperty 沿原型链查找属性。receiver 始终是属性访问的初始接收者,
// 保证原型链上的访问器 (getter) 的 this 绑定到 receiver 而非属性所在对象。
func (o *Object) getProperty(name string, receiver Value) (Value, bool) {
	// 模块命名空间 exotic [[Get]]: 动态回源, 未初始化绑定抛 ReferenceError
	// (以 ForceThrow *Error 作为属性值返回, 由 VM/内建调用点转抛出)。
	if o.Namespace != nil {
		v, found, uninit := o.Namespace.NamespaceLookup(name)
		if !found {
			return nil, false
		}
		if uninit {
			return NamespaceReferenceError(name), true
		}
		if v == nil {
			return UndefinedSingleton, true
		}
		return v, true
	}
	// 先查自身属性
	if desc, ok := o.Properties[name]; ok {
		// 访问器属性: 调用 getter (this = 初始接收者)
		if acc, isAcc := desc.Value.(*Accessor); isAcc {
			if acc.Getter != nil && IsCallable(acc.Getter) {
				return CallFunction(acc.Getter, receiver), true
			}
			return UndefinedSingleton, true
		}
		if desc.Value == nil {
			return UndefinedSingleton, true
		}
		return desc.Value, true
	}

	// 沿原型链查找 (receiver 不变)
	if o.Proto != nil {
		if protoObj, ok := o.Proto.(*Object); ok {
			return protoObj.getProperty(name, receiver)
		}
		if gr, ok := o.Proto.(interface {
			GetPropertyWithReceiver(string, Value) (Value, bool)
		}); ok {
			return gr.GetPropertyWithReceiver(name, receiver)
		}
		return o.Proto.GetProperty(name)
	}

	return nil, false
}

func (o *Object) SetProperty(name string, val Value) {
	o.SetPropertyResult(name, val)
}

// SetPropertyResult 与 SetProperty 语义相同, 但返回 [[Set]] 是否成功
// (规范 OrdinarySetWithOwnDescriptor)。false 表示失败: 严格模式下调用方
// (VM, 6.2.3.2 PutValue step 6.b) 必须据此抛 TypeError; 非严格静默忽略。
//
// 失败面: 自有数据属性不可写; 自有/继承访问器无 setter; 继承数据属性
// 不可写 (OrdinarySet step 1.b); 属性不存在且对象不可扩展。
func (o *Object) SetPropertyResult(name string, val Value) bool {
	// 模块命名空间 exotic [[Set]] 恒返回 false (10.4.6.9)。
	if o.Namespace != nil {
		return false
	}
	if o.Properties == nil {
		o.Properties = make(map[string]PropertyDescriptor)
	}

	// 如果属性已存在，更新值 (检查 writable)
	if desc, ok := o.Properties[name]; ok {
		// 自身访问器属性: 调用 setter
		if acc, isAcc := desc.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, o, val)
				return true
			}
			return false
		}
		if desc.Writable {
			// 赋值只改值, 不动 enumerable/configurable (规范 Set 语义)。
			desc.Value = val
			o.Properties[name] = desc
			return true
		}
		// 不可写属性，静默失败 (非严格模式由 VM 判 TypeError)
		return false
	}

	// 新属性: 沿原型链查同名属性 (OrdinarySet step 1.b/c/d):
	//   - 访问器: 调用 setter, 无 setter → false;
	//   - 数据属性: 不可写 → false; 可写则继续下方创建自有属性。
	if o.Proto != nil {
		if pdesc, found := inheritedPropertyDescriptor(o.Proto, name); found {
			if acc, isAcc := pdesc.Value.(*Accessor); isAcc {
				if acc.Setter != nil && IsCallable(acc.Setter) {
					CallFunction(acc.Setter, o, val)
					return true
				}
				return false
			}
			if !pdesc.Writable {
				return false
			}
		}
	}

	// 新属性
	if o.Extensible {
		o.Properties[name] = DataProperty(val)
		o.appendKey(name)
		return true
	}
	return false
}

// inheritedPropertyDescriptor 沿 start 起的普通 Object 原型链查找 name 的
// 首个自有描述符 (OrdinarySet 里 parent.[[GetOwnProperty]] 的语义)。
// 遇到非 Object (Proxy/其他) 即停, 返回 found=false —— 那条路径由 VM 的
// proto-aware 分发处理。
func inheritedPropertyDescriptor(start Value, name string) (PropertyDescriptor, bool) {
	seen := 0
	for start != nil && seen < 100 {
		o, ok := start.(*Object)
		if !ok {
			return PropertyDescriptor{}, false
		}
		if desc, ok := o.Properties[name]; ok {
			return desc, true
		}
		start = o.Proto
		seen++
	}
	return PropertyDescriptor{}, false
}

// DefineOwnProperty 直接写入属性描述符并维护插入顺序。
// 与 SetProperty 的区别: 不触发 setter、不检查 Extensible/Writable，
// 供 Object.defineProperty 等需要精确控制描述符的场景使用。
func (o *Object) DefineOwnProperty(name string, desc PropertyDescriptor) {
	if o.Properties == nil {
		o.Properties = make(map[string]PropertyDescriptor)
	}
	// 新键直接追加: 它不可能已在 InsertOrder 里 (Properties 与 InsertOrder
	// 只在 removeKey/delete 时成对收缩, 没有任何路径留下"只在 InsertOrder
	// 里的幽灵键"), 因此省掉 appendKey 的 O(n) 扫描。
	//
	// 冷启动热路径 (T3-5 第二十四批): 内建装配期 99% 以上是首次定义, 旧写法
	// 让每次 SetBuiltinProperty 都线性扫一遍已登记键 —— Math/Array.prototype/
	// 全局对象这类成员多的对象上是 O(n²) 次字符串比较 (本机剖面 appendKey
	// flat 占 SetupGlobals ~2%, 且 InsertOrder 的 growslice 另计)。
	// 覆盖定义 (defineProperty 改已存在的键) 仍走 appendKey, 语义一字不动。
	if _, existed := o.Properties[name]; existed {
		o.Properties[name] = desc
		o.appendKey(name)
		return
	}
	o.Properties[name] = desc
	o.InsertOrder = append(o.InsertOrder, name)
}

// SetBuiltinProperty 以内建属性语义 (writable:true, enumerable:false,
// configurable:true) 注册属性。
//
// 内建注册 (各 setup* / 原型方法装配 / 构造器静态成员) 必须走此通道: 若与
// 用户赋值 `o.x = v` 共用 SetProperty, 内建属性会被错误地标为可枚举 ——
// 于是 Object.keys(Math) 返回 44 个成员 (规范应为 []), JSON.stringify(Math)
// 不再返回 "{}", for-in 也会枚举出原型方法与命名空间成员。
//
// 用户赋值路径仍走 SetProperty (enumerable:true), 因此 setup 之后用户对
// Object.prototype 等对象的新增属性 (Object.prototype.foo = 1) 依旧可枚举,
// 语义正确。
func (o *Object) SetBuiltinProperty(name string, val Value) {
	o.DefineOwnProperty(name, BuiltinProperty(val))
}

// SetBuiltinConstProperty 以内建常量语义 (writable:false, enumerable:false,
// configurable:false) 注册属性, 用于 Math.PI / Number.MAX_VALUE /
// Symbol.iterator 这类规范常量。
func (o *Object) SetBuiltinConstProperty(name string, val Value) {
	o.DefineOwnProperty(name, BuiltinConstProperty(val))
}

// appendKey 记录属性的插入顺序 (已存在则忽略)。
func (o *Object) appendKey(name string) {
	for _, k := range o.InsertOrder {
		if k == name {
			return
		}
	}
	o.InsertOrder = append(o.InsertOrder, name)
}

// removeKey 从插入顺序记录中移除键。
func (o *Object) removeKey(name string) {
	for i, k := range o.InsertOrder {
		if k == name {
			o.InsertOrder = append(o.InsertOrder[:i], o.InsertOrder[i+1:]...)
			return
		}
	}
}

// DeleteProperty 删除自有属性。
// 返回是否删除成功: 属性不存在或不可配置 (Configurable=false) 时返回 false。
func (o *Object) DeleteProperty(name string) bool {
	// 模块命名空间 exotic [[Delete]]: 导出名恒不可删 (false), 非导出返回 true。
	if o.Namespace != nil {
		_, found, _ := o.Namespace.NamespaceLookup(name)
		return !found
	}
	if desc, ok := o.Properties[name]; ok {
		if !desc.Configurable {
			return false
		}
		delete(o.Properties, name)
		o.removeKey(name)
		return true
	}
	// 规范 OrdinaryDelete (9.1.9): 自有属性不存在 → [[Delete]] 仍成功返回
	// true (delete p.notThere / Proxy deleteProperty trap-is-undefined 族,
	// 此前误回 false)。
	return true
}

// DeleteSymbolProperty 删除以 Symbol 为键的自有属性。
func (o *Object) DeleteSymbolProperty(sym *Symbol) bool {
	// 模块命名空间: @@toStringTag 存在且不可配置 → false; 其它符号键不存在,
	// 按 OrdinaryDelete 缺省返回 true。
	if o.Namespace != nil {
		return !IsToStringTagSymbol(sym)
	}
	if o.SymbolProperties == nil {
		return true
	}
	d, ok := o.SymbolProperties[sym.ID]
	if !ok {
		return true
	}
	if !d.Configurable {
		return false
	}
	delete(o.SymbolProperties, sym.ID)
	for i, s := range o.SymbolKeyList {
		if s.ID == sym.ID {
			o.SymbolKeyList = append(o.SymbolKeyList[:i], o.SymbolKeyList[i+1:]...)
			break
		}
	}
	return true
}

// NewObject 创建空对象的便捷函数。
//
// [[Prototype]] 置为 null（而非 %Object.prototype%）: 这是"宿主侧纯数据对象"
// 与内建原型对象的构造形态。之所以不在这里默认接 %Object.prototype%，是因为
// %Object.prototype% 在 object 包里是一个"跨 SetupGlobals 调用残留"的全局引用
// —— 而 SetupGlobals 会被反复调用 (每次 Eval 一次)，若此处引用它，第二次调用
// 造出的 Object.prototype 会挂到上一次的 Object.prototype 上，形成跨环境污染。
// 需要"普通对象"语义请显式用 NewPlainObject，内建原型对象则在 SetupGlobals
// 末尾统一回填 (见 stdlib.linkBuiltinPrototypes)。
func NewObject() *Object {
	return &Object{
		Properties: make(map[string]PropertyDescriptor),
		Proto:      NullSingleton,
		Extensible: true,
	}
}

// NewPlainObject 创建"普通对象"(ordinary object): 其 [[Prototype]] 指向全局
// %Object.prototype%。
//
// 这是 ECMAScript 里 ObjectLiteral / ObjectCreate(%Object.prototype%) 的默认
// 形态 —— 规范规定 `{}` 的 [[Prototype]] 就是 Object.prototype，于是
// `({}).hasOwnProperty` / `.toString` / `.isPrototypeOf` 等经隐式原型链可达
// (见 test262 harness/verifyProperty.js 对 o.hasOwnProperty 的依赖)。
//
// %Object.prototype% 尚未注册 (例如原型自身构造期) 时回落 null, 与
// Object.prototype.[[Prototype]] === null 的规范要求一致。
func NewPlainObject() *Object {
	proto := objectPrototypeRef
	if proto == nil {
		proto = NullSingleton
	}
	return &Object{
		Properties: make(map[string]PropertyDescriptor),
		Proto:      proto,
		Extensible: true,
	}
}

// NewObjectWithProto 创建指定原型的对象
func NewObjectWithProto(proto Value) *Object {
	return &Object{
		Properties: make(map[string]PropertyDescriptor),
		Proto:      proto,
		Extensible: true,
	}
}

// HasOwnProperty 检查对象是否有自有属性 (不查原型链)
func (o *Object) HasOwnProperty(name string) bool {
	if o.Namespace != nil {
		_, found, _ := o.Namespace.NamespaceLookup(name)
		return found
	}
	_, ok := o.Properties[name]
	return ok
}

// GetSymbolProperty 通过 Symbol 键获取属性值。
func (o *Object) GetSymbolProperty(sym *Symbol) (Value, bool) {
	if o.Namespace != nil {
		if IsToStringTagSymbol(sym) {
			return NewString(o.Namespace.NamespaceTag()), true
		}
		return nil, false
	}
	if o.SymbolProperties == nil {
		return nil, false
	}
	desc, ok := o.SymbolProperties[sym.ID]
	if !ok {
		return nil, false
	}
	if desc.Value == nil {
		return UndefinedSingleton, true
	}
	return desc.Value, true
}

// SetSymbolProperty 通过 Symbol 键设置属性值 (用户赋值路径, 对应
// OrdinarySetWithOwnDescriptor 的简化形态)。
//
// 已存在的属性遵循其描述符: 不可写 (writable:false) 时赋值静默失败 ——
// 这一点是内建 @@toStringTag (writable:false) 的语义要求，否则
// `X.prototype[Symbol.toStringTag] = v` 会绕过不可写性。
func (o *Object) SetSymbolProperty(sym *Symbol, val Value) {
	o.SetSymbolPropertyResult(sym, val)
}

// SetSymbolPropertyResult 返回 [[Set]] 是否成功 (严格模式按 false 抛 TypeError)。
func (o *Object) SetSymbolPropertyResult(sym *Symbol, val Value) bool {
	// 模块命名空间 [[Set]] 恒 false: 符号键同样不改写。
	if o.Namespace != nil {
		return false
	}
	if o.SymbolProperties == nil {
		o.SymbolProperties = make(map[uint64]PropertyDescriptor)
	}
	if d, exists := o.SymbolProperties[sym.ID]; exists {
		// 自身访问器属性: 调用 setter (与字符串键 SetProperty 一致;
		// 例如 Iterator.prototype[@@toStringTag] 的 weird setter)。
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, o, val)
				return true
			}
			return false
		}
		if d.Writable {
			d.Value = val
			o.SymbolProperties[sym.ID] = d
			return true
		}
		return false
	}
	if !o.Extensible {
		return false
	}
	o.SymbolKeyList = append(o.SymbolKeyList, sym)
	o.SymbolProperties[sym.ID] = DataProperty(val)
	return true
}

// SetBuiltinSymbolProperty 以 Symbol 键内建属性语义 (writable:false,
// enumerable:false, configurable:true) 注册属性。内建原型上的
// Symbol.toStringTag 一律经此 —— 与用户赋值 SetSymbolProperty 区分开。
func (o *Object) SetBuiltinSymbolProperty(sym *Symbol, val Value) {
	if o.SymbolProperties == nil {
		o.SymbolProperties = make(map[uint64]PropertyDescriptor)
	}
	if _, exists := o.SymbolProperties[sym.ID]; !exists {
		o.SymbolKeyList = append(o.SymbolKeyList, sym)
	}
	o.SymbolProperties[sym.ID] = BuiltinSymbolProperty(val)
}

// symbolPropertyWriter 是"能写 Symbol 键自有属性"的最小接口。
// *Object / *Array / *TypedArray 与函数类 (*Closure / *BuiltinFunction /
// *BuiltinMethod, 经嵌入的 funcSymStore) 全都实现它 —— 于是装配 well-known
// Symbol 成员可以面向接口写一次, 不必按类型穷举。
type symbolPropertyWriter interface {
	DefineOwnSymbolProperty(sym *Symbol, desc PropertyDescriptor)
}

// SetWellKnownSymbolMethod 在任意对象上注册 well-known Symbol **方法**成员
// (@@iterator / @@toPrimitive / @@hasInstance ...), 描述符形态
// writable:true, enumerable:false, configurable:true。
//
// 与 SetBuiltinSymbolProperty (writable:false) 的区别不是吹毛求疵 ——
// 规范里两类 Symbol 成员的描述符确实不同:
//   - @@toStringTag 是**数据值**属性: { writable: false, enumerable: false,
//     configurable: true };
//   - @@iterator 等是**方法**属性: { writable: true, enumerable: false,
//     configurable: true }。
//
// test262 的 verifyProperty 会逐位比对 writable, 用错形态会直接挂。
func SetWellKnownSymbolMethod(v Value, sym *Symbol, fn Value) {
	if w, ok := v.(symbolPropertyWriter); ok {
		w.DefineOwnSymbolProperty(sym, BuiltinSymbolMethodProperty(fn))
	}
}

// SetWellKnownSymbolConstMethod 注册**不可写**的 well-known Symbol 方法成员。
//
// 多数 @@xxx 方法 (@@iterator / @@match / ...) 的规范描述符是
// { writable: true, enumerable: false, configurable: true }, 走
// SetWellKnownSymbolMethod。但有两个例外明确是 writable:false:
//   - Function.prototype[@@hasInstance]: { w:false, e:false, c:false }
//   - Symbol.prototype[@@toPrimitive] : { w:false, e:false, c:true  }
//
// 之前这两个也走可写版本, test262 的 prop-desc.js 逐位比对 writable 时挂。
// configurable 因方法而异, 由调用方按规范显式给出。
func SetWellKnownSymbolConstMethod(v Value, sym *Symbol, fn Value, configurable bool) {
	if w, ok := v.(symbolPropertyWriter); ok {
		w.DefineOwnSymbolProperty(sym, PropertyDescriptor{
			Value: fn, Writable: false, Enumerable: false, Configurable: configurable,
		})
	}
}

// SetWellKnownSymbolAccessor 在任意对象上注册 well-known Symbol **访问器**
// 成员 (@@species 这类): { [[Get]]: getter, [[Set]]: undefined,
// enumerable: false, configurable: true }。
//
// 此前只有字符串键的 *Object.DefineAccessor, 没有 Symbol 键形态 ——
// @@species 规范上是 accessor 而非数据属性, 缺了这条就无从装配。
func SetWellKnownSymbolAccessor(v Value, sym *Symbol, getter Value) {
	if w, ok := v.(symbolPropertyWriter); ok {
		w.DefineOwnSymbolProperty(sym, PropertyDescriptor{
			Value:        NewAccessor(getter, nil),
			Enumerable:   false,
			Configurable: true,
		})
	}
}

// GetSymbolPropertyDescriptor 返回 Symbol 键自有属性的描述符 (供
// Object.getOwnPropertyDescriptor 处理 Symbol 键)。
func (o *Object) GetSymbolPropertyDescriptor(sym *Symbol) (PropertyDescriptor, bool) {
	if o.Namespace != nil {
		if IsToStringTagSymbol(sym) {
			return PropertyDescriptor{
				Value:        NewString(o.Namespace.NamespaceTag()),
				Writable:     false,
				Enumerable:   false,
				Configurable: false,
			}, true
		}
		return PropertyDescriptor{}, false
	}
	if o.SymbolProperties == nil {
		return PropertyDescriptor{}, false
	}
	d, ok := o.SymbolProperties[sym.ID]
	return d, ok
}

// DefineOwnSymbolProperty 以完整描述符定义 Symbol 键自有属性
// (Object.defineProperty 的 Symbol 键形态)。
func (o *Object) DefineOwnSymbolProperty(sym *Symbol, desc PropertyDescriptor) {
	// 命名空间的符号属性 (@@toStringTag) 是动态只读的, 不接受落盘修改。
	if o.Namespace != nil {
		return
	}
	if o.SymbolProperties == nil {
		o.SymbolProperties = make(map[uint64]PropertyDescriptor)
	}
	if _, exists := o.SymbolProperties[sym.ID]; !exists {
		o.SymbolKeyList = append(o.SymbolKeyList, sym)
	}
	o.SymbolProperties[sym.ID] = desc
}

// SymbolKeys 按插入顺序返回对象的 Symbol 自有键。
func (o *Object) SymbolKeys() []*Symbol {
	if o.Namespace != nil {
		if ts := GetGlobalSymbol("Symbol.toStringTag"); ts != nil {
			return []*Symbol{ts}
		}
		return nil
	}
	return o.SymbolKeyList
}

// LookupSymbolProperty 沿原型链查找以 Symbol 为键的属性。
// 迭代协议 ([Symbol.iterator] 等) 的查询统一走这里 —— 用户代码的
// Symbol 键存储在 SymbolProperties (按 sym.ID), 与字符串键空间隔离。
func LookupSymbolProperty(o *Object, sym *Symbol) (Value, bool) {
	for cur := o; cur != nil; {
		if val, found := cur.GetSymbolProperty(sym); found {
			return val, true
		}
		next, ok := cur.Proto.(*Object)
		if !ok || next == nil {
			break
		}
		cur = next
	}
	return nil, false
}

// LookupSymbolPropertyDescriptor 沿原型链查找以 Symbol 为键的属性描述符。
func LookupSymbolPropertyDescriptor(o *Object, sym *Symbol) (PropertyDescriptor, bool) {
	for cur := o; cur != nil; {
		if d, found := cur.GetSymbolPropertyDescriptor(sym); found {
			return d, true
		}
		next, ok := cur.Proto.(*Object)
		if !ok || next == nil {
			break
		}
		cur = next
	}
	return PropertyDescriptor{}, false
}

// HasOwnSymbolProperty 检查对象是否有以 Symbol 为键的自有属性。
func (o *Object) HasOwnSymbolProperty(sym *Symbol) bool {
	if o.Namespace != nil {
		return IsToStringTagSymbol(sym)
	}
	if o.SymbolProperties == nil {
		return false
	}
	_, ok := o.SymbolProperties[sym.ID]
	return ok
}

// Keys 返回对象自有属性名。
//
// 遵循 ECMAScript 的 OrdinaryOwnPropertyKeys 顺序:
// 1. 整数索引键 (array index) 按数值升序排列在前；
// 2. 其余字符串键按插入顺序排列。
//
// 当 InsertOrder 为 nil (对象由字面量直接构造、未经过 SetProperty) 时，
// 回退到字典序排序，保证与历史行为一致。
// Keys 返回自有键, 过滤掉私有混编码键 (\x00 前缀) —— 枚举类 API
// (Object.keys / JSON.stringify / for-in) 统一经此, 类私有成员天然不可见。
// 内部按名读写 (GetProperty/SetProperty) 不经此, 不受影响。
func (o *Object) Keys() []string {
	if o.Namespace != nil {
		names := o.Namespace.NamespaceExportNames()
		out := make([]string, len(names))
		copy(out, names)
		return out
	}
	keys := make([]string, 0, len(o.Properties))

	if o.InsertOrder == nil {
		for k := range o.Properties {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		return visibleKeys(keys)
	}

	var indexKeys, strKeys []string
	seen := make(map[string]bool, len(o.Properties))

	collect := func(k string) {
		if seen[k] {
			return
		}
		if _, exists := o.Properties[k]; !exists {
			return
		}
		seen[k] = true
		if IsArrayIndexKey(k) {
			indexKeys = append(indexKeys, k)
		} else {
			strKeys = append(strKeys, k)
		}
	}

	for _, k := range o.InsertOrder {
		collect(k)
	}

	// 兜底: 某些代码路径直接写 Properties map 而未维护 InsertOrder，
	// 这些键按字典序追加，避免漏掉。
	rest := make([]string, 0)
	for k := range o.Properties {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	if len(rest) > 0 {
		sort.Strings(rest)
		for _, k := range rest {
			collect(k)
		}
	}

	sort.Slice(indexKeys, func(i, j int) bool {
		ni, _ := strconv.Atoi(indexKeys[i])
		nj, _ := strconv.Atoi(indexKeys[j])
		return ni < nj
	})

	keys = append(keys, indexKeys...)
	keys = append(keys, strKeys...)
	return visibleKeys(keys)
}

// EnumerableKeys 返回自有且 Enumerable=true 的字符串键, 顺序同 Keys。
// 供 for-in / Object.keys/values/entries / JSON.stringify / Object.assign
// 等"只枚举可枚举属性"的 API 使用 (getOwnPropertyNames / Reflect.ownKeys
// 仍用 Keys 取全部自有键)。
func (o *Object) EnumerableKeys() []string {
	if o.Namespace != nil {
		// 导出属性恒 enumerable:true (10.4.6.4)。
		return o.Keys()
	}
	all := o.Keys()
	out := make([]string, 0, len(all))
	for _, k := range all {
		if desc, ok := o.Properties[k]; ok && desc.Enumerable {
			out = append(out, k)
		}
	}
	return out
}

// IsPrivateHiddenKey 判定 key 是否为类私有成员的混编码存储键
// (\x00 前缀, 见 compiler.privateKey)。这类键对 JS 层一切常规枚举
// (Object.keys/values/entries、for-in、JSON.stringify) 都不可见。
func IsPrivateHiddenKey(key string) bool {
	return len(key) > 0 && key[0] == 0
}

// visibleKeys 过滤私有混编码键 (Keys 的收尾公用)。
func visibleKeys(keys []string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if !IsPrivateHiddenKey(k) {
			out = append(out, k)
		}
	}
	return out
}

// IsArrayIndexKey 判断属性名是否为 ECMAScript 的 array index:
// 即规范化的十进制无符号 32 位整数字符串 ("0" ~ "4294967294")。
// 前导零、负号、超出范围的都不算。
func IsArrayIndexKey(k string) bool {
	if k == "" {
		return false
	}
	if k == "0" {
		return true
	}
	if k[0] < '1' || k[0] > '9' {
		return false
	}
	n := uint64(0)
	for i := 0; i < len(k); i++ {
		c := k[i]
		if c < '0' || c > '9' {
			return false
		}
		n = n*10 + uint64(c-'0')
		if n > 4294967294 {
			return false
		}
	}
	return true
}
