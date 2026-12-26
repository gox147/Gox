package vm

import (
	"math"
	"math/big"
	"unicode/utf16"

	"github.com/14752222/Gox/bytecode"
	"github.com/14752222/Gox/object"
)

// 本文件实现 BigInt 参与的运算符语义。
//
// 之所以独立成文件: BigInt 与 Number 在 ECMAScript 中是两套互不相通的
// 数值体系，几乎所有二元/一元运算符都要先做一次"是否涉及 BigInt"的分支，
// 把这些分支塞进 vm.go 的主循环会让算术那一段难以阅读。
//
// 核心规则 (ECMAScript BigInt 语义):
//   - 同类型运算: BigInt op BigInt → BigInt
//   - 混合运算: BigInt op Number → TypeError (不允许隐式转换)
//   - 比较运算: BigInt 与 Number 允许比较 (数学值比较，不抛错)
//   - >>> (无符号右移) 与一元 + 对 BigInt 无定义 → TypeError
//   - / 是截断除法，除零抛 RangeError (不是 Infinity，BigInt 无 Infinity)

// jsThrow 描述一个待抛出的 JS 异常。
//
// VM 主循环中大量错误原本以 fmt.Errorf("TypeError: ...") 的形式直接返回，
// 那样会绕过 try/catch 的 handleThrow 流程，导致 `try { 1n + 1 } catch (e)`
// 捕获不到异常、直接终止脚本。这里用结构化类型承载错误名与消息，
// 由 throwJSError 统一转成 *object.Error 并走正常的抛出路径。
type jsThrow struct {
	Name    string
	Message string
}

func (e *jsThrow) Error() string { return e.Name + ": " + e.Message }

// errMixBigInt 是 BigInt 与 Number 混合算术的统一错误。
var errMixBigInt = &jsThrow{"TypeError", "Cannot mix BigInt with other types, use explicit conversions"}

// isTemporalValue 报告 v 是否是任一 Temporal 对象 (用于关系/算术运算的
// ToPrimitive 定点: 这些对象的 valueOf 按 spec 无条件抛 TypeError)。
func isTemporalValue(v object.Value) bool {
	switch v.Type() {
	case object.TEMPORAL_DURATION_OBJ, object.TEMPORAL_INSTANT_OBJ,
		object.TEMPORAL_PLAIN_DATETIME_OBJ, object.TEMPORAL_PLAIN_DATE_OBJ,
		object.TEMPORAL_PLAIN_TIME_OBJ, object.TEMPORAL_PLAIN_YM_OBJ,
		object.TEMPORAL_PLAIN_MD_OBJ, object.TEMPORAL_ZONED_DATETIME_OBJ,
		object.TEMPORAL_TIMEZONE_OBJ, object.TEMPORAL_CALENDAR_OBJ:
		return true
	}
	return false
}

