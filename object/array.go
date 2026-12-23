package object

import (
	"math"
	"strconv"
	"sync/atomic"
)

// MaxDenseArrayElements 是数组的密实表示实现上限。
// Gox 的数组用 Elements 切片密实存储, 没有稀疏数组; 规范允许的数组索引
// 最大到 2^32-2, 但全量物化 40 亿个元素指针 (~32GB) 会直接吃爆内存。
// 超过该上限的合法数组索引 / length 增长按实现限制如实抛 RangeError
// (快失败), 而不是挂死污染整个跑批分片 (test262 C-3 crash 清扫)。
const MaxDenseArrayElements = 1 << 24 // 16,777,216 (~134MB 元素指针)

// Array 表示 JavaScript 的数组类型。
// 数组是特殊的对象，其属性名为数字索引，有 length 属性。
type Array struct {
	Elements []Value
	// proto 是数组对象的原型 (指向 ArrayProto)
	// 在标准库初始化时通过 SetArrayProto 设置
	proto Value
	// ExtraProps 存储非数字索引的额外属性 (如 exec 返回的 index, input)
	ExtraProps map[string]Value
	// extraKeyOrder 记录 ExtraProps 键的写入顺序 (OwnKeys 用)。
	extraKeyOrder []string
	// PropDescs 存储 Object.defineProperty 显式定义过的自有属性描述符
	// (按属性名)。存在描述符时, 读/写该属性必须经描述符语义
	// (访问器调 getter/setter、不可写数据属性拒绝赋值), 见 OwnPropertyStore。
	PropDescs map[string]PropertyDescriptor
	// propKeyOrder 记录 PropDescs 字符串键的定义顺序 (OwnKeys 用)。
	propKeyOrder []string
	// SymbolProperties 存储以 Symbol 为键的自有属性 (键为 Symbol 唯一 ID),
	// 与字符串键空间隔离。数组此前没有 Symbol 键槽, 导致
	// `arr[Symbol.iterator] = fn` 被静默丢弃 (数组解构/for-of 忽略被覆盖的
	// 迭代器)。实现 SymbolPropertyStore 后与 *Object 同构。
	SymbolProperties map[uint64]PropertyDescriptor
	// symbolKeyOrder 记录 Symbol 键的定义顺序 (getOwnPropertySymbols 用)。
	symbolKeyOrder []*Symbol
	// NonExtensible 表示 [[Extensible]] 为 false (Object.preventExtensions /
	// seal / freeze 后)。采用**反向标志**: 零值即"可扩展", 于是所有
	// `&Array{}` / NewArray 构造点无需改动即得到正确的默认语义 ——
	// *Object.Extensible 那种正向布尔必须在每个构造点显式置 true, 漏一处
	// 就让新数组变成不可扩展 (Array 的构造点远多于 *Object)。
	NonExtensible bool
	// NonWritableLength 表示 length 自有属性不可写 (Object.freeze 后)。
	// 同样是反向标志, 普通数组 length 恒可写 (规范的 ArraySetLength 默认)。
	NonWritableLength bool
	// IsArguments 标记该数组对象是 arguments 对象 ([[ParameterMap]] 槽位):
	// Object.prototype.toString 的 builtinTag 因此是 "Arguments" 而非 "Array"。
	IsArguments bool
	// MappedCells 是 mapped arguments exotic object 的 [[ParameterMap]] 槽位:
	// 索引 i 的元素是指向形参绑定 cell 的指针 (*Value, 指向调用帧
	// Locals[baseSlot+i])。规范 10.4.4.2/10.4.4.3: mapped 索引的 [[Get]] /
	// [[Set]] 直接转发到该 cell —— 于是 `a=2` 与 `arguments[0]=2` 双向同步,
	// 且不必在 OP_STORE 热点路径做任何检查。元素为 nil 表示该索引已解除映射
	// (delete / writable:false)。slice 非 nil 表示这是 mapped arguments
	// (非严格 + 简单形参列表); 普通 arguments / unmapped 为 nil。
	// 用 slice 而非 map[string]*Value 是刻意的: GetProperty 是超热点路径,
	// mapaccess2_faststr (字符串哈希查找) 会让 fib28 慢 22%; 整数索引 slice
	// 无此开销 (实测回归到基线)。
	MappedCells []*Value
}

