package object

import (
	"fmt"
	"sort"
	"strconv"
	"sync"
)

// errorCtors 记录各错误类型的构造函数 (Error/TypeError/ReferenceError/...)。
// stdlib 初始化时注册; 未显式绑定实例原型的错误对象经 ErrorProtoOf 解析原型。
var (
	errorCtorMu sync.RWMutex
	errorCtors  = map[string]Value{}
)

// RegisterErrorConstructor 注册错误类型对应的构造函数值。
func RegisterErrorConstructor(name string, ctor Value) {
	errorCtorMu.Lock()
	defer errorCtorMu.Unlock()
	errorCtors[name] = ctor
}

// SnapshotErrorConstructors 返回当前错误构造器注册表的副本。
// 用于创建独立 realm 前留快照 —— 建域会注册该 realm 的一套 NativeError
// 构造器, 若不留快照恢复, 主 realm 后续创建的 *Error.constructor 会指向
// 新 realm 的构造器, 令本 realm 的 assert.throws(TypeError) 身份比较失配。
func SnapshotErrorConstructors() map[string]Value {
	errorCtorMu.RLock()
	defer errorCtorMu.RUnlock()
	out := make(map[string]Value, len(errorCtors))
	for k, v := range errorCtors {
		out[k] = v
	}
	return out
}

// RestoreErrorConstructors 把错误构造器注册表恢复到快照状态。
func RestoreErrorConstructors(snap map[string]Value) {
	errorCtorMu.Lock()
	defer errorCtorMu.Unlock()
	for k, v := range snap {
		errorCtors[k] = v
	}
}

// ErrorProtoOf 解析错误实例的 [[Prototype]]:
//   - 实例经 new.target / super() 显式写入过 Proto → 直接用 (每实例原型,
//     支撑 class MyError extends Error、跨 realm Reflect.construct 等);
//   - 否则按 Name 在 errorCtors 注册表里取构造器的 "prototype" 属性
//     (引擎内部 NewTypeError 等未绑定实例原型的错误)。
//
// 未注册的类型返回 nil (调用方回落既有行为)。
func ErrorProtoOf(e *Error) Value {
	if e.Proto != nil {
		return e.Proto
	}
	n := e.Name
	if n == "" {
		n = "Error"
	}
	errorCtorMu.RLock()
	ctor := errorCtors[n]
	errorCtorMu.RUnlock()
	if ctor == nil {
		return nil
	}
	if g, ok := ctor.(interface{ GetProperty(string) (Value, bool) }); ok {
		if p, found := g.GetProperty("prototype"); found && p != nil {
			return p
		}
	}
	return nil
}

// Error 表示 JavaScript 的错误对象 (规范 [[ErrorData]] 对象)。
//
// 十五轮重构: Error 此前是"字段 + 字符串 map"的假对象 —— GetProperty 里
// 硬编码 message/name/constructor/stack/toString 并**绕过原型链**, 没有
// 自有属性描述符、[[Extensible]]、[[Prototype]] 槽位, 也不实现
// OwnPropertyStore。于是:
//   - Object.getOwnPropertyDescriptor(err, 'message') / hasOwnProperty 错乱;
//   - 无法表达 ES2026 Error.prototype.stack 访问器的自有/继承语义;
//   - class MyError extends Error 的实例不是真正的 [[ErrorData]] 对象;
//   - 跨 realm 的 Error 实例永远挂到主 realm 原型。
//
// 现在 Error 持有 PropDescs 描述符表 (OwnPropertyStore / PropDeleter /
// extensibility / ExtensibleObject 全部实现), 属性读取走规范原型链;
// message/name 等由构造器与原型对象提供, 不再硬编码在实例上。
// 结构体字段 Message/Name 继续保留供 Inspect/内部判型使用。
type Error struct {
	Message string
	Name    string // "Error", "TypeError", "RangeError" 等
	// Properties 是历史遗留的附加属性 map (兼容旧代码直接写入);
	// 通过 SetProperty/DefineOwn 写入的属性落在 PropDescs。
	Properties map[string]Value
	// Original 记录该包装错误对应的原始 JS 抛值 (如回调里 `throw obj`
	// 的 obj)。非 nil 时 VM 应抛 Original 而非本 Error。
	Original Value
	// ForceThrow 标记: 即便返回该 Error 的内建函数带 ReturnIsValue
	// (返回值按普通值处理, 如 Error 构造器), 这个 Error 仍是抛出信号。
	ForceThrow bool

	// PropDescs 是自有属性描述符表 (与 *Object.Properties 同构)。
	PropDescs map[string]PropertyDescriptor
	// propOrder 记录字符串键插入顺序 (OrdinaryOwnPropertyKeys)。
	propOrder []string
	// NonExtensible 为 true 表示已 PreventExtensions (零值可扩展)。
	NonExtensible bool
	// Proto 是实例级 [[Prototype]] 覆盖 (new.target 原型 / super() 派生类
	// 原型 / 跨 realm 构造)。nil 时回退 ErrorProtoOf 的注册表解析。
	Proto Value
	// SymbolProperties / symbolOrder: 实例自身的 Symbol 键自有属性槽
	// (SymbolPropertyStore), 与字符串键空间隔离 —— `err[Symbol.toStringTag]=x`
	// 等赋值需真实落地。
	SymbolProperties map[uint64]PropertyDescriptor
	symbolOrder      []*Symbol
}

