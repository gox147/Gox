package object

import (
	"math"
	"strings"
)

// Iterator.prototype 上的 ES2025/ES2026 helper 方法的规范语义收口
// (rFXXbq built-ins 洼地批次)。
//
// 此前 helper 只在 *JSIterator 实例魔法上分发 (esIteratorHelper), 存在
// 四类偏差:
//   - 接收者无校验 (非迭代器 this 不抛 TypeError);
//   - 底层 next/回调抛错被吞 (回调桥错误不检查), 迭代带着错误值继续;
//   - 底层迭代器从不关闭 (IteratorClose 缺失);
//   - 生成器实例上不可用 (Generator.GetProperty 不认识 helper 名)。
//
// 本文件提供 IteratorHelperMethod(name) 工厂: 接收者经 GetIteratorDirect
// (读一次 next 方法) 校验, 迭代驱动统一走 callNext (回调桥错误检查 +
// next 返回值必须为对象), abrupt 完成时 IteratorClose 底层迭代器。
// Iterator.prototype (stdlib) 与 JSIterator 实例魔法共用同一实现。

// IteratorProto 是 %Iterator.prototype% 的注册表 (stdlib 装配时写入),
// Generator 实例的 GetProperty 兜底查这里 (规范: %GeneratorPrototype%
// 的 [[Prototype]] 就是 %Iterator.prototype%)。
var IteratorProto Value

// SetIteratorProto 注册 %Iterator.prototype%。
func SetIteratorProto(p Value) { IteratorProto = p }

// GetIteratorProto 返回 %Iterator.prototype% (未注册时为 nil)。
func GetIteratorProto() Value {
	if r := CurrentRealm(); r != nil && r.IteratorProto != nil {
		return r.IteratorProto
	}
	return IteratorProto
}

// iteratorHelperNames 是 Iterator.prototype 全部 helper 方法名
// (ES2025 + ES2026 chunking/windows; toAsync 暂缓)。
var iteratorHelperNames = []string{
	"map", "filter", "take", "drop", "flatMap", "reduce", "toArray",
	"forEach", "some", "every", "find", "includes", "join",
	"chunks", "windows",
}

// IteratorHelperNames 返回 helper 方法名列表 (stdlib 装配用)。
func IteratorHelperNames() []string { return iteratorHelperNames }

// IsIteratorHelperName 报告 name 是否为 Iterator helper 方法名。
func IsIteratorHelperName(name string) bool {
	for _, n := range iteratorHelperNames {
		if n == name {
			return true
		}
	}
	return false
}

// CloseIterator 实现 IteratorClose(iter, completion): 取 return 方法,
// 可调用则调用并丢弃结果; return 抛错经回调桥返回该错误值。
// 返回 nil 表示无错误。
func CloseIterator(iter Value) Value {
	if iter == nil {
		return nil
	}
	ret, found := iter.GetProperty("return")
	if !found || !IsCallable(ret) {
		if ev := TakeThrownValue(); ev != UndefinedSingleton {
			return ev
		}
		return nil
	}
	CallFunction(ret, iter)
	if ev := TakeThrownValue(); ev != UndefinedSingleton {
		return ev
	}
	return nil
}

// iteratorDriver 是 helper 迭代的统一驱动: 底层 next 一步。
// 返回 (value, done, errVal): errVal 非 nil 时调用方必须把迭代置为
// 异常完成 (eager helper 直接向上传播并关闭底层; lazy helper 记入
// PendingErr)。

// isNextProtocolViolation 判定 errVal 是否为 "next() 返回非对象" 的迭代协议
// 违规 —— 规范: 该 TypeError 直接抛出, **不** IteratorClose
// (does-not-close-on-iterator-protocol-violation 族)。
func isNextProtocolViolation(ev Value) bool {
	if e, ok := ev.(*Error); ok {
		return e.Name == "TypeError" && strings.Contains(e.Message, "next() must return an object")
	}
	return false
}

type iteratorDriver struct {
	recv   Value
	nextFn Value
}

func newIteratorDriver(this Value) (*iteratorDriver, Value) {
	// GetIteratorDirect (this-non-object 族): this 非对象直接 TypeError,
	// 不得先读 next (含原始值包装原型上的 getter 副作用)。
	if !IsObjectLike(this) {
		return nil, NewTypeError("Iterator method: receiver must be an Object")
	}
	nextFn, found := this.GetProperty("next")
	if ev := TakeThrownValue(); ev != UndefinedSingleton {
		return nil, ev
	}
	// 规范 GetIteratorDirect 只做 Get(obj, "next") 存成 [[NextMethod]],
	// **不**在构造期校验可调用性 —— 非可调用 next 要等到首次 IteratorStepValue
	// 的 Call([[NextMethod]]) 才抛 TypeError (take/drop/chunks/windows/map/
	// filter/flatMap 的 this-non-callable-next 族: 调用 helper 不抛, 首次
	// next() 才抛)。
	if !found || nextFn == nil {
		nextFn = UndefinedSingleton
	}
	return &iteratorDriver{recv: this, nextFn: nextFn}, nil
}

