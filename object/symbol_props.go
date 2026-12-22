package object

// SymbolPropertySetter 是可选扩展: 符号键赋值返回 [[Set]] 是否成功,
// 供 VM 严格模式决定是否抛 TypeError。
type SymbolPropertySetter interface {
	SetSymbolPropertyResult(sym *Symbol, val Value) bool
}

// SymbolPropertyStore 是"非 *Object 对象类型的 Symbol 键自有属性"统一抽象。
//
// 背景: Gox 的 Symbol 键属性此前只存在于 *Object.SymbolProperties —— 数组
// (*Array)、类型化数组 (*TypedArray) 这类独立对象类型完全没有 Symbol 键槽,
// 于是 `arr[Symbol.iterator] = fn` 被静默丢弃 (vm.setIndex 的 *Array 分支不
// 认 Symbol 键), 读取也永远 undefined。这直接破坏了数组解构 / for-of 对
// 「用户覆盖 @@iterator」的语义: resolveSymbolIterator 看不到覆盖, 数组解构
// 只好退回 Go 层索引快路径, 忽略被覆盖的迭代器。
//
// 本接口让 *Array / *TypedArray 拥有与 *Object 同构的 Symbol 键存储, VM 与
// stdlib 内建 (Object.defineProperty / getOwnPropertyDescriptor / 迭代协议解析)
// 统一面向接口编程, 不再按类型穷举。
type SymbolPropertyStore interface {
	// GetSymbolProperty 查自身 (不沿原型链) 的 Symbol 键属性值。
	GetSymbolProperty(sym *Symbol) (Value, bool)
	// GetSymbolPropertyDescriptor 返回自身 Symbol 键属性描述符 (供
	// Object.getOwnPropertyDescriptor 与迭代协议解析区分访问器)。
	GetSymbolPropertyDescriptor(sym *Symbol) (PropertyDescriptor, bool)
	// SetSymbolProperty 用户赋值路径: 新建数据属性 (全 true) 或按既有描述符
	// 写入 (不可写静默失败)。与 *Object.SetSymbolProperty 语义一致。
	SetSymbolProperty(sym *Symbol, val Value)
	// DefineOwnSymbolProperty 以完整描述符定义自身 Symbol 键属性。
	DefineOwnSymbolProperty(sym *Symbol, desc PropertyDescriptor)
	// SymbolKeys 按插入顺序返回自身 Symbol 键。
	SymbolKeys() []*Symbol
}

// funcSymStore 是函数类 (*Closure / *BuiltinFunction / *BuiltinMethod) 共享的
// Symbol 键自有属性槽 —— 以嵌入方式复用于三个类型, 语义与 *Object.SymbolProperties
// / *Array.SymbolProperties 完全一致 (按 sym.ID 存描述符 + 按插入顺序记键)。
//
// 为什么需要它: 数组/类型化数组已补 Symbol 键槽 (SymbolPropertyStore), 但函数类
// 仍无 —— `f[sym] = 1` 在 vm.setIndex 的 default 分支只做鸭子类型断言, 函数未实现
// SetSymbolProperty 便被**静默丢弃** (读取恒 undefined), Object.getOwnPropertySymbols
// / Reflect.ownKeys 也无从列出。嵌入本槽 + 下面的方法即让函数类满足
// SymbolPropertyStore, 与数组/普通对象同构。
type funcSymStore struct {
	props map[uint64]PropertyDescriptor
	order []*Symbol
	// nonExtensible 承载函数对象 [[Extensible]] 槽位 (符号键新增判定)。
	nonExtensible bool
}

// MarkNonExtensible 由 PreventExtensions 调用, 让符号键槽同步不可扩展。
func (s *funcSymStore) MarkNonExtensible() { s.nonExtensible = true }

// freezeSymbolProps 把符号键自有属性按 SetIntegrityLevel 置为非配置 / 冻结。
func (s *funcSymStore) freezeSymbolProps(freeze bool) {
	for id, d := range s.props {
		d.Configurable = false
		if freeze {
			d.Writable = false
		}
		s.props[id] = d
	}
}

// GetSymbolProperty 查自身 Symbol 键属性值 (不沿原型链)。
func (s *funcSymStore) GetSymbolProperty(sym *Symbol) (Value, bool) {
	if s.props == nil {
		return nil, false
	}
	desc, ok := s.props[sym.ID]
	if !ok {
		return nil, false
	}
	if desc.Value == nil {
		return UndefinedSingleton, true
	}
	return desc.Value, true
}

// GetSymbolPropertyDescriptor 返回自身 Symbol 键属性描述符。
func (s *funcSymStore) GetSymbolPropertyDescriptor(sym *Symbol) (PropertyDescriptor, bool) {
	if s.props == nil {
		return PropertyDescriptor{}, false
	}
	d, ok := s.props[sym.ID]
	return d, ok
}

// SetSymbolProperty 用户赋值路径: 新建数据属性 (全 true) 或按既有描述符写入
// (不可写静默失败)。与 *Object.SetSymbolProperty 语义一致 —— 访问器不在此处
// 展开 setter (读取侧的 getter 由 getSymbolIndexedValue 展开)。
func (s *funcSymStore) SetSymbolProperty(sym *Symbol, val Value) {
	s.SetSymbolPropertyResult(sym, val)
}

