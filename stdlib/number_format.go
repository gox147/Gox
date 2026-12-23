package stdlib

import (
	"math"
	"math/big"
	"strconv"
	"strings"
)

// 本文件实现 Number.prototype.toFixed / toPrecision / toExponential 的
// 规范十进制格式化 (sec-number.prototype.tofixed / toprecision / toexponential)。
//
// 为什么不直接用 strconv.FormatFloat:
//   - ES 规范要求"两个候选 n 等距时取较大者" (四舍五入远离零), Go 是
//     round-half-to-even: (25).toExponential(0) 规范要 "3e+1", Go 给
//     "2e+01"; (2.5).toFixed(0) 同理;
//   - toPrecision 的定点/指数切换、有效数字补零 (7).toPrecision(2) = "7.0"、
//     零的展开 (0).toPrecision(2) = "0.0"、指数不补零 (1e+2 而非 1e+02)
//     都要按规范步骤拼装, FormatFloat('g') 直接输出满足不了。
// 因此这里用 big.Rat 取 float64 的精确有理数值, 按 10 的幂精确缩放后做
// 半值进位取整, 再按规范格式拼字符串。

// pow10Rat 返回 10^n 的有理数表示 (n 可为负)。
func pow10Rat(n int) *big.Rat {
	if n >= 0 {
		return new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(n)), nil))
	}
	d := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(-n)), nil)
	return new(big.Rat).SetFrac(big.NewInt(1), d)
}

// roundHalfUpRat 对非负有理数 r 返回 floor(r + 1/2) (半值向上进位)。
func roundHalfUpRat(r *big.Rat) *big.Int {
	num, den := r.Num(), r.Denom()
	q := new(big.Int).Quo(num, den)
	rem := new(big.Int).Rem(num, den)
	rem.Lsh(rem, 1)
	if rem.Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	return q
}

// roundSignificant 把正有限数 absX 舍入到 p 位有效数字, 返回 p 位数字串
// (无小数点, 首位非零) 与十进制指数 e (值 ≈ digits × 10^(e-p+1))。
func roundSignificant(absX float64, p int) (string, int) {
	r := new(big.Rat).SetFloat64(absX)
	// 指数必须由精确有理值判定: 最短往返表示会把 1e-21 的 double
	// (实为 9.999999999999999075e-22) 写成 "1e-21", 其指数领先一位,
	// 直接拿来当 e 会让 toPrecision(16) 输出 1.000000000000000e-21
	// (规范期望 9.999999999999999e-22)。
	e := int(math.Floor(math.Log10(absX)))
	for r.Cmp(pow10Rat(e)) < 0 {
		e--
	}
	for r.Cmp(pow10Rat(e+1)) >= 0 {
		e++
	}
	scaled := new(big.Rat).Mul(r, pow10Rat(p-1-e))
	q := roundHalfUpRat(scaled)
	s := q.String()
	if len(s) > p {
		// 进位到 10^p: 指数 +1, 数字串截成 p 位 ("100..0")。
		e++
		s = s[:p]
	}
	for len(s) < p {
		s += "0"
	}
	return s, e
}

// formatToExponential 按 sec-number.prototype.toexponential 的格式串:
// digits[0] [ "." digits[1:] ] "e" ("+"|"-") 无前导零指数。
func formatToExponential(x float64, f int) string {
	if x == 0 {
		// 规范里 -0 的符号在 `x < 0` 判定下为假, 不输出负号。
		out := "0"
		if f > 0 {
			out += "." + strings.Repeat("0", f)
		}
		return out + "e+0"
	}
	neg := math.Signbit(x)
	digits, e := roundSignificant(math.Abs(x), f+1)
	out := digits[:1]
	if f > 0 {
		out += "." + digits[1:]
	}
	if e >= 0 {
		out += "e+" + strconv.Itoa(e)
	} else {
		out += "e-" + strconv.Itoa(-e)
	}
	if neg {
		out = "-" + out
	}
	return out
}

// formatToFixed 按 sec-number.prototype.tofixed 的格式串: 固定 f 位小数,
// 精确按二进制值四舍五入 (半值向上)。
func formatToFixed(x float64, f int) string {
	if x == 0 {
		x = 0 // -0 不带符号
	}
	neg := x < 0
	ax := math.Abs(x)
	r := new(big.Rat).SetFloat64(ax)
	scaled := new(big.Rat).Mul(r, pow10Rat(f))
	q := roundHalfUpRat(scaled)
	digits := q.String()
	var out string
	if f == 0 {
		out = digits
	} else {
		if len(digits) <= f {
			digits = strings.Repeat("0", f+1-len(digits)) + digits
		}
		out = digits[:len(digits)-f] + "." + digits[len(digits)-f:]
	}
	if neg {
		out = "-" + out
	}
	return out
}

// formatToPrecision 按 sec-number.prototype.toprecision 步骤 10-14 拼装:
//
//	e < -6 或 e >= p → 指数形式; 否则定点,
//	e == p-1 → 纯整数; 0 <= e < p-1 → 小数点插在 e+1 位后;
//	e < 0 → "0." + (-e-1 个 0) + digits。
func formatToPrecision(x float64, p int) string {
	if x == 0 {
		if p == 1 {
			return "0"
		}
		return "0." + strings.Repeat("0", p-1)
	}
	neg := x < 0
	digits, e := roundSignificant(math.Abs(x), p)
	var out string
	switch {
	case e < -6 || e >= p:
		if p == 1 {
			out = digits
		} else {
			out = digits[:1] + "." + digits[1:]
		}
		if e >= 0 {
			out += "e+" + strconv.Itoa(e)
		} else {
			out += "e-" + strconv.Itoa(-e)
		}
	case e == p-1:
		out = digits
	case e >= 0:
		out = digits[:e+1] + "." + digits[e+1:]
	default:
		out = "0." + strings.Repeat("0", -e-1) + digits
	}
	if neg {
		out = "-" + out
	}
	return out
}