// binaryArithmetic 处理所有二元算术/位运算符。
// 非 BigInt 路径保持原有的 double 语义不变。
func (vm *VM) binaryArithmetic(op bytecode.Opcode, a, b object.Value) (object.Value, error) {
	// T3-4 热点优化六: 数字+数字快路径 (与 addValues 同型)。跳过 BigInt
	// 断言 ×2 与 toNumber 类型分派 ×2，Number+Number 结果与通用路径逐位一致。
	// 快路径置于解包之前: 裸 Number 不必付两次包装断言, 包装对象走下方解包。
	if an, aIsNum := a.(*object.Number); aIsNum {
		if bn, bIsNum := b.(*object.Number); bIsNum {
			av, bv := an.Value, bn.Value
			switch op {
			case bytecode.OP_SUB:
				return object.NewNumber(av - bv), nil
			case bytecode.OP_MUL:
				return object.NewNumber(av * bv), nil
			case bytecode.OP_DIV:
				// Go 的 float64 除法本身严格遵循 IEEE 754 (含 ±0 符号位、
				// ±Infinity 与 NaN 传播); 手写 bv==0 分支会丢掉 -0 的符号位,
				// 并把 NaN 误判成 -Infinity, 直接交给 / 即可。
				return object.NewNumber(av / bv), nil
			case bytecode.OP_MOD:
				if bv == 0 {
					return object.NewNumber(math.NaN()), nil
				}
				return object.NewNumber(math.Mod(av, bv)), nil
			case bytecode.OP_POW:
				// 规范 6.1.6.1.3 Number::exponentiate: |base| == 1 且指数
				// 为 ±∞ 时结果为 NaN (Go math.Pow 按 IEEE 754 返回 1)。
				if math.Abs(av) == 1 && math.IsInf(bv, 0) {
					return object.NewNumber(math.NaN()), nil
				}
				return object.NewNumber(math.Pow(av, bv)), nil
			case bytecode.OP_BIT_AND:
				return object.NewNumber(float64(toInt32JS(av) & toInt32JS(bv))), nil
			case bytecode.OP_BIT_OR:
				return object.NewNumber(float64(toInt32JS(av) | toInt32JS(bv))), nil
			case bytecode.OP_BIT_XOR:
				return object.NewNumber(float64(toInt32JS(av) ^ toInt32JS(bv))), nil
			case bytecode.OP_SHL:
				return object.NewNumber(float64(toInt32JS(av) << (toUint32JS(bv) & 31))), nil
			case bytecode.OP_SHR:
				return object.NewNumber(float64(toInt32JS(av) >> (toUint32JS(bv) & 31))), nil
			case bytecode.OP_USHR:
				return object.NewNumber(float64(toUint32JS(av) >> (toUint32JS(bv) & 31))), nil
			}
			return object.UndefinedSingleton, nil
		}
	}
	// 规范 13.4/12.6.3: 先求值 lval/rval, 再按 lhs→rhs 顺序各自
	// ToPrimitive(number) → ToNumeric。此前把两侧 ToPrimitive 批量做在
	// ToNumeric 之前, 导致 lhs 返回 Symbol 时 rhs 的 valueOf 被错误求值
	// (order-of-evaluation 族)。
	na, err := vm.toNumericOperand(a)
	if err != nil {
		return nil, err
	}
	nb, err := vm.toNumericOperand(b)
	if err != nil {
		return nil, err
	}

	aBig, aIsBig := na.(*object.BigInt)
	bBig, bIsBig := nb.(*object.BigInt)

	switch {
	case aIsBig && bIsBig:
		return bigIntBinary(op, aBig, bBig)
	case aIsBig || bIsBig:
		return nil, errMixBigInt
	}

	an := na.(*object.Number).Value
	bn := nb.(*object.Number).Value
	switch op {
	case bytecode.OP_SUB:
		return object.NewNumber(an - bn), nil
	case bytecode.OP_MUL:
		return object.NewNumber(an * bn), nil
	case bytecode.OP_DIV:
		// 同快路径: IEEE 754 除零/NaN/带符号零语义由 float64 / 精确实现。
		return object.NewNumber(an / bn), nil
	case bytecode.OP_MOD:
		if bn == 0 {
			return object.NewNumber(math.NaN()), nil
		}
		return object.NewNumber(math.Mod(an, bn)), nil
	case bytecode.OP_POW:
		if math.Abs(an) == 1 && math.IsInf(bn, 0) {
			return object.NewNumber(math.NaN()), nil
		}
		return object.NewNumber(math.Pow(an, bn)), nil
	case bytecode.OP_BIT_AND:
		return object.NewNumber(float64(toInt32JS(an) & toInt32JS(bn))), nil
	case bytecode.OP_BIT_OR:
		return object.NewNumber(float64(toInt32JS(an) | toInt32JS(bn))), nil
	case bytecode.OP_BIT_XOR:
		return object.NewNumber(float64(toInt32JS(an) ^ toInt32JS(bn))), nil
	case bytecode.OP_SHL:
		// JS 的移位量取 ToUint32(count) & 31，结果按 32 位有符号回绕
		return object.NewNumber(float64(toInt32JS(an) << (toUint32JS(bn) & 31))), nil
	case bytecode.OP_SHR:
		// 算术右移: 按 32 位有符号
		return object.NewNumber(float64(toInt32JS(an) >> (toUint32JS(bn) & 31))), nil
	case bytecode.OP_USHR:
		// 无符号右移: 左操作数按 32 位无符号，结果范围 0..2^32-1
		return object.NewNumber(float64(toUint32JS(an) >> (toUint32JS(bn) & 31))), nil
	}
	return object.UndefinedSingleton, nil
}