// SetSymbolPropertyResult 返回 [[Set]] 是否成功 (严格模式据此抛 TypeError)。
func (s *funcSymStore) SetSymbolPropertyResult(sym *Symbol, val Value) bool {
	if s.props == nil {
		s.props = make(map[uint64]PropertyDescriptor)
	}
	if d, exists := s.props[sym.ID]; exists {
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				return true
			}
			return false
		}
		if !d.Writable {
			return false
		}
		d.Value = val
		s.props[sym.ID] = d
		return true
	}
	if s.nonExtensible {
		return false
	}
	s.order = append(s.order, sym)
	s.props[sym.ID] = DataProperty(val)
	return true
}

// DefineOwnSymbolProperty 以完整描述符定义自身 Symbol 键属性。
func (s *funcSymStore) DefineOwnSymbolProperty(sym *Symbol, desc PropertyDescriptor) {
	if s.props == nil {
		s.props = make(map[uint64]PropertyDescriptor)
	}
	if _, exists := s.props[sym.ID]; !exists {
		s.order = append(s.order, sym)
	}
	s.props[sym.ID] = desc
}

// SymbolKeys 按插入顺序返回自身 Symbol 键。
func (s *funcSymStore) SymbolKeys() []*Symbol { return s.order }

// DeleteSymbolProperty 实现函数类 (Closure/BuiltinFunction/BuiltinMethod) 的
// Symbol 键删除 (OrdinaryDelete 语义): 不存在 → true; 不可配置 → false;
// 可配置 → 移除并 true。此前函数类未实现该接口, VM 的 delete 分支对
// `delete ArrayBuffer[Symbol.species]` 直接返回 true 却不删除, 导致
// verifyConfigurable 的 isConfigurable 判失败。
func (s *funcSymStore) DeleteSymbolProperty(sym *Symbol) bool {
	if s.props == nil {
		return true
	}
	d, ok := s.props[sym.ID]
	if !ok {
		return true
	}
	if !d.Configurable {
		return false
	}
	delete(s.props, sym.ID)
	for i, k := range s.order {
		if k == sym || (k != nil && k.ID == sym.ID) {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
	return true
}

// LookupSymbolPropertyDescriptorChain 沿原型链查找 Symbol 键属性描述符,
// 同时支持 *Object (SymbolProperties) 与实现 SymbolPropertyStore 的非 *Object
// 类型 (数组 / 类型化数组)。与 LookupSymbolPropertyDescriptor 的差别: 后者
// 只在 *Object.Proto 为 *Object 时续走, 遇到数组实例即停。
func LookupSymbolPropertyDescriptorChain(v Value, sym *Symbol) (PropertyDescriptor, bool) {
	// minProtoDepth 是"沿原型链向上但尚未找到"的层数上限, 防环。
	const maxProtoDepth = 64
	// 第一遍: 只查符号键槽, **沿整条链**。此前字符串键兜底混在每层里做,
	// 实例层 (*RegExp → 内建 @@matchAll 以字符串形态注册) 会在到达
	// RegExp.prototype 的符号 getter 之前命中, 把用户 defineProperty 的
	// 访问器整个遮蔽掉 (matchAll/regexp-prototype-get-matchAll-throws.js)。
	for cur, depth := v, 0; cur != nil && depth < maxProtoDepth; depth++ {
		switch o := cur.(type) {
		case *Object:
			if desc, found := o.GetSymbolPropertyDescriptor(sym); found {
				return desc, true
			}
		case SymbolPropertyStore:
			if desc, found := o.GetSymbolPropertyDescriptor(sym); found {
				return desc, true
			}
		}
		pp, ok := cur.(interface{ GetProto() Value })
		if !ok {
			break
		}
		cur = pp.GetProto()
	}
	// 第二遍: 字符串键兜底 (与旧路径逐字等价)。
	//
	// vm.getIndex 此前对"没有符号键槽的类型"一律走 default 分支的
	// GetProperty(toJSString(sym)), 符号键读取全靠这条兜底 —— 部分内建
	// 原型 (如 %AsyncGeneratorPrototype%) 的 @@toStringTag 正是按这个
	// 字符串形态硬编码的, 其 SymbolProperties 其实是空的
	// (Object.getOwnPropertySymbols 返回 [])。收口成统一符号键通道时
	// 若丢掉它, 这类成员会静默读回 undefined。
	//
	// 键的写法必须与旧路径一致: vm.toJSString 用的是 object.ToString(sym)
	// 而非 sym.Inspect() ("Symbol(...)"), 后者查不到。
	for cur, depth := v, 0; cur != nil && depth < maxProtoDepth; depth++ {
		if g, hasStr := cur.(interface{ GetProperty(string) (Value, bool) }); hasStr {
			if val, ok := g.GetProperty(ToString(sym)); ok {
				return PropertyDescriptor{Value: val}, true
			}
		}
		pp, ok := cur.(interface{ GetProto() Value })
		if !ok {
			break
		}
		cur = pp.GetProto()
	}
	return PropertyDescriptor{}, false
}