// step 推进一步: 返回 (value, done, errVal)。
func (d *iteratorDriver) step() (Value, bool, Value) {
	return d.stepImpl(true)
}

// stepNoValue 推进一步但**不读** value 属性 (规范 IteratorStep 语义:
// drop 跳过阶段只问 done, 不触发结果对象上的 value getter ——
// does-not-get-value-of-dropped-results 族)。
func (d *iteratorDriver) stepNoValue() (Value, bool, Value) {
	return d.stepImpl(false)
}

func (d *iteratorDriver) stepImpl(readValue bool) (Value, bool, Value) {
	if !IsCallable(d.nextFn) {
		return UndefinedSingleton, true, NewTypeError("Iterator: next method is not a function")
	}
	r := CallFunction(d.nextFn, d.recv)
	if ev := TakeThrownValue(); ev != UndefinedSingleton {
		return UndefinedSingleton, true, ev
	}
	obj, ok := r.(*Object)
	if !ok {
		if !IsObjectLike(r) {
			return UndefinedSingleton, true, NewTypeError("Iterator: next() must return an object")
		}
	}
	if obj == nil {
		return UndefinedSingleton, true, NewTypeError("Iterator: next() must return an object")
	}
	done := false
	if dv, found := obj.GetProperty("done"); found {
		if ev := TakeThrownValue(); ev != UndefinedSingleton {
			return UndefinedSingleton, true, ev
		}
		if dv != nil && dv.IsTruthy() {
			done = true
		}
	} else if ev := TakeThrownValue(); ev != UndefinedSingleton {
		return UndefinedSingleton, true, ev
	}
	var v Value = UndefinedSingleton
	// 规范 IteratorStepValue: done 为真时**不读** value ( throwing value
	// getter 在 done=true 的结果对象上不得触发
	// next-method-returns-throwing-value-done 族)。
	if !done && readValue {
		if vv, found := obj.GetProperty("value"); found {
			if ev := TakeThrownValue(); ev != UndefinedSingleton {
				return UndefinedSingleton, true, ev
			}
			if vv != nil {
				v = vv
			}
		} else if ev := TakeThrownValue(); ev != UndefinedSingleton {
			return UndefinedSingleton, true, ev
		}
	}
	return v, done, nil
}

// iteratorToString 实现带错误通道的 ToString (ToPrimitive hint "string")。
// 与宽松的 ToString 不同: 用户 @@toPrimitive / toString / valueOf 抛错时
// 原样返回错误值, 供 join 等需要 IteratorClose 再传播的调用方使用。
func iteratorToString(v Value) (string, Value) {
	if v == nil {
		return "undefined", nil
	}
	switch t := v.(type) {
	case *String:
		return t.Value, nil
	case *Number:
		return NumberToString(t.Value), nil
	case *Boolean:
		if t.Value {
			return "true", nil
		}
		return "false", nil
	case *Null:
		return "null", nil
	case *Undefined:
		return "undefined", nil
	case *BigInt:
		return t.Value.String(), nil
	case *Symbol:
		return "", NewTypeError("Cannot convert a Symbol value to a string")
	}
	if sym := GetGlobalSymbol("Symbol.toPrimitive"); sym != nil {
		if desc, found := LookupSymbolPropertyDescriptorChain(v, sym); found {
			m := desc.Value
			if acc, isAcc := m.(*Accessor); isAcc {
				if acc.Getter != nil && IsCallable(acc.Getter) {
					m = CallFunction(acc.Getter, v)
					if ev := TakeThrownValue(); ev != UndefinedSingleton {
						return "", ev
					}
				} else {
					m = UndefinedSingleton
				}
			}
			if m != nil && m != UndefinedSingleton && m != NullSingleton {
				if !IsCallable(m) {
					return "", NewTypeError("Symbol.toPrimitive is not a function")
				}
				r := CallFunction(m, v, NewString("string"))
				if ev := TakeThrownValue(); ev != UndefinedSingleton {
					return "", ev
				}
				if r == nil || IsObjectLike(r) {
					return "", NewTypeError("Cannot convert object to primitive value")
				}
				return iteratorToString(r)
			}
		}
	}
	for _, name := range []string{"toString", "valueOf"} {
		fn, found := v.GetProperty(name)
		if ev := TakeThrownValue(); ev != UndefinedSingleton {
			return "", ev
		}
		if !found || fn == nil || !IsCallable(fn) {
			continue
		}
		r := CallFunction(fn, v)
		if ev := TakeThrownValue(); ev != UndefinedSingleton {
			return "", ev
		}
		if r != nil && !IsObjectLike(r) {
			return iteratorToString(r)
		}
	}
	return "", NewTypeError("Cannot convert object to primitive value")
}

