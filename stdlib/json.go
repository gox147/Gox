package stdlib

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/14752222/Gox/object"
)

// setupJSON 创建 JSON 对象。
func setupJSON() *object.Object {
	j := object.NewObject()

	j.SetBuiltinProperty("stringify", object.NewBuiltin("stringify", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.UndefinedSingleton
		}
		val := args[0]

		// 解析 replacer 参数 (ES 规范 JSON.stringify step 4):
		// 4a. IsCallable(replacer) → ReplacerFunction
		// 4b. 否则 IsArray(replacer) → 构建 PropertyList:
		//     LengthOfArrayLike 读 length (getter 抛错须传播),
		//     逐索引 ? Get(replacer, k) (getter 抛错须传播),
		//     只保留 String/Number 及其包装对象 (StringData/NumberData),
		//     undefined / 其他类型忽略, 且去重。
		// hasReplacerArray 必须独立于 replacerArr 是否有元素 —— 空数组
		// replacer 意味着 PropertyList 为空, 对象序列化为 "{}" 而非全量。
		var replacerArr []string
		var hasReplacerArray bool
		var replacerFn object.Value
		if len(args) > 1 {
			r := args[1]
			if object.IsCallable(r) {
				replacerFn = r
			} else if object.IsObjectValue(r) {
				isArr := false
				if p, isProxy := r.(*object.Proxy); isProxy && (p.IsRevoked || p.Target == nil) {
					return object.NewErrorWithName("TypeError", "Cannot perform 'IsArray' on a proxy that has been revoked")
				}
				// IsArray 对 Proxy 递归看 target；revoked 已在上面拦下。
				isArr = object.IsArrayValue(r)
				if isArr {
					hasReplacerArray = true
					// LengthOfArrayLike: ? Get(replacer, "length")。
					lv, hasLen := r.GetProperty("length")
					if thrown := callbackThrown(); thrown != nil {
						return thrown
					}
					var n int64
					if hasLen && lv != nil {
						if _, isSym := lv.(*object.Symbol); isSym {
							return object.NewTypeError("Cannot convert a Symbol value to a number")
						}
						if isObjectValue(lv) {
							f, nerr := toNumberViaPrimitive(lv)
							if nerr != nil {
								return nerr
							}
							n = toLength(object.NewNumber(f))
						} else {
							n = toLength(lv)
						}
					}
					if n > object.MaxDenseArrayElements {
						n = object.MaxDenseArrayElements
					}
					seen := map[string]bool{}
					for k := int64(0); k < n; k++ {
						elem, _ := r.GetProperty(strconv.Itoa(int(k)))
						if thrown := callbackThrown(); thrown != nil {
							return thrown
						}
						if elem == nil || isUndefinedValue(elem) || isNullValue(elem) {
							continue
						}
						var item string
						switch e := elem.(type) {
						case *object.String:
							item = e.Value
						case *object.Number:
							item = object.NumberToString(e.Value)
						case *object.PrimitiveObject:
							// StringData / NumberData 包装对象走 ToString；
							// Boolean/Symbol 包装对象规范上忽略。
							switch e.Type() {
							case object.STRING_OBJ, object.NUMBER_OBJ:
								item = toStr(e)
							default:
								continue
							}
						default:
							continue
						}
						if !seen[item] {
							seen[item] = true
							replacerArr = append(replacerArr, item)
						}
					}
				}
			}
		}

		// 解析 space 参数 (ToIntegerOrInfinity 截断; Number/String 包装对象
		// 按规范 ToNumber/ToString, 调用用户覆写的 valueOf/toString)
		var indent string
		if len(args) > 2 {
			ind, spErr := jsonSpaceIndent(args[2])
			if spErr != nil {
				return spErr
			}
			indent = ind
		}

		// 循环引用检测: 规范要求抛 TypeError。检测放在序列化递归内部
		// (路径栈 seen) —— 静态 hasCycle 只能查初始值, toJSON/replacer
		// 动态返回的环形结构 (value-tojson-*-circular /
		// replacer-function-*-circular 族) 此前漏检, 无限递归直至挂死。
		// 规范 step 9: wrapper 是普通可扩展对象, 自有 "" 属性为数据属性
		// (用 CreateDataProperty 语义绕过 Object.prototype 上的同名 setter)。
		wrapper := object.NewPlainObject()
		wrapper.DefineOwn("", object.PropertyDescriptor{
			Value: val, Writable: true, Enumerable: true, Configurable: true,
		})
		result, cyc, tv := jsonSerializeProperty("", wrapper, "", indent, replacerArr, hasReplacerArray, replacerFn,
			map[object.Value]bool{})
		if tv != nil {
			return tv // replacer/toJSON 的用户异常如实上抛
		}
		if cyc {
			return object.NewErrorWithName("TypeError", "Converting circular structure to JSON")
		}
		if result == "" {
			return object.UndefinedSingleton
		}
		return object.NewString(result)
	}))

	// JSON.rawJSON(text) (ES2024) 与 isRawJSON:
	// 规范用 [[IsRawJSON]] 内部槽承载原始 JSON 文本 (不可见属性), 此处经
	// object.Object 的 rawJSONText 槽实现 —— 不再挂可见标记属性, 因此
	// getOwnPropertyNames(rawJSON) === ["rawJSON"], 原型为 null, 对象冻结。
	j.SetBuiltinProperty("rawJSON", object.NewBuiltin("rawJSON", func(args ...object.Value) object.Value {
		var arg object.Value = object.UndefinedSingleton
		if len(args) > 0 {
			arg = args[0]
		}
		text, errv := jsonToStringArg(arg)
		if errv != nil {
			return errv
		}
		isRawWS := func(c byte) bool {
			return c == 0x09 || c == 0x0A || c == 0x0D || c == 0x20
		}
		if text == "" || isRawWS(text[0]) || isRawWS(text[len(text)-1]) {
			return object.NewErrorWithName("SyntaxError", "JSON.rawJSON: argument is not valid JSON")
		}
		if _, err := parseOrderedJSON(text); err != nil {
			return object.NewErrorWithName("SyntaxError", "JSON.rawJSON: argument is not valid JSON")
		}
		if text[0] == '{' || text[0] == '[' {
			return object.NewErrorWithName("SyntaxError", "JSON.rawJSON: argument must be a primitive JSON value")
		}
		obj := object.NewPlainObject()
		obj.Proto = object.NullSingleton
		obj.DefineOwn("rawJSON", object.PropertyDescriptor{
			Value:        object.NewString(text),
			Writable:     false,
			Enumerable:   true,
			Configurable: false,
		})
		obj.Extensible = false
		obj.SetRawJSONText(text)
		return obj
	}))
	j.SetBuiltinProperty("isRawJSON", object.NewBuiltin("isRawJSON", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.FalseSingleton
		}
		obj, ok := args[0].(*object.Object)
		if !ok {
			return object.FalseSingleton
		}
		_, isRaw := obj.RawJSONText()
		return object.NewBoolean(isRaw)
	}))

	j.SetBuiltinProperty("parse", object.NewBuiltin("parse", func(args ...object.Value) object.Value {
		// 规范 step 1: Let JText be ? ToString(text)。
		// 缺参按 undefined 处理 (ToString → "undefined" → SyntaxError); Symbol 抛
		// TypeError; 对象经 @@toPrimitive/toString/valueOf, 用户钩子异常传播。
		var arg object.Value = object.UndefinedSingleton
		if len(args) > 0 {
			arg = args[0]
		}
		text, textErr := jsonToStringArg(arg)
		if textErr != nil {
			return textErr
		}
		// 用保持键顺序的解析器: encoding/json 直接解析进 map 会让属性顺序
		// 随机化，导致 JSON.stringify(JSON.parse(x)) 与 x 的键顺序不一致。
		ordered, perr := parseOrderedJSON(text)
		if perr != nil {
			// 用 NewErrorWithName 保证 e.name === "SyntaxError"。
			// 旧实现把 "SyntaxError" 拼进了 message，name 仍是 "Error"。
			return object.NewErrorWithName("SyntaxError", perr.Error())
		}
		result := orderedToValue(ordered)
		// 支持 reviver 函数
		if len(args) > 1 && object.IsCallable(args[1]) {
			// wrapper 是普通可扩展对象, 自有 "" 属性经 CreateDataProperty
			// 创建 (绕过 Object.prototype 上的同名 setter)。
			holder := object.NewPlainObject()
			holder.DefineOwn("", object.PropertyDescriptor{
				Value: result, Writable: true, Enumerable: true, Configurable: true,
			})
			result = applyReviver(args[1], holder, "")
		}
		return result
	}))

	return j
}

