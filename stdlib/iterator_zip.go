package stdlib

import (
	"github.com/14752222/Gox/object"
)

// ===== ES2026 Joint Iteration: Iterator.zip / Iterator.zipKeyed =====
//
// 规范要点（tc39/proposal-joint-iteration Stage 4, ES2026 27.1.3.2.4/.5 +
// 27.1.3.4.1 IteratorZip）：
//   - iterables 必须是 Object（zip 走 GetIterator 同步迭代其元素）；元素经
//     GetIteratorFlattenable(reject-primitives)：原始值（含字符串）抛
//     TypeError；无 @@iterator 时视为迭代器直通（取 next，缺失推迟到步进）；
//   - options 经 GetOptionsObject（undefined→默认；null/原始值 TypeError）；
//     mode ∈ {"shortest"(默认),"longest","strict"}，非法 TypeError（在任何迭代
//     发生前校验）；mode="longest" 时先 Get padding 选项，迭代结束之后再
//     取 padding 可迭代对象（zip）或按键 Get（zipKeyed）；
//   - IteratorZip 生成器逐位取值：某路耗尽时 shortest → 关闭其余返回；
//     strict → 其余必须同时耗尽否则关闭并 TypeError；longest → 该路置 nil、
//     取 padding[i]，全部耗尽才结束；
//   - 异常/早退路径一律 IteratorCloseAll（逆序关闭，保留首个 throw completion）。

// zipIterRec 是 GetIterator / GetIteratorFlattenable 产出的迭代器记录。
type zipIterRec struct {
	obj        object.Value // 迭代器对象（return() 的接收者）
	nextFn     object.Value // Get(iterator, "next")（可为非可调用/undefined）
	nativeNext func() (object.Value, bool)
}

func zipIsCallable(v object.Value) bool {
	if object.IsCallable(v) {
		return true
	}
	_, ok := v.(*object.Proxy)
	return ok
}

// zipGetSymbolValue 实现规范的 Get(O, sym)：沿原型链查找 + 展开访问器
// getter（this = 原接收者），Proxy 走 get trap（ProxyGetSymbolThroughTrap）。
func zipGetSymbolValue(v object.Value, sym *object.Symbol) (object.Value, object.Value) {
	if v == nil || sym == nil {
		return object.UndefinedSingleton, nil
	}
	if p, ok := v.(*object.Proxy); ok {
		pv, found, thrown := object.ProxyGetSymbolThroughTrap(p, sym)
		if thrown != nil {
			return nil, thrown
		}
		if !found || pv == nil {
			return object.UndefinedSingleton, nil
		}
		return pv, nil
	}
	desc, found := object.LookupSymbolPropertyDescriptorChain(v, sym)
	if !found {
		return object.UndefinedSingleton, nil
	}
	if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
		if acc.Getter != nil && object.IsCallable(acc.Getter) {
			r := object.CallFunction(acc.Getter, v)
			if thr := callbackThrown(); thr != nil {
				return nil, thr
			}
			if r == nil {
				r = object.UndefinedSingleton
			}
			return r, nil
		}
		return object.UndefinedSingleton, nil
	}
	if desc.Value == nil {
		return object.UndefinedSingleton, nil
	}
	return desc.Value, nil
}

// zipGetSymbolMethod 实现 GetMethod(O, sym): undefined/null → (nil, nil)；
// 存在但不可调用 → TypeError；getter 抛错经错误通道传播。
func zipGetSymbolMethod(v object.Value, sym *object.Symbol) (object.Value, object.Value) {
	val, errv := zipGetSymbolValue(v, sym)
	if errv != nil {
		return nil, errv
	}
	if isUndefinedValue(val) || isNullValue(val) {
		return nil, nil
	}
	if !zipIsCallable(val) {
		return nil, object.NewTypeError("GetMethod: property is not a function")
	}
	return val, nil
}

// zipGetStrProp 读取字符串属性，捕获 getter / Proxy get trap 抛错。
func zipGetStrProp(v object.Value, name string) (object.Value, object.Value) {
	return errorGetProperty(v, name)
}