// SetMappedCells 由 VM 在物化 arguments 时注入 [[ParameterMap]] (索引 → 形参
// cell)。cell 指向调用帧 Locals 的元素, 帧在简单形参函数调用期间底层数组固定
// (参数 slot 不会触发 append), 地址稳定; 帧因闭包捕获而不入池复用。
func (a *Array) SetMappedCells(cells []*Value) { a.MappedCells = cells }

// mappedCell 返回规范索引键 name 对应的形参 cell。仅当本对象是 mapped
// arguments 且该索引仍在映射表中时返回非 nil —— 映射一旦被 delete /
// writable:false 解除, 对应元素置 nil, 后续读写回落到普通数组语义。
func (a *Array) mappedCell(name string) *Value {
	if len(a.MappedCells) == 0 {
		return nil
	}
	idx, err := strconv.Atoi(name)
	if err != nil || idx < 0 || idx >= len(a.MappedCells) {
		return nil
	}
	return a.MappedCells[idx]
}

// removeParamMapping 仅移除 [[ParameterMap]] 条目 (规范 args.[[Delete]] 的
// map.[[Delete]] 步骤), 不固化值 —— delete 后属性整体消失, 读取应为 undefined。
// 与 UnmapParam 的区别: 后者用于 defineProperty(writable:false)/访问器, 需把
// 当前形参值固化为普通数据属性; delete 路径绝不能固化, 否则删掉的属性会带着
// 旧值复活 (test262 S13_A13_T1 / 11.4.1-4.a-17)。
func (a *Array) removeParamMapping(name string) {
	if len(a.MappedCells) == 0 {
		return
	}
	if idx, err := strconv.Atoi(name); err == nil && idx >= 0 && idx < len(a.MappedCells) {
		a.MappedCells[idx] = nil
	}
}

// UnmapParam 解除一个索引的映射 (规范 DefineOwnProperty 把属性改为
// non-writable / 访问器时移除 [[ParameterMap]] 条目并固化值)。
func (a *Array) UnmapParam(name string) {
	if len(a.MappedCells) == 0 {
		return
	}
	idx, err := strconv.Atoi(name)
	if err != nil || idx < 0 || idx >= len(a.MappedCells) {
		return
	}
	if cell := a.MappedCells[idx]; cell != nil {
		// 把当前形参值固化到 Elements / PropDescs, 使解除映射后读到的值不变。
		if idx < len(a.Elements) {
			a.Elements[idx] = *cell
		}
		if a.PropDescs == nil {
			a.PropDescs = make(map[string]PropertyDescriptor)
		}
		a.PropDescs[name] = DataProperty(*cell)
	}
	a.MappedCells[idx] = nil
}

// holeValue 是数组洞 (elision) 的栈上标记类型。
// 只在 VM 栈上短暂存在: OP_NEW_ARRAY / OP_ARRAY_PUSH 写入 Elements 时
// 转成 nil (Elements 里 nil 即洞, GetProperty/Has 均按洞处理)。
type holeValue struct{}

func (h *holeValue) Type() ObjectType                      { return UNDEFINED_OBJ }
func (h *holeValue) Inspect() string                       { return "undefined" }
func (h *holeValue) IsTruthy() bool                        { return false }
func (h *holeValue) GetProperty(name string) (Value, bool) { return nil, false }
func (h *holeValue) SetProperty(name string, val Value)    {}

// HoleSingleton 是洞标记单例。
var HoleSingleton Value = &holeValue{}

