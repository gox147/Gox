package stdlib

import (
	"math"
	"strings"
	"unicode"

	"github.com/14752222/Gox/object"
	"golang.org/x/text/unicode/norm"
)

// jsWhitespace 是 ECMAScript 定义的 WhiteSpace 与 LineTerminator 集合。
// 比 strings.TrimSpace 更贴近规范: 额外包含 NBSP、各类 Unicode 空格与 BOM。
const jsWhitespace = "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004" +
	"\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"

// maxStringLength 是字符串构造的长度上限防护，避免 strings.Repeat 因
// 超大 count 触发 OOM 或 panic (规范中对应 RangeError: Invalid string length)。
const maxStringLength = 1 << 30

// requireObjectCoercible 实现规范的 RequireObjectCoercible 抽象操作：
// null 与 undefined 非法，其余一切（含原始值）都合法。
//
// 与 thisStringValue 是**两个不同的操作**，别混：RequireObjectCoercible 只挡
// null/undefined，之后通常还要 ToString/ToObject 做强制转换；ThisStringValue
// 则要求 this 已经是 String（或 String 对象），不做强制转换。
func requireObjectCoercible(v object.Value) bool {
	if v == nil {
		return false // undefined
	}
	if _, ok := v.(*object.Undefined); ok {
		return false
	}
	if _, ok := v.(*object.Null); ok {
		return false
	}
	return true
}

// thisStringValue 实现规范的 ThisStringValue 抽象操作。
//
// 返回 (*object.String, true) 表示 this 合法；返回 (nil, false) 表示调用方
// 该抛 TypeError。三条分支：
//
//  1. this 是 String 原始值或 String 对象 → 它本身
//  2. this 是 **String.prototype 本身** → 空串
//  3. 其余（普通对象、数字、null、undefined、以及 Object.create(String.prototype)
//     这种"只有原型没有 [[StringData]]"的对象）→ 非法
//
// 第 2 条是这里最容易被漏掉、也最危险的一条。String.prototype 就是一个
// String 对象，其 [[StringData]] 是空串 —— 它不是"普通对象"。Node v22 实测：
//
//	String.prototype.toString()  === ""
//	String.prototype.valueOf()   === ""
//	String.prototype.concat("a") === "a"
//
// 于是漏掉它有**两重后果**，而第二重正是这次 built-ins 跑批崩溃的根因：
//   - 规范偏差：该返回 "" 的地方抛了 TypeError；
//   - 无限递归：一旦按"普通对象"兜底去 ToString(this)，就会掉进
//     ToString ↔ String.prototype.toString 的跨边界循环（详见 toString 的注释）。
//
// 之所以单独抽成函数：本文件里 ThisStringValue 被手抄了 30 处，其中只有
// 少数几处走了这里。抽出来后，其余那些的统一是纯粹的机械替换 —— 那次统一
// 待 built-ins 聚类数据出来后按簇的权重决定排期（见看板 rnm4C5）。
func thisStringValue(this object.Value, proto *object.Object) (*object.String, bool) {
	if s, ok := object.UnwrapPrimitive(this).(*object.String); ok {
		return s, true
	}
	// String.prototype: 一个 [[StringData]] 为空串的 String 对象。
	if this == object.Value(proto) {
		return object.NewString(""), true
	}
	return nil, false
}

// thisStringCoerced 实现 RequireObjectCoercible(this) + ToString(this) 的组合，
// 供 String.prototype 的**泛型**方法使用：split / trim / slice / indexOf /
// replace / padStart / ... 的规范入口都是 ToString(RequireObjectCoercible(this))
// —— this 是数字、布尔、String 包装对象甚至带自定义 toString 的普通对象时
// 都要做强制转换，只有 null/undefined 必须抛 TypeError。
//
// 注意与 thisStringValue（ThisStringValue，不转换）是**两个不同的操作**，
// 混用会直接丢用例（见 concat 的注释）。toString / valueOf / toLocaleString
// 仍走 thisStringValue —— 规范对它们要求的就是 ThisStringValue。
//
// 参数 proto 传 String.prototype 本身：thisStringValue 需要它识别
// "this 是 String.prototype" 的特殊情况（[[StringData]] 为空串）。
func thisStringCoerced(this object.Value, proto *object.Object, method string) (*object.String, object.Value) {
	if !requireObjectCoercible(this) {
		return nil, thisTypeError("String", method, this)
	}
	if s, ok := thisStringValue(this, proto); ok {
		return s, nil
	}
	return toPrimitiveToString(this)
}

// toPrimitiveToString 实现规范的 ToString（对象走 ToPrimitive(string 提示)），
// 返回 (字符串, nil) 或 (nil, 应抛的错误)。
//
// 引擎尚无通用 ToPrimitive 协议：object.ToString 对"toString 返回对象"
// **静默**回退 "[object Object]"（test262 replace/S15.5.4.11_A1_T15 一族
// 要求 TypeError），也不走 valueOf / @@toPrimitive。这里在转换点按规范补齐：
//
//  1. Symbol → TypeError（ToString(Symbol) 规范即抛，test262
//     *-as-symbol / exception-symbol 一族盯着它）；
//  2. 普通对象 → @@toPrimitive(hint="string") 优先，其次 toString()，
//     再 valueOf()；结果必须是**原始值**，否则 TypeError
//     （OrdinaryToPrimitive 的对象结果 = 抛 TypeError，不是静默字符串化）；
//  3. 其余（Array/Date/RegExp/原始值）→ object.ToString 的既有语义。
func toPrimitiveToString(v object.Value) (*object.String, object.Value) {
	if v == nil {
		v = object.UndefinedSingleton
	}
	// 原语直通 (Symbol 原语 ToString 即 TypeError)
	if object.IsPrimitiveValue(v) {
		if _, ok := v.(*object.Symbol); ok {
			return nil, object.NewTypeError("Cannot convert a Symbol value to a string")
		}
		return object.NewString(object.ToString(v)), nil
	}
	// 普通对象与 Object(primitive) 包装对象 (含 Object(Symbol()) 的
	// @@toPrimitive / 被删除后的 OrdinaryToPrimitive) 走完整 ToPrimitive(string)。
	// 过去先 UnwrapPrimitive 会把 Symbol 包装对象直接拆成 Symbol 原语,
	// 跳过用户覆盖的 @@toPrimitive/valueOf/toString (round40)。
	switch v.(type) {
	case *object.Object, *object.PrimitiveObject:
		prim, errv := object.ToPrimitive(v, "string")
		if errv != nil {
			return nil, errv
		}
		if _, ok := prim.(*object.Symbol); ok {
			return nil, object.NewTypeError("Cannot convert a Symbol value to a string")
		}
		return object.NewString(object.ToString(prim)), nil
	}
	return object.NewString(object.ToString(v)), nil
}