// toNumericOperand 实现单个操作数的 ToPrimitive(number) → ToNumeric:
// 返回 *object.Number 或 *object.BigInt, 供 binaryArithmetic 按 lhs→rhs
// 交错求值 (规范 12.6.3 / 13.4 要求 ToNumeric(lhs) 先于 rhs 的 ToPrimitive)。
func (vm *VM) toNumericOperand(v object.Value) (object.Value, error) {
	if !object.IsPrimitiveValue(v) {
		p, err := vm.toPrimitiveE(v, "number")
		if err != nil {
			return nil, err
		}
		v = p
	}
	if _, isBig := v.(*object.BigInt); isBig {
		return v, nil
	}
	n, err := vm.toNumberChecked(v)
	if err != nil {
		return nil, err
	}
	return object.NewNumber(n), nil
}

// toUint32JS 实现 ECMAScript ToUint32: 截断小数后对 2^32 取模。
// NaN/±Infinity 归零 (超出 float64 可表示范围时 Go 的转换是未定义的，必须先取模)。
func toUint32JS(f float64) uint32 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	m := math.Mod(math.Trunc(f), 4294967296)
	if m < 0 {
		m += 4294967296
	}
	return uint32(m)
}

// toInt32JS 实现 ECMAScript ToInt32: ToUint32 的结果按有符号 32 位解释。
func toInt32JS(f float64) int32 {
	return int32(toUint32JS(f))
}

// bigIntBinary 两个操作数均为 BigInt 时的运算。
func bigIntBinary(op bytecode.Opcode, a, b *object.BigInt) (object.Value, error) {
	switch op {
	case bytecode.OP_SUB:
		return a.Sub(b), nil
	case bytecode.OP_MUL:
		return a.Mul(b), nil
	case bytecode.OP_DIV:
		if b.Value.Sign() == 0 {
			return nil, &jsThrow{"RangeError", "Division by zero"}
		}
		return a.Div(b), nil
	case bytecode.OP_MOD:
		if b.Value.Sign() == 0 {
			return nil, &jsThrow{"RangeError", "Division by zero"}
		}
		return a.Rem(b), nil
	case bytecode.OP_POW:
		if b.Value.Sign() < 0 {
			return nil, &jsThrow{"RangeError", "Exponent must be positive"}
		}
		return a.Pow(b), nil
	case bytecode.OP_BIT_AND:
		return a.BitAnd(b), nil
	case bytecode.OP_BIT_OR:
		return a.BitOr(b), nil
	case bytecode.OP_BIT_XOR:
		return a.BitXor(b), nil
	case bytecode.OP_SHL:
		return a.Shl(b), nil
	case bytecode.OP_SHR:
		return a.Shr(b), nil
	case bytecode.OP_USHR:
		// BigInt 是任意精度有符号整数，没有"无符号"这一位模式概念。
		return nil, &jsThrow{"TypeError", "BigInt does not support the unsigned right shift operator (>>>)"}
	}
	return object.UndefinedSingleton, nil
}

// unaryArithmetic 处理一元 - 与 ~。
func (vm *VM) unaryArithmetic(op bytecode.Opcode, a object.Value) (object.Value, error) {
	a, err := vm.toPrimitiveE(a, "number")
	if err != nil {
		return nil, err
	}
	if b, ok := a.(*object.BigInt); ok {
		switch op {
		case bytecode.OP_NEG:
			return b.Neg(), nil
		case bytecode.OP_BIT_NOT:
			return b.BitNot(), nil
		}
	}
	n, err := vm.toNumberChecked(a)
	if err != nil {
		return nil, err
	}
	switch op {
	case bytecode.OP_NEG:
		return object.NewNumber(-n), nil
	case bytecode.OP_BIT_NOT:
		// ~x === -x-1，结果按 32 位有符号: ~5 === -6
		return object.NewNumber(float64(^toInt32JS(n))), nil
	}
	return object.UndefinedSingleton, nil
}

