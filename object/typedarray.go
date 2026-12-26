package object

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// 本文件实现 ES2015+ TypedArray 家族的最小完整核心:
// ArrayBuffer (字节缓冲), 十种 TypedArray 视图, DataView。
//
// 布局模型: TypedArray 持有底层 buffer (*ArrayBuffer) + byteOffset +
// 元素数 length。所有索引访问按元素宽度读写。
//
// 与 V8 的差异 (简化):
//   - 无 SharedArrayBuffer / Atomics
//   - instanceof 与原型链为简化模型 (共享一个 TAProto 概念, 按构造器名区分)

// ===== 类型元数据 =====

// TAKind 描述一种 TypedArray 的元素编码。
type TAKind struct {
	Name      string // "Uint8Array" 等
	ElemSize  int    // 字节宽度
	Float     bool   // 浮点
	BigInt    bool   // 64 位整型 (BigInt 视图)
	Signed    bool
	Clamped   bool // Uint8ClampedArray
	ByteOrder bool // 多字节类型按小端读写 (DataView 默认, TypedArray 用平台序=小端)
}

var taKinds = []TAKind{
	{"Int8Array", 1, false, false, true, false, false},
	{"Uint8Array", 1, false, false, false, false, false},
	{"Uint8ClampedArray", 1, false, false, false, true, false},
	{"Int16Array", 2, false, false, true, false, false},
	{"Uint16Array", 2, false, false, false, false, false},
	{"Int32Array", 4, false, false, true, false, false},
	{"Uint32Array", 4, false, false, false, false, false},
	{"Float32Array", 4, true, false, false, false, false},
	{"Float64Array", 8, true, false, false, false, false},
	{"BigInt64Array", 8, false, true, true, false, false},
	{"BigUint64Array", 8, false, true, false, false, false},
}

// LookupTAKind 按构造器名查找元素编码。
func LookupTAKind(name string) (TAKind, bool) {
	for _, k := range taKinds {
		if k.Name == name {
			return k, true
		}
	}
	return TAKind{}, false
}

// ===== ArrayBuffer =====

type ArrayBuffer struct {
	Data   []byte
	Detach bool
	// MaxByteLength 为 resizable ArrayBuffer (ES2024) 的容量上限;
	// -1 表示非 resizable。Detach 后仍保留该值 (resizable 访问器据此
	// 判定, 规范里 resizable 只看是否存在 [[ArrayBufferMaxByteLength]])。
	MaxByteLength int
	// Immutable 为 ES2026 immutable ArrayBuffer (transferToImmutable /
	// sliceToImmutable 的结果): 分离操作 (transfer 系列) 与一切写入
	// (TypedArray 元素写 / DataView set / resize) 必须抛 TypeError。
	Immutable bool
	// Shared 标记该 buffer 由 SharedArrayBuffer 构造 (Gox 单线程下与
	// ArrayBuffer 同构, 但规范 Wait/Notify 要求 SharedArrayBuffer)。
	Shared bool
	// Proto 是实例级 [[Prototype]] 覆盖 (GetPrototypeFromConstructor /
	// 跨 realm 构造)。nil 时回退包级/realm 注册的默认原型。
	Proto Value
	// PropDescs / propOrder / NonExtensible 实现 OwnPropertyStore
	// (user 赋值 ab.constructor = speciesConstructor 等需要落库)。
	PropDescs     map[string]PropertyDescriptor
	propOrder     []string
	NonExtensible bool
}

func (b *ArrayBuffer) Type() ObjectType { return OBJECT_OBJ }
func (b *ArrayBuffer) Inspect() string {
	return fmt.Sprintf("ArrayBuffer(%d)", len(b.Data))
}
func (b *ArrayBuffer) IsTruthy() bool { return true }
func NewArrayBuffer(n int) *ArrayBuffer {
	return &ArrayBuffer{Data: make([]byte, n), MaxByteLength: -1}
}

// NewSharedArrayBuffer 创建 SharedArrayBuffer 的后备 buffer。Gox 单线程下
// 与 ArrayBuffer 同构, 仅以 Shared 标记区分, 供 Atomics.wait/notify 的
// ValidateSharedIntegerTypedArray 校验。
func NewSharedArrayBuffer(n int) *ArrayBuffer {
	return &ArrayBuffer{Data: make([]byte, n), MaxByteLength: -1, Shared: true}
}

// NewResizableArrayBuffer 创建 resizable ArrayBuffer (初始 n 字节, 上限 max 字节)。
func NewResizableArrayBuffer(n, max int) *ArrayBuffer {
	return &ArrayBuffer{Data: make([]byte, n), MaxByteLength: max}
}

// Resize 实现 ArrayBuffer.prototype.resize (ES2024):
// 顺序: 内部槽/immutable 检查 (先于读 newLength) → ToIntegerOrInfinity
// (可触发用户代码) → detached 检查 → 上下界 → 扩容/缩容。
func (b *ArrayBuffer) Resize(lenArg Value) Value {
	if b.Immutable {
		return NewTypeError("ArrayBuffer.prototype.resize: buffer is immutable")
	}
	if b.MaxByteLength < 0 {
		return NewTypeError("ArrayBuffer.prototype.resize: buffer is not resizable")
	}
	f, errv := ToIntegerOrInfinity(lenArg)
	if errv != nil {
		return errv
	}
	if b.Detach {
		return NewTypeError("ArrayBuffer.prototype.resize: buffer is detached")
	}
	if math.IsNaN(f) {
		f = 0
	}
	if f < 0 || f > float64(b.MaxByteLength) || math.IsInf(f, 0) {
		return NewRangeError("ArrayBuffer.prototype.resize: invalid new length")
	}
	n := int(f)
	if n <= len(b.Data) {
		b.Data = b.Data[:n]
	} else {
		nd := make([]byte, n)
		copy(nd, b.Data)
		b.Data = nd
	}
	return UndefinedSingleton
}

// DetachNow 分离缓冲区 (test262 $262.detachArrayBuffer 的宿主实现)。
// 分离后 Data 置空、Detach 置真; MaxByteLength 保留 (resizable 访问器
// 只看是否 resizable, 规范要求 detached resizable buffer 仍报 true)。
func (b *ArrayBuffer) DetachNow() {
	b.Detach = true
	b.Data = nil
}

// MaxArrayBufferAllocBytes 是分配上限 (超过即 RangeError, 等价规范
// CreateByteDataBlock 的实现限制; 必须先检查再 make 避免 Go panic/OOM)。
const MaxArrayBufferAllocBytes = 1 << 30

// Transfer 实现 ArrayBuffer.prototype.transfer / transferToFixedLength /
// transferToImmutable 的公共核心 (ArrayBufferCopyAndDetach):
//   - 先 ToIndex(newLength) (undefined 表示沿用当前长度), 再检查
//     detached / immutable (test262 this-is-immutable-arraybuffer 依赖);
//   - fixed=true 结果固定长度; fixed=false 且源 resizable 时结果保持
//     resizable 且 maxByteLength 不变 (无论是否传入 newLength);
//   - immutable=true 结果不可变且固定长度;
//   - 超分配上限抛 RangeError; 成功返回新 buffer 并分离旧 buffer。
func (b *ArrayBuffer) Transfer(newLenArg Value, fixed, immutable bool) (*ArrayBuffer, Value) {
	newByteLen := len(b.Data)
	if !isUndef(newLenArg) {
		idx, errv := dvToIndex(newLenArg)
		if errv != nil {
			return nil, errv
		}
		newByteLen = int(idx)
	}
	if b.Detach {
		return nil, NewTypeError("ArrayBuffer.prototype.transfer: buffer is detached")
	}
	if b.Immutable {
		return nil, NewTypeError("ArrayBuffer.prototype.transfer: buffer is not detachable")
	}
	if math.IsNaN(float64(newByteLen)) || newByteLen < 0 || newByteLen > MaxArrayBufferAllocBytes {
		return nil, NewRangeError("ArrayBuffer.prototype.transfer: invalid length")
	}
	resizable := !fixed && !immutable && b.MaxByteLength >= 0
	maxLen := -1
	if resizable {
		maxLen = b.MaxByteLength
		if newByteLen > maxLen {
			return nil, NewRangeError("ArrayBuffer.prototype.transfer: new length exceeds maxByteLength")
		}
	}
	var nb *ArrayBuffer
	if resizable {
		nb = &ArrayBuffer{Data: make([]byte, newByteLen), MaxByteLength: maxLen}
	} else {
		nb = &ArrayBuffer{Data: make([]byte, newByteLen), MaxByteLength: -1}
	}
	if immutable {
		nb.Immutable = true
	}
	n := len(b.Data)
	if n > newByteLen {
		n = newByteLen
	}
	copy(nb.Data[:n], b.Data[:n])
	nb.Proto = GetArrayBufferProto()
	b.DetachNow()
	return nb, nil
}

// strictEquals 实现 Strict Equality Comparison (7.2.15) 中
// %TypedArray%.prototype.indexOf / lastIndexOf 需要的元素比较语义:
// 仅同类型原始值相等 (Number 的 NaN 永不相等; -0 === +0);
// 字符串/布尔/null/undefined 等非数值类型不参与 ToNumber 强转。
func strictEquals(a, b Value) bool {
	if a == nil {
		a = UndefinedSingleton
	}
	if b == nil {
		b = UndefinedSingleton
	}
	switch x := a.(type) {
	case *Number:
		y, ok := b.(*Number)
		if !ok {
			return false
		}
		if math.IsNaN(x.Value) || math.IsNaN(y.Value) {
			return false
		}
		return x.Value == y.Value
	case *BigInt:
		y, ok := b.(*BigInt)
		if !ok {
			return false
		}
		return x.Value.Cmp(y.Value) == 0
	case *String:
		y, ok := b.(*String)
		return ok && x.Value == y.Value
	case *Boolean:
		y, ok := b.(*Boolean)
		return ok && x.Value == y.Value
	case *Symbol:
		y, ok := b.(*Symbol)
		return ok && x == y
	}
	// undefined/null/对象: 引用相等 (原始单例比较即引用)。
	return a == b
}

// sameValueZero 实现 SameValueZero (7.2.11) 语义 (%TypedArray%.prototype.includes):
// 与 strictEquals 的唯一差异是 Number 的 NaN 被视为与 NaN 相等。
func taSameValueZero(a, b Value) bool {
	if a == nil {
		a = UndefinedSingleton
	}
	if b == nil {
		b = UndefinedSingleton
	}
	if x, ok := a.(*Number); ok {
		y, ok := b.(*Number)
		if !ok {
			return false
		}
		if math.IsNaN(x.Value) && math.IsNaN(y.Value) {
			return true
		}
		return x.Value == y.Value
	}
	return strictEquals(a, b)
}

// elementEquals 判定 searchElement 与视图元素 e 是否 SameValueZero
// (保留旧签名; 新代码直接调用 sameValueZero / strictEquals)。
func (t *TypedArray) elementEquals(search Value, e Value) bool {
	return taSameValueZero(search, e)
}

func clampByteIndex(v float64, n int) int {
	if math.IsNaN(v) {
		return 0
	}
	i := int(v)
	if i < 0 {
		i += n
	}
	if i < 0 {
		return 0
	}
	if i > n {
		return n
	}
	return i
}

// toF64Value 宽松转数字 (ArrayBuffer/TypedArray 索引计算用)。
func toF64Value(v Value) float64 {
	switch t := v.(type) {
	case *Number:
		return t.Value
	case *Boolean:
		if t.Value {
			return 1
		}
		return 0
	case *String:
		return ParseJSNumber(t.Value)
	case *Null:
		return 0
	}
	return math.NaN()
}

// toF64E 是带 ToNumber 语义的版本: 对象先调 valueOf 再调 toString,
// 用户回调抛出异常时透传 —— test262 的 return-abrupt 系列依赖该可观测行为。
// Symbol 按规范抛 TypeError。
//
// 异常判定必须走回调桥 (TakeCallbackErrorValue), 而非"返回值是否为 *Error":
// CallFunction 遇到 JS throw 时返回 undefined (错误经 callbackError 传递),
// 早期只认 *Error 返回值的写法漏判了所有用户回调抛错。
// err 非 nil 时调用方必须立即返回该错误值。
func toF64E(v Value) (float64, Value) {
	return toNumberFull(v)
}

// ===== TypedArray =====

// toBigIntE 是带 ToBigInt 语义的版本 (对象先 valueOf 再 toString),
// 供 with/fill 等需要显式先转换值的方法使用。返回的 Value 是 *BigInt。
// 用户回调抛出/转换失败时返回该错误值。
func toBigIntE(v Value) (Value, Value) {
	switch t := v.(type) {
	case *BigInt:
		return t, nil
	case *Number:
		// 规范 ToBigInt(Number) 一律抛 TypeError (BigInt Conversions 表);
		// 此前按"整数就收"实现, 导致 BigInt 视图 `ta[0] = 1` 不抛错
		// (TypedArrayConstructors/internals/Set/BigInt/number-tobigint)。
		return nil, NewTypeError("Cannot convert a Number value to a BigInt")
	case *Boolean:
		if t.Value {
			return NewBigInt(big.NewInt(1)), nil
		}
		return NewBigInt(big.NewInt(0)), nil
	case *String:
		bi, ok := ParseBigIntString(t.Value)
		if !ok {
			return nil, NewSyntaxError(fmt.Sprintf("Cannot convert %s to a BigInt", t.Inspect()))
		}
		return NewBigInt(bi), nil
	case *Symbol:
		return nil, NewTypeError("Cannot convert a Symbol value to a BigInt")
	}
	if v == nil || v == UndefinedSingleton || v == NullSingleton {
		return nil, NewTypeError("Cannot convert %s to a BigInt", v.Inspect())
	}
	// 对象: ToPrimitive(v, number) (@@toPrimitive 优先, 其次 valueOf → toString),
	// 结果必须是原始值且能按 ToBigInt 转换; 回调桥异常原样传播。
	prim, errv := toPrimitiveNumber(v)
	if errv != nil {
		return nil, errv
	}
	return toBigIntE(prim)
}

type TypedArray struct {
	Kind       TAKind
	Buffer     *ArrayBuffer
	ByteOffset int
	Length     int // 元素个数; -1 = length-tracking (跟随 buffer 当前字节长)
	// SymbolProperties 存储以 Symbol 为键的自有属性 (键为 Symbol 唯一 ID)。
	// 与 *Array 同构: 让 `ta[Symbol.iterator] = fn` 这类覆盖能落地,
	// 迭代协议解析 (resolveSymbolIterator) 才看得到。
	SymbolProperties map[uint64]PropertyDescriptor
	symbolKeyOrder   []*Symbol
	// Props 存普通字符串键自有属性 (如用户赋值的 constructor),
	// 支撑 Symbol.species 派生构造语义 (sample.constructor = {...})。
	Props map[string]Value
	// PropDescs 存 Object.defineProperty 定义的字符串键描述符 (TypedArray
	// 本身不是 OwnPropertyStore 的旧实现, defineProperty 落到这里之前一律
	// 静默 no-op)。故该字段同时承担符号以外的定义属性落地。
	PropDescs map[string]PropertyDescriptor
	propOrder []string
	// ProtoOverride 是派生类实例 (class MyU8 extends Uint8Array) 的
	// [[Prototype]] 覆盖: super() 返回的 exotic 实例本该挂派生类原型
	// (MyU8.prototype), 而非同类型注册表里的 Uint8Array.prototype。
	// nil 表示走注册表按类型名解析的默认原型。
	ProtoOverride Value
	// NonExtensible 表示 [[Extensible]] 为 false (Object.preventExtensions /
	// seal / freeze 落点), 与 *Array.NonExtensible 同构。
	NonExtensible bool
	mu            sync.Mutex
}

