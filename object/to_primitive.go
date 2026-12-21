package object

// IsPrimitiveValue 报告值是否为规范意义的原始值 (六大类型: Undefined /
// Null / Boolean / Number / String / BigInt / Symbol)。Gox 把 Array / Date /
// RegExp / Function / Map 等建成独立 Go 类型, "不是 *Object" 不等于"是原语"。
func IsPrimitiveValue(v Value) bool {
	if v == nil {
		return true
	}
	switch v.(type) {
	case *String, *Number, *Boolean, *BigInt, *Symbol, *Null, *Undefined:
		return true
	}
	return false
}

// ToPrimitive 实现 ECMAScript 的 ToPrimitive ( input [ , preferredType ] )。
//
// hint 取 "default" / "number" / "string" (其它值按 "default" 处理)。返回值:
//   - 成功: (原语值, nil)
//   - 失败 (钩子抛错 / 结果不是原语): (nil, 应抛出的值)
//
// 抛出的值经 TakeThrownValue 取得: 若用户抛出的是非 *Error 值, 会包一层
// 通用 *Error 并把原始值挂在 Original 上 (调用方传播时按既有约定还原)。
//
// 之前引擎没有通用 ToPrimitive: 各转换点 (vm.toNumber / addValues /
// stdlib toPrimitiveToString / globalToNumber ...) 各自 UnwrapPrimitive 或
// 只对部分类型走协议 —— 导致 Object(Symbol()) 这类包装对象在 @@toPrimitive
// 被删除 / 重定义时不会按 OrdinaryToPrimitive 顺序调用用户 valueOf/toString,
// 钩子异常也会被吞。统一收口到本函数 (持续攻坚 round40 根因簇)。
func ToPrimitive(v Value, hint string) (Value, Value) {
	if v == nil {
		return UndefinedSingleton, nil
	}
	if IsPrimitiveValue(v) {
		return v, nil
	}
	if hint != "number" && hint != "string" {
		hint = "default"
	}
	// 1. @@toPrimitive 优先 (GetMethod 语义: null / undefined 视为未定义,
	//    非可调用抛 TypeError, getter 抛错立即传播)。
	if sym := GetGlobalSymbol("Symbol.toPrimitive"); sym != nil {
		if desc, found := LookupSymbolPropertyDescriptorChain(v, sym); found {
			m := desc.Value
			if acc, isAcc := m.(*Accessor); isAcc {
				if acc.Getter != nil && IsCallable(acc.Getter) {
					m = CallFunction(acc.Getter, v)
					if ev := TakeThrownValue(); ev != UndefinedSingleton {
						return nil, ev
					}
				} else {
					m = UndefinedSingleton
				}
			}
			if m != nil && m != UndefinedSingleton && m != NullSingleton {
				if !IsCallable(m) {
					return nil, NewTypeError("Symbol.toPrimitive is not a function")
				}
				r := CallFunction(m, v, NewString(hint))
				if ev := TakeThrownValue(); ev != UndefinedSingleton {
					return nil, ev
				}
				if r == nil || !IsPrimitiveValue(r) {
					return nil, NewTypeError("Cannot convert object to primitive value")
				}
				return r, nil
			}
		}
	}
	// 2. OrdinaryToPrimitive(O, hint)
	order := [2]string{"valueOf", "toString"}
	if hint == "string" {
		order = [2]string{"toString", "valueOf"}
	}
	for _, name := range order {
		fn, _ := v.GetProperty(name)
		if ev := TakeThrownValue(); ev != UndefinedSingleton {
			return nil, ev
		}
		if fn == nil || !IsCallable(fn) {
			continue
		}
		r := CallFunction(fn, v)
		if ev := TakeThrownValue(); ev != UndefinedSingleton {
			return nil, ev
		}
		if r != nil && IsPrimitiveValue(r) {
			return r, nil
		}
	}
	return nil, NewTypeError("Cannot convert object to primitive value")
}