// ordinaryToPrimitiveString 实现 ToPrimitive(O, string) 的完整顺序：
// @@toPrimitive 优先（结果必须是原始值），否则 OrdinaryToPrimitive 的
// toString → valueOf 两步。对象结果一律 TypeError。
func ordinaryToPrimitiveString(obj *object.Object) (object.Value, object.Value) {
	// 规范 GetMethod(O, @@toPrimitive)：必须沿原型链 Get 并展开 getter。
	// 旧写法 obj.GetSymbolProperty(sym) 只查自有 SymbolProperties 且**不展开
	// accessor** —— 对象字面量的 get [Symbol.toPrimitive]() 存的是 *Accessor，
	// 会被 IsCallable 判假而整条 @@toPrimitive 分支被跳过，this-value-object-
	// toprimitive-* 族因此错误地落到 toString。改用 getMethodViaSymbol：
	// getter 抛错原样传播、返回非 callable 按规范抛 TypeError、返回 undefined
	// 则回落 OrdinaryToPrimitive（this-value-object-tostring-meth-priority）。
	m, errv := getMethodViaSymbol(obj, object.GetGlobalSymbol("Symbol.toPrimitive"))
	if errv != nil {
		return nil, errv
	}
	if m != nil {
		r := object.CallFunction(m, obj, object.NewString("string"))
		// 回调抛错必须**立即**原样传播。回调桥出错时返回 UndefinedSingleton
		// 而非 nil —— 不检查的话用户异常被吞、转换错误地拿到 "undefined"
		// 继续往下跑（repeat/return-abrupt-from-this 实测因此 panic 且
		// 污染同进程后续用例）。
		if thr := callbackThrown(); thr != nil {
			return nil, thr
		}
		if r == nil || isObjectValue(r) {
			return nil, object.NewTypeError("Cannot convert object to primitive value")
		}
		return r, nil
	}
	for _, name := range []string{"toString", "valueOf"} {
		if m, ok := obj.GetProperty(name); ok && object.IsCallable(m) {
			r := object.CallFunction(m, obj)
			if thr := callbackThrown(); thr != nil {
				return nil, thr
			}
			// 结果必须是原始值。注意不能用 isObjectValue（array_methods 里
			// 那个只认 *object.Object/Array/Date）—— RegExp/Function/Map 等
			// 在 Gox 里是独立 Go 类型但**都是对象**，返回它们同样要抛
			// TypeError（S15.5.4.11_A1_T15: toString 返回 /77/ 正则）。
			if r != nil && isPrimitiveValue(r) {
				return r, nil
			}
		}
	}
	return nil, object.NewTypeError("Cannot convert object to primitive value")
}

// isPrimitiveValue 报告值是否为规范意义的原始值（六大类型）。
// Gox 把 RegExp/Function/Date/Array 等建成独立 Go 类型，"不是 *object.Object"
// 不等于"是原始值"—— 必须白名单判断。
func isPrimitiveValue(v object.Value) bool {
	switch v.(type) {
	case *object.String, *object.Number, *object.Boolean,
		*object.BigInt, *object.Symbol, *object.Null, *object.Undefined:
		return true
	}
	return false
}

// symbolGetViaChain 实现规范的 Get(O, sym)：沿原型链取 Symbol 键属性，
// 并展开访问器 getter（this = O）。返回 (值, 找到与否) 或 (nil, 应抛错误)。
// 与 vm.getSymbolMember 同构，但供 stdlib 内建在无 VM 句柄时使用 ——
// getter 展开走 object.CallFunction 回调桥，异常经 callbackThrown 取回。
//
// 仅对能拥有属性的值（*Object / SymbolPropertyStore / RegExp 实例）做查找；
// 原始值按规范 Get 返回 undefined（找不到）。
func symbolGetViaChain(obj object.Value, sym *object.Symbol) (object.Value, bool, object.Value) {
	if sym == nil {
		return nil, false, nil
	}
	// Proxy 的 [[Get]] 必须把 Symbol **原值**交给 get trap (规范 10.5.8 的
	// key 是 property key)。走字符串兜底会把 key 变成
	// String(sym) ("Symbol(Symbol.asyncIterator)"), trap 内 typeof 变字符串、
	// String(sym) 与真实 Symbol 全失配 (Array/fromAsync 属性观测用例)。
	if _, isProxy := obj.(*object.Proxy); isProxy {
		res, handled, errv := proxyTrapDispatch(obj, "get", sym, obj)
		if errv != nil {
			return nil, false, errv
		}
		if handled {
			if res == nil {
				res = object.UndefinedSingleton
			}
			return res, true, nil
		}
		obj = innermostTargetOf(obj)
	}
	switch obj.(type) {
	case *object.Object, *object.RegExp:
	default:
		if _, ok := obj.(object.SymbolPropertyStore); !ok {
			return nil, false, nil
		}
	}
	desc, found := object.LookupSymbolPropertyDescriptorChain(obj, sym)
	if !found {
		return nil, false, nil
	}
	if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
		if acc.Getter != nil && object.IsCallable(acc.Getter) {
			r := object.CallFunction(acc.Getter, obj)
			if thr := callbackThrown(); thr != nil {
				return nil, false, thr
			}
			if r == nil {
				r = object.UndefinedSingleton
			}
			return r, true, nil
		}
		return object.UndefinedSingleton, true, nil
	}
	if desc.Value == nil {
		return object.UndefinedSingleton, true, nil
	}
	return desc.Value, true, nil
}

// getMethodViaSymbol 实现规范的 GetMethod(O, sym)：Get 之后若值非
// undefined/null 还必须是可调用的，否则 TypeError。返回 (nil, nil) 表示
// "方法未定义"（规范里 GetMethod 的 undefined 出口）。
func getMethodViaSymbol(obj object.Value, sym *object.Symbol) (object.Value, object.Value) {
	m, found, errv := symbolGetViaChain(obj, sym)
	if errv != nil {
		return nil, errv
	}
	if !found || isUndefinedValue(m) || isNullValue(m) {
		return nil, nil
	}
	if !object.IsCallable(m) {
		return nil, object.NewTypeError("%s is not a function", sym.Inspect())
	}
	return m, nil
}

// builtinProtoMethod 取内建原型上**原始**注册的 sym 方法（identity 比较，
// 用于区分"用户覆盖"与"引擎自带"）。必须与安装时记录的原始函数对象比，
// 不能与原型上的实时属性比 —— 后者在用户覆写后会恒等，导致派发被跳过
// （String.prototype.match/search/matchAll 覆写 RegExp.prototype[@@*] 的
// invoke-builtin-* / regexp-prototype-*-invocation 族）。
// 用户在自己的对象上挂 @@method 仍会派发进去。
func builtinProtoMethod(proto *object.Object, sym *object.Symbol) object.Value {
	if proto == nil || sym == nil {
		return nil
	}
	if m := proto.BuiltinSymbolOriginal(sym); m != nil {
		return m
	}
	return nil
}

// isRegExpValue 实现规范的 IsRegExp：对象型才查 @@match（Get 语义 ——
// 存在但不可调用按 truthy 计，getter 抛错原样传播）；引擎内置 *RegExp
// 直接为 true。非对象一律 false。
func isRegExpValue(v object.Value) (bool, object.Value) {
	if object.IsObjectValue(v) {
		if m, found, errv := symbolGetViaChain(v, object.GetGlobalSymbol("Symbol.match")); errv != nil {
			return false, errv
		} else if found && !isUndefinedValue(m) && !isNullValue(m) {
			return !isFalsy(m), nil
		}
	}
	if _, ok := object.UnwrapPrimitive(v).(*object.RegExp); ok {
		return true, nil
	}
	return false, nil
}

// dispatchSymbolMethod 是 String.prototype 五个正则协作方法（split/match/
// matchAll/replace/search）共用的 @@method 派发骨架：args[0] 非
// undefined/null 时取 GetMethod(args[0], sym)，存在且**不是内建原型方法**
// 则以 args[0] 为 this 调用（参数 rest），返回 (结果, true)。
func dispatchSymbolMethod(sym *object.Symbol, proto *object.Object, this object.Value, args []object.Value, rest ...object.Value) (object.Value, bool, object.Value) {
	if len(args) < 1 || isUndefinedValue(args[0]) || isNullValue(args[0]) {
		return nil, false, nil
	}
	fn, errv := getMethodViaSymbol(args[0], sym)
	if errv != nil {
		return nil, false, errv
	}
	if fn == nil {
		return nil, false, nil
	}
	if fn == builtinProtoMethod(proto, sym) {
		// 引擎自带方法：字符串侧快路径已实现等价逻辑，派发会丢语义
		// （内建 [Symbol.replace] 不如字符串侧的 $& 展开完整）。
		return nil, false, nil
	}
	r := object.CallFunction(fn, args[0], rest...)
	if thr := callbackThrown(); thr != nil {
		return nil, false, thr
	}
	if r == nil {
		r = object.UndefinedSingleton
	}
	return r, true, nil
}