// CanonicalNumericIndexString 导出规范数值索引字符串判定 (供 stdlib/vm 的
// Reflect/Object 与 VM 索引通道复用同一判据)。
func CanonicalNumericIndexString(name string) (float64, bool) {
	return canonicalNumericIndex(name)
}

func (t *TypedArray) Type() ObjectType { return OBJECT_OBJ }

// arrLength 返回当前生效的元素个数:
//   - length-tracking 视图 (Length == -1) 跟随 buffer 当前字节长;
//   - 定长视图若 buffer 缩到视图范围之外, 整体视为越界, 长度按 0 计
//     (ES2024 resizable ArrayBuffer 语义)。
func (t *TypedArray) arrLength() int {
	if t.Buffer == nil || t.Buffer.Detach {
		return 0
	}
	avail := len(t.Buffer.Data) - t.ByteOffset
	if avail <= 0 {
		return 0
	}
	if t.Length < 0 {
		return avail / t.Kind.ElemSize
	}
	if t.Length*t.Kind.ElemSize > avail {
		return 0
	}
	return t.Length
}

// ArrLength 导出 arrLength (stdlib 用)。
func (t *TypedArray) ArrLength() int { return t.arrLength() }

// OutOfBounds 报告视图当前是否越界 (ES2024 ValidateTypedArray 的
// [[IsOutOfBounds]] 语义): buffer 分离, 或定长视图的字节范围超出
// buffer 当前字节长 (resizable buffer 缩容导致)。越界视图上调用
// 原型方法必须抛 TypeError。
// TypedArrayOutOfBounds 构造越界视图上 "必须抛 TypeError" 的错误值。
// 供无法直接返回 error 的接口 (如 HasOwn 返回 bool) 经 panic 抛出,
// VM 的 panic 恢复路径会把它转成 JS 异常。
func TypedArrayOutOfBounds(method string) *Error {
	return NewTypeError("TypedArray.prototype.%s: typed array is out of bounds", method)
}

func (t *TypedArray) OutOfBounds() bool {
	if t.Buffer == nil || t.Buffer.Detach {
		return true
	}
	avail := len(t.Buffer.Data) - t.ByteOffset
	if t.Length < 0 {
		// length-tracking 视图: byteOffset 超出当前字节长即越界。
		return avail < 0
	}
	return avail < 0 || t.Length*t.Kind.ElemSize > avail
}

func (t *TypedArray) Inspect() string {
	n := t.arrLength()
	parts := make([]string, 0, n)
	for i := 0; i < n && i < 8; i++ {
		parts = append(parts, ToString(t.getElement(i)))
	}
	if n > 8 {
		parts = append(parts, "...")
	}
	return fmt.Sprintf("%s(%d) [%s]", t.Kind.Name, n, strings.Join(parts, ", "))
}
func (t *TypedArray) IsTruthy() bool { return true }
func (t *TypedArray) SetProperty(name string, val Value) {
	// 数字索引写经 vm 索引路径; length 等固定属性只读 (实例不落键,
	// 避免遮蔽 %TypedArray%.prototype 上的同名访问器)。
	switch name {
	case "length", "byteLength", "byteOffset", "buffer", "BYTES_PER_ELEMENT":
		return
	}
	_ = t.SetOwn(name, val)
}

// SetOwn 实现 Integer-Indexed exotic [[Set]] (10.7.8.5) 并返回布尔结果:
//   - 规范数值索引键: IsValidIntegerIndex → IntegerIndexedElementSet (越界/
//     -0/非整数静默忽略), 恒返回 true (绝不落普通属性存储);
//   - 其余键: OrdinarySet 自有分支 —— 自有访问器调 setter / 不可写数据属性
//     返回 false / 可扩展时新建 (internals/Set key-is-not-canonical-index /
//     key-is-not-numeric-index 家族)。
func (t *TypedArray) SetOwn(name string, val Value) bool {
	ok, errv := t.SetOwnE(name, val)
	if errv != nil {
		panic(errv)
	}
	return ok
}

// SetOwnE 是 SetOwn 的显式错误版本: 第二个返回值为非 nil 表示元素转换
// / 访问器 setter 抛出的异常值, 调用方必须立即作为 JS 异常传播。VM 与
// Reflect.set 走本方法 (此前 SetOwn 直接 panic, 逃出 VM 成为 "VM panic")。
func (t *TypedArray) SetOwnE(name string, val Value) (bool, Value) {
	if f, ok := canonicalNumericIndex(name); ok {
		// ES2026 immutable ArrayBuffer: 规范 [[Set]] 对规范数值索引键在
		// 转换值之前直接返回 false (不调用 valueOf/toString)。
		if t.Buffer != nil && t.Buffer.Immutable {
			return false, nil
		}
		if errv := t.SetElementAt(f, val); errv != nil {
			return false, errv
		}
		return true, nil
	}
	if t.PropDescs != nil {
		if d, ok := t.PropDescs[name]; ok && !d.Deleted {
			if acc, isAcc := d.Value.(*Accessor); isAcc {
				if acc.Setter == nil || !IsCallable(acc.Setter) {
					return false, nil
				}
				CallFunction(acc.Setter, t, val)
				if ev := TakeThrownValue(); ev != UndefinedSingleton {
					return false, ev
				}
				return true, nil
			}
			if !d.Writable {
				return false, nil
			}
			d.Value = val
			t.PropDescs[name] = d
			if t.Props != nil {
				if _, ok2 := t.Props[name]; ok2 {
					t.Props[name] = val
				}
			}
			return true, nil
		}
	}
	if _, ok := t.Props[name]; ok {
		t.Props[name] = val
		return true, nil
	}
	if !t.IsExtensible() {
		return false, nil
	}
	if t.Props == nil {
		t.Props = make(map[string]Value)
	}
	if _, exists := t.Props[name]; !exists {
		t.propOrder = append(t.propOrder, name)
	}
	t.Props[name] = val
	return true, nil
}

// DeleteOwn 实现 Integer-Indexed exotic [[Delete]] (10.7.8.6):
// 规范数值索引键: 分离 buffer → true; IsValidIntegerIndex → false (元素
// configurable:false, delete 恒败); 越界/-0/非整数 → true。
// 其余键: OrdinaryDelete 自有描述符/属性, 恒 true (不存在的键也 true)。
func (t *TypedArray) DeleteOwn(name string) bool {
	if f, ok := canonicalNumericIndex(name); ok {
		if t.Buffer == nil || t.Buffer.Detach {
			return true
		}
		return !t.isValidIntegerIndex(f)
	}
	if t.PropDescs != nil {
		if d, ok := t.PropDescs[name]; ok && !d.Deleted {
			// OrdinaryDelete: 不可配置自有没有 delete 成功, [[Delete]] 返回
			// false 且属性保留 (internals/Delete key-is-not-*-index 的 strict/
			// non-strict 两态; 也是 propertyHelper.isConfigurable 删属性再查
			// 的落点 —— DefineOwnProperty key-is-symbol / non-extensible-
			// redefine-key 族由此通过)。
			if !d.Configurable {
				return false
			}
			d.Deleted = true
			t.PropDescs[name] = d
			if t.Props != nil {
				delete(t.Props, name)
			}
			return true
		}
	}
	if t.Props != nil {
		if _, ok := t.Props[name]; ok {
			delete(t.Props, name)
			return true
		}
	}
	return true
}

// HasProperty 实现 Integer-Indexed exotic [[HasProperty]] (10.7.8.2):
// 规范数值索引键: 分分离 → false; IsValidIntegerIndex → true; 其余 false
// (**不做** OrdinaryHasProperty 回落 —— out-of-bounds 索引不得穿透到原型链,
// internals/HasProperty key-is-out-of-bounds / inherited-property 家族)。
// 其余键: 自有 (PropDescs / Props) → 原型链 [[HasProperty]] (父为 Proxy 时
// 经 has trap, abrupt-from-ordinary-has-parent-hasproperty 族)。
func (t *TypedArray) HasProperty(name string) bool {
	if f, ok := canonicalNumericIndex(name); ok {
		return t.isValidIntegerIndex(f)
	}
	if t.PropDescs != nil {
		if d, ok := t.PropDescs[name]; ok && !d.Deleted {
			return true
		}
	}
	if t.Props != nil {
		if _, ok := t.Props[name]; ok {
			return true
		}
	}
	for cur := t.GetProto(); cur != nil; {
		// 父链上的 [[HasProperty]]: Proxy 走 has trap (object 层), 其余类型
		// 若自带 HasProperty 方法直接复用。
		if hp, ok := cur.(interface{ HasProperty(string) bool }); ok {
			return hp.HasProperty(name)
		}
		if obj, ok := cur.(*Object); ok {
			if _, found := obj.Properties[name]; found {
				return true
			}
			cur = obj.Proto
			continue
		}
		if gp, ok := cur.(interface{ GetProto() Value }); ok {
			if _, found := cur.GetProperty(name); found {
				return true
			}
			cur = gp.GetProto()
			continue
		}
		break
	}
	return false
}

// canonicalNumericIndex 实现 CanonicalNumericIndexString (7.1.16) 的字符串键
// 判定: ToNumber(P) 后按 Number::toString 回写, 与 P 逐字符一致才算规范数值
// 索引。"-0" 特判返回 -0; "NaN"/"Infinity"/"-Infinity" 是规范数值索引 (非
// 整数, IsValidIntegerIndex 必为 false); "1.0"/"+1"/"01"/"0.0000001"/"1e21"
// 字面量形态不是 —— 这些键必须走 Ordinary* 普通属性语义。
func canonicalNumericIndex(name string) (float64, bool) {
	if name == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(name, 64)
	if err != nil {
		return 0, false
	}
	if name == "-0" {
		return math.Copysign(0, -1), true
	}
	// NumberToString 实现 JS Number::toString (含 NaN/±Infinity/指数记法)。
	return f, NumberToString(f) == name
}

// isValidIntegerIndex 实现 IsValidIntegerIndex (10.7.9): 分离 buffer → false;
// NaN/±Infinity/非整数/-0/负数/越界 → false。out-of-bounds 视图 arrLength
// 归零, 全部索引自然无效。
func (t *TypedArray) isValidIntegerIndex(f float64) bool {
	if t.Buffer == nil || t.Buffer.Detach {
		return false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return false
	}
	if f != math.Trunc(f) {
		return false
	}
	if f == 0 && math.Signbit(f) {
		return false
	}
	if f < 0 || f >= float64(t.arrLength()) {
		return false
	}
	return true
}

// IsValidIntegerIndex 导出 isValidIntegerIndex (供 vm 索引通道复用同一判据)。
func (t *TypedArray) IsValidIntegerIndex(f float64) bool {
	return t.isValidIntegerIndex(f)
}

// bytes 返回本视图当前生效的字节切片。
func (t *TypedArray) bytes() []byte {
	if t.Buffer == nil || t.Buffer.Detach {
		return nil
	}
	n := t.arrLength() * t.Kind.ElemSize
	return t.Buffer.Data[t.ByteOffset : t.ByteOffset+n]
}

// getElement 读第 i 个元素 (越界返回 undefined)。
func (t *TypedArray) getElement(i int) Value {
	if i < 0 || i >= t.arrLength() {
		return UndefinedSingleton
	}
	b := t.bytes()
	w := t.Kind.ElemSize
	off := i * w
	switch {
	case t.Kind.Float && w == 4:
		return NewNumber(float64(math.Float32frombits(binary.LittleEndian.Uint32(b[off:]))))
	case t.Kind.Float && w == 8:
		return NewNumber(math.Float64frombits(binary.LittleEndian.Uint64(b[off:])))
	case w == 1:
		if t.Kind.Signed {
			return NewInt(int64(int8(b[off])))
		}
		return NewInt(int64(b[off]))
	case w == 2:
		v := binary.LittleEndian.Uint16(b[off:])
		if t.Kind.Signed {
			return NewInt(int64(int16(v)))
		}
		return NewInt(int64(v))
	case w == 4:
		v := binary.LittleEndian.Uint32(b[off:])
		if t.Kind.Signed {
			return NewInt(int64(int32(v)))
		}
		return NewInt(int64(v))
	case w == 8:
		v := binary.LittleEndian.Uint64(b[off:])
		if t.Kind.BigInt {
			// BigInt 视图: 按元素的符号性回绕读出 BigInt64/BigUint64。
			if t.Kind.Signed {
				return NewBigIntInt64(int64(v))
			}
			return NewBigIntUint64(v)
		}
		if t.Kind.Signed {
			return NewNumber(float64(int64(v)))
		}
		return NewNumber(float64(v))
	}
	return UndefinedSingleton
}

// setElement 写第 i 个元素, 按 ToNumber 语义转换。
//
// BigInt 视图的转换可能抛错 (TypeError/RangeError); 此处以 panic(*Error)
// 抛出, 由 setElementE 捕获后转为返回值。绝大多数调用点不关心抛错
// (写非 BigInt 视图时永不抛), 故保留无返回值的便捷签名。
func (t *TypedArray) setElement(i int, val Value) {
	_ = t.setElementE(i, val)
}

// setElementE 是 setElement 的显式错误版本。写入 BigInt 视图且值无法转为
// BigInt 时返回该 *Error (调用方须立即透传), 成功返回 nil。
func (t *TypedArray) setElementE(i int, val Value) (err Value) {
	return t.SetElementAt(float64(i), val)
}

// SetElementAt 实现 IntegerIndexedElementSet 的完整规范顺序:
//   - 先按内容类型做 ? ToBigInt(value) / ? ToNumber(value) (用户 valueOf/
//     @@toPrimitive 可抛错, 也可能在转换期间 resize/detach buffer);
//   - 转换成功后再校验 IsValidIntegerIndex (越界/分离/-0/非整数静默忽略);
//   - immutable buffer 抛 TypeError。
//
// 返回 nil 表示成功 (含"转换成功但越界不写")。
func (t *TypedArray) SetElementAt(f float64, val Value) Value {
	if t.Kind.BigInt {
		bv, convErr := toBigIntE(val)
		if convErr != nil {
			return convErr
		}
		if !t.isValidIntegerIndex(f) {
			return nil
		}
		if t.Buffer != nil && t.Buffer.Immutable {
			return NewTypeError("Cannot write to an immutable ArrayBuffer")
		}
		bi, _ := bv.(*BigInt)
		if bi == nil {
			return NewTypeError("Cannot convert value to a BigInt")
		}
		b := t.bytes()
		off := int(f) * t.Kind.ElemSize
		binary.LittleEndian.PutUint64(b[off:], bigIntToBits(bi, t.Kind.Signed))
		return nil
	}
	num, convErr := toNumberFull(val)
	if convErr != nil {
		return convErr
	}
	if !t.isValidIntegerIndex(f) {
		return nil
	}
	if t.Buffer != nil && t.Buffer.Immutable {
		return NewTypeError("Cannot write to an immutable ArrayBuffer")
	}
	b := t.bytes()
	w := t.Kind.ElemSize
	off := int(f) * w
	switch {
	case t.Kind.Float && w == 4:
		binary.LittleEndian.PutUint32(b[off:], math.Float32bits(float32(num)))
	case t.Kind.Float && w == 8:
		binary.LittleEndian.PutUint64(b[off:], math.Float64bits(num))
	case w == 1:
		b[off] = clampInt8(num, t.Kind.Signed, t.Kind.Clamped)
	case w == 2:
		binary.LittleEndian.PutUint16(b[off:], uint16(clampInt(num, 16, t.Kind.Signed)))
	case w == 4:
		binary.LittleEndian.PutUint32(b[off:], uint32(clampInt(num, 32, t.Kind.Signed)))
	case w == 8:
		binary.LittleEndian.PutUint64(b[off:], uint64(int64(num)))
	}
	return nil
}