// IsHole 判断值是否为洞标记。
func IsHole(v Value) bool {
	_, ok := v.(*holeValue)
	return ok
}

// ArrayProto 是所有数组实例的原型对象。
// 由 stdlib 包初始化时设置。包含 push, pop, map 等方法。
var ArrayProto Value

// SetArrayProto 设置全局数组原型 (由 stdlib 调用)。
func SetArrayProto(p Value) { ArrayProto = p }

func (a *Array) Type() ObjectType { return ARRAY_OBJ }
func (a *Array) Inspect() string  { return a.inspect(newInspectGuard()) }

// inspect 带环检测的打印实现，供 Object.inspect 递归调用时共享访问集合。
func (a *Array) inspect(g *inspectGuard) string {
	if g.arrs[a] {
		return "[Circular]"
	}
	if g.depth >= inspectMaxDepth {
		return "[ ... ]"
	}
	g.arrs[a] = true
	g.depth++
	defer func() {
		delete(g.arrs, a)
		g.depth--
	}()

	var elems []string
	for _, e := range a.Elements {
		// 字符串在数组中显示带引号 (inspectValue 统一处理)
		elems = append(elems, inspectValue(e, g))
	}
	return "[" + joinStrings(elems, ", ") + "]"
}

func (a *Array) IsTruthy() bool { return true }

func (a *Array) GetProperty(name string) (Value, bool) {
	switch name {
	case "length":
		return NewInt(int64(len(a.Elements))), true
	}

	// mapped arguments: mapped 索引的 [[Get]] 直接读形参绑定 cell
	// (规范 10.4.4.2)。优先级最高 —— defineProperty 把索引设为
	// non-configurable 但未触及 value 时映射仍在, 读的是形参当前值。
	if cell := a.mappedCell(name); cell != nil {
		return *cell, true
	}

	// 显式定义过的描述符 (Object.defineProperty): 访问器调用 getter
	// (this = 数组本身), 数据属性返回描述符的值。
	if d, ok := a.PropDescs[name]; ok {
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Getter != nil && IsCallable(acc.Getter) {
				return CallFunction(acc.Getter, a), true
			}
			return UndefinedSingleton, true
		}
		if d.Value == nil {
			return UndefinedSingleton, true
		}
		return d.Value, true
	}

	// 额外属性 (如 index, input)
	if a.ExtraProps != nil {
		if val, ok := a.ExtraProps[name]; ok {
			return val, true
		}
	}

	// 数字索引访问: 仅当元素真实存在（非洞）时返回；
	// 洞与越界索引按规范继续沿原型链查找 (Array.prototype[1]=1 时
	// [,,,][1] 应读到 1)。
	if idx, err := strconv.Atoi(name); err == nil {
		if idx >= 0 && idx < len(a.Elements) && a.Elements[idx] != nil {
			return a.Elements[idx], true
		}
	}

	// 原型链查找
	if a.proto != nil {
		if v, ok := a.proto.GetProperty(name); ok {
			return v, true
		}
	}
	// 数字索引读取未命中时仍返回 undefined (JS 语义: arr[100] === undefined，
	// 不抛错)。非数字属性保持 (nil,false) 让调用方区分"不存在"。
	if _, err := strconv.Atoi(name); err == nil {
		return UndefinedSingleton, true
	}
	return nil, false
}

// Has 实现数组的 HasProperty（含原型链、显式描述符；nil 元素视为洞）。
// Array.prototype 泛型算法 (forEach/map/reduce/...) 的"索引是否存在"
// 判定必须走这里 —— 直接看 Elements 会漏掉原型上的同名索引。
func (a *Array) Has(name string) bool {
	if name == "length" {
		return true
	}
	if _, ok := a.PropDescs[name]; ok {
		return true
	}
	if a.ExtraProps != nil {
		if _, ok := a.ExtraProps[name]; ok {
			return true
		}
	}
	if idx, err := strconv.Atoi(name); err == nil {
		if idx >= 0 && idx < len(a.Elements) && a.Elements[idx] != nil {
			return true
		}
	}
	if a.proto != nil {
		return HasPropertyOf(a.proto, name)
	}
	return false
}

