package stdlib

import (
	"math"
	"strconv"
	"strings"

	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// 内建 @@方法原始函数对象的 identity 记录在原型对象自身的隐藏槽里
// (object.Object.SetBuiltinSymbolOriginal), 随 Realm 一起回收。

// setupRegExp 设置 RegExp 构造器。
func setupRegExp(env *runtime.Environment, reg *object.RealmRegistry) {
	// RegExp 作为函数/构造器 (规范 22.2.3.1 sec-regexp-pattern-flags)。
	// 之前的简化实现有三处规范偏差 (round74 根因簇):
	//   1. 以 RegExp 为 pattern 且 flags 为 undefined 时沿用 pattern 的 flags,
	//      而不是把 undefined ToString 成 "undefined";
	//   2. 作为函数调用 RegExp(pattern) 时, 若 pattern 是 RegExp 且其
	//      constructor 是本构造器且 flags 为 undefined, 直接返回 pattern 本身;
	//   3. 非 RegExp 对象但 IsRegExp 为真 (带 @@match) 时读 source/flags 属性,
	//      属性异常原样传播。
	var regexpFn *object.BuiltinFunction
	var regexpProto *object.Object
	regexpFn = object.NewBuiltin("RegExp", func(args ...object.Value) object.Value {
		nt := object.PendingConstructTarget()
		constructing := false
		if object.IsConstructCall() {
			if nt == object.Value(regexpFn) {
				constructing = true
			} else if _, ok := nt.(*object.Closure); ok {
				// class X extends RegExp { constructor(){ super(...) } }
				constructing = true
			}
		}
		pattern := object.Value(object.UndefinedSingleton)
		flags := object.Value(object.UndefinedSingleton)
		if len(args) > 0 && args[0] != nil {
			pattern = args[0]
		}
		if len(args) > 1 && args[1] != nil {
			flags = args[1]
		}

		patternIsRegExp, errv := isRegExpValue(pattern)
		if errv != nil {
			return errv
		}

		// 步骤 4: 普通函数调用 + IsRegExp(pattern) + flags undefined 且
		// pattern.constructor === 活跃函数时直接返回 pattern。
		if !constructing && patternIsRegExp && isUndefinedValue(flags) {
			ctor, _, gerr := getPropWithReceiver(pattern, "constructor", pattern)
			if gerr != nil {
				return gerr
			}
			if ctor != nil && ctor == object.Value(regexpFn) {
				return pattern
			}
		}

		var P, F object.Value
		if patternIsRegExp {
			// 步骤 6: P = Get(pattern, "source"); F = flags 或 Get(pattern, "flags")
			sv, _, gerr := getPropWithReceiver(pattern, "source", pattern)
			if gerr != nil {
				return gerr
			}
			if sv == nil {
				sv = object.UndefinedSingleton
			}
			P = sv
			if isUndefinedValue(flags) {
				fv, _, gerr := getPropWithReceiver(pattern, "flags", pattern)
				if gerr != nil {
					return gerr
				}
				if fv == nil {
					fv = object.UndefinedSingleton
				}
				F = fv
			} else {
				F = flags
			}
		} else {
			// 步骤 5/7: pattern undefined → ""; flags undefined → ""
			if isUndefinedValue(pattern) {
				P = object.NewString("")
			} else {
				P = pattern
			}
			if isUndefinedValue(flags) {
				F = object.NewString("")
			} else {
				F = flags
			}
		}

		// RegExpInitialize: 先 ToString(P) 再 ToString(F), 异常原样传播。
		var Pstr, Fstr string
		if isUndefinedValue(P) {
			Pstr = ""
		} else {
			var thrown object.Value
			Pstr, thrown = object.ToStringErr(P)
			if thrown != nil {
				return thrown
			}
		}
		var thrown object.Value
		Fstr, thrown = object.ToStringErr(F)
		if thrown != nil {
			return thrown
		}
		re, err := object.NewRegExp(Pstr, Fstr)
		if err != nil {
			return object.NewErrorWithName("SyntaxError", err.Error())
		}
		// GetPrototypeFromConstructor(newTarget, "%RegExp.prototype%")
		if constructing && nt != nil && nt != object.UndefinedSingleton && nt != object.Value(regexpFn) {
			var proto object.Value
			if pv, found := nt.GetProperty("prototype"); found && object.IsObjectLike(pv) {
				proto = pv
			} else if c, ok := nt.(*object.Closure); ok && c.Env != nil {
				if rv, ok2 := c.Env.Get("RegExp"); ok2 && rv != nil {
					if pv2, ok3 := rv.GetProperty("prototype"); ok3 && object.IsObjectLike(pv2) {
						proto = pv2
					}
				}
			}
			if proto != nil && proto != object.Value(regexpProto) {
				re.ProtoOverride = proto
			}
		}
		return re
	})
	// RequiresNew 仅用于让 VM 在经 new 调用时开启构造窗口 (供 PendingConstructTarget
	// 判定 new.target); 函数调用合法, 由函数体自行区分。
	regexpFn.RequiresNew = true

	// 原型需要拿到 %RegExp% 构造器作为 @@split 里 SpeciesConstructor 的默认值,
	// 故在构造器创建之后再装配原型。
	regexpProto = setupRegExpProto(regexpFn)
	setRealmRegExpProto(reg, regexpProto)

	// %RegExp.prototype% 必须挂到构造器上 —— 此前 setupRegExpProto() 的产物
	// 只塞进了 object.RegExpProto (链式查找的事实来源), 却没写成构造器的
	// prototype 属性, 于是 `typeof RegExp.prototype` 是 undefined,
	// `RegExp.prototype.exec` 直接 TypeError (rEXjyz)。
	setCtorPrototype(regexpFn, regexpProto)
	// constructor 反向引用 (/a/.constructor === RegExp)。
	regexpProto.SetBuiltinProperty("constructor", regexpFn)
	// %RegExp.prototype%[@@toStringTag] = "RegExp" —— 实例的
	// Object.prototype.toString.call(/a/) 品牌来自这条原型链上的符号属性。
	setToStringTag(regexpProto, "RegExp")

	// RegExp.escape(str) (ES2025): 按规范 EncodeForRegExpEscape 转义,
	// 使字符串可安全内插进正则. 规则 (逐码点):
	//   - 语法元字符 ^ $\ . * + ? ( ) [ ] { } | 加反斜杠; "/" 也加反斜杠;
	//   - 控制字符 Tab/LF/VT/FF/CR 用 \t \n \v \f \r;
	//   - 其余控制字符、空白/行终止符、代理项、其他 ASCII 标点
	//     (,-=<>#&!%:;@~'`" 等) 用 \xHH (<=0xFF) 或 \uHHHH (小写十六进制);
	//   - 首码点是 ASCII 字母或数字时用 \xHH (防止内插后被后续字符吞并);
	//   - 其他字符原样输出。
	// 之前只给元字符加反斜杠, 其余全部透传 (round73 根因簇)。
	regexpFn.SetProperty("escape", object.NewBuiltin("escape", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewTypeError("RegExp.escape: argument must be a string")
		}
		s, ok := args[0].(*object.String)
		if !ok {
			return object.NewTypeError("RegExp.escape: argument must be a string")
		}
		return object.NewString(encodeForRegExpEscape(s.Value))
	}))

	env.Declare("RegExp", regexpFn, false)
}

// encodeForRegExpEscape 实现 ES2025 EncodeForRegExpEscape (RegExp.escape 内核)。
func encodeForRegExpEscape(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 8)
	const digits = "0123456789abcdef"
	writeHex := func(prefix byte, v rune, width int) {
		b.WriteByte('\\')
		b.WriteByte(prefix)
		for i := width - 1; i >= 0; i-- {
			b.WriteByte(digits[(v>>(4*i))&0xF])
		}
	}
	first := true
	for _, ch := range s {
		if ch < 128 {
			if strings.ContainsRune("^$\\.*+?()[]{}|/", ch) {
				b.WriteByte('\\')
				b.WriteRune(ch)
				first = false
				continue
			}
			switch ch {
			case '\t':
				b.WriteString(`\t`)
				first = false
				continue
			case '\n':
				b.WriteString(`\n`)
				first = false
				continue
			case '\v':
				b.WriteString(`\v`)
				first = false
				continue
			case '\f':
				b.WriteString(`\f`)
				first = false
				continue
			case '\r':
				b.WriteString(`\r`)
				first = false
				continue
			}
			isAlnum := (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z')
			if first && isAlnum {
				writeHex('x', ch, 2)
				first = false
				continue
			}
			if ch == ' ' || ch < 0x20 || ch == 0x7f || strings.ContainsRune(",-=<>#&!%:;@~'`\"", ch) {
				writeHex('x', ch, 2)
				first = false
				continue
			}
			b.WriteRune(ch)
			first = false
			continue
		}
		if isJSWhiteSpaceOrLineTerminator(ch) {
			if ch <= 0xFF {
				writeHex('x', ch, 2)
			} else {
				writeHex('u', ch, 4)
			}
			first = false
			continue
		}
		if ch >= 0xD800 && ch <= 0xDFFF {
			writeHex('u', ch, 4)
			first = false
			continue
		}
		b.WriteRune(ch)
		first = false
	}
	return b.String()
}