// bigIntElementBits 把一个值按 BigInt 视图的元素语义编码为 64 位:
//   - BigInt 原值直接取模 2^64 (无符号) 或按补码回绕 (有符号);
//   - Number 按 ToBigInt (须为整数值, 否则抛 RangeError);
//   - String 按 StringToBigInt (空串/全空白 → 0n; 非法 → SyntaxError);
//   - Boolean → 1n / 0n;
//   - 其余类型 (null/undefined/object/Symbol) 抛 TypeError。
//
// 出错时调用方需感知 (set 系列要能中止并抛错), 故这里 panic 一个
// *Error 由 setElementE 捕获; 无错路径零开销。
func bigIntElementBits(v Value, signed bool) uint64 {
	bv, errv := toBigIntE(v)
	if errv != nil {
		panic(errv)
	}
	bi, _ := bv.(*BigInt)
	if bi == nil {
		panic(NewTypeError("Cannot convert value to a BigInt"))
	}
	return bigIntToBits(bi, signed)
}

// bigIntToBits 把 BigInt 回绕到 64 位。
func bigIntToBits(b *BigInt, signed bool) uint64 {
	m := new(big.Int).Mod(b.Value, big64Modulus)
	if m.Sign() < 0 {
		m.Add(m, big64Modulus)
	}
	u := m.Uint64()
	if !signed {
		return u
	}
	// 有符号: 读回时按 int64 解释 (补码)
	return u
}

var big64Modulus = new(big.Int).Lsh(big.NewInt(1), 64)

// bigIntFromFloat 把整数值 float64 转 BigInt。float64 超过 2^53 时已丢精度,
// 但规范 ToBigInt(Number) 也按 Number 的值 (而非十进制字面量) 解释, 故与之一致。
func bigIntFromFloat(f float64) *BigInt {
	bi, _ := new(big.Float).SetFloat64(f).Int(nil)
	return NewBigInt(bi)
}

func toNumberValue(v Value) float64 {
	switch t := v.(type) {
	case *Number:
		return t.Value
	case *Boolean:
		if t.Value {
			return 1
		}
		return 0
	case *String:
		var f float64
		_, err := fmt.Sscanf(strings.TrimSpace(t.Value), "%g", &f)
		if err != nil {
			return math.NaN()
		}
		return f
	case *Null:
		return 0
	}
	if v == UndefinedSingleton {
		return math.NaN()
	}
	return math.NaN()
}

// clampInt 按规范把数值转换为固定位宽整数:
// 有符号/无符号均按模 2^bits 回绕 (two's complement), 仅 NaN 归零。
// 截断式 clamp 只用于 Uint8ClampedArray (见 clampInt8)。
func clampInt(v float64, bits int, signed bool) int64 {
	if math.IsNaN(v) {
		return 0
	}
	raw := int64(v)
	mask := (int64(1) << bits) - 1
	wrapped := raw & mask
	if signed && wrapped&(int64(1)<<(bits-1)) != 0 {
		// 符号位为 1: 扩展为负数
		wrapped -= int64(1) << bits
	}
	return wrapped
}

func clampInt8(v float64, signed, clamped bool) byte {
	if clamped {
		// Uint8ClampedArray: ToUint8Clamp —— NaN→0, 区间 [0,255],
		// 半值取偶 (round half to even: 0.5→0, 1.5→2, 2.5→2)。
		if math.IsNaN(v) || v <= 0 {
			return 0
		}
		if v >= 255 {
			return 255
		}
		f := math.Floor(v)
		frac := v - f
		if frac > 0.5 {
			return byte(f + 1)
		}
		if frac < 0.5 {
			return byte(f)
		}
		if int64(f)%2 != 0 {
			return byte(f + 1)
		}
		return byte(f)
	}
	return byte(clampInt(v, 8, signed))
}

func clampI(v, min, max int64) int64 {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func (t *TypedArray) GetProperty(name string) (Value, bool) {
	// 规范数值索引键 (CanonicalNumericIndexString 非 undefined): 走
	// IntegerIndexedElementGet —— 分离 buffer / 无效索引 (-0 / 1.5 /
	// "Infinity" / 越界) 一律 undefined, **绝不**回落原型链查找
	// (internals/Get key-is-not-integer / key-is-out-of-bounds /
	// detached-buffer 家族)。
	if f, ok := canonicalNumericIndex(name); ok {
		if t.isValidIntegerIndex(f) {
			return t.getElement(int(f)), true
		}
		return UndefinedSingleton, true
	}
	// defineProperty 定义的描述符优先 (访问器调 getter)。
	if t.PropDescs != nil {
		if d, ok := t.PropDescs[name]; ok && !d.Deleted {
			if acc, isAcc := d.Value.(*Accessor); isAcc {
				if acc.Getter == nil || !IsCallable(acc.Getter) {
					return UndefinedSingleton, true
				}
				r := CallFunction(acc.Getter, t)
				if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
					return ev, true
				}
				if r == nil {
					return UndefinedSingleton, true
				}
				return r, true
			}
			if d.Value == nil {
				return UndefinedSingleton, true
			}
			return d.Value, true
		}
	}
	// 用户自有属性 (constructor 等)
	if t.Props != nil {
		if v, ok := t.Props[name]; ok {
			return v, true
		}
	}
	// 固定属性
	switch name {
	case "length":
		return NewInt(int64(t.arrLength())), true
	case "byteLength":
		return NewInt(int64(t.arrLength() * t.Kind.ElemSize)), true
	case "byteOffset":
		// 规范 get %TypedArray%.prototype.byteOffset: [[IsOutOfBounds]] 为真
		// 时返回 0 (resizable 缩容/分离后)。
		if t.OutOfBounds() {
			return NewInt(0), true
		}
		return NewInt(int64(t.ByteOffset)), true
	case "buffer":
		if t.Buffer == nil {
			return UndefinedSingleton, true
		}
		return t.Buffer, true
	case "BYTES_PER_ELEMENT":
		return NewInt(int64(t.Kind.ElemSize)), true
	}
	// 方法: 先查原型链 (从 GetProto 起, 派生类实例的 ProtoOverride 优先),
	// 再走内建分派。派生类原型 (MyU8.prototype) 上若有 constructor 等自有
	// 属性, 必须在这里命中 —— 否则会穿透到底层类型原型。
	if v, found := t.lookupPrototypeChain(name); found {
		return v, true
	}
	if v, ok := t.callMethod(name); ok && v != nil {
		return v, true
	}
	// 未知键返回 (undefined, false): 之前返回 (nil, false) 会把 nil Value
	// 漏进 VM 读取通道 (internals/Get key-is-not-canonical-index 的
	// "_isSameValue operation threw" 即由此而来)。
	return UndefinedSingleton, false
}

// lookupPrototypeChain 沿 [[Prototype]] 链查找字符串自有属性 (不调用元素的
// getter), 命中返回 (值, true)。起点是 GetProto() —— 派生类实例为
// ProtoOverride (MyU8.prototype), 普通实例为同类型原型对象。
func (t *TypedArray) lookupPrototypeChain(name string) (Value, bool) {
	for cur := t.GetProto(); cur != nil; {
		if obj, ok := cur.(*Object); ok {
			if v, found := obj.GetProperty(name); found {
				return v, true
			}
			cur = obj.Proto
			continue
		}
		if gp, ok := cur.(interface{ GetProto() Value }); ok {
			if v, found := cur.GetProperty(name); found {
				return v, true
			}
			cur = gp.GetProto()
			continue
		}
		break
	}
	return nil, false
}

// newTypedArrayIterator 实现 CreateArrayIterator(O, kind) 对 TypedArray 的实时
// 读取语义 (ES2024 23.2.3.32/33/34): 规范每次 next() 都重新取 O.length 并
// Get(O, ToString(index)), 而不是在迭代器创建时把元素拍成静态快照。因此
// for-of 遍历期间对底层 buffer 的原地写入、以及 resizable/length-tracking
// 视图的长度变化都必须立即反映在后续迭代值上。
// kind: 0 = values / [@@iterator], 1 = keys, 2 = entries。
func (t *TypedArray) newTypedArrayIterator(kind int) *JSIterator {
	i := 0
	it := &JSIterator{Name: "Array"}
	it.NextFn = func() (Value, bool) {
		// ArrayIterator.prototype.next 对 TypedArray 目标每次步进都重新
		// witness: 定长视图缩容后越界 (含 offset 越界) → TypeError; length
		// tracking 视图缩容只表现为长度变小。
		if t.OutOfBounds() {
			it.PendingErr = NewTypeError("TypedArray iterator is out of bounds")
			return UndefinedSingleton, true
		}
		if i >= t.arrLength() {
			return UndefinedSingleton, true
		}
		idx := i
		i++
		switch kind {
		case 1:
			return NewInt(int64(idx)), false
		case 2:
			return NewArray([]Value{NewInt(int64(idx)), t.getElement(idx)}), false
		default:
			return t.getElement(idx), false
		}
	}
	return it
}