// iteratorFlattenableDriver 实现 flatMap 的 GetIteratorFlattenable(mapped,
// reject-primitives) + GetIteratorDirect: 原始值直接 TypeError (字符串/数字
// 不得沿包装原型迭代); 有 @@iterator 则 GetMethod (undefined/null 走
// GetIteratorDirect 回退, 非可调用抛 TypeError), 调用后结果必须是 Object。
func iteratorFlattenableDriver(v Value) (*iteratorDriver, Value) {
	if !IsObjectLike(v) {
		return nil, NewTypeError("Iterator.prototype.flatMap: callback must return an Object")
	}
	var method Value
	found := false
	if sym := GetGlobalSymbol("Symbol.iterator"); sym != nil {
		if desc, ok := LookupSymbolPropertyDescriptorChain(v, sym); ok {
			method = desc.Value
			if acc, isAcc := method.(*Accessor); isAcc {
				if acc.Getter != nil && IsCallable(acc.Getter) {
					method = CallFunction(acc.Getter, v)
					if ev := TakeThrownValue(); ev != UndefinedSingleton {
						return nil, ev
					}
				} else {
					method = UndefinedSingleton
				}
			}
			found = true
		}
	}
	if found && method != nil && method != UndefinedSingleton && method != NullSingleton {
		if !IsCallable(method) {
			return nil, NewTypeError("Iterator.prototype.flatMap: @@iterator is not a function")
		}
		r := CallFunction(method, v)
		if ev := TakeThrownValue(); ev != UndefinedSingleton {
			return nil, ev
		}
		if !IsObjectLike(r) {
			return nil, NewTypeError("Iterator.prototype.flatMap: @@iterator must return an Object")
		}
		return newIteratorDriver(r)
	}
	return newIteratorDriver(v)
}