var (
	_ OwnPropertyStore    = (*Error)(nil)
	_ PropDeleter         = (*Error)(nil)
	_ ExtensibleObject    = (*Error)(nil)
	_ SymbolPropertyStore = (*Error)(nil)
)

func (e *Error) Type() ObjectType { return ERROR_OBJ }
func (e *Error) Inspect() string {
	msg := e.Message
	// 用户/构造器写入的自有 message 属性优先于 legacy 字段。
	if d, ok := e.PropDescs["message"]; ok {
		if s, isStr := d.Value.(*String); isStr {
			msg = s.Value
		} else if d.Value == nil {
			msg = ""
		}
	}
	if e.Name == "" {
		return "Error: " + msg
	}
	return e.Name + ": " + msg
}

func (e *Error) IsTruthy() bool { return true }

// ===== 自有属性存储 (OwnPropertyStore) =====

func (e *Error) OwnKeys() []string {
	if len(e.PropDescs) == 0 && len(e.Properties) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(e.PropDescs)+len(e.Properties))
	var indexKeys, strKeys []string
	add := func(k string) {
		if seen[k] {
			return
		}
		seen[k] = true
		if IsArrayIndexKey(k) {
			indexKeys = append(indexKeys, k)
		} else {
			strKeys = append(strKeys, k)
		}
	}
	for _, k := range e.propOrder {
		if _, ok := e.PropDescs[k]; ok {
			add(k)
		}
	}
	// 兜底: 直接写 PropDescs / Properties 而未登记顺序的键, 按字典序追加。
	var rest []string
	for k := range e.PropDescs {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	for k := range e.Properties {
		if !seen[k] {
			if _, dup := e.PropDescs[k]; !dup {
				rest = append(rest, k)
			}
		}
	}
	if len(rest) > 0 {
		sort.Strings(rest)
		for _, k := range rest {
			add(k)
		}
	}
	sort.Slice(indexKeys, func(i, j int) bool {
		ni, _ := strconv.Atoi(indexKeys[i])
		nj, _ := strconv.Atoi(indexKeys[j])
		return ni < nj
	})
	out := make([]string, 0, len(indexKeys)+len(strKeys))
	out = append(out, indexKeys...)
	out = append(out, strKeys...)
	return visibleKeys(out)
}

func (e *Error) EnumerableOwnKeys() []string {
	all := e.OwnKeys()
	out := make([]string, 0, len(all))
	for _, k := range all {
		if d, ok := e.OwnDescriptor(k); ok && d.Enumerable {
			out = append(out, k)
		}
	}
	return out
}

func (e *Error) HasOwn(name string) bool {
	if _, ok := e.PropDescs[name]; ok {
		return true
	}
	if e.Properties != nil {
		_, ok := e.Properties[name]
		return ok
	}
	return false
}

func (e *Error) OwnDescriptor(name string) (PropertyDescriptor, bool) {
	if d, ok := e.PropDescs[name]; ok {
		return d, true
	}
	if e.Properties != nil {
		if v, ok := e.Properties[name]; ok {
			return DataProperty(v), true
		}
	}
	return PropertyDescriptor{}, false
}

func (e *Error) DefineOwn(name string, desc PropertyDescriptor) bool {
	if e.PropDescs == nil {
		e.PropDescs = make(map[string]PropertyDescriptor)
	}
	_, existed := e.PropDescs[name]
	e.PropDescs[name] = desc
	if e.Properties != nil {
		if _, legacy := e.Properties[name]; legacy {
			delete(e.Properties, name)
		}
	}
	if !existed {
		found := false
		for _, k := range e.propOrder {
			if k == name {
				found = true
				break
			}
		}
		if !found {
			e.propOrder = append(e.propOrder, name)
		}
	}
	return true
}

