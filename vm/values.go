package vm

import (
	"math"
	"strconv"
	"strings"

	"github.com/14752222/Gox/object"
)

func (vm *VM) inOperator(obj, key object.Value) object.Value {
	k := propKey(key)

	// Proxy: 走 has trap。Symbol 键以原值传给 trap (T5 r8dXes)。
	if p, ok := obj.(*object.Proxy); ok {
		var found bool
		var err error
		if sym, isSym := key.(*object.Symbol); isSym {
			found, err = vm.proxyHasSymbol(p, sym)
		} else {
			found, err = vm.proxyHas(p, k)
		}
		if err != nil {
			// trap 内异常 / trap 不可调用的 TypeError 原样上抛
			// (此前吞成 false, trap-is-not-callable 族漏抛)。
			if te, ok2 := err.(*ThrowError); ok2 {
				return te.Value
			}
			if v := vm.throwJSErrorValue(err); v != nil {
				return v
			}
			return object.NewBoolean(false)
		}
		return object.NewBoolean(found)
	}

	// 普通对象: 沿原型链检查
	if obj == nil {
		return object.NewBoolean(false)
	}

	// Symbol 键必须走符号键槽 (SymbolProperties / SymbolPropertyStore):
	// 下方 propKey 会把 Symbol 变成 "Symbol(...)" 字符串去查 Properties,
	// 导致 `sym in obj` 恒为 false (defineProperty 符号键用例全灭)。
	if sym, isSym := key.(*object.Symbol); isSym {
		if o, ok := obj.(*object.Object); ok {
			for cur := o; cur != nil; {
				if cur.Namespace != nil {
					return object.NewBoolean(cur.HasOwnSymbolProperty(sym))
				}
				if _, own := cur.GetSymbolPropertyDescriptor(sym); own {
					return object.TrueSingleton
				}
				p := cur.Proto
				if p == nil {
					return object.FalseSingleton
				}
				if pp, isProxy := p.(*object.Proxy); isProxy {
					found, err := vm.proxyHasSymbol(pp, sym)
					if err != nil {
						if te, ok2 := err.(*ThrowError); ok2 {
							return te.Value
						}
						if v := vm.throwJSErrorValue(err); v != nil {
							return v
						}
						return object.NewBoolean(false)
					}
					return object.NewBoolean(found)
				}
				if po, isObj := p.(*object.Object); isObj {
					cur = po
					continue
				}
				_, found := object.LookupSymbolPropertyDescriptorChain(p, sym)
				return object.NewBoolean(found)
			}
		}
		_, found := object.LookupSymbolPropertyDescriptorChain(obj, sym)
		return object.NewBoolean(found)
	}

	// 数组索引需检查是否真正存在: 越界索引与"洞"都不算属性存在 (GetProperty
	// 对越界/洞返回 Undefined+found=true, 用于 arr[i] 取 undefined, 但 in 语义
	// 要求 false)。洞是 Elements[idx]==nil —— sort 把多余槽位删成洞后,
	// `'7' in array` 必须随之返回 false (precise-* 族)。
	if arr, ok := obj.(*object.Array); ok {
		if idx, err := strconv.Atoi(k); err == nil {
			if idx < 0 || idx >= len(arr.Elements) || arr.Elements[idx] == nil {
				// 洞/越界: 自有属性不成立, 但原型链上可能有同名索引
				// (Array.prototype[1] = 1 时 `1 in [,,]` 应为 true)。
				if p := arr.GetProto(); p != nil {
					return object.NewBoolean(object.HasPropertyOf(p, k))
				}
				return object.FalseSingleton
			}
			return object.TrueSingleton
		}
	}

	// TypedArray: [[HasProperty]] (10.7.8.2) —— 规范数值索引按 IsValidInteger
	// Index 裁决 (越界/-0/非整数 → false, 不得穿透原型链), 其余键走 Ordinary
	// 自有 + 原型链。此前掉进 GetProperty, 越界数字键恒 true。
	if ta, ok := obj.(*object.TypedArray); ok {
		return object.NewBoolean(ta.HasProperty(k))
	}

	// 规范 OrdinaryHasProperty: 先查自有属性 (不调 getter), 未命中沿原型链
	// 逐层调 [[HasProperty]] —— 原型链上的 Proxy 必须走其 has trap, 而不是
	// 用 Get 的结果判定 ("foo" in Object.create(proxy) 族,
	// trap-is-null-target-is-proxy / has-parent-hasproperty, T5 r8dXes)。
	if o, ok := obj.(*object.Object); ok {
		for cur := o; cur != nil; {
			// 模块命名空间 exotic 对象: [[HasProperty]] 不看 Properties 槽,
			// 而是按导出的绑定名 (含未初始化, 仍算存在) 裁决; Symbol 键只有
			// @@toStringTag。
			if cur.Namespace != nil {
				if sym, isSym := key.(*object.Symbol); isSym {
					return object.NewBoolean(cur.HasOwnSymbolProperty(sym))
				}
				_, found, _ := cur.Namespace.NamespaceLookup(k)
				return object.NewBoolean(found)
			}
			if _, own := cur.Properties[k]; own {
				return object.TrueSingleton
			}
			p := cur.Proto
			if p == nil {
				return object.FalseSingleton
			}
			if pp, isProxy := p.(*object.Proxy); isProxy {
				found, err := vm.proxyHas(pp, k)
				if err != nil {
					if te, ok2 := err.(*ThrowError); ok2 {
						return te.Value
					}
					if v := vm.throwJSErrorValue(err); v != nil {
						return v
					}
					return object.NewBoolean(false)
				}
				return object.NewBoolean(found)
			}
			if po, isObj := p.(*object.Object); isObj {
				cur = po
				continue
			}
			// 其它内建原型 (TypedArray/Date/Map...): GetProperty 兜底。
			_, found := p.GetProperty(k)
			return object.NewBoolean(found)
		}
	}

	_, found := obj.GetProperty(k)
	return object.NewBoolean(found)
}

// currentFrameIsStrict 报告当前执行帧是否处于严格模式 (函数帧按闭包印章;
// 主帧 script 恒非严格)。供 delete/赋值的严格失败 TypeError 判据使用。
func (vm *VM) currentFrameIsStrict() bool {
	frame := vm.currentFrame()
	if frame == nil {
		return false
	}
	if frame.Closure == nil {
		// 主帧 (script/module 顶层): 无 Closure, 严格性由编译期 MainStrict 盖章。
		return vm.mainStrict
	}
	if frame.Closure.Fn == nil {
		return false
	}
	return frame.Closure.Fn.IsStrict
}

// isPrimitiveBaseForSet 报告 obj 是否是原始值基 (String/Number/Boolean/
// Symbol/BigInt)。对原始值的属性赋值只作用于临时 ToObject 包装, 规范
// [[Set]] 恒 false ⇒ 严格模式抛 TypeError (see setIndex / OP_SET_PROP
// 的严格检查)。null/undefined 另有 unconditional TypeError 路径。
func isPrimitiveBaseForSet(v object.Value) bool {
	switch v.(type) {
	case *object.String, *object.Number, *object.Boolean, *object.Symbol, *object.BigInt:
		return true
	}
	return false
}

// instanceOf 实现 `obj instanceof Constructor` 语义。
// 通过原型链检查: Constructor.prototype 是否出现在 obj 的原型链上。
// 该运行时未实现标准内置构造器的统一原型模型, 因此做了实用化处理:
// 对通过 new 构造的对象 (其 Proto 被设为构造器原型) 沿链查找; 对
// 已知的内置类型 (Array/Map/Set/RegExp/Promise/Error 等) 做类型名匹配。