// callMethod 分派 TypedArray 的内建方法。
func (t *TypedArray) callMethod(name string) (Value, bool) {
	// 需要回调的通用算法共享一个形态: 捕获起始长度 (规范在入口读
	// [[ArrayLength]]), 迭代时逐点检查边界 (resizable buffer 缩容后
	// 越界索引读为 undefined 但仍回调)。
	iterMethod := func(mName string, fn func(ta *TypedArray, args []Value) Value) (Value, bool) {
		return NewBuiltinMethod(mName, func(this Value, margs ...Value) Value {
			ta, ok := this.(*TypedArray)
			if !ok {
				return NewTypeError("TypedArray.prototype.%s: receiver must be a TypedArray", mName)
			}
			if ta.OutOfBounds() {
				return NewTypeError("TypedArray.prototype.%s: typed array is out of bounds", mName)
			}
			return fn(ta, margs)
		}), true
	}
	// rawIterMethod 仅做接收者内部槽检查, 不做入口 IsTypedArrayOutOfBounds:
	// 用于 set/subarray —— 这两个方法规范上先做参数强转与 buffer 分离/OOB
	// 检查, 而不是在读取 [[ArrayLength]] 之前就抛 TypeError。
	rawIterMethod := func(mName string, fn func(ta *TypedArray, args []Value) Value) (Value, bool) {
		return NewBuiltinMethod(mName, func(this Value, margs ...Value) Value {
			ta, ok := this.(*TypedArray)
			if !ok {
				return NewTypeError("TypedArray.prototype.%s: receiver must be a TypedArray", mName)
			}
			return fn(ta, margs)
		}), true
	}
	switch name {
	case NewSymbol("Symbol.iterator").Inspect():
		return NewBuiltinMethod("[Symbol.iterator]", func(this Value, args ...Value) Value {
			ta, ok := this.(*TypedArray)
			if !ok {
				return NewTypeError("TypedArray.prototype[Symbol.iterator]: receiver must be a TypedArray")
			}
			if ta.OutOfBounds() {
				return NewTypeError("TypedArray.prototype[Symbol.iterator]: typed array is out of bounds")
			}
			return ta.newTypedArrayIterator(0)
		}), true
	case "values":
		return iterMethod("values", func(ta *TypedArray, args []Value) Value {
			return ta.newTypedArrayIterator(0)
		})
	case "keys":
		return iterMethod("keys", func(ta *TypedArray, args []Value) Value {
			return ta.newTypedArrayIterator(1)
		})
	case "entries":
		return iterMethod("entries", func(ta *TypedArray, args []Value) Value {
			return ta.newTypedArrayIterator(2)
		})
	case "set":
		return rawIterMethod("set", func(ta *TypedArray, sargs []Value) Value {
			// 规范 sec-%typedarray%.prototype.set 步骤 5: immutable buffer
			// 在 ToIntegerOrInfinity(offset) / 读取 source 之前抛 TypeError。
			if ta.Buffer != nil && ta.Buffer.Immutable {
				return NewTypeError("TypedArray.prototype.set: buffer is immutable")
			}
			// 1. offset = ToIntegerOrInfinity(offset) (缺省/undefined → 0)。
			offset := 0
			if len(sargs) > 1 {
				f, err := toF64E(sargs[1])
				if err != nil {
					return err
				}
				offset = toIntegerOrInfinity(f)
			}
			if offset < 0 {
				return NewRangeError("TypedArray.prototype.set: offset is negative")
			}
			// 2. 参数强转之后再检查目标 buffer 分离 / 越界 ——
			// offset 的 valueOf 里 detach 时必须抛 TypeError 且 valueOf 只调一次。
			if ta.Buffer == nil || ta.Buffer.Detach {
				return NewTypeError("TypedArray.prototype.set: target buffer is detached")
			}
			if ta.OutOfBounds() {
				return NewTypeError("TypedArray.prototype.set: target typed array is out of bounds")
			}
			targetLength := ta.arrLength()

			var srcArg Value = UndefinedSingleton
			if len(sargs) > 0 && sargs[0] != nil {
				srcArg = sargs[0]
			}
			if srcArg == UndefinedSingleton || srcArg == NullSingleton {
				return NewTypeError("TypedArray.prototype.set: source is null or undefined")
			}

			// 3. 源为 TypedArray: SetTypedArrayFromTypedArray。
			if src, ok := srcArg.(*TypedArray); ok {
				if src.OutOfBounds() {
					return NewTypeError("TypedArray.prototype.set: source typed array is detached or out of bounds")
				}
				// 跨 BigInt/非 BigInt 视图互拷是 TypeError。
				if src.Kind.BigInt != ta.Kind.BigInt {
					return NewTypeError("TypedArray.prototype.set: cannot mix BigInt and non-BigInt views")
				}
				srcLength := src.arrLength()
				if offset > targetLength-srcLength {
					return NewRangeError("TypedArray.prototype.set: source is too large")
				}
				// 同 buffer 重叠拷贝: 规范先把源元素读进临时列表再写。
				tmp := make([]Value, srcLength)
				for i := 0; i < srcLength; i++ {
					tmp[i] = src.getElement(i)
				}
				for i := 0; i < srcLength; i++ {
					if err := ta.setElementE(offset+i, tmp[i]); err != nil {
						return err
					}
				}
				return UndefinedSingleton
			}

			// 4. array-like 源: ToObject + LengthOfArrayLike + 逐索引 Get。
			// 注意不得按通用 Iterable 读取: 字符串按 UTF-16 索引字符取,
			// 数字/布尔/Symbol/BigInt 原始值包装后 length 为 undefined → 0。
			lv, gerr := getObjPropWithErr(srcArg, "length")
			if gerr != nil {
				return gerr
			}
			nf, lerr := toF64E(lv)
			if lerr != nil {
				return lerr
			}
			n := lengthOfArrayLikeFromFloat(nf)
			if n > int64(targetLength-offset) {
				return NewRangeError("TypedArray.prototype.set: source is too large")
			}
			for k := int64(0); k < n; k++ {
				var v Value
				if str, ok := srcArg.(*String); ok {
					if ch, ok2 := CharAtUTF16(str.Value, int(k)); ok2 {
						v = NewString(ch)
					} else {
						v = UndefinedSingleton
					}
				} else {
					var perr Value
					v, perr = getObjPropWithErr(srcArg, strconv.FormatInt(k, 10))
					if perr != nil {
						return perr
					}
				}
				if err := ta.setElementE(offset+int(k), v); err != nil {
					return err
				}
			}
			return UndefinedSingleton
		})
	case "subarray":
		return rawIterMethod("subarray", func(ta *TypedArray, sargs []Value) Value {
			// 规范 ES2024 sec-%typedarray%.prototype.subarray:
			//  - 入口不做 ValidateTypedArray: 先 MakeTypedArrayWithBufferWitnessRecord
			//    取 srcLength (若入口已越界则为 0), 然后再做参数 ToIntegerOrInfinity;
			//  - begin/end 的夹取与 newLength 都以初始 srcLength 计算;
			//  - 末尾 View 构造 (默认路径) 按源视图当时是否 length-tracking
			//    (O.[[ArrayLength]] is auto) 决定是否只传 buffer/byteOffset。
			srcLength := 0
			if !ta.OutOfBounds() {
				srcLength = ta.arrLength()
			}
			beginF, err := toF64E(argOr(sargs, 0))
			if err != nil {
				return err
			}
			endProvided := len(sargs) > 1 && !isUndef(sargs[1])
			endF := math.Inf(1)
			if endProvided {
				e, err := toF64E(sargs[1])
				if err != nil {
					return err
				}
				endF = e
			}
			beginIndex := relIndexOrInf(beginF, srcLength)
			endIndex := relIndexOrInf(endF, srcLength)
			newLength := endIndex - beginIndex
			if newLength < 0 {
				newLength = 0
			}
			// 规范步骤 15: 仅当 O.[[ArrayLength]] is auto (length-tracking 视图)
			// 且 end 未提供时, 新视图也是 length-tracking。
			// 注意: 本引擎对固定 buffer 的 new TA(buffer) 也用 Length=-1 表示
			// (arrLength 按剩余字节算, 行为等价); 规范的 [[ArrayLength]] is auto
			// 仅对应 resizable buffer, 故须同时判 MaxByteLength>=0。
			tracking := ta.Length < 0 && ta.Buffer != nil && ta.Buffer.MaxByteLength >= 0 && !endProvided
			beginByteOffset := ta.ByteOffset + beginIndex*ta.Kind.ElemSize
			var args []Value
			if tracking {
				args = []Value{ta.Buffer, NewInt(int64(beginByteOffset))}
			} else {
				args = []Value{ta.Buffer, NewInt(int64(beginByteOffset)), NewInt(int64(newLength))}
			}
			v, threw := ta.SpeciesConstructT(args, func() Value {
				// 默认构造路径等价 new TypedArray(buffer, byteOffset[, length]):
				// detached → TypeError; 字节范围超出 buffer (resizable 缩容后)
				// → RangeError (构造器的范围校验语义, 而非 Validate 的 TypeError)。
				if ta.Buffer == nil || ta.Buffer.Detach {
					return NewTypeError("TypedArray.prototype.subarray: buffer is detached")
				}
				bufLen := len(ta.Buffer.Data)
				if beginByteOffset < 0 || beginByteOffset > bufLen {
					return NewRangeError("TypedArray.prototype.subarray: invalid begin offset")
				}
				if tracking {
					return &TypedArray{
						Kind:       ta.Kind,
						Buffer:     ta.Buffer,
						ByteOffset: beginByteOffset,
						Length:     -1,
					}
				}
				if newLength > (bufLen-beginByteOffset)/ta.Kind.ElemSize {
					return NewRangeError("TypedArray.prototype.subarray: invalid length")
				}
				return &TypedArray{
					Kind:       ta.Kind,
					Buffer:     ta.Buffer,
					ByteOffset: beginByteOffset,
					Length:     newLength,
				}
			})
			if threw {
				return v
			}
			return v
		})
	case "slice":
		return iterMethod("slice", func(ta *TypedArray, sargs []Value) Value {
			// 规范 ES2024 sec-%typedarray%.prototype.slice:
			//   1. ValidateTypedArray (iterMethod 入口已完成) → srcArrayLength 捕获;
			//   2. relativeStart/End = ToIntegerOrInfinity(...); 以初始长度夹取;
			//   3. count = max(final - start, 0);
			//   4. A = TypedArraySpeciesCreate(O, « 𝔽(count) »);
			//   5. count > 0: 重新 witness —— detached/OOB → TypeError,
			//      endIndex = min(endIndex, 当前 TypedArrayLength), 再拷贝。
			srcLength := ta.arrLength()
			startF, err := toF64E(argOr(sargs, 0))
			if err != nil {
				return err
			}
			endF := math.Inf(1)
			if len(sargs) > 1 && !isUndef(sargs[1]) {
				e, err := toF64E(sargs[1])
				if err != nil {
					return err
				}
				endF = e
			}
			start := relIndexOrInf(startF, srcLength)
			end := relIndexOrInf(endF, srcLength)
			n := end - start
			if n < 0 {
				n = 0
			}
			outV, threw := ta.SpeciesCreateT(n)
			if threw {
				return outV
			}
			// TypedArrayCreate 校验: 自定义 species 构造器必须返回 TypedArray,
			// 否则 TypeError (slice/speciesctor-get-species-custom-ctor-length-throws)。
			out, ok := outV.(*TypedArray)
			if !ok {
				return NewTypeError("TypedArray.prototype.slice: species constructor did not return a TypedArray")
			}
			if n > 0 {
				if ta.Buffer == nil || ta.Buffer.Detach {
					return NewTypeError("TypedArray.prototype.slice: buffer is detached")
				}
				if ta.OutOfBounds() {
					return NewTypeError("TypedArray.prototype.slice: typed array is out of bounds")
				}
				curLen := ta.arrLength()
				endCopy := end
				if endCopy > curLen {
					endCopy = curLen
				}
				copyN := endCopy - start
				if copyN < 0 {
					copyN = 0
				}
				for i := 0; i < copyN; i++ {
					if err := out.setElementE(i, ta.getElement(start+i)); err != nil {
						return err
					}
				}
			}
			return out
		})
	case "join":
		return iterMethod("join", func(ta *TypedArray, sargs []Value) Value {
			// 规范 sec-%typedarray%.prototype.join: len 在 ToString(separator)
			// 之前捕获; separator 转换可能 detach/缩容 buffer —— 之后仍迭代 len
			// 次, 越界索引读为 undefined → 空串。
			length := ta.arrLength()
			sep := ","
			if len(sargs) > 0 && !isUndef(sargs[0]) {
				s := sargs[0]
				// 规范 ToString(separator): Symbol 抛 TypeError。
				if _, isSym := s.(*Symbol); isSym {
					return NewTypeError("Cannot convert a Symbol value to a string")
				}
				sep = ToString(s)
			}
			return NewString(ta.joinWith(sep, length))
		})
	case "indexOf":
		return iterMethod("indexOf", func(ta *TypedArray, sargs []Value) Value {
			arg := argOr(sargs, 0)
			n := ta.arrLength()
			// 规范: length 为 0 时在 ToIntegerOrInfinity(fromIndex) 之前就返回 ——
			// 因而空视图不会触发 fromIndex 的 valueOf (可能抛错)。
			if n == 0 {
				return NewInt(-1)
			}
			from, err := fromIndexArg(sargs, 1, n)
			if err != nil {
				return err
			}
			for i := from; i < n; i++ {
				// indexOf/lastIndexOf 走 HasProperty+Strict Equality: 分离或缩容后
				// 索引属性不存在 (HasProperty=false), 该点直接跳过 —— 因此这里
				// 必须先做当前边界判定, 不能只看捕获的 n。
				if i >= ta.arrLength() {
					continue
				}
				if strictEquals(arg, ta.getElement(i)) {
					return NewInt(int64(i))
				}
			}
			return NewInt(-1)
		})
	case "lastIndexOf":
		return iterMethod("lastIndexOf", func(ta *TypedArray, sargs []Value) Value {
			arg := argOr(sargs, 0)
			n := ta.arrLength()
			if n == 0 {
				return NewInt(-1)
			}
			from := n - 1
			// 显式传入 undefined 也要走 ToIntegerOrInfinity → 0
			// (只有缺参才用默认 len-1; lastIndexOf/tointeger-fromindex)。
			if len(sargs) > 1 {
				fv, err := toF64E(sargs[1])
				if err != nil {
					return err
				}
				// ToIntegerOrInfinity: -Inf 回绕后 <0 → 不循环; +Inf 保持 MaxInt。
				if math.IsInf(fv, 1) {
					from = n - 1
				} else if math.IsInf(fv, -1) {
					from = -1
				} else {
					f := toIntegerOrInfinity(fv)
					if f < 0 {
						from = n + f
					} else if f < from {
						from = f
					}
				}
			}
			for i := from; i >= 0; i-- {
				if i >= ta.arrLength() {
					continue
				}
				if strictEquals(arg, ta.getElement(i)) {
					return NewInt(int64(i))
				}
			}
			return NewInt(-1)
		})
	case "includes":
		return iterMethod("includes", func(ta *TypedArray, sargs []Value) Value {
			arg := argOr(sargs, 0)
			n := ta.arrLength()
			if n == 0 {
				return FalseSingleton
			}
			from, err := fromIndexArg(sargs, 1, n)
			if err != nil {
				return err
			}
			for i := from; i < n; i++ {
				// Get(O, ToString(i)) 对越界/分离索引返回 undefined,
				// 故 SameValueZero(undefined, undefined) 为真
				// (BigInt 视图同语义: 不能再限定 search 必须是 BigInt)。
				if taSameValueZero(arg, ta.getElement(i)) {
					return TrueSingleton
				}
			}
			return FalseSingleton
		})
	case "hasOwnProperty":
		// 规范 sec-typedarray-hasownproperty: ValidateTypedArray 只对
		// 整数索引键做 [[IsOutOfBounds]] 检查 —— 越界视图上查索引抛
		// TypeError, 查 "byteLength" / 自定义键仍正常返回, 故不能用
		// 一律前置校验的 iterMethod。
		return NewBuiltinMethod("hasOwnProperty", func(this Value, sargs ...Value) Value {
			ta, ok := this.(*TypedArray)
			if !ok {
				return NewTypeError("TypedArray.prototype.hasOwnProperty: receiver must be a TypedArray")
			}
			if len(sargs) == 0 {
				return FalseSingleton
			}
			if sym, ok := sargs[0].(*Symbol); ok {
				_, found := ta.GetSymbolPropertyDescriptor(sym)
				return NewBoolean(found)
			}
			name := ToString(sargs[0])
			if n, ok := nameIndex(name); ok {
				if ta.OutOfBounds() {
					return TypedArrayOutOfBounds("hasOwnProperty")
				}
				return NewBoolean(n < ta.arrLength())
			}
			switch name {
			case "length", "byteLength", "byteOffset", "buffer", "BYTES_PER_ELEMENT":
				return TrueSingleton
			}
			return FalseSingleton
		}), true
	case "at":
		return iterMethod("at", func(ta *TypedArray, sargs []Value) Value {
			n := ta.arrLength()
			f, err := toF64E(argOr(sargs, 0))
			if err != nil {
				return err
			}
			i := toIntegerOrInfinity(f)
			if i < 0 {
				i += n
			}
			if i < 0 || i >= n {
				return UndefinedSingleton
			}
			return ta.getElement(i)
		})
	case "fill":
		return iterMethod("fill", func(ta *TypedArray, sargs []Value) Value {
			// ValidateTypedArray(..., ~write~): immutable buffer 在任何参数
			// 转换之前就抛 TypeError (fill/immutable-buffer 要求 valueOf 不被调用)。
			if ta.Buffer != nil && ta.Buffer.Immutable {
				return NewTypeError("TypedArray.prototype.fill: buffer is immutable")
			}
			// 规范 ES2024 sec-%typedarray%.prototype.fill:
			//  1. len = TypedArrayLength(taRecord) (参数转换前捕获);
			//  2. value = BigInt ? ToBigInt : ToNumber (先转换一次);
			//  3. start/end = ToIntegerOrInfinity, 缺省用 len 夹取;
			//  4. detached / 重新 witness OOB → TypeError;
			//  5. 逐点写 (越界索引静默跳过, 如 length-tracking 缩容后)。
			len0 := ta.arrLength()
			var v Value = UndefinedSingleton
			if len(sargs) > 0 {
				v = sargs[0]
			}
			var cv Value
			if ta.Kind.BigInt {
				bv, err := toBigIntE(v)
				if err != nil {
					return err
				}
				cv = bv
			} else {
				nf, err := toF64E(v)
				if err != nil {
					return err
				}
				cv = NewNumber(nf)
			}
			start, end, err := ta.rangeArgsWithLen(sargs[1:], len0)
			if err != nil {
				return err
			}
			if ta.Buffer == nil || ta.Buffer.Detach || ta.OutOfBounds() {
				return NewTypeError("TypedArray.prototype.fill: buffer is detached or out of bounds")
			}
			for i := start; i < end; i++ {
				if werr := ta.setElementE(i, cv); werr != nil {
					return werr
				}
			}
			return ta
		})
	case "copyWithin":
		return iterMethod("copyWithin", func(ta *TypedArray, sargs []Value) Value {
			// ValidateTypedArray(..., ~write~) 先于参数强制转换。
			if ta.Buffer != nil && ta.Buffer.Immutable {
				return NewTypeError("TypedArray.prototype.copyWithin: buffer is immutable")
			}
			n := ta.arrLength()
			rel := func(v float64) int {
				return relIndexOrInf(v, n)
			}
			tf, err := toF64E(argOr(sargs, 0))
			if err != nil {
				return err
			}
			target := rel(tf)
			ff, err := toF64E(argOr(sargs, 1))
			if err != nil {
				return err
			}
			from := rel(ff)
			final := n
			if len(sargs) > 2 && !isUndef(sargs[2]) {
				ef, err := toF64E(sargs[2])
				if err != nil {
					return err
				}
				final = rel(ef)
			}
			count := final - from
			if count > n-target {
				count = n - target
			}
			if count <= 0 {
				return ta
			}
			// count > 0: detached 或重新 witness 后 OOB → TypeError
			// (copyWithin/coerced-values-end-detached-prototype、
			// coerced-target-start-end-shrink)。
			if ta.Buffer == nil || ta.Buffer.Detach {
				return NewTypeError("TypedArray.prototype.copyWithin: buffer is detached")
			}
			if ta.OutOfBounds() {
				return NewTypeError("TypedArray.prototype.copyWithin: typed array is out of bounds")
			}
			// 按规范逐字节拷贝并保留 bit-level 编码; 每步用当前
			// TypedArrayLength 判断源/目标字节是否仍在界内 —— resizable 缩容后
			// 越界那一侧的字节直接跳过 (另外一侧保留旧值)。
			buf := ta.Buffer
			elemSize := ta.Kind.ElemSize
			fromByte := from * elemSize
			toByte := target * elemSize
			countBytes := count * elemSize
			dir := 1
			if fromByte < toByte && toByte < fromByte+countBytes {
				fromByte += countBytes - 1
				toByte += countBytes - 1
				dir = -1
			}
			for countBytes > 0 {
				if buf.Detach || ta.OutOfBounds() {
					return NewTypeError("TypedArray.prototype.copyWithin: buffer is detached or out of bounds")
				}
				lenBytes := ta.arrLength() * elemSize
				if fromByte < lenBytes && toByte < lenBytes {
					buf.Data[ta.ByteOffset+toByte] = buf.Data[ta.ByteOffset+fromByte]
				}
				fromByte += dir
				toByte += dir
				countBytes--
			}
			return ta
		})
	case "reverse":
		return iterMethod("reverse", func(ta *TypedArray, sargs []Value) Value {
			// ValidateTypedArray(..., ~write~): immutable buffer 抛 TypeError。
			if ta.Buffer != nil && ta.Buffer.Immutable {
				return NewTypeError("TypedArray.prototype.reverse: buffer is immutable")
			}
			n := ta.arrLength()
			for i := 0; i < n/2; i++ {
				a, b := ta.getElement(i), ta.getElement(n-1-i)
				ta.setElement(i, b)
				ta.setElement(n-1-i, a)
			}
			return ta
		})
	case "sort":
		return iterMethod("sort", func(ta *TypedArray, sargs []Value) Value {
			// ValidateTypedArray(..., ~write~): immutable buffer 抛 TypeError,
			// 且在读取元素/调用 comparator 之前 (sort/immutable-buffer)。
			if ta.Buffer != nil && ta.Buffer.Immutable {
				return NewTypeError("TypedArray.prototype.sort: buffer is immutable")
			}
			n := ta.arrLength()
			els := make([]Value, n)
			for i := 0; i < n; i++ {
				els[i] = ta.getElement(i)
			}
			// 无 comparefn: 规范按数值升序 (BigInt 视图用 BigInt 语义)。
			// 有 comparefn: 其返回值经 ToNumber 后 < 0 判序 —— 但 CompareTypedArray-
			// Elements 要求 comparefn 非 callable 时抛 TypeError (不得静默忽略)。
			var cmp func(a, b Value) bool
			if len(sargs) > 0 && !isUndef(sargs[0]) {
				if !IsCallable(sargs[0]) {
					return NewTypeError("TypedArray.prototype.sort: comparefn must be a function")
				}
				cmpFn := sargs[0]
				var cbErr Value
				cmp = func(a, b Value) bool {
					if cbErr != nil {
						return false
					}
					r := CallFunction(cmpFn, UndefinedSingleton, a, b)
					if ev := TakeThrownValue(); ev != UndefinedSingleton {
						cbErr = ev
						return false
					}
					// 规范 SortCompare: comparefn 返回值立即 ToNumber (对象需
					// 走 @@toPrimitive/valueOf); 抛错则中止排序。
					f, cerr := toNumberFull(r)
					if cerr != nil {
						cbErr = cerr
						return false
					}
					return f < 0
				}
				sort.SliceStable(els, func(i, j int) bool { return cmp(els[i], els[j]) })
				if cbErr != nil {
					return cbErr
				}
				for i := 0; i < n; i++ {
					ta.setElement(i, els[i])
				}
				return ta
			}
			cmp = func(a, b Value) bool { return typedArrayElemLess(a, b) }
			sort.SliceStable(els, func(i, j int) bool { return cmp(els[i], els[j]) })
			for i := 0; i < n; i++ {
				ta.setElement(i, els[i])
			}
			return ta
		})
	case "forEach":
		return iterMethod("forEach", func(ta *TypedArray, sargs []Value) Value {
			if len(sargs) == 0 || !IsCallable(sargs[0]) {
				return NewTypeError("TypedArray.prototype.forEach: callback must be a function")
			}
			n := ta.arrLength()
			for i := 0; i < n; i++ {
				if _, err := callTypedArrayCB(sargs[0], argOr(sargs, 1), ta.getElement(i), NewInt(int64(i)), ta); err != nil {
					return err
				}
			}
			return UndefinedSingleton
		})
	case "map":
		return iterMethod("map", func(ta *TypedArray, sargs []Value) Value {
			if len(sargs) == 0 || !IsCallable(sargs[0]) {
				return NewTypeError("TypedArray.prototype.map: callback must be a function")
			}
			n := ta.arrLength()
			outV, threw := ta.SpeciesCreateT(n)
			if threw {
				return outV
			}
			out, ok := outV.(*TypedArray)
			if !ok {
				return NewTypeError("TypedArray.prototype.map: species constructor did not return a TypedArray")
			}
			for i := 0; i < n; i++ {
				v, err := callTypedArrayCB(sargs[0], argOr(sargs, 1), ta.getElement(i), NewInt(int64(i)), ta)
				if err != nil {
					return err
				}
				if serr := out.setElementE(i, v); serr != nil {
					return serr
				}
			}
			return out
		})
	case "filter":
		return iterMethod("filter", func(ta *TypedArray, sargs []Value) Value {
			if len(sargs) == 0 || !IsCallable(sargs[0]) {
				return NewTypeError("TypedArray.prototype.filter: callback must be a function")
			}
			n := ta.arrLength()
			var kept []Value
			for i := 0; i < n; i++ {
				v := ta.getElement(i)
				r, err := callTypedArrayCB(sargs[0], argOr(sargs, 1), v, NewInt(int64(i)), ta)
				if err != nil {
					return err
				}
				if r.IsTruthy() {
					kept = append(kept, v)
				}
			}
			outV, threw := ta.SpeciesCreateT(len(kept))
			if threw {
				return outV
			}
			out, ok := outV.(*TypedArray)
			if !ok {
				return NewTypeError("TypedArray.prototype.filter: species constructor did not return a TypedArray")
			}
			for i, v := range kept {
				if serr := out.setElementE(i, v); serr != nil {
					return serr
				}
			}
			return out
		})
	case "every":
		return iterMethod("every", func(ta *TypedArray, sargs []Value) Value {
			if len(sargs) == 0 || !IsCallable(sargs[0]) {
				return NewTypeError("TypedArray.prototype.every: callback must be a function")
			}
			n := ta.arrLength()
			for i := 0; i < n; i++ {
				r, err := callTypedArrayCB(sargs[0], argOr(sargs, 1), ta.getElement(i), NewInt(int64(i)), ta)
				if err != nil {
					return err
				}
				if !r.IsTruthy() {
					return FalseSingleton
				}
			}
			return TrueSingleton
		})
	case "some":
		return iterMethod("some", func(ta *TypedArray, sargs []Value) Value {
			if len(sargs) == 0 || !IsCallable(sargs[0]) {
				return NewTypeError("TypedArray.prototype.some: callback must be a function")
			}
			n := ta.arrLength()
			for i := 0; i < n; i++ {
				r, err := callTypedArrayCB(sargs[0], argOr(sargs, 1), ta.getElement(i), NewInt(int64(i)), ta)
				if err != nil {
					return err
				}
				if r.IsTruthy() {
					return TrueSingleton
				}
			}
			return FalseSingleton
		})
	case "find", "findIndex", "findLast", "findLastIndex":
		return iterMethod(name, func(ta *TypedArray, sargs []Value) Value {
			if len(sargs) == 0 || !IsCallable(sargs[0]) {
				return NewTypeError("TypedArray.prototype.%s: callback must be a function", name)
			}
			n := ta.arrLength()
			backwards := name == "findLast" || name == "findLastIndex"
			for k := 0; k < n; k++ {
				i := k
				if backwards {
					i = n - 1 - k
				}
				v := ta.getElement(i)
				r, err := callTypedArrayCB(sargs[0], argOr(sargs, 1), v, NewInt(int64(i)), ta)
				if err != nil {
					return err
				}
				if r.IsTruthy() {
					if name == "findIndex" || name == "findLastIndex" {
						return NewInt(int64(i))
					}
					return v
				}
			}
			if name == "findIndex" || name == "findLastIndex" {
				return NewInt(-1)
			}
			return UndefinedSingleton
		})
	case "reduce", "reduceRight":
		return iterMethod(name, func(ta *TypedArray, sargs []Value) Value {
			if len(sargs) == 0 || !IsCallable(sargs[0]) {
				return NewTypeError("TypedArray.prototype.%s: callback must be a function", name)
			}
			n := ta.arrLength()
			if n == 0 && len(sargs) < 2 {
				return NewTypeError("TypedArray.prototype.%s: empty array with no initial value", name)
			}
			var acc Value
			i, step := 0, 1
			if name == "reduceRight" {
				i, step = n-1, -1
			}
			if len(sargs) > 1 {
				acc = sargs[1]
			} else {
				acc = ta.getElement(i)
				i += step
			}
			for ; i >= 0 && i < n; i += step {
				r, err := callTypedArrayCB(sargs[0], UndefinedSingleton, acc, ta.getElement(i), NewInt(int64(i)), ta)
				if err != nil {
					return err
				}
				acc = r
			}
			return acc
		})
	case "toString":
		// %TypedArray%.prototype.toString 复用 join 的默认分隔符语义
		// (规范 22.2.3.32: 实际调用 Array.prototype.toString 的算法)。
		return iterMethod("toString", func(ta *TypedArray, sargs []Value) Value {
			return NewString(ta.joinWith(",", ta.arrLength()))
		})
	case "toLocaleString":
		// 规范 22.2.3.28: 逐元素 ToString(Invoke(element, "toLocaleString")),
		// null/undefined 元素计空串。不能直接 ToString(element) —— 那样会
		// 绕过元素上被覆盖的 toLocaleString (BigInt/Number 原型均可被改)。
		return iterMethod("toLocaleString", func(ta *TypedArray, sargs []Value) Value {
			n := ta.arrLength()
			parts := make([]string, 0, n)
			for i := 0; i < n; i++ {
				e := ta.getElement(i)
				if e == nil || e == UndefinedSingleton || e == NullSingleton {
					parts = append(parts, "")
					continue
				}
				m, ok := e.GetProperty("toLocaleString")
				if !ok || !IsCallable(m) {
					parts = append(parts, ToString(e))
					continue
				}
				r := CallFunction(m, e)
				if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
					return ev
				}
				parts = append(parts, ToString(r))
			}
			return NewString(strings.Join(parts, ","))
		})
	case "toReversed":
		return iterMethod("toReversed", func(ta *TypedArray, sargs []Value) Value {
			n := ta.arrLength()
			out := NewTypedArray(ta.Kind, n)
			for i := 0; i < n; i++ {
				out.setElement(i, ta.getElement(n-1-i))
			}
			return out
		})
	case "toSorted":
		return iterMethod("toSorted", func(ta *TypedArray, sargs []Value) Value {
			n := ta.arrLength()
			els := make([]Value, n)
			for i := 0; i < n; i++ {
				els[i] = ta.getElement(i)
			}
			var cmp func(a, b Value) bool
			var cbErr Value
			if len(sargs) > 0 && !isUndef(sargs[0]) {
				if !IsCallable(sargs[0]) {
					return NewTypeError("TypedArray.prototype.toSorted: comparefn must be a function")
				}
				cmpFn := sargs[0]
				cmp = func(a, b Value) bool {
					if cbErr != nil {
						return false
					}
					r := CallFunction(cmpFn, UndefinedSingleton, a, b)
					if ev := TakeThrownValue(); ev != UndefinedSingleton {
						cbErr = ev
						return false
					}
					f, cerr := toNumberFull(r)
					if cerr != nil {
						cbErr = cerr
						return false
					}
					return f < 0
				}
			} else {
				cmp = func(a, b Value) bool { return typedArrayElemLess(a, b) }
			}
			sort.SliceStable(els, func(i, j int) bool { return cmp(els[i], els[j]) })
			if cbErr != nil {
				return cbErr
			}
			out := NewTypedArray(ta.Kind, n)
			for i := 0; i < n; i++ {
				out.setElement(i, els[i])
			}
			return out
		})
	case "with":
		return iterMethod("with", func(ta *TypedArray, sargs []Value) Value {
			// 规范 %TypedArray%.prototype.with:
			//  1. len = O.[[ArrayLength]] (先捕获)
			//  2. relativeIndex = ToIntegerOrInfinity(index)
			//  3. actualIndex = index>=0 ? rel : len+rel
			//  4. numericValue = BigInt 元素 ? ToBigInt(value) : ToNumber(value)  <-- 先转换
			//  5. IsValidIntegerIndex 校验 -> RangeError
			l := ta.arrLength()
			f, err := toF64E(argOr(sargs, 0))
			if err != nil {
				return err
			}
			i := toIntegerOrInfinity(f)
			actual := i
			if i < 0 {
				actual = l + i
			}
			// 值先做类型转换 (可能触发用户回调/resize), 再校验索引。
			val := argOr(sargs, 1)
			if ta.Kind.BigInt {
				bv, berr := toBigIntE(val)
				if berr != nil {
					return berr
				}
				val = bv
			} else {
				nf, nerr := toF64E(val)
				if nerr != nil {
					return nerr
				}
				val = NewNumber(nf)
			}
			if actual < 0 || actual >= ta.arrLength() {
				return NewRangeError("TypedArray.prototype.with: index out of range")
			}
			out := NewTypedArray(ta.Kind, l)
			for k := 0; k < l; k++ {
				// 复制阶段 Get(O, k) 在缩容/分离后为 undefined: 对 BigInt 视图
				// Set(out, k, undefined) 的 ToBigInt 抛 TypeError (必须传播, 不能
				// 像 setElement 那样静默丢弃)。
				if err := out.setElementE(k, ta.getElement(k)); err != nil {
					return err
				}
			}
			out.setElement(actual, val)
			return out
		})
	case "toBase64":
		// ES2026 Uint8Array.prototype.toBase64()
		return NewBuiltinMethod("toBase64", func(this Value, sargs ...Value) Value {
			ta, ok := this.(*TypedArray)
			if !ok || ta.Kind.Name != "Uint8Array" {
				return NewTypeError("toBase64: receiver must be a Uint8Array")
			}
			b := ta.bytes()
			return NewString(base64Encode(b))
		}), true
	}
	return nil, false
}

