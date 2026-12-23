package stdlib

import (
	"math"
	"strconv"

	"github.com/14752222/Gox/object"
)

// setupObjectPrototype 构建 Object.prototype 及其标准方法。
//
// 此前的注册流程里 Object 构造器根本没有 prototype 属性: Object.prototype
// 求值结果是 undefined，Object.prototype.toString.call(...) 这类反射写法
// 因而全部失效。这不是"某个方法缺 .call"，而是整条 Object.prototype 链
// 都不存在 —— 先有 prototype，才谈得上取上面的方法。
func setupObjectPrototype(o *object.BuiltinFunction) {
	proto := object.NewObject()

	// constructor: 反向引用 (与 Array/String 的 proto 结构保持一致)
	proto.SetBuiltinProperty("constructor", o)

	// __proto__ 访问器 (规范 B.2.2.2): getter = ProtoOf(ToObject(this)),
	// setter = SetPrototypeOf (非对象参数静默忽略, 返回 undefined)。
	// undefined/null this 在 getter/setter 里均抛 TypeError (ToObject)。
	proto.DefineNonEnumerableAccessor("__proto__", object.NewBuiltinMethod("get __proto__", func(this object.Value, args ...object.Value) object.Value {
		if err := protoAccessThisCheck(this); err != nil {
			return err
		}
		o := toObjectValue(this)
		p, errVal := targetProtoOf(o)
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		if p == nil {
			return object.NullSingleton
		}
		return p
	}), object.NewBuiltinMethod("set __proto__", func(this object.Value, args ...object.Value) object.Value {
		if err := protoAccessThisCheck(this); err != nil {
			return err
		}
		v := argOrNil(args, 0)
		_, isNull := v.(*object.Null)
		if !isNull && !object.IsObjectValue(v) {
			// B.2.2.2.2 step 2: 非对象/非 null 静默忽略并返回 undefined。
			return object.UndefinedSingleton
		}
		o := toObjectValue(this)
		status, errVal := setPrototypeViaInternal(o, v)
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		if !status {
			return throwFromCtor(object.NewTypeError("Object.prototype.__proto__: [[SetPrototypeOf]] returned false"))
		}
		return object.UndefinedSingleton
	}))

	// ===== Annex B 遗留访问器 (B.2.2.1.x): __defineGetter__ /
	// __defineSetter__ / __lookupGetter__ / __lookupSetter__ =====
	// 旧实现直接写 o.Properties 并直接走 object.ProtoOf, 绕过 proxy trap 与
	// 描述符兼容性校验, 造成六族共 18 例失败: define-abrupt(proxy trap 抛错
	// 丢失) / define-existing(部分描述符未保留对面访问器) /
	// define-non-configurable / define-non-extensible / getter,setter-non-
	// callable(键 ToString 早于函数可调用校验) / lookup-*-err(proxy trap 抛错
	// 丢失)。这里统一改走规范内部方法通道。
	//
	// defineLegacyAccessor 与 Object.defineProperty 复用同一条规范路径:
	// ToPropertyKey → proxy defineProperty trap → ToPropertyDescriptor →
	// ValidateAndApply → [[DefineOwnProperty]]。部分描述符因此保留未提及的
	// 对面访问器字段, 不可配置/不可扩展/trap 抛错都按规范传播。
	defineLegacyAccessor := func(this object.Value, propKey object.Value, field string, fn object.Value) object.Value {
		// desc = { [field]: fn, enumerable: true, configurable: true }。
		descVal := object.NewObject()
		descVal.SetProperty(field, fn)
		descVal.SetProperty("enumerable", object.TrueSingleton)
		descVal.SetProperty("configurable", object.TrueSingleton)

		if _, isSym := propKey.(*object.Symbol); !isSym {
			key, errVal := toPropertyKey(propKey)
			if errVal != nil {
				return errVal
			}
			propKey = object.NewString(key)
		}
		parsed, errVal := toPropertyDescriptor(descVal)
		if errVal != nil {
			return errVal
		}
		// [[DefineOwnProperty]]: proxy defineProperty trap (含嵌套 proxy
		// 逐层分发); trap 报 true 后仍需对 target 做不变式校验。
		if res, handled, errVal := proxyTrapDispatch(this, "defineProperty", propKey, descVal); errVal != nil {
			return errVal
		} else if handled {
			if !object.IsTruthyValue(res) {
				return object.NewTypeError("'defineProperty' trap returned false")
			}
			if inv := proxyDefinePropertyInvariant(this, propKey, parsed); inv != nil {
				if _, isErr := inv.(*object.Error); isErr {
					return inv
				}
			}
			return object.UndefinedSingleton
		}
		// 无 trap: 解包到最内层 target 走 OwnPropertyStore (原始值无属性
		// 槽位 → 静默 no-op, 与 ToObject 临时包装对象语义一致)。
		target := innermostTargetOf(this)
		if store, ok := target.(object.OwnPropertyStore); ok {
			if errVal := defineOneProperty(target, store, toStr(propKey), descVal); errVal != nil {
				return errVal
			}
		}
		return object.UndefinedSingleton
	}

	// ownAccessorFields 读取 obj 自有属性 key 的访问器字段 (g, s)。
	// found=false → 无自有属性; errVal 非 nil → [[GetOwnProperty]] 抛错。
	// proxy 走 getOwnPropertyDescriptor trap (错误按规范传播), 普通对象走
	// OwnDescriptor; 数据描述符返回 found=true 且 g=s=nil。
	ownAccessorFields := func(obj object.Value, key object.Value) (g, s object.Value, found bool, errVal object.Value) {
		if p, ok := obj.(*object.Proxy); ok {
			d := proxyGetOwnPropertyDescriptor(p, key)
			if _, isErr := d.(*object.Error); isErr {
				return nil, nil, false, d
			}
			if d == nil || d == object.UndefinedSingleton {
				return nil, nil, false, nil
			}
			gv, hasGet := d.GetProperty("get")
			sv, hasSet := d.GetProperty("set")
			if !hasGet && !hasSet {
				return nil, nil, true, nil // 数据描述符 → undefined
			}
			return gv, sv, true, nil
		}
		if store, ok := obj.(object.OwnPropertyStore); ok {
			if d, exists := store.OwnDescriptor(toStr(key)); exists {
				if acc, isAcc := d.Value.(*object.Accessor); isAcc {
					return acc.Getter, acc.Setter, true, nil
				}
				return nil, nil, true, nil // 数据属性 → undefined
			}
		}
		return nil, nil, false, nil
	}

	// legacyProtoOf 实现查找中的 [[GetPrototypeOf]]: proxy 走 trap (错误
	// 传播), 其余类型沿用 object.ProtoOf (保持既有类型覆盖口径不变)。
	legacyProtoOf := func(v object.Value) (object.Value, object.Value) {
		if _, ok := v.(*object.Proxy); ok {
			return targetProtoOf(v)
		}
		if p := object.ProtoOf(v); p != nil {
			return p, nil
		}
		return object.NullSingleton, nil
	}

	// lookupLegacyAccessor 实现 B.2.2.1.3/B.2.2.1.5 的原型链查找:
	// 每一跳都走 [[GetOwnProperty]] 与 [[GetPrototypeOf]], 因此 proxy 的
	// getOwnPropertyDescriptor / getPrototypeOf trap 抛错按规范向上传播。
	lookupLegacyAccessor := func(this object.Value, propKey object.Value, wantGetter bool) object.Value {
		if _, isSym := propKey.(*object.Symbol); !isSym {
			key, errVal := toPropertyKey(propKey)
			if errVal != nil {
				return errVal
			}
			propKey = object.NewString(key)
		}
		cur := this
		for i := 0; i < 64 && cur != nil && cur != object.NullSingleton; i++ {
			g, s, found, errVal := ownAccessorFields(cur, propKey)
			if errVal != nil {
				return errVal
			}
			if found {
				v := g
				if !wantGetter {
					v = s
				}
				if v == nil || isUndefinedValue(v) {
					return object.UndefinedSingleton
				}
				return v
			}
			next, errVal := legacyProtoOf(cur)
			if errVal != nil {
				return errVal
			}
			cur = next
		}
		return object.UndefinedSingleton
	}

	proto.SetBuiltinProperty("__defineGetter__", object.NewBuiltinMethod("__defineGetter__", func(this object.Value, args ...object.Value) object.Value {
		if isUndefinedValue(this) || isNullValue(this) {
			return object.NewTypeError("Object.prototype.__defineGetter__ called on null or undefined")
		}
		// 规范 step 3: IsCallable(getter) 先于 ToPropertyKey —— 键对象的
		// toString 在 getter 不可调用时不得被调用 (getter-non-callable)。
		getter := argOrNil(args, 1)
		if !object.IsCallable(getter) {
			return object.NewTypeError("Object.prototype.__defineGetter__: getter must be a function")
		}
		return defineLegacyAccessor(this, argOrNil(args, 0), "get", getter)
	}))

	proto.SetBuiltinProperty("__defineSetter__", object.NewBuiltinMethod("__defineSetter__", func(this object.Value, args ...object.Value) object.Value {
		if isUndefinedValue(this) || isNullValue(this) {
			return object.NewTypeError("Object.prototype.__defineSetter__ called on null or undefined")
		}
		setter := argOrNil(args, 1)
		if !object.IsCallable(setter) {
			return object.NewTypeError("Object.prototype.__defineSetter__: setter must be a function")
		}
		return defineLegacyAccessor(this, argOrNil(args, 0), "set", setter)
	}))

	proto.SetBuiltinProperty("__lookupGetter__", object.NewBuiltinMethod("__lookupGetter__", func(this object.Value, args ...object.Value) object.Value {
		if isUndefinedValue(this) || isNullValue(this) {
			return object.NewTypeError("Object.prototype.__lookupGetter__ called on null or undefined")
		}
		return lookupLegacyAccessor(this, argOrNil(args, 0), true)
	}))
	proto.SetBuiltinProperty("__lookupSetter__", object.NewBuiltinMethod("__lookupSetter__", func(this object.Value, args ...object.Value) object.Value {
		if isUndefinedValue(this) || isNullValue(this) {
			return object.NewTypeError("Object.prototype.__lookupSetter__ called on null or undefined")
		}
		return lookupLegacyAccessor(this, argOrNil(args, 0), false)
	}))

	// toString(): 输出 "[object Tag]"。
	// 它接收任意 this —— 通过 .call/.apply 反射时可以作用于任何值，
	// 因此实现必须对所有内置类型有标签，而不能假设 this 是 *object.Object。
	//
	// 格式为规范的 "[object " + tag + "]" (小写 object + 空格)。此前实现输出
	// "[" + tag + "]" —— 丢掉 "object " 前缀，导致
	// Object.prototype.toString.call({}) === "[Object]"，与规范要求的
	// "[object Object]" 不符 (built-ins/Object/prototype/toString/* 全族失败)。
	proto.SetBuiltinProperty("toString", object.NewBuiltinMethod("toString", func(this object.Value, args ...object.Value) object.Value {
		if revokedProxyIn(this) {
			return object.NewTypeError("Cannot perform 'IsArray' on a proxy that has been revoked")
		}
		s, errVal := objectPrototypeStringOf(this)
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		return object.NewString(s)
	}))

	// toLocaleString: O = ToObject(this) (null/undefined 抛 TypeError),
	// 然后 Invoke(O, "toString") —— 取属性时 receiver 与调用时 this 都是
	// 原始 this 值 (primitive_this_value[_getter] 用例: typeof this 应为 "boolean")。
	oLocaleString := object.NewBuiltinMethod("toLocaleString", func(this object.Value, args ...object.Value) object.Value {
		if isUndefinedValue(this) || isNullValue(this) {
			return throwFromCtor(object.NewTypeError("Object.prototype.toLocaleString called on null or undefined"))
		}
		if revokedProxyIn(this) {
			return throwFromCtor(object.NewTypeError("Cannot perform 'IsArray' on a proxy that has been revoked"))
		}
		o := toObjectValue(this)
		fn, found, errVal := getPropWithReceiver(o, "toString", this)
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		if !found || !object.IsCallable(fn) {
			return throwFromCtor(object.NewTypeError("Object.prototype.toLocaleString: toString is not callable"))
		}
		r := object.CallFunction(fn, this)
		if thrown := callbackThrown(); thrown != nil {
			return throwFromCtor(thrown)
		}
		if r == nil {
			return object.UndefinedSingleton
		}
		return r
	})
	oLocaleString.ReturnIsValue = true
	proto.SetBuiltinProperty("toLocaleString", oLocaleString)

	// valueOf(): 返回对象本身。
	//
	// 规范第一步是 ToObject(this): null / undefined 要抛 TypeError ——
	// `var v = Object.prototype.valueOf; v()` 在 Node 里就是 TypeError
	// (内建函数按 strict 语义拿 this, 裸调用拿到的是 undefined, 不会
	// 归一成 globalThis)。这条以前被"内建方法裸调用 → is not a function"
	// 的假象遮住 (rYFTlt), 修掉它之后才现形。
	// 返回值可以是 Error 对象 (Object.prototype.valueOf.call(err) → err),
	// ReturnIsValue + ForceThrow 让合法返回的 Error 值不被当成异常。
	objProtoValueOf := object.NewBuiltinMethod("valueOf", func(this object.Value, args ...object.Value) object.Value {
		if this == nil || isUndefinedValue(this) || isNullValue(this) {
			return throwFromCtor(object.NewTypeError("Object.prototype.valueOf called on null or undefined"))
		}
		return toObjectValue(this)
	})
	objProtoValueOf.ReturnIsValue = true
	proto.SetBuiltinProperty("valueOf", objProtoValueOf)

	// hasOwnProperty(): 先 ToPropertyKey(V) 再 ToObject(this), 再 [[HasOwnProperty]]。
	proto.SetBuiltinProperty("hasOwnProperty", object.NewBuiltinMethod("hasOwnProperty", func(this object.Value, args ...object.Value) object.Value {
		v, errVal := hasOwnPropertyImpl(this, argOrNil(args, 0))
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		return object.NewBoolean(v)
	}))

	// propertyIsEnumerable(): 先 ToPropertyKey(V) 再 ToObject(this), 再
	// [[GetOwnProperty]] 的 Enumerable 位。length 规范值为 1。
	propIsEnum := object.NewBuiltinMethod("propertyIsEnumerable", func(this object.Value, args ...object.Value) object.Value {
		v, errVal := propertyIsEnumerableImpl(this, argOrNil(args, 0))
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		return object.NewBoolean(v)
	})
	propIsEnum.SetFunctionLength(1)
	proto.SetBuiltinProperty("propertyIsEnumerable", propIsEnum)

	// isPrototypeOf(): ToObject(this) 后沿参数的原型链走 [[GetPrototypeOf]]。
	proto.SetBuiltinProperty("isPrototypeOf", object.NewBuiltinMethod("isPrototypeOf", func(this object.Value, args ...object.Value) object.Value {
		v, errVal := isPrototypeOfImpl(this, argOrNil(args, 0))
		if errVal != nil {
			return throwFromCtor(errVal)
		}
		return object.NewBoolean(v)
	}))

	setCtorPrototype(o, proto)
}