func (vm *VM) instanceOf(left, right object.Value) (object.Value, error) {
	// 规范 13.10.2 InstanceofOperator:
	//   1. If Type(C) is not Object, throw TypeError.
	//   2. Let instOfHandler be ? GetMethod(C, @@hasInstance).
	//   3. If instOfHandler is not undefined, return ToBoolean(Call(instOfHandler, C, «O»)).
	//   4. If IsCallable(C) is false, throw TypeError.
	//   5. If C is a bound function, recurse with [[BoundTargetFunction]].
	//   6. Return ? OrdinaryHasInstance(C, O).
	if !object.IsObjectValue(right) {
		return nil, &ThrowError{Value: object.NewErrorWithName("TypeError",
			"Right-hand side of 'instanceof' is not an object")}
	}
	sym := object.GetGlobalSymbol("Symbol.hasInstance")
	handler, err := vm.getSymbolMethod(right, sym)
	if err != nil {
		return nil, err
	}
	if handler != nil {
		res := object.CallFunction(handler, right, left)
		if cerr := vm.checkCallbackErr(); cerr != nil {
			return nil, cerr
		}
		return object.NewBoolean(res != nil && res.IsTruthy()), nil
	}
	if !object.IsCallable(right) {
		return nil, &ThrowError{Value: object.NewErrorWithName("TypeError",
			"Right-hand side of 'instanceof' is not callable")}
	}
	// 绑定函数: 规范步骤 5 递归到 [[BoundTargetFunction]]。
	if b, ok := right.(*object.BuiltinFunction); ok && b.BoundTarget != nil {
		return vm.instanceOf(left, b.BoundTarget)
	}
	// OrdinaryHasInstance 第 3 步: 左值不是对象 ⇒ false, 且不读 prototype。
	if !object.IsObjectLike(left) {
		return object.NewBoolean(false), nil
	}
	ctorProto, err := vm.getPropertyValue(right, "prototype")
	if err != nil {
		return nil, err
	}
	// 规范 OrdinaryHasInstance 步骤 6: P 非 Object ⇒ TypeError。
	if !object.IsObjectValue(ctorProto) {
		return nil, &ThrowError{Value: object.NewErrorWithName("TypeError",
			"Function has non-object prototype in instanceof check")}
	}
	// 沿 left 的原型链查找 ctorProto
	{
		cur := left
		for i := 0; i < 64 && cur != nil; i++ {
			if cur == ctorProto {
				return object.NewBoolean(true), nil
			}
			cur = protoOf(cur)
		}
	}
	// 模块命名空间 exotic 对象原型恒为 null, 不走内置类型名兜底匹配
	if lo, ok := left.(*object.Object); ok && lo.Namespace != nil {
		return object.NewBoolean(false), nil
	}
	// 内置类型匹配兜底 (与 ordinaryHasInstance 同源)
	return object.NewBoolean(matchBuiltinType(left, right)), nil
}

// getPropertyValue 泛化属性读: 任意实现 GetProperty 的值; getter 抛错经
// 回调桥转为 VM 错误返回。
func (vm *VM) getPropertyValue(v object.Value, name string) (object.Value, error) {
	g, ok := v.(interface {
		GetProperty(string) (object.Value, bool)
	})
	if !ok {
		return nil, nil
	}
	val, found := g.GetProperty(name)
	if err := vm.checkCallbackErr(); err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return val, nil
}

// getSymbolMethod 实现 GetMethod(v, @@sym): 读符号属性 (支持数据属性与访问器),
// undefined/null → (nil, nil) 表示缺省; 非可调用 → TypeError。
func (vm *VM) getSymbolMethod(v object.Value, sym *object.Symbol) (object.Value, error) {
	if sym == nil {
		return nil, nil
	}
	desc, found := object.LookupSymbolPropertyDescriptorChain(v, sym)
	if !found || desc.Deleted {
		return nil, nil
	}
	var val object.Value
	if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
		if acc.Getter == nil || !object.IsCallable(acc.Getter) {
			return nil, nil
		}
		val = object.CallFunction(acc.Getter, v)
		if err := vm.checkCallbackErr(); err != nil {
			return nil, err
		}
	} else {
		val = desc.Value
	}
	if val == nil || val == object.UndefinedSingleton || val == object.NullSingleton {
		return nil, nil
	}
	if !object.IsCallable(val) {
		return nil, &ThrowError{Value: object.NewErrorWithName("TypeError",
			sym.Inspect()+" is not a function")}
	}
	return val, nil
}

// protoOf 返回值的原型对象 (沿对象模型的原型字段)。
// protoOf 是 object.ProtoOf 的薄包装 —— 原型链遍历的事实来源只有一处
// (见 object/proto.go 的说明): @@hasInstance 与 instanceof 必须给出同样的
// 结论, 两边各写一份类型穷举迟早分叉。

func protoOf(v object.Value) object.Value {
	return object.ProtoOf(v)
}

// matchBuiltinType / builtinName 是 object.MatchBuiltinType / object.BuiltinName
// 的薄包装 —— instanceof 与 %Function.prototype%[@@hasInstance] 必须给出同样的
// 结论, 两份匹配表迟早分叉。

func matchBuiltinType(left, right object.Value) bool {
	return object.MatchBuiltinType(left, right)
}

func builtinName(v object.Value) string { return object.BuiltinName(v) }

// describeCallee 生成错误信息中对"被当作函数调用的值"的简短描述。
//
// 直接用 Inspect 会把整个内建对象 (含 prototype 上的几十个方法) 塞进错误信息，
// 例如 `Array(3)` 未定义时会打印几千字符。这里对超长描述做截断，
// 并优先使用构造器/函数的名字。
// invokeWithThis 以 thisVal 为 this 调用 fn, args 为实参。
//
// OP_CALL_METHOD 与 OP_CALL_METHOD_SPREAD 共用: 两者只差实参来源 (栈上定长 vs
// 数组), 调用语义完全一致。返回值遵守 VM 的统一约定 ——
//   - nil: 调用已完成 (结果已压栈), 或异常已被 catch/finally 接住, 调用方继续;
//   - 非 nil: 异常继续向外传播, 调用方 return。

func propKey(v object.Value) string {
	switch k := v.(type) {
	case *object.String:
		return k.Value
	case *object.Number:
		return k.Inspect()
	case *object.Symbol:
		return k.Inspect()
	}
	return v.Inspect()
}

func isCallable(v object.Value) bool {
	if object.IsCallable(v) {
		return true
	}
	if p, ok := v.(*object.Proxy); ok {
		return isCallable(p.Target)
	}
	return false
}

// handleThrow 处理异常抛出。
// 检查 tryStack 中是否有匹配的 catch/finally 处理器。
// 如果找到: 设置 PC 和栈，返回 true。
// 如果未找到: 返回 false (异常将传播到上层)。
// handleThrow 包装异常处理器搜索: 进入搜索前记录抛出点 PC (T05 源码帧)。
// 若最终无处理器匹配 (返回 false), 该 PC 就是出错指令位置; 若有 catch/
// finally 匹配, PC 会被改写、异常不算未捕获, 记录值作废 (下次抛出覆盖)。

const maxStringLength = 1 << 30

// concatStrings 带上限的字符串拼接。超限时返回 RangeError (Invalid string
// length)，与 String.prototype.repeat/padStart 的既有行为一致。

func concatStrings(a, b string) (string, error) {
	if len(a)+len(b) > maxStringLength {
		return "", &jsThrow{Name: "RangeError", Message: "Invalid string length"}
	}
	return a + b, nil
}

// unwrapPrimitiveObject 拆开 Object(primitive) 包装对象 (ToPrimitive 的
// 原语捷径: 包装对象的 @@toPrimitive/valueOf 默认返回内部原语 —— Boolean/
// Number/String/BigInt/Symbol 包装都如此)。算术/比较的 ToNumeric 与
// BigInt 混合运算判定必须先看到内部原语, 否则 Object(1n) + 1 会被当成
// 普通对象走到 toNumber→NaN 而漏掉 TypeError。
func unwrapPrimitiveObject(v object.Value) object.Value {
	if w, ok := v.(*object.PrimitiveObject); ok && w.Primitive != nil {
		return w.Primitive
	}
	return v
}

func (vm *VM) addValues(a, b object.Value) (object.Value, error) {
	// T3-4 热点优化六: 数字+数字快路径。热循环 (fib28 的 add/递归求和) 两个
	// 操作数恒为 *Number，直接 double 相加返回，跳过下方 String×2 / Array /
	// BigInt×2 的类型断言链与 toNumber 的类型分派 (pprof: toNumber + 断言链
	// 合计 ~6% CPU)。Number+Number 的结果与走下方通用路径逐位一致
	// (toNumber(*Number) 就是取 .Value)，无语义差。
	// 快路径必须在 unwrapPrimitiveObject 之前: 包装对象不是 *Number 不会
	// 命中, 裸 Number 不需为两次解包断言付代价 (fib28 A/B 实测 ~3%)。
	if an, ok := a.(*object.Number); ok {
		if bn, ok := b.(*object.Number); ok {
			return object.NewNumber(an.Value + bn.Value), nil
		}
	}
	// 规范 13.15.3: lprim = ? ToPrimitive(lval), rprim = ? ToPrimitive(rval)
	// (hint default)。对象 (含 Object(Symbol()) 等包装) 走完整协议:
	// @@toPrimitive → valueOf → toString, 钩子抛错立即传播。
	if !object.IsPrimitiveValue(a) {
		p, err := vm.toPrimitiveE(a, "default")
		if err != nil {
			return nil, err
		}
		a = p
	}
	if !object.IsPrimitiveValue(b) {
		p, err := vm.toPrimitiveE(b, "default")
		if err != nil {
			return nil, err
		}
		b = p
	}
	// 字符串拼接: 规范 13.15.3 要求 ToString(另一操作数) 抛错时传播
	// (特别是 Symbol 不能隐式转字符串)。用 ToStringErr 保留抛出原值。
	if aStr, ok := a.(*object.String); ok {
		bs, thrown := object.ToStringErr(b)
		if thrown != nil {
			return nil, &ThrowError{Value: thrown}
		}
		s, err := concatStrings(aStr.Value, bs)
		if err != nil {
			return nil, err
		}
		return object.NewString(s), nil
	}
	if bStr, ok := b.(*object.String); ok {
		as, thrown := object.ToStringErr(a)
		if thrown != nil {
			return nil, &ThrowError{Value: thrown}
		}
		s, err := concatStrings(as, bStr.Value)
		if err != nil {
			return nil, err
		}
		return object.NewString(s), nil
	}
	// BigInt 加法。
	// 字符串拼接已在上面处理 (BigInt 与 String 相加时走 ToString 得到 "1")，
	// 因此这里只需区分 BigInt+BigInt 与 BigInt+非 BigInt 两种情况。
	aBig, aIsBig := a.(*object.BigInt)
	bBig, bIsBig := b.(*object.BigInt)
	if aIsBig || bIsBig {
		if aIsBig && bIsBig {
			return aBig.Add(bBig), nil
		}
		return nil, errMixBigInt
	}

	// 数字加法 (Symbol 抛 TypeError)
	aNum, err := vm.toNumberChecked(a)
	if err != nil {
		return nil, err
	}
	bNum, err := vm.toNumberChecked(b)
	if err != nil {
		return nil, err
	}
	return object.NewNumber(aNum + bNum), nil
}