// toIntegerOrInfinity 实现规范 ToIntegerOrInfinity: NaN→0, ±Inf 保持符号,
// 其余向零截断。
func toIntegerOrInfinity(f float64) int {
	if math.IsNaN(f) {
		return 0
	}
	if math.IsInf(f, 0) {
		if f > 0 {
			return math.MaxInt
		}
		return math.MinInt
	}
	return int(math.Trunc(f))
}

// fromIndexArg 解析 indexOf/includes 的 fromIndex (负值按 length 回绕)。
// err 非 nil 表示 ToNumber 过程中用户回调抛错, 调用方直接透传。
// 规范 ToIntegerOrInfinity(undefined/缺参) = 0; NaN → 0 —— 但注意空视图
// (n==0) 时规范先返回, 不会调用到 fromIndex 的 valueOf, 调用方已各自处理。
func fromIndexArg(args []Value, i, n int) (int, Value) {
	f := 0.0
	if len(args) > i && !isUndef(args[i]) {
		v, err := toF64E(args[i])
		if err != nil {
			return 0, err
		}
		f = v
	}
	idx := toIntegerOrInfinity(f) // NaN→0, +Inf→MaxInt, -Inf→MinInt
	if idx < 0 {
		idx += n
		if idx < 0 {
			idx = 0
		}
	}
	if idx > n {
		idx = n
	}
	return idx, nil
}