// HasPropertyOf 对任意值做 HasProperty 检查（数组走 Has 以正确识别洞）。
// 关键: 原型链上挂的是 Proxy / TypedArray 时必须走各自的 [[HasProperty]]
// (has trap), 不能退化成 GetProperty —— indexOf/lastIndexOf 的
// calls-only-has-on-prototype-after-length-zeroed 用例里, 原型是只实现
// has trap 的 Proxy (其余 trap 均抛 Test262Error), 用 Get 会误触发 get trap。
// 普通对象按 OrdinaryHasProperty 逐层查自有属性, 不触发 getter。
func HasPropertyOf(v Value, name string) bool {
	switch x := v.(type) {
	case *Array:
		return x.Has(name)
	case *Proxy:
		return x.HasProperty(name)
	case *TypedArray:
		return x.HasProperty(name)
	case *Object:
		cur := x
		for i := 0; i < 4096 && cur != nil; i++ {
			if _, own := cur.Properties[name]; own {
				return true
			}
			p := cur.Proto
			if p == nil {
				return false
			}
			if po, ok := p.(*Object); ok {
				cur = po
				continue
			}
			return HasPropertyOf(p, name)
		}
		return false
	}
	_, ok := v.GetProperty(name)
	return ok
}

func (a *Array) SetProperty(name string, val Value) {
	a.SetPropertyResult(name, val)
}