// objectPrototypeStringOf 返回 Object.prototype.toString 的完整结果:
// 规范的 "[object " + tag + "]"。第二个返回值非 nil 表示获取 @@toStringTag
// 期间抛出的异常 (getter/trap 抛错必须传播)。
func objectPrototypeStringOf(v object.Value) (string, object.Value) {
	tag, errVal := objectPrototypeTagFor(v)
	if errVal != nil {
		return "", errVal
	}
	return "[object " + tag + "]", nil
}

// toStringTagSymbol 是 Symbol.toStringTag 全局符号 (与 JS 侧 Symbol.toStringTag 同一实例)。
func toStringTagSymbol() *object.Symbol {
	return object.GetGlobalSymbol("Symbol.toStringTag")
}

// revokedProxyIn 判断值是否为"已撤销代理"(可嵌套)。规范中 IsArray /
// Get(@@toStringTag) 遇到已撤销代理一律抛 TypeError，必须先于标签解析检查。
func revokedProxyIn(v object.Value) bool {
	for i := 0; i < 64; i++ {
		p, ok := v.(*object.Proxy)
		if !ok {
			return false
		}
		if p.IsRevoked {
			return true
		}
		v = p.Target
	}
	return false
}

// objectPrototypeTagFor 返回 Object.prototype.toString 所用的标签
// (不含 "[object " 前缀与 "]" 后缀)。
//
// 规范 Object.prototype.toString (ES2024 20.1.3.6) 的顺序:
//  1. this 是 undefined / null → 直接返回 "Undefined" / "Null";
//  2. tag = Get(O, @@toStringTag); 若为字符串则用它 (优先级最高);
//  3. 否则用 builtinTag (Array / Function / Error / Number / ... / Object)。
//
// 注意 @@toStringTag 是**沿原型链**查找的: Map 实例的 "Map" 标签其实来自
// %Map.prototype%[@@toStringTag]，因此 `delete Map.prototype[Symbol.toStringTag]`
// 之后同一实例回落成 "Object" —— 这条语义是 symbol-tag-*-builtin 用例的核心。
func objectPrototypeTagFor(v object.Value) (string, object.Value) {
	if v == nil {
		return "Undefined", nil
	}
	switch v.(type) {
	case *object.Undefined:
		return "Undefined", nil
	case *object.Null:
		return "Null", nil
	}
	// builtinTag 必须在 Get(@@toStringTag) 之前求值: 规范 Object.prototype.toString
	// 先做 IsArray / [[ErrorData]] / [[ParameterMap]] / 类型分派, 之后才 Get
	// tag —— proxy 的 get trap 可能在 Get 期间撤销代理
	// (proxy-revoked-during-get-call: IsArray 已判 true 仍返回 "[object Array]")。
	builtinTag := builtinTagFor(v)
	// @@toStringTag 优先 (字符串才生效，非字符串回落 builtinTag)。
	tag, ok, errVal := lookupToStringTag(v)
	if errVal != nil {
		return "", errVal
	}
	if ok {
		return tag, nil
	}
	return builtinTag, nil
}

