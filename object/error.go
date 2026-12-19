package object

import (
	"fmt"
	"sync"
)

// errorCtors 记录各错误类型的构造函数 (Error/TypeError/ReferenceError/...)。
// stdlib 初始化时注册; Error 实例的 constructor 属性从这里取 ——
// 保证 err.constructor === ReferenceError 这类同一性比较成立,
// test262 的 assert.throws 依赖它。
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

// ErrorProtoOf 按错误实例的 Name 解析对应 NativeError 的 %X.prototype%
// (B1 rwjnvX: 此前 *Error 在原型链上恒挂 %Error.prototype%, 只靠
// constructor/name 属性伪装出 instanceof —— Object.getPrototypeOf(reason)
// === TypeError.prototype 一族全部失配, Promise 聚合族以 TypeError 拒绝的
// 33 条簇即此根因)。查找走 errorCtors 注册表取构造器的 "prototype" 属性,
// 与 attachPrototype 的装配点单一同源; 未注册的类型返回 nil (调用方回落
// 原行为), 不改变引擎既有形态。
func ErrorProtoOf(e *Error) Value {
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

// Error 表示 JavaScript 的错误对象。
type Error struct {
	Message string
	Name    string // "Error", "TypeError", "RangeError" 等
	// Properties 存储附加属性。
	// 用于 AggregateError.errors 等标准错误子类型的额外字段 ——
	// 过去 SetProperty 是空实现，导致这些属性写入后被静默丢弃。
	Properties map[string]Value
	// Original 记录该包装错误对应的原始 JS 抛值 (如回调里 `throw obj`
	// 的 obj)。非 nil 时 VM 应抛 Original 而非本 Error —— 用户抛出的
	// 非 Error 值 (Test262Error 实例、字符串等) 经内建方法中转时,
	// instanceof / catch 语义必须看到原始值。
	Original Value
	// ForceThrow 标记: 即便返回该 Error 的内建函数带 ReturnIsValue
	// (返回值按普通值处理, 如 Function.prototype.apply), 这个 Error 仍是
	// 抛出信号 —— 供 apply 把「取实参时桥上报的异常」上抛给 VM。
	ForceThrow bool
}

func (e *Error) Type() ObjectType { return ERROR_OBJ }
func (e *Error) Inspect() string {
	if e.Name == "" {
		return "Error: " + e.Message
	}
	return e.Name + ": " + e.Message
}

func (e *Error) IsTruthy() bool { return true }

func (e *Error) GetProperty(name string) (Value, bool) {
	// 用户覆写优先 (err.name = "x" / err.message = "y"):
	// 规范里 name/message 是实例自有的可写数据属性, 原型上的只是缺省值。
	// 此前硬编码返回总是优先, 覆写被吞 —— toString() 等按属性读取的
	// 内建随之拿到旧值 (test262 15.11.4.4-* 一族)。
	if e.Properties != nil {
		if v, ok := e.Properties[name]; ok {
			return v, true
		}
	}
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
		// 错误构造函数 (规范 19.5.3.2): 同一注册实例, === 可比。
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
		// 规范 Error.prototype.toString: name/message 按属性读取 (含实例
		// 覆写), message 为 undefined 时省略 ": msg" 段。与 stdlib 装配的
		// Error.prototype.toString 同语义 (object 包不能 import stdlib,
		// 故在此内联一份)。
		return &BuiltinFunction{
			Name: "toString",
			Fn: func(args ...Value) Value {
				name := "Error"
				if n, ok := e.GetProperty("name"); ok && n != UndefinedSingleton && n != nil {
					if _, isSym := n.(*Symbol); isSym {
						return NewTypeError("Cannot convert a Symbol value to a string")
					}
					name = ToString(n)
				}
				msgV, msgOK := e.GetProperty("message")
				if msgV == UndefinedSingleton || msgV == nil || !msgOK {
					return NewString(name)
				}
				if _, isSym := msgV.(*Symbol); isSym {
					return NewTypeError("Cannot convert a Symbol value to a string")
				}
				msg := ToString(msgV)
				if name == "" {
					return NewString(msg)
				}
				if msg == "" {
					return NewString(name)
				}
				return NewString(name + ": " + msg)
			},
		}, true
	}
	if e.Properties != nil {
		if v, ok := e.Properties[name]; ok {
			return v, true
		}
	}
	return nil, false
}

// SetProperty 写入附加属性 (如 AggregateError.errors)。
// 内置的 name/message/stack 由 GetProperty 优先返回，不受影响。
func (e *Error) SetProperty(name string, val Value) {
	if e.Properties == nil {
		e.Properties = make(map[string]Value)
	}
	e.Properties[name] = val
}

// NewError 创建普通错误
func NewError(msg string) *Error {
	return &Error{Message: msg, Name: "Error"}
}

// NewErrorWithName 创建带类型名的错误
func NewErrorWithName(name, msg string) *Error {
	return &Error{Message: msg, Name: name}
}

// NewTypeError 创建类型错误
func NewTypeError(format string, args ...interface{}) *Error {
	return &Error{Message: fmt.Sprintf(format, args...), Name: "TypeError"}
}

// NewRangeError 创建范围错误
func NewRangeError(format string, args ...interface{}) *Error {
	return &Error{Message: fmt.Sprintf(format, args...), Name: "RangeError"}
}

// NewReferenceError 创建引用错误
func NewReferenceError(format string, args ...interface{}) *Error {
	return &Error{Message: fmt.Sprintf(format, args...), Name: "ReferenceError"}
}

// NewSuppressedError 创建 SuppressedError (ES2023 explicit resource
// management): 释放资源过程中又抛错、且此前已有挂起异常时的合成错误。
// 规范 sec-SuppressedError 规定自有属性 error (后发生的) 与 suppressed
// (被压制的原异常); 二者均非可枚举。
func NewSuppressedError(err, suppressed Value) *Error {
	e := &Error{Message: "An error was suppressed during disposal.", Name: "SuppressedError"}
	e.SetProperty("error", err)
	e.SetProperty("suppressed", suppressed)
	return e
}