// argOrUndefined 取 args[i]，越界时补 undefined —— 派发调用的参数个数
// 必须与实参个数一致（cstm-split-invocation 断言 args.length === 2）。
func argOrUndefined(args []object.Value, i int) object.Value {
	if i < len(args) {
		return args[i]
	}
	return object.UndefinedSingleton
}

// setupStringProto 创建 String.prototype 对象。
func setupStringProto() *object.Object {
	p := object.NewObject()

	// toUpperCase()
	p.SetBuiltinProperty("toUpperCase", object.NewBuiltinMethod("toUpperCase", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "toUpperCase")
		if errv != nil {
			return errv
		}
		return object.NewString(strings.ToUpper(s.Value))
	}))

	// toLowerCase()
	p.SetBuiltinProperty("toLowerCase", object.NewBuiltinMethod("toLowerCase", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "toLowerCase")
		if errv != nil {
			return errv
		}
		return object.NewString(strings.ToLower(s.Value))
	}))

	// toLocaleLowerCase([locale]) / toLocaleUpperCase([locale])
	//
	// 无 Intl 时规范（21.1.3.20/21）定义的默认 locale 路径 = 按 Unicode
	// Default Case Algorithms 做**与 locale 无关**的转换：这不止 unicode
	// 简单映射，还包括 SpecialCasing.txt 的无条件映射（ß→SS、ﬁ→FI、
	// İ→i+̇ 等，见 string_special_casing.go）与条件映射 Final_Sigma
	// （词尾 Σ→ς）。test262 special_casing*.js / Final_Sigma_U180E.js /
	// supplementary_plane.js 全部盯着这些。locale 参数在无 Intl 时按规范
	// 仍须校验（非 undefined 时须能 ToString，且应是合法语言标签——这里
	// 仅做宽松校验，非法标签抛 RangeError 的用例归属 Intl 洼地）。
	p.SetBuiltinProperty("toLocaleLowerCase", object.NewBuiltinMethod("toLocaleLowerCase", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "toLocaleLowerCase")
		if errv != nil {
			return errv
		}
		return object.NewString(localeToLower(s.Value))
	}))
	p.SetBuiltinProperty("toLocaleUpperCase", object.NewBuiltinMethod("toLocaleUpperCase", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "toLocaleUpperCase")
		if errv != nil {
			return errv
		}
		return object.NewString(localeToUpper(s.Value))
	}))

	// localeCompare(that): 无 Intl 时规范允许实现定义比较结果，但必须：
	//  - RequireObjectCoercible(this) + ToString(this)，Symbol 抛 TypeError；
	//  - ToString(that)（15.5.4.9_A1_T11 的 "intostr" 对象抛错必须传播）；
	//  - **规范等价**的字符串必须返回 0（15.5.4.9_CE 一族）：两侧做 NFD
	//    归一化后按码点序比较，相等返回 0、否则返回 -1/+1。
	p.SetBuiltinProperty("localeCompare", object.NewBuiltinMethod("localeCompare", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "localeCompare")
		if errv != nil {
			return errv
		}
		var that string
		if len(args) > 0 && args[0] != nil {
			t, errv := toPrimitiveToString(args[0])
			if errv != nil {
				return errv
			}
			that = t.Value
		}
		a := norm.NFD.String(s.Value)
		b := norm.NFD.String(that)
		switch strings.Compare(a, b) {
		case 0:
			return object.NewNumber(0)
		case -1:
			return object.NewNumber(-1)
		default:
			return object.NewNumber(1)
		}
	}))

	// charAt(index): 按 UTF-16 码元索引，越界返回空串
	p.SetBuiltinProperty("charAt", object.NewBuiltinMethod("charAt", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "charAt")
		if errv != nil {
			return errv
		}
		idx := int64(0)
		if len(args) > 0 {
			v, errv := toIntE(args[0])
			if errv != nil {
				return errv
			}
			idx = v
		}
		ch, ok := object.CharAtUTF16(s.Value, int(idx))
		if !ok {
			return object.NewString("")
		}
		return object.NewString(ch)
	}))

	// charCodeAt(index): 按 UTF-16 码元索引，越界返回 NaN
	p.SetBuiltinProperty("charCodeAt", object.NewBuiltinMethod("charCodeAt", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "charCodeAt")
		if errv != nil {
			return errv
		}
		idx := int64(0)
		if len(args) > 0 {
			v, errv := toIntE(args[0])
			if errv != nil {
				return errv
			}
			idx = v
		}
		code, ok := object.CharCodeAtUTF16(s.Value, int(idx))
		if !ok {
			// 规范: 越界返回 NaN。旧实现返回 0x10FFFF 是错误的。
			return object.NewNumber(math.NaN())
		}
		return object.NewNumber(code)
	}))

	// codePointAt(index): 返回完整的 Unicode 码点 (代理对会合并)
	p.SetBuiltinProperty("codePointAt", object.NewBuiltinMethod("codePointAt", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "codePointAt")
		if errv != nil {
			return errv
		}
		idx := int64(0)
		if len(args) > 0 {
			v, errv := toIntE(args[0])
			if errv != nil {
				return errv
			}
			idx = v
		}
		u := object.ToUTF16(s.Value)
		if idx < 0 || idx >= int64(len(u)) {
			return object.UndefinedSingleton
		}
		c := u[idx]
		// 高代理项 + 低代理项 → 合并为增补平面码点
		if c >= 0xD800 && c <= 0xDBFF && idx+1 < int64(len(u)) {
			lo := u[idx+1]
			if lo >= 0xDC00 && lo <= 0xDFFF {
				return object.NewNumber(float64(0x10000 + (uint32(c)-0xD800)<<10 + (uint32(lo) - 0xDC00)))
			}
		}
		return object.NewNumber(float64(c))
	}))

	// split(separator, limit)
	splitFn := object.NewBuiltinMethod("split", func(this object.Value, args ...object.Value) object.Value {
		// 规范步骤 1: RequireObjectCoercible(this)
		if !requireObjectCoercible(this) {
			return thisTypeError("String", "split", this)
		}
		// 规范步骤 2: separator 非 undefined/null 时先走 @@split 派发 ——
		// 此时**不得** ToString(this)（this 带毒 getter 不能先于派发触发，
		// cstm-split-invocation 一族盯这条顺序）。
		if r, done, errv := dispatchSymbolMethod(object.GetGlobalSymbol("Symbol.split"), object.RegExpProto.(*object.Object), this, args, this,
			argOrUndefined(args, 1)); done || errv != nil {
			if errv != nil {
				return errv
			}
			return r
		}
		s, errv := thisStringCoerced(this, p, "split")
		if errv != nil {
			return errv
		}
		// 规范顺序: S = ToString(O) → lim = ToUint32(limit) (缺省 2^32-1)
		// → R = ToString(separator) → lim==0 返回空数组。此前把 undefined
		// 分隔符提前短路在 limit 解析之前, limit=0 时误返回整串。
		lim := int64(4294967295)
		if len(args) > 1 && !isUndefinedValue(args[1]) {
			f, errv := toFloatE(args[1])
			if errv != nil {
				return errv
			}
			lim = int64(toUint32Float(f))
		}
		// 无分隔符 / undefined 分隔符: [S]（limit==0 时为空数组）。
		if len(args) < 1 || isUndefinedValue(args[0]) {
			if lim == 0 {
				return object.NewArray([]object.Value{})
			}
			return object.NewArray([]object.Value{object.NewString(s.Value)})
		}

		// 正则分隔符：与内建 @@split 同一条 regExpSplit 实现（捕获组按序拼进结果）。
		if re, isRe := args[0].(*object.RegExp); isRe {
			return regExpSplit(re, s.Value, int(lim))
		}

		sep, isStr := args[0].(*object.String)
		if !isStr {
			// 规范: ToString(separator) 走 ToPrimitive(string) —— toString
			// 返回对象时必须抛 TypeError, 不能静默字符串化
			// (split/transferred-to-number-separator-override-tostring-returns-regexp)。
			sv, errv := toPrimitiveToString(args[0])
			if errv != nil {
				return errv
			}
			sep = sv
		}
		if lim == 0 {
			return object.NewArray([]object.Value{})
		}
		// 空分隔符: 按 UTF-16 码元逐个拆分
		if sep.Value == "" {
			chars := object.SplitCharsUTF16(s.Value)
			out := make([]object.Value, len(chars))
			for i, c := range chars {
				out[i] = object.NewString(c)
			}
			if lim < int64(len(out)) {
				out = out[:lim]
			}
			return object.NewArray(out)
		}

		parts := strings.Split(s.Value, sep.Value)
		if lim < int64(len(parts)) {
			parts = parts[:lim]
		}
		elements := make([]object.Value, len(parts))
		for i, part := range parts {
			elements[i] = object.NewString(part)
		}
		return object.NewArray(elements)
	})
	splitFn.SetFunctionLength(2)
	p.SetBuiltinProperty("split", splitFn)

	// substr(start, length): Annex B.2.3.1 遗留方法（test262 built-ins 仍覆盖）。
	// start 支持负索引（从末尾倒数）；length 缺省到末尾，负值按 0。
	substrFn := object.NewBuiltinMethod("substr", func(this object.Value, args ...object.Value) object.Value {
		if !requireObjectCoercible(this) {
			return thisTypeError("String", "substr", this)
		}
		s, errv := thisStringCoerced(this, p, "substr")
		if errv != nil {
			return errv
		}
		n := int64(object.UTF16Len(s.Value))
		start := int64(0)
		if len(args) > 0 && !isUndefinedValue(args[0]) {
			v, errv := toIntE(args[0])
			if errv != nil {
				return errv
			}
			if v < 0 {
				start = n + v
				if start < 0 {
					start = 0
				}
			} else if v > n {
				start = n
			} else {
				start = v
			}
		}
		length := n - start
		if len(args) > 1 && !isUndefinedValue(args[1]) {
			l, errv := toIntE(args[1])
			if errv != nil {
				return errv
			}
			if l < 0 {
				l = 0
			} else if l > n-start {
				l = n - start
			}
			length = l
		}
		if length <= 0 || start >= n {
			return object.NewString("")
		}
		return object.NewString(object.SliceUTF16(s.Value, int(start), int(start+length)))
	})
	substrFn.SetFunctionLength(2)
	p.SetBuiltinProperty("substr", substrFn)

	// substring(start, end): 负数按 0 处理，start > end 时自动交换
	p.SetBuiltinProperty("substring", object.NewBuiltinMethod("substring", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "substring")
		if errv != nil {
			return errv
		}
		n := object.UTF16Len(s.Value)
		start := 0
		end := n
		if len(args) > 0 {
			v, errv := toIntE(args[0])
			if errv != nil {
				return errv
			}
			start = clampIndex(v, n)
		}
		if len(args) > 1 && !isUndefinedValue(args[1]) {
			v, errv := toIntE(args[1])
			if errv != nil {
				return errv
			}
			end = clampIndex(v, n)
		}
		if start > end {
			start, end = end, start
		}
		return object.NewString(object.SliceUTF16(s.Value, start, end))
	}))

	// slice(start, end): 支持负索引 (从末尾倒数)
	p.SetBuiltinProperty("slice", object.NewBuiltinMethod("slice", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "slice")
		if errv != nil {
			return errv
		}
		n := object.UTF16Len(s.Value)
		start := 0
		end := n
		if len(args) > 0 {
			v, errv := toIntE(args[0])
			if errv != nil {
				return errv
			}
			start = clampIndex(v, n)
		}
		if len(args) > 1 && !isUndefinedValue(args[1]) {
			v, errv := toIntE(args[1])
			if errv != nil {
				return errv
			}
			end = clampIndex(v, n)
		}
		if start >= end {
			return object.NewString("")
		}
		return object.NewString(object.SliceUTF16(s.Value, start, end))
	}))

	// indexOf(searchString, fromIndex): 返回码元索引，未找到返回 -1
	p.SetBuiltinProperty("indexOf", object.NewBuiltinMethod("indexOf", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "indexOf")
		if errv != nil {
			return errv
		}
		if len(args) < 1 {
			return object.NewNumber(-1)
		}
		svs, errv := toPrimitiveToString(args[0])
		if errv != nil {
			return errv
		}
		search := svs.Value
		fromIdx := 0
		if len(args) > 1 {
			// 同时钳位下界与上界: 上界防切片越界 panic，
			// 下界按规范是 max(position, 0) 而非从末尾倒数。
			v, errv := toIntE(args[1])
			if errv != nil {
				return errv
			}
			fromIdx = clampStringIndex(v, object.UTF16Len(s.Value))
		}
		return object.NewNumber(float64(utf16IndexOf(s.Value, search, fromIdx)))
	}))

	// lastIndexOf(searchString, fromIndex): 从后向前查找
	p.SetBuiltinProperty("lastIndexOf", object.NewBuiltinMethod("lastIndexOf", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "lastIndexOf")
		if errv != nil {
			return errv
		}
		if len(args) < 1 {
			return object.NewNumber(-1)
		}
		svs, errv := toPrimitiveToString(args[0])
		if errv != nil {
			return errv
		}
		search := svs.Value
		n := object.UTF16Len(s.Value)
		fromIdx := n // 省略参数时等价于从末尾开始
		if len(args) > 1 && !isUndefinedValue(args[1]) {
			f, errv := toFloatE(args[1])
			if errv != nil {
				return errv
			}
			switch {
			case math.IsInf(f, -1):
				fromIdx = -1 // 规范: 起始位置为负直接返回 -1
			case math.IsInf(f, 1):
				fromIdx = n
			default:
				fromIdx = int(toInt(args[1]))
			}
		}
		return object.NewNumber(float64(utf16LastIndexOf(s.Value, search, fromIdx)))
	}))

	// includes(searchString, fromIndex)
	p.SetBuiltinProperty("includes", object.NewBuiltinMethod("includes", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "includes")
		if errv != nil {
			return errv
		}
		// 规范 sec-string.prototype.includes 步骤 4-5: IsRegExp(searchString)
		// 必须在 ToString 之前 —— @@match 为真（含 getter 抛错）一律 TypeError。
		searchArg := object.Value(object.UndefinedSingleton)
		if len(args) > 0 {
			searchArg = args[0]
		}
		if isRe, rerr := isRegExpValue(searchArg); rerr != nil {
			return rerr
		} else if isRe {
			return object.NewTypeError("First argument to String.prototype.includes must not be a regular expression")
		}
		svs, errv := toPrimitiveToString(searchArg)
		if errv != nil {
			return errv
		}
		search := svs.Value
		fromIdx := 0
		if len(args) > 1 {
			v, errv := toIntE(args[1])
			if errv != nil {
				return errv
			}
			fromIdx = clampStringIndex(v, object.UTF16Len(s.Value))
		}
		return object.NewBoolean(utf16IndexOf(s.Value, search, fromIdx) >= 0)
	}))

	// startsWith(searchString, position)
	p.SetBuiltinProperty("startsWith", object.NewBuiltinMethod("startsWith", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "startsWith")
		if errv != nil {
			return errv
		}
		searchArg := object.Value(object.UndefinedSingleton)
		if len(args) > 0 {
			searchArg = args[0]
		}
		if isRe, rerr := isRegExpValue(searchArg); rerr != nil {
			return rerr
		} else if isRe {
			return object.NewTypeError("First argument to String.prototype.startsWith must not be a regular expression")
		}
		svs, errv := toPrimitiveToString(searchArg)
		if errv != nil {
			return errv
		}
		search := svs.Value
		n := object.UTF16Len(s.Value)
		pos := 0
		if len(args) > 1 {
			v, errv := toIntE(args[1])
			if errv != nil {
				return errv
			}
			pos = clampStringIndex(v, n)
		}
		return object.NewBoolean(strings.HasPrefix(object.SliceUTF16(s.Value, pos, n), search))
	}))

	// endsWith(searchString, endPosition)
	p.SetBuiltinProperty("endsWith", object.NewBuiltinMethod("endsWith", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "endsWith")
		if errv != nil {
			return errv
		}
		searchArg := object.Value(object.UndefinedSingleton)
		if len(args) > 0 {
			searchArg = args[0]
		}
		if isRe, rerr := isRegExpValue(searchArg); rerr != nil {
			return rerr
		} else if isRe {
			return object.NewTypeError("First argument to String.prototype.endsWith must not be a regular expression")
		}
		svs, errv := toPrimitiveToString(searchArg)
		if errv != nil {
			return errv
		}
		search := svs.Value
		n := object.UTF16Len(s.Value)
		endPos := n
		if len(args) > 1 && !isUndefinedValue(args[1]) {
			v, errv := toIntE(args[1])
			if errv != nil {
				return errv
			}
			endPos = clampStringIndex(v, n)
		}
		return object.NewBoolean(strings.HasSuffix(object.SliceUTF16(s.Value, 0, endPos), search))
	}))

	// trim()
	p.SetBuiltinProperty("trim", object.NewBuiltinMethod("trim", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "trim")
		if errv != nil {
			return errv
		}
		return object.NewString(strings.Trim(s.Value, jsWhitespace))
	}))

	// trimStart() / trimLeft()
	trimStartFn := object.NewBuiltinMethod("trimStart", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "trimStart")
		if errv != nil {
			return errv
		}
		return object.NewString(strings.TrimLeft(s.Value, jsWhitespace))
	})
	p.SetBuiltinProperty("trimStart", trimStartFn)
	p.SetBuiltinProperty("trimLeft", trimStartFn)

	// normalize([form]) (ES6): Unicode 归一化。
	// 运行时不引入 ICU 依赖，NFC/NFD/NFKC/NFKD 统一近似为原样返回
	// (对已归一化的源文本行为正确)。
	p.SetBuiltinProperty("normalize", object.NewBuiltinMethod("normalize", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "normalize")
		if errv != nil {
			return errv
		}
		if len(args) > 0 && !isUndefinedValue(args[0]) {
			form := toStr(args[0])
			switch form {
			case "NFC", "NFD", "NFKC", "NFKD":
			default:
				return object.NewRangeError("The normalization form should be one of NFC, NFD, NFKC, NFKD")
			}
		}
		return s
	}))

	// isWellFormed() (ES2024): 不含孤立代理项时为 true
	p.SetBuiltinProperty("isWellFormed", object.NewBuiltinMethod("isWellFormed", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "isWellFormed")
		if errv != nil {
			return errv
		}
		return object.NewBoolean(!object.HasLoneSurrogates(s.Value))
	}))

	// toWellFormed() (ES2024): 孤立代理项替换为 U+FFFD
	p.SetBuiltinProperty("toWellFormed", object.NewBuiltinMethod("toWellFormed", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "toWellFormed")
		if errv != nil {
			return errv
		}
		return object.NewString(object.ReplaceLoneSurrogates(s.Value))
	}))

	// trimEnd() / trimRight()
	trimEndFn := object.NewBuiltinMethod("trimEnd", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "trimEnd")
		if errv != nil {
			return errv
		}
		return object.NewString(strings.TrimRight(s.Value, jsWhitespace))
	})
	p.SetBuiltinProperty("trimEnd", trimEndFn)
	p.SetBuiltinProperty("trimRight", trimEndFn)

	// replace(searchValue, replaceValue | replaceFn)
	p.SetBuiltinProperty("replace", object.NewBuiltinMethod("replace", func(this object.Value, args ...object.Value) object.Value {
		// 规范步骤 1: RequireObjectCoercible(this) 先于派发。
		if !requireObjectCoercible(this) {
			return thisTypeError("String", "replace", this)
		}
		// 规范步骤 2: searchValue 非 undefined/null 时先走 @@replace 派发
		// （在 ToString(this) 之前 —— this 的毒 getter 不能先触发）。
		if r, done, errv := dispatchSymbolMethod(object.GetGlobalSymbol("Symbol.replace"), object.RegExpProto.(*object.Object), this, args,
			this, argOrUndefined(args, 1)); done || errv != nil {
			if errv != nil {
				return errv
			}
			return r
		}
		s, errv := thisStringCoerced(this, p, "replace")
		if errv != nil {
			return errv
		}
		if len(args) < 2 {
			return s
		}
		// 处理 RegExp 搜索：与内建 @@replace 同一条 regExpReplace 实现
		// （exec 循环 + GetSubstitution + 函数式实参全量），消除快路径与
		// 派发路径的口径分叉。
		if re, isRe := args[0].(*object.RegExp); isRe {
			// 规范 @@replace GetMethod: 实例自身/原型链上把 Symbol.replace
			// 置为 undefined 时按普通对象走 ToString(searchValue) 字符串路径。
			if m, merr := getMethodViaSymbol(args[0], object.GetGlobalSymbol("Symbol.replace")); merr != nil {
				return merr
			} else if m != nil {
				return regExpReplace(re, s.Value, args[1])
			}
		}

		// 规范: ToString(searchValue) 走 ToPrimitive(string) —— toString 返回
		// 对象时必须抛 TypeError, 不能静默字符串化 (S15.5.4.11_A1_T15/T16)。
		sv, errv := toPrimitiveToString(args[0])
		if errv != nil {
			return errv
		}
		search := sv.Value
		// 函数回调: replace("pattern", (match) => replacement)
		if object.IsCallable(args[1]) {
			fn := args[1]
			idx := strings.Index(s.Value, search)
			if idx < 0 {
				return s
			}
			matchStr := s.Value[idx : idx+len(search)]
			result := object.CallFunction(fn, object.UndefinedSingleton, object.NewString(matchStr))
			return object.NewString(s.Value[:idx] + toStr(result) + s.Value[idx+len(search):])
		}
		rps, errv := toPrimitiveToString(args[1])
		if errv != nil {
			return errv
		}
		return object.NewString(strings.Replace(s.Value, search, rps.Value, 1))
	}))

	// replaceAll(searchValue, replaceValue | replaceFn)
	p.SetBuiltinProperty("replaceAll", object.NewBuiltinMethod("replaceAll", func(this object.Value, args ...object.Value) object.Value {
		// 规范（2021 修订）: searchValue 的 IsRegExp/flags 检查先于 ToString(this)
		// —— 本用例的 this 是 toString 即抛毒的对象, flags 检查必须先发生
		// (test262 replaceAll/searchValue-flags-no-g-throws)。
		if !requireObjectCoercible(this) {
			return thisTypeError("String", "replaceAll", this)
		}
		if len(args) > 0 && !isUndefinedValue(args[0]) && !isNullValue(args[0]) {
			isRe, errv := isRegExpValue(args[0])
			if errv != nil {
				return errv
			}
			if isRe {
				if re, ok := object.UnwrapPrimitive(args[0]).(*object.RegExp); ok {
					if !re.Global {
						return object.NewErrorWithName("TypeError",
							"String.prototype.replaceAll called with a non-global RegExp argument")
					}
				} else {
					// 泛型对象: flags = ? ToString(? Get(searchValue, "flags"))，须含 "g"
					flags, found, gerr := symbolGetViaChain(args[0], object.GetGlobalSymbol("Symbol.match"))
					_ = flags // IsRegExp 已消费 @@match；这里只走字符串键 "flags"
					if gerr != nil {
						return gerr
					}
					if o, ok := object.UnwrapPrimitive(args[0]).(*object.Object); ok && !found {
						if fv, has := o.GetProperty("flags"); has && !isUndefinedValue(fv) && !isNullValue(fv) {
							fs, errv := toPrimitiveToString(fv)
							if errv != nil {
								return errv
							}
							if !strings.Contains(fs.Value, "g") {
								return object.NewErrorWithName("TypeError",
									"String.prototype.replaceAll called with a non-global RegExp argument")
							}
						}
					}
				}
			}
		}
		if r, done, errv := dispatchSymbolMethod(object.GetGlobalSymbol("Symbol.replace"), object.RegExpProto.(*object.Object), this, args,
			this, argOrUndefined(args, 1)); done || errv != nil {
			if errv != nil {
				return errv
			}
			return r
		}
		s, errv := thisStringCoerced(this, p, "replaceAll")
		if errv != nil {
			return errv
		}
		if len(args) < 2 {
			return s
		}
		// 规范: 用非全局正则做 replaceAll 应抛 TypeError（IsRegExp/flags 检查
		// 已在上方完成）。其余与 replace 同一条 regExpReplace 实现。
		if re, isRe := args[0].(*object.RegExp); isRe {
			if m, merr := getMethodViaSymbol(args[0], object.GetGlobalSymbol("Symbol.replace")); merr != nil {
				return merr
			} else if m != nil {
				if !re.Global {
					return object.NewErrorWithName("TypeError",
						"String.prototype.replaceAll called with a non-global RegExp argument")
				}
				return regExpReplace(re, s.Value, args[1])
			}
		}

		searchStr, errv := toPrimitiveToString(args[0])
		if errv != nil {
			return errv
		}
		search := searchStr.Value
		functional := object.IsCallable(args[1])
		// 规范步骤 9: 非函数式时 replaceValue 的 ToString 在匹配收集之前
		// 执行一次 (毒 toString 即使零匹配也必须抛)。
		var replacement string
		if !functional {
			rps, errv := toPrimitiveToString(args[1])
			if errv != nil {
				return errv
			}
			replacement = rps.Value
		}
		// 规范步骤 10-12: 收集所有匹配位置 (StringIndexOf 循环，空搜索串
		// 时 advanceBy = 1，位置覆盖 0..len(含末尾))。
		input := s.Value
		var positions []int
		if search == "" {
			for i := 0; i <= len(input); i++ {
				positions = append(positions, i)
			}
		} else {
			from := 0
			for from <= len(input) {
				idx := strings.Index(input[from:], search)
				if idx < 0 {
					break
				}
				pos := from + idx
				positions = append(positions, pos)
				from = pos + len(search)
			}
		}
		var result strings.Builder
		last := 0
		for _, pos := range positions {
			if pos < last || pos > len(input) {
				continue
			}
			result.WriteString(input[last:pos])
			if functional {
				fn := args[1]
				replaced := object.CallFunction(fn, object.UndefinedSingleton,
					object.NewString(search), object.NewNumber(float64(pos)), object.NewString(input))
				if thr := callbackThrown(); thr != nil {
					return thr
				}
				rs, errv := toPrimitiveToString(replaced)
				if errv != nil {
					return errv
				}
				result.WriteString(rs.Value)
			} else {
				result.WriteString(expandReplacement(replacement, search, nil, nil, input, pos))
			}
			last = pos + len(search)
		}
		result.WriteString(input[last:])
		return object.NewString(result.String())
	}))

	// repeat(count): 负数抛 RangeError，Infinity 亦为非法长度
	p.SetBuiltinProperty("repeat", object.NewBuiltinMethod("repeat", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "repeat")
		if errv != nil {
			return errv
		}
		// 规范 ToIntegerOrInfinity: abrupt 传播，NaN→0，Infinity→RangeError
		count := 0
		if len(args) > 0 {
			v, errv := toIntE(args[0])
			if errv != nil {
				return errv
			}
			if v >= math.MaxInt64/2 {
				return object.NewErrorWithName("RangeError", "Invalid string length")
			}
			count = int(v)
		}
		if count < 0 {
			return object.NewErrorWithName("RangeError", "Invalid count value: must be non-negative")
		}
		if count > 0 && int64(len(s.Value))*int64(count) > maxStringLength {
			return object.NewErrorWithName("RangeError", "Invalid string length")
		}
		return object.NewString(strings.Repeat(s.Value, count))
	}))

	// padStart(targetLength, padString)
	p.SetBuiltinProperty("padStart", object.NewBuiltinMethod("padStart", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "padStart")
		if errv != nil {
			return errv
		}
		targetLen := 0
		if len(args) > 0 {
			v, errv := toIntE(args[0])
			if errv != nil {
				return errv
			}
			targetLen = int(v)
		}
		padStr := " "
		if len(args) > 1 && !isUndefinedValue(args[1]) {
			ps, errv := toPrimitiveToString(args[1])
			if errv != nil {
				return errv
			}
			padStr = ps.Value
		}
		// 长度以 UTF-16 码元计，不能用 Go 的字节长度
		n := object.UTF16Len(s.Value)
		if targetLen <= n || padStr == "" {
			return s
		}
		padUnit := object.UTF16Len(padStr)
		if padUnit == 0 {
			return s
		}
		need := targetLen - n
		padding := strings.Repeat(padStr, need/padUnit+1)
		padding = object.SliceUTF16(padding, 0, need)
		return object.NewString(padding + s.Value)
	}))

	// padEnd(targetLength, padString)
	p.SetBuiltinProperty("padEnd", object.NewBuiltinMethod("padEnd", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "padEnd")
		if errv != nil {
			return errv
		}
		targetLen := 0
		if len(args) > 0 {
			v, errv := toIntE(args[0])
			if errv != nil {
				return errv
			}
			targetLen = int(v)
		}
		padStr := " "
		if len(args) > 1 && !isUndefinedValue(args[1]) {
			ps, errv := toPrimitiveToString(args[1])
			if errv != nil {
				return errv
			}
			padStr = ps.Value
		}
		n := object.UTF16Len(s.Value)
		if targetLen <= n || padStr == "" {
			return s
		}
		padUnit := object.UTF16Len(padStr)
		if padUnit == 0 {
			return s
		}
		need := targetLen - n
		padding := strings.Repeat(padStr, need/padUnit+1)
		padding = object.SliceUTF16(padding, 0, need)
		return object.NewString(s.Value + padding)
	}))

	// concat(...strings)
	//
	// 注意: concat 的规范算法是 RequireObjectCoercible + ToString, **不是**
	// ThisStringValue —— 两者是**不同的抽象操作**, 混用会直接丢用例:
	//
	//	String.prototype.concat.call(42, "x")  === "42x"   (ToString 强制转换)
	//	({toString(){return "one"}}).concat("two", x) === "onetwoundefined"
	//
	// 后者是 ES5 老用例 (S15.5.4.6_A4_T1), 至今仍在 test262 里; 前者是 ES2015
	// 起的口径。只有 null/undefined 必须抛 TypeError (RequireObjectCoercible)。
	// 我第一次改这里时按 ThisStringValue 收口了, 结果前者挂掉 —— 用例级 diff
	// 抓出来的, 肉眼读代码看不出这两个操作的区别。
	p.SetBuiltinProperty("concat", object.NewBuiltinMethod("concat", func(this object.Value, args ...object.Value) object.Value {
		if !requireObjectCoercible(this) {
			return thisTypeError("String", "concat", this)
		}
		parts := make([]string, 0, len(args)+1)
		s0, errv := toPrimitiveToString(this)
		if errv != nil {
			return errv
		}
		parts = append(parts, s0.Value)
		for _, arg := range args {
			sa, errv := toPrimitiveToString(arg)
			if errv != nil {
				return errv
			}
			parts = append(parts, sa.Value)
		}
		return object.NewString(strings.Join(parts, ""))
	}))

	// toString()
	//
	// this **必须**过 ThisStringValue，不能退化成 toStr(this)：那会造出一条
	// **跨语言边界的无限递归**，Go 侧的递归防御完全拦不住：
	//
	//	ToString(String.prototype)             // object/conversion.go:49
	//	  → CallFunction(obj.toString)         // 跨进 JS 侧
	//	    → String.prototype.toString()      // 旧实现: toStr(this)
	//	      → ToString(String.prototype)     // 跨回 Go 侧, depth **从 0 重算**
	//
	// 关键点在最后一行：object.ToString 的 maxToStringDepth=8 只在**同一侧**
	// 的递归里累加，每绕一圈 JS 边界 depth 都从 0 重新数起，于是计数器永远
	// 到不了阈值。实测一行 `String.prototype.toString()` 就能把进程打挂
	// (fatal error: stack overflow)，built-ins 套件整轮跑批正是被它崩掉。
	//
	// 这类跨边界循环没有"一处防御全覆盖"的解法 —— 必须在**每一侧各自的入口**
	// 做类型校验。规范也正要求如此（见 thisStringValue 的说明）。
	p.SetBuiltinProperty("toString", object.NewBuiltinMethod("toString", func(this object.Value, args ...object.Value) object.Value {
		if s, ok := thisStringValue(this, p); ok {
			return s
		}
		return thisTypeError("String", "toString", this)
	}))

	// toLocaleString(): 规范 22.1.3.27 = ThisStringValue(this) (无 Intl)。
	// 与 toString 同样返回原始字符串, this 校验一致。
	p.SetBuiltinProperty("toLocaleString", object.NewBuiltinMethod("toLocaleString", func(this object.Value, args ...object.Value) object.Value {
		if s, ok := thisStringValue(this, p); ok {
			return s
		}
		return thisTypeError("String", "toLocaleString", this)
	}))

	// valueOf()
	//
	// 与 toString 同款：ThisStringValue 的校验是一样的，崩溃路径也是一样的。
	// 返回值必须是**原始字符串**而非包装对象，故统一走 thisStringValue。
	p.SetBuiltinProperty("valueOf", object.NewBuiltinMethod("valueOf", func(this object.Value, args ...object.Value) object.Value {
		if s, ok := thisStringValue(this, p); ok {
			return s
		}
		return thisTypeError("String", "valueOf", this)
	}))

	// at(index): 支持负索引 (-1 表示最后一个码元)
	p.SetBuiltinProperty("at", object.NewBuiltinMethod("at", func(this object.Value, args ...object.Value) object.Value {
		s, errv := thisStringCoerced(this, p, "at")
		if errv != nil {
			return errv
		}
		idx := int64(0)
		if len(args) > 0 {
			v, errv := toIntE(args[0])
			if errv != nil {
				return errv
			}
			idx = v
		}
		n := int64(object.UTF16Len(s.Value))
		if idx < 0 {
			idx = n + idx
		}
		if idx < 0 || idx >= n {
			return object.UndefinedSingleton
		}
		ch, ok := object.CharAtUTF16(s.Value, int(idx))
		if !ok {
			return object.UndefinedSingleton
		}
		return object.NewString(ch)
	}))

	// match(regexp): 匹配正则表达式，无匹配返回 null
	matchFn := object.NewBuiltinMethod("match", func(this object.Value, args ...object.Value) object.Value {
		// 规范步骤 1: RequireObjectCoercible(this) 必须先于派发（this=undefined
		// 时即便 regexp 带 @@match 也要 TypeError）。
		if !requireObjectCoercible(this) {
			return thisTypeError("String", "match", this)
		}
		// 规范步骤 2: regexp 是对象时先走 @@match 派发（ToString(this) 之前）。
		if r, done, errv := dispatchSymbolMethod(object.GetGlobalSymbol("Symbol.match"), object.RegExpProto.(*object.Object), this, args, this); done || errv != nil {
			if errv != nil {
				return errv
			}
			return r
		}
		s, errv := thisStringCoerced(this, p, "match")
		if errv != nil {
			return errv
		}
		var re *object.RegExp
		var errVal object.Value
		if len(args) == 0 || isUndefinedValue(args[0]) {
			nre, err := object.NewRegExp("", "")
			if err != nil {
				return object.NewErrorWithName("SyntaxError", err.Error())
			}
			re = nre
		} else {
			re, errVal = toRegExpArg(args[0], "")
			if errVal != nil {
				return errVal
			}
		}
		matcher, errv := getMethodViaSymbol(re, object.GetGlobalSymbol("Symbol.match"))
		if errv != nil {
			return errv
		}
		if matcher == nil {
			return object.NewTypeError("RegExp.prototype[Symbol.match] is not a function")
		}
		r := object.CallFunction(matcher, re, object.NewString(s.Value))
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		if r == nil {
			r = object.UndefinedSingleton
		}
		return r
	})
	matchFn.SetFunctionLength(1)
	p.SetBuiltinProperty("match", matchFn)

	// matchAll(regexp)
	matchAllFn := object.NewBuiltinMethod("matchAll", func(this object.Value, args ...object.Value) object.Value {
		if !requireObjectCoercible(this) {
			return thisTypeError("String", "matchAll", this)
		}
		var rxArg object.Value = object.UndefinedSingleton
		if len(args) > 0 {
			rxArg = args[0]
		}
		s, errv := thisStringCoerced(this, p, "matchAll")
		if errv != nil {
			return errv
		}
		if object.IsObjectValue(rxArg) {
			isRe, errv := isRegExpValue(rxArg)
			if errv != nil {
				return errv
			}
			if isRe {
				fv, errv := splitSpecGet(rxArg, "flags")
				if errv != nil {
					return errv
				}
				if isUndefinedValue(fv) || isNullValue(fv) {
					return object.NewTypeError("flags is undefined or null")
				}
				fs, errv := splitSpecToString(fv)
				if errv != nil {
					return errv
				}
				if !strings.Contains(fs, "g") {
					return object.NewTypeError("String.prototype.matchAll called with a non-global RegExp argument")
				}
			}
			matcher, errv := getMethodViaSymbol(rxArg, object.GetGlobalSymbol("Symbol.matchAll"))
			if errv != nil {
				return errv
			}
			if matcher != nil {
				r := object.CallFunction(matcher, rxArg, object.NewString(s.Value))
				if thr := callbackThrown(); thr != nil {
					return thr
				}
				if r == nil {
					r = object.UndefinedSingleton
				}
				return r
			}
		}
		var re *object.RegExp
		if orig, ok := rxArg.(*object.RegExp); ok {
			fl := orig.Flags
			if !strings.Contains(fl, "g") {
				fl += "g"
			}
			nre, err := object.NewRegExp(orig.Pattern, fl)
			if err != nil {
				return object.NewErrorWithName("SyntaxError", err.Error())
			}
			re = nre
		} else if isUndefinedValue(rxArg) {
			nre, err := object.NewRegExp("", "g")
			if err != nil {
				return object.NewErrorWithName("SyntaxError", err.Error())
			}
			re = nre
		} else {
			var errVal object.Value
			re, errVal = toRegExpArg(rxArg, "g")
			if errVal != nil {
				return errVal
			}
		}
		matcher, errv := getMethodViaSymbol(re, object.GetGlobalSymbol("Symbol.matchAll"))
		if errv != nil {
			return errv
		}
		if matcher == nil {
			return object.NewTypeError("RegExp.prototype[Symbol.matchAll] is not a function")
		}
		r := object.CallFunction(matcher, re, object.NewString(s.Value))
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		if r == nil {
			r = object.UndefinedSingleton
		}
		return r
	})
	matchAllFn.SetFunctionLength(1)
	p.SetBuiltinProperty("matchAll", matchAllFn)

	// search(regexp): 返回第一个匹配的码元索引，未找到返回 -1
	searchFn := object.NewBuiltinMethod("search", func(this object.Value, args ...object.Value) object.Value {
		if !requireObjectCoercible(this) {
			return thisTypeError("String", "search", this)
		}
		// 规范步骤 2: regexp 是对象时先走 @@search 派发（ToString(this) 之前）。
		if r, done, errv := dispatchSymbolMethod(object.GetGlobalSymbol("Symbol.search"), object.RegExpProto.(*object.Object), this, args, this); done || errv != nil {
			if errv != nil {
				return errv
			}
			return r
		}
		s, errv := thisStringCoerced(this, p, "search")
		if errv != nil {
			return errv
		}
		var re *object.RegExp
		var errVal object.Value
		if len(args) == 0 || isUndefinedValue(args[0]) {
			nre, err := object.NewRegExp("", "")
			if err != nil {
				return object.NewErrorWithName("SyntaxError", err.Error())
			}
			re = nre
		} else {
			re, errVal = toRegExpArg(args[0], "")
			if errVal != nil {
				return errVal
			}
		}
		matcher, errv := getMethodViaSymbol(re, object.GetGlobalSymbol("Symbol.search"))
		if errv != nil {
			return errv
		}
		if matcher == nil {
			return object.NewTypeError("RegExp.prototype[Symbol.search] is not a function")
		}
		r := object.CallFunction(matcher, re, object.NewString(s.Value))
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		if r == nil {
			r = object.UndefinedSingleton
		}
		return r
	})
	searchFn.SetFunctionLength(1)
	p.SetBuiltinProperty("search", searchFn)

	return p
}