// IteratorHelperMethod 返回规范语义的 Iterator.prototype.<name> 方法。
func IteratorHelperMethod(name string) *BuiltinMethod {
	lengths := map[string]int{
		"map": 1, "filter": 1, "take": 1, "drop": 1, "flatMap": 1,
		"reduce": 1, "toArray": 0, "forEach": 1, "some": 1, "every": 1,
		"find": 1, "includes": 1, "join": 1, "chunks": 1, "windows": 1,
	}
	var m *BuiltinMethod
	switch name {
	case "map", "filter", "flatMap":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
			// 副作用顺序 (argument-effect-order): IsObject(this) →
			// IsCallable(mapper) → GetIteratorDirect。
			if !IsObjectLike(this) {
				return NewTypeError("Iterator.prototype.%s: receiver must be an Object", name)
			}
			fn := argOr(args, 0)
			if !IsCallable(fn) {
				// 2026 校验语义: 参数校验失败须先 IteratorClose(底层) 再抛
				// (argument-validation-failure-closes-underlying 族), close
				// 自身的错误被丢弃 (原 TypeError 胜出)。
				CloseIterator(this)
				return NewTypeError("Iterator.prototype.%s: callback must be a function", name)
			}
			d, errVal := newIteratorDriver(this)
			if errVal != nil {
				return errVal
			}
			i := 0
			var innerDriver *iteratorDriver
			var inner Value
			closeOuter := func(errVal Value) Value {
				// 规范 IteratorClose (7.4.11): completion 为 throw 时（这里是
				// errVal）即便关闭底层时 return 访问器/方法自身抛错，也返回
				// 原始 completion —— 关闭期错误丢弃，原异常胜出
				// (mapper-throws-then-closing-iterator-also-throws 等)。
				CloseIterator(this)
				return errVal
			}
			var it *JSIterator
			it = &JSIterator{Name: "Iterator " + name, IsHelper: true, NextFn: func() (Value, bool) {
				for {
					// completed-after-abrupt-completion: 终态后不再步进底层。
					if it.exhausted {
						return UndefinedSingleton, true
					}
					if innerDriver != nil {
						v, done, err := innerDriver.step()
						if err != nil {
							it.PendingErr = closeOuter(err)
							return UndefinedSingleton, true
						}
						if !done {
							return v, false
						}
						inner, innerDriver = nil, nil
					}
					v, done, err := d.step()
					if err != nil {
						// 协议违规 (next 返回非对象): 直接抛出, 不关闭底层。
						// 其余 step abrupt: 标记终态后传播, 同样**不**关闭
						// (underlying-iterator-not-closed-when-step-throws /
						// completed-after-abrupt-completion 族)。
						it.exhausted = true
						it.PendingErr = err
						return UndefinedSingleton, true
					}
					if done {
						it.exhausted = true
						return UndefinedSingleton, true
					}
					switch name {
					case "map":
						r := CallFunction(fn, UndefinedSingleton, v, NewInt(int64(i)))
						if ev := TakeThrownValue(); ev != UndefinedSingleton {
							it.PendingErr = closeOuter(ev)
							return UndefinedSingleton, true
						}
						i++
						if r == nil {
							r = UndefinedSingleton
						}
						return r, false
					case "filter":
						keep := CallFunction(fn, UndefinedSingleton, v, NewInt(int64(i)))
						if ev := TakeThrownValue(); ev != UndefinedSingleton {
							it.PendingErr = closeOuter(ev)
							return UndefinedSingleton, true
						}
						i++
						if keep != nil && keep.IsTruthy() {
							return v, false
						}
					case "flatMap":
						r := CallFunction(fn, UndefinedSingleton, v, NewInt(int64(i)))
						if ev := TakeThrownValue(); ev != UndefinedSingleton {
							it.PendingErr = closeOuter(ev)
							return UndefinedSingleton, true
						}
						i++
						idrv, err2 := iteratorFlattenableDriver(r)
						if err2 != nil {
							it.exhausted = true
							it.PendingErr = closeOuter(err2)
							return UndefinedSingleton, true
						}
						inner, innerDriver = r, idrv
					}
				}
			}}
			// flatMap 的 return 语义: 先关闭当前 inner (mapper 结果迭代器),
			// 再关闭底层 —— 两层都要转发 (return-is-forwarded-to-mapper-result
			// 与 return-is-forwarded-to-underlying-iterator 两族)。
			it.ReturnHook = func() Value {
				var firstErr Value
				if ev := CloseIterator(this); ev != nil {
					firstErr = ev
				}
				if inner != nil {
					if ev := CloseIterator(inner); ev != nil && firstErr == nil {
						firstErr = ev
					}
				}
				return firstErr
			}
			return it
		})

	case "take", "drop":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
			// RequireObjectCoercible 先于 ToNumber (this-non-object 族)。
			if !IsObjectLike(this) {
				return NewTypeError("Iterator.prototype.%s: receiver must be an Object", name)
			}
			// 2026 校验语义 (limit-rangeerror / argument-validation-* 族):
			// ToNumber(limit) 在 GetIteratorDirect 之前; 任何校验失败
			// (ToNumber abrupt / NaN / 负数 / 有限值 > 2^53-1) 一律先
			// IteratorClose(底层, close 自身错误丢弃) 再抛 RangeError;
			// 仅 +Infinity 合法。ToIntegerOrInfinity 在此按快照语义内联。
			raw := argOr(args, 0)
			num, err2 := iteratorToNumber(raw)
			if err2 != nil {
				CloseIterator(this)
				return err2
			}
			limit := 0.0
			if math.IsNaN(num) {
				CloseIterator(this)
				return NewRangeError("Iterator.prototype.%s: limit must not be NaN", name)
			}
			if math.IsInf(num, 1) {
				limit = math.MaxFloat64 // 无上限
			} else if math.IsInf(num, -1) {
				CloseIterator(this)
				return NewRangeError("Iterator.prototype.%s: limit must not be negative", name)
			} else {
				// 规范步骤顺序: NaN → 有限且 > 2^53-1 → ToIntegerOrInfinity
				// 后再判 < 0。因此 -0.5/null 经 ToIntegerOrInfinity 得 0 合法。
				if num > 9007199254740991 {
					CloseIterator(this)
					return NewRangeError("Iterator.prototype.%s: limit must not exceed 2^53 - 1", name)
				}
				limit = math.Trunc(num)
				if limit < 0 {
					CloseIterator(this)
					return NewRangeError("Iterator.prototype.%s: limit must not be negative", name)
				}
			}
			// limit 校验全部通过后才 GetIteratorDirect (argument-effect-order:
			// ToNumber limit 必须先于 get next)。
			d, errVal := newIteratorDriver(this)
			if errVal != nil {
				return errVal
			}
			count := 0.0
			var it *JSIterator
			it = &JSIterator{Name: "Iterator " + name, IsHelper: true, NextFn: func() (Value, bool) {
				// completed-after-abrupt-completion: step 异常或限额触顶后
				// helper 进入终态 (done 恒 true, 底层不再步进, return 不转发)。
				if it.exhausted {
					return UndefinedSingleton, true
				}
				if name == "take" {
					if count >= limit {
						it.exhausted = true
						if ev := CloseIterator(this); ev != nil {
							it.PendingErr = ev
						}
						return UndefinedSingleton, true
					}
					v, done, err := d.step()
					if err != nil {
						it.exhausted = true
						it.PendingErr = err
						return UndefinedSingleton, true
					}
					if done {
						it.exhausted = true
						return UndefinedSingleton, true
					}
					count++
					return v, false
				}
				// drop: 跳过阶段只读 done，不读 value
				// (does-not-get-value-of-dropped-results 族)。
				for count < limit {
					count++
					_, done, err := d.stepNoValue()
					if err != nil {
						it.exhausted = true
						it.PendingErr = err
						return UndefinedSingleton, true
					}
					if done {
						it.exhausted = true
						return UndefinedSingleton, true
					}
				}
				v, done, err := d.step()
				if err != nil {
					it.exhausted = true
					it.PendingErr = err
					return UndefinedSingleton, true
				}
				if done {
					it.exhausted = true
				}
				return v, done
			}}
			it.ReturnHook = func() Value { return CloseIterator(this) }
			return it
		})

	case "chunks", "windows":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
			// 步骤 1-2: this 必须为 Object, 先于 size 校验 (argument-effect-order:
			// chunks.call(null, 0) 必须 TypeError 而非 RangeError)。
			if !IsObjectLike(this) {
				return NewTypeError("Iterator.prototype.%s: receiver must be an Object", name)
			}
			// chunkSize/windowSize: 不做数值强制转换 —— 非数字直接 TypeError
			// (chunkSize-no-coercion: valueOf/toString 不得调用);
			// 校验在 GetIteratorDirect 之前 (argument-effect-order: 无副作用)。
			raw := argOr(args, 0)
			num, isNum := raw.(*Number)
			if !isNum {
				CloseIterator(this) // 校验失败先关闭, close 错误丢弃
				return NewTypeError("Iterator.prototype.%s: size must be a number", name)
			}
			n := num.Value
			if math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) {
				CloseIterator(this) // 校验失败先关闭, close 错误丢弃
				return NewTypeError("Iterator.prototype.%s: size must be an integer", name)
			}
			if n < 1 || n >= 1<<32 {
				CloseIterator(this) // close 错误丢弃, RangeError 胜出
				return NewRangeError("Iterator.prototype.%s: size is out of range: %v", name, n)
			}
			// undersized 参数 (ES2026): undefined → "only-full"; 其余仅接受
			// "only-full"/"allow-partial" 两个字符串, 其它一律 TypeError
			// (不做任何强制转换; 校验失败先 IteratorClose 再抛, close 错误丢弃)。
			undersized := "only-full"
			if name == "windows" {
				rawU := argOr(args, 1)
				if rawU != UndefinedSingleton {
					s, isStr := rawU.(*String)
					if !isStr || (s.Value != "only-full" && s.Value != "allow-partial") {
						CloseIterator(this)
						return NewTypeError("Iterator.prototype.windows: undersized must be \"only-full\" or \"allow-partial\"")
					}
					undersized = s.Value
				}
			}
			// 全部校验通过后才 GetIteratorDirect (argument-effect-order: 零副作用)。
			d, errVal := newIteratorDriver(this)
			if errVal != nil {
				return errVal
			}
			size := int(n)
			allowPartial := undersized == "allow-partial"
			// 预分配有界：buf 通过 append 增长，初始容量无需等于 size。
			// 对巨大 size（如 2^32-1）直接 make 会一次性申请数十 GB → OOM
			// (test262 有 chunks/windows 传超大整数的用例)。限小初值语义不变。
			prealloc := size
			if prealloc > 64 {
				prealloc = 64
			}
			buf := make([]Value, 0, prealloc)
			var it *JSIterator
			it = &JSIterator{Name: "Iterator " + name, IsHelper: true, NextFn: func() (Value, bool) {
				for {
					if it.exhausted {
						return UndefinedSingleton, true
					}
					v, done, err := d.step()
					if err != nil {
						it.exhausted = true
						it.PendingErr = err
						return UndefinedSingleton, true
					}
					if done {
						it.exhausted = true
						if name == "chunks" && len(buf) > 0 {
							out := buf
							buf = nil
							return NewArray(out), false
						}
						// windows + allow-partial: 收尾产出欠尺寸窗口。
						if name == "windows" && allowPartial && len(buf) > 0 {
							out := buf
							buf = nil
							return NewArray(out), false
						}
						return UndefinedSingleton, true
					}
					if name == "chunks" {
						buf = append(buf, v)
						if len(buf) >= size {
							out := make([]Value, size)
							copy(out, buf)
							buf = buf[:0]
							return NewArray(out), false
						}
						continue
					}
					// windows: 滑动窗口
					if len(buf) == size {
						copy(buf, buf[1:])
						buf[size-1] = v
						out := make([]Value, size)
						copy(out, buf)
						return NewArray(out), false
					}
					buf = append(buf, v)
					if len(buf) == size {
						out := make([]Value, size)
						copy(out, buf)
						return NewArray(out), false
					}
				}
			}}
			it.ReturnHook = func() Value { return CloseIterator(this) }
			return it
		})

	case "toArray":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
			list, errVal := iteratorCollectList(this, name, false) // 规范: abrupt 不关闭
			if errVal != nil {
				return errVal
			}
			return NewArray(list)
		})

	case "forEach":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
			if !IsObjectLike(this) {
				return NewTypeError("Iterator.prototype.forEach: receiver must be an Object")
			}
			fn := argOr(args, 0)
			if !IsCallable(fn) {
				CloseIterator(this) // 校验失败先关闭 (见上), close 错误丢弃
				return NewTypeError("Iterator.prototype.forEach: callback must be a function")
			}
			_, errVal := iteratorLazy(this, func(v Value, i int) (bool, Value, Value) {
				CallFunction(fn, UndefinedSingleton, v, NewInt(int64(i)))
				if ev := TakeThrownValue(); ev != UndefinedSingleton {
					return false, nil, ev
				}
				return false, nil, nil
			})
			if errVal != nil {
				return errVal
			}
			return UndefinedSingleton
		})

	case "some", "every":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
			if !IsObjectLike(this) {
				return NewTypeError("Iterator.prototype.%s: receiver must be an Object", name)
			}
			fn := argOr(args, 0)
			if !IsCallable(fn) {
				CloseIterator(this) // 校验失败先关闭, close 错误丢弃
				return NewTypeError("Iterator.prototype.%s: callback must be a function", name)
			}
			res, errVal := iteratorLazy(this, func(v Value, i int) (bool, Value, Value) {
				r := CallFunction(fn, UndefinedSingleton, v, NewInt(int64(i)))
				if ev := TakeThrownValue(); ev != UndefinedSingleton {
					return false, nil, ev
				}
				if name == "some" && r != nil && r.IsTruthy() {
					return true, TrueSingleton, nil // 短路: 先 close 再返回 true
				}
				if name == "every" && (r == nil || !r.IsTruthy()) {
					return true, FalseSingleton, nil // 短路: 先 close 再返回 false
				}
				return false, nil, nil
			})
			if errVal != nil {
				return errVal
			}
			if res != nil {
				return res
			}
			if name == "some" {
				return FalseSingleton
			}
			return TrueSingleton
		})

	case "find":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
			if !IsObjectLike(this) {
				return NewTypeError("Iterator.prototype.find: receiver must be an Object")
			}
			fn := argOr(args, 0)
			if !IsCallable(fn) {
				CloseIterator(this)
				return NewTypeError("Iterator.prototype.find: callback must be a function")
			}
			found, errVal := iteratorLazy(this, func(v Value, i int) (bool, Value, Value) {
				r := CallFunction(fn, UndefinedSingleton, v, NewInt(int64(i)))
				if ev := TakeThrownValue(); ev != UndefinedSingleton {
					return false, nil, ev
				}
				if r != nil && r.IsTruthy() {
					return true, v, nil // 短路: 先 close 再返回该值
				}
				return false, nil, nil
			})
			if errVal != nil {
				return errVal
			}
			if found == nil {
				return UndefinedSingleton
			}
			return found
		})

	case "includes":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
			search := argOr(args, 0)
			// ES2026 iterator-includes 规范步骤 1-8 (skipped-elements 族):
			// 先校验 O 为 Object, 再对 skippedElements 做**无 coercion** 校验
			// —— 非 Number (含必调 valueOf/toString 的对象、BigInt、Symbol)
			// 直接 TypeError, 不得触发 ToNumber; NaN/非整数 TypeError;
			// 负数与 -Infinity RangeError; 有限且 > 2^53-1 RangeError;
			// +Infinity 合法 (永不匹配, 自然耗尽后返回 false)。
			// 校验失败时先 IteratorClose(底层) 再抛出 (不读 next)。
			if !IsObjectLike(this) {
				return NewTypeError("Iterator.prototype.includes: receiver must be an Object")
			}
			toSkip := 0.0
			skipInfinite := false
			if len(args) > 1 && args[1] != UndefinedSingleton {
				num, ok := args[1].(*Number)
				if !ok {
					CloseIterator(this)
					return NewTypeError("Iterator.prototype.includes: skippedElements must be a Number")
				}
				f := num.Value
				if math.IsNaN(f) || (!math.IsInf(f, 0) && f != math.Trunc(f)) {
					CloseIterator(this)
					return NewTypeError("Iterator.prototype.includes: skippedElements must be an integral Number or infinity")
				}
				if f < 0 {
					CloseIterator(this)
					return NewRangeError("Iterator.prototype.includes: skippedElements must not be negative")
				}
				if math.IsInf(f, 1) {
					skipInfinite = true
				} else if f > 9007199254740991 {
					CloseIterator(this)
					return NewRangeError("Iterator.prototype.includes: skippedElements must not exceed 2^53 - 1")
				}
				toSkip = f
			}
			// 步骤 10 起: GetIteratorDirect (校验通过后才读 next), 先跳过
			// toSkip 个迭代值, 再按 SameValueZero 查找; 命中时 IteratorClose
			// 底层后返回 true。
			d, errVal := newIteratorDriver(this)
			if errVal != nil {
				return errVal
			}
			skipped := 0.0
			for {
				v, done, err := d.step()
				if err != nil {
					return err
				}
				if done {
					return FalseSingleton
				}
				if skipInfinite || skipped < toSkip {
					skipped++
					continue
				}
				if sameValueZero(v, search) {
					if ev := CloseIterator(this); ev != nil {
						return ev
					}
					return TrueSingleton
				}
			}
		})

	case "join":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
			if !IsObjectLike(this) {
				return NewTypeError("Iterator.prototype.join: receiver must be an Object")
			}
			// 规范顺序: 先 ToString(separator) (异常时 IteratorClose 接收者,
			// 且**不**读 next), 再 GetIteratorDirect
			// (next-lookup-after-separator-tostring / closes-on-separator-coercion-exception)。
			sep := ","
			if raw := argOr(args, 0); raw != UndefinedSingleton {
				s, err2 := iteratorToString(raw)
				if err2 != nil {
					CloseIterator(this)
					return err2
				}
				sep = s
			}
			d, errVal := newIteratorDriver(this)
			if errVal != nil {
				return errVal
			}
			// 逐值惰性拼接: 每步 ToString 在取值后立即执行, 内容转换抛错
			// 时 IteratorClose 接收者并传播原错误; 迭代器自身抛错/协议违规
			// 不关闭 (does-not-close-on-iterator-error / protocol-violation)。
			var sb strings.Builder
			first := true
			for {
				v, done, err := d.step()
				if err != nil {
					return err
				}
				if done {
					return NewString(sb.String())
				}
				var content string
				if v == nil || v == UndefinedSingleton || v == NullSingleton {
					content = "" // nullish 内容按空串拼接 (contents-nullish)
				} else {
					s, err2 := iteratorToString(v)
					if err2 != nil {
						CloseIterator(this)
						return err2
					}
					content = s
				}
				if !first {
					sb.WriteString(sep)
				}
				first = false
				sb.WriteString(content)
			}
		})

	case "reduce":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
			if !IsObjectLike(this) {
				return NewTypeError("Iterator.prototype.reduce: receiver must be an Object")
			}
			fn := argOr(args, 0)
			if !IsCallable(fn) {
				CloseIterator(this)
				return NewTypeError("Iterator.prototype.reduce: callback must be a function")
			}
			d, errVal := newIteratorDriver(this)
			if errVal != nil {
				return errVal
			}
			var acc Value
			hasAcc := len(args) > 1
			if hasAcc {
				acc = args[1]
			}
			i := 0
			for {
				v, done, err := d.step()
				if err != nil {
					return err
				}
				if done {
					if !hasAcc {
						return NewTypeError("Iterator.prototype.reduce: no initial value")
					}
					return acc
				}
				if !hasAcc {
					acc = v
					hasAcc = true
					i++
					continue
				}
				r := CallFunction(fn, UndefinedSingleton, acc, v, NewInt(int64(i)))
				if ev := TakeThrownValue(); ev != UndefinedSingleton {
					CloseIterator(this)
					return ev
				}
				acc = r
				i++
			}
		})

	default:
		return nil
	}
	if ln, ok := lengths[name]; ok {
		m.SetFunctionLength(ln)
	}
	return m
}

