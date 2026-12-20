package object

import (
	"math"
	"sort"
)

// ArrayBuffer prototype registry (realm-aware getters live in realm.go).
var (
	ArrayBufferProto       Value
	SharedArrayBufferProto Value
)

func SetArrayBufferProto(p Value)       { ArrayBufferProto = p }
func SetSharedArrayBufferProto(p Value) { SharedArrayBufferProto = p }

var (
	_ OwnPropertyStore = (*ArrayBuffer)(nil)
	_ PropDeleter      = (*ArrayBuffer)(nil)
	_ ExtensibleObject = (*ArrayBuffer)(nil)
)

// GetProto returns the instance [[Prototype]].
func (b *ArrayBuffer) GetProto() Value {
	if b.Proto != nil {
		return b.Proto
	}
	if b.Shared {
		return GetSharedArrayBufferProto()
	}
	return GetArrayBufferProto()
}

// ===== OwnPropertyStore =====

func (b *ArrayBuffer) OwnKeys() []string {
	if len(b.PropDescs) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(b.PropDescs))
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
	for _, k := range b.propOrder {
		if _, ok := b.PropDescs[k]; ok {
			add(k)
		}
	}
	var rest []string
	for k := range b.PropDescs {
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
	out := make([]string, 0, len(indexKeys)+len(strKeys))
	out = append(out, indexKeys...)
	out = append(out, strKeys...)
	return visibleKeys(out)
}

func (b *ArrayBuffer) EnumerableOwnKeys() []string {
	all := b.OwnKeys()
	out := make([]string, 0, len(all))
	for _, k := range all {
		if d, ok := b.OwnDescriptor(k); ok && d.Enumerable {
			out = append(out, k)
		}
	}
	return out
}

func (b *ArrayBuffer) HasOwn(name string) bool {
	_, ok := b.PropDescs[name]
	return ok
}

func (b *ArrayBuffer) OwnDescriptor(name string) (PropertyDescriptor, bool) {
	d, ok := b.PropDescs[name]
	return d, ok
}

func (b *ArrayBuffer) DefineOwn(name string, desc PropertyDescriptor) bool {
	if b.PropDescs == nil {
		b.PropDescs = make(map[string]PropertyDescriptor)
	}
	_, existed := b.PropDescs[name]
	b.PropDescs[name] = desc
	if !existed {
		found := false
		for _, k := range b.propOrder {
			if k == name {
				found = true
				break
			}
		}
		if !found {
			b.propOrder = append(b.propOrder, name)
		}
	}
	return true
}

func (b *ArrayBuffer) DeleteOwn(name string) bool {
	d, ok := b.PropDescs[name]
	if !ok {
		return true
	}
	if !d.Configurable {
		return false
	}
	delete(b.PropDescs, name)
	for i, k := range b.propOrder {
		if k == name {
			b.propOrder = append(b.propOrder[:i], b.propOrder[i+1:]...)
			break
		}
	}
	return true
}

func (b *ArrayBuffer) IsExtensible() bool { return !b.NonExtensible }
func (b *ArrayBuffer) PreventExtensions() { b.NonExtensible = true }

func (b *ArrayBuffer) freezeProperties(freeze bool) {
	for k, d := range b.PropDescs {
		d.Configurable = false
		if freeze {
			d.Writable = false
		}
		b.PropDescs[k] = d
	}
}

// ===== property access =====

func (b *ArrayBuffer) lookupProtoDescriptor(name string) (PropertyDescriptor, bool) {
	for p := b.GetProto(); p != nil && p != NullSingleton && p != UndefinedSingleton; {
		if st, ok := p.(OwnPropertyStore); ok {
			if d, found := st.OwnDescriptor(name); found {
				return d, true
			}
		}
		gp, ok := p.(interface{ GetProto() Value })
		if !ok {
			break
		}
		p = gp.GetProto()
	}
	return PropertyDescriptor{}, false
}

func (b *ArrayBuffer) GetProperty(name string) (Value, bool) {
	return b.GetPropertyWithReceiver(name, b)
}

func (b *ArrayBuffer) GetPropertyWithReceiver(name string, receiver Value) (Value, bool) {
	if desc, ok := b.OwnDescriptor(name); ok {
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
	proto := b.GetProto()
	if proto != nil && proto != NullSingleton && proto != UndefinedSingleton {
		if po, ok := proto.(*Object); ok {
			return po.GetPropertyWithReceiver(name, receiver)
		}
		if gr, ok := proto.(interface {
			GetPropertyWithReceiver(string, Value) (Value, bool)
		}); ok {
			return gr.GetPropertyWithReceiver(name, receiver)
		}
		if g, ok := proto.(interface{ GetProperty(string) (Value, bool) }); ok {
			return g.GetProperty(name)
		}
	}
	return nil, false
}

func (b *ArrayBuffer) SetProperty(name string, val Value) {
	if desc, ok := b.OwnDescriptor(name); ok {
		if acc, isAcc := desc.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, b, val)
			}
			return
		}
		if desc.Writable {
			desc.Value = val
			b.DefineOwn(name, desc)
		}
		return
	}
	if desc, found := b.lookupProtoDescriptor(name); found {
		if acc, isAcc := desc.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, b, val)
			}
			return
		}
		if !desc.Writable {
			return
		}
	}
	if !b.NonExtensible {
		b.DefineOwn(name, DataProperty(val))
	}
}

// ===== ToNumber / ToIntegerOrInfinity (full ToPrimitive) =====

func toNumberFull(v Value) (float64, Value) {
	switch t := v.(type) {
	case *Number:
		return t.Value, nil
	case *Boolean:
		if t.Value {
			return 1, nil
		}
		return 0, nil
	case *String:
		return ParseJSNumber(t.Value), nil
	case *Null:
		return 0, nil
	case *BigInt:
		return 0, NewTypeError("Cannot convert a BigInt value to a number")
	case *Symbol:
		return 0, NewTypeError("Cannot convert a Symbol value to a number")
	}
	if v == nil || v == UndefinedSingleton {
		return math.NaN(), nil
	}
	prim, errv := toPrimitiveNumber(v)
	if errv != nil {
		return 0, errv
	}
	return toNumberFull(prim)
}

func toPrimitiveNumber(v Value) (Value, Value) {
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
				r := CallFunction(m, v, NewString("number"))
				if ev := TakeThrownValue(); ev != UndefinedSingleton {
					return nil, ev
				}
				if r == nil || IsObjectLike(r) {
					return nil, NewTypeError("Cannot convert object to primitive value")
				}
				return r, nil
			}
		}
	}
	for _, name := range []string{"valueOf", "toString"} {
		fn, ok := v.GetProperty(name)
		if !ok || fn == nil || !IsCallable(fn) {
			continue
		}
		r := CallFunction(fn, v)
		if ev := TakeThrownValue(); ev != UndefinedSingleton {
			return nil, ev
		}
		if r != nil && !IsObjectLike(r) {
			return r, nil
		}
	}
	return nil, NewTypeError("Cannot convert object to primitive value")
}

// ToIntegerOrInfinity implements the spec abstract operation (truncated
// float64; +/-Inf preserved; objects use full ToPrimitive(number)).
func ToIntegerOrInfinity(v Value) (float64, Value) {
	f, errv := toNumberFull(v)
	if errv != nil {
		return 0, errv
	}
	if math.IsNaN(f) {
		return 0, nil
	}
	if math.IsInf(f, 0) {
		return f, nil
	}
	return math.Trunc(f), nil
}