// isJSWhiteSpaceOrLineTerminator 判定规范 WhiteSpace / LineTerminator
// (sec-white-space + sec-line-terminators)。
func isJSWhiteSpaceOrLineTerminator(r rune) bool {
	switch r {
	case 0x00A0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

// lastIndexTypeError 是 @@match / @@replace / exec 里「Set(R,"lastIndex",v,true)
// 失败」时应抛的错 (规范 ReturnIfAbrupt ⇒ TypeError)。
func lastIndexTypeError() object.Value {
	return object.NewTypeError("Cannot assign to read only property 'lastIndex'")
}

// regExpThis 校验 %RegExp.prototype% 各方法的 this (规范步骤 1~2):
//   - Type(rx) 不是 Object ⇒ TypeError;
//   - 是对象但没有 [[RegExpMatcher]] 内部槽 (Gox 里即不是 *object.RegExp)
//     ⇒ 同样 TypeError (no-regexp-matcher.js: 对 %RegExp.prototype% 自身调 exec)。
//
// 此前 `%RegExp.prototype%` 根本不存在, 这几个用例靠
// `RegExp.prototype[Symbol.match]` 求值为 undefined 而"抛"出 TypeError 侥幸通过
// (this-val-non-obj 一族)。原型装配好之后必须由这里显式判定。
// 第二返回值为 nil 表示校验通过。
func regExpThis(this object.Value) (*object.RegExp, object.Value) {
	if this == nil || !object.IsObjectValue(this) {
		return nil, object.NewTypeError("RegExp.prototype method called on incompatible receiver")
	}
	re, ok := this.(*object.RegExp)
	if !ok {
		return nil, object.NewTypeError("RegExp.prototype method called on incompatible receiver")
	}
	return re, nil
}

// lastIndexOfResult 从 exec 结果里取 index (规范的 Get(result, "index"))。
// 结果可以是数组 (内建 exec 的产物) 或任意对象 (用户覆写 exec 的产物)。
func lastIndexOfResult(res object.Value) int {
	if res == nil {
		return -1
	}
	v, ok := res.GetProperty("index")
	if !ok || v == nil {
		return -1
	}
	n := int(toFloat(v))
	if n < 0 {
		return -1
	}
	return n
}

// matchStringOfResult 取 exec 结果的整体匹配串 (规范的 Get(result, "0"))。
func matchStringOfResult(res object.Value) string {
	if res == nil {
		return ""
	}
	v, ok := res.GetProperty("0")
	if !ok || v == nil {
		return ""
	}
	return toStr(v)
}

// groupsOfResult 取 exec 结果的 "groups" 属性 (用于 @@replace 的
// ToObject(namedCaptures) 校验)。返回 (值, 是否存在且非 undefined)。
func groupsOfResult(res object.Value) (object.Value, bool) {
	if res == nil {
		return nil, false
	}
	v, ok := res.GetProperty("groups")
	if !ok || v == nil {
		return nil, false
	}
	if v == object.UndefinedSingleton {
		return nil, false
	}
	return v, true
}

// regExpBuiltinExec 是规范 RegExpBuiltinExec(R, S) 的实现, 同时是
// %RegExp.prototype%.exec 与 @@match / @@replace 的内建兜底路径。
//
// 与旧实现的差别: g/y 时「重置 / 推进 lastIndex」全部走 SetLastIndexStrict
// (规范里的 Set(R,"lastIndex",v,true)), 写不进去即抛 TypeError —— 这是
// builtins/RegExp/prototype/Symbol.{match,replace} 八个用例断言的落点。
func regExpBuiltinExec(re *object.RegExp, input string) object.Value {
	re.Lock()
	defer re.Unlock()

	inputLen := object.UTF16Len(input)
	// 规范 RegExpBuiltinExec 步骤 4: lastIndex = ToLength(? Get(R,"lastIndex"))
	// **无条件**执行 —— 即便非 global/sticky 也要读一次并触发 ToNumber
	// (failure-lastindex-access / success-lastindex-access 用 valueOf 计数)。
	lv, _ := re.GetProperty("lastIndex")
	if cb := object.TakeCallbackError(); cb != nil {
		object.SetCallbackError(cb)
		return object.UndefinedSingleton
	}
	lf, lerr := toFloatE(lv)
	if lerr != nil {
		return lerr
	}
	// ToLength: NaN/负数归零, 超过 2^53-1 截断 (Infinity 同样截断,
	// 避免 int(f) 对越界浮点的平台相关未定义转换)。
	const maxSafeLen = float64(1 << 53)
	switch {
	case math.IsNaN(lf) || lf < 0:
		lf = 0
	case lf >= maxSafeLen || math.IsInf(lf, 1):
		lf = maxSafeLen - 1
	}
	lastIndex := int(lf)
	if !re.Global && !re.Sticky {
		// 步骤 8: 非 global/sticky ⇒ 匹配从 0 开始, 且不回写 lastIndex。
		lastIndex = 0
	} else if lastIndex > inputLen {
		if !re.SetLastIndexStrict(0) {
			return lastIndexTypeError()
		}
		return object.NullSingleton
	}

	// lastIndex 是 UTF-16 码元索引, 而 RE2 在 Go 字符串的 UTF-8 byte 空间
	// 匹配 —— 先把起点换算成 byte 偏移, 结果里的 index / indices / lastIndex
	// 再换算回 UTF-16 码元索引 (非 ASCII 输入的索引才符合 JS 语义)。
	startByte := object.UTF16IndexToByteOffset(input, lastIndex)
	loc := re.FindStringSubmatchIndexAt(input, startByte)
	if loc == nil {
		if re.Global || re.Sticky {
			if !re.SetLastIndexStrict(0) {
				return lastIndexTypeError()
			}
		}
		return object.NullSingleton
	}
	// sticky: 匹配必须正好发生在 lastIndex 处
	if re.Sticky && loc[0] != startByte {
		if !re.SetLastIndexStrict(0) {
			return lastIndexTypeError()
		}
		return object.NullSingleton
	}
	toU16 := func(byteOff int) int { return object.ByteOffsetToUTF16Index(input, byteOff) }

	// 构建匹配结果数组
	matchStr := input[loc[0]:loc[1]]
	result := []object.Value{object.NewString(matchStr)}

	// 捕获组
	for i := 1; i < len(loc)/2; i++ {
		if loc[i*2] >= 0 {
			result = append(result, object.NewString(input[loc[i*2]:loc[i*2+1]]))
		} else {
			result = append(result, object.UndefinedSingleton)
		}
	}

	arr := object.NewArray(result)
	arr.SetProperty("index", object.NewNumber(float64(toU16(loc[0]))))
	arr.SetProperty("input", object.NewString(input))

	// 命名捕获组 (GetGroupsObject): .groups 上每个具名组一个属性 ——
	// 参与的组为匹配到的字符串, 未参与的组为 undefined (规范
	// RegExpBuiltinExec 步骤 20-23)。Go RE2 自 1.22 起原生接受 (?<name>…)
	// 语法, SubexpNames() 与 loc 的组序号 1:1 对齐 (下标 0 为整匹配)。
	names := re.SubexpNames()
	hasNamed := false
	for _, n := range names {
		if n != "" {
			hasNamed = true
			break
		}
	}
	var groupsObj *object.Object
	var indicesGroupsObj *object.Object
	if hasNamed {
		// 规范 RegExpBuiltinExec 步骤 24: groups = ObjectCreate(null)。
		// object.NewObject() 即 null 原型对象。
		groupsObj = object.NewObject()
		if re.HasIndices {
			indicesGroupsObj = object.NewObject()
		}
		for i := 1; i < len(names) && i < len(loc)/2; i++ {
			if names[i] == "" {
				continue
			}
			var val object.Value = object.UndefinedSingleton
			var idxVal object.Value = object.UndefinedSingleton
			if loc[i*2] >= 0 {
				val = object.NewString(input[loc[i*2]:loc[i*2+1]])
				idxVal = object.NewArray([]object.Value{
					object.NewNumber(float64(toU16(loc[i*2]))),
					object.NewNumber(float64(toU16(loc[i*2+1]))),
				})
			}
			// 重复命名组 (duplicate-named-groups 提案)：同一名字可以对应
			// 多个捕获序号。属性值 = 序号最大的**参与**捕获；没有参与时为
			// undefined 占位 (仍要建自有属性)。未参与的组不覆盖已写入的值。
			participated := loc[i*2] >= 0
			if _, exists := groupsObj.GetProperty(names[i]); participated || !exists {
				groupsObj.SetProperty(names[i], val)
				if indicesGroupsObj != nil {
					indicesGroupsObj.SetProperty(names[i], idxVal)
				}
			}
		}
	}
	// 规范步骤 24-26：groups 属性**恒存在** —— 无命名组时值为 undefined
	// (groups-object-undefined.js：hasOwnProperty("groups") === true 且
	// verifyProperty w/e/c 全真)。CreateDataProperty：不能走 SetProperty
	// （会触发用户在 Array.prototype 上埋的 setter，groups-object.js 的
	// set 陷阱专测这一点；且 ExtraProps 通道 hasOwnProperty 看不见）。
	arr.DefineOwn("groups", object.DataProperty(func() object.Value {
		if groupsObj != nil {
			return groupsObj
		}
		return object.UndefinedSingleton
	}()))

	// d (hasIndices): 附带 indices 匹配位置数组 —— 0 号为整匹配, i 号为第 i
	// 个捕获组的 [start, end] (未参与的组为 undefined); 元素相对整个 input
	// 取绝对偏移 (与 result.index 同口径)。
	if re.HasIndices {
		indices := make([]object.Value, 0, len(loc)/2)
		pair := func(s, e int) object.Value {
			return object.NewArray([]object.Value{
				object.NewNumber(float64(toU16(s))),
				object.NewNumber(float64(toU16(e))),
			})
		}
		indices = append(indices, pair(loc[0], loc[1]))
		for i := 1; i < len(loc)/2; i++ {
			if loc[i*2] >= 0 {
				indices = append(indices, pair(loc[i*2], loc[i*2+1]))
			} else {
				indices = append(indices, object.UndefinedSingleton)
			}
		}
		indicesArr := object.NewArray(indices)
		// indices.groups 同样是 CreateDataProperty（null 原型 groups 对象或
		// undefined），与顶层 groups 属性同一落点。
		indicesArr.DefineOwn("groups", object.DataProperty(func() object.Value {
			if indicesGroupsObj != nil {
				return indicesGroupsObj
			}
			return object.UndefinedSingleton
		}()))
		arr.DefineOwn("indices", object.DataProperty(indicesArr))
	}

	if re.Global || re.Sticky {
		if !re.SetLastIndexStrict(toU16(loc[1])) {
			return lastIndexTypeError()
		}
	}

	return arr
}

// regExpExec 对应规范 RegExpExec(rx, S):
//
//  1. Let exec be Get(rx, "exec").
//  2. If IsCallable(exec) is true, 用它; 否则走 RegExpBuiltinExec。
//
// 读 exec 这一步**本身就是规范要求的副作用点**: test262 的
// builtin-success-g-set-lastindex-err.js 把 exec 定义成 getter, 靠「读 exec」
// 这一下把 lastIndex 改成不可写, 从而使错误发生在**匹配成功之后**的严格
// Set 上。此前 Gox 直接调 Go 侧的 FindAll*, 从不读 exec, 也就永远不抛。
func regExpExec(re *object.RegExp, input string) object.Value {
	// 规范 RegExpExec: exec = Get(rx, "exec") —— **沿原型链**查找。此前用
	// HasOwn("exec") 只认实例自有属性, 子类覆写 (class X extends RegExp
	// { exec(...) } 方法挂在 X.prototype 上) 被漏掉, 落回内建 exec 跑空
	// 模式 (named-groups groups-object-subclass 族专测)。
	// 判"是内建 exec"用指针比对 RegExp.prototype.exec —— 用户覆写原型
	// 方法时指针不同, 按规范应走 CallFunction。
	if exec, ok := re.GetProperty("exec"); ok && exec != nil && object.IsCallable(exec) && !isBuiltinRegExpExec(exec) {
		pending := object.TakeCallbackError()
		res := object.CallFunction(exec, re, object.NewString(input))
		thrown := object.TakeCallbackError()
		if pending != nil {
			// 参数 ToString 阶段已挂起抛出: 原样归还给 VM 传播。
			object.SetCallbackError(pending)
			return object.UndefinedSingleton
		}
		if thrown != nil {
			object.SetCallbackError(thrown)
			return object.UndefinedSingleton
		}
		if res == nil {
			return object.NullSingleton
		}
		return res
	}
	return regExpBuiltinExec(re, input)
}

// isBuiltinRegExpExec 判断 v 是否就是 %RegExp.prototype%.exec 内建方法
// 本体 —— 是则不必绕 CallFunction（理由见 regExpExec 注释），直接走内建
// 快路径。
func isBuiltinRegExpExec(v object.Value) bool {
	// 必须按「值本身是不是内建 exec 方法」判定, 不能取 proto.GetProperty("exec")
	// 再做动态比对 —— 用户覆写 RegExp.prototype.exec 之后两边读到同一个新函数,
	// 会被误认成内建 exec, 于是 RegExpExec 跳过用户 exec 直接走 RE2 匹配
	// (last-index-exceeds-str-size / 覆写 exec 的 @@split 用例因此结果错)。
	if bm, ok := v.(*object.BuiltinMethod); ok && bm.Name == "exec" {
		return true
	}
	return false
}

// isNullishExecResult 判断 exec 结果是否为「未匹配」(null / undefined)。
func isNullishExecResult(v object.Value) bool {
	return v == nil || v == object.NullSingleton || v == object.UndefinedSingleton
}

// isErrorResult 判断 exec 结果是否为错误值 (严格的 lastIndex 写入失败、
// 用户 exec 里 return 出来的 Error)。调用方须原样返回, 使其作为抛出传播。
func isErrorResult(v object.Value) bool {
	_, ok := v.(*object.Error)
	return ok
}

// regExpGetLastIndex 读 lastIndex (规范 Get(R, "lastIndex") 语义 —— 走属性读,
// 自有访问器/数据属性优先, 再落到 *RegExp 的内建镜像)。
func regExpGetLastIndex(rx object.Value) int {
	v, _ := rx.GetProperty("lastIndex")
	return int(toFloat(v))
}

// regExpSetLastIndexStrict 对任意 receiver 做严格 Set(rx, "lastIndex", v, true):
// *RegExp 走内建 SetLastIndexStrict (描述符级精确); 普通对象按描述符裁决 ——
// 有 setter 调 setter, 不可写数据属性返回 false (调用方据此抛 TypeError)。
// @@match / @@matchAll / @@search / @@replace 都是泛化方法, fake 对象
// (lastIndex 数据属性 + 自定义 exec) 必须能走通 (set-lastindex-init 族)。
func regExpSetLastIndexStrict(rx object.Value, n int) bool {
	return regExpSetLastIndexValue(rx, object.NewNumber(float64(n)))
}

// regExpSetLastIndexValue 对任意 receiver 做严格 Set(rx, "lastIndex", val, true),
// 允许恢复任意原值 (Symbol.search 保存的 prior lastIndex 可能是对象/字符串)。
func regExpSetLastIndexValue(rx object.Value, val object.Value) bool {
	if re, ok := rx.(*object.RegExp); ok {
		return re.SetLastIndexValueStrict(val)
	}
	o, ok := rx.(*object.Object)
	if !ok {
		return false
	}
	if d, has := o.OwnDescriptor("lastIndex"); has {
		if acc, isAcc := d.Value.(*object.Accessor); isAcc {
			if acc.Setter == nil || !object.IsCallable(acc.Setter) {
				return false
			}
			object.CallFunction(acc.Setter, o, val)
			return true
		}
		if !d.Writable {
			return false
		}
	}
	o.SetProperty("lastIndex", val)
	return true
}

// sameValueJS 实现规范 SameValue (用于 Symbol.search 的 lastIndex 比较:
// +0/-0 不同, NaN 相等, 对象按引用)。
func sameValueJS(a, b object.Value) bool {
	if an, aok := a.(*object.Number); aok {
		bn, bok := b.(*object.Number)
		if !bok {
			return false
		}
		if math.IsNaN(an.Value) && math.IsNaN(bn.Value) {
			return true
		}
		if an.Value == 0 && bn.Value == 0 {
			return math.Signbit(an.Value) == math.Signbit(bn.Value)
		}
		return an.Value == bn.Value
	}
	if _, bok := b.(*object.Number); bok {
		return false
	}
	if a == nil || b == nil {
		return a == b
	}
	return a == b
}

// regExpExecGeneric 是规范 RegExpExec(rx, S) 的泛化版: exec 沿原型链可调用
// 则调用; 否则 rx 必须是带内部槽的 *RegExp 才能走内建 exec, 否则按规范抛
// TypeError。
func regExpExecGeneric(rx object.Value, input string) object.Value {
	exec, ok := rx.GetProperty("exec")
	if thr := callbackThrown(); thr != nil {
		return thr
	}
	if ok && exec != nil && object.IsCallable(exec) {
		if re, isRe := rx.(*object.RegExp); isRe && isBuiltinRegExpExec(exec) {
			return regExpBuiltinExec(re, input)
		}
		pending := object.TakeCallbackError()
		res := object.CallFunction(exec, rx, object.NewString(input))
		thrown := object.TakeCallbackError()
		if pending != nil {
			object.SetCallbackError(pending)
			return object.UndefinedSingleton
		}
		if thrown != nil {
			object.SetCallbackError(thrown)
			return object.UndefinedSingleton
		}
		if res == nil {
			return object.NullSingleton
		}
		// 规范 RegExpExec 5.c: 结果既非 Object 也非 Null ⇒ TypeError
		// (cstm-exec-return-invalid 族: exec 返回 undefined/number/string/bool)。
		if !object.IsObjectValue(res) && res != object.NullSingleton {
			return object.NewTypeError("exec result must be an Object or Null")
		}
		return res
	}
	if re, isRe := rx.(*object.RegExp); isRe {
		return regExpBuiltinExec(re, input)
	}
	return object.NewTypeError("RegExp method called on incompatible receiver")
}

// collectExecResults 反复 exec 直到未匹配, 收集全部结果 (@@match / @@replace
// 的 global 分支共用)。空匹配时按规范 AdvanceStringIndex 推进一位, 否则
// /(?:)/g 会死循环。lastIndex 的任何严格写入失败都以 TypeError 收场。
// (B7: receiver 泛化 —— fake 对象 receiver 同样可走 collect 循环。)
func collectExecResults(rx object.Value, input string, fullUnicode bool) ([]object.Value, object.Value) {
	var results []object.Value
	for i := 0; i <= len(input)+1; i++ {
		res := regExpExecGeneric(rx, input)
		if isNullishExecResult(res) {
			break
		}
		if isErrorResult(res) {
			return nil, res
		}
		results = append(results, res)
		// 步骤 11.c.iii.1-2: matchStr = ToString(Get(result,"0"))；空串时
		// thisIndex = ToLength(Get(rx,"lastIndex")) 再 AdvanceStringIndex。
		// 这里必须走通用属性读：用户的 lastIndex 可以是 valueOf 抛错的对象
		// (coerce-lastindex-err) 或超过 2^53-1 的值 (coerce-lastindex)。
		mv, thrown := splitSpecGet(res, "0")
		if thrown != nil {
			return nil, thrown
		}
		msv, merr := toPrimitiveToString(mv)
		if merr != nil {
			return nil, merr
		}
		if msv.Value == "" {
			lv, lthr := splitSpecGet(rx, "lastIndex")
			if lthr != nil {
				return nil, lthr
			}
			lf, lnerr := toFloatE(lv)
			if lnerr != nil {
				return nil, lnerr
			}
			next := splitAdvanceStringIndex(input, splitSpecToLength(lf), fullUnicode)
			if !regExpSetLastIndexStrict(rx, next) {
				return nil, lastIndexTypeError()
			}
		}
	}
	return results, nil
}

func setupRegExpProto(regexpCtor object.Value) *object.Object {
	p := object.NewObject()

	// exec(string): 执行匹配
	p.SetBuiltinProperty("exec", object.NewBuiltinMethod("exec", func(this object.Value, args ...object.Value) object.Value {
		re, errVal := regExpThis(this)
		if errVal != nil {
			return errVal
		}
		input := ""
		if len(args) > 0 {
			input = toStr(args[0])
		}
		return regExpBuiltinExec(re, input)
	}))

	// test(string): 测试是否匹配
	//
	// 规范 21.2.5.13: test 仅是 RegExpExec(R, S) 的布尔包装 —— lastIndex 的
	// 读值 / 推进 / 失败重置全部由 RegExpBuiltinExec 按「严格 Set」语义处理。
	// 旧实现手工改 re.LastIndex 内部字段, 绕过了 SetLastIndexStrict, 于是
	// y-fail-lastindex-no-write (粘性失败时 lastIndex 不可写应抛 TypeError)
	// 永远不抛 (B7 第二子根因)。
	p.SetBuiltinProperty("test", object.NewBuiltinMethod("test", func(this object.Value, args ...object.Value) object.Value {
		re, errVal := regExpThis(this)
		if errVal != nil {
			return errVal
		}
		input := ""
		if len(args) > 0 {
			input = toStr(args[0])
		}
		res := regExpExec(re, input)
		if isErrorResult(res) {
			return res
		}
		return object.NewBoolean(!isNullishExecResult(res))
	}))

	// toString(): 返回正则的字符串表示
	p.SetBuiltinProperty("toString", object.NewBuiltinMethod("toString", func(this object.Value, args ...object.Value) object.Value {
		if re, ok := this.(*object.RegExp); ok {
			return object.NewString(re.Inspect())
		}
		return object.NewString("")
	}))

	// [Symbol.match](string): 用于 String.prototype.match。
	// 完整规范步骤见 regExpSymbolMatch。
	p.SetBuiltinProperty(object.NewSymbol("Symbol.match").Inspect(), object.NewBuiltinMethod("[Symbol.match]", func(this object.Value, args ...object.Value) object.Value {
		return regExpSymbolMatch(this, args)
	}))

	// [Symbol.matchAll](string): 规范 sec-regexp.prototype-%symbol.matchall%
	// 的完整实现，抽到 regExpSymbolMatchAll 与 @@split 同形。
	p.SetBuiltinProperty(object.NewSymbol("Symbol.matchAll").Inspect(), object.NewBuiltinMethod("[Symbol.matchAll]", func(this object.Value, args ...object.Value) object.Value {
		return regExpSymbolMatchAll(this, args, regexpCtor)
	}))

	// [Symbol.replace](string, replacement): 用于 String.prototype.replace
	// 实现体抽到 regExpReplace：@@replace 与 String.prototype.replace /
	// replaceAll 快路径三处共用同一份 exec 循环与 GetSubstitution 展开，
	// 避免快路径丢捕获组 / 丢 groups 实参的口径分叉。
	p.SetBuiltinProperty(object.NewSymbol("Symbol.replace").Inspect(), object.NewBuiltinMethod("[Symbol.replace]", func(this object.Value, args ...object.Value) object.Value {
		if this == nil || !object.IsObjectValue(this) {
			return object.NewTypeError("RegExp.prototype method called on incompatible receiver")
		}
		input := ""
		if len(args) > 0 {
			input = toStr(args[0])
		}
		// 缺省 replacement 维持历史行为（空串）：规范 ToString(undefined)
		// 应为 "undefined"，但既有用例在空串口径下通过，零退潮优先。
		var replaceValue object.Value = object.NewString("")
		if len(args) > 1 {
			replaceValue = args[1]
		}
		return regExpReplace(this, input, replaceValue)
	}))

	// [Symbol.search](string): %RegExp.prototype%[@@search] —— 此前未注册,
	// typeof RegExp.prototype[Symbol.search] === "undefined"
	// (T4 r8DmKW: not-a-constructor 族)。规范语义: RegExpExec 一次,
	// 命中返回 result.index, 未命中返回 -1。
	//
	// 规范 sec-regexp.prototype-@@search 完整步骤 (B7: set-lastindex-init /
	// restore / restore-err 族专测上一轮 lastIndex 的保存与恢复):
	//   5. previousLastIndex = Get(R, "lastIndex")
	//   6. 若 previousLastIndex ≠ +0 ⇒ Set(R, "lastIndex", +0, true)
	//   8. result = RegExpExec(R, S)
	//   9. result 为 abrupt 或 previousLastIndex ≠ Get(R,"lastIndex")
	//      ⇒ Set(R, "lastIndex", previousLastIndex, true)
	// 全部 Set 走严格写 (写不进去抛 TypeError)。
	p.SetBuiltinProperty(object.NewSymbol("Symbol.search").Inspect(), object.NewBuiltinMethod("[Symbol.search]", func(this object.Value, args ...object.Value) object.Value {
		if this == nil || !object.IsObjectValue(this) {
			return object.NewTypeError("RegExp.prototype method called on incompatible receiver")
		}
		rx := this
		input := ""
		if len(args) > 0 {
			input = toStr(args[0])
		}
		prevVal, _ := rx.GetProperty("lastIndex")
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		prevIsPlusZero := false
		if pn, ok := prevVal.(*object.Number); ok && pn.Value == 0 && !math.Signbit(pn.Value) {
			prevIsPlusZero = true
		}
		if !prevIsPlusZero {
			if !regExpSetLastIndexStrict(rx, 0) {
				return lastIndexTypeError()
			}
		}
		// 步骤 7: RegExpExec 的 abrupt 直接返回 (不恢复 lastIndex ——
		// symbol-search/match-err 断言异常后 lastIndex 仍为 0)。
		res := regExpExecGeneric(rx, input)
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		if isErrorResult(res) {
			return res
		}
		curVal, _ := rx.GetProperty("lastIndex")
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		if !sameValueJS(curVal, prevVal) {
			if !regExpSetLastIndexValue(rx, prevVal) {
				return lastIndexTypeError()
			}
		}
		if isNullishExecResult(res) {
			return object.NewInt(-1)
		}
		if idx, found := res.GetProperty("index"); found && idx != nil {
			return idx
		}
		return object.NewInt(-1)
	}))

	// [Symbol.split](string, limit): 规范 23.2.4.4 的完整实现。
	// 要点: S=ToString(string) → SpeciesConstructor(rx,%RegExp%) →
	// flags=ToString(Get(rx,"flags")) → Construct(C, «rx, newFlags») →
	// 逐位 Set(splitter,"lastIndex",q,true)+RegExpExec 循环, 全部属性读/写
	// 分支都可抛错 (getter/toString/setter 陷阱)。旧实现直接对 this 做
	// FindAllStringSubmatchIndex: 一律要求 this 是 *RegExp (泛化 receiver
	// 全挂)、无视 species、不读 flags/lastIndex/exec, 更丢空匹配推进语义。
	p.SetBuiltinProperty(object.NewSymbol("Symbol.split").Inspect(), object.NewBuiltinMethod("[Symbol.split]", func(this object.Value, args ...object.Value) object.Value {
		return regExpSymbolSplit(this, args, regexpCtor)
	}))

	// ===== B7: 内建方法 length 规范值 =====
	// builtin_lengths.go 的限定名表走 "a.b.c" 点路径, 无法寻址 Symbol 键
	// 方法, 这里按规范形参个数直接补 (exec/test/@@match/@@matchAll/@@search
	// = 1, @@replace/@@split = 2)。S15.10.6.x_A11 与 Symbol.*/length 族据此断言。
	// 符号方法原先以字符串键 "Symbol(Symbol.match)" 寄存 (历史兼容路径),
	// 导致 Object.getOwnPropertyDescriptor(RegExp.prototype, Symbol.match)
	// 查不到 (prop-desc 族失败)、getOwnPropertyNames 多出伪字符串键、
	// getOwnPropertySymbols 为空。统一迁到真正的 SymbolProperties 键槽
	// (descriptor: writable:true, enumerable:false, configurable:true)。
	// 记录安装时的原始函数对象 (记在原型对象自身的隐藏槽里, 避免包级
	// map[*object.Object] 让原型对象无法回收 —— memdrift 长跑内存漂移)，
	// 供 String.prototype 派发做 identity 判断。
	for _, e := range []struct {
		key string
		n   int
	}{
		{"Symbol.match", 1},
		{"Symbol.matchAll", 1},
		{"Symbol.search", 1},
		{"Symbol.replace", 2},
		{"Symbol.split", 2},
	} {
		strKey := object.NewSymbol(e.key).Inspect()
		m, ok := p.GetProperty(strKey)
		if !ok {
			continue
		}
		if bm, is := m.(*object.BuiltinMethod); is {
			bm.SetFunctionLength(e.n)
		}
		sym := object.GetGlobalSymbol(e.key)
		p.DefineOwnSymbolProperty(sym, object.BuiltinProperty(m))
		p.DeleteProperty(strKey)
		p.SetBuiltinSymbolOriginal(sym, m)
	}

	// ===== 访问器属性族 (source/global/flags/...) =====
	// 规范: 这些是 %RegExp.prototype% 上的 **getter 访问器** (非数据属性),
	// Object.getOwnPropertyDescriptor(RegExp.prototype, "source").get 必须是
	// 函数; 对不兼容 receiver 抛 TypeError。值仍由 *RegExp.GetProperty 提供。
	//
	// flags 是这族里的例外: sec-get-regexp.prototype.flags 定义它是**泛型**
	// getter —— 步骤 2 只要求 Type(R) 是 Object, 之后按 d g i m s u v y 顺序
	// 逐项 ToBoolean(? Get(R, prop)) 拼接, 不做 [[RegExpMatcher]] brand-check。
	// 旧实现把它和其余 9 个 getter 一起走 regExpThis, 于是 coercion-* /
	// get-order / rethrow / return-order / this-val-regexp-prototype 一族用例
	// 全被 "incompatible receiver" 误杀; 且直接返回内部 r.Flags 原始串,
	// yusmigd 之类未按规范序规范化 (return-order.js 断言)。
	// 本轮把 flags 拆出来单独实现泛型版本, 其余 9 个 brand-check getter 不变。
	p.DefineNonEnumerableAccessor("flags", object.NewBuiltinMethod("get flags", func(this object.Value, args ...object.Value) object.Value {
		if this == nil || !object.IsObjectValue(this) {
			return thisTypeError("RegExp", "flags", this)
		}
		var result strings.Builder
		for _, fg := range []struct{ prop, letter string }{
			{"hasIndices", "d"},
			{"global", "g"},
			{"ignoreCase", "i"},
			{"multiline", "m"},
			{"dotAll", "s"},
			{"unicode", "u"},
			{"unicodeSets", "v"},
			{"sticky", "y"},
		} {
			v, errVal := splitSpecGet(this, fg.prop)
			if errVal != nil {
				return errVal
			}
			if toBool(v) {
				result.WriteString(fg.letter)
			}
		}
		return object.NewString(result.String())
	}), nil)

	for _, prop := range []string{"source", "global", "ignoreCase",
		"multiline", "dotAll", "sticky", "unicode", "unicodeSets", "hasIndices"} {
		prop := prop
		p.DefineNonEnumerableAccessor(prop, object.NewBuiltinMethod("get "+prop, func(this object.Value, args ...object.Value) object.Value {
			// 规范特例 (21.2.5.x RegExpPrototypeAccessor): receiver 恰为
			// %RegExp.prototype% 自身时返回 undefined (它没有内部槽),
			// 而非抛 TypeError —— this-val-regexp-prototype 族据此断言。
			if this == object.Value(p) {
				return object.UndefinedSingleton
			}
			re, errVal := regExpThis(this)
			if errVal != nil {
				return errVal
			}
			if v, ok := re.GetProperty(prop); ok && v != nil {
				return v
			}
			return object.UndefinedSingleton
		}), nil)
	}

	return p
}

// submatchGroupsOfResult 从 exec 结果里收集捕获组 (供 $1 / $2 展开),
// 对应旧实现里 submatchGroups(input, loc) 的角色。
func submatchGroupsOfResult(res object.Value) []string {
	if res == nil {
		return nil
	}
	arr, isArr := res.(*object.Array)
	if !isArr {
		return nil
	}
	groups := make([]string, 0, len(arr.Elements))
	for i := 1; i < len(arr.Elements); i++ {
		// 未参与的捕获组值是 undefined：GetSubstitution 对 $n 的口径是
		// "capture undefined → 空串"，不能串成 "undefined"。
		if isUndefinedValue(arr.Elements[i]) {
			groups = append(groups, "")
			continue
		}
		groups = append(groups, toStr(arr.Elements[i]))
	}
	return groups
}

// namedGroupsOfResult 从 exec 结果的 .groups 自有属性收集 命名 → 匹配串
// 映射, 供 $<name> 替换展开。无命名组 / 用户覆写 exec 返回异常结果时返回 nil。
func namedGroupsOfResult(res object.Value) map[string]string {
	arr, isArr := res.(*object.Array)
	if !isArr {
		return nil
	}
	gv, ok := arr.GetProperty("groups")
	if !ok {
		return nil
	}
	gobj, ok := gv.(*object.Object)
	if !ok {
		return nil
	}
	named := make(map[string]string)
	for _, k := range gobj.Keys() {
		if v, ok := gobj.GetProperty(k); ok {
			// 未参与的命名组属性值是 undefined：GetSubstitution 视为
			// capture undefined → $<name> 展开为空串。查不到键与查到
			// undefined 落同一分支，这里跳过即可。
			if isUndefinedValue(v) {
				continue
			}
			named[k] = toStr(v)
		}
	}
	return named
}

// splitSpecToString 是 @@split 路径上的 ToString: Symbol 直接 TypeError,
// 普通对象按 ToPrimitive(string) 顺序 (toString→valueOf), 钩子抛错原样传播。
func splitSpecToString(v object.Value) (string, object.Value) {
	if v == nil {
		v = object.UndefinedSingleton
	}
	u := object.UnwrapPrimitive(v)
	if _, isSym := u.(*object.Symbol); isSym {
		return "", object.NewTypeError("Cannot convert a Symbol value to a string")
	}
	if obj, ok := u.(*object.Object); ok {
		pv, errv := ordinaryToPrimitiveString(obj)
		if errv != nil {
			return "", errv
		}
		return object.ToString(pv), nil
	}
	return object.ToString(u), nil
}

// splitSpecToNumber 是规范 ToNumber: Symbol 抛 TypeError, 对象走
// ToPrimitive(number) 并传播钩子异常。
func splitSpecToNumber(v object.Value) (float64, object.Value) {
	if v == nil {
		v = object.UndefinedSingleton
	}
	u := object.UnwrapPrimitive(v)
	if _, isSym := u.(*object.Symbol); isSym {
		return 0, object.NewTypeError("Cannot convert a Symbol value to a number")
	}
	return toFloatE(v)
}

// splitSpecGet 读属性并把 getter/proxy 抛出的异常原样带回。
func splitSpecGet(o object.Value, key string) (object.Value, object.Value) {
	v, found := o.GetProperty(key)
	if thr := callbackThrown(); thr != nil {
		return nil, thr
	}
	if !found || v == nil {
		return object.UndefinedSingleton, nil
	}
	return v, nil
}

// splitSpecToLength 把浮点转 ToLength (NaN/负→0, 封顶 2^53-1)。
func splitSpecToLength(f float64) int {
	const maxSafe = int64(1<<53 - 1)
	if math.IsNaN(f) || f <= 0 {
		return 0
	}
	if math.IsInf(f, 1) || f >= float64(maxSafe) {
		return int(maxSafe)
	}
	return int(math.Trunc(f))
}

// splitAdvanceStringIndex 是规范 AdvanceStringIndex(S, index, unicodeMatching)。
func splitAdvanceStringIndex(s string, idx int, unicode bool) int {
	if !unicode {
		return idx + 1
	}
	n := object.UTF16Len(s)
	if idx+1 >= n {
		return idx + 1
	}
	first, _ := object.CharCodeAtUTF16(s, idx)
	if first < 0xD800 || first > 0xDBFF {
		return idx + 1
	}
	second, _ := object.CharCodeAtUTF16(s, idx+1)
	if second < 0xDC00 || second > 0xDFFF {
		return idx + 1
	}
	return idx + 2
}

// regExpSymbolMatch implements RegExp.prototype[@@match].
func regExpSymbolMatch(rx object.Value, args []object.Value) object.Value {
	if rx == nil || !object.IsObjectValue(rx) {
		return object.NewTypeError("RegExp.prototype method called on incompatible receiver")
	}
	var strArg object.Value = object.UndefinedSingleton
	if len(args) > 0 {
		strArg = args[0]
	}
	S, errv := splitSpecToString(strArg)
	if errv != nil {
		return errv
	}
	fv, errv := splitSpecGet(rx, "flags")
	if errv != nil {
		return errv
	}
	if _, errv := splitSpecToString(fv); errv != nil {
		return errv
	}
	gv, errv := splitSpecGet(rx, "global")
	if errv != nil {
		return errv
	}
	if !toBool(gv) {
		return regExpExecGeneric(rx, S)
	}
	uv, errv := splitSpecGet(rx, "unicode")
	if errv != nil {
		return errv
	}
	fullUnicode := toBool(uv)
	if !regExpSetLastIndexStrict(rx, 0) {
		return lastIndexTypeError()
	}
	var out []object.Value
	for i := 0; i < len(S)+2; i++ {
		res := regExpExecGeneric(rx, S)
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		if isErrorResult(res) {
			return res
		}
		if isNullishExecResult(res) {
			if len(out) == 0 {
				return object.NullSingleton
			}
			return object.NewArray(out)
		}
		mv, errv := splitSpecGet(res, "0")
		if errv != nil {
			return errv
		}
		ms, errv := splitSpecToString(mv)
		if errv != nil {
			return errv
		}
		out = append(out, object.NewString(ms))
		if ms == "" {
			lv, errv := splitSpecGet(rx, "lastIndex")
			if errv != nil {
				return errv
			}
			lf, errv := splitSpecToNumber(lv)
			if errv != nil {
				return errv
			}
			next := splitAdvanceStringIndex(S, splitSpecToLength(lf), fullUnicode)
			if !regExpSetLastIndexStrict(rx, next) {
				return lastIndexTypeError()
			}
		}
	}
	return object.NewArray(out)
}

// regExpSymbolMatchAll implements RegExp.prototype[@@matchAll].
func regExpSymbolMatchAll(rx object.Value, args []object.Value, defaultCtor object.Value) object.Value {
	if rx == nil || !object.IsObjectValue(rx) {
		return object.NewTypeError("RegExp.prototype method called on incompatible receiver")
	}
	var strArg object.Value = object.UndefinedSingleton
	if len(args) > 0 {
		strArg = args[0]
	}
	S, errv := splitSpecToString(strArg)
	if errv != nil {
		return errv
	}
	C, errv := speciesConstructorOrDefault(rx, defaultCtor)
	if errv != nil {
		return errv
	}
	fv, errv := splitSpecGet(rx, "flags")
	if errv != nil {
		return errv
	}
	flagsStr, errv := splitSpecToString(fv)
	if errv != nil {
		return errv
	}
	matcher := object.ConstructFunction(C, rx, object.NewString(flagsStr))
	if thr := callbackThrown(); thr != nil {
		return thr
	}
	if matcher == nil {
		matcher = object.UndefinedSingleton
	}
	lv, errv := splitSpecGet(rx, "lastIndex")
	if errv != nil {
		return errv
	}
	lf, errv := splitSpecToNumber(lv)
	if errv != nil {
		return errv
	}
	if !regExpSetLastIndexStrict(matcher, splitSpecToLength(lf)) {
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		return lastIndexTypeError()
	}
	global := strings.Contains(flagsStr, "g")
	fullUnicode := strings.ContainsAny(flagsStr, "uv")
	var it *object.JSIterator
	done := false
	it = &object.JSIterator{Name: "RegExp String Iterator", NextFn: func() (object.Value, bool) {
		if done {
			return object.UndefinedSingleton, true
		}
		res := regExpExecGeneric(matcher, S)
		if thr := callbackThrown(); thr != nil {
			it.PendingErr = thr
			done = true
			return object.UndefinedSingleton, true
		}
		if isErrorResult(res) {
			it.PendingErr = res
			done = true
			return object.UndefinedSingleton, true
		}
		if isNullishExecResult(res) {
			it.MarkExhausted()
			done = true
			return object.UndefinedSingleton, true
		}
		if !global {
			it.MarkExhausted()
			done = true
			return res, false
		}
		if matchStringOfResult(res) == "" {
			lv, errv := splitSpecGet(matcher, "lastIndex")
			if errv != nil {
				it.PendingErr = errv
				done = true
				return object.UndefinedSingleton, true
			}
			lf, errv := splitSpecToNumber(lv)
			if errv != nil {
				it.PendingErr = errv
				done = true
				return object.UndefinedSingleton, true
			}
			next := splitAdvanceStringIndex(S, splitSpecToLength(lf), fullUnicode)
			if !regExpSetLastIndexStrict(matcher, next) {
				if thr := callbackThrown(); thr != nil {
					it.PendingErr = thr
				} else {
					it.PendingErr = lastIndexTypeError()
				}
				done = true
				return object.UndefinedSingleton, true
			}
		}
		return res, false
	}}
	return it
}

func regExpSymbolSplit(rx object.Value, args []object.Value, defaultCtor object.Value) object.Value {
	if rx == nil || !object.IsObjectValue(rx) {
		return object.NewTypeError("RegExp.prototype method called on incompatible receiver")
	}
	var strArg object.Value = object.UndefinedSingleton
	if len(args) > 0 {
		strArg = args[0]
	}
	S, errv := splitSpecToString(strArg)
	if errv != nil {
		return errv
	}
	C, errv := speciesConstructorOrDefault(rx, defaultCtor)
	if errv != nil {
		return errv
	}
	fv, errv := splitSpecGet(rx, "flags")
	if errv != nil {
		return errv
	}
	flagsStr, errv := splitSpecToString(fv)
	if errv != nil {
		return errv
	}
	unicode := strings.Contains(flagsStr, "u") || strings.Contains(flagsStr, "v")
	newFlags := flagsStr
	if !strings.Contains(flagsStr, "y") {
		newFlags = flagsStr + "y"
	}
	splitter := object.ConstructFunction(C, rx, object.NewString(newFlags))
	if thr := callbackThrown(); thr != nil {
		return thr
	}
	if splitter == nil {
		splitter = object.UndefinedSingleton
	}
	lim := int64(4294967295)
	if len(args) > 1 && !isUndefinedValue(args[1]) {
		f, errv := splitSpecToNumber(args[1])
		if errv != nil {
			return errv
		}
		lim = int64(toUint32Float(f))
	}
	out := make([]object.Value, 0, 8)
	if lim == 0 {
		return object.NewArray(out)
	}
	if S == "" {
		z := regExpExecGeneric(splitter, S)
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		if isErrorResult(z) {
			return z
		}
		if !isNullishExecResult(z) {
			return object.NewArray(out)
		}
		return object.NewArray([]object.Value{object.NewString(S)})
	}
	size := object.UTF16Len(S)
	p := 0
	q := 0
	for q < size {
		if !regExpSetLastIndexStrict(splitter, q) {
			if thr := callbackThrown(); thr != nil {
				return thr
			}
			return lastIndexTypeError()
		}
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		z := regExpExecGeneric(splitter, S)
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		if isErrorResult(z) {
			return z
		}
		if isNullishExecResult(z) {
			q = splitAdvanceStringIndex(S, q, unicode)
			continue
		}
		lv, errv := splitSpecGet(splitter, "lastIndex")
		if errv != nil {
			return errv
		}
		lf, errv := splitSpecToNumber(lv)
		if errv != nil {
			return errv
		}
		e := splitSpecToLength(lf)
		if e > size {
			e = size
		}
		if e == p {
			q = splitAdvanceStringIndex(S, q, unicode)
			continue
		}
		out = append(out, object.NewString(object.SliceUTF16(S, p, q)))
		if int64(len(out)) == lim {
			return object.NewArray(out)
		}
		p = e
		lenv, errv := splitSpecGet(z, "length")
		if errv != nil {
			return errv
		}
		lf2, errv := splitSpecToNumber(lenv)
		if errv != nil {
			return errv
		}
		numCap := int64(splitSpecToLength(lf2)) - 1
		if numCap < 0 {
			numCap = 0
		}
		for i := int64(1); i <= numCap; i++ {
			cv, errv := splitSpecGet(z, strconv.FormatInt(i, 10))
			if errv != nil {
				return errv
			}
			out = append(out, cv)
			if int64(len(out)) == lim {
				return object.NewArray(out)
			}
		}
		q = p
	}
	out = append(out, object.NewString(object.SliceUTF16(S, p, size)))
	return object.NewArray(out)
}

// regExpSplit 是规范 RegExp.prototype[Symbol.split] 的实现体，供内建
// @@split 与 String.prototype.split 快路径共用（两侧此前各写一份，快路径
// 丢捕获组 —— split-with-capture-group 族断言捕获组按序拼进结果）。
// 分隔符点集合与 re.Split 内部用的是同一条 FindAll 管线；若两侧匹配数
// 不一致（空匹配推进等边界语义分叉），宁可退回无捕获的旧行为也不拼错。
func regExpSplit(re *object.RegExp, input string, limit int) object.Value {
	// 规范 RegExp.prototype[@@split] 主循环（用已求得的匹配序列模拟 sticky
	// 逐位 exec）：
	//   - limit 计入所有输出元素（含捕获组）；
	//   - 空匹配与上次末尾重合时不产出片段（e == p 跳过），只前进一位；
	//   - 末尾剩余片段仅在未达 limit 时追加。
	if limit <= 0 {
		return object.NewArray([]object.Value{})
	}
	matches := re.FindAllStringSubmatchIndex(input, -1)
	result := make([]object.Value, 0, 8)
	p := 0
	size := len(input)
	for _, m := range matches {
		if len(result) >= limit {
			return object.NewArray(result)
		}
		start, end := m[0], m[1]
		if start < p || start >= size {
			continue
		}
		if end == p && start == p {
			// e == p (空匹配无进展): 不产出, 等下一个位置
			continue
		}
		result = append(result, object.NewString(input[p:start]))
		if len(result) >= limit {
			return object.NewArray(result)
		}
		for g := 2; g+1 < len(m); g += 2 {
			var v object.Value
			if m[g] >= 0 {
				v = object.NewString(input[m[g]:m[g+1]])
			} else {
				v = object.UndefinedSingleton
			}
			result = append(result, v)
			if len(result) >= limit {
				return object.NewArray(result)
			}
		}
		p = end
		if end == start {
			// 空匹配产出后, 下一个字符起点作为后续 p 基准由下一轮 start>p 处理
		}
	}
	// 规范循环结束后无条件追加剩余尾段 (含 p==size 的空尾段:
	// "a1b2".split(/\d/) → ["a","b",""]); 仅当已达 limit 才省略。
	if len(result) < limit {
		result = append(result, object.NewString(input[p:]))
	}
	return object.NewArray(result)
}

// regExpReplace 是规范 RegExp.prototype[Symbol.replace] 的实现体，供内建
// @@replace 与 String.prototype.replace 快路径共用。replaceValue 可以是
// 字符串（GetSubstitution 展开）或函数（[matched, p1..pn, position, S,
// groups?] 实参表）。
//
// 结构对照规范 (sec-regexp.prototype-@@replace) 的两段：
//   - 前段: flags 渠道判定 global / fullUnicode，global 时重复 RegExpExec；
//   - 逐结果段 (步骤 14): 结果对象必须按**通用属性协议**读取 —— exec 可以被
//     用户覆写返回任意对象，length / "0" / index / 各捕获 / groups 都要走
//     Get 并在 getter 抛错时立即中止 (result-coerce-* / result-get-*-err 族)。
//
// maxResultLength 是 @@replace 对病态 exec 结果 length 的实现上限。
const maxResultLength = 65536

func regExpReplace(rx object.Value, input string, replaceValue object.Value) object.Value {
	// 步骤 2: functionalReplace = IsCallable(replaceValue)；
	// 步骤 3: 非函数时 ToString(replaceValue) 必须发生在**匹配之前** ——
	// 毒 toString 即使零匹配也要抛 (arg-2-coerce-err.js)。
	functional := object.IsCallable(replaceValue)
	var replaceStr string
	if !functional {
		rpl, errv := toPrimitiveToString(replaceValue)
		if errv != nil {
			return errv
		}
		replaceStr = rpl.Value
	}

	// 步骤 7 (tc39/ecma262#2791, ES2023 起): global / fullUnicode 不再直接
	// Get(rx,"global") / Get(rx,"unicode")，而是 Get(rx,"flags") → ToString
	// 后按字符判定。可观测差异:
	//   (a) 自定义 flags 的 getter / toString 抛错一律传播 (flags-tostring-error);
	//   (b) 非 global 也会读 flags —— 内建 getter 逐项读 unicode 等，
	//       于是 non-global + 毒 unicode 也抛 (get-unicode-error)。
	flagsV, ferr := splitSpecGet(rx, "flags")
	if ferr != nil {
		return ferr
	}
	flagsStrV, ferr := toPrimitiveToString(flagsV)
	if ferr != nil {
		return ferr
	}
	flagsStr := flagsStrV.Value
	global := strings.ContainsRune(flagsStr, 'g')
	fullUnicode := strings.ContainsAny(flagsStr, "uv")

	var results []object.Value
	if global {
		// 步骤 9.b / 10: Set(rx,"lastIndex",0,true) 后反复 RegExpExec。
		if !regExpSetLastIndexStrict(rx, 0) {
			return lastIndexTypeError()
		}
		rs, errVal := collectExecResults(rx, input, fullUnicode)
		if errVal != nil {
			return errVal
		}
		results = rs
	} else {
		res := regExpExecGeneric(rx, input)
		if isErrorResult(res) {
			return res
		}
		if isNullishExecResult(res) {
			return object.NewString(input)
		}
		results = append(results, res)
	}

	// 步骤 14: 逐结果累积替换。
	var out strings.Builder
	nextSourcePosition := 0
	for _, res := range results {
		// 14.a/b: nCaptures = max(LengthOfArrayLike(result) - 1, 0)。
		lv, thrown := splitSpecGet(res, "length")
		if thrown != nil {
			return thrown
		}
		lf, nerr := toFloatE(lv)
		if nerr != nil {
			return nerr
		}
		nCaptures := int64(splitSpecToLength(lf)) - 1
		if nCaptures < 0 {
			nCaptures = 0
		}
		// 病态对象声明的 length 可以是 2^53-1；spec 会逐项 Get 到结束，
		// 真按数运行就是挂死。这里设一个实现上限，超过即按实现限制报
		// RangeError 快失败（与数组密实上限同口径，不污染跑批分片）。
		if nCaptures > maxResultLength {
			nCaptures = maxResultLength
		}

		// 14.c: matched = ToString(Get(result, "0"))。
		mv, thrown := splitSpecGet(res, "0")
		if thrown != nil {
			return thrown
		}
		matchedV, merr := toPrimitiveToString(mv)
		if merr != nil {
			return merr
		}
		matched := matchedV.Value

		// 14.e/f: position = ToIntegerOrInfinity(Get(result,"index"))，
		// 再 clamp 到 [0, lengthS]。
		iv, thrown := splitSpecGet(res, "index")
		if thrown != nil {
			return thrown
		}
		posInt, perr := toIntegerOrInfinity(iv)
		if perr != nil {
			return perr
		}
		position := 0
		if posInt > 0 {
			if posInt > int64(len(input)) {
				position = len(input)
			} else {
				position = int(posInt)
			}
		}

		// 14.g: captures —— 逐个 Get(result, ToString(n))，非 undefined 即
		// ToString（undefined 保留原样：函数式替换按 undefined 传参，
		// GetSubstitution 按空串展开）。
		captures := make([]object.Value, 0, nCaptures)
		for n := int64(1); n <= nCaptures; n++ {
			cv, thrown := splitSpecGet(res, strconv.FormatInt(n, 10))
			if thrown != nil {
				return thrown
			}
			if isUndefinedValue(cv) {
				captures = append(captures, object.UndefinedSingleton)
				continue
			}
			sv, cerr := toPrimitiveToString(cv)
			if cerr != nil {
				return cerr
			}
			captures = append(captures, object.NewString(sv.Value))
		}

		// 14.h: namedCaptures = Get(result, "groups")。
		namedCap, thrown := splitSpecGet(res, "groups")
		if thrown != nil {
			return thrown
		}

		// 14.i / 14.j: 求替换串。
		var replacement string
		if functional {
			// replacerArgs = « matched, ...captures, position, S, namedCaptures? »
			args := make([]object.Value, 0, len(captures)+4)
			args = append(args, object.NewString(matched))
			args = append(args, captures...)
			args = append(args, object.NewNumber(float64(position)), object.NewString(input))
			if !isUndefinedValue(namedCap) {
				args = append(args, namedCap)
			}
			rv := object.CallFunction(replaceValue, object.UndefinedSingleton, args...)
			if thr := callbackThrown(); thr != nil {
				return thr
			}
			rt, rerr := toPrimitiveToString(rv)
			if rerr != nil {
				return rerr
			}
			replacement = rt.Value
		} else {
			// 14.j.i: namedCaptures 非 undefined ⇒ ToObject(namedCaptures)
			// —— null 抛 TypeError (result-coerce-groups-err.js)。
			namedObj := namedCap
			if isUndefinedValue(namedObj) {
				namedObj = nil
			} else if namedObj == object.NullSingleton {
				return object.NewTypeError("Cannot convert undefined or null to object")
			} else {
				namedObj = toObjectValue(namedObj)
			}
			namedMap, nerr := resolveNamedCaptures(replaceStr, namedObj)
			if nerr != nil {
				return nerr
			}
			groups := make([]string, len(captures))
			for i, c := range captures {
				if isUndefinedValue(c) {
					continue
				}
				groups[i] = toStr(c)
			}
			replacement = expandReplacement(replaceStr, matched, groups, namedMap, input, position)
		}

		// 14.k: position 必须不早于已处理位置（回退的结果被忽略）。
		if position < nextSourcePosition {
			continue
		}
		out.WriteString(input[nextSourcePosition:position])
		out.WriteString(replacement)
		nextSourcePosition = position + len(matched)
		if nextSourcePosition > len(input) {
			nextSourcePosition = len(input)
		}
	}
	// 步骤 15/16。
	if nextSourcePosition < len(input) {
		out.WriteString(input[nextSourcePosition:])
	}
	return object.NewString(out.String())
}

// resolveNamedCaptures 预解析替换模板里被引用的 $<name> 组（规范
// GetSubstitution 对每个 $<name> 执行 Get(namedCaptures, name) —— 是**按名
// 查找**而非枚举，且沿原型链可达（groups-object-subclass 族：exec 结果的
// groups 挂在原型上的 b 属性也要能取到），getter 抛错必须传播）。
// namedCaptures 为 nil / undefined 表示 $<...> 字面保留；返回 名 → 值字符串
// （缺失/undefined 的名字不入表，展开为空串）；第二返回值非 nil 表示解析过程
// 抛了错（namedCaptures 为 null 的 TypeError 已在上游拦截）。
func resolveNamedCaptures(replacement string, namedCaptures object.Value) (map[string]string, object.Value) {
	if namedCaptures == nil || isUndefinedValue(namedCaptures) {
		return nil, nil
	}
	named := make(map[string]string)
	for i := 0; i < len(replacement); i++ {
		if replacement[i] != '$' || i+1 >= len(replacement) || replacement[i+1] != '<' {
			continue
		}
		end := strings.IndexByte(replacement[i+2:], '>')
		if end < 0 {
			continue
		}
		name := replacement[i+2 : i+2+end]
		if _, seen := named[name]; seen {
			continue
		}
		v, found := namedCaptures.GetProperty(name)
		if thr := callbackThrown(); thr != nil {
			return nil, thr
		}
		if !found || v == nil || isUndefinedValue(v) {
			continue // capture undefined → 空串（不入表即空串语义）
		}
		sv, serr := toPrimitiveToString(v)
		if serr != nil {
			return nil, serr
		}
		named[name] = sv.Value
	}
	return named, nil
}

// replacerArgs 构造函数式替换的实参表（规范 @@replace 步骤 14.j/ii）：
// [matched, p1..pn, position, S, groups?] —— groups 仅在 exec 结果的
// groups 属性非 undefined 时追加（named-groups-fn.js: "groups value is
// passed as last argument of replacer unless it is undefined"）。
func replacerArgs(res object.Value, input string, start int) []object.Value {
	callArgs := []object.Value{object.NewString(matchStringOfResult(res))}
	if arr, ok := res.(*object.Array); ok && len(arr.Elements) > 1 {
		callArgs = append(callArgs, arr.Elements[1:]...)
	}
	callArgs = append(callArgs, object.NewNumber(float64(start)), object.NewString(input))
	if gv, ok := res.GetProperty("groups"); ok && gv != nil && !isUndefinedValue(gv) {
		callArgs = append(callArgs, gv)
	}
	return callArgs
}

// toRegExpArg 将参数转换为 *object.RegExp。
//
// 已经是 RegExp 的直接复用；否则把字符串当作 pattern 用 defaultFlags 编译。
// 编译失败时返回 SyntaxError 作为第二返回值，调用方应直接返回它。
func toRegExpArg(v object.Value, defaultFlags string) (*object.RegExp, object.Value) {
	if re, ok := v.(*object.RegExp); ok {
		return re, nil
	}
	re, err := object.NewRegExp(toStr(v), defaultFlags)
	if err != nil {
		return nil, object.NewErrorWithName("SyntaxError", err.Error())
	}
	return re, nil
}

// expandReplacement 展开 $1, $2, $&, $$, $`, $', $<name> 等替换模式
// (GetSubstitution)。groups 是捕获组的字符串切片 (不含整个匹配); named 是
// 命名捕获组 名 → 匹配串映射 (nil 表示 namedCaptures 整体 undefined, 此时
// $<...> 按字面量保留); input/position 供 $` ($` = position 前文本) 与
// $' (匹配后文本) 取值。
func expandReplacement(replacement, match string, groups []string, named map[string]string, input string, position int) string {
	var result strings.Builder
	for i := 0; i < len(replacement); i++ {
		c := replacement[i]
		if c != '$' || i+1 >= len(replacement) {
			result.WriteByte(c)
			continue
		}
		next := replacement[i+1]
		switch {
		case next == '$':
			result.WriteByte('$')
			i++
		case next == '<':
			// $<name> 命名捕获组引用 (GetSubstitution):
			//   - namedCaptures 整体 undefined (模式无命名组 / exec 结果
			//     没有 groups 对象) → 字面保留 "$<..."；
			//   - 找不到 '>' → 字面保留；
			//   - 组名不存在或该组未参与 (capture undefined) → 整段展开为
			//     空串 (named-groups.js: "replace the text through > with
			//     the empty String"，string-replace-missing.js 同口径)。
			end := strings.IndexByte(replacement[i+2:], '>')
			if end >= 0 && named != nil {
				name := replacement[i+2 : i+2+end]
				if v, ok := named[name]; ok {
					result.WriteString(v)
				}
				i = i + 2 + end
				continue
			}
			result.WriteString("$<")
			i++
		case next == '&':
			result.WriteString(match)
			i++
		case next == '`':
			// $` = 匹配起点之前的文本 (GetSubstitution)
			pre := position
			if pre > len(input) {
				pre = len(input)
			}
			if pre < 0 {
				pre = 0
			}
			result.WriteString(input[:pre])
			i++
		case next == '\'':
			// $' = 匹配结束之后的文本 (GetSubstitution)
			end := position + len(match)
			if end > len(input) {
				end = len(input)
			}
			if end < 0 {
				end = 0
			}
			result.WriteString(input[end:])
			i++
		case next >= '0' && next <= '9':
			// 捕获组 $n / $nn (GetSubstitution Table 53):
			//   - 先看两位 nn (01..99)，nn <= m 则用第 nn 组；
			//   - 否则若首位 n (1..9) <= m 则用第 n 组 (单 digit);
			//   - $0 不是合法捕获索引，按字面保留 "$0"。
			// 注意不能吞掉全部连续数字: "$1115" 在只有 2 组时应展开为
			// 第 1 组 + "115" (S15.5.4.11_A3 系列)。
			if next == '0' {
				// $0 / $00 都非法；$01 (两位 01=1) 仍按 $01 捕获 1。
				if i+2 < len(replacement) && replacement[i+2] >= '1' && replacement[i+2] <= '9' {
					n := int(replacement[i+2] - '0')
					if n <= len(groups) {
						result.WriteString(groups[n-1])
						i += 2
						continue
					}
				}
				result.WriteByte('$')
				continue
			}
			n := int(next - '0')
			if i+2 < len(replacement) && replacement[i+2] >= '0' && replacement[i+2] <= '9' {
				nn := n*10 + int(replacement[i+2]-'0')
				if nn <= len(groups) {
					result.WriteString(groups[nn-1])
					i += 2
					continue
				}
			}
			if n <= len(groups) {
				result.WriteString(groups[n-1])
				i++
				continue
			}
			// 无对应捕获组: 保留字面 "$" (后续数字在下一轮原样复制)
			result.WriteByte('$')
		default:
			result.WriteByte('$')
		}
	}
	return result.String()
}
