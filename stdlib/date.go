package stdlib

import (
	"math"
	"math/big"
	"time"

	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// setupDate 注册 Date 构造器 / Date.prototype / performance。
//
// 背景: JS 语言层此前完全没有 Date 与 performance (两者 typeof 都是 undefined,
// 全仓零注册) —— 看板 ryGXAJ。apps/ 里凡是涉及排序、分组、时间戳、耗时统计的
// 应用都拿不到任何时间源，只能退化成「采样序号」。
//
// 实现约束: 零 cgo、零第三方依赖 —— 直接用 Go 标准库 time。Date 的内部状态
// (time value) 存在 object.Date 结构体里，对 JS 层不可见 (Date 实例的自有
// 属性集合按规范必须为空)。
func setupDate(env *runtime.Environment, reg *object.RealmRegistry) {
	proto := setupDateProto(env)
	setRealmDateProto(reg, proto)

	// ===== Date 构造器 =====
	fn := object.NewBuiltin("Date", func(args ...object.Value) object.Value {
		// 规范 21.4.2.1: Date 作为普通函数调用 (非 new) 时忽略全部实参,
		// 返回当前时间的字符串形态 (Date() === new Date().toString())。
		if !object.IsConstructCall() {
			return object.NewString(object.NewDateNow().ToString())
		}
		applyProto := func(v object.Value) object.Value {
			if d, ok := v.(*object.Date); ok {
				if p := dateProtoFromNewTarget(object.PendingConstructTarget()); p != nil {
					d.SetProto(p)
				}
			}
			return v
		}
		switch len(args) {
		case 0:
			return applyProto(object.NewDateNow())
		case 1:
			d, errv := dateFromSingle(args[0])
			if errv != nil {
				return errv
			}
			return applyProto(d)
		default:
			d, errv := dateFromComponents(args)
			if errv != nil {
				return errv
			}
			return applyProto(d)
		}
	})
	// 让 OP_NEW / Reflect.construct 打开"经 new 调用"窗口, 构造器体据此
	// 区分 new Date(...) 与普通调用 Date() (后者返回当前时间字符串)。
	fn.RequiresNew = true
	fn.SetProperty("name", object.NewString("Date"))
	fn.SetFunctionLength(7)
	setCtorPrototype(fn, proto)
	proto.SetBuiltinProperty("constructor", fn)

	// ===== 静态方法 =====

	// Date.now(): 当前 time value。
	fn.SetProperty("now", object.NewBuiltin("now", func(args ...object.Value) object.Value {
		return object.NewNumber(float64(nowMillis()))
	}))

	// Date.parse(str): 解析字符串得到 time value, 失败 NaN。
	fn.SetProperty("parse", object.NewBuiltin("parse", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewNumber(math.NaN())
		}
		ms, ok := object.ParseDateString(toStr(args[0]))
		if !ok {
			return object.NewNumber(math.NaN())
		}
		return object.NewNumber(object.TimeClip(ms))
	}))

	// Date.UTC(y, m[, d[, h[, mi[, s[, ms]]]]]): 按 UTC 组装 time value。
	// 规范: month 缺省为 +0 (仅 year 省略时 year=undefined→NaN), date 缺省 1。
	fn.SetProperty("UTC", object.NewBuiltin("UTC", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewNumber(math.NaN())
		}
		nums, errv := dateArgNumbers(args, 0)
		if errv != nil {
			return errv
		}
		if len(nums) == 1 {
			nums = append(nums, 0)
		}
		return object.NewNumber(dateUTCFromNums(nums, true))
	}))

	env.Declare("Date", fn, false)

	// ===== performance 命名空间 =====
	setupPerformance(env, reg)
}

// dateProtoFromNewTarget 实现 GetPrototypeFromConstructor(newTarget, "%Date.prototype%"):
// 优先取 newTarget.prototype (对象值); 非对象时按 GetFunctionRealm(newTarget)
// 找该 realm 的 Date.prototype (闭包捕获的全局环境里查 Date 构造器), 最后
// 回落到当前 realm 的缺省 Date.prototype (返回 nil 表示调用方保持默认)。
func dateProtoFromNewTarget(nt object.Value) object.Value {
	if nt == nil || nt == object.UndefinedSingleton {
		return nil
	}
	if pv, found := nt.GetProperty("prototype"); found && object.IsObjectLike(pv) {
		return pv
	}
	if c, ok := nt.(*object.Closure); ok && c.Env != nil {
		if dv, ok2 := c.Env.Get("Date"); ok2 && dv != nil {
			if pv, ok3 := dv.GetProperty("prototype"); ok3 && object.IsObjectLike(pv) {
				return pv
			}
		}
	}
	return nil
}