// jsonReviverIsArray 按规范 IsArray (7.2.2) 判定 reviver 内部化路径:
// Proxy 沿 [[ProxyTarget]] 链解包, 任一层已撤销 ([[ProxyHandler]] 为 null /
// IsRevoked) 抛 TypeError —— InternalizeJSONProperty step 2a 的 `? IsArray`
// 是 revoked proxy 在 revive 路径上的唯一出口
// (JSON/parse/revived-proxy-revoked 族, T5 r8dXes 残差收口)。
// 返回 (是否数组, 最终解包到的底层值, 抛出的错误值)。
func jsonReviverIsArray(v object.Value) (bool, object.Value, object.Value) {
	for {
		if p, ok := v.(*object.Proxy); ok {
			if p.IsRevoked || p.Handler == nil {
				return false, nil, object.NewErrorWithName("TypeError",
					"Cannot perform 'IsArray' on a proxy that has been revoked")
			}
			v = p.Target
			continue
		}
		_, isArr := v.(*object.Array)
		return isArr, v, nil
	}
}

// jsonReviverDelete 实现 InternalizeJSONProperty 的 ? val.[[Delete]](P):
// 在原值 (可能是 Proxy) 上做删除, deleteProperty trap 抛出的异常原样返回;
// 返回 false (不可配置属性删不掉) 按规范忽略, 不算异常。
func jsonReviverDelete(val object.Value, key string) object.Value {
	for {
		p, ok := val.(*object.Proxy)
		if !ok {
			break
		}
		if p.IsRevoked {
			return object.NewErrorWithName("TypeError",
				"Cannot perform 'deleteProperty' on a proxy that has been revoked")
		}
		trap, present := object.GetProxyTrapMethod(p.Handler, "deleteProperty")
		if present {
			if !object.IsCallable(trap) {
				return object.NewErrorWithName("TypeError", "'deleteProperty' trap must be callable")
			}
			object.CallFunction(trap, p.Handler, p.Target, object.NewString(key))
			if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
				return ev
			}
			return nil
		}
		if p.Target == nil {
			return nil
		}
		val = p.Target
	}
	if d, ok := val.(object.PropDeleter); ok {
		d.DeleteOwn(key)
	}
	return nil
}