// submatchGroups 从 FindStringSubmatchIndex 的结果中提取捕获组文本。
// 未参与匹配的组返回空串。
func submatchGroups(s string, loc []int) []string {
	groups := make([]string, 0, len(loc)/2)
	for i := 1; i < len(loc)/2; i++ {
		if loc[i*2] >= 0 {
			groups = append(groups, s[loc[i*2]:loc[i*2+1]])
		} else {
			groups = append(groups, "")
		}
	}
	return groups
}

// namedGroupsOfSubexp 结合 SubexpNames 与 FindStringSubmatchIndex 结果
// 提取命名捕获组映射 (供 $<name> 展开)。无命名组时返回 nil —— 此时
// $<...> 按字面量保留。
func namedGroupsOfSubexp(names []string, s string, loc []int) map[string]string {
	has := false
	for _, n := range names {
		if n != "" {
			has = true
			break
		}
	}
	if !has {
		return nil
	}
	m := make(map[string]string)
	for i := 1; i < len(names) && i < len(loc)/2; i++ {
		if names[i] == "" {
			continue
		}
		if loc[i*2] >= 0 {
			m[names[i]] = s[loc[i*2]:loc[i*2+1]]
		} else {
			m[names[i]] = ""
		}
	}
	return m
}

// clampStringIndex 把字符串的索引参数规范化到 [0, n]。
//
// 注意: 与数组索引不同，ECMAScript 的 String.prototype.indexOf/includes/
// startsWith/endsWith 的 position 参数**不支持从末尾倒数** ——
// 规范是 start = min(max(position, 0), length)。
// 只有 at() / slice() 这类方法才把负数当作倒数偏移。
func clampStringIndex(idx int64, n int) int {
	if idx < 0 {
		return 0
	}
	if idx > int64(n) {
		return n
	}
	return int(idx)
}