// dateFromSingle 处理 new Date(v) 的单参形态。
//
// 规范 sec-date-value: v 为 Date 实例直接取 [[DateValue]];其余值先
// ToPrimitive (default hint, @@toPrimitive 优先, 用户钩子抛错传播):
// 原语为 String 走解析, 其余走 ToNumber。此前非 Date 对象直接 toFloat/toStr,
// 既不走 @@toPrimitive 也吞掉用户 valueOf/toString 的异常。
func dateFromSingle(v object.Value) (object.Value, object.Value) {
	if d, ok := v.(*object.Date); ok {
		return object.NewDate(d.TimeValue()), nil
	}
	prim, errv := dateToPrimitive(v, "default")
	if errv != nil {
		return nil, errv
	}
	switch val := prim.(type) {
	case *object.String:
		ms, ok := object.ParseDateString(val.Value)
		if !ok {
			return object.NewDate(math.NaN()), nil
		}
		return object.NewDate(object.TimeClip(ms)), nil
	case *object.Number:
		return object.NewDate(object.TimeClip(val.Value)), nil
	case *object.Boolean:
		if val.Value {
			return object.NewDate(1), nil
		}
		return object.NewDate(0), nil
	case *object.Null:
		// 规范: 非 String 原语走 ToNumber, ToNumber(null) = +0.
		return object.NewDate(0), nil
	case *object.Undefined:
		return object.NewDate(math.NaN()), nil
	case *object.Symbol:
		return nil, object.NewTypeError("Cannot convert a Symbol value to a number")
	case *object.BigInt:
		return nil, object.NewTypeError("Cannot convert a BigInt value to a number")
	}
	return object.NewDate(math.NaN()), nil
}

// dateArgNumbers 按实参顺序做规范 ToNumber (逐参 ? ToNumber, 遇错立即返回),
// 并补齐必填参数 (缺省按 undefined → NaN)。Date 构造器与 Date.UTC 共用。
func dateArgNumbers(args []object.Value, minRequired int) ([]float64, object.Value) {
	nums := make([]float64, 0, 7)
	for _, a := range args {
		uv := object.UnwrapPrimitive(a)
		if _, isSym := uv.(*object.Symbol); isSym {
			return nil, object.NewTypeError("Cannot convert a Symbol value to a number")
		}
		if _, isBig := uv.(*object.BigInt); isBig {
			return nil, object.NewTypeError("Cannot convert a BigInt value to a number")
		}
		n, errv := toFloatE(a)
		if errv != nil {
			return nil, errv
		}
		nums = append(nums, n)
	}
	for len(nums) < minRequired {
		nums = append(nums, math.NaN())
	}
	return nums, nil
}

// dateFromComponents 处理 new Date(y, m, d, h, mi, s, ms) 的多参形态。
// 缺位按 0 (日期为 1) 补齐;越界分量由 dateUTC 统一 Time Clip。
// 必须返回 *object.Date (而非 Number) —— 否则 new Date(y,m,...) 经 OP_NEW
// 的包装规则得到 PrimitiveObject, 实例上所有 Date 方法全部失效。
func dateFromComponents(args []object.Value) (object.Value, object.Value) {
	nums, errv := dateArgNumbers(args, 2)
	if errv != nil {
		return nil, errv
	}
	return object.NewDate(object.TimeClip(dateUTCFromNums(nums, false))), nil
}

// dateToPrimitive 实现规范的 ToPrimitive(v, hint) (hint: "default"/"number"/"string"):
// @@toPrimitive 优先 (沿原型链查找, getter 展开, 结果必须为原语),
// 否则 OrdinaryToPrimitive 按 hint 顺序取 valueOf/toString。
func dateToPrimitive(v object.Value, hint string) (object.Value, object.Value) {
	if v == nil || isPrimitiveValue(v) {
		return v, nil
	}
	sym := object.GetGlobalSymbol("Symbol.toPrimitive")
	if sym != nil {
		if desc, found := object.LookupSymbolPropertyDescriptorChain(v, sym); found {
			val := desc.Value
			if acc, isAcc := val.(*object.Accessor); isAcc {
				if acc.Getter == nil || !object.IsCallable(acc.Getter) {
					val = object.UndefinedSingleton
				} else {
					val = object.CallFunction(acc.Getter, v)
					if thr := callbackThrown(); thr != nil {
						return nil, thr
					}
				}
			}
			if val != nil && val != object.UndefinedSingleton {
				if !object.IsCallable(val) {
					return nil, object.NewTypeError("@@toPrimitive is not a function")
				}
				r := object.CallFunction(val, v, object.NewString(hint))
				if thr := callbackThrown(); thr != nil {
					return nil, thr
				}
				if r == nil {
					r = object.UndefinedSingleton
				}
				if isPrimitiveValue(r) {
					return r, nil
				}
				return nil, object.NewTypeError("Cannot convert object to primitive value")
			}
		}
	}
	order := []string{"valueOf", "toString"}
	if hint == "string" {
		order = []string{"toString", "valueOf"}
	}
	return dateOrdinaryToPrimitive(v, order)
}