// jsonReviverCreate 实现 InternalizeJSONProperty 的
// ? CreateDataProperty(val, P, V) (数组/对象路径共用): 在 Proxy 上走
// defineProperty trap (trap 异常传播); 普通对象/数组按 CreateDataProperty
// 定义 {value, writable:true, enumerable:true, configurable:true}, 遇到
// 不可配置的自有属性时按 ValidateAndApplyPropertyDescriptor 静默失败。
func jsonReviverCreate(val, holder object.Value, key string, v object.Value) object.Value {
	// Proxy: defineProperty trap 分发。
	if _, isProxy := val.(*object.Proxy); isProxy {
		for {
			p, ok := val.(*object.Proxy)
			if !ok {
				break
			}
			if p.IsRevoked {
				return object.NewErrorWithName("TypeError",
					"Cannot perform 'defineProperty' on a proxy that has been revoked")
			}
			trap, present := object.GetProxyTrapMethod(p.Handler, "defineProperty")
			if present {
				if !object.IsCallable(trap) {
					return object.NewErrorWithName("TypeError", "'defineProperty' trap must be callable")
				}
				desc := object.NewObject()
				desc.SetProperty("value", v)
				desc.SetProperty("writable", object.TrueSingleton)
				desc.SetProperty("enumerable", object.TrueSingleton)
				desc.SetProperty("configurable", object.TrueSingleton)
				object.CallFunction(trap, p.Handler, p.Target, object.NewString(key), desc)
				if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
					return ev
				}
				return nil
			}
			if p.Target == nil {
				return nil
			}
			val = p.Target
		}
	}
	switch h := holder.(type) {
	case *object.Array:
		if idx, err := strconv.Atoi(key); err == nil && idx >= 0 && key == strconv.Itoa(idx) {
			// CreateDataProperty 的 NewDesc 带 configurable:true: 当前属性
			// 不可配置时不兼容, [[DefineOwnProperty]] 返回 false (静默失败,
			// 原值不变 —— reviver-array-non-configurable-prop-create)。
			if d, found := h.OwnDescriptor(key); found && !d.Configurable {
				return nil
			}
			if idx < len(h.Elements) {
				h.Elements[idx] = v
				return nil
			}
			h.DefineOwn(key, object.PropertyDescriptor{
				Value: v, Writable: true, Enumerable: true, Configurable: true,
			})
			return nil
		}
	case *object.Object:
		if d, found := h.OwnDescriptor(key); found && !d.Configurable {
			return nil
		}
		h.DefineOwn(key, object.PropertyDescriptor{
			Value: v, Writable: true, Enumerable: true, Configurable: true,
		})
	}
	return nil
}