// lookupToStringTag 沿完整原型链执行 Get(O, @@toStringTag) (O = ToObject(v)),
// 仅当结果是原始字符串时命中 (Type(tag) is not String → 回落 builtinTag)。
// 返回 (tag, hit, errVal): errVal 非 nil 时调用方必须抛出 (getter / proxy trap
// 抛错, 或已撤销代理的 TypeError)。
func lookupToStringTag(v object.Value) (string, bool, object.Value) {
	sym := toStringTagSymbol()
	if sym == nil {
		return "", false, nil
	}
	if revokedProxyIn(v) {
		return "", false, object.NewTypeError("Cannot perform 'Get' on a proxy that has been revoked")
	}
	o := toObjectValue(v)
	val, errVal := assignGetValue(o, sym)
	if errVal != nil {
		return "", false, errVal
	}
	tag, ok := stringTagOf(val, true)
	return tag, ok, nil
}

// stringTagOf 把 Get 的结果按 "是否为字符串" 解释: 只有原始 String 才算命中。
func stringTagOf(tv object.Value, found bool) (string, bool) {
	if !found || tv == nil {
		return "", false
	}
	if s, ok := tv.(*object.String); ok {
		return s.Value, true
	}
	return "", false
}

// protoObjectOf 返回值的原型对象 (仅当原型本身是 *Object 时) —— 独立 struct
// 类型没有通用的 Symbol 键查找入口，@@toStringTag 只能落在原型对象上。
func protoObjectOf(v object.Value) *object.Object {
	asObj := func(p object.Value) *object.Object {
		if o, ok := p.(*object.Object); ok {
			return o
		}
		return nil
	}
	switch t := v.(type) {
	case *object.Array:
		if o := asObj(t.GetProto()); o != nil {
			return o
		}
		return asObj(object.ArrayProto)
	case *object.Map:
		if o := asObj(t.GetProto()); o != nil {
			return o
		}
		return asObj(object.MapProto)
	case *object.Set:
		if o := asObj(t.GetProto()); o != nil {
			return o
		}
		return asObj(object.SetProto)
	case *object.Promise:
		return asObj(object.PromiseProto)
	case *object.RegExp:
		return asObj(object.RegExpProto)
	case *object.String:
		return asObj(object.StringProto)
	case *object.Number:
		return asObj(object.NumberProto)
	case *object.Boolean:
		return asObj(object.GetBooleanProto())
	case *object.BigInt:
		return asObj(object.GetBigIntProto())
	case *object.Symbol:
		return asObj(object.GetSymbolProto())
	case *object.Date:
		return asObj(object.GetDateProto())
	case *object.PrimitiveObject:
		if o := asObj(t.Proto); o != nil {
			return o
		}
		return nil
	case *object.Generator:
		return asObj(object.GetGeneratorPrototype())
	case *object.JSIterator:
		// helper 实例的 @@toStringTag 落在 %IteratorHelperPrototype% 上;
		// 普通内建迭代器走该原型链也找不到字符串 tag, 回落 builtinTag。
		if o := asObj(t.GetProto()); o != nil {
			return o
		}
		return nil
	case *object.AsyncGenerator:
		if t.Proto != nil {
			return asObj(t.Proto)
		}
		return asObj(object.GetAsyncGeneratorProto())
	case *object.Closure, *object.CompiledFunction, *object.BuiltinFunction, *object.BuiltinMethod:
		// 函数对象的 @@toStringTag 来自 %GeneratorFunction.prototype% /
		// %AsyncFunction.prototype% / %AsyncGeneratorFunction.prototype%
		// ("GeneratorFunction" / "AsyncFunction" / "AsyncGeneratorFunction")。
		// 普通函数落在 %Function.prototype% 上，后者没有 @@toStringTag，
		// 于是回落 builtinTag "Function"。
		return asObj(object.FuncPrototypeOf(v))
	}
	return nil
}