// utf16IndexOf 在 s 中从码元位置 fromIdx 开始查找 search，返回码元索引。
// 未找到返回 -1。索引以 UTF-16 码元计，与 JavaScript 一致。
func utf16IndexOf(s, search string, fromIdx int) int {
	n := object.UTF16Len(s)
	if fromIdx < 0 {
		fromIdx = 0
	}
	if fromIdx > n {
		fromIdx = n
	}
	if search == "" {
		return fromIdx
	}
	tail := object.SliceUTF16(s, fromIdx, n)
	byteIdx := strings.Index(tail, search)
	if byteIdx < 0 {
		return -1
	}
	return fromIdx + object.UTF16Len(tail[:byteIdx])
}

// utf16LastIndexOf 返回 search 在 s 中出现的、起始位置不超过 fromIdx 的
// 最大码元索引。未找到返回 -1。
//
// 规范: 空 searchString 时返回 min(fromIndex, length)；
// 否则从 min(fromIndex, length-len(search)) 处向前查找，
// 该上界小于 0 时直接返回 -1 (于是 lastIndexOf(s, -1) 恒为 -1)。
func utf16LastIndexOf(s, search string, fromIdx int) int {
	n := object.UTF16Len(s)
	if search == "" {
		if fromIdx > n {
			return n
		}
		if fromIdx < 0 {
			return 0
		}
		return fromIdx
	}
	if fromIdx < 0 {
		return -1
	}
	searchLen := object.UTF16Len(search)
	limit := fromIdx
	if limit > n-searchLen {
		limit = n - searchLen
	}
	if limit < 0 {
		return -1
	}
	head := object.SliceUTF16(s, 0, limit+searchLen)
	byteIdx := strings.LastIndex(head, search)
	if byteIdx < 0 {
		return -1
	}
	return object.UTF16Len(head[:byteIdx])
}