// iteratorLazy 惰性驱动迭代: 每取一个值立即调用 visit (规范语义), visit
// 返回 stop=true 时先 IteratorClose 再把 result 作为短路结果返回;
// errVal 非 nil 表示 abrupt 完成, 先 IteratorClose 再传播错误 (return()
// 抛出的错误优先)。visit 内部自己的异常经 errVal 上报。
//
// 此前 forEach/some/every/find/includes 走 iteratorCollect eager 收集:
// 先把迭代器收干再跑回调 —— 无限迭代器 (next 永不 done) 直接挂死,
// 回调抛错也永远轮不到执行 (predicate-throws / infinite-iterator /
// closes-on-match / get-return-method-throws 族全超时)。
func iteratorLazy(this Value, visit func(v Value, i int) (stop bool, result Value, errVal Value)) (Value, Value) {
	d, errVal := newIteratorDriver(this)
	if errVal != nil {
		return nil, errVal
	}
	for i := 0; ; i++ {
		v, done, err := d.step()
		if err != nil {
			// 规范: IteratorStepValue / 回调的 abrupt 直接向上传播,
			// **不** IteratorClose (underlying-iterator-not-closed-when-step-throws
			// 族); 协议违规同样不关闭。
			return nil, err
		}
		if done {
			return nil, nil
		}
		stop, result, errVal := visit(v, i)
		if errVal != nil {
			// 回调抛错: IteratorClose 后传播原错误 —— 关闭期间 return()
			// 自身抛错被丢弃, 原始异常胜出
			// (predicate-throws-then-closing-iterator-also-throws 族)。
			CloseIterator(this)
			return nil, errVal
		}
		if stop {
			if ev := CloseIterator(this); ev != nil {
				return nil, ev
			}
			return result, nil
		}
	}
}