// dateOrdinaryToPrimitive 实现 OrdinaryToPrimitive(O, hint) 的方法调用序列。
func dateOrdinaryToPrimitive(v object.Value, order []string) (object.Value, object.Value) {
	for _, name := range order {
		fn, _ := v.GetProperty(name)
		if e, isErr := fn.(*object.Error); isErr {
			return nil, e
		}
		if thr := callbackThrown(); thr != nil {
			return nil, thr
		}
		if fn == nil || !object.IsCallable(fn) {
			continue
		}
		r := object.CallFunction(fn, v)
		if thr := callbackThrown(); thr != nil {
			return nil, thr
		}
		if r != nil && isPrimitiveValue(r) {
			return r, nil
		}
	}
	return nil, object.NewTypeError("Cannot convert object to primitive value")
}

// dateUTCFromNums 由分量组装 time value。
//
// utcMode=true 对应 Date.UTC (分量按 UTC 解释);false 对应 new Date(y,m,...)
// (分量按宿主本地时区解释)。两者最终都经 TimeClip 收口到合法范围。
// MakeTime/MakeDate 按规范用 IEEE 754 浮点步骤求值 (fp-evaluation-order
// 族: 先截断分量到整数, 再按 ((h*3600000 + m*60000) + s*1000) + milli
// 的顺序相加, 最后 day*86400000 + time) —— 用 int 截断求和会在大分量
// 相消时丢精度。
func dateUTCFromNums(nums []float64, utcMode bool) float64 {
	if len(nums) == 0 {
		return math.NaN()
	}
	getf := func(i int, def float64) float64 {
		if i < len(nums) {
			return nums[i]
		}
		return def
	}
	year := getf(0, math.NaN())
	month := getf(1, 0)
	day := getf(2, 1)
	hour, min, sec, milli := getf(3, 0), getf(4, 0), getf(5, 0), getf(6, 0)

	if math.IsNaN(year) || math.IsInf(year, 0) ||
		math.IsNaN(month) || math.IsInf(month, 0) ||
		math.IsNaN(day) || math.IsInf(day, 0) ||
		math.IsNaN(hour) || math.IsInf(hour, 0) ||
		math.IsNaN(min) || math.IsInf(min, 0) ||
		math.IsNaN(sec) || math.IsInf(sec, 0) ||
		math.IsNaN(milli) || math.IsInf(milli, 0) {
		return math.NaN()
	}

	// 年份 0..99 按规范映射到 1900+year (基于 ToIntegerOrInfinity)。
	yr := math.Trunc(year)
	if yr >= 0 && yr <= 99 {
		yr = 1900 + yr
	}

	mo := math.Trunc(month)
	dt := math.Trunc(day)
	h := math.Trunc(hour)
	m := math.Trunc(min)
	sc := math.Trunc(sec)

	// MakeTime: ((h * msPerHour + m * msPerMinute) + s * msPerSecond) + milli
	tv := ((h*3600000 + m*60000) + sc*1000) + milli
	// MakeDay
	dayNum := makeDaySpec(yr, mo, dt)
	// MakeDate: day * msPerDay + time
	msUTC := dayNum*86400000 + tv
	if !utcMode {
		// 本地时间: 用 UTC 值（落在可表示范围内时）反推宿主时区偏移。
		if msUTC > -8.64e15 && msUTC < 8.64e15 {
			t := time.UnixMilli(int64(msUTC)).Local()
			_, off := t.Zone()
			return object.TimeClip(msUTC - float64(off)*1000)
		}
	}
	return object.TimeClip(msUTC)
}

