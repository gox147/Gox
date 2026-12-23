package stdlib

import (
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/14752222/Gox/object"
)

// normalizeExponent 把 Go strconv.FormatFloat(...,'e',...) 产生的指数写法
// 规范为 ECMAScript Number::toString 的指数写法。
//
// Go 固定把指数写成至少 2 位 (e+00 / e-04 / e+21)，而 ES 规范 (sec-number-
// prototype-toexponential / Number::toString) 要求指数为**最少 1 位**的十进制
// 整数 (e+0 / e-4 / e+21) —— 只有一位时不补零。逐用例实测：test262
// Number/prototype/toExponential/* 期望 "3e+0"/"1e+0"/"0e+0"/"1.0000e-4"，
// 引擎原样输出 Go 的 "3e+00"/"1e+00"/"0e+00"/"1.0000e-04" 而整片失败。
// 只动 'e' 之后的指数段，底数 (含小数位) 原样保留，零退潮。
func normalizeExponent(s string) string {
	i := strings.IndexByte(s, 'e')
	if i < 0 {
		return s
	}
	mantissa, exp := s[:i], s[i+1:]
	// ECMAScript Number::toString 对负零不输出负号 (m 为 -0 时 s = "0")。
	// Go 的 FormatFloat(-0,'e') 输出 "-0e+00" / "-0.0e+00"。若底数去掉
	// 符号后只剩下 '0' 与 '.'（即负零），把负号去掉，小数位原样保留。
	if strings.HasPrefix(mantissa, "-") {
		allZero := true
		for j := 1; j < len(mantissa); j++ {
			if mantissa[j] != '0' && mantissa[j] != '.' {
				allZero = false
				break
			}
		}
		if allZero {
			mantissa = mantissa[1:]
		}
	}
	sign := ""
	if len(exp) > 0 && (exp[0] == '+' || exp[0] == '-') {
		sign, exp = exp[:1], exp[1:]
	}
	// 去掉前导零；全零 (e+00 / e-00) 收敛为单个 "0"。
	exp = strings.TrimLeft(exp, "0")
	if exp == "" {
		exp = "0"
	}
	return mantissa + "e" + sign + exp
}

