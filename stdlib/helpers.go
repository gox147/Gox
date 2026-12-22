package stdlib

import (
	"math"
	"strconv"
	"strings"

	"github.com/14752222/Gox/object"
)

// toFloat 将任意 object.Value 转换为 float64。
//
// 遵循 ECMAScript 的 ToNumber 抽象操作:
//
//	Number("")         -> 0
//	Number("  42  ")   -> 42
//	Number("12px")     -> NaN   (不截断解析)
//	Number("Infinity") -> +Inf
//	Number([])         -> 0
//	Number([5])        -> 5
//	Number([1, 2])     -> NaN
//	Number(null)       -> 0
//	Number(undefined)  -> NaN
//	Number(true)       -> 1
func toFloat(v object.Value) float64 {
	if v == nil {
		return math.NaN()
	}
	v = object.UnwrapPrimitive(v)
	switch val := v.(type) {
	case *object.Number:
		return val.Value
	case *object.Boolean:
		if val.Value {
			return 1
		}
		return 0
	case *object.Null:
		return 0
	case *object.Undefined:
		return math.NaN()
	case *object.Date:
		// ToNumber(date) = 其 time value (同 ToPrimitive 的 number 提示,
		// 见 vm.toNumber 的同名分支 —— 两条路径必须一致)。
		return val.TimeValue()
	case *object.String:
		return stringToNumber(val.Value)
	case *object.Array:
		// 数组先按 ToPrimitive 转为字符串再转数字:
		// [] -> "" -> 0, [5] -> "5" -> 5, [1,2] -> "1,2" -> NaN
		switch len(val.Elements) {
		case 0:
			return 0
		case 1:
			return toFloat(val.Elements[0])
		default:
			return math.NaN()
		}
	}
	return math.NaN()
}

// globalToNumber 是全局数字转换函数 (isNaN / isFinite / Number) 共用的规范
// ToNumber (sec-tonumber): Symbol 抛 TypeError, 对象走 ToPrimitive(number
// hint) → ToNumber 且用户钩子抛错原样传播; 原始值与 toFloat 语义一致。
//
// 此前这些全局函数直接调 toFloat: 对象参数 (valueOf/toString/@@toPrimitive)
// 被静默忽略返回 NaN、Symbol 参数不抛错 —— test262 的
// isNaN/isFinite/Number 的 toprimitive-* / return-abrupt-* 族因此成片失败。
// (持续攻坚 round22 根因簇)
func globalToNumber(v object.Value) (float64, object.Value) {
	if v == nil {
		v = object.UndefinedSingleton
	}
	return toFloatE(v)
}

// toFloatE 是带错误通道的规范 ToNumber: 对象型值 (含 Object(Symbol()) 等
// 包装对象) 走 ToPrimitive(number hint) → ToNumber, Symbol / BigInt 抛
// TypeError, 用户钩子抛错原样传播。原始值与 toFloat 语义一致。
func toFloatE(v object.Value) (float64, object.Value) {
	if v == nil {
		v = object.UndefinedSingleton
	}
	switch v.(type) {
	case *object.Number, *object.Boolean, *object.Null, *object.Undefined,
		*object.String:
		return toFloat(v), nil
	case *object.Symbol:
		return 0, object.NewTypeError("Cannot convert a Symbol value to a number")
	case *object.BigInt:
		return 0, object.NewTypeError("Cannot convert a BigInt value to a number")
	}
	if object.IsPrimitiveValue(v) {
		return toFloat(v), nil
	}
	prim, errVal := object.ToPrimitive(v, "number")
	if errVal != nil {
		return 0, errVal
	}
	if object.IsPrimitiveValue(prim) {
		return toFloatE(prim)
	}
	return 0, object.NewTypeError("Cannot convert object to primitive value")
}