// makeDaySpec 实现规范 MakeDay(year, month, date) 的浮点版本。
func makeDaySpec(year, month, date float64) float64 {
	ym := year + math.Floor(month/12)
	mn := month - math.Floor(month/12)*12
	// DayFromYear(ym)
	d := 365*(ym-1970) + math.Floor((ym-1969)/4) - math.Floor((ym-1901)/100) + math.Floor((ym-1601)/400)
	var cum [12]float64
	if ym == math.Trunc(ym/4)*4 && (ym != math.Trunc(ym/100)*100 || ym == math.Trunc(ym/400)*400) {
		cum = [12]float64{0, 31, 60, 91, 121, 152, 182, 213, 244, 274, 305, 335}
	} else {
		cum = [12]float64{0, 31, 59, 90, 120, 151, 181, 212, 243, 273, 304, 334}
	}
	mi := int(mn)
	if mi < 0 {
		mi = 0
	}
	if mi > 11 {
		mi = 11
	}
	return d + cum[mi] + date - 1
}

// nowMillis 返回当前 epoch 毫秒。单独抽出是为了让 performance.timeOrigin
// 与 Date.now 共享同一个时钟基准。
func nowMillis() int64 { return time.Now().UnixMilli() }

// setupDateProto 装配 %Date.prototype%。
//
// Getter 类的分量访问实现在 object.Date.GetProperty 里 (需要读实例内部的
// time value, 无法在共享原型上静态注册);这里只放行为方法与转换器。
func setupDateProto(env *runtime.Environment) *object.Object {
	p := object.NewObject()

	// ===== 取值方法族 (getTime / getFullYear / getUTCHours / ...) =====
	// 规范里这些是**方法** (调用要带括号), 不是访问器属性 —— 故一律注册为
	// BuiltinMethod。分量本无法在共享原型上静态取值, 由 this (Date 实例)
	// 提供各自的内部 time value。
	for name, fn := range map[string]func(*object.Date) float64{
		"getTime":            func(d *object.Date) float64 { return d.TimeValue() },
		"getFullYear":        localGetter(func(t time.Time) float64 { return float64(t.Year()) }),
		"getMonth":           localGetter(func(t time.Time) float64 { return float64(int(t.Month()) - 1) }),
		"getDate":            localGetter(func(t time.Time) float64 { return float64(t.Day()) }),
		"getDay":             localGetter(func(t time.Time) float64 { return float64(t.Weekday()) }),
		"getHours":           localGetter(func(t time.Time) float64 { return float64(t.Hour()) }),
		"getMinutes":         localGetter(func(t time.Time) float64 { return float64(t.Minute()) }),
		"getSeconds":         localGetter(func(t time.Time) float64 { return float64(t.Second()) }),
		"getMilliseconds":    localGetter(millisOf),
		"getUTCFullYear":     utcGetter(func(t time.Time) float64 { return float64(t.Year()) }),
		"getUTCMonth":        utcGetter(func(t time.Time) float64 { return float64(int(t.Month()) - 1) }),
		"getUTCDate":         utcGetter(func(t time.Time) float64 { return float64(t.Day()) }),
		"getUTCDay":          utcGetter(func(t time.Time) float64 { return float64(t.Weekday()) }),
		"getUTCHours":        utcGetter(func(t time.Time) float64 { return float64(t.Hour()) }),
		"getUTCMinutes":      utcGetter(func(t time.Time) float64 { return float64(t.Minute()) }),
		"getUTCSeconds":      utcGetter(func(t time.Time) float64 { return float64(t.Second()) }),
		"getUTCMilliseconds": utcGetter(millisOf),
		"getTimezoneOffset":  func(d *object.Date) float64 { return d.TimezoneOffset() },
	} {
		dateGetter(p, name, fn)
	}

	p.SetBuiltinProperty("valueOf", object.NewBuiltinMethod("valueOf", func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype.valueOf requires that 'this' be a Date")
		}
		return object.NewNumber(d.TimeValue())
	}))

	// Temporal 桥接: Date → Instant (毫秒转纳秒; 无效日期 RangeError)。
	p.SetBuiltinProperty("toTemporalInstant", object.NewBuiltinMethod("toTemporalInstant", func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype.toTemporalInstant requires that 'this' be a Date")
		}
		ms := d.TimeValue()
		if math.IsNaN(ms) || math.IsInf(ms, 0) {
			return object.NewErrorWithName("RangeError", "Invalid Date cannot be converted to Temporal.Instant")
		}
		// Temporal 命名空间是惰性物化的: 若脚本从未访问过 Temporal,
		// Temporal.Instant.prototype 还未注册, 返回的实例读取
		// epochNanoseconds 等 getter 会得到 undefined。这里触发一次物化
		// (惰性绑定物化后即普通值, 后续调用零成本)。
		if env != nil {
			env.Get("Temporal")
		}
		ns := new(big.Int).Mul(big.NewInt(int64(ms)), big.NewInt(object.NanosPerMillisecond))
		return object.NewTemporalInstant(ns)
	}))

	// ===== 字符串形态 =====
	p.SetBuiltinProperty("toString", object.NewBuiltinMethod("toString", func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype.toString requires that 'this' be a Date")
		}
		return object.NewString(d.ToString())
	}))

	p.SetBuiltinProperty("toISOString", object.NewBuiltinMethod("toISOString", func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype.toISOString requires that 'this' be a Date")
		}
		if !d.Valid() {
			return object.NewErrorWithName("RangeError", "Date.prototype.toISOString called on non-finite value")
		}
		return object.NewString(d.ToISOString())
	}))

	p.SetBuiltinProperty("toJSON", object.NewBuiltinMethod("toJSON", func(this object.Value, args ...object.Value) object.Value {
		// 规范 sec-date.prototype.tojson: ToObject(this) → ToPrimitive(O, number)
		// → 非有限 Number 返回 null → Invoke(O, "toISOString")。对 this 不要求
		// 是 Date 实例 (可作用于任意对象/原始值, 只要其有 toISOString)。
		if this == nil || isUndefinedValue(this) || isNullValue(this) {
			return object.NewTypeError("Date.prototype.toJSON called on null or undefined")
		}
		o := toObjectValue(this)
		tv, errv := dateToPrimitive(o, "number")
		if errv != nil {
			return errv
		}
		if num, isNum := tv.(*object.Number); isNum {
			if math.IsNaN(num.Value) || math.IsInf(num.Value, 0) {
				return object.NullSingleton
			}
		}
		if _, isBig := tv.(*object.BigInt); isBig {
			return object.NewTypeError("Date.prototype.toJSON: BigInt is not convertible to a number")
		}
		fn, _ := o.GetProperty("toISOString")
		if e, isErr := fn.(*object.Error); isErr {
			return e
		}
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		if fn == nil || !object.IsCallable(fn) {
			return object.NewTypeError("toISOString is not a function")
		}
		r := object.CallFunction(fn, o)
		if thr := callbackThrown(); thr != nil {
			return thr
		}
		if r == nil {
			return object.UndefinedSingleton
		}
		return r
	}))

	p.SetBuiltinProperty("toUTCString", object.NewBuiltinMethod("toUTCString", func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype.toUTCString requires that 'this' be a Date")
		}
		return object.NewString(d.ToUTCString())
	}))

	p.SetBuiltinProperty("toGMTString", object.NewBuiltinMethod("toGMTString", func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype.toGMTString requires that 'this' be a Date")
		}
		return object.NewString(d.ToUTCString())
	}))

	p.SetBuiltinProperty("toDateString", object.NewBuiltinMethod("toDateString", func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype.toDateString requires that 'this' be a Date")
		}
		return object.NewString(d.ToDateString())
	}))

	p.SetBuiltinProperty("toTimeString", object.NewBuiltinMethod("toTimeString", func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype.toTimeString requires that 'this' be a Date")
		}
		return object.NewString(d.ToTimeString())
	}))

	// 本运行时没有 Intl / 本地化数据, toLocaleString 退化为 toString。
	p.SetBuiltinProperty("toLocaleString", object.NewBuiltinMethod("toLocaleString", func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype.toLocaleString requires that 'this' be a Date")
		}
		return object.NewString(d.ToString())
	}))
	p.SetBuiltinProperty("toLocaleDateString", object.NewBuiltinMethod("toLocaleDateString", func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype.toLocaleDateString requires that 'this' be a Date")
		}
		return object.NewString(d.ToDateString())
	}))
	p.SetBuiltinProperty("toLocaleTimeString", object.NewBuiltinMethod("toLocaleTimeString", func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype.toLocaleTimeString requires that 'this' be a Date")
		}
		return object.NewString(d.ToTimeString())
	}))

	// ===== Setter =====
	// Setter 全族 (rFXXbq: 此前只有 setTime, 其余 setXxx 整体缺失)。
	// 规范语义: 分量分解 (本地或 UTC) → 替换指定分量 → MakeTime/MakeDay 重组
	// → TimeClip 收口。任一分量 NaN ⇒ [[Date]] 置为 invalid (NaN)。
	// setFullYear 族不做 0..99 → 1900+y 映射 (仅 setYear / 构造器做)。
	p.SetBuiltinProperty("setTime", object.NewBuiltinMethod("setTime", func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype.setTime requires that 'this' be a Date")
		}
		arg := object.Value(object.UndefinedSingleton)
		if len(args) > 0 {
			arg = args[0]
		}
		t, errv := toFloatE(arg)
		if errv != nil {
			return errv
		}
		*d = *object.NewDate(object.TimeClip(t))
		return object.NewNumber(d.TimeValue())
	}))

	installDateSetters(p)

	// ===== @@toPrimitive =====
	// 有了它, `date1 - date2` / `date + ""` / Date 参与比较算术才会走规范路径
	// (default hint → string)。
	toPrim := object.NewBuiltinMethod("[Symbol.toPrimitive]", func(this object.Value, args ...object.Value) object.Value {
		// 规范 sec-date.prototype-@@toprimitive: O 必须是对象 (不要求是 Date),
		// hint 必须是 "string"/"number"/"default" 之一否则 TypeError,
		// 之后走普通 OrdinaryToPrimitive(O, tryFirst) (不读 [[DateValue]])。
		if this == nil || isPrimitiveValue(this) {
			return object.NewErrorWithName("TypeError", "Date.prototype[Symbol.toPrimitive] called on non-object")
		}
		if len(args) == 0 {
			return object.NewErrorWithName("TypeError", "Invalid hint")
		}
		hs, ok := args[0].(*object.String)
		if !ok {
			return object.NewErrorWithName("TypeError", "Invalid hint")
		}
		hint := hs.Value
		var tryFirst string
		switch hint {
		case "string", "default":
			tryFirst = "string"
		case "number":
			tryFirst = "number"
		default:
			return object.NewErrorWithName("TypeError", "Invalid hint: "+hint)
		}
		order := []string{"valueOf", "toString"}
		if tryFirst == "string" {
			order = []string{"toString", "valueOf"}
		}
		r, errv := dateOrdinaryToPrimitive(this, order)
		if errv != nil {
			return errv
		}
		return r
	})
	toPrim.SetFunctionLength(1)
	p.SetBuiltinSymbolProperty(object.GetGlobalSymbol("Symbol.toPrimitive"), toPrim)

	return p
}

