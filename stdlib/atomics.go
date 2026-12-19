package stdlib

// Atomics 命名空间对象 (ES2023 §24.4)。
//
// Gox 是单线程运行时, 无真正的共享内存与 agent: wait / notify / waitAsync
// 的**阻塞/唤醒语义**无法实现, 依赖 agent 的用例仍在失败面, 如实标注。
// 本文件实现的是单线程下语义完全确定的部分:
//   - 同步整数原子方法 add/sub/and/or/xor/load/store/exchange/
//     compareExchange, 以及 isLockFree/pause (读-改-写 + 模 2^w 回绕);
//   - wait / notify / waitAsync 的参数校验与无需阻塞的即时结果
//     (not-equal / timed-out / notify 恒 0; waitAsync 的 async=true 分支
//     兑现为立即 resolve 的 Promise, 没有真实等待者)。
// 此前整族 0/398 通过, 根因只是 "Atomics 全局从未注册"。注册后零退潮
// (无既有通过用例引用 Atomics)。
//
// 操作直接在 TypedArray 的整数元素上进行, 不经过 float64, 以免 Int32/Uint32/
// BigInt64 等超 2^53 的值丢精度。模回绕由编码宽度决定。

import (
	"math"
	"math/big"

	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// atomicsKind 描述一种原子操作的元素编码。
type atomicsKind struct {
	bits   int  // 元素位宽
	signed bool // 有符号
	bigint bool // BigInt 视图
}

// atomicsTAKind 把 TypedArray 元素元数据映射为原子编码; ok=false 表示该
// 视图不支持原子操作 (Float / Uint8Clamped 一律拒绝)。
// 规范 ValidateIntegerTypedArray: 仅 Int8/Uint8/Int16/Uint16/Int32/Uint32
// 及 BigInt64/BigUint64。
func atomicsTAKind(k object.TAKind) (atomicsKind, bool) {
	if k.Float || k.Clamped {
		return atomicsKind{}, false
	}
	return atomicsKind{bits: k.ElemSize * 8, signed: k.Signed, bigint: k.BigInt}, true
}

// validateAtomicsTA 实现 ValidateIntegerTypedArray(typedArray):
//   - 必须是 *object.TypedArray (否则 TypeError);
//   - 元素类型必须是整数原子类型 (否则 TypeError);
//   - buffer 已分离 / out-of-bounds → TypeError;
//   - write=true 时 immutable buffer 也抛 TypeError。
//
// 返回类型元数据与错误。错误为 nil 时 t 可用。
func validateAtomicsTA(v object.Value, write bool) (*object.TypedArray, atomicsKind, object.Value) {
	t, ok := v.(*object.TypedArray)
	if !ok {
		return nil, atomicsKind{}, object.NewTypeError("Atomics: argument is not a TypedArray")
	}
	k, ok := atomicsTAKind(t.Kind)
	if !ok {
		return nil, atomicsKind{}, object.NewTypeError("Atomics: TypedArray element type is not integer")
	}
	if t.Buffer == nil || t.Buffer.Detach {
		return nil, atomicsKind{}, object.NewTypeError("Atomics: Cannot operate on detached buffer")
	}
	if t.OutOfBounds() {
		return nil, atomicsKind{}, object.NewTypeError("Atomics: TypedArray is out of bounds")
	}
	if write && t.Buffer.Immutable {
		return nil, atomicsKind{}, object.NewTypeError("Atomics: Cannot write to immutable buffer")
	}
	return t, k, nil
}

// atomicsIndex 把 index 参数按 ToIntegerOrInfinity 转为元素索引。
// 空视图 (n==0) 时规范在取 index 前就返回错误, 但越界检查在调用方统一做。
func atomicsIndex(idx object.Value) (int64, object.Value) {
	if isObjectValue(idx) {
		var nerr object.Value
		f, nerr := toNumberViaPrimitive(idx)
		if nerr != nil {
			return 0, nerr
		}
		return toIntOrInf(f), nil
	}
	return toIntOrInf(toFloat(idx)), nil
}

// atomicsArg 取第 i 个参数, 缺失时返回 undefined。
func atomicsArg(args []object.Value, i int) object.Value {
	if i < len(args) {
		return args[i]
	}
	return object.UndefinedSingleton
}

func toIntOrInf(f float64) int64 {
	switch {
	case math.IsNaN(f), f == 0:
		return 0
	case math.IsInf(f, 1):
		return math.MaxInt64
	case math.IsInf(f, -1):
		return math.MinInt64
	}
	return int64(math.Trunc(f))
}

// atomicsCheckRange 校验索引在视图范围内; 越界返回 RangeError。
func atomicsCheckRange(i int64, n int) object.Value {
	if i < 0 || i >= int64(n) {
		return object.NewRangeError("Atomics: index out of bounds")
	}
	return nil
}

// validateAtomicsWaitableTA 实现 ValidateSharedIntegerTypedArray(typedArray,
// waitable): wait/notify 只允许 Int32Array 与 BigInt64Array (onlyInt32=true);
// waitable=true (wait) 还要求 buffer 为 SharedArrayBuffer, waitable=false
// (notify) 接受非共享 buffer (此时 notify 恒返回 0)。
func validateAtomicsWaitableTA(v object.Value, waitable bool) (*object.TypedArray, atomicsKind, object.Value) {
	t, k, err := validateAtomicsTA(v, false)
	if err != nil {
		return nil, k, err
	}
	if t.Kind.Name != "Int32Array" && t.Kind.Name != "BigInt64Array" {
		return nil, k, object.NewTypeError("Atomics.wait/notify: TypedArray must be Int32Array or BigInt64Array")
	}
	if waitable && !t.Buffer.Shared {
		return nil, k, object.NewTypeError("Atomics.wait: buffer is not a SharedArrayBuffer")
	}
	return t, k, nil
}

// atomicsRevalidate 在参数强制转换 (index/value 的 valueOf 可能 resize
// resizable ArrayBuffer) 之后重新校验视图。固定长度视图.buffer 被缩小到
// 越界时抛 TypeError (sec-atomics.add: RevalidateIntegerTypedArray),
// 长度跟随视图则体现为新的 ArrLength, 由后续 atomicsCheckRange 抛 RangeError。
func atomicsRevalidate(t *object.TypedArray, write bool) object.Value {
	if t.Buffer == nil || t.Buffer.Detach {
		return object.NewTypeError("Atomics: Cannot operate on detached buffer")
	}
	if t.OutOfBounds() {
		return object.NewTypeError("Atomics: TypedArray is out of bounds")
	}
	if write && t.Buffer.Immutable {
		return object.NewTypeError("Atomics: Cannot write to immutable buffer")
	}
	return nil
}

// atomicsWrap 把整数按 bits 位补码回绕。
func atomicsWrap(x int64, bits int, signed bool) int64 {
	if bits >= 64 {
		return x
	}
	mask := int64(1)<<uint(bits) - 1
	w := x & mask
	if signed && w&(int64(1)<<uint(bits-1)) != 0 {
		w -= int64(1) << uint(bits)
	}
	return w
}

// atomicsValueNumber 把 value 参数按 ToNumber → ToIntegerOrInfinity 转为整数,
// 供非 BigInt 视图使用。
func atomicsValueNumber(v object.Value) (int64, object.Value) {
	if isObjectValue(v) {
		var nerr object.Value
		f, nerr := toNumberViaPrimitive(v)
		if nerr != nil {
			return 0, nerr
		}
		return toIntOrInf(f), nil
	}
	return toIntOrInf(toFloat(v)), nil
}

// atomicsValueBigInt 实现 ToBigInt (BigInt / String / Boolean / Number 及
// 经 ToPrimitive 的对象; 复用 stdlib 统一的 toBigIntValue 口径)。
func atomicsValueBigInt(v object.Value) (*object.BigInt, object.Value) {
	// 对象先经 ToPrimitive (number 提示), 再走 ToBigInt 的统一口径。
	// 不用 toNumberViaPrimitive: 它在 number 提示下会把 BigInt 当 symbol 跳过,
	// 而 valueOf 返回 BigInt 是 Atomics BigInt 视图的有效输入。
	if isObjectValue(v) {
		primVal, verr := atomicsToPrimitive(v)
		if verr != nil {
			return nil, verr
		}
		v = primVal
	}
	r := toBigIntValue(v)
	if _, isErr := r.(*object.Error); isErr {
		return nil, r
	}
	if b, ok := r.(*object.BigInt); ok {
		return b, nil
	}
	return nil, object.NewTypeError("Atomics: cannot convert value to BigInt")
}

// atomicsToPrimitive 对对象依次取 valueOf / toString 的首个原始值。
func atomicsToPrimitive(v object.Value) (object.Value, object.Value) {
	for _, m := range []string{"valueOf", "toString"} {
		fn, ok := v.GetProperty(m)
		if !ok || !object.IsCallable(fn) {
			continue
		}
		r := object.CallFunction(fn, v)
		if t := callbackThrown(); t != nil {
			return nil, t
		}
		if r != nil && !isObjectValue(r) {
			if _, isSym := r.(*object.Symbol); isSym {
				continue
			}
			return r, nil
		}
	}
	return nil, object.NewTypeError("Atomics: cannot convert object to a primitive value")
}

// atomicsReadInt 读元素 i 的整数值 (非 BigInt 视图)。
func atomicsReadInt(t *object.TypedArray, i int) int64 {
	e := t.GetElement(i)
	if n, ok := e.(*object.Number); ok {
		return int64(n.Value)
	}
	return 0
}

// atomicsWriteInt 写整数值到元素 i (由 SetElement 按视图宽度回绕)。
func atomicsWriteInt(t *object.TypedArray, i int, v int64) {
	t.SetElement(i, object.NewInt(v))
}

// atomicsReadBig 读元素 i 的 BigInt 值。
func atomicsReadBig(t *object.TypedArray, i int) *object.BigInt {
	e := t.GetElement(i)
	if b, ok := e.(*object.BigInt); ok {
		return b
	}
	return object.NewBigIntInt64(0)
}

// atomicsWriteBig 写 BigInt 到元素 i, 按 bits 位补码回绕。
func atomicsWriteBig(t *object.TypedArray, i int, b *object.BigInt, bits int, signed bool) {
	v := new(big.Int).Set(b.Value)
	mod := new(big.Int).Lsh(big.NewInt(1), uint(bits))
	v.Mod(v, mod)
	if signed {
		half := new(big.Int).Rsh(mod, 1)
		if v.Cmp(half) >= 0 {
			v.Sub(v, mod)
		}
	}
	t.SetElement(i, object.NewBigInt(v))
}

// setupAtomics 注册全局 Atomics 对象。
func setupAtomics(env *runtime.Environment, reg *object.RealmRegistry) {
	a := object.NewObject()
	setNamespaceProto(a, reg)
	setToStringTag(a, "Atomics")

	// 读-改-写族: 均返回"旧值", 写入按 op 计算的新值。
	rmw := func(name string, length int, op func(k atomicsKind, old, arg int64) int64) {
		fn := object.NewBuiltin(name, func(args ...object.Value) object.Value {
			t, k, err := validateAtomicsTA(atomicsArg(args, 0), true)
			if err != nil {
				return err
			}
			n := t.ArrLength()
			idx, err := atomicsIndex(atomicsArg(args, 1))
			if err != nil {
				return err
			}
			if e := atomicsRevalidate(t, true); e != nil {
				return e
			}
			// 强制转换后视图长度可能变化 (resizable buffer 缩容):
			// 定长视图越界已由上面的 TypeError 拦住; 长度跟随视图
			// 则按新长度再判一次 RangeError (RevalidateAtomicAccess)。
			if e := atomicsCheckRange(idx, t.ArrLength()); e != nil {
				return e
			}
			if e := atomicsCheckRange(idx, n); e != nil {
				return e
			}
			i := int(idx)
			if k.bigint {
				av, aerr := atomicsValueBigInt(atomicsArg(args, 2))
				if aerr != nil {
					return aerr
				}
				old := atomicsReadBig(t, i)
				// BigInt 运算在 64 位补码回绕。
				res := bigAtomicOp(name, old.Value, av.Value, k)
				atomicsWriteBig(t, i, object.NewBigInt(res), k.bits, k.signed)
				return old
			}
			av, aerr := atomicsValueNumber(atomicsArg(args, 2))
			if aerr != nil {
				return aerr
			}
			old := atomicsReadInt(t, i)
			atomicsWriteInt(t, i, atomicsWrap(op(k, old, av), k.bits, k.signed))
			return object.NewInt(old)
		})
		fn.SetFunctionLength(length)
		a.SetBuiltinProperty(name, fn)
	}
	rmw("add", 3, func(_ atomicsKind, old, arg int64) int64 { return old + arg })
	rmw("sub", 3, func(_ atomicsKind, old, arg int64) int64 { return old - arg })
	rmw("and", 3, func(_ atomicsKind, old, arg int64) int64 { return old & arg })
	rmw("or", 3, func(_ atomicsKind, old, arg int64) int64 { return old | arg })
	rmw("xor", 3, func(_ atomicsKind, old, arg int64) int64 { return old ^ arg })

	// load(typedArray, index): 返回元素当前值, 不写。
	load := object.NewBuiltin("load", func(args ...object.Value) object.Value {
		t, _, err := validateAtomicsTA(atomicsArg(args, 0), false)
		if err != nil {
			return err
		}
		n := t.ArrLength()
		idx, err := atomicsIndex(atomicsArg(args, 1))
		if err != nil {
			return err
		}
		if e := atomicsRevalidate(t, false); e != nil {
			return e
		}
		if e := atomicsCheckRange(idx, t.ArrLength()); e != nil {
			return e
		}
		if e := atomicsCheckRange(idx, n); e != nil {
			return e
		}
		return t.GetElement(int(idx))
	})
	load.SetFunctionLength(2)
	a.SetBuiltinProperty("load", load)

	// store(typedArray, index, value): 写值, 返回写入值 (回绕后)。
	store := object.NewBuiltin("store", func(args ...object.Value) object.Value {
		t, k, err := validateAtomicsTA(atomicsArg(args, 0), true)
		if err != nil {
			return err
		}
		n := t.ArrLength()
		idx, err := atomicsIndex(atomicsArg(args, 1))
		if err != nil {
			return err
		}
		if e := atomicsRevalidate(t, true); e != nil {
			return e
		}
		if e := atomicsCheckRange(idx, t.ArrLength()); e != nil {
			return e
		}
		if e := atomicsCheckRange(idx, n); e != nil {
			return e
		}
		i := int(idx)
		if k.bigint {
			av, aerr := atomicsValueBigInt(atomicsArg(args, 2))
			if aerr != nil {
				return aerr
			}
			atomicsWriteBig(t, i, av, k.bits, k.signed)
			return atomicsReadBig(t, i)
		}
		av, aerr := atomicsValueNumber(atomicsArg(args, 2))
		if aerr != nil {
			return aerr
		}
		w := atomicsWrap(av, k.bits, k.signed)
		atomicsWriteInt(t, i, w)
		return object.NewInt(w)
	})
	store.SetFunctionLength(3)
	a.SetBuiltinProperty("store", store)

	// exchange(typedArray, index, value): 写入并返回旧值。
	exchange := object.NewBuiltin("exchange", func(args ...object.Value) object.Value {
		t, k, err := validateAtomicsTA(atomicsArg(args, 0), true)
		if err != nil {
			return err
		}
		n := t.ArrLength()
		idx, err := atomicsIndex(atomicsArg(args, 1))
		if err != nil {
			return err
		}
		if e := atomicsRevalidate(t, true); e != nil {
			return e
		}
		if e := atomicsCheckRange(idx, t.ArrLength()); e != nil {
			return e
		}
		if e := atomicsCheckRange(idx, n); e != nil {
			return e
		}
		i := int(idx)
		if k.bigint {
			av, aerr := atomicsValueBigInt(atomicsArg(args, 2))
			if aerr != nil {
				return aerr
			}
			old := atomicsReadBig(t, i)
			atomicsWriteBig(t, i, av, k.bits, k.signed)
			return old
		}
		av, aerr := atomicsValueNumber(atomicsArg(args, 2))
		if aerr != nil {
			return aerr
		}
		old := atomicsReadInt(t, i)
		atomicsWriteInt(t, i, atomicsWrap(av, k.bits, k.signed))
		return object.NewInt(old)
	})
	exchange.SetFunctionLength(3)
	a.SetBuiltinProperty("exchange", exchange)

	// compareExchange(typedArray, index, expected, replacement): 相等则替换。
	compareExchange := object.NewBuiltin("compareExchange", func(args ...object.Value) object.Value {
		t, k, err := validateAtomicsTA(atomicsArg(args, 0), true)
		if err != nil {
			return err
		}
		n := t.ArrLength()
		idx, err := atomicsIndex(atomicsArg(args, 1))
		if err != nil {
			return err
		}
		if e := atomicsRevalidate(t, true); e != nil {
			return e
		}
		if e := atomicsCheckRange(idx, t.ArrLength()); e != nil {
			return e
		}
		if e := atomicsCheckRange(idx, n); e != nil {
			return e
		}
		i := int(idx)
		if k.bigint {
			exp, eerr := atomicsValueBigInt(atomicsArg(args, 2))
			if eerr != nil {
				return eerr
			}
			rep, rerr := atomicsValueBigInt(atomicsArg(args, 3))
			if rerr != nil {
				return rerr
			}
			old := atomicsReadBig(t, i)
			if old.Value.Cmp(exp.Value) == 0 {
				atomicsWriteBig(t, i, rep, k.bits, k.signed)
			}
			return old
		}
		exp, eerr := atomicsValueNumber(atomicsArg(args, 2))
		if eerr != nil {
			return eerr
		}
		rep, rerr := atomicsValueNumber(atomicsArg(args, 3))
		if rerr != nil {
			return rerr
		}
		old := atomicsReadInt(t, i)
		if old == atomicsWrap(exp, k.bits, k.signed) {
			atomicsWriteInt(t, i, atomicsWrap(rep, k.bits, k.signed))
		}
		return object.NewInt(old)
	})
	compareExchange.SetFunctionLength(4)
	a.SetBuiltinProperty("compareExchange", compareExchange)

	// isLockFree(size): 1/2/4 返回 true, 其余 false (size 经 ToNumber)。
	isLockFree := object.NewBuiltin("isLockFree", func(args ...object.Value) object.Value {
		v := atomicsArg(args, 0)
		var f float64
		if isObjectValue(v) {
			var nerr object.Value
			f, nerr = toNumberViaPrimitive(v)
			if nerr != nil {
				return nerr
			}
		} else {
			f = toFloat(v)
		}
		n := toIntOrInf(f)
		return object.NewBoolean(n == 1 || n == 2 || n == 4)
	})
	isLockFree.SetFunctionLength(1)
	a.SetBuiltinProperty("isLockFree", isLockFree)

	// pause(): 单线程无操作, 返回 undefined。
	pause := object.NewBuiltin("pause", func(args ...object.Value) object.Value {
		return object.UndefinedSingleton
	})
	pause.SetFunctionLength(0)
	a.SetBuiltinProperty("pause", pause)

	// wait / notify: Gox 是单线程运行时, 无 agent 与共享内存 —— 真实的阻塞/
	// 唤醒无法实现。这里实现的是**参数校验语义** (ValidateSharedIntegerTypedArray
	// onlyInt32 / 索引越界 / 强制转换顺序), 并把"无等待者"的 notify 恒返回 0、
	// wait 值不等返回 "not-equal"、相等则返回 "timed-out" (单线程无阻塞)。
	// 这使大量纯校验用例 (不仅靠 undefined 抛 TypeError 蒙过) 被真检验;
	// 真正依赖 agent 阻塞/唤醒的用例仍会失败, 如实留在失败面。
	wait := object.NewBuiltin("wait", func(args ...object.Value) object.Value {
		t, k, err := validateAtomicsWaitableTA(atomicsArg(args, 0), true)
		if err != nil {
			return err
		}
		n := t.ArrLength()
		idx, err := atomicsIndex(atomicsArg(args, 1))
		if err != nil {
			return err
		}
		if e := atomicsRevalidate(t, false); e != nil {
			return e
		}
		if e := atomicsCheckRange(idx, n); e != nil {
			return e
		}
		i := int(idx)
		// value / timeout 强制转换 (顺序: value 先于 timeout; 每次只转一次,
		// valueOf 副作用不得被重复触发)。
		var expInt int64
		var expBig *object.BigInt
		if k.bigint {
			var e object.Value
			expBig, e = atomicsValueBigInt(atomicsArg(args, 2))
			if e != nil {
				return e
			}
		} else {
			var e object.Value
			expInt, e = atomicsValueNumber(atomicsArg(args, 2))
			if e != nil {
				return e
			}
		}
		timeout, e := atomicsValueNumber(atomicsArg(args, 3))
		if e != nil {
			return e
		}
		_ = timeout
		// 值比较: 当前值 != 期望值 → "not-equal" (无需阻塞)。
		if k.bigint {
			if atomicsReadBig(t, i).Value.Cmp(expBig.Value) != 0 {
				return object.NewString("not-equal")
			}
		} else if atomicsReadInt(t, i) != atomicsWrap(expInt, k.bits, k.signed) {
			return object.NewString("not-equal")
		}
		// 单线程无法阻塞; 非正 timeout 规范直接 "timed-out", 正值也无 agent
		// 可唤醒 —— 如实返回 "timed-out"。
		return object.NewString("timed-out")
	})
	wait.SetFunctionLength(4)
	a.SetBuiltinProperty("wait", wait)

	notify := object.NewBuiltin("notify", func(args ...object.Value) object.Value {
		t, _, err := validateAtomicsWaitableTA(atomicsArg(args, 0), false)
		if err != nil {
			return err
		}
		n := t.ArrLength()
		idx, err := atomicsIndex(atomicsArg(args, 1))
		if err != nil {
			return err
		}
		if e := atomicsRevalidate(t, false); e != nil {
			return e
		}
		if e := atomicsCheckRange(idx, n); e != nil {
			return e
		}
		// count 强制转换 (含 Symbol 拒绝)。
		count := atomicsArg(args, 2)
		if isObjectValue(count) {
			if _, e := atomicsToPrimitive(count); e != nil {
				return e
			}
		} else if _, isSym := count.(*object.Symbol); isSym {
			return object.NewTypeError("Atomics.notify: count cannot be a Symbol")
		}
		// Gox 无 agent 等待者, 恒返回 0。
		return object.NewInt(0)
	})
	notify.SetFunctionLength(3)
	a.SetBuiltinProperty("notify", notify)

	// waitAsync: 单线程无 agent, 无法真正阻塞等待; 按规范给出校验语义与
	// 无需等待者的即时结果。async=true 分支的 Promise 立即以 "timed-out"
	// 兑现 —— 这是对"无等待者"前提的诚实降级, 不模拟 agent 唤醒。
	waitAsync := object.NewBuiltin("waitAsync", func(args ...object.Value) object.Value {
		t, k, err := validateAtomicsWaitableTA(atomicsArg(args, 0), true)
		if err != nil {
			return err
		}
		n := t.ArrLength()
		idx, err := atomicsIndex(atomicsArg(args, 1))
		if err != nil {
			return err
		}
		if e := atomicsRevalidate(t, false); e != nil {
			return e
		}
		if e := atomicsCheckRange(idx, n); e != nil {
			return e
		}
		i := int(idx)
		// ToIndex 之后才强制转换 value, 再转换 timeout, 各一次。
		var expInt int64
		var expBig *object.BigInt
		if k.bigint {
			var e object.Value
			expBig, e = atomicsValueBigInt(atomicsArg(args, 2))
			if e != nil {
				return e
			}
		} else {
			var e object.Value
			expInt, e = atomicsValueNumber(atomicsArg(args, 2))
			if e != nil {
				return e
			}
		}
		timeout, e := atomicsValueNumber(atomicsArg(args, 3))
		if e != nil {
			return e
		}
		equal := false
		if k.bigint {
			equal = atomicsReadBig(t, i).Value.Cmp(expBig.Value) == 0
		} else {
			equal = atomicsReadInt(t, i) == atomicsWrap(expInt, k.bits, k.signed)
		}
		if !equal {
			return atomicsResult(false, object.NewString("not-equal"))
		}
		if timeout <= 0 {
			return atomicsResult(false, object.NewString("timed-out"))
		}
		p := object.NewPromise()
		p.Resolve(object.NewString("timed-out"))
		return atomicsResult(true, p)
	})
	waitAsync.SetFunctionLength(4)
	a.SetBuiltinProperty("waitAsync", waitAsync)

	env.Declare("Atomics", a, false)
}

// atomicsResult 构造 waitAsync 的结果对象: async / value 都是普通数据属性
// (CreateDataPropertyOrThrow 的默认描述符: 可写、可枚举、可配置)。
func atomicsResult(async bool, value object.Value) object.Value {
	o := object.NewObject()
	o.DefineOwnProperty("async", object.DataProperty(object.NewBoolean(async)))
	o.DefineOwnProperty("value", object.DataProperty(value))
	return o
}

// bigAtomicOp 对 BigInt 操作数按 bits 位补码做原子读-改-写。
func bigAtomicOp(name string, old, arg *big.Int, k atomicsKind) *big.Int {
	mod := new(big.Int).Lsh(big.NewInt(1), uint(k.bits))
	wrap := func(x *big.Int) *big.Int {
		v := new(big.Int).Mod(x, mod)
		if k.signed {
			half := new(big.Int).Rsh(mod, 1)
			if v.Cmp(half) >= 0 {
				v.Sub(v, mod)
			}
		}
		return v
	}
	var res *big.Int
	switch name {
	case "add":
		res = new(big.Int).Add(old, arg)
	case "sub":
		res = new(big.Int).Sub(old, arg)
	case "and":
		res = new(big.Int).And(old, arg)
	case "or":
		res = new(big.Int).Or(old, arg)
	case "xor":
		res = new(big.Int).Xor(old, arg)
	default:
		res = new(big.Int).Set(old)
	}
	return wrap(res)
}