// setupNumberProto 创建 Number.prototype 对象。
func setupNumberProto() *object.Object {
	p := object.NewObject()

	// thisNumber 取 toString/toFixed/... 的 this 数字值。
	// 规范: Number.prototype 自身就是 [[NumberData]] 为 0 的 Number 对象,
	// 因此 `Number.prototype.toString(2)` / `Number.prototype.toFixed.call(
	// Number.prototype)` 合法且等价于 0 (test262 S15.7.4.2_A2 全族依赖)。
	// 其余非 Number 接收器照旧 TypeError。
	thisNumber := func(method string, this object.Value) (*object.Number, object.Value) {
		if num, ok := object.UnwrapPrimitive(this).(*object.Number); ok {
			return num, nil
		}
		if this == object.Value(p) {
			return object.NewNumber(0), nil
		}
		return nil, thisTypeError("Number", method, this)
	}

	// toFixed(digits): 返回固定小数位数的字符串表示
	p.SetBuiltinProperty("toFixed", object.NewBuiltinMethod("toFixed", func(this object.Value, args ...object.Value) object.Value {
		num, errv := thisNumber("toFixed", this)
		if errv != nil {
			return errv
		}
		// 规范步骤顺序 (sec-number.prototype.tofixed):
		//   1. thisNumberValue
		//   2. f = ToIntegerOrInfinity(fractionDigits)  ← 对象/符号/BigInt 参数
		//      的 abrupt 完成必须先于 NaN/Inf 早退;
		//   3. f 非有限或 <0 / >100 → RangeError (NaN.toFixed(Infinity) 也要抛);
		//   5. x 非有限 → "NaN"/"±Infinity";
		//   6. |x| ≥ 1e21 → Number::toString(x)。
		f, errv := toIntE(argOrUndefined(args, 0))
		if errv != nil {
			return errv
		}
		if f < 0 || f > 100 {
			return object.NewRangeError("toFixed() digits argument must be between 0 and 100")
		}
		if isNaN(num.Value) {
			return object.NewString("NaN")
		}
		if math.IsInf(num.Value, 0) {
			if num.Value > 0 {
				return object.NewString("Infinity")
			}
			return object.NewString("-Infinity")
		}
		if math.Abs(num.Value) >= 1e21 {
			return object.NewString(num.Inspect())
		}
		return object.NewString(formatToFixed(num.Value, int(f)))
	}))

	// toPrecision(precision): 返回指定精度的字符串表示
	p.SetBuiltinProperty("toPrecision", object.NewBuiltinMethod("toPrecision", func(this object.Value, args ...object.Value) object.Value {
		num, errv := thisNumber("toPrecision", this)
		if errv != nil {
			return errv
		}
		// 规范步骤 (sec-number.prototype.toprecision):
		//   2. precision undefined → ToString(x)
		//   3. p = ToIntegerOrInfinity(precision)  ← 先于非有限判断
		//   4. x 非有限 → Number::toString(x)      ← 先于范围检查 (NaN.toPrecision(Infinity) 不抛)
		//   5. p < 1 或 p > 100 → RangeError
		if len(args) == 0 || isUndefinedValue(args[0]) {
			return object.NewString(num.Inspect())
		}
		precision, errv := toIntE(args[0])
		if errv != nil {
			return errv
		}
		if isNaN(num.Value) {
			return object.NewString("NaN")
		}
		if math.IsInf(num.Value, 0) {
			if num.Value > 0 {
				return object.NewString("Infinity")
			}
			return object.NewString("-Infinity")
		}
		if precision < 1 || precision > 100 {
			return object.NewRangeError("toPrecision() precision argument must be between 1 and 100")
		}
		return object.NewString(formatToPrecision(num.Value, int(precision)))
	}))

	// toString(radix): 将数字转换为指定进制的字符串
	p.SetBuiltinProperty("toString", object.NewBuiltinMethod("toString", func(this object.Value, args ...object.Value) object.Value {
		num, errv := thisNumber("toString", this)
		if errv != nil {
			return errv
		}
		radix := int64(10)
		if len(args) > 0 && !isUndefinedValue(args[0]) {
			// 规范 21.1.3.5: radix = ToIntegerOrInfinity(radix) —— 对象
			// valueOf 抛错须传播, 且转换先于范围检查 (0..toString(poisoned)
			// 抛 Test262Error 而非把 0 当 radix 报 RangeError)。
			var errv object.Value
			radix, errv = toIntE(args[0])
			if errv != nil {
				return errv
			}
		}
		if radix < 2 || radix > 36 {
			return object.NewRangeError("toString() radix must be between 2 and 36")
		}
		if radix == 10 {
			return object.NewString(num.Inspect())
		}
		if isNaN(num.Value) {
			return object.NewString("NaN")
		}
		if math.IsInf(num.Value, 0) {
			if num.Value > 0 {
				return object.NewString("Infinity")
			}
			return object.NewString("-Infinity")
		}
		return object.NewString(formatFloatRadix(num.Value, int(radix)))
	}))

	// toLocaleString(): 本运行时无 Intl, 规范 21.1.3.4 的回退即
	// ToString(thisNumber) —— 但 this 必须是 Number (校验同 toString)。
	p.SetBuiltinProperty("toLocaleString", object.NewBuiltinMethod("toLocaleString", func(this object.Value, args ...object.Value) object.Value {
		num, errv := thisNumber("toLocaleString", this)
		if errv != nil {
			return errv
		}
		return object.NewString(num.Inspect())
	}))

	// toExponential(fractionDigits): 返回指数表示法字符串
	p.SetBuiltinProperty("toExponential", object.NewBuiltinMethod("toExponential", func(this object.Value, args ...object.Value) object.Value {
		num, errv := thisNumber("toExponential", this)
		if errv != nil {
			return errv
		}
		// 规范 sec-number.prototype.toexponential 的步骤顺序:
		//   1. thisNumberValue(this)
		//   2. f = ToIntegerOrInfinity(fractionDigits)  ← 可能在 Symbol / 对象
		//      valueOf/toString 钩子上 abrupt 完成, 必须先于非有限值判断
		//   4. x 非有限 → "NaN"/"±Infinity"
		//   8. f < 0 或 f > 100 → RangeError
		// 原先把 toIntE 放在 NaN/Inf 早退之后, 导致 NaN.toExponential(Symbol)
		// 与 valueOf/toString 抛错的对象参数被静默吞掉。
		var digits int64
		hasDigits := len(args) > 0 && !isUndefinedValue(args[0])
		if hasDigits {
			var errv object.Value
			digits, errv = toIntE(args[0])
			if errv != nil {
				return errv
			}
		}
		if isNaN(num.Value) {
			return object.NewString("NaN")
		}
		if math.IsInf(num.Value, 0) {
			if num.Value > 0 {
				return object.NewString("Infinity")
			}
			return object.NewString("-Infinity")
		}
		if hasDigits {
			// 规范: fractionDigits 必须在 [0, 100] 内，否则抛 RangeError
			if digits < 0 || digits > 100 {
				return object.NewRangeError("toExponential() fractionDigits argument must be between 0 and 100")
			}
			// 用精确十进制舍入 (半值向上) 格式化: (25).toExponential(0) 规范
			// 要 "3e+1", strconv 的 half-even 会给 "2e+01"。
			return object.NewString(formatToExponential(num.Value, int(digits)))
		}
		return object.NewString(normalizeExponent(strconv.FormatFloat(num.Value, 'e', -1, 64)))
	}))

	// valueOf(): 返回原始数字值 (规范: 非 Number 接收器抛 TypeError;
	// Number.prototype 自身即 Number 0 对象, 合法)
	p.SetBuiltinProperty("valueOf", object.NewBuiltinMethod("valueOf", func(this object.Value, args ...object.Value) object.Value {
		num, errv := thisNumber("valueOf", this)
		if errv != nil {
			return errv
		}
		return num
	}))

	return p
}