// dateGetter 定义 Date.prototype 上的取值方法 (getXxx() 一族)。
//
// 统一处理「this 不是 Date → TypeError」与「Invalid Date → NaN」两条边界。
func dateGetter(p *object.Object, name string, f func(*object.Date) float64) {
	p.SetBuiltinProperty(name, object.NewBuiltinMethod(name, func(this object.Value, args ...object.Value) object.Value {
		d, ok := this.(*object.Date)
		if !ok {
			return object.NewErrorWithName("TypeError", "Date.prototype."+name+" requires that 'this' be a Date")
		}
		return object.NewNumber(f(d))
	}))
}

// localGetter 把「按宿主本地时区取分量」的函数适配成 Date 取值方法。
func localGetter(f func(time.Time) float64) func(*object.Date) float64 {
	return func(d *object.Date) float64 {
		t, ok := d.LocalTime()
		if !ok {
			return math.NaN()
		}
		return f(t)
	}
}

// utcGetter 同 localGetter, 但恒按 UTC 投影。
func utcGetter(f func(time.Time) float64) func(*object.Date) float64 {
	return func(d *object.Date) float64 {
		t, ok := d.UTCTime()
		if !ok {
			return math.NaN()
		}
		return f(t)
	}
}

// millisOf 取出毫秒分量。
func millisOf(t time.Time) float64 { return float64(t.Nanosecond() / int(time.Millisecond)) }

