package stdlib

import (
	"math"
	"strconv"
	"strings"

	"github.com/14752222/Gox/object"
)

// JSON.stringify 的规范口径实现 (SerializeJSONProperty / SerializeJSONArray /
// SerializeJSONObject, ECMA-262 25.5.2)。
//
// 旧路径直接按 Go 类型分支并绕过 Get/replacer 语序, 导致:
//   - toJSON 在 replacer 之后调用 (规范是先 toJSON 再 replacer);
//   - replacer 的 this 传 nil (规范是 holder, 顶层是只有 "" 属性的 wrapper);
//   - 包装对象 (String/Number/Boolean/BigInt) 未拆包, 输出 undefined;
//   - *object.Proxy (数组/普通对象) 未按 IsArray 分流, 输出 undefined;
//   - 数组按 Elements 直读跳过 getter/length trap;
//   - 对象按 Properties 直读跳过 Get 语义, 属性被 replacer 删除后丢失;
//   - 字符串用 encoding/json 转义 (HTML 转义 + 孤立代理项丢失) 而非规范的
//     QuoteJSONString;
//   - BigInt 不抛 TypeError;
//   - ±Inf 判断写成 >1e308 把最大有限数 1.7976931348623157e308 误判为 null。
//
// 这些是 built-ins/JSON/stringify 的成批失败根因, 统一收口到本文件。

func quoteJSONString(s string) string {
	const hex = "0123456789abcdef"
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(`\u00`)
				b.WriteByte(hex[(r>>4)&0xF])
				b.WriteByte(hex[r&0xF])
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func jsonNumberString(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "null"
	}
	return object.NumberToString(f)
}

// jsonGetChecked 走 Get(holder, key), 并检查访问器/trap 通过回调桥上报的异常。
func jsonGetChecked(holder object.Value, key string) (object.Value, object.Value) {
	if holder == nil {
		return object.UndefinedSingleton, nil
	}
	v, found := holder.GetProperty(key)
	if ev := callbackThrown(); ev != nil {
		return nil, ev
	}
	if !found || v == nil {
		return object.UndefinedSingleton, nil
	}
	return v, nil
}

// jsonToStringArg 实现可传播异常的 ToString(v) (对象走 @@toPrimitive /
// toString/valueOf 协议, Symbol 抛 TypeError, 用户钩子异常原样返回)。
func jsonToStringArg(v object.Value) (string, object.Value) {
	if v == nil {
		v = object.UndefinedSingleton
	}
	if object.IsPrimitiveValue(v) {
		if _, isSym := v.(*object.Symbol); isSym {
			return "", object.NewTypeError("Cannot convert a Symbol value to a string")
		}
		return object.ToString(v), nil
	}
	prim, errv := object.ToPrimitive(v, "string")
	if errv != nil {
		return "", errv
	}
	if _, isSym := prim.(*object.Symbol); isSym {
		return "", object.NewTypeError("Cannot convert a Symbol value to a string")
	}
	return object.ToString(prim), nil
}

// jsonGetV 实现规范 GetV(V, P): 基本类型 BigInt 的属性读取需要以原始值为
// receiver (getter 的 this 是 BigInt 原始值而非原型对象)。
func jsonGetV(v object.Value, name string) (object.Value, bool) {
	if _, isBig := v.(*object.BigInt); isBig {
		proto := object.GetBigIntProto()
		if o, ok := proto.(*object.Object); ok {
			return o.GetPropertyWithReceiver(name, v)
		}
		if proto != nil {
			return proto.GetProperty(name)
		}
		return nil, false
	}
	return v.GetProperty(name)
}

// jsonApplyToJSON 实现 SerializeJSONProperty step 2:
// value 为 Object 或 BigInt 时 GetV(value, "toJSON"), 可调用则以 value 为
// receiver 调用 (参数仅 key)。返回 (新值, 异常)。
func jsonApplyToJSON(v object.Value, key string) (object.Value, object.Value) {
	if v == nil {
		return object.UndefinedSingleton, nil
	}
	_, isBig := v.(*object.BigInt)
	if !isBig && !object.IsObjectLike(v) {
		return v, nil
	}
	tj, found := jsonGetV(v, "toJSON")
	if ev := callbackThrown(); ev != nil {
		return nil, ev
	}
	if !found || tj == nil || tj == object.UndefinedSingleton || !object.IsCallable(tj) {
		return v, nil
	}
	r := object.CallFunction(tj, v, object.NewString(key))
	if ev := callbackThrown(); ev != nil {
		return nil, ev
	}
	if r == nil {
		return object.UndefinedSingleton, nil
	}
	return r, nil
}