func (e *Error) DeleteOwn(name string) bool {
	if d, ok := e.PropDescs[name]; ok {
		if !d.Configurable {
			return false
		}
		delete(e.PropDescs, name)
		for i, k := range e.propOrder {
			if k == name {
				e.propOrder = append(e.propOrder[:i], e.propOrder[i+1:]...)
				break
			}
		}
		return true
	}
	if e.Properties != nil {
		if _, ok := e.Properties[name]; ok {
			delete(e.Properties, name)
			return true
		}
	}
	return true
}

// ===== 可扩展性 (extensibility / ExtensibleObject) =====

func (e *Error) IsExtensible() bool { return !e.NonExtensible }
func (e *Error) PreventExtensions() { e.NonExtensible = true }

func (e *Error) freezeProperties(freeze bool) {
	for k, d := range e.PropDescs {
		d.Configurable = false
		if freeze {
			d.Writable = false
		}
		e.PropDescs[k] = d
	}
	for id, d := range e.SymbolProperties {
		d.Configurable = false
		if freeze {
			d.Writable = false
		}
		e.SymbolProperties[id] = d
	}
}

// ===== Symbol 键自有属性 (SymbolPropertyStore) =====

func (e *Error) GetSymbolProperty(sym *Symbol) (Value, bool) {
	if e.SymbolProperties == nil {
		return nil, false
	}
	desc, ok := e.SymbolProperties[sym.ID]
	if !ok {
		return nil, false
	}
	if desc.Value == nil {
		return UndefinedSingleton, true
	}
	return desc.Value, true
}

func (e *Error) GetSymbolPropertyDescriptor(sym *Symbol) (PropertyDescriptor, bool) {
	if e.SymbolProperties == nil {
		return PropertyDescriptor{}, false
	}
	d, ok := e.SymbolProperties[sym.ID]
	return d, ok
}

func (e *Error) SetSymbolProperty(sym *Symbol, val Value) {
	if e.SymbolProperties == nil {
		e.SymbolProperties = make(map[uint64]PropertyDescriptor)
	}
	if d, exists := e.SymbolProperties[sym.ID]; exists {
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, e, val)
			}
			return
		}
		if d.Writable {
			d.Value = val
			e.SymbolProperties[sym.ID] = d
		}
		return
	}
	if e.NonExtensible {
		return
	}
	e.symbolOrder = append(e.symbolOrder, sym)
	e.SymbolProperties[sym.ID] = DataProperty(val)
}

func (e *Error) DefineOwnSymbolProperty(sym *Symbol, desc PropertyDescriptor) {
	if e.SymbolProperties == nil {
		e.SymbolProperties = make(map[uint64]PropertyDescriptor)
	}
	if _, exists := e.SymbolProperties[sym.ID]; !exists {
		e.symbolOrder = append(e.symbolOrder, sym)
	}
	e.SymbolProperties[sym.ID] = desc
}

func (e *Error) SymbolKeys() []*Symbol { return e.symbolOrder }

// ===== 原型与属性访问 =====

// GetProto 返回实例 [[Prototype]] (供通用原型链遍历/ProtoOf 使用)。
func (e *Error) GetProto() Value { return ErrorProtoOf(e) }

// lookupProtoDescriptor 沿原型链查找 name 的自有描述符 (不触发 getter)。
func (e *Error) lookupProtoDescriptor(name string) (PropertyDescriptor, bool) {
	for p := e.GetProto(); p != nil && p != NullSingleton && p != UndefinedSingleton; {
		if st, ok := p.(OwnPropertyStore); ok {
			if d, found := st.OwnDescriptor(name); found {
				return d, true
			}
		}
		gp, ok := p.(interface{ GetProto() Value })
		if !ok {
			break
		}
		p = gp.GetProto()
	}
	return PropertyDescriptor{}, false
}

// legacyGet 是未安装任何 realm 原型 (object 包单测等场景) 时的字段兜底。
func (e *Error) legacyGet(name string) (Value, bool) {
	switch name {
	case "message":
		return NewString(e.Message), true
	case "name":
		n := e.Name
		if n == "" {
			n = "Error"
		}
		return NewString(n), true
	case "constructor":
		n := e.Name
		if n == "" {
			n = "Error"
		}
		errorCtorMu.RLock()
		ctor, ok := errorCtors[n]
		errorCtorMu.RUnlock()
		if ok {
			return ctor, true
		}
		return nil, false
	case "stack":
		return NewString(e.Inspect()), true
	case "toString":
		return &BuiltinFunction{
			Name: "toString",
			Fn: func(args ...Value) Value {
				return NewString(e.Inspect())
			},
		}, true
	}
	return nil, false
}