// stringToNumber 实现 ECMAScript 的 StringToNumber。
//
// 关键点: Go 的 strconv.ParseFloat 会截断式接受 "inf"/"infinity"/"nan" 等
// 拼写，而 ECMAScript 只接受精确的 "Infinity"/"-Infinity"/"+Infinity"。
// 因此这里先做精确匹配，其余以字母开头的输入一律判为 NaN。
func stringToNumber(s string) float64 {
	t := trimJSSpace(s)
	if t == "" {
		return 0
	}
	switch t {
	case "Infinity", "+Infinity":
		return math.Inf(1)
	case "-Infinity":
		return math.Inf(-1)
	}
	// 非十进制整数字面量: 0x 十六进制 / 0b 二进制 / 0o 八进制
	if len(t) > 2 && t[0] == '0' {
		switch t[1] {
		case 'x', 'X':
			if v, err := strconv.ParseInt(t[2:], 16, 64); err == nil {
				return float64(v)
			}
			return math.NaN()
		case 'b', 'B':
			if v, err := strconv.ParseInt(t[2:], 2, 64); err == nil {
				return float64(v)
			}
			return math.NaN()
		case 'o', 'O':
			if v, err := strconv.ParseInt(t[2:], 8, 64); err == nil {
				return float64(v)
			}
			return math.NaN()
		}
	}
	// ECMAScript StringNumericLiteral 不接受数字分隔符 `_`, 拒绝。
	if strings.IndexByte(t, '_') >= 0 {
		return math.NaN()
	}
	// 拒绝 Go 特有的 inf/nan 拼写 (ECMAScript 不识别)
	if startsWithInfOrNaN(t) {
		return math.NaN()
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil {
		return math.NaN()
	}
	return f
}

// startsWithInfOrNaN 判断去掉符号后的字面量是否以 inf/nan 开头。
// 用于屏蔽 strconv.ParseFloat 对 "inf"/"nan" 的额外支持。
func startsWithInfOrNaN(t string) bool {
	body := t
	if body != "" && (body[0] == '+' || body[0] == '-') {
		body = body[1:]
	}
	if body == "" {
		return false
	}
	c := body[0]
	return c == 'i' || c == 'I' || c == 'n' || c == 'N'
}

// trimJSSpace 去除 ECMAScript 定义的空白字符 (StrWhiteSpace + LineTerminator):
// \t \n \v \f \r 空格 U+00A0 U+1680 U+2000..U+200A U+2028 U+2029 U+202F
// U+205F U+3000 U+FEFF。
func trimJSSpace(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		switch r {
		case '\t', '\n', '\v', '\f', '\r', ' ', 0x00A0, 0x1680,
			0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
			return true
		}
		return r >= 0x2000 && r <= 0x200A
	})
}

// toInt 将任意 object.Value 转换为 int64。
//
// 遵循 ECMAScript 的 ToIntegerOrInfinity: NaN 与 ±0 都映射为 0，
// 无穷大钳位到 int64 边界，其余向零取整。
func toInt(v object.Value) int64 {
	f := toFloat(v)
	switch {
	case math.IsNaN(f), f == 0:
		return 0
	case math.IsInf(f, 1):
		return math.MaxInt64
	case math.IsInf(f, -1):
		return math.MinInt64
	}
	truncated := math.Trunc(f)
	// float64(math.MaxInt64) 向上取整为 2^63，用作保守边界
	const int64Limit = 9223372036854775808.0
	if truncated >= int64Limit {
		return math.MaxInt64
	}
	if truncated <= -int64Limit {
		return math.MinInt64
	}
	return int64(truncated)
}

// toIntE 是带错误通道的 ToIntegerOrInfinity: Symbol 与对象钩子抛错会
// 传播 (规范 ToNumber(Symbol) 是 TypeError), 其余与 toInt 一致
// (rFXXbq batch25: Number.prototype.to{Precision,Exponential,Fixed} 的
// precision/digits 参数必须是可转换值)。
func toIntE(v object.Value) (int64, object.Value) {
	if _, ok := object.UnwrapPrimitive(v).(*object.Symbol); ok {
		return 0, object.NewTypeError("Cannot convert a Symbol value to a number")
	}
	f, errVal := toFloatE(v)
	if errVal != nil {
		return 0, errVal
	}
	switch {
	case math.IsNaN(f), f == 0:
		return 0, nil
	case math.IsInf(f, 1):
		return math.MaxInt64, nil
	case math.IsInf(f, -1):
		return math.MinInt64, nil
	}
	truncated := math.Trunc(f)
	const int64Limit = 9223372036854775808.0
	if truncated >= int64Limit {
		return math.MaxInt64, nil
	}
	if truncated <= -int64Limit {
		return math.MinInt64, nil
	}
	return int64(truncated), nil
}

// toStr 将任意 object.Value 转换为 string。
// 使用 ECMAScript ToString 语义 (数组 join、对象 [object Object]、
// 自定义 toString 优先)，见 object.ToString。
func toStr(v object.Value) string {
	return object.ToString(v)
}

