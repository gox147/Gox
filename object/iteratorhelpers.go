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
	if e, isErr := ret.(*Error); isErr {
		return e
	}
	if !found || !IsCallable(ret) {
		if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
			return ev
		}
		return nil
	}
	CallFunction(ret, iter)
	if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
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
	// GetIteratorDirect 前置校验 (this-non-object 族): this 非对象直接
	// TypeError, 不得先读 next (含原始值包装原型上的 getter 副作用)。
	if !IsObjectLike(this) {
		return nil, NewTypeError("Iterator method: receiver must be an Object")
	}
	nextFn, found := this.GetProperty("next")
	if e, isErr := nextFn.(*Error); isErr {
		return nil, e
	}
	if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
		return nil, ev
	}
	if !found || !IsCallable(nextFn) {
		return nil, NewTypeError("Iterator method: receiver must have a callable `next` method")
	}
	return &iteratorDriver{recv: this, nextFn: nextFn}, nil
}

// step 推进一步: 返回 (value, done, errVal)。
func (d *iteratorDriver) step() (Value, bool, Value) {
	r := CallFunction(d.nextFn, d.recv)
	if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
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
		if e, isErr := dv.(*Error); isErr {
			return UndefinedSingleton, true, e
		}
		if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
			return UndefinedSingleton, true, ev
		}
		if dv != nil && dv.IsTruthy() {
			done = true
		}
	} else if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
		return UndefinedSingleton, true, ev
	}
	var v Value = UndefinedSingleton
	// 规范 IteratorStepValue: done 为真时**不读** value ( throwing value
	// getter 在 done=true 的结果对象上不得触发
	// next-method-returns-throwing-value-done 族)。
	if !done {
		if vv, found := obj.GetProperty("value"); found {
			if e, isErr := vv.(*Error); isErr {
				return UndefinedSingleton, true, e
			}
			if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
				return UndefinedSingleton, true, ev
			}
			if vv != nil {
				v = vv
			}
		} else if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
			return UndefinedSingleton, true, ev
		}
	}
	return v, done, nil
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
			var innerNext func() (Value, bool)
			var inner Value
			closeOuter := func(errVal Value) Value {
				if ev := CloseIterator(this); ev != nil {
					return ev
				}
				return errVal
			}
			var it *JSIterator
			it = &JSIterator{Name: "Iterator " + name, NextFn: func() (Value, bool) {
				for {
					// completed-after-abrupt-completion: 终态后不再步进底层。
					if it.exhausted {
						return UndefinedSingleton, true
					}
					if inner != nil {
						v, done := innerNext()
						if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
							it.PendingErr = closeOuter(ev)
							return UndefinedSingleton, true
						}
						if !done {
							return v, false
						}
						inner, innerNext = nil, nil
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
						if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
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
						if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
							it.PendingErr = closeOuter(ev)
							return UndefinedSingleton, true
						}
						i++
						if keep != nil && keep.IsTruthy() {
							return v, false
						}
					case "flatMap":
						r := CallFunction(fn, UndefinedSingleton, v)
						if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
							it.PendingErr = closeOuter(ev)
							return UndefinedSingleton, true
						}
						nx, ok := Iterate(r)
						if !ok {
							// GetIterator 回退: mapper 结果自带 next 方法时按
							// 迭代器协议直接驱动 (return-is-forwarded-to-mapper-result)。
							nx2, ok2 := IteratorNextFrom(r)
							if !ok2 {
								it.exhausted = true
								it.PendingErr = closeOuter(NewTypeError("Iterator.prototype.flatMap: callback must return an iterable"))
								return UndefinedSingleton, true
							}
							nx = nx2
						}
						inner, innerNext = r, nx
					}
				}
			}}
			// flatMap 的 return 语义: 先关闭当前 inner (mapper 结果迭代器),
			// 再关闭底层 —— 两层都要转发 (return-is-forwarded-to-mapper-result
			// 与 return-is-forwarded-to-underlying-iterator 两族)。
			it.ReturnHook = func() {
				CloseIterator(this)
				if inner != nil {
					CloseIterator(inner)
				}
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
			limit := num
			if math.IsNaN(limit) {
				CloseIterator(this)
				return NewRangeError("Iterator.prototype.%s: limit must be an integer >= 0, got NaN", name)
			}
			if math.IsInf(limit, 1) {
				limit = math.MaxFloat64
			} else {
				if limit > 1<<53 || limit != math.Trunc(limit) {
					CloseIterator(this)
					return NewRangeError("Iterator.prototype.%s: limit must be an integer >= 0, got %v", name, num)
				}
				if limit < 0 {
					CloseIterator(this)
					return NewRangeError("Iterator.prototype.%s: limit must be an integer >= 0, got %v", name, num)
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
			it = &JSIterator{Name: "Iterator " + name, NextFn: func() (Value, bool) {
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
				// drop
				for count < limit {
					count++
					_, done, err := d.step()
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
			it.ReturnHook = func() { CloseIterator(this) }
			return it
		})

	case "chunks", "windows":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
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
			it = &JSIterator{Name: "Iterator " + name, NextFn: func() (Value, bool) {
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
			it.ReturnHook = func() { CloseIterator(this) }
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
			fn := argOr(args, 0)
			if !IsCallable(fn) {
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
			found, errVal := iteratorLazy(this, func(v Value, i int) (bool, Value, Value) {
				if sameValueZero(v, search) {
					return true, TrueSingleton, nil // 短路: 先 close 再返回 true
				}
				return false, nil, nil
			})
			if errVal != nil {
				return errVal
			}
			return NewBoolean(found == TrueSingleton)
		})

	case "join":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
			sep := ","
			if len(args) > 0 && args[0] != UndefinedSingleton {
				sep = ToString(args[0])
			}
			parts, errVal := iteratorCollectList(this, name, false)
			if errVal != nil {
				return errVal
			}
			out := make([]byte, 0, 32)
			for i, p := range parts {
				if i > 0 {
					out = append(out, sep...)
				}
				out = append(out, ToString(p)...)
			}
			return NewString(string(out))
		})

	case "reduce":
		m = NewBuiltinMethod(name, func(this Value, args ...Value) Value {
			fn := argOr(args, 0)
			if !IsCallable(fn) {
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
				if ev := TakeCallbackErrorValue(); ev != UndefinedSingleton {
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
			// 回调抛错: IteratorClose 后传播 (predicate-throws 族,
			// returnCalls 必须 == 1)。
			if ev := CloseIterator(this); ev != nil {
				return nil, ev
			}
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