// zipGetProp 按属性键（String 或 Symbol）读取属性（Get 语义）。
func zipGetProp(v object.Value, key object.Value) (object.Value, object.Value) {
	switch k := key.(type) {
	case *object.Symbol:
		return zipGetSymbolValue(v, k)
	case *object.String:
		return zipGetStrProp(v, k.Value)
	}
	return object.UndefinedSingleton, nil
}

// zipOwnKeys 实现 [[OwnPropertyKeys]]：Proxy 走 ownKeys trap + 不变式，
// 其余对象按 OrdinaryOwnPropertyKeys（字符串键在前，符号键在后）。
func zipOwnKeys(v object.Value) ([]object.Value, object.Value) {
	if p, ok := v.(*object.Proxy); ok {
		return proxyOwnKeysInvariant(p)
	}
	var out []object.Value
	if store, ok := v.(object.OwnPropertyStore); ok {
		for _, k := range store.OwnKeys() {
			out = append(out, object.NewString(k))
		}
	}
	if sp, ok := v.(object.SymbolPropertyStore); ok {
		for _, sym := range sp.SymbolKeys() {
			out = append(out, sym)
		}
	}
	return out, nil
}

// zipGetOwnProperty 实现 [[GetOwnProperty]]，返回 (存在, 可枚举, 错误)。
func zipGetOwnProperty(v object.Value, key object.Value) (bool, bool, object.Value) {
	if p, ok := v.(*object.Proxy); ok {
		d := proxyGetOwnPropertyDescriptor(p, key)
		if d == nil || isUndefinedValue(d) {
			return false, false, nil
		}
		if e, isErr := d.(*object.Error); isErr {
			return false, false, e
		}
		en, errv := zipGetStrProp(d, "enumerable")
		if errv != nil {
			return false, false, errv
		}
		return true, en != nil && en.IsTruthy(), nil
	}
	switch k := key.(type) {
	case *object.String:
		if st, ok := v.(object.OwnPropertyStore); ok {
			if desc, found := st.OwnDescriptor(k.Value); found {
				return true, desc.Enumerable, nil
			}
		}
	case *object.Symbol:
		if sp, ok := v.(object.SymbolPropertyStore); ok {
			if desc, found := sp.GetSymbolPropertyDescriptor(k); found {
				return true, desc.Enumerable, nil
			}
		}
	}
	return false, false, nil
}

func zipDirectRec(it object.Value) (*zipIterRec, object.Value) {
	if it == nil || !object.IsObjectLike(it) {
		return nil, object.NewTypeError("Iterator: iterator must be an object")
	}
	nextV, errv := zipGetStrProp(it, "next")
	if errv != nil {
		return nil, errv
	}
	if nextV == nil {
		nextV = object.UndefinedSingleton
	}
	return &zipIterRec{obj: it, nextFn: nextV}, nil
}

// zipGetIterator 实现 GetIterator(obj, sync)：@@iterator 必须是可调用方法。
func zipGetIterator(v object.Value) (*zipIterRec, object.Value) {
	sym := object.GetGlobalSymbol("Symbol.iterator")
	if sym == nil {
		return nil, object.NewTypeError("Iterator: Symbol.iterator unavailable")
	}
	method, errv := zipGetSymbolMethod(v, sym)
	if errv != nil {
		return nil, errv
	}
	if method == nil {
		return nil, object.NewTypeError("Iterator: value is not iterable")
	}
	it := object.CallFunction(method, v)
	if thr := callbackThrown(); thr != nil {
		return nil, thr
	}
	if it == nil || !object.IsObjectLike(it) {
		return nil, object.NewTypeError("Iterator: @@iterator must return an object")
	}
	return zipDirectRec(it)
}