// callTypedArrayCB 调用 TypedArray 迭代方法 (map/filter/forEach/…) 的用户回调,
// 并把回调抛出的异常透传出来。规范要求这些方法在回调抛出时立即中止并抛出 ——
// CallFunction 遇 JS throw 返回 undefined 且把错误塞进回调桥, 故必须显式取。
// 第二个返回值非 nil 表示回调抛出, 调用方须立即把它作为结果返回。
func callTypedArrayCB(fn Value, this Value, args ...Value) (Value, Value) {
	r := CallFunction(fn, this, args...)
	if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
		return nil, ev
	}
	return r, nil
}

func argOr(args []Value, i int) Value {
	if i < len(args) {
		return args[i]
	}
	return UndefinedSingleton
}

// getObjPropWithErr 以普通 [[Get]] 语义读取属性并把用户 getter/Proxy trap
// 抛出的异常从回调桥转出来 (第二返回值非 nil 表示应原样传播的异常值)。
// 缺失属性返回 undefined。
func getObjPropWithErr(obj Value, name string) (Value, Value) {
	if obj == nil {
		return UndefinedSingleton, nil
	}
	g, ok := obj.(interface {
		GetProperty(string) (Value, bool)
	})
	if !ok {
		return UndefinedSingleton, nil
	}
	v, found := g.GetProperty(name)
	if ev := TakeThrownValue(); ev != UndefinedSingleton {
		return nil, ev
	}
	if !found || v == nil {
		return UndefinedSingleton, nil
	}
	return v, nil
}

const maxSafeArrayLength = int64(9007199254740991)

// lengthOfArrayLikeFromFloat 把 ToNumber 后的 length 值按 ToLength 语义
// 归一到 [0, 2^53-1]。
func lengthOfArrayLikeFromFloat(f float64) int64 {
	if math.IsNaN(f) || f <= 0 {
		return 0
	}
	if math.IsInf(f, 1) || f >= float64(maxSafeArrayLength) {
		return maxSafeArrayLength
	}
	return int64(math.Trunc(f))
}

// rangeArgs 解析 slice/subarray/fill 的 (start, end)。
// err 非 nil 表示参数 ToNumber 过程中用户回调抛错, 调用方直接透传。
func (t *TypedArray) rangeArgsWithLen(args []Value, n int) (int, int, Value) {
	start, end := 0, n
	if len(args) > 0 && !isUndef(args[0]) {
		f, err := toF64E(args[0])
		if err != nil {
			return 0, 0, err
		}
		start = relIndexOrInf(f, n)
	}
	if len(args) > 1 && !isUndef(args[1]) {
		f, err := toF64E(args[1])
		if err != nil {
			return 0, 0, err
		}
		end = relIndexOrInf(f, n)
	}
	if end < start {
		end = start
	}
	return start, end, nil
}

// typedArrayElemLess 是 TypedArray sort 默认比较: 元素按数学值升序。
//
// BigInt 元素必须用 BigInt 语义比较: 转 float64 会丢 >2^53 的精度, 且
// BigInt 与 Number 在 Go 侧不可直接比 —— 故按类型分派。
func typedArrayElemLess(a, b Value) bool {
	// NaN 按规范视为比任何值都大: 两个 NaN 相等 (返回 false), NaN 排在末尾。
	aNaN, bNaN := false, false
	if an, ok := a.(*Number); ok && math.IsNaN(an.Value) {
		aNaN = true
	}
	if bn, ok := b.(*Number); ok && math.IsNaN(bn.Value) {
		bNaN = true
	}
	if aNaN || bNaN {
		return !aNaN && bNaN
	}
	ab, aBig := a.(*BigInt)
	bb, bBig := b.(*BigInt)
	if aBig && bBig {
		return ab.Value.Cmp(bb.Value) < 0
	}
	if aBig || bBig {
		// 混合不出现于同一 TypedArray, 但回调可改变元素类型; 退化到浮点。
		return typedArrayFloatLess(toNumberValue(a), toNumberValue(b))
	}
	return typedArrayFloatLess(toNumberValue(a), toNumberValue(b))
}

// typedArrayFloatLess 实现规范 TypedArray 数值排序比较: NaN 已在调用方处理,
// 浮点按数学值比较且 -0 严格小于 +0 (Go 的 < 把 ±0 视为相等)。
func typedArrayFloatLess(a, b float64) bool {
	if a == 0 && b == 0 {
		return math.Signbit(a) && !math.Signbit(b)
	}
	return a < b
}

// joinWith 以 sep 连接前 n 个元素 (join/toString 共用)。
//
// 逐元素走 ToString (而非 Inspect): BigInt 元素不带 "n" 后缀, null/undefined
// 计空串 —— 与 Array.prototype.join 语义一致。
func (t *TypedArray) joinWith(sep string, n int) string {
	if n <= 0 {
		return ""
	}
	parts := make([]string, 0, n)
	for i := 0; i < n; i++ {
		e := t.getElement(i)
		if e == nil || e == UndefinedSingleton || e == NullSingleton {
			parts = append(parts, "")
			continue
		}
		parts = append(parts, ToString(e))
	}
	return strings.Join(parts, sep)
}

// nameIndex 把属性名解析为非负整数索引。
func nameIndex(name string) (int, bool) {
	if name == "" || len(name) > 9 {
		return 0, false
	}
	n := 0
	for _, c := range name {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
		if n > 1<<28 {
			return 0, false
		}
	}
	// 前导零不是规范索引 (如 "01")
	if len(name) > 1 && name[0] == '0' {
		return 0, false
	}
	return n, true
}

// toArray 导出为普通数组 (迭代器适配用)。
func (t *TypedArray) ToArray() *Array {
	n := t.arrLength()
	els := make([]Value, n)
	for i := 0; i < n; i++ {
		els[i] = t.getElement(i)
	}
	return NewArray(els)
}

// base64Encode 标准字母表编码 (ES2026 toBase64)。
func base64Encode(b []byte) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var sb strings.Builder
	for i := 0; i < len(b); i += 3 {
		var chunk [3]byte
		n := copy(chunk[:], b[i:])
		v := uint32(chunk[0])<<16 | uint32(chunk[1])<<8 | uint32(chunk[2])
		sb.WriteByte(alphabet[(v>>18)&0x3F])
		sb.WriteByte(alphabet[(v>>12)&0x3F])
		if n > 1 {
			sb.WriteByte(alphabet[(v>>6)&0x3F])
		} else {
			sb.WriteByte('=')
		}
		if n > 2 {
			sb.WriteByte(alphabet[v&0x3F])
		} else {
			sb.WriteByte('=')
		}
	}
	return sb.String()
}

// base64Decode 标准字母表解码 (ES2026 fromBase64), 宽松处理空白。
func base64Decode(s string) ([]byte, bool) {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var rev [256]int
	for i := range rev {
		rev[i] = -1
	}
	for i := 0; i < len(alphabet); i++ {
		rev[alphabet[i]] = i
	}
	var out []byte
	var buf, bits int
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\r' || c == '\n' || c == ' ' || c == '\t' {
			continue
		}
		if c == '=' {
			break
		}
		v := rev[c]
		if v < 0 {
			return nil, false
		}
		buf = buf<<6 | v
		bits += 6
		if bits >= 8 {
			bits -= 8
			out = append(out, byte(buf>>bits))
		}
	}
	return out, true
}

func isUndef(v Value) bool { return v == nil || v == UndefinedSingleton }

// TAKindList 返回全部 TypedArray 类型元数据 (stdlib 注册用)。
func TAKindList() []TAKind { return taKinds }

// MustLookupTAKind 按名查找类型元数据, 不存在时 panic (仅内部静态使用)。
func MustLookupTAKind(name string) TAKind {
	k, ok := LookupTAKind(name)
	if !ok {
		panic("unknown TypedArray kind: " + name)
	}
	return k
}

// NewTypedArray 创建独立的长度为 n 的 TypedArray (自带 buffer)。
func NewTypedArray(kind TAKind, n int) *TypedArray {
	return &TypedArray{
		Kind:   kind,
		Buffer: NewArrayBuffer(n * kind.ElemSize),
		Length: n,
	}
}

// NewTypedArrayView 在已有 buffer 上创建视图。
func NewTypedArrayView(kind TAKind, buf *ArrayBuffer, byteOffset, length int) *TypedArray {
	return &TypedArray{
		Kind:       kind,
		Buffer:     buf,
		ByteOffset: byteOffset,
		Length:     length,
	}
}

// SpeciesCreate 实现 TypedArraySpeciesCreate (map/filter/slice/subarray 用)。
//
// 规范 (7.3.20 SpeciesConstructor):
//  1. C = ? Get(O, "constructor")          —— 走原型链, 访问器要被调用
//  2. C === undefined → 用本类型默认构造器
//  3. Type(C) !== Object → TypeError
//  4. S = ? Get(C, @@species)              —— 同样要调用访问器
//  5. S === null || S === undefined → 用本类型默认构造器
//  6. IsConstructor(S) 为假 → TypeError
//  7. 以 new S(n) 构造, 结果须是 TypedArray
//
// 关键修正: 旧实现读 t.Props["constructor"] 的**原始描述符**, 于是
// Object.defineProperty(sample, "constructor", {get(){...}}) 定义的自有
// 访问器从不被调用 (test262 speciesctor-get-ctor 断言 calls===1 直接暴露);
// @@species 也绕过了 Get, 读不到继承来的访问器。此处统一走 Get(O, key)。
// relIndexOrInf 实现 subarray/slice 的相对索引换算:
// NaN→0, +Inf→len, -Inf→0, 其余向零截断后按负数从末尾回绕, 并夹到 [0, len]。
func relIndexOrInf(f float64, n int) int {
	if math.IsNaN(f) {
		return 0
	}
	if math.IsInf(f, 1) {
		return n
	}
	if math.IsInf(f, -1) {
		return 0
	}
	i := int(math.Trunc(f))
	if i < 0 {
		i += n
	}
	if i < 0 {
		return 0
	}
	if i > n {
		return n
	}
	return i
}

// SpeciesCreateT 是 SpeciesConstruct 的带抛错标志版本: threw=true 表示
// species 解析/构造过程抛出了异常, 此时第一个返回值为该原始抛出值, 调用方
// 必须原样透传 (不得用 TypeError 覆盖 —— slice/map/filter 的
// speciesctor-get-species-abrupt 依赖 getter 抛出的自定义错误被原样传出)。
func (t *TypedArray) SpeciesCreateT(n int) (Value, bool) {
	return t.SpeciesConstructT([]Value{NewInt(int64(n))}, func() Value {
		return NewTypedArray(t.Kind, n)
	})
}

// SpeciesCreate 实现 TypedArraySpeciesCreate(O, « 𝔽(n) ») —— 单参数 (长度) 形态。
func (t *TypedArray) SpeciesCreate(n int) Value {
	v, _ := t.SpeciesCreateT(n)
	return v
}

// SpeciesConstruct 是 SpeciesConstructT 的忽略抛错标志版本。
func (t *TypedArray) SpeciesConstruct(args []Value, def func() Value) Value {
	v, _ := t.SpeciesConstructT(args, def)
	return v
}

// SpeciesConstructT 实现规范 TypedArraySpeciesCreate 的通用形态:
// 解析 SpeciesConstructor(O), 以其为构造器传入 args; 无自定义构造器时
// 回退 def() (默认同类型视图)。返回值 (v, threw): threw=true 时 v 是原始
// 抛出值。用户构造器的返回值不做 TypedArray 类型校验 (规范允许 species
// 构造器返回任意对象, subarray/slice 的
// speciesctor-get-species-custom-ctor-returns-another-instance 依赖这一点)。
func (t *TypedArray) SpeciesConstructT(args []Value, def func() Value) (Value, bool) {
	returnDef := func() (Value, bool) {
		r := def()
		if r == nil {
			r = UndefinedSingleton
		}
		if _, isErr := r.(*Error); isErr {
			return r, true
		}
		return r, false
	}
	ctor, threw := t.getSpecValueE("constructor")
	if threw {
		return ctor, true
	}
	if ctor == nil || ctor == UndefinedSingleton {
		return returnDef()
	}
	// 规范 7.3.20 步骤 3: Type(C) is not Object → TypeError。
	// 函数 (Closure/BuiltinFunction) 也是对象, 必须放行 —— 派生类构造器
	// 正是 Closure, 漏判会让 `class MyU8 extends Uint8Array` 实例的
	// super() 派生物种解析直接抛 TypeError。
	if !IsObjectValue(ctor) {
		return NewTypeError("TypedArray species constructor: constructor is not an object"), true
	}
	species := Value(UndefinedSingleton)
	if sym := GetGlobalSymbol("Symbol.species"); sym != nil {
		// 沿原型链查 @@species (Get(C, @@species)): 派生类构造器自身无该
		// 访问器时, 继承自基类构造器 (Uint8Array) 的 get 访问器应被调用,
		// 返回 C 本身。
		if desc, found := LookupSymbolPropertyDescriptorChain(ctor, sym); found {
			species = desc.Value
			if acc, isAcc := species.(*Accessor); isAcc {
				if acc.Getter == nil || !IsCallable(acc.Getter) {
					species = UndefinedSingleton
				} else {
					species = CallFunction(acc.Getter, ctor)
					if ev := TakeThrownValue(); ev != UndefinedSingleton {
						return ev, true
					}
					if species == nil {
						species = UndefinedSingleton
					}
				}
			}
		}
	}
	if species == nil || species == UndefinedSingleton || species == NullSingleton {
		return returnDef()
	}
	if !IsConstructor(species) {
		return NewTypeError("TypedArray species constructor is not a constructor"), true
	}
	// new S(...args): 走构造路径 (speciesctor 的 this 语义与 [[Construct]] 一致)。
	res := ConstructFunction(species, args...)
	if ev := TakeThrownValue(); ev != UndefinedSingleton {
		return ev, true
	}
	// TypedArrayCreate (22.2.4.6) 步骤 2: ValidateTypedArray(newTypedArray)
	// 要求 species 构造器返回带 [[TypedArrayName]] 内部槽且不越界的视图
	// (subarray/speciesctor-get-species-custom-ctor-throws 的 function(){} 必须抛)。
	out, isTA := res.(*TypedArray)
	if !isTA {
		return NewTypeError("TypedArrayCreate: species constructor did not return a TypedArray"), true
	}
	if out.OutOfBounds() {
		return NewTypeError("TypedArrayCreate: species constructor returned an out of bounds typed array"), true
	}
	// TypedArrayCreate 步骤 3 (规范 22.2.4.6): 单 Number 参数形态下,
	// 若新建视图是 TypedArray 且其 [[ArrayLength]] < 请求长度, 抛 TypeError。
	// map/filter/slice 都经此路径 (subarray 走双参数形态, 不适用该检查)。
	// 漏判会让 speciesctor-get-species-custom-ctor-length-throws 静默通过。
	if len(args) == 1 {
		// TypedArraySpeciesCreate 的 accessMode=write 形态 (map/filter/
		// slice): ValidateTypedArray(..., write) 要求结果底层 buffer 非
		// immutable (ES2026 immutable ArrayBuffer; subarray 走双参数
		// 读取形态, 不在此列)。
		if out.Buffer != nil && out.Buffer.Immutable {
			return NewTypeError("TypedArrayCreate: species constructor returned a typed array backed by an immutable buffer"), true
		}
		if reqN, ok := args[0].(*Number); ok && out.arrLength() < int(reqN.Value) {
			return NewTypeError("TypedArrayCreate: species constructor returned a typed array with insufficient length"), true
		}
	}
	return res, false
}