// applyReviver 递归应用 reviver 函数。
// 规范 InternalizeJSONProperty (24.3.1.1): 数组路径 holder 是数组本身
// (this = 数组, 用例靠 this[1] = proxy 注入后下一轮 Get 读取), 不是
// 每元素新建 holder —— 旧实现的临时 holder 会让注入落空。
func applyReviver(reviver object.Value, holder object.Value, key string) object.Value {
	val, _ := holder.GetProperty(key)

	// 规范 step 2: val 是对象时先 ? IsArray(val) —— 对 revoked proxy
	// 在此抛 TypeError, 对 proxy 链沿 target 决定走数组还是对象路径
	// (revived-proxy / revived-proxy-revoked 族)。
	isArr, unwrapped, errVal := jsonReviverIsArray(val)
	if errVal != nil {
		return errVal
	}

	if isArr {
		if arr, ok := unwrapped.(*object.Array); ok {
			// 规范 24.3.1.1 step 2.b.ii: len = ? ToLength(? Get(val, "length"))。
			// Get 必须落在原值 val 上 (可能是 Proxy, get trap 抛错须传播),
			// 再经 ToLength (valueOf 抛错同样传播)。
			var lenVal object.Value
			if _, isP := val.(*object.Proxy); isP {
				res, handled, ev := proxyTrapDispatch(val, "get", object.NewString("length"), val)
				if ev != nil {
					return ev
				}
				if handled {
					lenVal = res
				} else {
					lenVal, _ = arr.GetProperty("length")
				}
			} else {
				lenVal, _ = val.GetProperty("length")
			}
			lenInt, lenErr := toIntegerOrInfinity(lenVal)
			if lenErr != nil {
				return lenErr
			}
			if lenInt < 0 {
				lenInt = 0
			}
			if lenInt > 9007199254740991 {
				lenInt = 9007199254740991
			}
			// 防御性上限: 密实表示下不可能有超长元素数组 (与 MaxDenseArrayElements
			// 同量级), 防止代理谎报超大 length 让 Go 侧空转触发超时。
			if lenInt > int64(len(arr.Elements))+object.MaxDenseArrayElements {
				lenInt = int64(len(arr.Elements)) + object.MaxDenseArrayElements
			}
			n := lenInt
			for i := int64(0); i < n; i++ {
				k := strconv.FormatInt(i, 10)
				childVal := applyReviver(reviver, arr, k)
				// 子递归抛错 (如 revoked proxy 的 IsArray TypeError) 必须
				// 原样向上传播, 不能被当成子值写回数组。
				if err, isErr := childVal.(*object.Error); isErr {
					return err
				}
				if childVal == nil || childVal == object.UndefinedSingleton {
					// 规范: val.[[Delete]](k) (在原值上做, 可能是 Proxy, 要
					// 触发 deleteProperty trap 并传播其抛错)。
					if derr := jsonReviverDelete(val, k); derr != nil {
						return derr
					}
				} else {
					if cerr := jsonReviverCreate(val, arr, k, childVal); cerr != nil {
						return cerr
					}
				}
			}
		}
	} else if obj, ok := unwrapped.(*object.Object); ok {
		// 对象路径: 规范 EnumerableOwnPropertyNames(val, "key") 必须落在
		// 原值 val 上 (Proxy 触发 ownKeys/gOPD trap 并传播异常)。
		var keys []string
		if _, isProxyVal := val.(*object.Proxy); isProxyVal {
			var kerr object.Value
			keys, kerr = jsonEnumerableKeysChecked(val)
			if kerr != nil {
				return kerr
			}
		} else {
			keys = obj.EnumerableKeys()
		}
		for _, k := range keys {
			childVal := applyReviver(reviver, obj, k)
			// 同数组路径: 子递归的错误值原样向上传播。
			if err, isErr := childVal.(*object.Error); isErr {
				return err
			}
			if childVal == object.UndefinedSingleton {
				if derr := jsonReviverDelete(val, k); derr != nil {
					return derr
				}
			} else {
				if cerr := jsonReviverCreate(val, obj, k, childVal); cerr != nil {
					return cerr
				}
			}
		}
	}

	// 调用 reviver(key, value) —— this 绑定为 holder (规范
	// Call(reviver, holder, key, val))。
	return object.CallFunction(reviver, holder, object.NewString(key), val)
}

// jsonValueWithToJSON 若值带有可调用的 toJSON 方法，先用它替换自身。
//
// 规范 SerializeJSONProperty: 序列化前先查 toJSON，由它的返回值决定输出。
// Temporal 的所有类型都靠这条路径输出 ISO 字符串——它们不是 *object.Object，
// 走不到默认的属性枚举分支。
func jsonValueWithToJSON(v object.Value) object.Value {
	if v == nil {
		return v
	}
	// 原始类型没有 toJSON，跳过可避免多余的属性查找
	switch v.(type) {
	case *object.Number, *object.String, *object.Boolean, *object.Null, *object.Undefined:
		return v
	}
	tj, ok := v.GetProperty("toJSON")
	if !ok || tj == nil || !object.IsCallable(tj) {
		return v
	}
	return object.CallFunction(tj, v)
}