// getIndex 实现索引访问 obj[index]。

func (vm *VM) getIndex(obj, index object.Value) object.Value {
	// 键归一 (ToPropertyKey): 编译器对「键只用一次」的场合 (简单赋值 /
	// for-of 目标 / 解构目标) 不再提前发 OP_TO_PROPERTY_KEY, 由这里补 ——
	// 这样 ToPropertyKey 落在右值求值之后, 求值顺序合规。对已被
	// OP_TO_PROPERTY_KEY 转过一次的键是幂等的 (原语原样返回), 不会二次
	// 触发用户 toString。对象键转换会调用户代码, 故需消费回调桥异常。
	index = vm.normalizeIndexKey(index)

	// Symbol 键**统一通道** —— 提到类型 switch 之前。
	//
	// 此前按类型穷举: *Array / *TypedArray / *Object / 函数类各写一份
	// `if sym, ok := index.(*object.Symbol); ok { return getSymbolIndexedValue }`,
	// 漏一个类型就静默回落 default 分支 (把 Symbol 转成字符串去查自有属性),
	// 恒得 undefined。*object.String 正是漏掉的那个: 即便
	// %String.prototype%[@@iterator] 已装配, `"abc"[Symbol.iterator]` 还是
	// undefined; *Map / *Set 同理。
	//
	// Symbol 键读取的语义与对象类型无关 (自身 + 原型链 + 访问器展开), 没理由
	// 按类型各写一遍。收口到这里, 新增对象类型不必再记得补分支。
	if sym, ok := index.(*object.Symbol); ok {
		return vm.getSymbolIndexedValue(obj, sym)
	}

	switch o := obj.(type) {
	case *object.Array:
		// 已通过 Object.defineProperty 定义过描述符 (索引访问器 / 不可写)
		// 的数组, 索引读必须走描述符通道 (GetProperty 调 getter), 与自有
		// 属性接口保持一致。PropDescs 为空 (绝大多数数组) 时走下方的快速
		// 路径, 行为与此前完全一致。
		if len(o.PropDescs) > 0 {
			val, found := o.GetProperty(toJSString(index))
			if !found || val == nil {
				return object.UndefinedSingleton
			}
			return val
		}
		if n, ok := index.(*object.Number); ok {
			// 数字索引快速路径 (读): 仅规范整数索引且落在 Elements 密实区。
			// 其余 (越界 / 非整数 1.5 / >= 2^32-1) 按规范字符串键查普通属性
			// (x[4294967296] === x["4294967296"], property-cast-number 族)。
			iv := n.Value
			if iv >= 0 && iv < object.MaxDenseArrayElements && iv == math.Trunc(iv) {
				idx := int(iv)
				// 洞 (Elements[idx]==nil) 不能在这里返回 undefined: 规范上
				// 洞是"缺失的自有属性", 必须继续沿原型链查找
				// (Array.prototype[1]=1; x=[0]; x.length=2; x[1] === 1 ——
				// shift/unshift A4 族)。落到下方 GetProperty 走完整查找。
				if idx < len(o.Elements) && o.Elements[idx] != nil {
					return o.Elements[idx]
				}
			}
			if v, found := o.GetProperty(object.NumberToString(iv)); found && v != nil {
				return v
			}
			return object.UndefinedSingleton
		}
		// 字符串索引
		if s, ok := index.(*object.String); ok {
			val, found := o.GetProperty(s.Value)
			if !found || val == nil {
				return object.UndefinedSingleton
			}
			return val
		}
		return object.UndefinedSingleton

	case *object.String:
		if n, ok := index.(*object.Number); ok {
			idx := int(n.Value)
			if idx >= 0 && idx < len(o.Value) {
				return object.NewString(string(o.Value[idx]))
			}
			return object.UndefinedSingleton
		}
		// 字符串键: "0"/"1" 这类索引先按码元取字符, 其余 (length /
		// 原型方法, 如 s["length"] === 5) 走属性查找 —— 必须与 s.length
		// 同口径, 否则 `let {length} = str` 解构拿到 undefined。
		if s, ok := index.(*object.String); ok {
			if idx, err := strconv.Atoi(s.Value); err == nil && idx >= 0 {
				if idx < len(o.Value) {
					return object.NewString(string(o.Value[idx]))
				}
				return object.UndefinedSingleton
			}
			if val, found := o.GetProperty(s.Value); found {
				return val
			}
			return object.UndefinedSingleton
		}
		return object.UndefinedSingleton

	case *object.TypedArray:
		// Number 键: CanonicalNumericIndexString(number) 即其自身。按
		// IsValidIntegerIndex 裁决 → 元素或 undefined, **不**回落原型链
		// ([[Get]] 10.7.8.4)。此前 int(n.Value) 直接截断, x[1.5] 会错读
		// 元素 1、x[-0] 错读元素 0。
		if n, ok := index.(*object.Number); ok {
			if o.IsValidIntegerIndex(n.Value) {
				return o.GetElement(int(n.Value))
			}
			return object.UndefinedSingleton
		}
		if s, ok := index.(*object.String); ok {
			val, found := o.GetProperty(s.Value)
			if !found || val == nil {
				return object.UndefinedSingleton
			}
			return val
		}
		return object.UndefinedSingleton

	case object.RxIndexed:
		if n, ok := index.(*object.Number); ok {
			return o.GetIndexedElement(int(n.Value))
		}
		if s, ok := index.(*object.String); ok {
			val, found := o.(object.Value).GetProperty(s.Value)
			if !found || val == nil {
				return object.UndefinedSingleton
			}
			return val
		}
		return object.UndefinedSingleton

	case *object.PrimitiveObject:
		// 包装对象: 先查 String 包装的 length/索引字符, 再走普通对象语义
		if sym, ok := index.(*object.Symbol); ok {
			if desc, found := object.LookupSymbolPropertyDescriptorChain(o, sym); found {
				if desc.Value != nil {
					return desc.Value
				}
			}
			return object.UndefinedSingleton
		}
		val, found := o.GetProperty(toJSString(index))
		if !found {
			return object.UndefinedSingleton
		}
		return val
	case *object.Object:
		if s, ok := index.(*object.String); ok {
			val, found := o.GetProperty(s.Value)
			if !found {
				return object.UndefinedSingleton
			}
			if terr := namespaceThrowError(val); terr != nil {
				object.SetCallbackError(terr)
				return object.UndefinedSingleton
			}
			return val
		}
		// Symbol 键: 检查自身及原型链上的 Symbol 属性。访问器 (getter)
		// 必须展开调用 (this = 原接收者 o) —— 如 `get [Symbol.iterator](){}`。
		// getter 抛错经回调桥记录, 由 GET_INDEX 之后的 checkCallbackErr 消费。
		if sym, ok := index.(*object.Symbol); ok {
			if desc, found := object.LookupSymbolPropertyDescriptor(o, sym); found {
				if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
					if acc.Getter != nil && object.IsCallable(acc.Getter) {
						v := object.CallFunction(acc.Getter, o)
						if v == nil {
							v = object.UndefinedSingleton
						}
						return v
					}
					return object.UndefinedSingleton
				}
				if desc.Value == nil {
					return object.UndefinedSingleton
				}
				return desc.Value
			}
			return object.UndefinedSingleton
		}
		// 数字等其他键型按 ToPropertyKey 语义转字符串 (o[2] === o["2"])
		name := toJSString(index)
		if !protoChainHasProxy(o) {
			val, found := o.GetProperty(name)
			if !found {
				return object.UndefinedSingleton
			}
			if terr := namespaceThrowError(val); terr != nil {
				object.SetCallbackError(terr)
				return object.UndefinedSingleton
			}
			return val
		}
		// 原型链上有 Proxy: [[Get]] 经其 get trap 分发 (receiver = o)
		v, found, gerr := vm.getPropProtoAware(o, name)
		if gerr != nil {
			object.SetCallbackError(gerr)
			return object.UndefinedSingleton
		}
		if !found {
			return object.UndefinedSingleton
		}
		return v

	case *object.Closure, *object.BuiltinFunction, *object.BuiltinMethod:
		// 函数对象: 数字等键型按 ToPropertyKey 转字符串 (f[1] === f["1"])。
		// (Symbol 键已在上方统一通道处理。)
		if s, ok := index.(*object.String); ok {
			val, found := o.GetProperty(s.Value)
			if !found {
				return object.UndefinedSingleton
			}
			return val
		}
		val, found := o.GetProperty(toJSString(index))
		if !found {
			return object.UndefinedSingleton
		}
		return val

	default:
		// 其余类型 (GlobalObject / Map / Set / Closure / Error / RegExp / Promise ...)
		// 的字符串键读取统一走 Value 接口 —— 与 setIndex 的 default 兜底分支对称。
		//
		// 必须守住的不变量: obj["k"] 恒等于 obj.k (二者只是同一属性访问的两种写法)。
		// 修复前这些类型会直接落到本函数末尾返回 undefined, 于是:
		//   globalThis.z      -> 42          globalThis["z"]     -> undefined  (错)
		//   map.size          -> 1           map["size"]         -> undefined  (错)
		// 更要命的是 ++ / -- / += 作用在成员表达式上时, compileIncDec 走的是
		// GET_INDEX 路径 (见 compiler.compileMemberRef + OP_DUP2/OP_GET_INDEX),
		// 所以 `globalThis.n++` 读到 undefined, ToNumber 后算出 NaN —— 而完全同形的
		// `obj.n++` (普通对象) 一切正常, 极难排查。
		if s, ok := index.(*object.String); ok {
			val, found := obj.GetProperty(s.Value)
			if !found {
				return object.UndefinedSingleton
			}
			return val
		}
		// Symbol 键: 实现了 GetSymbolProperty 的类型 (如 AsyncGenerator 的
		// [Symbol.asyncIterator]) 在此响应; 其余维持原有行为返回 undefined。
		if sym, ok := index.(*object.Symbol); ok {
			if sp, ok := obj.(interface {
				GetSymbolProperty(*object.Symbol) (object.Value, bool)
			}); ok {
				if val, found := sp.GetSymbolProperty(sym); found {
					return val
				}
			}
			return object.UndefinedSingleton
		}
		// 数字等键型按 ToPropertyKey 语义转字符串 (o[2] === o["2"])
		val, found := obj.GetProperty(toJSString(index))
		if !found {
			return object.UndefinedSingleton
		}
		return val
	}
}