// zipGetIteratorFlattenable 实现 GetIteratorFlattenable(v, reject-primitives)。
func zipGetIteratorFlattenable(v object.Value) (*zipIterRec, object.Value) {
	if v == nil || !object.IsObjectLike(v) {
		return nil, object.NewTypeError("Iterator: iterables must contain only objects")
	}
	sym := object.GetGlobalSymbol("Symbol.iterator")
	method, errv := zipGetSymbolMethod(v, sym)
	if errv != nil {
		return nil, errv
	}
	if method == nil {
		return zipDirectRec(v)
	}
	it := object.CallFunction(method, v)
	if thr := callbackThrown(); thr != nil {
		return nil, thr
	}
	if it == nil || !object.IsObjectLike(it) {
		return nil, object.NewTypeError("Iterator: @@iterator must return an object")
	}
	return zipDirectRec(it)
}

// zipStep 实现 IteratorStepValue（readValue=false 时只读 done，供 strict 校验）。
func zipStep(r *zipIterRec, readValue bool) (object.Value, bool, object.Value) {
	if r == nil || r.obj == nil {
		return object.UndefinedSingleton, true, nil
	}
	if r.nativeNext != nil {
		v, done := r.nativeNext()
		if thr := callbackThrown(); thr != nil {
			return nil, false, thr
		}
		if done {
			return object.UndefinedSingleton, true, nil
		}
		if !readValue {
			return object.UndefinedSingleton, false, nil
		}
		if v == nil {
			v = object.UndefinedSingleton
		}
		return v, false, nil
	}
	if !object.IsCallable(r.nextFn) {
		return nil, false, object.NewTypeError("Iterator: next is not a function")
	}
	res := object.CallFunction(r.nextFn, r.obj)
	if thr := callbackThrown(); thr != nil {
		return nil, false, thr
	}
	if res == nil || !object.IsObjectLike(res) {
		return nil, false, object.NewTypeError("Iterator: next() must return an object")
	}
	doneV, errv := zipGetStrProp(res, "done")
	if errv != nil {
		return nil, false, errv
	}
	if doneV != nil && doneV.IsTruthy() {
		return object.UndefinedSingleton, true, nil
	}
	if !readValue {
		return object.UndefinedSingleton, false, nil
	}
	val, errv := zipGetStrProp(res, "value")
	if errv != nil {
		return nil, false, errv
	}
	if val == nil {
		val = object.UndefinedSingleton
	}
	return val, false, nil
}

// zipGetReturnMethod 实现 GetMethod(iterator, "return")。
func zipGetReturnMethod(iter object.Value) (object.Value, object.Value) {
	rv, errv := zipGetStrProp(iter, "return")
	if errv != nil {
		return nil, errv
	}
	if rv == nil || isUndefinedValue(rv) || isNullValue(rv) {
		return nil, nil
	}
	if !object.IsCallable(rv) {
		return nil, object.NewTypeError("Iterator: return is not a function")
	}
	return rv, nil
}

// zipCloseOne 实现 IteratorClose(iteratorRecord, completion)。
// 输入 completion 以 (throwVal, isThrow) 表示；返回更新后的 completion。
// 规范 7.4.11: throw completion 时忽略关闭期的新异常（但 return 仍须调用），
// normal completion 时 return 抛错/返回非对象/不可调用转为 throw。
func zipCloseOne(r *zipIterRec, throwVal object.Value, isThrow bool) (object.Value, bool) {
	if r == nil || r.obj == nil {
		return throwVal, isThrow
	}
	ret, errv := zipGetReturnMethod(r.obj)
	innerThrow := errv
	if innerThrow == nil && ret != nil {
		res := object.CallFunction(ret, r.obj)
		if thr := callbackThrown(); thr != nil {
			innerThrow = thr
		} else if res == nil || !object.IsObjectLike(res) {
			innerThrow = object.NewTypeError("Iterator: return() must return an object")
		}
	}
	if isThrow {
		return throwVal, true
	}
	if innerThrow != nil {
		return innerThrow, true
	}
	return nil, false
}