// isFalsy 判断值是否为假值。
func isFalsy(v object.Value) bool {
	// 规范 ToBoolean: 所有对象 (含 Boolean/Number/String 包装对象) 恒为 true。
	// 此前先 UnwrapPrimitive 会把 new Boolean(false) / new Number(0) /
	// new String("") 拆包成 falsy 原始值, 令 ToPropertyDescriptor 的
	// { enumerable: new Boolean(false) } 等 15.2.3.6-3-* 族误判为不可枚举。
	return object.IsFalsy(v)
}

// toBool 将任意 object.Value 转换为 bool。
func toBool(v object.Value) bool {
	return !isFalsy(v)
}

// thisTypeError 为原型方法生成统一的 TypeError，用于替代
// "this 类型不匹配时静默返回默认值" 的写法。
//
// 形如: "Array.prototype.push called on incompatible receiver string"
func thisTypeError(proto, method string, this object.Value) object.Value {
	if this == nil {
		return object.NewTypeError("%s.prototype.%s called on null or undefined", proto, method)
	}
	return object.NewTypeError("%s.prototype.%s called on incompatible receiver %s",
		proto, method, object.TypeOf(this))
}

// isArrayValue 判断值是否为数组。
func isArrayValue(v object.Value) bool {
	// Proxy 需递归看 target (Array.isArray 的规范语义), 且 revoked proxy
	// 抛 TypeError —— 统一收敛到 object.IsArrayValue。
	// panic 在此转为 false 不合适 (revoked 必须抛), 故由调用方 (isArray
	// 内建) 处理; 内部判定用 safeIsArray 兜底。
	if p, ok := v.(*object.Proxy); ok && (p.IsRevoked || p.Target == nil) {
		return false
	}
	return object.IsArrayValue(v)
}

// isArrayValueOrThrow 与 isArrayValue 同义, 但保留 revoked proxy 的 TypeError
// (Array.isArray 内建须原样抛出)。返回 (是否数组, 错误值)。
func isArrayValueOrThrow(v object.Value) (bool, object.Value) {
	if p, ok := v.(*object.Proxy); ok && (p.IsRevoked || p.Target == nil) {
		return false, object.NewTypeError("Cannot perform 'IsArray' on a proxy that has been revoked")
	}
	return object.IsArrayValue(v), nil
}

// isUndefinedValue 判断值是否为 undefined (含 nil)。
func isUndefinedValue(v object.Value) bool {
	if v == nil {
		return true
	}
	_, ok := v.(*object.Undefined)
	return ok
}

// isNullValue 判断值是否为 null。
func isNullValue(v object.Value) bool {
	_, ok := v.(*object.Null)
	return ok
}

// clampIndex 将可能为负的数组索引规范化到 [0, n] 区间。
// 遵循 ECMAScript 语义: 负数表示从末尾倒数 (-1 是最后一个元素)。
func clampIndex(idx int64, n int) int {
	if idx < 0 {
		idx = int64(n) + idx
		if idx < 0 {
			idx = 0
		}
	}
	if idx > int64(n) {
		idx = int64(n)
	}
	return int(idx)
}

// ctorPrototypeDescriptor 构造器 .prototype 属性的规范描述符。
// ES2015+ 所有内建构造器的 prototype 属性统一为
// { [[Writable]]: false, [[Enumerable]]: false, [[Configurable]]: false }。
//
// 根因单 rFsmHG (B5): 此前各构造器用 SetProperty 挂 prototype (赋值语义,
// writable/enumerable 全 true)，Object.getOwnPropertyDescriptor(SyntaxError,
// "prototype") 等 15.2.3.3-4-182..222 一族 24 条失败。
func ctorPrototypeDescriptor(proto object.Value) object.PropertyDescriptor {
	return object.PropertyDescriptor{Value: proto, Writable: false, Enumerable: false, Configurable: false}
}

// setCtorPrototype 按规范口径把 .prototype 挂到内建构造器上。
// 构造器统一是 *BuiltinFunction (object.NewBuiltin)；*Object 分支兜底
// Math/JSON 这类命名空间对象上的场景。挂载后不可写 —— 后续再以
// SetProperty/SetBuiltinProperty 覆写会被静默忽略 (注册点一次性完成)。
func setCtorPrototype(ctor object.Value, proto object.Value) {
	desc := ctorPrototypeDescriptor(proto)
	switch c := ctor.(type) {
	case *object.BuiltinFunction:
		c.DefineOwn("prototype", desc)
	case *object.Object:
		c.DefineOwnProperty("prototype", desc)
	}
}