// getSymbolIndexedValue 读取数组/类型化数组的 Symbol 键属性值 (自身 + 原型链)。
// 访问器 (getter) 展开调用 (this = 原接收者) —— getter 抛错经 object 回调桥
// 记录, 由调用点 (OP_GET_INDEX) 之后的 checkCallbackErr 消费。

func (vm *VM) getSymbolIndexedValue(receiver object.Value, sym *object.Symbol) object.Value {
	// Proxy 接收者: SymbolProperties 不在代理上, 必须经 get trap 转发
	// (键以 Symbol.Inspect() 字符串视图传入, 与字符串键通道一致)。
	if p, ok := receiver.(*object.Proxy); ok {
		v, err := vm.proxyGetSymbol(p, sym, receiver)
		if err != nil {
			// 经由 getIndex 的调用点随后会 checkCallbackErr 重抛。
			object.SetCallbackError(err)
			return object.UndefinedSingleton
		}
		return v
	}
	desc, found := object.LookupSymbolPropertyDescriptorChain(receiver, sym)
	if !found {
		return object.UndefinedSingleton
	}
	if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
		if acc.Getter != nil && object.IsCallable(acc.Getter) {
			v := object.CallFunction(acc.Getter, receiver)
			if v == nil {
				v = object.UndefinedSingleton
			}
			return v
		}
		return object.UndefinedSingleton
	}
	if desc.Value == nil {
		return object.UndefinedSingleton
	}
	return desc.Value
}

// markAssignmentEnumerable 把函数对象上刚被"赋值/定义"的自有属性转成可枚举
// (规范: 普通赋值与 class 静态字段的 [[Enumerable]] 为 true)。函数类的
// SetProperty 默认按内建语义置为不可枚举, 由这里按运行时上下文显式转正。
//
// 例外: 在 class 静态初始化帧 (__static_init__) 中, 若被写的是"方法定义"
// 产出的函数 (IsMethod) —— class 静态方法/访问器在规范里不可枚举 —— 保持
// 不可枚举。class 静态字段 (普通值 / 非方法函数) 仍可枚举。

func (vm *VM) markAssignmentEnumerable(obj object.Value, name string, val object.Value, inStaticInit bool) {
	if inStaticInit {
		if c, ok := val.(*object.Closure); ok && c.Fn != nil && c.Fn.IsMethod {
			return // class 静态方法: 不可枚举
		}
		if _, ok := val.(*object.Accessor); ok {
			return // class 静态访问器: 不可枚举
		}
	}
	switch o := obj.(type) {
	case *object.Closure:
		o.MarkEnumerable(name)
	case *object.BuiltinFunction:
		o.MarkEnumerable(name)
	}
}

// inStaticInitFrame 报告当前帧是否是 class 静态初始化合成帧。

func (vm *VM) inStaticInitFrame(frame *Frame) bool {
	return frame.Closure != nil && frame.Closure.Fn != nil && frame.Closure.Fn.Name == "__static_init__"
}

// defineClosureAccessor 在函数对象 (class 构造器) 上定义静态访问器:
// 存入 Closure.Props 的 *object.Accessor, 由 Closure.Get/SetProperty 解释。
// obj 非 *object.Closure 时静默忽略 (与 SET_GETTER 对未知类型的行为一致)。

func (vm *VM) defineClosureAccessor(obj object.Value, propName string, fn object.Value, isGetter bool) {
	c, ok := obj.(*object.Closure)
	if !ok {
		return
	}
	var acc *object.Accessor
	if d, ok := c.OwnDescriptor(propName); ok {
		if a, isAcc := d.Value.(*object.Accessor); isAcc {
			acc = a
		}
	}
	if acc == nil {
		acc = &object.Accessor{}
		// 类静态访问器按规范是 DefinePropertyOrThrow 语义: 直接写自有描述符
		// (不可枚举/可配置), 不得走 SetProperty 触发继承的 setter (如
		// %Function.prototype% 上 caller/arguments 毒化访问器)。
		c.DefineOwn(propName, object.PropertyDescriptor{
			Value: acc, Writable: false, Enumerable: false, Configurable: true,
		})
	}
	if isGetter {
		acc.Getter = fn
	} else {
		acc.Setter = fn
	}
}

// resolveSymbolIterator 预解析实现了 [Symbol.iterator] 的普通对象:
// 在 VM 层调用该方法并适配返回值。返回 (迭代器, true, nil) 表示已解析;
// (nil, false, nil) 表示没有该方法 (交回 GetIterable 的具体类型分发)。
// 生成器方法的返回值是 *object.Generator, 只有 VM 能驱动其字节码帧,
// 因此这一步必须在 VM 层做而不能依赖 runtime.GetIterable。
// makeIterStep 把 (value, done) 包成 next() 结果的形状 {value, done}。

func (vm *VM) objectRest(src, excluded object.Value) (object.Value, error) {
	rest := object.NewObject()
	excludedStr := map[string]bool{}
	excludedSym := map[uint64]bool{}
	if arr, ok := excluded.(*object.Array); ok {
		for _, k := range arr.Elements {
			if sym, isSym := k.(*object.Symbol); isSym {
				excludedSym[sym.ID] = true
			} else {
				excludedStr[object.ToString(k)] = true
			}
		}
	}
	switch s := src.(type) {
	case *object.Object:
		if s.Namespace != nil {
			names := s.EnumerableKeys()
			if errV := s.NamespaceUninitError(names); errV != nil {
				return nil, &ThrowError{Value: errV}
			}
		}
		for _, k := range s.EnumerableKeys() {
			if excludedStr[k] {
				continue
			}
			v, _ := s.GetProperty(k) // 触发 getter (访问器 this = s)
			if err := vm.checkCallbackErr(); err != nil {
				return nil, err
			}
			if terr := namespaceThrowError(v); terr != nil {
				return nil, terr
			}
			// CreateDataProperty 语义: 绕过 __proto__ setter 等原型链副作用,
			// 直接建自有可枚举数据属性 (源的自有 "__proto__" 要原样复制)。
			rest.DefineOwnProperty(k, object.DataProperty(v))
		}
		for _, sym := range s.SymbolKeys() {
			desc, ok := s.GetSymbolPropertyDescriptor(sym)
			if !ok || !desc.Enumerable || excludedSym[sym.ID] {
				continue
			}
			var v object.Value = desc.Value
			if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
				if acc.Getter != nil && object.IsCallable(acc.Getter) {
					var err error
					v, err = vm.callFunction(acc.Getter, s, nil)
					if err != nil {
						return nil, err
					}
					if err := vm.checkCallbackErr(); err != nil {
						return nil, err
					}
				} else {
					v = object.UndefinedSingleton
				}
			}
			if v == nil {
				v = object.UndefinedSingleton
			}
			rest.SetSymbolProperty(sym, v)
		}
	case *object.Array:
		for i, v := range s.Elements {
			k := strconv.Itoa(i)
			if excludedStr[k] {
				continue
			}
			if v == nil {
				v = object.UndefinedSingleton
			}
			rest.DefineOwnProperty(k, object.DataProperty(v))
		}
	case *object.String:
		for i, ch := range object.SplitCharsUTF16(s.Value) {
			k := strconv.Itoa(i)
			if excludedStr[k] {
				continue
			}
			rest.DefineOwnProperty(k, object.DataProperty(object.NewString(ch)))
		}
	}
	return rest, nil
}