// jsValueToJSONIndent 将 JS 值转换为 JSON 字符串，支持缩进和 replacer。
// 三个返回值: (序列化结果, 循环引用标记, abrupt 抛出值)。
//   - cyc=true: 序列化途中发现环, 规范要求以 TypeError 失败。seen 是当前
//     递归路径上的容器值栈 (进栈/出栈语义, 菱形共享同一对象不是环)。
//   - thrown 非 nil: replacer/toJSON 途中用户代码抛出异常 —— 必须与环
//     区分开如实上抛 (replacer-function-abrupt / value-tojson-abrupt 族),
//     此前混入环标记被吞成 TypeError "circular structure"。
func jsValueToJSONIndent(v object.Value, currentIndent, indent string, replacerArr []string, hasReplacerArray bool, replacerFn object.Value, key string, seen map[object.Value]bool) (string, bool, object.Value) {
	// 应用 replacer 函数
	if replacerFn != nil {
		v = object.CallFunction(replacerFn, nil, object.NewString(key), v)
		if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
			return "", false, ev
		}
	}
	v = jsonValueWithToJSON(v)
	if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
		return "", false, ev
	}

	// 规范 SerializeJSONProperty step 4a: value 为对象时先 ? IsArray(value)
	// —— revoked proxy 在此抛 TypeError (value-object/array-proxy-revoked
	// 族, 顶层与嵌套值共用本函数, T5 r8dXes)。
	if p, isProxy := v.(*object.Proxy); isProxy && (p.IsRevoked || p.Target == nil) {
		return "", false, object.NewErrorWithName("TypeError", "Cannot perform 'IsArray' on a proxy that has been revoked")
	}

	switch val := v.(type) {
	case *object.Number:
		if val.Value != val.Value { // NaN
			return "null", false, nil
		}
		if val.Value > 1e308 || val.Value < -1e308 { // Infinity
			return "null", false, nil
		}
		// 规范 SerializeJSONProperty: 走 Number::toString —— ±0 → "0"
		return object.NumberToString(val.Value), false, nil
	case *object.String:
		b, _ := json.Marshal(val.Value)
		return string(b), false, nil
	case *object.Boolean:
		if val.Value {
			return "true", false, nil
		}
		return "false", false, nil
	case *object.Null:
		return "null", false, nil
	case *object.Undefined:
		return "", false, nil
	case *object.Array:
		if seen[v] {
			return "", true, nil
		}
		seen[v] = true
		defer delete(seen, v)
		childIndent := currentIndent + indent
		var parts []string
		for i, elem := range val.Elements {
			s, cyc, tv := jsValueToJSONIndent(elem, childIndent, indent, replacerArr, hasReplacerArray, replacerFn, strconv.Itoa(i), seen)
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
	case *object.Object:
		if seen[v] {
			return "", true, nil
		}
		seen[v] = true
		defer delete(seen, v)
		childIndent := currentIndent + indent
		var parts []string
		// 如果有 replacer 数组 (含空数组)，只包含 PropertyList 指定的属性。
		// 空数组 → keys 为空 → 序列化为 "{}"。
		var keys []string
		if hasReplacerArray {
			seenKeys := map[string]bool{}
			for _, k := range replacerArr {
				if !seenKeys[k] {
					seenKeys[k] = true
					if _, exists := val.Properties[k]; exists {
						keys = append(keys, k)
					}
				}
			}
		} else {
			keys = val.EnumerableKeys()
		}
		for _, k := range keys {
			propDesc, ok := val.Properties[k]
			if !ok {
				continue
			}
			pv := propDesc.Value
			// 规范 SerializeJSONObject: 自有属性是访问器时先 ? Call(getter, receiver)。
			// 此前 Object 分支直接把 Accessor 交给序列化 (走 default → ""),
			// getter 从未被调用 —— replacer-array-duplicates 族 (getter 计数)
			// 与一切带 getter 的可枚举自有属性都因此丢键。Error 分支已有同款
			// 处理, 这里对齐。
			if acc, isAcc := pv.(*object.Accessor); isAcc {
				if acc.Getter == nil || !object.IsCallable(acc.Getter) {
					pv = object.UndefinedSingleton
				} else {
					pv = object.CallFunction(acc.Getter, val)
					if thrown := callbackThrown(); thrown != nil {
						return "", false, thrown
					}
				}
			}
			s, cyc, tv := jsValueToJSONIndent(pv, childIndent, indent, replacerArr, hasReplacerArray, replacerFn, k, seen)
			if cyc {
				return "", true, nil
			}
			if tv != nil {
				return "", false, tv
			}
			if s == "" {
				continue
			}
			kJSON, _ := json.Marshal(k)
			if indent != "" {
				parts = append(parts, childIndent+string(kJSON)+": "+s)
			} else {
				parts = append(parts, string(kJSON)+":"+s)
			}
		}
		if len(parts) == 0 {
			return "{}", false, nil
		}
		if indent != "" {
			return "{\n" + strings.Join(parts, ",\n") + "\n" + currentIndent + "}", false, nil
		}
		return "{" + strings.Join(parts, ",") + "}", false, nil
	case *object.Error:
		// ES 对象模型: Error 实例按自有可枚举属性序列化 (fresh Error → "{}",
		// 规范 JSON.stringify(new Error('msg')) === "{}"; stack 是原型访问器,
		// 不在自有键之列)。
		if seen[v] {
			return "", true, nil
		}
		seen[v] = true
		defer delete(seen, v)
		childIndent := currentIndent + indent
		var parts []string
		keys := val.OwnKeys()
		if hasReplacerArray {
			want := map[string]bool{}
			for _, k := range replacerArr {
				want[k] = true
			}
			var filtered []string
			for _, k := range keys {
				if want[k] {
					filtered = append(filtered, k)
				}
			}
			keys = filtered
		}
		for _, k := range keys {
			d, ok := val.OwnDescriptor(k)
			if !ok || !d.Enumerable {
				continue
			}
			pv := d.Value
			if acc, isAcc := pv.(*object.Accessor); isAcc {
				if acc.Getter == nil || !object.IsCallable(acc.Getter) {
					pv = object.UndefinedSingleton
				} else {
					pv = object.CallFunction(acc.Getter, val)
					if ev := callbackThrown(); ev != nil {
						return "", false, ev
					}
				}
			}
			s, cyc, tv := jsValueToJSONIndent(pv, childIndent, indent, replacerArr, hasReplacerArray, replacerFn, k, seen)
			if cyc {
				return "", true, nil
			}
			if tv != nil {
				return "", false, tv
			}
			if s == "" {
				continue
			}
			kJSON, _ := json.Marshal(k)
			if indent != "" {
				parts = append(parts, childIndent+string(kJSON)+": "+s)
			} else {
				parts = append(parts, string(kJSON)+":"+s)
			}
		}
		if len(parts) == 0 {
			return "{}", false, nil
		}
		if indent != "" {
			return "{\n" + strings.Join(parts, ",\n") + "\n" + currentIndent + "}", false, nil
		}
		return "{" + strings.Join(parts, ",") + "}", false, nil
	case *object.Closure, *object.BuiltinFunction, *object.CompiledFunction:
		return "", false, nil
	}
	return "", false, nil
}

