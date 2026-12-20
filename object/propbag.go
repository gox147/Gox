package object

import "sort"

// PropBag 是内建实例的"普通自有属性袋"（expando 属性 + Object.defineProperty
// 描述符）。规范里 Date / Map / Set / DataView / Generator / Iterator 等内建
// 对象都是普通对象：内部槽之外仍可自由挂自有属性（obj.foo = 1、
// Object.defineProperty(obj, 'x', ...)），原型链上的内建方法/访问器也照常生效。
//
// Gox 的这些类型此前把 SetProperty 写成空实现、GetProperty 直接转发原型，
// 导致 `new Date().length = 1` 这类赋值被静默丢弃 —— Array.prototype 泛型
// 方法 "applied to Date/Map/Set object" 族因此整片失败。本类型把自有属性
// 的存取收口到一处，各类型只需内嵌一个 PropBag 并委托四个方法。
//
// 语义与 *Object.Properties / *Error.PropDescs 保持一致：
//   - Get: 自有数据属性返回值；自有访问器以 receiver 为 this 调 getter。
//   - Set: 自有数据属性可写则改值；自有访问器调 setter；
//     返回 true 表示"自有属性已处理，调用方不要继续沿原型链/新建属性"。
//   - DefineOwn / DeleteOwn: 完整描述符语义（不可配置不可删）。
//   - OwnKeys: 整数索引升序在前，字符串键按插入顺序（OrdinaryOwnPropertyKeys）。
type PropBag struct {
	Descs map[string]PropertyDescriptor
	Order []string
}

// Empty 报告袋中没有任何自有属性（快速路径：避免为每个内建实例分配 map）。
func (b *PropBag) Empty() bool { return b == nil || len(b.Descs) == 0 }

// HasOwn 检查 name 是否为自有属性。
func (b *PropBag) HasOwn(name string) bool {
	if b == nil || b.Descs == nil {
		return false
	}
	_, ok := b.Descs[name]
	return ok
}

// OwnDescriptor 返回 name 的自有属性描述符。
func (b *PropBag) OwnDescriptor(name string) (PropertyDescriptor, bool) {
	if b == nil || b.Descs == nil {
		return PropertyDescriptor{}, false
	}
	d, ok := b.Descs[name]
	return d, ok
}

// DefineOwn 以完整描述符定义/覆盖自有属性。
func (b *PropBag) DefineOwn(name string, desc PropertyDescriptor) bool {
	if b.Descs == nil {
		b.Descs = make(map[string]PropertyDescriptor)
	}
	_, existed := b.Descs[name]
	b.Descs[name] = desc
	if !existed {
		found := false
		for _, k := range b.Order {
			if k == name {
				found = true
				break
			}
		}
		if !found {
			b.Order = append(b.Order, name)
		}
	}
	return true
}

// DeleteOwn 删除可配置的自有属性。不可配置返回 false；不存在按规范返回 true。
func (b *PropBag) DeleteOwn(name string) bool {
	if b == nil || b.Descs == nil {
		return true
	}
	d, ok := b.Descs[name]
	if !ok {
		return true
	}
	if !d.Configurable {
		return false
	}
	delete(b.Descs, name)
	for i, k := range b.Order {
		if k == name {
			b.Order = append(b.Order[:i], b.Order[i+1:]...)
			break
		}
	}
	return true
}

// OwnKeys 返回全部自有属性键（整数索引升序在前，字符串键按插入顺序）。
func (b *PropBag) OwnKeys() []string {
	if b == nil || len(b.Descs) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(b.Descs))
	var indexKeys, strKeys []string
	add := func(k string) {
		if seen[k] {
			return
		}
		seen[k] = true
		if IsArrayIndexKey(k) {
			indexKeys = append(indexKeys, k)
		} else {
			strKeys = append(strKeys, k)
		}
	}
	for _, k := range b.Order {
		if _, ok := b.Descs[k]; ok {
			add(k)
		}
	}
	var rest []string
	for k := range b.Descs {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	if len(rest) > 0 {
		sort.Strings(rest)
		for _, k := range rest {
			add(k)
		}
	}
	sort.Slice(indexKeys, func(i, j int) bool {
		ni, _ := Atoi(indexKeys[i])
		nj, _ := Atoi(indexKeys[j])
		return ni < nj
	})
	out := make([]string, 0, len(indexKeys)+len(strKeys))
	out = append(out, indexKeys...)
	out = append(out, strKeys...)
	return visibleKeys(out)
}