// hasNextKey 沿原型链检查对象的 "next" 键是否存在, 不触发 getter。
// Gox 的非规范扩展: 「裸 next 对象」本身可作迭代器 (for-await/for-of 的
// 自建迭代器形状)。用描述符查找而非 GetProperty: 提前访问 next getter
// 会多产生一次属性访问, 破坏 yield* 委托的属性访问顺序
// (r6e5qp, test262 yield-star-*-next 系列记的就是这个序)。

func hasNextKey(o *object.Object) bool {
	for cur := o; cur != nil; {
		if _, found := cur.Properties["next"]; found {
			return true
		}
		next, ok := cur.Proto.(*object.Object)
		if !ok || next == nil {
			return false
		}
		cur = next
	}
	return false
}

// hasSymbolProps 判断值自身或原型链上是否可能持有符号键属性 —— 即
// resolveSymbolIterator 是否值得走符号键通道。仅 *Object 与实现
// SymbolPropertyStore 的 *Array/*TypedArray 为真; 其余值交回
// runtime.GetIterable 的 Go 层兜底 (字符串/Map/Set 迭代器等)。

func hasSymbolProps(val object.Value) bool {
	switch v := val.(type) {
	case *object.Object:
		return true
	case object.SymbolPropertyStore:
		// 数组/类型化数组自身无符号键时, 其原型 (Array.prototype 等,
		// 为 *Object) 仍可能挂了 @@iterator; 沿 GetProto 继续判一层。
		_ = v
		return true
	}
	return false
}

// errHandledThrow 表示"抛错已被 try/catch 处理器接住" (PC 已跳到 catchPC)。
// 由 resolveSymbolIterator 在 @@iterator 非可调用 / 不可迭代时返回, 提示
// OP_GET_ITERATOR 直接 continue 重新取指, 不再执行后续兜底逻辑。

// privateWriteIsReadOnly 报告对混编码私有键 pk 的写入是否命中"只读私有方法
// 或访问器" (应抛 TypeError)。
//
// 规范 (sec-class-privateelements PrivateSet): 私有字段可写, 但私有方法和
// 访问器不可写。Gox 的建模里私有字段在构造期以 OP_DEFINE_PRIVATE_FIELD 落
// **实例/构造器自有**数据属性, 私有方法/访问器在类定义期以 OP_SET_METHOD_DYN
// 落**原型或构造器**对象。静态私有字段与静态私有方法同挂构造器函数对象且都
// 不可枚举, 单靠描述符无法区分 —— 因此以 OP_SET_METHOD_DYN 定义私有键时
// 显式登记 (Object/Closure.MarkPrivateMethod), 此处先查登记:
//   - 登记的私有键 = 私有方法/访问器, 只读;
//   - 实例自有描述符 (未登记) = 私有字段, 可写;
//   - 沿原型链找到的数据属性 = 私有方法, 只读。
//
// 混编码键含类专属前缀 (compiler.privateKey), 不会与原型链上其它类的私有键
// 相撞; 普通 JS 属性键不以 NUL 开头, 调用方已用 privateHiddenKey 过滤。
func privateWriteIsReadOnly(obj object.Value, pk string) bool {
	// 登记的私有方法/访问器键: 访问器 (有 setter) 仍应交给 [[Set]] 调用
	// setter, 因此先看自有描述符是否为访问器。
	registeredMethod := false
	if o, ok := obj.(*object.Object); ok && o.IsPrivateMethod(pk) {
		registeredMethod = true
	}
	if c, ok := obj.(*object.Closure); ok && c.IsPrivateMethod(pk) {
		registeredMethod = true
	}
	if store, ok := obj.(object.OwnPropertyStore); ok {
		if d, found := store.OwnDescriptor(pk); found && !d.Deleted {
			// 访问器交给原 [[Set]] 路径 (有 setter 合法, 无 setter 严格模式 TypeError)。
			if _, isAcc := d.Value.(*object.Accessor); isAcc {
				return false
			}
			if registeredMethod {
				return true // 登记的私有方法 (数据属性) = 只读
			}
			return false // 实例自有 = 私有字段, 可写
		}
	}
	if registeredMethod {
		return true
	}
	for p := object.ProtoOf(obj); p != nil; p = object.ProtoOf(p) {
		if store, ok := p.(object.OwnPropertyStore); ok {
			if d, found := store.OwnDescriptor(pk); found && !d.Deleted {
				// 访问器交给原 [[Set]] 路径: 有 setter 的私有 accessor 写入
				// 合法 (调用 setter), 仅 getter 的由 setPropProtoAware 返回
				// false → 严格模式 TypeError。两者都不是"只读私有方法"。
				if _, isAcc := d.Value.(*object.Accessor); isAcc {
					return false
				}
				return true // 原型链上的数据属性 = 私有方法, 只读
			}
		}
	}
	return false
}