// jsValueToJSON 将 JS 值转换为 JSON 字符串。
func jsValueToJSON(v object.Value) string {
	v = jsonValueWithToJSON(v)
	switch val := v.(type) {
	case *object.Number:
		if val.Value != val.Value { // NaN
			return "null"
		}
		// 规范 SerializeJSONProperty: 走 Number::toString —— ±0 → "0"
		// (json.Marshal 对 -0 会输出 "-0")。
		if math.IsInf(val.Value, 0) {
			return "null"
		}
		return object.NumberToString(val.Value)
	case *object.String:
		b, _ := json.Marshal(val.Value)
		return string(b)
	case *object.Boolean:
		if val.Value {
			return "true"
		}
		return "false"
	case *object.Null:
		return "null"
	case *object.Undefined:
		return ""
	case *object.Array:
		var parts []string
		for _, elem := range val.Elements {
			s := jsValueToJSON(elem)
			if s == "" {
				s = "null"
			}
			parts = append(parts, s)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case *object.Object:
		keys := val.EnumerableKeys()
		var parts []string
		for _, k := range keys {
			propDesc, ok := val.Properties[k]
			if !ok {
				continue
			}
			s := jsValueToJSON(propDesc.Value)
			if s == "" {
				continue
			}
			kJSON, _ := json.Marshal(k)
			parts = append(parts, string(kJSON)+":"+s)
		}
		return "{" + strings.Join(parts, ",") + "}"
	case *object.Error:
		// 与 jsValueToJSONIndent 同口径: 仅序列化自有可枚举属性。
		keys := val.EnumerableOwnKeys()
		var parts []string
		for _, k := range keys {
			d, ok := val.OwnDescriptor(k)
			if !ok || !d.Enumerable {
				continue
			}
			pv := d.Value
			if acc, isAcc := pv.(*object.Accessor); isAcc {
				if acc.Getter == nil || !object.IsCallable(acc.Getter) {
					pv = object.UndefinedSingleton
				} else {
					pv = object.CallFunction(acc.Getter, val)
					if callbackThrown() != nil {
						return ""
					}
				}
			}
			s := jsValueToJSON(pv)
			if s == "" {
				continue
			}
			kJSON, _ := json.Marshal(k)
			parts = append(parts, string(kJSON)+":"+s)
		}
		return "{" + strings.Join(parts, ",") + "}"
	case *object.Closure, *object.BuiltinFunction, *object.CompiledFunction:
		return ""
	}
	return ""
}

// jsonToJSValue 将 Go 值转换为 JS 对象。
// ===== 保持键顺序的 JSON 解析 =====
//
// encoding/json 把对象解析进 map[string]interface{}，遍历顺序是随机的。
// 这会让 JSON.parse 得到的对象属性顺序不稳定，进而导致
// JSON.stringify(JSON.parse(x)) 的输出与 x 的键顺序不一致 —— 规范要求
// 序列化保持对象属性的原始顺序，因此这里改用 Decoder 逐 token 解析。
//
// 附带收益: 用 UseNumber() 保留数字字面量，避免大整数在 float64 转换中
// 丢失精度。

type jsonKind int

const (
	kindScalar jsonKind = iota
	kindArray
	kindObject
)

// orderedValue 是 JSON 解析的中间表示，对象保留键的原始顺序。
type orderedValue struct {
	kind jsonKind
	obj  *orderedObject
	arr  []*orderedValue
	raw  interface{}
}

// orderedObject 保持键插入顺序的 JSON 对象。
type orderedObject struct {
	keys   []string
	values map[string]*orderedValue
}

func newOrderedObject() *orderedObject {
	return &orderedObject{values: make(map[string]*orderedValue)}
}

// set 写入键值。已存在的键保持原有位置 (后写覆盖先写，与 JS 对象一致)。
func (o *orderedObject) set(key string, v *orderedValue) {
	if _, exists := o.values[key]; !exists {
		o.keys = append(o.keys, key)
	}
	o.values[key] = v
}

// parseOrderedJSON 解析 JSON 文本，返回保持键顺序的中间表示。
// ParseJSONModuleValue 按 %JSON.parse% 语义把 JSON 模块源码转成 JS 值,
// 供 vm 的 JSON Import Attributes 合成模块调用 (规范 ParseJSONModule)。
func ParseJSONModuleValue(text string) (object.Value, error) {
	v, err := parseOrderedJSON(text)
	if err != nil {
		return nil, err
	}
	return orderedToValue(v), nil
}

func parseOrderedJSON(text string) (*orderedValue, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	v, err := parseOrderedValue(dec)
	if err != nil {
		return nil, err
	}
	// 值之后只允许空白
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected trailing content after JSON value")
	}
	return v, nil
}