// zipCloseAll 实现 IteratorCloseAll：逆序关闭 open 标记为真的迭代器。
func zipCloseAll(recs []*zipIterRec, open []bool, throwVal object.Value, isThrow bool) (object.Value, bool) {
	for i := len(recs) - 1; i >= 0; i-- {
		if open != nil && (i >= len(open) || !open[i]) {
			continue
		}
		if open != nil {
			open[i] = false
		}
		throwVal, isThrow = zipCloseOne(recs[i], throwVal, isThrow)
	}
	return throwVal, isThrow
}

// zipOptions 实现 GetOptionsObject + Get(mode) +（longest 时）Get(padding)。
// padding 的合法性（zip 需可迭代 / zipKeyed 逐个 Get）留到 iterables 处理之后。
func zipOptions(args []object.Value) (mode string, paddingOpt object.Value, errv object.Value) {
	mode = "shortest"
	paddingOpt = object.UndefinedSingleton
	var opts object.Value = object.UndefinedSingleton
	if len(args) > 1 && args[1] != nil {
		opts = args[1]
	}
	if isUndefinedValue(opts) {
		return mode, paddingOpt, nil
	}
	if !object.IsObjectLike(opts) {
		return "", nil, object.NewTypeError("Iterator.zip: options must be an object or undefined")
	}
	mv, errv := zipGetStrProp(opts, "mode")
	if errv != nil {
		return "", nil, errv
	}
	if !isUndefinedValue(mv) {
		ms, ok := mv.(*object.String)
		if !ok {
			return "", nil, object.NewTypeError("Iterator.zip: mode must be a string")
		}
		switch ms.Value {
		case "shortest", "longest", "strict":
			mode = ms.Value
		default:
			return "", nil, object.NewTypeError("Iterator.zip: invalid mode")
		}
	}
	if mode == "longest" {
		pv, errv := zipGetStrProp(opts, "padding")
		if errv != nil {
			return "", nil, errv
		}
		// 规范 27.1.3.2 步骤 7.b: padding 选项须为 undefined 或 Object,
		// 在读取后立即校验 (早于 iterables 遍历与 iterator 创建), 原始值 /
		// null 一律 TypeError —— 即使 iterables 为空或后续不取 padding。
		if !isUndefinedValue(pv) && !object.IsObjectLike(pv) {
			return "", nil, object.NewTypeError("Iterator.zip: padding must be an object")
		}
		paddingOpt = pv
	}
	return mode, paddingOpt, nil
}

// zipOpenFlags 生成全 true 的 open 标记数组。
func zipOpenFlags(n int) []bool {
	flags := make([]bool, n)
	for i := range flags {
		flags[i] = true
	}
	return flags
}

// zipCloseSetup 逆序关闭 setup 阶段已收集的 iters（throw completion 语义）。
func zipCloseSetup(iters []*zipIterRec, throwVal object.Value) object.Value {
	tv, isT := zipCloseAll(iters, zipOpenFlags(len(iters)), throwVal, true)
	if isT {
		return tv
	}
	return throwVal
}