// setupPerformance 注册 performance 命名空间。
//
// 最小面是 performance.now(): 相对某个固定起点的单调毫秒读数 (含小数),
// 这是 JS 侧唯一可用的高精度计时源 —— 此前完全没有, 耗时统计只能靠
// Date.now() 的毫秒粗粒度。
func setupPerformance(env *runtime.Environment, reg *object.RealmRegistry) {
	var p = object.NewObject()

	// timeOrigin 取值语义: performance.now() 的零点对应的 epoch 毫秒
	// (宿主时间基准)。与 Date.now() 同一时钟。
	origin := float64(nowMillis())

	p.SetBuiltinProperty("now", object.NewBuiltin("now", func(args ...object.Value) object.Value {
		return object.NewNumber(float64(nowMillis()) - origin)
	}))
	p.SetBuiltinProperty("timeOrigin", object.NewNumber(origin))
	p.SetBuiltinProperty("toJSON", object.NewBuiltin("toJSON", func(args ...object.Value) object.Value {
		return p
	}))
	setToStringTag(p, "Performance")
	setNamespaceProto(p, reg)

	env.Declare("performance", p, false)
}

// ===== Date.prototype Setter 全族 =====

// datePartsOf 把 time value 分解为 [year, month, day, hour, min, sec, milli]
// 七分量 (utc=true 按 UTC, 否则按宿主本地时区)。
func datePartsOf(ms float64, utc bool) [7]float64 {
	// 规范 (YearFromTime/MonthFromTime/... 抽象操作): time value 是 NaN 时
	// 全部分量为 NaN。此前 int64(NaN) 被 Go 转成平台相关值, 产生"垃圾日期"
	// —— invalid date 的 set* 读到假分量 (B6 rBxRld)。
	if math.IsNaN(ms) || math.IsInf(ms, 0) {
		return [7]float64{math.NaN(), math.NaN(), math.NaN(), math.NaN(), math.NaN(), math.NaN(), math.NaN()}
	}
	t := time.UnixMilli(int64(ms))
	if utc {
		t = t.UTC()
	} else {
		t = t.Local()
	}
	return [7]float64{
		float64(t.Year()), float64(int(t.Month()) - 1), float64(t.Day()),
		float64(t.Hour()), float64(t.Minute()), float64(t.Second()),
		float64(t.Nanosecond() / int(time.Millisecond)),
	}
}