// getSpecValueE 以规范 Get 语义读取 TypedArray 实例的属性: 先自有属性
// (访问器需调用 getter), 再沿原型链查。第二个返回值 ok=true 表示 getter/
// Proxy 抛出异常, 此时第一个返回值为应原样传播的异常值 (不得当普通值继续
// 做 SpeciesConstructor 解析 —— map/speciesctor-get-ctor-abrupt 族)。
func (t *TypedArray) getSpecValueE(name string) (Value, bool) {
	callGetter := func(acc *Accessor) (Value, bool) {
		if acc.Getter == nil || !IsCallable(acc.Getter) {
			return UndefinedSingleton, false
		}
		r := CallFunction(acc.Getter, t)
		if ev := TakeThrownValue(); ev != UndefinedSingleton {
			return ev, true
		}
		if r == nil {
			r = UndefinedSingleton
		}
		return r, false
	}
	if t.PropDescs != nil {
		if d, ok := t.PropDescs[name]; ok && !d.Deleted {
			if acc, isAcc := d.Value.(*Accessor); isAcc {
				return callGetter(acc)
			}
			if d.Value == nil {
				return UndefinedSingleton, false
			}
			return d.Value, false
		}
	}
	if t.Props != nil {
		if v, ok := t.Props[name]; ok {
			if acc, isAcc := v.(*Accessor); isAcc {
				return callGetter(acc)
			}
			if v == nil {
				return UndefinedSingleton, false
			}
			return v, false
		}
	}
	// 原型链: 从 GetProto 起 (派生类实例为 ProtoOverride) 沿链查找,
	// 访问器由 GetProperty 调用 (以 t 为 receiver) 并从这里检查抛错。
	for cur := t.GetProto(); cur != nil; {
		var v Value
		var found bool
		if gr, ok := cur.(interface {
			GetPropertyWithReceiver(string, Value) (Value, bool)
		}); ok {
			v, found = gr.GetPropertyWithReceiver(name, t)
		} else {
			v, found = cur.GetProperty(name)
		}
		if ev := TakeThrownValue(); ev != UndefinedSingleton {
			return ev, true
		}
		if found {
			if acc, isAcc := v.(*Accessor); isAcc {
				return callGetter(acc)
			}
			if v == nil {
				v = UndefinedSingleton
			}
			return v, false
		}
		gp, ok := cur.(interface{ GetProto() Value })
		if !ok {
			break
		}
		cur = gp.GetProto()
	}
	return nil, false
}

// GetElement / SetElement 导出的元素读写 (stdlib 构造器用)。
// GetElement 读第 i 个元素 (越界返回 undefined)。
func (t *TypedArray) GetElement(i int) Value    { return t.getElement(i) }
func (t *TypedArray) SetElement(i int, v Value) { t.setElement(i, v) }

// SetElementValidated 按规范 [[Set]] 数字键语义写元素: f 是 CanonicalNumeric
// IndexString(number) 的结果本身; 先做 ToNumber/ToBigInt 转换 (用户回调
// 可抛错), 再校验 IsValidIntegerIndex (无效索引静默忽略, [[Set]] 返回 true)。
// 返回非 nil 表示转换/写入抛出的异常值, VM 须立即转入抛出流程。
func (t *TypedArray) SetElementValidated(f float64, v Value) Value {
	return t.SetElementAt(f, v)
}

// Base64Decode 导出 base64 解码 (Uint8Array.fromBase64 用)。
func Base64Decode(s string) ([]byte, bool) { return base64Decode(s) }

// NewSyntaxError 创建 SyntaxError 值。
func NewSyntaxError(msg string) *Error { return NewErrorWithName("SyntaxError", msg) }

// ===== DataView =====

// DataView 提供对 ArrayBuffer 字节级的读写视图。
type DataView struct {
	Buffer *ArrayBuffer
	Offset int
	Length int
	// proto 是实例级原型覆盖 (Reflect.construct / newTarget 指定的
	// prototype); nil 时回退 realm 的 %DataView.prototype%。
	proto Value
	// bag 承载实例的普通自有属性 (expando / defineProperty)。
	bag           PropBag
	nonExtensible bool
}

func (d *DataView) Type() ObjectType { return OBJECT_OBJ }
func (d *DataView) Inspect() string  { return "DataView" }
func (d *DataView) IsTruthy() bool   { return true }
func (d *DataView) SetProperty(name string, val Value) {
	BagSetProperty(&d.bag, &d.nonExtensible, d, name, val)
}

// ===== 自有属性存储 (OwnPropertyStore) =====

func (d *DataView) OwnKeys() []string                                 { return d.bag.OwnKeys() }
func (d *DataView) EnumerableOwnKeys() []string                       { return d.bag.EnumerableOwnKeys() }
func (d *DataView) HasOwn(name string) bool                           { return d.bag.HasOwn(name) }
func (d *DataView) OwnDescriptor(n string) (PropertyDescriptor, bool) { return d.bag.OwnDescriptor(n) }
func (d *DataView) DefineOwn(name string, desc PropertyDescriptor) bool {
	return d.bag.DefineOwn(name, desc)
}
func (d *DataView) DeleteOwn(name string) bool   { return d.bag.DeleteOwn(name) }
func (d *DataView) IsExtensible() bool           { return !d.nonExtensible }
func (d *DataView) PreventExtensions()           { d.nonExtensible = true }
func (d *DataView) freezeProperties(freeze bool) { d.bag.Freeze(freeze) }

func NewDataView(buf *ArrayBuffer, offset int) *DataView {
	n := 0
	if buf != nil {
		n = len(buf.Data)
	}
	if offset < 0 || offset > n {
		offset = 0
	}
	return &DataView{Buffer: buf, Offset: offset, Length: n - offset}
}

func (d *DataView) GetProperty(name string) (Value, bool) {
	if v, ok := d.bag.Get(name, d); ok {
		return v, true
	}
	switch name {
	case "buffer":
		if d.Buffer == nil {
			return UndefinedSingleton, true
		}
		return d.Buffer, true
	case "byteLength":
		if d.Buffer == nil || d.Buffer.Detach {
			return NewInt(0), true // 分离后 viewSize = 0
		}
		// 越界视图 (resizable 收缩超出边界) 的 byteLength 为 0。
		if d.viewOutOfBounds(d.Buffer) {
			return NewInt(0), true
		}
		if d.Length >= 0 {
			return NewInt(int64(d.Length)), true
		}
		// length-tracking: 随 buffer 当前大小伸缩
		n := len(d.Buffer.Data) - d.Offset
		if n < 0 {
			n = 0
		}
		return NewInt(int64(n)), true
	case "byteOffset":
		if d.Buffer == nil || d.Buffer.Detach {
			return NewInt(0), true
		}
		// 越界视图的 byteOffset 为 0 (IsViewOutOfBounds)。
		if d.viewOutOfBounds(d.Buffer) {
			return NewInt(0), true
		}
		return NewInt(int64(d.Offset)), true
	}
	// get*/set* 方法: 走规范语义收口 (dataview.go), 原型与实例共用同一
	// BuiltinMethod —— 接收者内部槽校验 / ToIndex / ToNumber / 分离 /
	// 越界一次到位。返回未绑定方法 (this 由调用形态决定): `dv.getFloat32`
	// 解绑后再调用会正确 TypeError, 与规范一致。
	if len(name) > 3 {
		op := name[:3]
		if op == "get" || op == "set" {
			if m := DataViewMethod(name); m != nil {
				return m, true
			}
		}
	}
	// 其余属性 (constructor / 原型访问器 / 用户自定义原型方法) 沿原型链。
	if p := d.GetProto(); p != nil {
		if o, ok := p.(*Object); ok {
			return o.getProperty(name, d)
		}
		return p.GetProperty(name)
	}
	return nil, false
}

// dataviewType 把 DataView 方法名后缀映射到 TAKind 名。
func dataviewType(s string) string {
	switch s {
	case "Int8":
		return "Int8Array"
	case "Uint8":
		return "Uint8Array"
	case "Int16":
		return "Int16Array"
	case "Uint16":
		return "Uint16Array"
	case "Int32":
		return "Int32Array"
	case "Uint32":
		return "Uint32Array"
	case "Float32":
		return "Float32Array"
	case "Float64":
		return "Float64Array"
	case "BigInt64":
		return "BigInt64Array"
	case "BigUint64":
		return "BigUint64Array"
	}
	return ""
}

func readNum(b []byte, kind TAKind, le bool) float64 {
	w := kind.ElemSize
	get16 := func() uint16 {
		if le {
			return binary.LittleEndian.Uint16(b)
		}
		return binary.BigEndian.Uint16(b)
	}
	get32 := func() uint32 {
		if le {
			return binary.LittleEndian.Uint32(b)
		}
		return binary.BigEndian.Uint32(b)
	}
	get64 := func() uint64 {
		if le {
			return binary.LittleEndian.Uint64(b)
		}
		return binary.BigEndian.Uint64(b)
	}
	switch {
	case kind.Float && w == 4:
		return float64(math.Float32frombits(get32()))
	case kind.Float && w == 8:
		return math.Float64frombits(get64())
	case w == 1:
		if kind.Signed {
			return float64(int8(b[0]))
		}
		return float64(b[0])
	case w == 2:
		v := get16()
		if kind.Signed {
			return float64(int16(v))
		}
		return float64(v)
	case w == 4:
		v := get32()
		if kind.Signed {
			return float64(int32(v))
		}
		return float64(v)
	case w == 8:
		v := get64()
		return float64(int64(v))
	}
	return math.NaN()
}

func writeNum(b []byte, kind TAKind, v float64, littleEndian bool) {
	w := kind.ElemSize
	// DataView 默认大端; TypedArray 内部用小端。
	// 这里实现 DataView 的写路径: littleEndian 参数决定字节序。
	be := !littleEndian
	putU16 := func(x uint16) {
		if be {
			binary.BigEndian.PutUint16(b, x)
		} else {
			binary.LittleEndian.PutUint16(b, x)
		}
	}
	putU32 := func(x uint32) {
		if be {
			binary.BigEndian.PutUint32(b, x)
		} else {
			binary.LittleEndian.PutUint32(b, x)
		}
	}
	putU64 := func(x uint64) {
		if be {
			binary.BigEndian.PutUint64(b, x)
		} else {
			binary.LittleEndian.PutUint64(b, x)
		}
	}
	switch {
	case kind.Float && w == 4:
		putU32(math.Float32bits(float32(v)))
	case kind.Float && w == 8:
		putU64(math.Float64bits(v))
	case w == 1:
		b[0] = byte(int8(v))
	case w == 2:
		putU16(uint16(int16(v)))
	case w == 4:
		putU32(uint32(int32(v)))
	case w == 8:
		putU64(uint64(int64(v)))
	}
}

// ===== TypedArray 原型对象注册表 =====
// 每种 TypedArray 的 prototype 对象由 stdlib 注册, 供实例属性查找回退,
// 使 Uint8Array.prototype.toBase64 这类反射访问成立。
// 与 temporalProtos 同理: SetupGlobals 可能被并发调用, 读写都过锁。
var (
	taProtoRegistryMu sync.RWMutex
	taProtoRegistry   = map[string]Value{}
)

// SetTypedArrayProto 注册某类型的 prototype 对象（主 realm / boot 路径；
// per-realm 建域走 RealmRegistry.SetTypedArrayProto，见 object/realm.go）。
func SetTypedArrayProto(name string, proto Value) {
	taProtoRegistryMu.Lock()
	defer taProtoRegistryMu.Unlock()
	taProtoRegistry[name] = proto
}

// GetTypedArrayProto realm 感知读取：当前 VM 挂有 realm 且其 TA 表含该类型
// 时读 realm 槽位，否则回落包级表（主路径零行为变化）。
func GetTypedArrayProto(name string) (Value, bool) {
	if r := CurrentRealm(); r != nil {
		if v := r.GetTypedArrayProto(name); v != nil {
			return v, true
		}
	}
	taProtoRegistryMu.RLock()
	defer taProtoRegistryMu.RUnlock()
	v, ok := taProtoRegistry[name]
	return v, ok
}

// typedArrayProto 是 GetTypedArrayProto 的旧名（保留内部调用点）。
func typedArrayProto(name string) (Value, bool) {
	return GetTypedArrayProto(name)
}

// %TypedArray% 抽象构造器 (供 Object.getPrototypeOf(Int8Array) === %TypedArray%)。
var (
	taCtorProtoMu sync.RWMutex
	taCtorProto   Value
)

// SetTypedArrayCtorProto 注册 %TypedArray% 构造器对象。
func SetTypedArrayCtorProto(v Value) {
	taCtorProtoMu.Lock()
	defer taCtorProtoMu.Unlock()
	taCtorProto = v
}

// GetTypedArrayCtorProto 返回 %TypedArray% 构造器对象 (未注册为 nil)。
// realm 感知：优先读当前 realm 槽位，回落包级（主路径零行为变化）。
func GetTypedArrayCtorProto() Value {
	if r := CurrentRealm(); r != nil {
		if v := r.GetTypedArrayCtorProto(); v != nil {
			return v
		}
	}
	taCtorProtoMu.RLock()
	defer taCtorProtoMu.RUnlock()
	return taCtorProto
}

// CallTypedArrayMethod 按名称调用 TypedArray 的内建方法
// (stdlib 的 prototype 包装用): 构造方法并立即以 ta 为 this 调用。
func CallTypedArrayMethod(ta *TypedArray, name string, args []Value) (Value, bool) {
	m, found := ta.callMethod(name)
	if !found || !IsCallable(m) {
		return nil, false
	}
	return CallFunction(m, ta, args...), true
}

// GetProto 返回类型化数组的原型 (经注册表按类型名解析)。
// 迭代协议解析沿原型链查找 Symbol 键时需要它。
func (t *TypedArray) GetProto() Value {
	if t.ProtoOverride != nil {
		return t.ProtoOverride
	}
	if p, ok := typedArrayProto(t.Kind.Name); ok {
		return p
	}
	return nil
}