// zipSetup 完成 zip/zipKeyed 共享的前置步骤，返回 (mode, iters, padding, errv)。
// iterables 的校验、options 读取、iterables 遍历、padding 收集按规范顺序进行。
func zipSetup(args []object.Value, keyed bool, keysOut *[]object.Value) (string, []*zipIterRec, []object.Value, object.Value) {
	if len(args) == 0 || args[0] == nil || !object.IsObjectLike(args[0]) {
		return "", nil, nil, object.NewTypeError("Iterator.zip: iterables must be an object")
	}
	mode, paddingOpt, errv := zipOptions(args)
	if errv != nil {
		return "", nil, nil, errv
	}
	var iters []*zipIterRec
	var padding []object.Value

	if keyed {
		allKeys, errv := zipOwnKeys(args[0])
		if errv != nil {
			return "", nil, nil, errv
		}
		for _, key := range allKeys {
			found, enumerable, errv := zipGetOwnProperty(args[0], key)
			if errv != nil {
				return "", nil, nil, zipCloseSetup(iters, errv)
			}
			if !found || !enumerable {
				continue
			}
			val, errv := zipGetProp(args[0], key)
			if errv != nil {
				return "", nil, nil, zipCloseSetup(iters, errv)
			}
			if isUndefinedValue(val) {
				continue
			}
			*keysOut = append(*keysOut, key)
			r, errv := zipGetIteratorFlattenable(val)
			if errv != nil {
				return "", nil, nil, zipCloseSetup(iters, errv)
			}
			iters = append(iters, r)
		}
	} else {
		input, errv := zipGetIterator(args[0])
		if errv != nil {
			return "", nil, nil, errv
		}
		for {
			item, done, errv := zipStep(input, true)
			if errv != nil {
				// IfAbruptCloseIterators(next, iters): 只关已收集元素迭代器,
				// 不关顶层 iterables 迭代器；逆序并保留原 throw completion。
				return "", nil, nil, zipCloseSetup(iters, errv)
			}
			if done {
				break
			}
			r, errv := zipGetIteratorFlattenable(item)
			if errv != nil {
				// 关闭列表为 [inputIter] + iters, 逆序: iters 逆序后最后关 input。
				tv := zipCloseSetup(iters, errv)
				tv, _ = zipCloseOne(input, tv, true)
				return "", nil, nil, tv
			}
			iters = append(iters, r)
		}
	}

	iterCount := len(iters)
	if mode == "longest" {
		if paddingOpt == nil || isUndefinedValue(paddingOpt) {
			for i := 0; i < iterCount; i++ {
				padding = append(padding, object.UndefinedSingleton)
			}
		} else if keyed {
			for _, key := range *keysOut {
				pv, errv := zipGetProp(paddingOpt, key)
				if errv != nil {
					return "", nil, nil, zipCloseSetup(iters, errv)
				}
				if pv == nil {
					pv = object.UndefinedSingleton
				}
				padding = append(padding, pv)
			}
		} else {
			pIter, errv := zipGetIterator(paddingOpt)
			if errv != nil {
				return "", nil, nil, zipCloseSetup(iters, errv)
			}
			usingIterator := true
			for i := 0; i < iterCount; i++ {
				if usingIterator {
					v, done, errv := zipStep(pIter, true)
					if errv != nil {
						return "", nil, nil, zipCloseSetup(iters, errv)
					}
					if done {
						usingIterator = false
						padding = append(padding, object.UndefinedSingleton)
					} else {
						padding = append(padding, v)
					}
				} else {
					padding = append(padding, object.UndefinedSingleton)
				}
			}
			if usingIterator {
				tv, isT := zipCloseOne(pIter, nil, false)
				if isT {
					return "", nil, nil, zipCloseSetup(iters, tv)
				}
			}
		}
	}
	return mode, iters, padding, nil
}