// formatFloatRadix 按指定进制 (2..36) 格式化有限数字。
// 与 V8 一致输出**最短往返**表示: 从 0 位小数起逐位增加, 取该位数下
// 四舍五入的近似串, 首个解析回原 float64 位型相同的位数即止
// (rFXXbq batch25 —— 旧实现 16 位截断, (0.1).toString(2) 错误)。
func formatFloatRadix(v float64, radix int) string {
	neg := math.Signbit(v) && v != 0
	abs := math.Abs(v)

	r := new(big.Rat).SetFloat64(abs)
	ip := new(big.Int).Quo(r.Num(), r.Denom()) // 向零截断
	frac := new(big.Rat).Sub(r, new(big.Rat).SetInt(ip))
	if frac.Num().Sign() == 0 {
		s := ip.Text(radix)
		if neg {
			s = "-" + s
		}
		return s
	}

	br := big.NewInt(int64(radix))
	// 整数部分进位上限: 整数 +1 时 ip 需 +1
	curIP := new(big.Int).Set(ip)
	const maxDigits = 1200
	d := 0
	for ; d <= maxDigits; d++ {
		// frac * radix^d 四舍五入到整数
		scaled := new(big.Rat).Mul(frac, new(big.Rat).SetInt(new(big.Int).Exp(br, big.NewInt(int64(d)), nil)))
		q, rem := new(big.Int).QuoRem(scaled.Num(), scaled.Denom(), new(big.Int))
		if rem.CmpAbs(big.NewInt(0)) != 0 {
			twice := new(big.Int).Lsh(rem.Abs(rem), 1)
			if twice.CmpAbs(scaled.Denom()) >= 0 {
				q.Add(q, big.NewInt(1))
			}
		}
		// 近似值 = curIP + q/radix^d, 若 q == radix^d 需进位
		limit := new(big.Int).Exp(br, big.NewInt(int64(d)), nil)
		carry := big.NewInt(0)
		if q.Cmp(limit) >= 0 {
			carry.Set(q.Div(q, limit)) // q/limit (恰为 1)
			q.Mod(q, limit)
		}
		cand := new(big.Rat).Add(
			new(big.Rat).SetInt(new(big.Int).Add(curIP, carry)),
			new(big.Rat).SetFrac(q, limit),
		)
		f, _ := cand.Float64()
		if math.Float64bits(f) == math.Float64bits(abs) {
			// 命中: 用进位后的整数部分输出
			ipStr := new(big.Int).Add(ip, carry).Text(radix)
			if d == 0 {
				if neg {
					return "-" + ipStr
				}
				return ipStr
			}
			// q 转成定长 d 位进制串 (前导零)
			ds := q.Text(radix)
			for len(ds) < d {
				ds = "0" + ds
			}
			out := ipStr + "." + ds
			if neg {
				out = "-" + out
			}
			return out
		}
		if d == maxDigits {
			break
		}
	}
	// 兜底 (理论不可达): 输出全精度展开
	scaled := new(big.Rat).Mul(frac, new(big.Rat).SetInt(new(big.Int).Exp(br, big.NewInt(maxDigits), nil)))
	q := new(big.Int).Quo(scaled.Num(), scaled.Denom())
	ds := q.Text(radix)
	for len(ds) < maxDigits {
		ds = "0" + ds
	}
	out := ip.Text(radix) + "." + ds
	if neg {
		out = "-" + out
	}
	return out
}