func parseOrderedValue(dec *json.Decoder) (*orderedValue, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			obj := newOrderedObject()
			for dec.More() {
				keyTok, kerr := dec.Token()
				if kerr != nil {
					return nil, kerr
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, errors.New("invalid JSON: object key must be a string")
				}
				val, verr := parseOrderedValue(dec)
				if verr != nil {
					return nil, verr
				}
				obj.set(key, val)
			}
			if _, err := dec.Token(); err != nil { // 消费 '}'
				return nil, err
			}
			return &orderedValue{kind: kindObject, obj: obj}, nil
		case '[':
			arr := []*orderedValue{}
			for dec.More() {
				val, verr := parseOrderedValue(dec)
				if verr != nil {
					return nil, verr
				}
				arr = append(arr, val)
			}
			if _, err := dec.Token(); err != nil { // 消费 ']'
				return nil, err
			}
			return &orderedValue{kind: kindArray, arr: arr}, nil
		}
		return nil, errors.New("invalid JSON: unexpected delimiter")
	case json.Number:
		return &orderedValue{kind: kindScalar, raw: t}, nil
	case string, bool, nil:
		return &orderedValue{kind: kindScalar, raw: t}, nil
	}
	return nil, errors.New("invalid JSON")
}

// orderedToValue 将有序中间表示转换为 JS 值。
func orderedToValue(v *orderedValue) object.Value {
	switch v.kind {
	case kindObject:
		// 规范: JSON.parse 生成普通对象 (原型 %Object.prototype%), 各属性按
		// CreateDataProperty 定义 —— 绕过原型上的 setter 且 "__proto__" 是
		// 普通自有数据属性 (S15.12.2_A1)。
		obj := object.NewPlainObject()
		for _, k := range v.obj.keys {
			obj.DefineOwn(k, object.PropertyDescriptor{
				Value:        orderedToValue(v.obj.values[k]),
				Writable:     true,
				Enumerable:   true,
				Configurable: true,
			})
		}
		return obj
	case kindArray:
		elements := make([]object.Value, len(v.arr))
		for i, e := range v.arr {
			elements[i] = orderedToValue(e)
		}
		return object.NewArray(elements)
	}
	switch val := v.raw.(type) {
	case nil:
		return object.NullSingleton
	case bool:
		return object.NewBoolean(val)
	case string:
		return object.NewString(val)
	case json.Number:
		f, err := val.Float64()
		if err != nil {
			return object.NewNumber(math.NaN())
		}
		return object.NewNumber(f)
	case float64:
		return object.NewNumber(val)
	}
	return object.UndefinedSingleton
}