// toNumberValue 实现一元 + (ToNumber)。
//
// BigInt / Symbol 不参与隐式数值转换，一元 + 对其抛 TypeError。
func (vm *VM) toNumberValue(v object.Value) (object.Value, error) {
	p, err := vm.toPrimitiveE(v, "number")
	if err != nil {
		return nil, err
	}
	if _, ok := p.(*object.BigInt); ok {
		return nil, &jsThrow{"TypeError", "Cannot convert a BigInt value to a number"}
	}
	n, err := vm.toNumberChecked(p)
	if err != nil {
		return nil, err
	}
	return object.NewNumber(n), nil
}

// relationalCompare 实现 < > <= >=。
//
// 与算术运算不同，关系比较允许 BigInt 与 Number 混合: 规范先做
// ToPrimitive(number)，再在"同为 String" (字典序)、"同为 BigInt" 和
// "其余" (ToNumeric) 几种情形下分别比较。
func (vm *VM) relationalCompare(op bytecode.Opcode, a, b object.Value) (bool, error) {
	// T3-4 热点优化六: 数字+数字快路径 (与 addValues/binaryArithmetic 同型)。
	// 跳过 isTemporalValue 的两次接口动态分派与 BigInt 断言链；
	// Number 既非 Temporal 也非 BigInt，结果与通用路径一致。
	if an, aIsNum := a.(*object.Number); aIsNum {
		if bn, bIsNum := b.(*object.Number); bIsNum {
			av, bv := an.Value, bn.Value
			switch op {
			case bytecode.OP_LT:
				return av < bv, nil
			case bytecode.OP_GT:
				return av > bv, nil
			case bytecode.OP_LTE:
				return av <= bv, nil
			default:
				return av >= bv, nil
			}
		}
	}
	// Temporal 对象的 valueOf 无条件抛 TypeError (spec: 各 Temporal 类的
	// prototype.valueOf), 关系运算的 ToPrimitive(number) 因此必抛。
	if isTemporalValue(a) || isTemporalValue(b) {
		return false, &jsThrow{"TypeError", "Cannot compare Temporal objects with relational operators; use compare() or equals()"}
	}
	if !object.IsPrimitiveValue(a) {
		p, err := vm.toPrimitiveE(a, "number")
		if err != nil {
			return false, err
		}
		a = p
	}
	if !object.IsPrimitiveValue(b) {
		p, err := vm.toPrimitiveE(b, "number")
		if err != nil {
			return false, err
		}
		b = p
	}
	if _, isSym := a.(*object.Symbol); isSym {
		return false, &jsThrow{"TypeError", "Cannot convert a Symbol value to a number"}
	}
	if _, isSym := b.(*object.Symbol); isSym {
		return false, &jsThrow{"TypeError", "Cannot convert a Symbol value to a number"}
	}
	// 同为 String: 按 UTF-16 码元字典序比较 (规范 IsLessThan 1.a)
	if as, ok := a.(*object.String); ok {
		if bs, ok := b.(*object.String); ok {
			cmp := compareUTF16Strings(as.Value, bs.Value)
			switch op {
			case bytecode.OP_LT:
				return cmp < 0, nil
			case bytecode.OP_GT:
				return cmp > 0, nil
			case bytecode.OP_LTE:
				return cmp <= 0, nil
			default:
				return cmp >= 0, nil
			}
		}
	}
	aBig, aIsBig := a.(*object.BigInt)
	bBig, bIsBig := b.(*object.BigInt)

	cmp := 0
	switch {
	case aIsBig && bIsBig:
		cmp = aBig.Value.Cmp(bBig.Value)
	case aIsBig, bIsBig:
		// 只有一方是 BigInt: 用有理数精确比较，避免 float64 丢精度。
		// NaN 参与比较时结果为 false (对应 ECMAScript 的 undefined → false)。
		if aIsBig {
			c, ok := compareBigIntWithValue(aBig, b)
			if !ok {
				return false, nil
			}
			cmp = c
		} else {
			c, ok := compareBigIntWithValue(bBig, a)
			if !ok {
				return false, nil
			}
			cmp = -c
		}
	default:
		bn, err := vm.toNumberChecked(b)
		if err != nil {
			return false, err
		}
		an, err := vm.toNumberChecked(a)
		if err != nil {
			return false, err
		}
		switch op {
		case bytecode.OP_LT:
			return an < bn, nil
		case bytecode.OP_GT:
			return an > bn, nil
		case bytecode.OP_LTE:
			return an <= bn, nil
		default:
			return an >= bn, nil
		}
	}

	switch op {
	case bytecode.OP_LT:
		return cmp < 0, nil
	case bytecode.OP_GT:
		return cmp > 0, nil
	case bytecode.OP_LTE:
		return cmp <= 0, nil
	default:
		return cmp >= 0, nil
	}
}