// dateSetArg 把 ToNumber(args[i]) 写入 parts[idx] (越界参数忽略, 与规范
// 可选参数缺省语义一致 —— 缺省即"保留原分量")。
// 返回值非 nil 表示用户 valueOf/toString 抛错, 必须原样传播 (规范 ? ToNumber)。
// mask 记录哪些槽由实参提供, 供 setFullYear/setYear 族在 [[DateValue]] 为
// NaN 时把未覆盖分量回填到 +0 的分量 (规范步骤 5: If t is NaN, set t to +0)。
func dateSetArg(parts *[7]float64, mask *[7]bool, idx int, args []object.Value, i int) object.Value {
	if i < len(args) {
		n, errVal := toFloatE(args[i])
		if errVal != nil {
			return errVal
		}
		parts[idx] = n
		mask[idx] = true
		return nil
	}
	if i == 0 {
		// 首个参数是必填位: 缺省实参按 undefined 处理, ToNumber(undefined)=NaN
		// (date.setHours() === NaN 族)。
		parts[idx] = math.NaN()
		mask[idx] = true
	}
	return nil
}

// datePartsOfInto 是 datePartsOf 的写入变体 (setter 路径语义一致)。
func datePartsOfInto(ms float64, utc bool, out *[7]float64) {
	*out = datePartsOf(ms, utc)
}

// datePartsNaN 检查任一分量是否 NaN (规范: MakeTime/MakeDay 传播 NaN)。
func datePartsNaN(parts *[7]float64) bool {
	for _, x := range parts {
		// MakeTime/MakeDay 对任一非有限分量 (NaN 或 ±Infinity) 都返回 NaN。
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return true
		}
	}
	return false
}