// builtinTagFor 返回规范内部标签 (builtinTag)。
//
// 规范里 builtinTag 只会是 Array / Arguments / Function / Error / Boolean /
// Number / String / Date / RegExp / Object —— **没有** "Map"/"Set"/"BigInt" 等:
// 那些对象的标签一律来自原型上的 @@toStringTag。此处的 default 即 "Object"。
func builtinTagFor(v object.Value) string {
	switch t := v.(type) {
	case *object.Array:
		if t.IsArguments {
			return "Arguments"
		}
		return "Array"
	case *object.Error:
		return "Error"
	case *object.PrimitiveObject:
		// Object(true) / new Number(1) / Object("") 等包装对象按内部槽类型
		// 打标签 (Boolean/Number/String); Symbol 包装按规范回落 Object
		// (其 "Symbol" 标签来自 Symbol.prototype[@@toStringTag])。
		switch t.Primitive.(type) {
		case *object.Boolean:
			return "Boolean"
		case *object.Number:
			return "Number"
		case *object.String:
			return "String"
		}
		return "Object"
	case *object.Date:
		return "Date"
	case *object.Boolean:
		return "Boolean"
	case *object.Number:
		return "Number"
	case *object.String:
		return "String"
	case *object.RegExp:
		return "RegExp"
	case *object.Proxy:
		// 代理: IsArray/[[Call]]/[[ErrorData]] 均转发到目标。
		return proxyBuiltinTagFor(t)
	case *object.Closure, *object.CompiledFunction, *object.BuiltinFunction, *object.BuiltinMethod:
		return "Function"
	case *object.TypedArray:
		if t.Kind.Name != "" {
			return t.Kind.Name
		}
		return "TypedArray"
	case *object.ArrayBuffer:
		return "ArrayBuffer"
	case *object.DataView:
		return "DataView"
	case *object.JSIterator:
		// 规范没有 "Iterator Helper Iterator" 这类内建标签: 迭代器标签
		// ("Array Iterator"/"Map Iterator"/"Iterator Helper"/"Iterator"...)
		// 一律来自原型链上的 @@toStringTag (见 object.iteratorProtoForKind /
		// %IteratorHelperPrototype% / %Iterator.prototype%); 标签被覆写成
		// 非字符串或删除后按 builtinTag 回落 "Object"。
		return "Object"
	case *object.WeakRef:
		return "WeakRef"
	case *object.FinalizationRegistry:
		return "FinalizationRegistry"
	case *object.TemporalInstant:
		return "Temporal.Instant"
	case *object.TemporalPlainDateTime:
		return "Temporal.PlainDateTime"
	case *object.TemporalPlainDate:
		return "Temporal.PlainDate"
	case *object.TemporalPlainTime:
		return "Temporal.PlainTime"
	case *object.TemporalPlainYearMonth:
		return "Temporal.PlainYearMonth"
	case *object.TemporalPlainMonthDay:
		return "Temporal.PlainMonthDay"
	case *object.TemporalZonedDateTime:
		return "Temporal.ZonedDateTime"
	case *object.TemporalDuration:
		return "Temporal.Duration"
	case *object.TemporalTimeZone:
		return "Temporal.TimeZone"
	case *object.TemporalCalendar:
		return "Temporal.Calendar"
	}
	// %Boolean.prototype% / %Number.prototype% / %String.prototype% 规范上就是
	// 带 [[BooleanData]] / [[NumberData]] / [[StringData]] 内部槽的包装对象,
	// 但实现里它们是普通 Object。删掉原型上的同名方法后 (如
	// `delete Number.prototype.toString; Number.prototype.toString()`) 调用会
	// 回落到 Object.prototype.toString, 必须按内部槽给出对应标签, 否则返回
	// "[object Object]" (S15.7.3.1_A2_T1/A2_T2、S15.7.4_A1)。
	if p := object.GetBooleanProto(); p != nil && v == p {
		return "Boolean"
	}
	if p := object.GetNumberProto(); p != nil && v == p {
		return "Number"
	}
	if p := object.GetStringProto(); p != nil && v == p {
		return "String"
	}
	return "Object"
}

