package object

import "strings"

// ToString 实现 ECMAScript 的 ToString 抽象转换。
//
// 与 Inspect (调试格式, 供 console.log 使用) 不同，ToString 遵循语言规范:
//   - 数组: 元素递归 ToString 后以 "," 连接，null/undefined 元素计为空串
//     (即 Array.prototype.toString / join 的语义)
//   - 普通对象: 若定义了 toString 方法则调用它，否则 "[object Object]"
//   - 其余类型与 Inspect 一致
//
// depth 防御 toString 返回自身导致的无限递归。
//
// 注意: 本函数无 error 返回值，toString/valueOf 抛出的异常会被吞掉并回退
// 默认形态。需要按规范传播 ToPrimitive 异常的内建 (如 RegExp 构造器) 请用
// ToStringErr。
func ToString(v Value) string { s, _ := toString(v, 0, false); return s }

// ToStringErr 与 ToString 同语义，但把 ToPrimitive 过程中用户 toString/valueOf
// 抛出的异常作为第二个返回值传出 (非 nil 即异常值, 保留 Original 原始抛出值)。
// 调用方应将该值直接作为内建函数的返回值上抛给 VM。
func ToStringErr(v Value) (string, Value) { return toString(v, 0, true) }

const maxToStringDepth = 8

func toString(v Value, depth int, propagateErr bool) (string, Value) {
	if v == nil {
		return "undefined", nil
	}
	if depth > maxToStringDepth {
		return "...", nil // 递归超限，避免栈溢出
	}
	// 回调桥的抛错信号是全局槽: CallFunction 抛错时返回 UndefinedSingleton,
	// 与"正常返回 undefined"不可区分。propagateErr 时每次调用后必须取走双槽。
	checkThrown := func() Value {
		if !propagateErr {
			return nil
		}
		return takeCallbackErrorAsValue()
	}
	switch t := v.(type) {
	case *PrimitiveObject:
		// 包装对象: ToPrimitive(obj, hint string) —— 先 toString 后 valueOf
		// (OrdinaryToPrimitive)。String.prototype.toString 返回 [[StringData]]，
		// 因此 ToString(new String("Hello")) === "Hello" (也决定 ToPropertyKey:
		// o[new String("k")] 与 Object.defineProperty(o, new String("k")) 的键)。
		if m, ok := t.GetProperty("toString"); ok && IsCallable(m) {
			r := CallFunction(m, t)
			if thrown := checkThrown(); thrown != nil {
				return "", thrown
			}
			if r != nil {
				return toString(UnwrapPrimitive(r), depth+1, propagateErr)
			}
		}
		if m, ok := t.GetProperty("valueOf"); ok && IsCallable(m) {
			r := CallFunction(m, t)
			if thrown := checkThrown(); thrown != nil {
				return "", thrown
			}
			if r != nil {
				return toString(UnwrapPrimitive(r), depth+1, propagateErr)
			}
		}
		return "[object Object]", nil
	case *Symbol:
		// 规范 ToString(Symbol): 必须抛 TypeError (禁止隐式转字符串)。
		// propagateErr=false 时保留 Inspect 形态, 供日志/调试与符号键兼容路径。
		if propagateErr {
			return "", NewErrorWithName("TypeError", "Cannot convert a Symbol value to a string")
		}
		return t.Inspect(), nil
	case *BigInt:
		// BigInt 的语言层字符串转换不带 "n" 后缀 (区别于 Inspect)。
		return t.Value.String(), nil
	case *Array:
		var b strings.Builder
		for i, e := range t.Elements {
			if i > 0 {
				b.WriteByte(',')
			}
			switch e.(type) {
			case *Null, *Undefined:
				// join 语义: null/undefined 元素为空串
			default:
				s, thrown := toString(e, depth+1, propagateErr)
				if thrown != nil {
					return "", thrown
				}
				b.WriteString(s)
			}
		}
		return b.String(), nil
	case *Date:
		// ToString(date) 取宿主本地时区的墙钟形态 (即 Date.prototype.toString),
		// 而非 Inspect 用的 UTC ISO 串 —— 后者是 console.log 的调试表现。
		return t.ToString(), nil
	case *Object:
		// 用户对象: 按 OrdinaryToPrimitive("string") 顺序 toString → valueOf。
		// 此前只试 toString，valueOf 被完全跳过 —— {valueOf(){return "x"},
		// toString:void 0} 会被错误地字符串化成 "[object Object]"
		// (test262 String/prototype/toLocale* /A1_T9 一族盯着这条路径)。
		for _, name := range []string{"toString", "valueOf"} {
			if m, ok := t.GetProperty(name); ok && IsCallable(m) {
				r := CallFunction(m, v)
				if thrown := checkThrown(); thrown != nil {
					return "", thrown
				}
				if r == nil {
					continue
				}
				p := UnwrapPrimitive(r)
				switch p.(type) {
				case *Object, *Array, *Date, *PrimitiveObject:
					// 返回对象: 规范应抛 TypeError，这里保守地试下一个方法
					continue
				}
				return toString(p, depth+1, propagateErr)
			}
		}
		return "[object Object]", nil
	}
	if IsCallable(v) {
		// 可调用值 (函数/内建/可调用 Proxy): ToString 按 ToPrimitive("string")
		// 走 toString 方法 —— Function.prototype.toString 的 [[SourceText]] /
		// NativeFunction 形态只有经这里才生效; 裸 Inspect 会绕过它, 让
		// ""+fn / String(fn) 退化成调试形态 "[Function: f]" (rFXXbq batch24)。
		if m, ok := v.GetProperty("toString"); ok && m != nil && IsCallable(m) {
			r := CallFunction(m, v)
			if thrown := checkThrown(); thrown != nil {
				return "", thrown
			}
			if r != nil {
				p := UnwrapPrimitive(r)
				switch p.(type) {
				case *Object, *Array, *Date, *PrimitiveObject:
					// toString 返回对象: 规范应抛 TypeError, 保守回退调试形态
				default:
					return toString(p, depth+1, propagateErr)
				}
			}
		}
	}
	return v.Inspect(), nil
}