// SetPropertyResult 与 SetProperty 语义相同, 返回 [[Set]] 是否成功。
// false 表示严格模式下 VM 应抛 TypeError (6.2.3.2 PutValue), 非严格静默忽略。
func (a *Array) SetPropertyResult(name string, val Value) bool {
	// mapped arguments: mapped 索引的 [[Set]] 直接写形参绑定 cell
	// (规范 10.4.4.3), 并同步 Elements 供不经描述符通道的读使用。
	if cell := a.mappedCell(name); cell != nil {
		*cell = val
		if idx, err := strconv.Atoi(name); err == nil && idx >= 0 && idx < len(a.Elements) {
			a.Elements[idx] = val
		}
		return true
	}
	if name == "length" {
		// 可以通过设置 length 截断或扩展数组
		if n, ok := val.(*Number); ok {
			// 规范 15.4.5.1 (ArraySetLength 步骤 4): ToUint32(newLen) ≠
			// ToNumber(newLen) → RangeError。覆盖负数 / 非整数 (1.5) /
			// ≥ 2^32 / NaN / Infinity (S15.4.5.1_A1.1_* / 15.4.5.1-3.d-* 族)。
			nv := n.Value
			if math.IsNaN(nv) || nv < 0 || nv >= 4294967296 || nv != math.Trunc(nv) {
				// 规范 15.4.5.1: 无效 length 应抛 RangeError —— 真实抛出在
				// VM 层 (OP_SET_PROP / setIndex, 见 vm/exec.go 与 vm/values.go)
				// 完成; 这里是内部路径的安全网: 无效值静默忽略, 不再物化。
				return true
			}
			// freeze 之后 length 不可写 (规范 ArraySetLength 的第 1 步)。
			// 静默失败, 由调用方 (setLenOrThrow / 严格模式赋值) 判定。
			if a.NonWritableLength {
				return false
			}
			newLen := int(nv)
			if newLen < len(a.Elements) {
				// 规范 ArraySetLength: 从 oldLen-1 递减 [[Delete]] 每个索引,
				// 遇到不可配置的自有元素即停止 (length 回退到 j+1 并 reject)。
				// 此前只做切片截断 + dropDescsFrom, 把 defineProperty 定义的
				// non-configurable getter 直接丢掉 (indexOf/15.4.4.14-9-a-19
				// 与 lastIndexOf 对称用例: "decreasing length of array does
				// not delete non-configurable properties")。
				if len(a.PropDescs) > 0 {
					oldLen := len(a.Elements)
					limit := newLen
					fail := false
					for j := oldLen - 1; j >= newLen; j-- {
						if d, ok := a.PropDescs[strconv.Itoa(j)]; ok && !d.Configurable {
							limit = j + 1
							fail = true
							break
						}
					}
					if fail {
						a.Elements = a.Elements[:limit]
						a.dropDescsFrom(limit)
						return false
					}
				}
				a.Elements = a.Elements[:newLen]
				// 截断同时删除越界索引上的显式描述符 (规范: 缩小
				// length 会移除该位置的自有属性)。
				a.dropDescsFrom(newLen)
			} else if newLen > len(a.Elements) {
				// 增长: 密实表示无法物化超过实现上限的长度 (没有稀疏数组),
				// 报 RangeError 快失败, 而不是 append 亿级元素吃爆内存。
				if newLen > MaxDenseArrayElements {
					// 超出密实表示上限 (无稀疏数组): 内部路径安全网, 静默忽略
					// 防止 append 亿级元素吃爆内存; JS 可见路径由 VM 层抛 RangeError。
					return true
				}
				for len(a.Elements) < newLen {
					// 规范 ArraySetLength: 增长 length 新增的是"洞"(nil), 不是
					// undefined 元素 —— `'8' in array` 必须随之返回 false。
					// setLenOrThrow 的同类路径早已用 nil, 这里保持一致。
					a.Elements = append(a.Elements, nil)
				}
			}
		}
		return true
	}

	// 显式定义过的描述符优先: 访问器调用 setter (this = 数组本身);
	// 不可写数据属性静默失败 (非严格模式), 与 *Object.SetProperty 一致。
	if d, ok := a.PropDescs[name]; ok {
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, a, val)
				return true
			}
			return false
		}
		if !d.Writable {
			return false
		}
		d.Value = val
		a.PropDescs[name] = d
		// 索引数据属性同步 Elements, 使不经描述符通道的读保持一致。
		if idx, err := strconv.Atoi(name); err == nil && idx >= 0 && idx < len(a.Elements) {
			a.Elements[idx] = val
		}
		return true
	}

	// 数字索引设置。数组的 length 是"最大索引 + 1"的自有属性: 写入
	// idx >= len(Elements) 等价于**新增**一个自有属性, 因此 [[Extensible]]
	// 为 false 时必须失败 (规范 10.4.2.1 ArraySetLength / [[DefineOwnProperty]]
	// 对越界索引的 "if the new length is > oldLen" 分支)。
	// 已存在的索引 (idx < len(Elements)) 是改值, 不受可扩展性影响。
	// 键判据必须是规范的数组索引 (0..2^32-2 的规范整数字符串, IsArrayIndexKey):
	// 裸 Atoi 会把 "4294967295"/"4294967296" (普通属性键, S15.4.5.1_A2.1_*
	// 族) 当成索引去物化 40 亿元素, 也把 "-1" 静默丢成无属性。
	if IsArrayIndexKey(name) {
		idx, _ := strconv.Atoi(name)
		// 规范 OrdinarySetWithOwnDescriptor: 自有索引缺失 (洞或越界) 时,
		// [[Set]] 落到原型的同名属性上 —— 原型上的 setter 被调用 (且不创建
		// 自有属性), 原型上的不可写数据属性使赋值失败。此前数组索引写
		// 直接落 Elements, Object.defineProperty(Array.prototype, "0",
		// {set}) 的 push/unshift/shift/splice 族 (set-length-array-is-frozen
		// 等 45 条) 全部跳过原型 setter。
		if idx >= len(a.Elements) || a.Elements[idx] == nil {
			if desc, found := LookupProtoDescriptor(a, name); found {
				if acc, isAcc := desc.Value.(*Accessor); isAcc {
					if acc.Setter != nil && IsCallable(acc.Setter) {
						CallFunction(acc.Setter, a, val)
						return true
					}
					return false
				}
				if !desc.Writable {
					return false
				}
			}
		}
		// arguments 对象不是 Array exotic: 它的 length 是普通数据属性, 写入
		// 越界索引 (arguments[2] = x 且只传了 2 个实参) 只新增普通属性,
		// 不能像数组那样把 length 顶大。此前这里直接扩展 Elements, 于是
		// Array.prototype.forEach/some/every/reduce/indexOf/lastIndexOf 的
		// "applied to Arguments object" 族 (15.4.4.*-2-17) 读到被撑大的
		// length 全数失败。
		if a.IsArguments && idx >= len(a.Elements) {
			if a.NonExtensible {
				return false
			}
			if a.ExtraProps == nil {
				a.ExtraProps = make(map[string]Value)
			}
			if _, exists := a.ExtraProps[name]; !exists {
				a.extraKeyOrder = append(a.extraKeyOrder, name)
			}
			a.ExtraProps[name] = val
			return true
		}
		if idx >= len(a.Elements) {
			if a.NonExtensible {
				return false
			}
			if idx >= MaxDenseArrayElements {
				// 超出密实表示上限 (无稀疏数组): 内部路径安全网, 静默忽略;
				// JS 可见路径由 VM 层 (setIndex) 抛 RangeError。
				return true
			}
			for len(a.Elements) < idx {
				a.Elements = append(a.Elements, nil)
			}
			if len(a.Elements) == idx {
				a.Elements = append(a.Elements, nil)
			}
		} else if a.Elements[idx] == nil && a.NonExtensible {
			// 洞也是"缺失的自有属性": 不可扩展数组上写洞必须失败。
			return false
		}
		a.Elements[idx] = val
		return true
	}

	// 额外属性 (非索引字符串键): 原型链上的访问器 setter 必须生效
	// (普通 [[Set]] 语义, 如 Object.defineProperty(Array.prototype,"prop",{set}))。
	if a.ExtraProps == nil || a.ExtraProps[name] == nil {
		if _, exists := a.ExtraProps[name]; !exists {
			if desc, found := LookupProtoDescriptor(a, name); found {
				if acc, isAcc := desc.Value.(*Accessor); isAcc {
					if acc.Setter != nil && IsCallable(acc.Setter) {
						CallFunction(acc.Setter, a, val)
						return true
					}
					return false
				}
				if !desc.Writable {
					return false
				}
			}
		}
	}
	// 额外属性 (非索引字符串键): 不存在且不可扩展时静默失败。
	if a.NonExtensible {
		if _, exists := a.ExtraProps[name]; !exists {
			return false
		}
	}
	if a.ExtraProps == nil {
		a.ExtraProps = make(map[string]Value)
	}
	if _, exists := a.ExtraProps[name]; !exists {
		a.extraKeyOrder = append(a.extraKeyOrder, name)
	}
	a.ExtraProps[name] = val
	return true
}