// EnumerableOwnKeys 返回可枚举的自有属性键（Object.keys / for-in 口径）。
func (b *PropBag) EnumerableOwnKeys() []string {
	all := b.OwnKeys()
	out := make([]string, 0, len(all))
	for _, k := range all {
		if d, ok := b.OwnDescriptor(k); ok && d.Enumerable {
			out = append(out, k)
		}
	}
	return out
}

// Get 读取自有属性。未命中返回 (nil, false)。
// 访问器以 receiver 为 this 展开（getter 抛错经回调桥交给调用方消费）。
func (b *PropBag) Get(name string, receiver Value) (Value, bool) {
	if b == nil || b.Descs == nil {
		return nil, false
	}
	desc, ok := b.Descs[name]
	if !ok {
		return nil, false
	}
	if acc, isAcc := desc.Value.(*Accessor); isAcc {
		if acc.Getter != nil && IsCallable(acc.Getter) {
			return CallFunction(acc.Getter, receiver), true
		}
		return UndefinedSingleton, true
	}
	if desc.Value == nil {
		return UndefinedSingleton, true
	}
	return desc.Value, true
}

// Set 处理对自有属性的赋值：
//   - 自有数据属性可写则改值（保留属性特征），不可写静默失败；
//   - 自有访问器调 setter（无 setter 静默失败）；
//   - 都返回 true（调用方不应再新建属性）。
//
// 未命中自有属性返回 false，由调用方继续走"原型链描述符检查 / 新建".
func (b *PropBag) Set(name string, receiver Value, val Value) bool {
	if b == nil || b.Descs == nil {
		return false
	}
	desc, ok := b.Descs[name]
	if !ok {
		return false
	}
	if acc, isAcc := desc.Value.(*Accessor); isAcc {
		if acc.Setter != nil && IsCallable(acc.Setter) {
			CallFunction(acc.Setter, receiver, val)
		}
		return true
	}
	if desc.Writable {
		desc.Value = val
		b.DefineOwn(name, desc)
	}
	return true
}

// SetNew 新建/覆盖一个普通赋值语义的自有数据属性（全 true）。
func (b *PropBag) SetNew(name string, val Value) {
	b.DefineOwn(name, DataProperty(val))
}

// Freeze 按 Object.seal / Object.freeze 语义改写自有属性特征。
func (b *PropBag) Freeze(freeze bool) {
	if b == nil {
		return
	}
	for k, d := range b.Descs {
		d.Configurable = false
		if freeze {
			d.Writable = false
		}
		b.Descs[k] = d
	}
}

// LookupProtoDescriptor 沿 v 的原型链查找 name 的自有描述符（不触发 getter）。
// 供各类型 SetProperty 在自有属性未命中时判断原型链上的访问器 / 不可写数据属性。
func LookupProtoDescriptor(v Value, name string) (PropertyDescriptor, bool) {
	gp, ok := v.(interface{ GetProto() Value })
	if !ok {
		return PropertyDescriptor{}, false
	}
	for p := gp.GetProto(); p != nil && p != NullSingleton && p != UndefinedSingleton; {
		if st, ok := p.(OwnPropertyStore); ok {
			if d, found := st.OwnDescriptor(name); found {
				return d, true
			}
		}
		nxt, ok := p.(interface{ GetProto() Value })
		if !ok {
			break
		}
		p = nxt.GetProto()
	}
	return PropertyDescriptor{}, false
}

// BagGetProperty 是内建实例 GetProperty 的通用实现：先查自有属性袋，
// 未命中再沿原型链查（原型为 *Object 时走其 GetProperty）。
func BagGetProperty(bag *PropBag, self Value, name string) (Value, bool) {
	if v, ok := bag.Get(name, self); ok {
		return v, true
	}
	if gp, ok := self.(interface{ GetProto() Value }); ok {
		if p := gp.GetProto(); p != nil {
			return p.GetProperty(name)
		}
	}
	return nil, false
}

// BagSetProperty 是内建实例 SetProperty 的通用实现（普通对象 [[Set]]）：
// 自有属性 → 原型链访问器/不可写检查 → 可扩展则新建 expando。
func BagSetProperty(bag *PropBag, nonExtensible *bool, self Value, name string, val Value) {
	if bag.Set(name, self, val) {
		return
	}
	if desc, found := LookupProtoDescriptor(self, name); found {
		if acc, isAcc := desc.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, self, val)
			}
			return
		}
		if !desc.Writable {
			return
		}
	}
	if !*nonExtensible {
		bag.SetNew(name, val)
	}
}