// ===== Symbol 键自有属性 (SymbolPropertyStore) =====
// 语义与 *Array / *Object 一致, 存储落在 TypedArray 自身。

func (t *TypedArray) GetSymbolProperty(sym *Symbol) (Value, bool) {
	if t.SymbolProperties == nil {
		return nil, false
	}
	desc, ok := t.SymbolProperties[sym.ID]
	if !ok {
		return nil, false
	}
	if desc.Value == nil {
		return UndefinedSingleton, true
	}
	return desc.Value, true
}

func (t *TypedArray) GetSymbolPropertyDescriptor(sym *Symbol) (PropertyDescriptor, bool) {
	if t.SymbolProperties == nil {
		return PropertyDescriptor{}, false
	}
	d, ok := t.SymbolProperties[sym.ID]
	return d, ok
}

func (t *TypedArray) SetSymbolProperty(sym *Symbol, val Value) {
	t.SetSymbolPropertyResult(sym, val)
}

// SetSymbolPropertyResult 返回 [[Set]] 是否成功 (规范 OrdinarySet): 既有
// 不可写数据属性 → false; 访问器无 setter → false; 不可扩展时新建 → false
// (internals/Set key-is-symbol 族要求 Reflect.set 返回 false, 此前恒 true)。
func (t *TypedArray) SetSymbolPropertyResult(sym *Symbol, val Value) bool {
	if t.SymbolProperties == nil {
		t.SymbolProperties = make(map[uint64]PropertyDescriptor)
	}
	if d, exists := t.SymbolProperties[sym.ID]; exists {
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Setter == nil || !IsCallable(acc.Setter) {
				return false
			}
			CallFunction(acc.Setter, t, val)
			return true
		}
		if d.Writable {
			d.Value = val
			t.SymbolProperties[sym.ID] = d
			return true
		}
		return false
	}
	if !t.IsExtensible() {
		return false
	}
	t.symbolKeyOrder = append(t.symbolKeyOrder, sym)
	t.SymbolProperties[sym.ID] = DataProperty(val)
	return true
}

// DeleteSymbolProperty 实现 [[Delete]] 的 Symbol 键分支 (Reflect.deleteProperty
// 落点): 符号键属性恒可配置, 存在则删, 不存在按规范也返回 true。
func (t *TypedArray) DeleteSymbolProperty(sym *Symbol) bool {
	if t.SymbolProperties == nil {
		return true
	}
	d, exists := t.SymbolProperties[sym.ID]
	if !exists {
		return true
	}
	if !d.Configurable {
		return false
	}
	delete(t.SymbolProperties, sym.ID)
	for i, s := range t.symbolKeyOrder {
		if s.ID == sym.ID {
			t.symbolKeyOrder = append(t.symbolKeyOrder[:i], t.symbolKeyOrder[i+1:]...)
			break
		}
	}
	return true
}

func (t *TypedArray) DefineOwnSymbolProperty(sym *Symbol, desc PropertyDescriptor) {
	if t.SymbolProperties == nil {
		t.SymbolProperties = make(map[uint64]PropertyDescriptor)
	}
	if _, exists := t.SymbolProperties[sym.ID]; !exists {
		t.symbolKeyOrder = append(t.symbolKeyOrder, sym)
	}
	t.SymbolProperties[sym.ID] = desc
}

func (t *TypedArray) SymbolKeys() []*Symbol { return t.symbolKeyOrder }

// ===== OwnPropertyStore (Object.defineProperty / getOwnPropertyDescriptor /
// hasOwnProperty / Object.keys 的落点) =====
//
// 注意: length / byteLength / byteOffset / buffer 虽然能经实例读取, 但**不是**
// 自有属性 —— 规范把它们做成 %TypedArray%.prototype 上的访问器 (10.4.5.4
// ~ 10.4.5.7), 实例仅暴露整数索引与用户定义的字符串键。故 OwnKeys /
// HasOwn / OwnDescriptor 都不列这几个键 (与 V8 一致:
// Object.getOwnPropertyNames(new Uint8Array(2)) === ["0","1"]),
// 实例读它们由 GetProperty 从原型链解析。

// OwnKeys 返回 TypedArray 自有键 ([[OwnPropertyKeys]]): 整数索引升序在前,
// 之后是字符串键按插入顺序 (propOrder 统一记录 defineProperty 与赋值写入的
// 键, map 迭代随机序会打乱 makePassthrough/makeArray 断言)。
func (t *TypedArray) OwnKeys() []string {
	n := t.arrLength()
	keys := make([]string, 0, n+len(t.propOrder))
	for i := 0; i < n; i++ {
		keys = append(keys, Itoa(i))
	}
	seen := make(map[string]bool, n+len(t.propOrder))
	for i := 0; i < n; i++ {
		seen[Itoa(i)] = true
	}
	for _, k := range t.propOrder {
		if seen[k] {
			continue
		}
		// 墓碑 / 已被 delete 的键不再列出
		if d, ok := t.PropDescs[k]; ok && d.Deleted {
			continue
		}
		_, inDescs := t.PropDescs[k]
		_, inProps := t.Props[k]
		if !inDescs && !inProps {
			continue
		}
		seen[k] = true
		keys = append(keys, k)
	}
	return keys
}

// EnumerableOwnKeys 返回可枚举自有键: 全部整数索引 (TypedArray 元素恒可枚举)
// 与可枚举的字符串键 (defineProperty 描述符按 Enumerable 标记; 赋值语义的
// Props 键恒可枚举)。
func (t *TypedArray) EnumerableOwnKeys() []string {
	n := t.arrLength()
	keys := make([]string, 0, n)
	for i := 0; i < n; i++ {
		keys = append(keys, Itoa(i))
	}
	for _, k := range t.propOrder {
		if d, ok := t.PropDescs[k]; ok {
			if d.Deleted {
				continue
			}
			if d.Enumerable {
				keys = append(keys, k)
			}
			continue
		}
		if _, ok := t.Props[k]; ok {
			keys = append(keys, k)
		}
	}
	return keys
}

// HasOwn 检查 name 是否为 TypedArray 自有属性: 范围内的整数索引, 或经
// defineProperty / 赋值新增的字符串键。length/byteLength/... 非自有。
func (t *TypedArray) HasOwn(name string) bool {
	// 规范 sec-typedarray-hasownproperty 第 2 步: 先 ValidateTypedArray(O)
	// (ES2024 起含 [[IsOutOfBounds]] 检查), 越界视图上**整数索引**的
	// HasOwnProperty 必须抛 TypeError, 而不是静默返回 false;
	// 非索引键 (byteLength / 自定义属性等) 不受此约束。
	if idx, ok := nameIndex(name); ok {
		if t.OutOfBounds() {
			panic(TypedArrayOutOfBounds("hasOwnProperty"))
		}
		return idx < t.arrLength()
	}
	// 其余规范数值索引键 ("-0"/"1.5"/"Infinity"/"NaN"): [[GetOwnProperty]]
	// 语义, 无效索引 → false (不落普通属性存储)。
	if f, ok := canonicalNumericIndex(name); ok {
		return t.isValidIntegerIndex(f)
	}
	if t.PropDescs != nil {
		if d, ok := t.PropDescs[name]; ok && !d.Deleted {
			return true
		}
	}
	if t.Props != nil {
		if _, ok := t.Props[name]; ok {
			return true
		}
	}
	return false
}

// OwnDescriptor 返回 TypedArray 自有属性描述符 ([[GetOwnProperty]], 10.7.8.1):
//   - 规范数值索引键: IsValidIntegerIndex → 元素描述符 {value, writable:true,
//     enumerable:true, configurable:true}; 无效索引 (分离 / -0 / "1.5" /
//     越界) → 不存在 (internals/GetOwnProperty key-is-minus-zero /
//     key-is-not-canonical-index 家族);
//   - 显式 defineProperty 定义的键: 返回存储的完整描述符;
//   - 其余字符串键 (Props 赋值): 普通可写可枚举可配置数据属性。
func (t *TypedArray) OwnDescriptor(name string) (PropertyDescriptor, bool) {
	if f, ok := canonicalNumericIndex(name); ok {
		if !t.isValidIntegerIndex(f) {
			return PropertyDescriptor{}, false
		}
		v := t.getElement(int(f))
		if v == nil {
			v = UndefinedSingleton
		}
		mutable := t.Buffer == nil || !t.Buffer.Immutable
		return PropertyDescriptor{Value: v, Writable: mutable, Enumerable: true, Configurable: mutable}, true
	}
	if t.PropDescs != nil {
		if d, ok := t.PropDescs[name]; ok {
			if d.Deleted {
				return PropertyDescriptor{}, false
			}
			return d, true
		}
	}
	if t.Props != nil {
		if v, ok := t.Props[name]; ok {
			if _, isAcc := v.(*Accessor); isAcc {
				return PropertyDescriptor{Value: v, Writable: false, Enumerable: true, Configurable: true}, true
			}
			return PropertyDescriptor{Value: v, Writable: true, Enumerable: true, Configurable: true}, true
		}
	}
	return PropertyDescriptor{}, false
}

// DefineOwn 以完整描述符定义 TypedArray 自有属性 (Object.defineProperty 落点)。
//
//   - 规范数值索引键: 走 DefineOwnIndexed (exotic [[DefineOwnProperty]]) ——
//     无效索引 / 访问器描述符 / 收窄 writable-enumerable-configurable 必须
//     返回 false, **绝不**把这种键落进普通属性存储;
//   - 其余字符串键 ("1.0"/"+1"/"foo" 等): 存入 PropDescs (访问器 getter 由
//     GetProperty 调用), 数据属性同时落 Props 以支持不经描述符通道的读取。
func (t *TypedArray) DefineOwn(name string, desc PropertyDescriptor) bool {
	if f, ok := canonicalNumericIndex(name); ok {
		okSet, errv := t.DefineOwnIndexedE(f, TypedArrayDesc{
			IsAccessor:  func() bool { _, isAcc := desc.Value.(*Accessor); return isAcc }(),
			HasWritable: true, Writable: desc.Writable,
			HasEnumerable: true, Enumerable: desc.Enumerable,
			HasConfigurable: true, Configurable: desc.Configurable,
			HasValue: true, Value: desc.Value,
		})
		if errv != nil {
			panic(errv)
		}
		return okSet
	}
	if !t.IsExtensible() {
		if _, exists := t.OwnDescriptor(name); !exists {
			return false
		}
	}
	if t.PropDescs == nil {
		t.PropDescs = make(map[string]PropertyDescriptor)
	}
	_, hadDesc := t.PropDescs[name]
	if !hadDesc {
		t.propOrder = append(t.propOrder, name)
	}
	t.PropDescs[name] = desc
	// 数据描述符同步落 Props (SetOwn 的读取通道看到同一值); propOrder 已在
	// 上面登记过该键, 这里只落值不重复登记。
	if _, isAcc := desc.Value.(*Accessor); !isAcc && desc.Value != nil {
		if t.Props == nil {
			t.Props = make(map[string]Value)
		}
		t.Props[name] = desc.Value
	}
	return true
}

// TypedArrayDesc 是 stdlib 传给 DefineOwnIndexed 的解析后描述符视图: 保留
// "字段是否显式指定" 的 has 标记, 供 exotic [[DefineOwnProperty]] 区分
// 部分描述符 ({value: 5} 允许, {enumerable: false} 拒绝)。
type TypedArrayDesc struct {
	IsAccessor                    bool
	HasWritable, Writable         bool
	HasEnumerable, Enumerable     bool
	HasConfigurable, Configurable bool
	HasValue                      bool
	Value                         Value
}

// DefineOwnIndexed 实现规范数值索引键的 [[DefineOwnProperty]] (10.7.8.3)。
// f 是 CanonicalNumericIndexString 的结果:
//   - 无效索引 (分离 / -0 / 非整数 / 越界) → false;
//   - 访问器描述符 → false (元素不可为访问器);
//   - 显式收窄 writable/enumerable/configurable → false;
//   - 数据描述符 (含 {value: v} 部分形态) → 转换写元素, true。
func (t *TypedArray) DefineOwnIndexed(f float64, d TypedArrayDesc) bool {
	ok, errv := t.DefineOwnIndexedE(f, d)
	if errv != nil {
		panic(errv)
	}
	return ok
}

// DefineOwnIndexedE 是 DefineOwnIndexed 的显式错误版本: 非 nil 错误值
// 表示写入元素时的转换异常 (ToNumber/ToBigInt 用户回调抛出), 调用方必须
// 立即按 JS 异常传播。
func (t *TypedArray) DefineOwnIndexedE(f float64, d TypedArrayDesc) (bool, Value) {
	if !t.isValidIntegerIndex(f) {
		return false, nil
	}
	if d.IsAccessor {
		return false, nil
	}
	// ES2026 immutable buffer: 规范 [[DefineOwnProperty]] 步骤 2.b.ii ——
	// 已有描述符是 {value, writable:false, enumerable:true, configurable:false},
	// 走 ValidateAndApplyPropertyDescriptor(O, P, false, Desc, current): 任何
	// 改写 (值不 SameValue / writable:true / enumerable:false / configurable:true)
	// 都返回 false, 且不做值转换、不抛异常。
	if t.Buffer != nil && t.Buffer.Immutable {
		if d.HasWritable && d.Writable {
			return false, nil
		}
		if d.HasEnumerable && !d.Enumerable {
			return false, nil
		}
		if d.HasConfigurable && d.Configurable {
			return false, nil
		}
		if d.HasValue && d.Value != nil && !taSameValue(t.getElement(int(f)), d.Value) {
			return false, nil
		}
		return true, nil
	}
	if d.HasWritable && !d.Writable {
		return false, nil
	}
	if d.HasEnumerable && !d.Enumerable {
		return false, nil
	}
	if d.HasConfigurable && !d.Configurable {
		return false, nil
	}
	if d.HasValue && d.Value != nil {
		if errv := t.SetElementAt(f, d.Value); errv != nil {
			return false, errv
		}
	}
	return true, nil
}

// ===== 可扩展性 ([[Extensible]]) =====
// 与 *Array.NonExtensible 同构: Object.preventExtensions / seal / freeze 经
// object.PreventExtensions 接口落到这里, 此后 SetOwn / DefineOwn 拒绝新建
// 自有属性 (internals/DefineOwnProperty non-extensible-* 家族)。

func (t *TypedArray) IsExtensible() bool { return !t.NonExtensible }

func (t *TypedArray) PreventExtensions() { t.NonExtensible = true }

// taSameValue 判定 SameValue (Number 区分 ±0/NaN 相等; BigInt 按数值比较)。
func taSameValue(a, b Value) bool {
	if an, ok := a.(*Number); ok {
		bn, ok2 := b.(*Number)
		if !ok2 {
			return false
		}
		if an.Value != bn.Value {
			return false
		}
		if an.Value == 0 {
			return (1/an.Value < 0) == (1/bn.Value < 0)
		}
		return true
	}
	if ab, ok := a.(*BigInt); ok {
		bb, ok2 := b.(*BigInt)
		return ok2 && ab.Value.Cmp(bb.Value) == 0
	}
	return a == b
}