// proxyBuiltinTagFor 按代理目标的种类返回 builtinTag。目标不可达 (已撤销)
// 时回落 "Object" —— 真实的撤销异常由 Get 路径负责抛出。
//
// 代理可嵌套 (new Proxy(new Proxy([], {}), {})): IsArray 沿 [[ProxyTarget]]
// 链递归，因此这里同样递归解析。
func proxyBuiltinTagFor(p *object.Proxy) string {
	if p.IsRevoked || p.Target == nil {
		return "Object"
	}
	switch t := p.Target.(type) {
	case *object.Array:
		return "Array"
	case *object.Error:
		return "Error"
	case *object.Proxy:
		return proxyBuiltinTagFor(t)
	case *object.Closure, *object.CompiledFunction, *object.BuiltinFunction, *object.BuiltinMethod:
		return "Function"
	}
	return "Object"
}

// ownPropResult 把「可能因越界 TypedArray 而 panic」的自有属性查询
// 收敛为 (bool, 错误值): OwnPropertyStore.HasOwn 的签名是 bool 无法返回
// 错误, 越界时经 panic(object.TypedArrayOutOfBounds) 报告, 这里在调用点
// 恢复成可抛出的 JS 错误值 (非 nil 时调用方应直接返回它)。
func ownPropResult(f func() bool) (result bool, errVal object.Value) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(*object.Error); ok {
				errVal = e
				return
			}
			panic(r)
		}
	}()
	return f(), nil
}