func (e *Error) GetProperty(name string) (Value, bool) {
	return e.GetPropertyWithReceiver(name, e)
}

// GetPropertyWithReceiver 以显式 receiver 沿 Error 的原型链查找属性。
// 访问器 getter 的 this 必须是初始接收者 (例如以 Error 实例为原型的
// 普通对象 o, o.stack 的 getter 收到 o 而非原型上的 Error 实例)。
func (e *Error) GetPropertyWithReceiver(name string, receiver Value) (Value, bool) {
	// 1. 自有描述符
	if desc, ok := e.OwnDescriptor(name); ok {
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
	// 2. 沿原型链查找 (receiver 透传)
	proto := e.GetProto()
	if proto != nil && proto != NullSingleton && proto != UndefinedSingleton {
		if po, ok := proto.(*Object); ok {
			return po.GetPropertyWithReceiver(name, receiver)
		}
		if gr, ok := proto.(interface {
			GetPropertyWithReceiver(string, Value) (Value, bool)
		}); ok {
			return gr.GetPropertyWithReceiver(name, receiver)
		}
		if g, ok := proto.(interface{ GetProperty(string) (Value, bool) }); ok {
			return g.GetProperty(name)
		}
	}
	// 3. 无 realm 原型时回落字段 (仅单测/装配前内部错误; 仅 receiver 即自身)
	if receiver == Value(e) && e.Proto == nil && proto == nil {
		if v, ok := e.legacyGet(name); ok {
			return v, true
		}
	}
	return nil, false
}

// SetProperty 实现普通对象 [[Set]] (receiver = e):
//   - 自有数据属性可写则改值 (保留属性特征); 不可写静默失败;
//   - 自有访问器调 setter;
//   - 原型链访问器调 setter; 原型链不可写数据属性静默失败;
//   - 否则若可扩展则新建可枚举数据属性。
func (e *Error) SetProperty(name string, val Value) {
	if desc, ok := e.OwnDescriptor(name); ok {
		if acc, isAcc := desc.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, e, val)
			}
			return
		}
		if desc.Writable {
			desc.Value = val
			e.DefineOwn(name, desc)
		}
		return
	}
	if desc, found := e.lookupProtoDescriptor(name); found {
		if acc, isAcc := desc.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, e, val)
			}
			return
		}
		if !desc.Writable {
			return
		}
	}
	if !e.NonExtensible {
		e.DefineOwn(name, DataProperty(val))
	}
}

// NewError 创建普通错误
func NewError(msg string) *Error {
	e := &Error{Message: msg, Name: "Error"}
	if msg != "" {
		e.DefineOwn("message", BuiltinProperty(NewString(msg)))
	}
	return e
}

// NewErrorWithName 创建带类型名的错误
func NewErrorWithName(name, msg string) *Error {
	e := &Error{Message: msg, Name: name}
	if msg != "" {
		e.DefineOwn("message", BuiltinProperty(NewString(msg)))
	}
	// 跨 realm 调用内建函数时，规范抛出的 TypeError/RangeError 等属于当前
	// 执行上下文（即被调用内建函数所属 realm），而非主 realm。
	if r := CurrentBuiltinRealm(); r != nil {
		if p := r.GetNativeErrorProto(name); p != nil {
			e.Proto = p
		}
	}
	return e
}

// NewTypeError 创建类型错误
func NewTypeError(format string, args ...interface{}) *Error {
	return NewErrorWithName("TypeError", fmt.Sprintf(format, args...))
}

// NewRangeError 创建范围错误
func NewRangeError(format string, args ...interface{}) *Error {
	return NewErrorWithName("RangeError", fmt.Sprintf(format, args...))
}

// NewReferenceError 创建引用错误
func NewReferenceError(format string, args ...interface{}) *Error {
	return NewErrorWithName("ReferenceError", fmt.Sprintf(format, args...))
}

// NewSuppressedError 创建 SuppressedError (ES2023 explicit resource
// management): 释放资源过程中又抛错、且此前已有挂起异常时的合成错误。
// 规范规定自有属性 error / suppressed 为非枚举数据属性。
func NewSuppressedError(err, suppressed Value) *Error {
	e := &Error{Message: "An error was suppressed during disposal.", Name: "SuppressedError"}
	if err == nil {
		err = UndefinedSingleton
	}
	if suppressed == nil {
		suppressed = UndefinedSingleton
	}
	e.DefineOwn("error", BuiltinProperty(err))
	e.DefineOwn("suppressed", BuiltinProperty(suppressed))
	e.DefineOwn("message", BuiltinProperty(NewString(e.Message)))
	return e
}