func (vm *VM) setIndex(obj, index, val object.Value, inStaticInit bool) error {
	// 键归一 (ToPropertyKey): 见 getIndex 同款说明。简单赋值 base[prop] = v
	// 的键转换在此发生 ⇒ 晚于右值求值 (assignment/
	// target-member-computed-reference.js)。复合赋值等已在编译期转过一次,
	// 这里是幂等的。
	index = vm.normalizeIndexKey(index)
	obj = privateAccessTarget(obj, index)
	// class 静态计算键字段名为 prototype: 构造器的 prototype 不可配置,
	// DefinePropertyOrThrow 重定义必失败 → TypeError (test262
	// fields-computed-name-static-propname-prototype 族)。
	if _, isClosure := obj.(*object.Closure); isClosure && inStaticInit {
		if s, ok := index.(*object.String); ok && s.Value == "prototype" {
			return vm.throwNamedOrHandled("TypeError", "Cannot redefine property: prototype")
		}
	}
	// 私有方法/访问器是只读的 (PrivateSet 对 method / 无 setter 的 accessor
	// 抛 TypeError, sec-class-privateelements)。Gox 把私有名编译成 \x00 混编码
	// 键: 私有字段在构造期落实例自有属性, 私有方法/访问器定义在原型 (proto)
	// 上且为可写数据属性 —— 于是 `this.#m &&= 1` / `this.#m += 1` 这类复合
	// 赋值经 PutValue → [[Set]] 会静默改写原型上的方法, 不抛错 (test262
	// logical-assignment/compound-assignment 的 left-hand-side-private-reference
	// -method-* 族整片失败)。这里补齐: 私有键若非实例自有字段、却在原型链上
	// 解析为方法/访问器, 视为 PrivateSet 命中只读方法 → TypeError。
	// 判据靠"定义位置"而非"值是否为函数": 私有字段也可存函数, 但字段恒落
	// 实例自有属性; 同名混编码键含类专属前缀, 不会与父类原型链键相撞。
	if pk, isPrivate := privateHiddenKey(index); isPrivate {
		// PrivateSet 要求接收者已拥有该私有元素 (字段在实例上 / 方法访问器在
		// 原型上); 否则抛 TypeError (receiver does not have the required
		// private element)。例如字段初始化器引用尚未添加的 #x。
		if !privateBrandOK(obj, index) {
			return vm.throwNamedOrHandled("TypeError",
				"receiver does not have the required private element")
		}
		if privateWriteIsReadOnly(obj, pk) {
			return vm.throwNamedOrHandled("TypeError",
				"Cannot assign to a private method or accessor")
		}
	}
	// 原始值基的属性写入: 规范 ToObject 只产生临时包装, [[Set]] 恒 false;
	// 严格模式按 PutValue step 6.b 抛 TypeError。
	if isPrimitiveBaseForSet(obj) && vm.currentFrameIsStrict() {
		return vm.throwNamedOrHandled("TypeError",
			"Cannot create property '%s' on %s", toJSString(index), obj.Inspect())
	}
	switch o := obj.(type) {
	case *object.Array:
		// Symbol 键: 数组此前没有符号键槽, arr[Symbol.iterator] = fn 被静默
		// 丢弃。现落进数组自己的 SymbolProperties (用户赋值语义: 新建全 true
		// 数据属性, 或按既有描述符写入)。
		if sym, ok := index.(*object.Symbol); ok {
			return vm.setSymbolPropertyStrict(o, sym, val)
		}
		// 原型链上有 TypedArray (Object.setPrototypeOf([], ta)) 且自身无该属性:
		// OrdinarySet 落到 TA 的 [[Set]] (规范数值索引: immutable→false /
		// 无效索引→不建属性直接成功)。
		if o.GetProto() != object.ArrayProto {
			if ta := findTypedArrayInProtoChain(o); ta != nil {
				if handled, okSet := typedArrayProtoSet(o, ta, toJSString(index), val); handled {
					if !okSet && vm.currentFrameIsStrict() {
						return vm.throwNamedOrHandled("TypeError",
							"Cannot assign to read only property '%s' of object", toJSString(index))
					}
					return nil
				}
			}
		}
		// 已通过 Object.defineProperty 定义过描述符的数组, 索引写走
		// SetProperty 的描述符语义 (访问器调 setter / 不可写静默失败)。
		// arguments 对象同样必须走 SetPropertyResult: 它不是 Array exotic,
		// 越界索引写入只是新增普通属性, 不能像数组那样把 length 顶大
		// (Array/prototype/*-2-17 "applied to Arguments object" 族)。
		// PropDescs 为空时走下方快速路径, 行为与此前完全一致。
		if len(o.PropDescs) > 0 || o.IsArguments {
			name := toJSString(index)
			okSet := o.SetPropertyResult(name, val)
			if err := vm.checkCallbackErr(); err != nil {
				return err
			}
			if !okSet && vm.currentFrameIsStrict() {
				return vm.throwNamedOrHandled("TypeError",
					"Cannot assign to read only property '%s' of object", name)
			}
			return nil
		}
		// "length" 写入: 规范 15.4.5.1 ArraySetLength —— ToUint32(newLen) ≠
		// ToNumber(newLen) (负数/非整数/≥2^32/NaN/Infinity) → RangeError;
		// 增长超过密实表示上限 (无稀疏数组) 同样如实报 RangeError 快失败。
		// (OP_SET_PROP 的具名 q.length = ... 走 exec.go 同款校验。)
		if s, isStr := index.(*object.String); isStr && s.Value == "length" {
			if n, isNum := val.(*object.Number); isNum {
				nv := n.Value
				if math.IsNaN(nv) || nv < 0 || nv >= 4294967296 || nv != math.Trunc(nv) {
					return vm.throwNamedOrHandled("RangeError", "Invalid array length")
				}
				if nv >= object.MaxDenseArrayElements {
					return vm.throwNamedOrHandled("RangeError",
						"array length exceeds implementation limit")
				}
			}
		}
		if n, ok := index.(*object.Number); ok {
			// 规范 S15.4.5.1: 数组索引 = 规范化整数字符串键 0..2^32-2。
			// 非整数 (1.5/NaN)、负数、>= 2^32-1 (如 4294967295) 都不是数组
			// 索引, 必须落普通属性 (S15.4.5.1_A2.1_* / property-cast-number /
			// 15.4.5.1-5-* 族) —— 否则 x[4294967295]=1 会试图把 Elements
			// 物化到 2^32 项吃爆内存。合法但超出密实表示上限的索引如实报
			// RangeError 快失败。
			iv := n.Value
			if iv >= 0 && iv < 4294967295 && iv == math.Trunc(iv) {
				if iv >= object.MaxDenseArrayElements {
					// 合法数组索引但超出密实表示上限 (无稀疏数组): 如实报
					// RangeError 快失败, 而不是物化亿级元素挂死。
					return vm.throwNamedOrHandled("RangeError",
						"array index exceeds implementation limit")
				}
				idx := int(iv)
				// 越界新增索引等价于新增自有属性: [[Extensible]] 为 false
				// 时 [[Set]] 失败 → 严格模式 TypeError (OrdinarySet 1.d)。
				if idx >= len(o.Elements) && !o.IsExtensible() {
					if vm.currentFrameIsStrict() {
						return vm.throwNamedOrHandled("TypeError",
							"Cannot assign to read only property '%d' of object",
							idx)
					}
					return nil
				}
				// 自有索引缺失 (洞/越界) 且原型链上有同名属性: 按 OrdinarySet
				// 语义落到原型上 (setter 被调用且不创建自有属性 / 不可写数据
				// 属性拒绝), 交给 SetPropertyResult 的完整描述符通道。
				if (idx >= len(o.Elements) || o.Elements[idx] == nil) && o.GetProto() != nil {
					name := object.NumberToString(iv)
					if _, found := object.LookupProtoDescriptor(o, name); found {
						okSet := o.SetPropertyResult(name, val)
						if err := vm.checkCallbackErr(); err != nil {
							return err
						}
						if !okSet && vm.currentFrameIsStrict() {
							return vm.throwNamedOrHandled("TypeError",
								"Cannot assign to read only property '%s' of object", name)
						}
						return nil
					}
				}
				// 跳位写 (arr[5]=1) 产生的空缺是洞 (nil), 不是 undefined 元素
				for len(o.Elements) <= idx {
					o.Elements = append(o.Elements, nil)
				}
				o.Elements[idx] = val
				return nil
			}
			// 非数组索引数字键: 按规范字符串键 (NumberToString 规范化,
			// o[1.5] === o["1.5"]) 走普通属性
			name := object.NumberToString(iv)
			okSet := o.SetPropertyResult(name, val)
			if err := vm.checkCallbackErr(); err != nil {
				return err
			}
			if !okSet && vm.currentFrameIsStrict() {
				return vm.throwNamedOrHandled("TypeError",
					"Cannot assign to read only property '%s' of object", name)
			}
			return nil
		}
		// 非数字索引 (如 arr.foo = 1) 走通用属性设置
		if s, ok := index.(*object.String); ok {
			okSet := o.SetPropertyResult(s.Value, val)
			if err := vm.checkCallbackErr(); err != nil {
				return err
			}
			if !okSet && vm.currentFrameIsStrict() {
				return vm.throwNamedOrHandled("TypeError",
					"Cannot assign to read only property '%s' of object", s.Value)
			}
			return nil
		}
		// 其余原始键 (Boolean 等, normalizeIndexKey 已保证是原语):
		// ToPropertyKey 落普通属性 (x[true] === x["true"], S15.4.5.1_A2.1_T1)
		name := toJSString(index)
		okSet := o.SetPropertyResult(name, val)
		if err := vm.checkCallbackErr(); err != nil {
			return err
		}
		if !okSet && vm.currentFrameIsStrict() {
			return vm.throwNamedOrHandled("TypeError",
				"Cannot assign to read only property '%s' of object", name)
		}
		return nil
	case *object.TypedArray:
		if sym, ok := index.(*object.Symbol); ok {
			o.SetSymbolProperty(sym, val)
			return nil
		}
		// Number 键: CanonicalNumericIndexString(number) 即其自身。
		// IsValidIntegerIndex → IntegerIndexedElementSet (越界/-0/非整数
		// 静默忽略, [[Set]] 恒 true); 此前 int(n.Value) 截断, x[1.5]=v 会
		// 错写元素 1、x[-0]=v 错写元素 0。
		if n, ok := index.(*object.Number); ok {
			// ES2026 immutable buffer: Number 键都是规范数值索引字符串,
			// [[Set]] 在值转换之前直接返回 false (严格模式抛 TypeError)。
			if o.Buffer != nil && o.Buffer.Immutable {
				if vm.currentFrameIsStrict() {
					return vm.throwNamedOrHandled("TypeError",
						"Cannot assign to read only property '%s' of object", toJSString(index))
				}
				return nil
			}
			if errV := o.SetElementValidated(n.Value, val); errV != nil {
				return vm.throwValue(errV)
			}
			return nil
		}
		if s, ok := index.(*object.String); ok {
			// [[Set]] 失败 (自有不可写数据属性 / 无 setter 访问器 / 不可扩展 /
			// immutable buffer) 在严格模式必须抛 TypeError; 元素转换/访问器
			// setter 抛出的异常值经 throwValue 进入正常抛出流程。
			okSet, errV := o.SetOwnE(s.Value, val)
			if errV != nil {
				return vm.throwValue(errV)
			}
			if !okSet {
				if vm.currentFrameIsStrict() {
					return vm.throwNamedOrHandled("TypeError",
						"Cannot assign to read only property '%s' of object", s.Value)
				}
				return nil
			}
			return vm.checkCallbackErr()
		}
	case object.RxIndexed:
		if n, ok := index.(*object.Number); ok {
			o.SetIndexedElement(int(n.Value), val)
		}
	case *object.PrimitiveObject:
		if sym, ok := index.(*object.Symbol); ok {
			o.SetSymbolProperty(sym, val)
			return nil
		}
		// 原型链上有 TypedArray 时同样按 [[Set]] 处理 (规范数值索引)。
		if ta := findTypedArrayInProtoChain(o); ta != nil {
			if handled, okSet := typedArrayProtoSet(o, ta, toJSString(index), val); handled {
				if !okSet && vm.currentFrameIsStrict() {
					return vm.throwNamedOrHandled("TypeError",
						"Cannot assign to read only property '%s' of object", toJSString(index))
				}
				return nil
			}
		}
		// String 包装的 length/索引只读 (PrimitiveObject.SetProperty 内部拦截)
		o.SetProperty(toJSString(index), val)
	case *object.Object:
		if sym, ok := index.(*object.Symbol); ok {
			// 命名空间 exotic 的 [[Set]] 恒失败 (符号键亦然: @@toStringTag
			// 不可写, 其余符号键不可新增)。
			if o.Namespace != nil {
				if vm.currentFrameIsStrict() {
					return vm.throwNamedOrHandled("TypeError",
						"Cannot assign to read only symbol property of object")
				}
				return nil
			}
			// 访问器 setter 经回调桥调用的异常由 OP_SET_INDEX 末尾的
			// checkCallbackErr + rethrowBridgeError 消费 (返回 nil 以走到那里,
			// 否则裸 ThrowError 绕过 rethrowBridgeError 逃出 try/catch)。
			return vm.setSymbolPropertyStrict(o, sym, val)
		}
		// 原型链上有 Proxy: [[Set]] 经其 set trap 分发 (receiver 保持 obj;
		// set/trap-is-null-receiver、set/trap-is-missing-receiver-multiple-
		// calls 族)。
		name := toJSString(index)
		if ta := findTypedArrayInProtoChain(o); ta != nil {
			if handled, okSet := typedArrayProtoSet(o, ta, name, val); handled {
				if !okSet && vm.currentFrameIsStrict() {
					return vm.throwNamedOrHandled("TypeError",
						"Cannot assign to read only property '%s' of object", name)
				}
				return nil
			}
		}
		okSet, err := vm.setPropProtoAware(o, name, val)
		if err != nil {
			return err
		}
		if !okSet && vm.currentFrameIsStrict() {
			return vm.throwNamedOrHandled("TypeError",
				"Cannot assign to read only property '%s' of object", name)
		}
		// setter 的回调桥错误由调用方 (OP_SET_INDEX 之后的 checkCallbackErr
		// + rethrowBridgeError) 消费 —— 这里提前 return 会绕过 try/catch 桥,
		// setter 内抛错变成顶层未捕获 (dstr/*-user-err 族退潮)。
		return nil
	case *object.Closure, *object.BuiltinFunction, *object.BuiltinMethod:
		// 函数对象: Symbol 键落各自的符号键槽 (SymbolPropertyStore); 字符串键与
		// 数字等键型 (f[1] === f["1"]) 统一走 SetProperty + 转可枚举。
		// 此前数字键在 default 分支被静默丢弃 (default 只处理 String/Symbol),
		// 于是 `f[1] = 4` 之后 f[1] 恒为 undefined。
		if sym, ok := index.(*object.Symbol); ok {
			return vm.setSymbolPropertyStrict(obj, sym, val)
		}
		name := toJSString(index)
		okSet := true
		switch fn := o.(type) {
		case *object.Closure:
			okSet = fn.SetPropertyResult(name, val)
		case *object.BuiltinFunction:
			okSet = fn.SetPropertyResult(name, val)
		default:
			fn.SetProperty(name, val)
		}
		if !okSet && vm.currentFrameIsStrict() {
			return vm.throwNamedOrHandled("TypeError",
				"Cannot assign to read only property '%s' of object", name)
		}
		// 函数对象的计算键赋值: 与 OP_SET_PROP 一致地转可枚举。
		if okSet {
			vm.markAssignmentEnumerable(o, name, val, inStaticInit)
		}
	case *object.GlobalObject:
		if sym, ok := index.(*object.Symbol); ok {
			o.SetSymbolProperty(sym, val)
			return nil
		}
		name := toJSString(index)
		okSet := o.SetPropertyResult(name, val)
		if err := vm.checkCallbackErr(); err != nil {
			return err
		}
		if !okSet && vm.currentFrameIsStrict() {
			return vm.throwNamedOrHandled("TypeError",
				"Cannot assign to read only property '%s' of object", name)
		}
		return nil
	default:
		// 其余类型 (Error/RegExp/Promise/Date/Map/Set/DataView/Generator
		// /Temporal 等) 的键赋值统一走 Value 接口。基础类型
		// (String/Number/null/undefined) 的 SetProperty 是无操作，与 JS
		// 原始值语义一致。
		//
		// 键先按 ToPropertyKey 归一成字符串 (o[2] === o["2"]):
		// 此前只处理 String/Symbol 两种键型, 数字键 (e[0]=9) 在 default
		// 分支被静默丢弃, 而 getIndex 的 default 分支已把数字键转字符串
		// 读取 —— 读写不对称导致 new Error()/new RegExp()/Map/Set 等实例
		// 上 `obj[0] = x` 恒不生效 (Array/prototype 泛型方法 applied to
		// Date/RegExp/Error 族整片失败)。
		if sym, isSym := index.(*object.Symbol); isSym {
			return vm.setSymbolPropertyStrict(obj, sym, val)
		}
		name := toJSString(index)
		if sr, ok := obj.(interface {
			SetPropertyResult(string, object.Value) bool
		}); ok {
			if !sr.SetPropertyResult(name, val) && vm.currentFrameIsStrict() {
				return vm.throwNamedOrHandled("TypeError",
					"Cannot assign to read only property '%s' of object", name)
			}
		} else {
			obj.SetProperty(name, val)
		}
		// 函数对象的计算键赋值: 与 OP_SET_PROP 一致地转可枚举。
		vm.markAssignmentEnumerable(obj, name, val, inStaticInit)
	}
	return nil
}