// thisToObject 实现 ToObject(this): null / undefined 抛 TypeError, 原始值经
// ToObject 包装, 对象原样返回。
func thisToObject(this object.Value) (object.Value, object.Value) {
	if this == nil {
		return nil, object.NewTypeError("Cannot convert undefined or null to object")
	}
	switch this.(type) {
	case *object.Undefined, *object.Null:
		return nil, object.NewTypeError("Cannot convert undefined or null to object")
	}
	return toObjectValue(this), nil
}

// getPropWithReceiver 以显式 receiver 读取字符串键属性 (访问器 this 绑到
// receiver 而非属性所在对象), 异常经回调桥作为第三返回值上报。
func getPropWithReceiver(o object.Value, name string, receiver object.Value) (object.Value, bool, object.Value) {
	if gr, ok := o.(interface {
		GetPropertyWithReceiver(string, object.Value) (object.Value, bool)
	}); ok {
		v, found := gr.GetPropertyWithReceiver(name, receiver)
		if thrown := callbackThrown(); thrown != nil {
			return nil, false, thrown
		}
		return v, found, nil
	}
	v, found := o.GetProperty(name)
	if thrown := callbackThrown(); thrown != nil {
		return nil, false, thrown
	}
	return v, found, nil
}

// toPropertyKeyValue 实现 ToPropertyKey (返回 Symbol 或 String 键值本身):
// 先 @@toPrimitive(hint="string"), 再 OrdinaryToPrimitive(toString → valueOf);
// 结果必须是原始值, Symbol 原样保留, 其余经 ToString。
func toPropertyKeyValue(v object.Value) (object.Value, object.Value) {
	if v == nil {
		return object.NewString("undefined"), nil
	}
	if isPrimitiveValue(v) {
		if sym, ok := v.(*object.Symbol); ok {
			return sym, nil
		}
		return object.NewString(object.ToString(v)), nil
	}
	var prim object.Value
	if sym := object.GetGlobalSymbol("Symbol.toPrimitive"); sym != nil {
		method, errVal := assignGetValue(v, sym)
		if errVal != nil {
			return nil, errVal
		}
		if method != nil && method != object.UndefinedSingleton && method != object.NullSingleton {
			if !object.IsCallable(method) {
				return nil, object.NewTypeError("@@toPrimitive is not a function")
			}
			r := object.CallFunction(method, v, object.NewString("string"))
			if thrown := callbackThrown(); thrown != nil {
				return nil, thrown
			}
			if r == nil {
				r = object.UndefinedSingleton
			}
			if !isPrimitiveValue(r) {
				return nil, object.NewTypeError("Cannot convert object to primitive value")
			}
			prim = r
		}
	}
	if prim == nil {
		for _, name := range []string{"toString", "valueOf"} {
			fn, errVal := assignGetValue(v, object.NewString(name))
			if errVal != nil {
				return nil, errVal
			}
			if fn == nil || fn == object.UndefinedSingleton || !object.IsCallable(fn) {
				continue
			}
			r := object.CallFunction(fn, v)
			if thrown := callbackThrown(); thrown != nil {
				return nil, thrown
			}
			if r != nil && isPrimitiveValue(r) {
				prim = r
				break
			}
		}
		if prim == nil {
			return nil, object.NewTypeError("Cannot convert object to primitive value")
		}
	}
	if sym, ok := prim.(*object.Symbol); ok {
		return sym, nil
	}
	return object.NewString(object.ToString(prim)), nil
}