// RecordExtraKey 记录一个非索引字符串键的写入顺序 (已记录则忽略)。
func (a *Array) RecordExtraKey(name string) {
	for _, k := range a.extraKeyOrder {
		if k == name {
			return
		}
	}
	a.extraKeyOrder = append(a.extraKeyOrder, name)
}

// SetProto 设置数组的原型
func (a *Array) SetProto(p Value) { a.proto = p }

// GetProto 返回数组的原型
func (a *Array) GetProto() Value { return a.proto }

// ===== Symbol 键自有属性 (SymbolPropertyStore) =====
//
// 语义与 *Object 的对应方法一致, 只是存储落在 Array 自己的字段上。

// GetSymbolProperty 查自身 Symbol 键属性值。
func (a *Array) GetSymbolProperty(sym *Symbol) (Value, bool) {
	if a.SymbolProperties == nil {
		return nil, false
	}
	desc, ok := a.SymbolProperties[sym.ID]
	if !ok {
		return nil, false
	}
	if desc.Value == nil {
		return UndefinedSingleton, true
	}
	return desc.Value, true
}

// GetSymbolPropertyDescriptor 返回自身 Symbol 键属性描述符。
func (a *Array) GetSymbolPropertyDescriptor(sym *Symbol) (PropertyDescriptor, bool) {
	if a.SymbolProperties == nil {
		return PropertyDescriptor{}, false
	}
	d, ok := a.SymbolProperties[sym.ID]
	return d, ok
}