// installDateSetters 注册 Date.prototype 的 setXxx 方法族。
// fieldSet 按规范把实参写入分量槽: 前缀可选项依次替换相邻分量。
// 每个参数都走规范 ? ToNumber —— 用户 valueOf/toString 抛错必须原样传播,
// 且与 this 的 time value 是否 NaN 无关 (规范先读 thisTimeValue 再 ToNumber)。
func installDateSetters(p *object.Object) {
	type setterSpec struct {
		name string
		utc  bool
		// fullYear: setFullYear / setYear 族 —— [[DateValue]] 为 NaN 时
		// 步骤 5 把 t 置 +0 继续组合 (其余 setter 直接返回 NaN 不回写)。
		fullYear bool
		// set 把实参写进七分量槽 (槽序: y m d h mi s ms)。
		// 返回非 nil 表示参数强转抛错, 调用方应立即返回该错误。
		set func(parts *[7]float64, mask *[7]bool, args []object.Value) object.Value
	}
	setOne := func(parts *[7]float64, mask *[7]bool, args []object.Value, idx, i int) object.Value {
		return dateSetArg(parts, mask, idx, args, i)
	}
	specs := []setterSpec{
		{"setMilliseconds", false, false, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value { return setOne(p, m, a, 6, 0) }},
		{"setUTCMilliseconds", true, false, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value { return setOne(p, m, a, 6, 0) }},
		{"setSeconds", false, false, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value {
			if e := setOne(p, m, a, 5, 0); e != nil {
				return e
			}
			return setOne(p, m, a, 6, 1)
		}},
		{"setUTCSeconds", true, false, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value {
			if e := setOne(p, m, a, 5, 0); e != nil {
				return e
			}
			return setOne(p, m, a, 6, 1)
		}},
		{"setMinutes", false, false, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value {
			for j, idx := range []int{4, 5, 6} {
				if e := setOne(p, m, a, idx, j); e != nil {
					return e
				}
			}
			return nil
		}},
		{"setUTCMinutes", true, false, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value {
			for j, idx := range []int{4, 5, 6} {
				if e := setOne(p, m, a, idx, j); e != nil {
					return e
				}
			}
			return nil
		}},
		{"setHours", false, false, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value {
			for j, idx := range []int{3, 4, 5, 6} {
				if e := setOne(p, m, a, idx, j); e != nil {
					return e
				}
			}
			return nil
		}},
		{"setUTCHours", true, false, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value {
			for j, idx := range []int{3, 4, 5, 6} {
				if e := setOne(p, m, a, idx, j); e != nil {
					return e
				}
			}
			return nil
		}},
		{"setDate", false, false, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value { return setOne(p, m, a, 2, 0) }},
		{"setUTCDate", true, false, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value { return setOne(p, m, a, 2, 0) }},
		{"setMonth", false, false, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value {
			if e := setOne(p, m, a, 1, 0); e != nil {
				return e
			}
			return setOne(p, m, a, 2, 1)
		}},
		{"setUTCMonth", true, false, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value {
			if e := setOne(p, m, a, 1, 0); e != nil {
				return e
			}
			return setOne(p, m, a, 2, 1)
		}},
		// setFullYear 族: 无 0..99 映射 (规范 MakeYear 直取整值)。
		{"setFullYear", false, true, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value {
			if e := setOne(p, m, a, 0, 0); e != nil {
				return e
			}
			if e := setOne(p, m, a, 1, 1); e != nil {
				return e
			}
			return setOne(p, m, a, 2, 2)
		}},
		{"setUTCFullYear", true, true, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value {
			if e := setOne(p, m, a, 0, 0); e != nil {
				return e
			}
			if e := setOne(p, m, a, 1, 1); e != nil {
				return e
			}
			return setOne(p, m, a, 2, 2)
		}},
		// setYear (Annex B): 0..99 → 1900+y; NaN → invalid date。
		{"setYear", false, true, func(p *[7]float64, m *[7]bool, a []object.Value) object.Value {
			if e := setOne(p, m, a, 0, 0); e != nil {
				return e
			}
			y := p[0]
			if y >= 0 && y <= 99 {
				p[0] = y + 1900
			}
			return nil
		}},
	}
	for _, sp := range specs {
		sp := sp
		p.SetBuiltinProperty(sp.name, object.NewBuiltinMethod(sp.name, func(this object.Value, args ...object.Value) object.Value {
			d, ok := this.(*object.Date)
			if !ok {
				return object.NewErrorWithName("TypeError", "Date.prototype."+sp.name+" requires that 'this' be a Date")
			}
			// 规范 (2024 起, date-value-read-before-tonumber 族): 步骤 3 先读
			// [[DateValue]], 步骤 4 逐参数 ? ToNumber —— 用户 valueOf/toString
			// 钩子在此期间可能改写日期 (setTime) 且抛错传播; 步骤 5 的 NaN
			// 分支判定其后, 且**不得回写** [[DateValue]] (保留钩子写入的值)。
			tv := d.TimeValue()
			var parts [7]float64
			var mask [7]bool
			datePartsOfInto(tv, sp.utc, &parts)
			if errVal := sp.set(&parts, &mask, args); errVal != nil {
				return errVal
			}
			if math.IsNaN(tv) {
				if !sp.fullYear {
					// setDate/setSeconds/... 族 (步骤 5): t 是 NaN ⇒ 返回 NaN,
					// 不回写 —— valueOf 期间 setTime 的写入必须保留。
					return object.NewNumber(math.NaN())
				}
				// setFullYear/setYear 族 (步骤 5): t 置 +0 —— 未由实参覆盖的
				// 分量取自 t=+0 的 UTC 分量 (1970/0/1 0:0:0.0; 注意不是
				// LocalTime(0), 否则本地时区会带出 08:00 偏移)。
				base := [7]float64{1970, 0, 1, 0, 0, 0, 0}
				for i := range parts {
					if !mask[i] {
						parts[i] = base[i]
					}
				}
			}
			if datePartsNaN(&parts) {
				*d = *object.NewDate(math.NaN())
				return object.NewNumber(math.NaN())
			}
			ms := object.BuildTimeValue(int(parts[0]), int(parts[1]), int(parts[2]),
				int(parts[3]), int(parts[4]), int(parts[5]), int(parts[6]), sp.utc)
			*d = *object.NewDate(object.TimeClip(ms))
			return object.NewNumber(d.TimeValue())
		}))
	}
}