// ===== Default Case Algorithms（SpecialCasing 无条件映射 + Final_Sigma）=====

// isCaseIgnorable 实现 Unicode Case_Ignorable（UAX #21 / 3.13 D138）：
// Mn/Me/Cf/Lm/Sk，或 Word_Break ∈ {MidLetter, MidNumLet, Single_Quote}
// 的标点（ASCII 里即 '.' ':' '\”）。Final_Sigma 判定要跳过这些字符。
func isCaseIgnorable(r rune) bool {
	switch r {
	case 0x002E, 0x003A, 0x0027, 0x00B7, 0x05F4, 0x2027, 0x2024, 0x2018, 0x2019,
		0xFE13, 0xFE52, 0xFE55, 0xFF07, 0xFF0E, 0xFF1A:
		return true
	}
	return unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) ||
		unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Lm, r) ||
		unicode.Is(unicode.Sk, r)
}

// isCased 实现 Cased（3.13 D135）：Ll/Lu/Lt + Other_Cased。
// 其余字母（Lo/Lm）不 Cased —— 这正是 "AΣB" 中 Σ 取 σ 而 "aσ" 判定
// 的关键：Σ 自身是 Lu（Cased），希腊/汉字等 Lo 不是。
func isCased(r rune) bool {
	return unicode.Is(unicode.Ll, r) || unicode.Is(unicode.Lu, r) ||
		unicode.Is(unicode.Lt, r) || unicode.Is(unicode.Other_Lowercase, r) ||
		unicode.Is(unicode.Other_Uppercase, r)
}