// hasOwnPropertyImpl 实现 hasOwnProperty:
// 1. P = ? ToPropertyKey(V); 2. O = ? ToObject(this); 3. HasOwnProperty(O, P)。
func hasOwnPropertyImpl(this object.Value, key object.Value) (bool, object.Value) {
	propKey, errVal := toPropertyKeyValue(key)
	if errVal != nil {
		return false, errVal
	}
	obj, errVal := thisToObject(this)
	if errVal != nil {
		return false, errVal
	}
	// Proxy: [[HasOwnProperty]] = [[GetOwnProperty]](P) 结果非 undefined。
	if p, ok := obj.(*object.Proxy); ok {
		d := proxyGetOwnPropertyDescriptor(p, propKey)
		if e, isErr := d.(*object.Error); isErr {
			return false, e
		}
		return d != nil && d != object.UndefinedSingleton, nil
	}
	if sym, ok := propKey.(*object.Symbol); ok {
		if sp, ok := obj.(object.SymbolPropertyStore); ok {
			_, found := sp.GetSymbolPropertyDescriptor(sym)
			return found, nil
		}
		return false, nil
	}
	s, ok := propKey.(*object.String)
	if !ok {
		return false, nil
	}
	// 模块命名空间: HasProperty 对导出名恒 true, 但未初始化绑定要抛
	// ReferenceError (hasOwnProperty 走 [[GetOwnProperty]])。
	if o, ok := obj.(*object.Object); ok && o.Namespace != nil {
		_, found, uninit := o.Namespace.NamespaceLookup(s.Value)
		if uninit {
			return false, object.NamespaceReferenceError(s.Value)
		}
		return found, nil
	}
	if store, ok := obj.(object.OwnPropertyStore); ok {
		return store.HasOwn(s.Value), nil
	}
	if t, ok := obj.(*object.String); ok {
		if s.Value == "length" {
			return true, nil
		}
		if idx, err := strconv.Atoi(s.Value); err == nil && idx >= 0 {
			return idx < len([]rune(t.Value)), nil
		}
	}
	return false, nil
}