// iteratorCollect eager 驱动整条迭代: fn 返回非 nil 即短路 (携带结果),
// 任何 abrupt 完成先 IteratorClose 再传播错误。返回 (短路值或 nil, 错误值)。
func iteratorCollect(this Value, api string, fn func(v Value, i int) Value) (Value, Value) {
	list, errVal := iteratorCollectList(this, api, true)
	if errVal != nil {
		return nil, errVal
	}
	for i, v := range list {
		if r := fn(v, i); r != nil {
			return r, nil
		}
	}
	return nil, nil
}

// iteratorCollectList eager 收集全部迭代值。closeOnErr 控制协议违规/
// 回调异常等 abrupt 完成时是否 IteratorClose —— 规范中 join 的算法不包
// IteratorClose (does-not-close-on-iterator-protocol-violation), 其余
// eager helper (toArray/forEach/some/every/find/reduce) 都要先关闭再传播。
func iteratorCollectList(this Value, api string, closeOnErr bool) ([]Value, Value) {
	d, errVal := newIteratorDriver(this)
	if errVal != nil {
		return nil, errVal
	}
	var out []Value
	for {
		v, done, err := d.step()
		if err != nil {
			if closeOnErr && !isNextProtocolViolation(err) {
				CloseIterator(this)
			}
			return nil, err
		}
		if done {
			return out, nil
		}
		out = append(out, v)
	}
}

// iteratorToNumber 实现 helper 数值参数的 ToNumber (回调桥错误传播,
// Symbol 抛 TypeError)。
func iteratorToNumber(v Value) (float64, Value) {
	f, err := toF64E(v)
	if err != nil {
		return 0, err
	}
	return f, nil
}

// sameValueZero 判定 SameValueZero (includes 用): 数值含 ±0 相等与
// NaN 相等, BigInt 按值, 其余按引用同一性。
func sameValueZero(a, b Value) bool {
	if a == b {
		return true
	}
	an, aok := a.(*Number)
	bn, bok := b.(*Number)
	if aok && bok {
		return an.Value == bn.Value || (math.IsNaN(an.Value) && math.IsNaN(bn.Value))
	}
	ab, aok := a.(*BigInt)
	bb, bok := b.(*BigInt)
	if aok && bok {
		return ab.Value.Cmp(bb.Value) == 0
	}
	return false
}