func jsonToLength(f float64) int64 {
	if math.IsNaN(f) || f <= 0 {
		return 0
	}
	if math.IsInf(f, 1) || f >= 9007199254740991 {
		return 9007199254740991
	}
	n := int64(math.Trunc(f))
	// 保护: 极端大 length 避免序列化循环挂死 (密实表示实现上限)。
	if n > object.MaxDenseArrayElements {
		n = object.MaxDenseArrayElements
	}
	return n
}

// jsonDescEnumerable 读取 gOPD trap 结果对象上的 enumerable 字段,
// 并检查字段 getter 抛错。
func jsonDescEnumerable(d object.Value) (bool, object.Value) {
	v, found := d.GetProperty("enumerable")
	if ev := callbackThrown(); ev != nil {
		return false, ev
	}
	if !found || v == nil {
		return false, nil
	}
	return v.IsTruthy(), nil
}

// jsonEnumerableKeysChecked 计算对象自有可枚举字符串键 (Proxy 走 ownKeys +
// getOwnPropertyDescriptor trap 并传播异常)。
func jsonEnumerableKeysChecked(v object.Value) ([]string, object.Value) {
	if p, ok := v.(*object.Proxy); ok {
		keys, errV := proxyOwnKeysInvariant(p)
		if errV != nil {
			return nil, errV
		}
		out := make([]string, 0, len(keys))
		for _, kv := range keys {
			ks, isStr := kv.(*object.String)
			if !isStr {
				continue
			}
			d := proxyGetOwnPropertyDescriptor(p, kv)
			if d == nil || d == object.UndefinedSingleton {
				continue
			}
			if errObj, isErr := d.(*object.Error); isErr {
				return nil, errObj
			}
			if !object.IsObjectValue(d) {
				continue
			}
			en, ev := jsonDescEnumerable(d)
			if ev != nil {
				return nil, ev
			}
			if en {
				out = append(out, ks.Value)
			}
		}
		return out, nil
	}
	if ek, ok := v.(interface{ EnumerableOwnKeys() []string }); ok {
		return ek.EnumerableOwnKeys(), nil
	}
	return nil, nil
}

func jsonSerializeProperty(key string, holder object.Value, currentIndent, indent string, replacerArr []string, hasReplacerArray bool, replacerFn object.Value, seen map[object.Value]bool) (string, bool, object.Value) {
	value, ev := jsonGetChecked(holder, key)
	if ev != nil {
		return "", false, ev
	}

	value, ev = jsonApplyToJSON(value, key)
	if ev != nil {
		return "", false, ev
	}

	if replacerFn != nil {
		rv := object.CallFunction(replacerFn, holder, object.NewString(key), value)
		if tev := callbackThrown(); tev != nil {
			return "", false, tev
		}
		if rv == nil {
			value = object.UndefinedSingleton
		} else {
			value = rv
		}
	}

	// step 4: 包装对象拆包 (Number/String 走 ToNumber/ToString, 会调用用户覆写的方法)
	if w, ok := value.(*object.PrimitiveObject); ok {
		switch p := w.Primitive.(type) {
		case *object.Number:
			f, errv := toFloatE(w)
			if errv != nil {
				return "", false, errv
			}
			value = object.NewNumber(f)
		case *object.String:
			s, errv := toStringViaPrimitive(w)
			if errv != nil {
				return "", false, errv
			}
			value = object.NewString(s)
		case *object.Boolean:
			value = p
		case *object.BigInt:
			value = p
		}
	}

	// JSON.rawJSON 产物: [[IsRawJSON]] 内部槽直接输出原始文本 (不再加引号/转义)。
	if rawObj, ok := value.(*object.Object); ok {
		if txt, isRaw := rawObj.RawJSONText(); isRaw {
			return txt, false, nil
		}
	}

	switch val := value.(type) {
	case nil, *object.Undefined:
		return "", false, nil
	case *object.Null:
		return "null", false, nil
	case *object.Boolean:
		if val.Value {
			return "true", false, nil
		}
		return "false", false, nil
	case *object.String:
		return quoteJSONString(val.Value), false, nil
	case *object.Number:
		return jsonNumberString(val.Value), false, nil
	case *object.BigInt:
		return "", false, object.NewTypeError("Do not know how to serialize a BigInt")
	case *object.Symbol:
		return "", false, nil
	}

	// step 10: Object 且不可调用才进入数组/对象序列化; 函数返回 undefined。
	if object.IsCallable(value) {
		return "", false, nil
	}

	isArr, _, errV := jsonReviverIsArray(value)
	if errV != nil {
		return "", false, errV
	}
	if !object.IsObjectLike(value) {
		return "", false, nil
	}
	if isArr {
		return jsonSerializeArray(value, currentIndent, indent, replacerArr, hasReplacerArray, replacerFn, seen)
	}
	return jsonSerializeObject(value, currentIndent, indent, replacerArr, hasReplacerArray, replacerFn, seen)
}