// propertyIsEnumerableImpl: P = ? ToPropertyKey(V); O = ? ToObject(this);
// desc = O.[[GetOwnProperty]](P); 返回 desc 存在且 Enumerable 为 true。
func propertyIsEnumerableImpl(this object.Value, key object.Value) (bool, object.Value) {
	propKey, errVal := toPropertyKeyValue(key)
	if errVal != nil {
		return false, errVal
	}
	obj, errVal := thisToObject(this)
	if errVal != nil {
		return false, errVal
	}
	if p, ok := obj.(*object.Proxy); ok {
		d := proxyGetOwnPropertyDescriptor(p, propKey)
		if e, isErr := d.(*object.Error); isErr {
			return false, e
		}
		if d == nil || d == object.UndefinedSingleton {
			return false, nil
		}
		en := resDescBool(d, "enumerable")
		if thrown := callbackThrown(); thrown != nil {
			return false, thrown
		}
		return en, nil
	}
	if sym, ok := propKey.(*object.Symbol); ok {
		if sp, ok := obj.(object.SymbolPropertyStore); ok {
			d, found := sp.GetSymbolPropertyDescriptor(sym)
			return found && d.Enumerable, nil
		}
		return false, nil
	}
	s, ok := propKey.(*object.String)
	if !ok {
		return false, nil
	}
	// 模块命名空间: 未初始化绑定抛 ReferenceError; 导出名可枚举 true。
	if o, ok := obj.(*object.Object); ok && o.Namespace != nil {
		_, found, uninit := o.Namespace.NamespaceLookup(s.Value)
		if uninit {
			return false, object.NamespaceReferenceError(s.Value)
		}
		return found, nil
	}
	if store, ok := obj.(object.OwnPropertyStore); ok {
		desc, found := store.OwnDescriptor(s.Value)
		return found && desc.Enumerable, nil
	}
	if _, ok := obj.(*object.String); ok {
		return hasOwnPropertyImpl(obj, propKey)
	}
	return false, nil
}

// isPrototypeOfImpl 实现 Object.prototype.isPrototypeOf:
// 1. V 非对象 → false; 2. O = ? ToObject(this);
// 3. 沿 V.[[GetPrototypeOf]] 查找 SameValue(O, V)。
func isPrototypeOfImpl(this object.Value, v object.Value) (bool, object.Value) {
	if !object.IsObjectValue(v) {
		return false, nil
	}
	o, errVal := thisToObject(this)
	if errVal != nil {
		return false, errVal
	}
	cur := v
	for i := 0; i < 4096; i++ {
		next, errVal := targetProtoOf(cur)
		if errVal != nil {
			return false, errVal
		}
		if next == nil || next == object.NullSingleton {
			return false, nil
		}
		if next == o {
			return true, nil
		}
		cur = next
	}
	return false, nil
}

// propertyKeyString 把属性键转成普通属性名字符串。
func propertyKeyString(v object.Value) string {
	switch k := v.(type) {
	case *object.String:
		return k.Value
	case *object.Number:
		return numberKeyString(k.Value)
	case *object.Boolean:
		if k.Value {
			return "true"
		}
		return "false"
	case *object.BigInt:
		return k.Value.String()
	}
	return ""
}

// numberKeyString 数字索引字符串: 整数不带小数点，符合 ToString 的数组键规则。
func numberKeyString(f float64) string {
	if math.IsNaN(f) {
		return "NaN"
	}
	if math.IsInf(f, 1) {
		return "Infinity"
	}
	if math.IsInf(f, -1) {
		return "-Infinity"
	}
	return object.ToString(object.NewNumber(f))
}

// protoAccessThisCheck __proto__ getter/setter 的 ToObject 前置:
// undefined/null 抛 TypeError, 其余原始值经包装对象 (无实例属性)。
func protoAccessThisCheck(this object.Value) object.Value {
	switch this.(type) {
	case *object.Undefined, *object.Null:
		return object.NewTypeError("Object.prototype.__proto__ called on null or undefined")
	}
	return nil
}