// SetSymbolProperty 用户赋值路径: 新建数据属性或按既有描述符写入。
// 已存在且不可写时静默失败 (与 *Object.SetSymbolProperty 一致)。
func (a *Array) SetSymbolProperty(sym *Symbol, val Value) {
	a.SetSymbolPropertyResult(sym, val)
}

// SetSymbolPropertyResult 返回 [[Set]] 是否成功 (严格模式按 false 抛 TypeError)。
func (a *Array) SetSymbolPropertyResult(sym *Symbol, val Value) bool {
	if a.SymbolProperties == nil {
		a.SymbolProperties = make(map[uint64]PropertyDescriptor)
	}
	if d, exists := a.SymbolProperties[sym.ID]; exists {
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, a, val)
				return true
			}
			return false
		}
		if d.Writable {
			d.Value = val
			a.SymbolProperties[sym.ID] = d
			return true
		}
		return false
	}
	if a.NonExtensible {
		return false
	}
	a.symbolKeyOrder = append(a.symbolKeyOrder, sym)
	a.SymbolProperties[sym.ID] = DataProperty(val)
	return true
}

// DefineOwnSymbolProperty 以完整描述符定义自身 Symbol 键属性。
func (a *Array) DefineOwnSymbolProperty(sym *Symbol, desc PropertyDescriptor) {
	if a.SymbolProperties == nil {
		a.SymbolProperties = make(map[uint64]PropertyDescriptor)
	}
	if _, exists := a.SymbolProperties[sym.ID]; !exists {
		a.symbolKeyOrder = append(a.symbolKeyOrder, sym)
	}
	a.SymbolProperties[sym.ID] = desc
}

// SymbolKeys 按插入顺序返回自身 Symbol 键。
func (a *Array) SymbolKeys() []*Symbol { return a.symbolKeyOrder }

// argsIterBinding 缓存 arguments 对象自有 @@iterator 应绑定的 (符号, 方法)。
// 规范 10.4.4.1/10.4.4.6 要求自有 @@iterator 取 %Array.prototype.values%
// (内在方法), 与用户之后改写 Array.prototype.values 无关 —— 所以按
// Array.prototype 对象身份缓存解析结果, 是"取得内在方法"而非"读当前属性"。
// 缓存是为了让 arguments 物化 (每次带形参的函数调用) 不再走
// GetGlobalSymbol 的互斥锁 + realm 解析 + 原型链查找 (round71 曾因此
// 让 heavy-loop 用例越过 3s 超时线)。
type argsIterBinding struct {
	proto Value
	sym   *Symbol
	vals  Value
}

var argsIterCache atomic.Pointer[argsIterBinding]

// ArgumentsIteratorValue 返回 arguments 对象自有 @@iterator 用的符号与迭代方法。
// 返回 val 为 nil 时调用方不应定义该 Symbol 键。
func ArgumentsIteratorValue() (*Symbol, Value) {
	proto := GetArrayProto()
	if proto == nil {
		return GetGlobalSymbol("Symbol.iterator"), nil
	}
	if e := argsIterCache.Load(); e != nil && e.proto == proto {
		return e.sym, e.vals
	}
	sym := GetGlobalSymbol("Symbol.iterator")
	var vals Value
	if v, ok := proto.GetProperty("values"); ok {
		vals = v
	}
	if vals == nil {
		return sym, nil
	}
	argsIterCache.Store(&argsIterBinding{proto: proto, sym: sym, vals: vals})
	return sym, vals
}