// localeToLower 按 Unicode Default Case Algorithms 做小写转换：
// 逐码点查 SpecialCasing 无条件表（İ→i+◌̇），Σ 走 Final_Sigma 条件
// （前向跳过 Case_Ignorable 后存在 Cased 字符则 ς，否则 σ），其余走
// 简单映射。
func localeToLower(s string) string {
	runes := []rune(s)
	var b strings.Builder
	b.Grow(len(s))
	for i, r := range runes {
		if r == 0x03A3 { // GREEK CAPITAL LETTER SIGMA → Final_Sigma 条件
			// Final_Sigma：前向**存在** Cased（跳过 Case_Ignorable）
			// 且后向**不存在** Cased 时取 ς，否则 σ（3.13 R3/R4/R5）。
			final := false
			for j := i - 1; j >= 0; j-- {
				if isCaseIgnorable(runes[j]) {
					continue
				}
				final = isCased(runes[j])
				break
			}
			if final {
				for j := i + 1; j < len(runes); j++ {
					if isCaseIgnorable(runes[j]) {
						continue
					}
					if isCased(runes[j]) {
						final = false
					}
					break
				}
			}
			if final {
				b.WriteRune(0x03C2) // ς
			} else {
				b.WriteRune(0x03C3) // σ
			}
			continue
		}
		if m, ok := specLower[r]; ok {
			b.WriteString(m)
			continue
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

// localeToUpper 按 Default Case Algorithms 做大写转换：无条件表
// （ß→SS、ﬀ→FF 等）优先，其余走简单映射。UpperCase 无 Final_Sigma
// 一类的上下文条件（tr/lt 除外，无 Intl 不做）。
func localeToUpper(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if m, ok := specUpper[r]; ok {
			b.WriteString(m)
			continue
		}
		b.WriteRune(unicode.ToUpper(r))
	}
	return b.String()
}