// setSymbolPropertyStrict 执行符号键的 [[Set]], 严格模式下失败抛 TypeError
// (6.2.3.2 PutValue step 6.b)。实现 SymbolPropertySetter 的类型返回精确
// 成败; 其余保留既有 SetSymbolProperty 路径。
func (vm *VM) setSymbolPropertyStrict(obj object.Value, sym *object.Symbol, val object.Value) error {
	if setter, ok := obj.(object.SymbolPropertySetter); ok {
		if !setter.SetSymbolPropertyResult(sym, val) && vm.currentFrameIsStrict() {
			return vm.throwNamedOrHandled("TypeError",
				"Cannot assign to read only symbol property of object")
		}
		return nil
	}
	if sp, ok := obj.(object.SymbolPropertyStore); ok {
		sp.SetSymbolProperty(sym, val)
	}
	return nil
}

// normalizeIndexKey 把计算成员键的原始值按 ToPropertyKey 归一。
//
// 幂等: 已是原语 (String/Symbol/Number/BigInt/Boolean/null/undefined) 的键
// 原样返回 —— 数字键保留给数组/类型化数组的数字索引快路径, 符号键保留给
// 符号属性通道。仅对象键 (可能带用户 toString/valueOf) 会在这里转成字符串,
// 因此**同一引用的两次索引操作只触发一次用户代码**。
//
// 转换可能调用用户 toString ⇒ 经回调桥抛出: 这里只做转换, 异常由
// 调用方 (OP_GET_INDEX / OP_SET_INDEX) 紧跟的 checkCallbackErr 消费;
// 非 opcode 调用点 (如内建直接调 getIndex) 由 object 层的回调错误机制兜底。

func (vm *VM) normalizeIndexKey(index object.Value) object.Value {
	// 注意不能按 index.Type() 判定: PrimitiveObject 的 Type() 返回其
	// 包装的原始类型 (STRING_OBJ / SYMBOL_OBJ ...), 若按 Type() 早退会
	// 把 Object(Symbol()) 等包装对象当成原语跳过 ToPrimitive 协议。
	if object.IsPrimitiveValue(index) {
		return index
	}
	key, thrown := vm.toPropertyKeyChecked(index)
	if thrown != nil {
		vm.recordBridgeThrown(thrown)
		return object.UndefinedSingleton
	}
	return key
}

// ===== 类型转换辅助函数 =====

// toNumber 将任意值转换为 float64。

func toNumber(v object.Value) float64 {
	if w, ok := v.(*object.PrimitiveObject); ok {
		v = w.Primitive
	}
	switch val := v.(type) {
	case *object.Number:
		return val.Value
	case *object.Boolean:
		if val.Value {
			return 1
		}
		return 0
	case *object.Null:
		return 0
	case *object.Undefined:
		return math.NaN()
	case *object.String:
		return object.ParseJSNumber(val.Value)
	case *object.Date:
		// 规范 ToPrimitive(date, number): Date 的 @@toPrimitive 在 number
		// 提示下返回其 time value —— 这正是 `d1 - d2` / `+d` / 关系比较
		// 拿到毫秒差的唯一路径。本运行时的 toNumber 尚未实现通用的
		// ToPrimitive(@@toPrimitive → valueOf → toString) 协议, 这里按
		// Date 的规范语义定点补全: *.Date 的内部 time value 即 ToNumber 结果。
		return val.TimeValue()
	default:
		return math.NaN()
	}
}

