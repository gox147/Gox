package stdlib

import (
	"math"
	"math/big"

	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// setupBigInt 注册 BigInt 构造器、原型与静态方法。
//
// BigInt 是 Temporal 的前置依赖: Instant.prototype.epochNanoseconds 的
// 规范类型是 BigInt (纳秒 epoch 约 1.7e18，超出 double 的安全整数范围)。
func setupBigInt(env *runtime.Environment, reg *object.RealmRegistry) {
	proto := object.NewObject()
	// this 可为 BigInt 原始值或 Object(bigint) 包装对象 (规范 ThisBigIntValue):
	// 包装对象须拆内部 slot, 否则 Object(0n).valueOf() 误抛 TypeError。
	asBigIntThis := func(this object.Value) (*object.BigInt, bool) {
		if bi, ok := this.(*object.BigInt); ok {
			return bi, true
		}
		if w, ok := this.(*object.PrimitiveObject); ok {
			if bi, ok2 := w.Primitive.(*object.BigInt); ok2 {
				return bi, true
			}
		}
		return nil, false
	}

	// ===== BigInt.prototype =====
	proto.SetBuiltinProperty("toString", object.NewBuiltinMethod("toString", func(this object.Value, args ...object.Value) object.Value {
		bi, ok := asBigIntThis(this)
		if !ok {
			return object.NewErrorWithName("TypeError", "BigInt.prototype.toString requires that 'this' be a BigInt")
		}
		radix := 10
		if len(args) > 0 && args[0] != object.UndefinedSingleton {
			// 规范步骤: radix = ToIntegerOrInfinity(radix), 其内部先 ToNumber:
			// Symbol / BigInt 抛 TypeError, 对象走 ToPrimitive; 之前直接 toFloat
			// 把 Symbol/BigInt 的 TypeError 吞成 RangeError (round73)。
			r, errVal := toFloatE(args[0])
			if errVal != nil {
				return errVal
			}
			if math.IsInf(r, 0) || math.IsNaN(r) {
				return object.NewErrorWithName("RangeError", "toString() radix argument must be between 2 and 36")
			}
			radixF := math.Trunc(r)
			if radixF < 2 || radixF > 36 {
				return object.NewErrorWithName("RangeError", "toString() radix argument must be between 2 and 36")
			}
			radix = int(radixF)
		}
		return object.NewString(bi.ToStringRadix(radix))
	}))

	// 本运行时没有 Intl，toLocaleString 退化为 toString。
	proto.SetBuiltinProperty("toLocaleString", object.NewBuiltinMethod("toLocaleString", func(this object.Value, args ...object.Value) object.Value {
		bi, ok := asBigIntThis(this)
		if !ok {
			return object.NewErrorWithName("TypeError", "BigInt.prototype.toLocaleString requires that 'this' be a BigInt")
		}
		return object.NewString(bi.ToStringRadix(10))
	}))

	proto.SetBuiltinProperty("valueOf", object.NewBuiltinMethod("valueOf", func(this object.Value, args ...object.Value) object.Value {
		bi, ok := asBigIntThis(this)
		if !ok {
			return object.NewErrorWithName("TypeError", "BigInt.prototype.valueOf requires that 'this' be a BigInt")
		}
		return bi
	}))

	proto.SetBuiltinSymbolProperty(object.GetGlobalSymbol("Symbol.toStringTag"), object.NewString("BigInt"))
	setRealmBigIntProto(reg, proto)

	// ===== BigInt() 构造器 =====
	// 与 Symbol 一样，BigInt 不能用 new 调用 (new BigInt(1) 抛 TypeError)，
	// 但作为函数可正常转换。本运行时的 OP_NEW 不区分调用形态，
	// 故这里只保证函数式调用语义。
	// 规范 BigInt(value): 先 ToPrimitive(value, number) 只做一次, 再分派:
	// Number 走 NumberToBigInt (非整数/NaN/Infinity 抛 RangeError), 其余走
	// ToBigInt (Number 本身在 ToBigInt 里是 TypeError)。之前把 value 直接
	// 塞进 toBigIntValue: 对象不拆原始值、BigInt(Infinity) 报成 TypeError。
	fn := object.NewBuiltin("BigInt", func(args ...object.Value) object.Value {
		var v object.Value = object.UndefinedSingleton
		if len(args) > 0 {
			v = args[0]
		}
		prim, errVal := object.ToPrimitive(v, "number")
		if errVal != nil {
			return errVal
		}
		if n, ok := prim.(*object.Number); ok {
			return numberToBigInt(n.Value)
		}
		return toBigIntValue(prim)
	})
	fn.SetProperty("name", object.NewString("BigInt"))
	fn.SetFunctionLength(1)
	setCtorPrototype(fn, proto)
	proto.SetBuiltinProperty("constructor", fn)

	// ===== 静态方法 =====
	// 规范 BigInt.asIntN(bits, bigint):
	//   1. bits  = ? ToIndex(bits)   (内部 ToNumber: Symbol/BigInt ⇒ TypeError;
	//                                 负数/超 2^53-1/Infinity ⇒ RangeError)
	//   2. bigint = ? ToBigInt(bigint)
	// 两步都要走带错误通道的完整转换 —— 之前 toIndex 只收 *Number 原样,
	// 字符串/布尔/对象一律判 RangeError, ToBigInt 则漏了对象拆箱与 Number 拒绝。
	fn.SetProperty("asIntN", object.NewBuiltin("asIntN", func(args ...object.Value) object.Value {
		var bitsArg object.Value = object.UndefinedSingleton
		if len(args) > 0 {
			bitsArg = args[0]
		}
		bits, errVal := object.ToIndexValue(bitsArg)
		if errVal != nil {
			return errVal
		}
		var bigArg object.Value = object.UndefinedSingleton
		if len(args) > 1 {
			bigArg = args[1]
		}
		biVal := toBigIntValue(bigArg)
		bi, ok := biVal.(*object.BigInt)
		if !ok {
			return biVal
		}
		return object.NewBigInt(wrapToSigned(bi.Value, bits))
	}))

	fn.SetProperty("asUintN", object.NewBuiltin("asUintN", func(args ...object.Value) object.Value {
		var bitsArg object.Value = object.UndefinedSingleton
		if len(args) > 0 {
			bitsArg = args[0]
		}
		bits, errVal := object.ToIndexValue(bitsArg)
		if errVal != nil {
			return errVal
		}
		var bigArg object.Value = object.UndefinedSingleton
		if len(args) > 1 {
			bigArg = args[1]
		}
		biVal := toBigIntValue(bigArg)
		bi, ok := biVal.(*object.BigInt)
		if !ok {
			return biVal
		}
		return object.NewBigInt(wrapToUnsigned(bi.Value, bits))
	}))

	env.Declare("BigInt", fn, false)
}

// numberToBigInt 实现 NumberToBigInt (BigInt(number) 专用):
// NaN / ±Infinity / 非整数 ⇒ RangeError, 其余转为精确整数 BigInt。
func numberToBigInt(f float64) object.Value {
	if math.IsNaN(f) || math.IsInf(f, 0) || f != math.Trunc(f) {
		return object.NewErrorWithName("RangeError", "The number "+object.NumberToString(f)+" cannot be converted to a BigInt because it is not an integer")
	}
	r := new(big.Rat).SetFloat64(f)
	if r == nil || !r.IsInt() {
		return object.NewErrorWithName("RangeError", "The number "+object.NumberToString(f)+" cannot be converted to a BigInt because it is not an integer")
	}
	return object.NewBigInt(r.Num())
}

// toBigIntValue 实现 ECMAScript 的 ToBigInt 抽象操作 (sec-tobigint):
//
//	1. prim = ? ToPrimitive(argument, number)
//	2. Undefined/Null ⇒ TypeError; Boolean ⇒ 0n/1n; Number ⇒ TypeError
//	   (Number 只能经 BigInt(x) 构造器的 NumberToBigInt 分支, ToBigInt 本身
//	    拒绝 Number); String ⇒ StringToBigInt (语法不符抛 SyntaxError);
//	   Symbol ⇒ TypeError; BigInt ⇒ 原值。
//
// 与 ToNumber 的关键差异: 对象必须先走 ToPrimitive (valueOf/toString/
// @@toPrimitive 抛错原样传播、只调用一次); Number 不是"非整数 RangeError"而是
// 直接 TypeError。此前这两点缺失导致 built-ins/BigInt 家族成片失败 (round73)。
func toBigIntValue(v object.Value) object.Value {
	if v == nil {
		v = object.UndefinedSingleton
	}
	if !object.IsPrimitiveValue(v) {
		prim, errVal := object.ToPrimitive(v, "number")
		if errVal != nil {
			return errVal
		}
		v = prim
	}
	switch val := v.(type) {
	case *object.BigInt:
		return val
	case *object.Boolean:
		if val.Value {
			return object.NewBigIntInt64(1)
		}
		return object.NewBigIntInt64(0)
	case *object.String:
		n, ok := object.ParseBigIntString(val.Value)
		if !ok {
			return object.NewErrorWithName("SyntaxError", "Cannot convert "+val.Value+" to a BigInt")
		}
		return object.NewBigInt(n)
	case *object.Number:
		return object.NewErrorWithName("TypeError", "Cannot convert a Number to a BigInt")
	default:
		return object.NewErrorWithName("TypeError", "Cannot convert "+object.ToString(v)+" to a BigInt")
	}
}

// wrapToUnsigned 将 BigInt 规约到 [0, 2^bits) (对应 BigInt.asUintN)。
func wrapToUnsigned(v *big.Int, bits int64) *big.Int {
	if bits == 0 {
		return new(big.Int)
	}
	// 非负数已能装入 bits 位时无需构造 2^bits (bits 可到 2^53-1, 直接 Lsh
	// 会分配天量内存)。
	if v.Sign() >= 0 && int64(v.BitLen()) <= bits {
		return new(big.Int).Set(v)
	}
	modulus := new(big.Int).Lsh(big.NewInt(1), uint(bits))
	r := new(big.Int).Mod(v, modulus)
	if r.Sign() < 0 {
		r.Add(r, modulus)
	}
	return r
}

// wrapToSigned 将 BigInt 规约到 [-2^(bits-1), 2^(bits-1)) (对应 BigInt.asIntN)。
func wrapToSigned(v *big.Int, bits int64) *big.Int {
	if bits == 0 {
		return new(big.Int)
	}
	// 已明显落在 bits 位有符号范围内 (|v| < 2^(bits-2)) 时直接返回,
	// 避免为超大 bits 构造 2^bits / 2^(bits-1) 模数 (bits 上限 2^53-1)。
	if int64(v.BitLen())+2 <= bits {
		return new(big.Int).Set(v)
	}
	modulus := new(big.Int).Lsh(big.NewInt(1), uint(bits))
	r := new(big.Int).Mod(v, modulus)
	half := new(big.Int).Rsh(modulus, 1)
	if r.Cmp(half) >= 0 {
		r.Sub(r, modulus)
	}
	return r
}