func jsonSerializeArray(value object.Value, currentIndent, indent string, replacerArr []string, hasReplacerArray bool, replacerFn object.Value, seen map[object.Value]bool) (string, bool, object.Value) {
	if seen[value] {
		return "", true, nil
	}
	seen[value] = true
	defer delete(seen, value)

	lv, ev := jsonGetChecked(value, "length")
	if ev != nil {
		return "", false, ev
	}
	lf, convErr := toFloatE(lv)
	if convErr != nil {
		return "", false, convErr
	}
	n := jsonToLength(lf)

	childIndent := currentIndent + indent
	parts := make([]string, 0)
	for i := int64(0); i < n; i++ {
		s, cyc, tv := jsonSerializeProperty(strconv.FormatInt(i, 10), value, childIndent, indent, replacerArr, hasReplacerArray, replacerFn, seen)
		if cyc {
			return "", true, nil
		}
		if tv != nil {
			return "", false, tv
		}
		if s == "" {
			s = "null"
		}
		if indent != "" {
			parts = append(parts, childIndent+s)
		} else {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return "[]", false, nil
	}
	if indent != "" {
		return "[\n" + strings.Join(parts, ",\n") + "\n" + currentIndent + "]", false, nil
	}
	return "[" + strings.Join(parts, ",") + "]", false, nil
}

func jsonSerializeObject(value object.Value, currentIndent, indent string, replacerArr []string, hasReplacerArray bool, replacerFn object.Value, seen map[object.Value]bool) (string, bool, object.Value) {
	if seen[value] {
		return "", true, nil
	}
	seen[value] = true
	defer delete(seen, value)

	var keys []string
	if hasReplacerArray {
		keys = replacerArr
	} else {
		var errV object.Value
		keys, errV = jsonEnumerableKeysChecked(value)
		if errV != nil {
			return "", false, errV
		}
	}

	childIndent := currentIndent + indent
	parts := make([]string, 0)
	for _, k := range keys {
		s, cyc, tv := jsonSerializeProperty(k, value, childIndent, indent, replacerArr, hasReplacerArray, replacerFn, seen)
		if cyc {
			return "", true, nil
		}
		if tv != nil {
			return "", false, tv
		}
		if s == "" {
			continue
		}
		kJSON := quoteJSONString(k)
		if indent != "" {
			parts = append(parts, childIndent+kJSON+": "+s)
		} else {
			parts = append(parts, kJSON+":"+s)
		}
	}
	if len(parts) == 0 {
		return "{}", false, nil
	}
	if indent != "" {
		return "{\n" + strings.Join(parts, ",\n") + "\n" + currentIndent + "}", false, nil
	}
	return "{" + strings.Join(parts, ",") + "}", false, nil
}

// jsonSpaceIndent 解析 JSON.stringify 的 space 参数, 返回缩进串。
func jsonSpaceIndent(v object.Value) (string, object.Value) {
	if v == nil {
		return "", nil
	}
	var numSpace bool
	var f float64
	var strSpace string
	switch s := v.(type) {
	case *object.Number:
		numSpace = true
		f = s.Value
	case *object.String:
		strSpace = s.Value
	case *object.PrimitiveObject:
		switch s.Primitive.(type) {
		case *object.Number:
			nf, errv := toFloatE(s)
			if errv != nil {
				return "", errv
			}
			numSpace = true
			f = nf
		case *object.String:
			ss, errv := toStringViaPrimitive(s)
			if errv != nil {
				return "", errv
			}
			strSpace = ss
		default:
			return "", nil
		}
	default:
		return "", nil
	}
	if numSpace {
		if math.IsNaN(f) {
			return "", nil
		}
		if math.IsInf(f, 0) {
			if f < 0 {
				return "", nil
			}
			f = 10
		}
		t := math.Trunc(f)
		if t <= 0 {
			return "", nil
		}
		if t > 10 {
			t = 10
		}
		return strings.Repeat(" ", int(t)), nil
	}
	if object.UTF16Len(strSpace) > 10 {
		strSpace = object.SliceUTF16(strSpace, 0, 10)
	}
	return strSpace, nil
}