// compareUTF16Strings 按 UTF-16 码元序列字典序比较两个 JS 字符串。
func compareUTF16Strings(a, b string) int {
	if a == b {
		return 0
	}
	au := utf16.Encode([]rune(a))
	bu := utf16.Encode([]rune(b))
	n := len(au)
	if len(bu) < n {
		n = len(bu)
	}
	for i := 0; i < n; i++ {
		if au[i] != bu[i] {
			if au[i] < bu[i] {
				return -1
			}
			return 1
		}
	}
	if len(au) < len(bu) {
		return -1
	}
	if len(au) > len(bu) {
		return 1
	}
	return 0
}

// compareBigIntWithValue 比较 BigInt 与任意值，返回 (比较结果, 可比较)。
// 不可比较 (NaN) 时返回 false，调用方按 ECMAScript 语义得到 false。
func compareBigIntWithValue(bi *object.BigInt, v object.Value) (int, bool) {
	f := toNumber(v)
	switch {
	case math.IsNaN(f):
		return 0, false
	case math.IsInf(f, 1):
		return -1, true
	case math.IsInf(f, -1):
		return 1, true
	}
	// 用有理数承载 float64，保证与整数边界值 (如 2^53+1) 的比较不失真。
	return new(big.Rat).SetInt(bi.Value).Cmp(new(big.Rat).SetFloat64(f)), true
}

// bigIntStrictEqual 实现 === 的 BigInt 分支: 数学值相等即相等 (不比类型外的任何东西)。
func bigIntStrictEqual(a, b *object.BigInt) bool { return a.Value.Cmp(b.Value) == 0 }

// bigIntLooseEqual 实现 == 的 BigInt 分支。
//
// 规范允许 BigInt 与 Number/String/Boolean 宽松相等: 双方都按数学值比较，
// 但 Number 侧必须是整数值 (1n == 1.5 为 false)。
func bigIntLooseEqual(a, b object.Value) bool {
	aBig, aIs := a.(*object.BigInt)
	bBig, bIs := b.(*object.BigInt)
	switch {
	case aIs && bIs:
		return aBig.Value.Cmp(bBig.Value) == 0
	case aIs:
		return bigIntEqualsValue(aBig, b)
	case bIs:
		return bigIntEqualsValue(bBig, a)
	}
	return false
}

// bigIntEqualsValue 判断 BigInt 与非 BigInt 值的宽松相等。
func bigIntEqualsValue(bi *object.BigInt, v object.Value) bool {
	if s, ok := v.(*object.String); ok {
		// "1" == 1n → true；非整数字符串 ("1.5") 经 ToNumber 后不等。
		return bigIntEqualsFloat(bi, object.ParseJSNumber(s.Value))
	}
	return bigIntEqualsFloat(bi, toNumber(v))
}

// bigIntEqualsFloat 比较 BigInt 与 float64 的数学值。
func bigIntEqualsFloat(bi *object.BigInt, f float64) bool {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return false
	}
	// 非整数的 Number 与任何 BigInt 都不宽松相等。
	if f != math.Trunc(f) {
		return false
	}
	return new(big.Rat).SetInt(bi.Value).Cmp(new(big.Rat).SetFloat64(f)) == 0
}