// toJSString 将任意值转换为 JavaScript 字符串表示。
// 使用 ECMAScript ToString 语义 (数组 join、对象 [object Object]、
// 自定义 toString 优先)，见 object.ToString。

func toJSString(v object.Value) string {
	return object.ToString(v)
}

// dynamicImportSpecifierString 对动态 import 的 specifier 做 ToString,
// 并把 toString/valueOf 的 abrupt 传播出来 (返回原始抛出值)。
// 规范 sec-importmoduleoperation 5~6 步: specifierString = ToString(specifier),
// IfAbruptRejectPromise —— 普通 object.ToString 会吞掉用户 toString 抛的
// 异常, 这里手工走 ToPrimitive(hint string) 拿到抛出原值
// (dynamic-import/catch 的 specifier-tostring-abrupt-rejects 族)。
func dynamicImportSpecifierString(v object.Value) (string, object.Value) {
	if o, ok := v.(*object.Object); ok && o.Type() == object.OBJECT_OBJ {
		for _, name := range []string{"toString", "valueOf"} {
			m, ok := o.GetProperty(name)
			if !ok || !object.IsCallable(m) {
				continue
			}
			r := object.CallFunction(m, v)
			if cbErr := object.TakeCallbackError(); cbErr != nil {
				tv := object.TakeCallbackErrorValue()
				if tv == nil {
					tv = object.NewErrorWithName("Error", cbErr.Error())
				}
				return "", tv
			}
			if r == nil {
				continue
			}
			r = object.UnwrapPrimitive(r)
			if s, ok := r.(*object.String); ok {
				return s.Value, nil
			}
			// 返回对象: 按规范换下一个方法
		}
	}
	return object.ToString(v), nil
}

// toPropertyKey 实现规范 ToPropertyKey 的「求值一次」语义, 供 OP_TO_PROPERTY_KEY 使用。
//
// 已经是原语的键原样返回: 原语到属性键的转换是纯函数、重复调用不可观测,
// 而保留数字/符号键还能让数组 / 类型化数组的数字索引快路径原样工作。
// 只有对象键 (可带用户 toString/valueOf) 需要在此转成字符串一次, 之后
// GET_INDEX 与 SET_INDEX 共用它, 不再二次触发用户代码。

func (vm *VM) toPropertyKey(v object.Value) object.Value {
	if object.IsPrimitiveValue(v) {
		return v
	}
	key, thrown := vm.toPropertyKeyChecked(v)
	if thrown != nil {
		vm.recordBridgeThrown(thrown)
		return object.UndefinedSingleton
	}
	return key
}

// safeKeyForError 为「基为 null/undefined」的成员访问错误的**消息**取键的
// 可读描述, 但**绝不触发用户代码**。
//
// 规范 GetValue/PutValue 在 ToObject(base) 抛 TypeError 时根本还没做
// ToPropertyKey, 因此这里不能调 toJSString(index): 那会触发对象键的
// toString, 把本该抛 TypeError 的场合变成抛用户异常 (test262
// member-expression/computed-reference-null-or-undefined 期望 TypeError,
// 且键的 toString 不得被调用)。只在键已是 String 时取用其值, 其余给占位符。

func safeKeyForError(index object.Value) string {
	if s, ok := index.(*object.String); ok {
		return s.Value
	}
	return "[unknown]"
}

// looseEquals 实现 JavaScript 的 == (宽松相等, 规范 7.2.14 IsLooselyEqual)。
// 对象与原语比较时按规范对对象做 ToPrimitive(default) —— Object(Symbol())
// == 123 会走 @@toPrimitive/OrdinaryToPrimitive 取用户 valueOf, 钩子抛错
// 以 *ThrowError 传播。
func (vm *VM) looseEquals(a, b object.Value) (bool, error) {
	// 快路径: 同类型数字/字符串
	if an, ok := a.(*object.Number); ok {
		if bn, ok := b.(*object.Number); ok {
			return an.Value == bn.Value, nil
		}
	}
	if as, ok := a.(*object.String); ok {
		if bs, ok := b.(*object.String); ok {
			return as.Value == bs.Value, nil
		}
	}
	aObj := !object.IsPrimitiveValue(a)
	bObj := !object.IsPrimitiveValue(b)
	if !aObj && !bObj {
		return looseEqualsPrim(a, b), nil
	}
	if aObj && bObj {
		// 两个对象: 引用同一性
		return strictEquals(a, b), nil
	}
	if aObj {
		// step 5: Boolean 先转数字再递归
		if bb, ok := b.(*object.Boolean); ok {
			if bb.Value {
				return vm.looseEquals(a, object.NewNumber(1))
			}
			return vm.looseEquals(a, object.NewNumber(0))
		}
		// step 7: Number/String/BigInt/Symbol vs Object → ToPrimitive(y, default)
		switch b.(type) {
		case *object.Number, *object.String, *object.BigInt, *object.Symbol:
			pa, err := vm.toPrimitiveE(a, "default")
			if err != nil {
				return false, err
			}
			return vm.looseEquals(pa, b)
		}
		return false, nil
	}
	// b 是对象
	if aa, ok := a.(*object.Boolean); ok {
		if aa.Value {
			return vm.looseEquals(object.NewNumber(1), b)
		}
		return vm.looseEquals(object.NewNumber(0), b)
	}
	switch a.(type) {
	case *object.Number, *object.String, *object.BigInt, *object.Symbol:
		pb, err := vm.toPrimitiveE(b, "default")
		if err != nil {
			return false, err
		}
		return vm.looseEquals(a, pb)
	}
	return false, nil
}

// looseEqualsPrim 处理两侧均为原始值的宽松相等 (规范 step 2~6 / 9)。
func looseEqualsPrim(a, b object.Value) bool {
	// 同类型直接比较
	if a.Type() == b.Type() {
		return strictEquals(a, b)
	}
	// null == undefined
	if isNullish(a) && isNullish(b) {
		return true
	}
	// BigInt == BigInt/Number/String (数学值比较)
	if a.Type() == object.BIGINT_OBJ || b.Type() == object.BIGINT_OBJ {
		return bigIntLooseEqual(a, b)
	}
	// number == string
	if a.Type() == object.NUMBER_OBJ && b.Type() == object.STRING_OBJ {
		return toNumber(a) == toNumber(b)
	}
	if a.Type() == object.STRING_OBJ && b.Type() == object.NUMBER_OBJ {
		return toNumber(a) == toNumber(b)
	}
	// boolean == other
	if a.Type() == object.BOOLEAN_OBJ {
		return toNumber(a) == toNumber(b)
	}
	if b.Type() == object.BOOLEAN_OBJ {
		return toNumber(a) == toNumber(b)
	}
	return false
}

// strictEquals 实现 JavaScript 的 === (严格相等)。

func strictEquals(a, b object.Value) bool {
	if a.Type() != b.Type() {
		return false
	}
	switch av := a.(type) {
	case *object.Number:
		if bv, ok := b.(*object.Number); ok {
			return av.Value == bv.Value
		}
	case *object.String:
		if bv, ok := b.(*object.String); ok {
			return av.Value == bv.Value
		}
	case *object.Boolean:
		if bv, ok := b.(*object.Boolean); ok {
			return av.Value == bv.Value
		}
	case *object.Null:
		_, ok := b.(*object.Null)
		return ok
	case *object.Undefined:
		_, ok := b.(*object.Undefined)
		return ok
	case *object.Symbol:
		if bv, ok := b.(*object.Symbol); ok {
			return av.ID == bv.ID
		}
	case *object.BigInt:
		if bv, ok := b.(*object.BigInt); ok {
			return bigIntStrictEqual(av, bv)
		}
	}
	// 引用类型 (对象/数组/函数/Map/Set/RegExp/...): 按引用同一性比较。
	// ECMAScript 的 IsStrictlyEqual 对 Object 类型即"是否同一个引用"，
	// 缺少这一分支时连 `o === o` 都会得到 false。
	// 所有 Value 实现都是指针类型，接口比较即指针比较。
	return a == b
}

// isNullish 检查值是否为 null 或 undefined。

func isNullish(v object.Value) bool {
	_, isNull := v.(*object.Null)
	_, isUndef := v.(*object.Undefined)
	return isNull || isUndef
}

// ===== 便捷函数 =====

// Eval 编译并执行 JS 源码，返回最后一个表达式的值。

func joinStrings(strs []string, sep string) string {
	return strings.Join(strs, sep)
}

// osReadFile 读取文件内容。