// NewArray 创建数组值的便捷函数。
// 自动设置数组原型。
func NewArray(elements []Value) *Array {
	return &Array{Elements: elements, proto: ArrayProto}
}

// IsExtensible 报告数组的 [[Extensible]] (NonExtensible 的反)。
func (a *Array) IsExtensible() bool { return !a.NonExtensible }

// PreventExtensions 把数组置为不可扩展 (Object.preventExtensions / seal /
// freeze 的落点)。与 *Object.Extensible=false 语义一致。
func (a *Array) PreventExtensions() { a.NonExtensible = true }

// freezeProperties 实现 Object.seal / freeze 对数组自有属性的处理:
//   - 显式描述符 (PropDescs, 含越界索引) 一律改为不可配置, freeze 再置不可写;
//   - 范围内的普通索引是隐式数据属性 (writable/enumerable/configurable 均 true),
//     无法在 PropDescs 缺席时"变只读", 故为它们补写显式描述符;
//   - length 由 arrayLengthDescriptor 按规范恒不可配置, 无需改写。
//
// 不补写显式描述符的话, `Object.freeze([]); arr.push(1)` 仍能写入索引 ——
// pop/shift/push/unshift 的 set-length-array-is-frozen 族正依赖冻结生效。
func (a *Array) freezeProperties(freeze bool) {
	if a.PropDescs == nil {
		a.PropDescs = make(map[string]PropertyDescriptor)
	}
	if freeze {
		// length 也要变只读: 否则 Object.freeze(arr) 后 isFrozen 仍返回 false
		// (HasWritableOrConfigurableOwn 会看到 length.writable === true)。
		a.NonWritableLength = true
	}
	for i, v := range a.Elements {
		k := Itoa(i)
		if d, ok := a.PropDescs[k]; ok {
			d.Configurable = false
			if freeze {
				d.Writable = false
			}
			a.PropDescs[k] = d
			continue
		}
		if v == nil {
			v = UndefinedSingleton
		}
		a.PropDescs[k] = PropertyDescriptor{
			Value:        v,
			Writable:     !freeze,
			Enumerable:   true,
			Configurable: false,
		}
	}
	for k, d := range a.PropDescs {
		if _, err := Atoi(k); err == nil {
			continue // 索引已在上面处理 (含越界索引)
		}
		if k == "length" {
			continue
		}
		d.Configurable = false
		if freeze {
			d.Writable = false
		}
		a.PropDescs[k] = d
	}
	// ExtraProps (非索引字符串键) 若未显式定义描述符, 同样要物化为不可配置。
	for k, v := range a.ExtraProps {
		if d, ok := a.PropDescs[k]; ok {
			if d.Deleted {
				continue
			}
			d.Configurable = false
			if freeze {
				d.Writable = false
			}
			a.PropDescs[k] = d
			continue
		}
		if v == nil {
			v = UndefinedSingleton
		}
		a.PropDescs[k] = PropertyDescriptor{
			Value:        v,
			Writable:     !freeze,
			Enumerable:   true,
			Configurable: false,
		}
	}
	// Symbol 键自有属性同属 SetIntegrityLevel 范围 (与 *Object 同口径)。
	for id, d := range a.SymbolProperties {
		d.Configurable = false
		if freeze {
			d.Writable = false
		}
		a.SymbolProperties[id] = d
	}
}

// joinStrings 连接字符串切片 (避免引入 strings 包)
func joinStrings(strs []string, sep string) string {
	if len(strs) == 0 {
		return ""
	}
	result := strs[0]
	for i := 1; i < len(strs); i++ {
		result += sep + strs[i]
	}
	return result
}