// parseFloatString 按 ECMAScript 的 parseFloat 语义解析字符串。
//
// 与 strconv.ParseFloat 不同的是它会截断: 只读取最长的合法数字前缀，
// 忽略后续非法字符。
//
//	parseFloat("3.14abc") -> 3.14   (strconv 会整体失败)
//	parseFloat("Infinity") -> +Inf
//	parseFloat("abc")     -> NaN
//	parseFloat("  ")      -> NaN
func parseFloatString(s string) (float64, bool) {
	t := trimJSSpace(s)
	if t == "" {
		return 0, false
	}
	if strings.HasPrefix(t, "Infinity") || strings.HasPrefix(t, "+Infinity") {
		return math.Inf(1), true
	}
	if strings.HasPrefix(t, "-Infinity") {
		return math.Inf(-1), true
	}
	end := scanNumberPrefix(t)
	if end == 0 {
		return 0, false
	}
	f, err := strconv.ParseFloat(t[:end], 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

// scanNumberPrefix 返回 s 中最长的合法十进制数字字面量前缀的长度。
// 语法: [+-]? ( digits ( "." digits? )? | "." digits ) ( [eE] [+-]? digits )?
// 无法构成合法数字时返回 0。
func scanNumberPrefix(s string) int {
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	intStart := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	hasIntDigits := i > intStart

	if i < len(s) && s[i] == '.' {
		i++
		fracStart := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if !hasIntDigits && i == fracStart {
			return 0 // 只有一个小数点
		}
	} else if !hasIntDigits {
		return 0
	}

	// 指数部分: 没有数字时整体回退 (如 "1e" 只应解析出 "1")
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		save := i
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		expStart := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == expStart {
			i = save
		}
	}
	return i
}

// parseIntString 按 ECMAScript 的 parseInt 语义解析字符串。
//
// radix 传 0 表示调用方未指定基数 (等价于 undefined)。此时按 10 处理，
// 但允许 "0x"/"0X" 前缀自动识别为 16 进制。
//
// 与 strconv.ParseInt 不同的是它会截断:
//
//	parseInt("12abc")   -> 12    (strconv 会整体失败)
//	parseInt("0x10")    -> 16
//	parseInt("0x10", 10)-> 0     (radix 明确为 10 时不识别 0x 前缀)
//	parseInt("7", 8)    -> 7
func parseIntString(s string, radix int) (int64, bool) {
	t := trimJSSpace(s)
	if t == "" {
		return 0, false
	}

	negative := false
	if t[0] == '-' {
		negative = true
		t = t[1:]
	} else if t[0] == '+' {
		t = t[1:]
	}

	if radix == 0 {
		// 未指定基数: 默认 10，遇到 0x 前缀转 16 进制
		radix = 10
		if len(t) >= 2 && t[0] == '0' && (t[1] == 'x' || t[1] == 'X') {
			t = t[2:]
			radix = 16
		}
	} else {
		if radix < 2 || radix > 36 {
			return 0, false
		}
		// 基数明确为 16 时允许 0x 前缀
		if radix == 16 && len(t) >= 2 && t[0] == '0' && (t[1] == 'x' || t[1] == 'X') {
			t = t[2:]
		}
	}

	// 截断: 只取当前基数下的合法数字前缀
	end := 0
	for end < len(t) && digitValue(t[end]) < radix {
		end++
	}
	if end == 0 {
		return 0, false
	}

	i, err := strconv.ParseInt(t[:end], radix, 64)
	if err != nil {
		// 超出 int64 范围时退化为浮点 (如 parseInt 一个超长数字串)
		f, ferr := strconv.ParseFloat(t[:end], 64)
		if ferr != nil {
			return 0, false
		}
		if negative {
			f = -f
		}
		return int64(f), true
	}
	if negative {
		i = -i
	}
	return i, true
}

// digitValue 返回字符在 36 进制下的数值。非字母数字字符返回 255。
func digitValue(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'z':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'Z':
		return int(c-'A') + 10
	}
	return 255
}