// setupZipMethods 注册 Iterator.zip 与 Iterator.zipKeyed（规范算法）。
func setupZipMethods(fn *object.BuiltinFunction) {
	buildZipIter := func(mode string, iters []*zipIterRec, padding []object.Value, finish func([]object.Value) (object.Value, object.Value)) *object.JSIterator {
		var it *object.JSIterator
		open := zipOpenFlags(len(iters))
		openCount := len(iters)
		closeAllOpen := func(throwVal object.Value, isThrow bool) (object.Value, bool) {
			openCount = 0
			// IteratorCloseAll 按 List 逆序关闭 (27.1.3.4.1): 关闭顺序影响
			// 异常取舍 (throw completion 下先关闭者抛出的错误决定首错),
			// 测试断言 call return 的先后次序。
			for i := len(open) - 1; i >= 0; i-- {
				if open[i] {
					open[i] = false
					throwVal, isThrow = zipCloseOne(iters[i], throwVal, isThrow)
				}
			}
			return throwVal, isThrow
		}
		fail := func(errv object.Value) (object.Value, bool) {
			it.PendingErr = errv
			return object.UndefinedSingleton, true
		}
		it = &object.JSIterator{Name: "Iterator Helper", IsHelper: true, NextFn: func() (object.Value, bool) {
			if openCount == 0 {
				it.MarkExhausted()
				return object.UndefinedSingleton, true
			}
			results := make([]object.Value, 0, len(iters))
			for i := 0; i < len(iters); i++ {
				if iters[i] == nil {
					// 已耗尽的槽位仅 longest 到达这里: 用 padding[i] 补位。
					results = append(results, padding[i])
					continue
				}
				v, done, errv := zipStep(iters[i], true)
				if errv != nil {
					// 抛出错误的迭代器不关闭；关闭其余尚开迭代器。
					open[i] = false
					iters[i] = nil
					openCount--
					tv, _ := closeAllOpen(errv, true)
					return fail(tv)
				}
				if done {
					open[i] = false
					iters[i] = nil
					openCount--
					switch mode {
					case "shortest":
						tv, isT := closeAllOpen(nil, false)
						it.MarkExhausted()
						if isT {
							return fail(tv)
						}
						return object.UndefinedSingleton, true
					case "strict":
						if i != 0 {
							te := object.NewTypeError("Iterator.zip: iterables have different lengths")
							closeAllOpen(te, true)
							return fail(te)
						}
						// i == 0: 其余迭代器必须同时 done（只读 done, 不读 value）。
						for k := i + 1; k < len(iters); k++ {
							if iters[k] == nil {
								continue
							}
							_, d2, errv2 := zipStep(iters[k], false)
							if errv2 != nil {
								open[k] = false
								iters[k] = nil
								openCount--
								tv, _ := closeAllOpen(errv2, true)
								return fail(tv)
							}
							if !d2 {
								te := object.NewTypeError("Iterator.zip: iterables have different lengths")
								closeAllOpen(te, true)
								return fail(te)
							}
							open[k] = false
							iters[k] = nil
							openCount--
						}
						it.MarkExhausted()
						return object.UndefinedSingleton, true
					default: // longest
						v = padding[i]
					}
				}
				results = append(results, v)
			}
			if openCount == 0 {
				it.MarkExhausted()
				return object.UndefinedSingleton, true
			}
			out, errv := finish(results)
			if errv != nil {
				tv, _ := closeAllOpen(errv, true)
				return fail(tv)
			}
			return out, false
		}}
		it.ReturnHook = func() object.Value {
			tv, isT := closeAllOpen(nil, false)
			if isT {
				return tv
			}
			return nil
		}
		return it
	}

	finishZip := func(results []object.Value) (object.Value, object.Value) {
		return object.NewArray(results), nil
	}
	zipFn := object.NewBuiltin("zip", func(args ...object.Value) object.Value {
		mode, iters, padding, errv := zipSetup(args, false, nil)
		if errv != nil {
			return errv
		}
		return buildZipIter(mode, iters, padding, finishZip)
	})
	zipFn.NotConstructable = true
	fn.SetProperty("zip", zipFn)

	zipKeyedFn := object.NewBuiltin("zipKeyed", func(args ...object.Value) object.Value {
		var keys []object.Value
		mode, iters, padding, errv := zipSetup(args, true, &keys)
		if errv != nil {
			return errv
		}
		finish := func(results []object.Value) (object.Value, object.Value) {
			obj := object.NewObjectWithProto(object.NullSingleton)
			for i, k := range keys {
				if sym, isSym := k.(*object.Symbol); isSym {
					obj.DefineOwnSymbolProperty(sym, object.DataProperty(results[i]))
				} else if s, isStr := k.(*object.String); isStr {
					obj.DefineOwnProperty(s.Value, object.DataProperty(results[i]))
				}
			}
			return obj, nil
		}
		return buildZipIter(mode, iters, padding, finish)
	})
	zipKeyedFn.NotConstructable = true
	fn.SetProperty("zipKeyed", zipKeyedFn)
}
