package object

import (
	"bytes"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/dlclark/regexp2"
)

// RegExp 表示 JavaScript 的正则表达式对象。
//
// 除正则本体外, 实例还承载**自有属性存储** (PropDescs): 规范形态的自有属性
// 只有 lastIndex ({value, writable:true, enumerable:false, configurable:false}),
// 但用户可以在实例上 defineProperty 任意键 —— test262 正是靠「把 lastIndex 改
// 成不可写」来断言 @@match / @@replace 里的 Set(R,"lastIndex",v,true) 会抛
// TypeError。此前 lastIndex 只是裸结构体字段, 无从表达「不可写」, 于是
// 这 8 个用例全是假阳性通过 (详见 stdlib/regexp.go 的注释与 rEXjyz)。
type RegExp struct {
	Pattern string          // 原始正则表达式模式
	Flags   string          // 标志位 (g, i, m, s, u, y)
	Regexp  *regexp.Regexp  // Go 编译后的正则
	Regexp2 *regexp2.Regexp // 降级引擎（RE2 编译失败才启用，见 regexp_fallback.go）
	// noStartRegexp 是同一条 RE2 正则但把非 multiline 的起始锚点 ^ 换成永败
	// 断言。lastIndex > 0 时 RE2 只能对切片 input[start:] 匹配, 切片起点会被
	// 误当成文本绝对起点 —— /^|x/ 之类会把 ^ 在非零位置再匹配一次。
	noStartRegexp *regexp.Regexp
	// FallbackGroupNames 非 nil 时，降级引擎里的命名组已重写为 k1..kN
	// （.NET 组名字符集比 JS 窄，见 renameGroupsForFallback）；此切片
	// 按捕获组序号存真实 JS 组名（未命名组为 ""），SubexpNames 用它还原。
	FallbackGroupNames []string
	Global             bool // g 标志
	IgnoreCase         bool // i 标志
	Multiline          bool // m 标志
	DotAll             bool // s 标志
	Sticky             bool // y 标志 (粘性匹配)
	Unicode            bool // u 标志
	UnicodeSets        bool // v 标志 (unicodeSets, ES2024; 与 u 互斥)
	HasIndices         bool // d 标志 (匹配位置索引)
	mu                 sync.Mutex
	LastIndex          int // 上次匹配位置 (g/y 标志使用)

	// PropDescs 承载 defineProperty / 赋值落在实例上的自有属性描述符。
	// lastIndex 的规范描述符是懒建 (见 ownLastIndexDescriptor)。
	PropDescs map[string]PropertyDescriptor
	// propKeyOrder 记录 defineProperty 定义键的创建顺序 (OwnKeys 口径)。
	propKeyOrder []string
	// funcSymStore 提供实例自身的 Symbol 键属性槽 (SymbolPropertyStore)。
	// 此前 only 字符串 PropDescs: defineProperty(re, Symbol.replace, ...) /
	// re[Symbol.match] = ... 全被静默忽略, 覆写内置符号协议无效。
	funcSymStore
	// ProtoOverride 是派生类实例 (class MyRe extends RegExp) 的 [[Prototype]]
	// 覆盖 —— super() 回填的派生类原型 (MyRe.prototype)。普通实例为 nil,
	// GetProto 回落 RegExpProto。与 TypedArray.ProtoOverride 同法。
	ProtoOverride Value
	// NonExtensible 承载 [[Extensible]] 槽位 (round71)。
	NonExtensible bool
}

func (r *RegExp) Type() ObjectType { return REGEXP_OBJ }
func (r *RegExp) Inspect() string {
	return fmt.Sprintf("/%s/%s", r.Pattern, r.Flags)
}
func (r *RegExp) IsTruthy() bool { return true }

// GetProto 返回实例的 [[Prototype]]: 派生类实例为 ProtoOverride
// (class MyRe extends RegExp 的 MyRe.prototype), 普通实例为 %RegExp.prototype%。
//
// 原型链遍历的事实来源是鸭子类型入口 `interface{ GetProto() Value }`。此前
// *RegExp 缺这个方法, 链在实例处断掉 —— 即便 RegExpProto 已装配, 经链式
// 查找 (symbol 成员 / getPrototypeOf) 的读法仍取不到 exec / @@match 等成员。
func (r *RegExp) GetProto() Value {
	if r.ProtoOverride != nil {
		return r.ProtoOverride
	}
	return GetRegExpProto()
}

// getProtoProperty 沿原型链查 name, 并以 r 作为 receiver 调用访问器 getter。
// 用于 flags 这类规范上定义在 %RegExp.prototype% 的访问器: 用户覆写/重定义
// 原型上的 flags getter 时必须命中覆写版本, 而不能被实例侧快路径截胡。
func (r *RegExp) getProtoProperty(name string) (Value, bool) {
	lookup := func(proto Value) (Value, bool) {
		if proto == nil {
			return nil, false
		}
		if p, ok := proto.(*Object); ok {
			return p.getProperty(name, r)
		}
		if gr, ok := proto.(interface {
			GetPropertyWithReceiver(string, Value) (Value, bool)
		}); ok {
			return gr.GetPropertyWithReceiver(name, r)
		}
		return proto.GetProperty(name)
	}
	if r.ProtoOverride != nil {
		if v, ok := lookup(r.ProtoOverride); ok {
			return v, true
		}
	}
	if p := GetRegExpProto(); p != nil {
		return lookup(p)
	}
	return nil, false
}

// protoChainGet 沿 ProtoOverride (若派生类原型存在) 或 RegExpProto 链查 name,
// 供 GetProperty 的原型回退段使用。override 原型优先于内建原型。
func (r *RegExp) protoChainGet(name string) (Value, bool) {
	if r.ProtoOverride != nil {
		if o, ok := r.ProtoOverride.(interface {
			GetProperty(string) (Value, bool)
		}); ok {
			if v, found := o.GetProperty(name); found {
				return v, true
			}
		}
	}
	if p := GetRegExpProto(); p != nil {
		return p.GetProperty(name)
	}
	return nil, false
}

// ownLastIndexDescriptor 返回 lastIndex 的规范自有描述符:
// {writable:true, enumerable:false, configurable:false}。
func (r *RegExp) ownLastIndexDescriptor() PropertyDescriptor {
	return PropertyDescriptor{
		Value:        NewNumber(float64(r.LastIndex)),
		Writable:     true,
		Enumerable:   false,
		Configurable: false,
	}
}

func (r *RegExp) GetProperty(name string) (Value, bool) {
	// (1) 显式定义过的自有属性: 访问器调 getter (this = 实例), 数据属性取
	// 描述符里的值。r.exec = fn 也落在这里 (SetProperty 走 DefineOwn)。
	if d, ok := r.PropDescs[name]; ok && !d.Deleted {
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Getter != nil && IsCallable(acc.Getter) {
				return CallFunction(acc.Getter, r), true
			}
			return UndefinedSingleton, true
		}
		if d.Value == nil {
			return UndefinedSingleton, true
		}
		return d.Value, true
	}
	switch name {
	case "source":
		return NewString(r.Pattern), true
	case "flags":
		// 规范里 flags 是 %RegExp.prototype% 上的泛型访问器, 实例没有自有
		// "flags" 属性。引擎快路径若直接拼内部标志位, 会无视原型上被重定义
		// 的 flags getter (matchAll/flags-undefined-throws 等用例)。
		if v, ok := r.getProtoProperty("flags"); ok {
			return v, true
		}
		// 回落: 原型缺失时按 sec-get-regexp.prototype.flags 顺序拼 d g i m s u v y。
		// 与 stdlib/regexp.go 的泛型 flags getter 保持一致口径。
		var b strings.Builder
		if r.HasIndices {
			b.WriteByte('d')
		}
		if r.Global {
			b.WriteByte('g')
		}
		if r.IgnoreCase {
			b.WriteByte('i')
		}
		if r.Multiline {
			b.WriteByte('m')
		}
		if r.DotAll {
			b.WriteByte('s')
		}
		if r.Unicode {
			b.WriteByte('u')
		}
		if r.UnicodeSets {
			b.WriteByte('v')
		}
		if r.Sticky {
			b.WriteByte('y')
		}
		return NewString(b.String()), true
	case "global":
		return NewBoolean(r.Global), true
	case "ignoreCase":
		return NewBoolean(r.IgnoreCase), true
	case "multiline":
		return NewBoolean(r.Multiline), true
	case "dotAll":
		return NewBoolean(r.DotAll), true
	case "sticky":
		return NewBoolean(r.Sticky), true
	case "unicode":
		return NewBoolean(r.Unicode), true
	case "unicodeSets":
		return NewBoolean(r.UnicodeSets), true
	case "hasIndices":
		return NewBoolean(r.HasIndices), true
	case "lastIndex":
		// 事实来源始终是 LastIndex 字段 (描述符只承载可写性等元数据),
		// 二者在 DefineOwn / SetProperty 处保持同步。
		return NewNumber(float64(r.LastIndex)), true
	}
	return r.protoChainGet(name)
}

func (r *RegExp) SetProperty(name string, val Value) {
	r.SetPropertyResult(name, val)
}

// SetPropertyResult 返回 [[Set]] 是否成功 (严格模式据此抛 TypeError)。
func (r *RegExp) SetPropertyResult(name string, val Value) bool {
	// 显式描述符优先: 访问器调 setter, 不可写数据属性静默失败 (非严格模式),
	// 与 *Array.SetProperty / *Object.SetProperty 的口径一致。
	if d, ok := r.PropDescs[name]; ok && !d.Deleted {
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, r, val)
				return true
			}
			return false
		}
		if !d.Writable {
			return false
		}
		d.Value = val
		r.PropDescs[name] = d
		if name != "lastIndex" {
			return true
		}
	}
	if name == "lastIndex" {
		if num, ok := val.(*Number); ok {
			// int 不能承载 Infinity / 2^53 以上 / NaN: 直接 int(f) 在 amd64
			// 溢出成 MinInt64 → 之后 ToLength 读成 0 → /./g.exec 在极大
			// lastIndex 下错误命中 (failure-lastindex-set)。这些值原样存进
			// 描述符 (规范 lastIndex 只是普通数据属性, 任意值都合法),
			// 匹配逻辑经 GetProperty 读到原值再 ToLength。
			if math.IsNaN(num.Value) || math.IsInf(num.Value, 0) || num.Value > 9.007199254740991e15 || num.Value < -9.007199254740991e15 {
				r.LastIndex = 0
				if d, exists := r.PropDescs[name]; exists && !d.Deleted {
					if _, isAcc := d.Value.(*Accessor); !isAcc && d.Writable {
						d.Value = val
						r.PropDescs[name] = d
					} else if isAcc {
						r.PropDescs[name] = d
						r.DefineOwn(name, PropertyDescriptor{Value: val, Writable: true, Enumerable: false, Configurable: false})
					} else {
						r.PropDescs[name] = d
					}
				} else {
					r.DefineOwn(name, PropertyDescriptor{Value: val, Writable: true, Enumerable: false, Configurable: false})
				}
				return true
			}
			r.LastIndex = int(num.Value)
			// 同步描述符里的值 (若有), 使 getOwnPropertyDescriptor 读到的
			// value 与实际匹配位置一致。
			if d, exists := r.PropDescs[name]; exists && !d.Deleted {
				if _, isAcc := d.Value.(*Accessor); !isAcc {
					d.Value = val
					r.PropDescs[name] = d
				}
			}
			return true
		}
		// 非数值写入: lastIndex 是普通可写数据属性, 规范允许存任意值
		// (propertyHelper 的 isWritable 用 "unlikelyValue" 探测可写性)。
		// 落进描述符承载 (GetProperty 已优先读描述符值), 字段不动 ——
		// 匹配逻辑仍以数值字段为准, 下一次数值写入会覆盖回来。
		if d, exists := r.PropDescs[name]; exists && !d.Deleted {
			if _, isAcc := d.Value.(*Accessor); !isAcc {
				d.Value = val
				r.PropDescs[name] = d
			}
			return true
		}
		r.DefineOwn(name, PropertyDescriptor{Value: val, Writable: true, Enumerable: false, Configurable: false})
		return true
	}
	// RegExp.prototype 的 getter-only 访问器 (source/global/ignoreCase/
	// multiline/dotAll/sticky/unicode/unicodeSets/hasIndices/flags):
	// 实例无自有描述符时, OrdinarySet 沿原型链查到无 setter 的访问器必须
	// 返回 false, 不能新建可写自有数据属性把原型 getter 覆盖掉
	// (S15.10.7.2/3/4_A10 族)。若派生类原型另装了 setter, 则按 setter 调用。
	if isRegExpProtoAccessorKey(name) {
		var protoStart Value = r.ProtoOverride
		if protoStart == nil {
			protoStart = GetRegExpProto()
		}
		if pdesc, found := inheritedPropertyDescriptor(protoStart, name); found {
			if acc, isAcc := pdesc.Value.(*Accessor); isAcc {
				if acc.Setter != nil && IsCallable(acc.Setter) {
					CallFunction(acc.Setter, r, val)
					return true
				}
				return false
			}
		}
	}
	// 其余键 (r.exec = fn / r.foo = 1) 落成普通自有数据属性。
	if _, exists := r.PropDescs[name]; !exists && r.NonExtensible {
		return false
	}
	r.DefineOwn(name, DataProperty(val))
	return true
}

// isRegExpProtoAccessorKey 列举 21.2.5 定义在 %RegExp.prototype% 上的
// getter-only 访问器键 (lastIndex 是实例自有可写数据属性, 不在此列)。
func isRegExpProtoAccessorKey(name string) bool {
	switch name {
	case "source", "global", "ignoreCase", "multiline", "dotAll", "sticky",
		"unicode", "unicodeSets", "hasIndices", "flags":
		return true
	}
	return false
}

// IsExtensible / PreventExtensions / freezeProperties 让 *RegExp 满足
// extensibility / ExtensibleObject 接口。
func (r *RegExp) IsExtensible() bool { return !r.NonExtensible }
func (r *RegExp) PreventExtensions() {
	r.NonExtensible = true
	r.MarkNonExtensible()
}

func (r *RegExp) freezeProperties(freeze bool) {
	if r.PropDescs == nil {
		r.PropDescs = make(map[string]PropertyDescriptor)
	}
	if d, ok := r.PropDescs["lastIndex"]; ok {
		if !d.Deleted {
			d.Configurable = false
			if freeze {
				d.Writable = false
			}
			r.PropDescs["lastIndex"] = d
		}
	} else {
		d := r.ownLastIndexDescriptor()
		d.Configurable = false
		if freeze {
			d.Writable = false
		}
		r.PropDescs["lastIndex"] = d
	}
	for k, d := range r.PropDescs {
		if d.Deleted {
			continue
		}
		d.Configurable = false
		if freeze {
			d.Writable = false
		}
		r.PropDescs[k] = d
	}
	r.freezeSymbolProps(freeze)
}

// SetLastIndexStrict 按规范 Set(R, "lastIndex", v, true) 的语义写入:
// 「严格」写入 —— 不可写 / 只有 getter 的访问器 ⇒ 返回 false, 调用方据此抛
// TypeError (ReturnIfAbrupt)。这是 @@match / @@replace 步骤 8.c / 15.c 的落点。
//
// Gox 的 Value.SetProperty 没有返回值, 无法表达严格 Set, 故单开这个方法。
func (r *RegExp) SetLastIndexStrict(v int) bool {
	if d, ok := r.PropDescs["lastIndex"]; ok && !d.Deleted {
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Setter == nil || !IsCallable(acc.Setter) {
				return false
			}
			CallFunction(acc.Setter, r, NewNumber(float64(v)))
			return true
		}
		if !d.Writable {
			return false
		}
		d.Value = NewNumber(float64(v))
		r.PropDescs["lastIndex"] = d
	}
	r.LastIndex = v
	return true
}

// SetLastIndexValueStrict 与 SetLastIndexStrict 同语义, 但接受任意 JS 值
// (规范 Set(R, "lastIndex", prev, true) 的恢复路径要还原任意 prior 值,
// 例如 Symbol.search 保存的对象/字符串 —— 不能经 int 归一化)。
func (r *RegExp) SetLastIndexValueStrict(val Value) bool {
	if d, ok := r.PropDescs["lastIndex"]; ok && !d.Deleted {
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Setter == nil || !IsCallable(acc.Setter) {
				return false
			}
			CallFunction(acc.Setter, r, val)
			return true
		}
		if !d.Writable {
			return false
		}
		d.Value = val
		r.PropDescs["lastIndex"] = d
	}
	if n, ok := val.(*Number); ok && !math.IsNaN(n.Value) && !math.IsInf(n.Value, 0) &&
		n.Value <= 9.007199254740991e15 && n.Value >= -9.007199254740991e15 {
		r.LastIndex = int(n.Value)
	} else {
		r.LastIndex = 0
	}
	return true
}

// ===== OwnPropertyStore 五件套 (Object.defineProperty /
// getOwnPropertyDescriptor / getOwnPropertyNames / hasOwn 的统一落点) =====

func (r *RegExp) OwnKeys() []string {
	// OrdinaryOwnPropertyKeys: 整数索引键升序在前，字符串键
	// (lastIndex 最先创建，随后按定义顺序) 在后。
	var indexKeys, strKeys []string
	var idxVals []int
	add := func(k string) {
		if IsArrayIndexKey(k) {
			n, _ := Atoi(k)
			indexKeys = append(indexKeys, k)
			idxVals = append(idxVals, n)
		} else {
			strKeys = append(strKeys, k)
		}
	}
	if !deletedProp(r.PropDescs, "lastIndex") {
		add("lastIndex")
	}
	for _, k := range r.propKeyOrder {
		if k == "lastIndex" || deletedProp(r.PropDescs, k) {
			continue
		}
		add(k)
	}
	// 索引键升序 (插入排序，通常很少几个)
	for i := 1; i < len(indexKeys); i++ {
		for j := i; j > 0 && idxVals[j-1] > idxVals[j]; j-- {
			indexKeys[j-1], indexKeys[j] = indexKeys[j], indexKeys[j-1]
			idxVals[j-1], idxVals[j] = idxVals[j], idxVals[j-1]
		}
	}
	out := make([]string, 0, len(indexKeys)+len(strKeys))
	out = append(out, indexKeys...)
	out = append(out, strKeys...)
	return visibleKeys(out)
}

// EnumerableOwnKeys 返回可枚举自有键: lastIndex 恒不可枚举, 故默认为空 ——
// Object.keys(/a/g) 与 Node 一致为 []。用户 defineProperty 出的可枚举键照列。
func (r *RegExp) EnumerableOwnKeys() []string {
	all := r.OwnKeys()
	var keys []string
	for _, k := range all {
		d, ok := r.PropDescs[k]
		if !ok || d.Deleted || !d.Enumerable {
			continue
		}
		keys = append(keys, k)
	}
	return keys
}

func (r *RegExp) HasOwn(name string) bool {
	_, ok := r.OwnDescriptor(name)
	return ok
}

func (r *RegExp) OwnDescriptor(name string) (PropertyDescriptor, bool) {
	if d, ok := r.PropDescs[name]; ok {
		if d.Deleted {
			return PropertyDescriptor{}, false
		}
		return d, true
	}
	if name == "lastIndex" {
		return r.ownLastIndexDescriptor(), true
	}
	return PropertyDescriptor{}, false
}

func (r *RegExp) DefineOwn(name string, desc PropertyDescriptor) bool {
	if r.PropDescs == nil {
		r.PropDescs = make(map[string]PropertyDescriptor)
	}
	if _, exists := r.PropDescs[name]; !exists && name != "lastIndex" {
		r.propKeyOrder = append(r.propKeyOrder, name)
	}
	r.PropDescs[name] = desc
	// 数据描述符的 lastIndex: 把值同步进字段, 使匹配逻辑仍以结构体字段为准。
	if name == "lastIndex" {
		if _, isAcc := desc.Value.(*Accessor); !isAcc {
			if n, ok := desc.Value.(*Number); ok {
				r.LastIndex = int(n.Value)
			}
		}
	}
	return true
}

// DeleteOwn 删除实例的可配置自有属性。lastIndex 规范恒不可配置 ⇒ false。
func (r *RegExp) DeleteOwn(name string) bool {
	if d, ok := r.PropDescs[name]; ok {
		if d.Deleted {
			return true
		}
		if !d.Configurable {
			return false
		}
		delete(r.PropDescs, name)
		for i, k := range r.propKeyOrder {
			if k == name {
				r.propKeyOrder = append(r.propKeyOrder[:i], r.propKeyOrder[i+1:]...)
				break
			}
		}
		return true
	}
	if name == "lastIndex" {
		return false
	}
	return true
}

// isRegExpFlagRune 报告 r 是否为 ECMAScript 合法的正则标志字符。
func isRegExpFlagRune(r rune) bool {
	switch r {
	case 'd', 'g', 'i', 'm', 's', 'u', 'v', 'y':
		return true
	}
	return false
}

// NewRegExp 创建正则表达式对象。
func NewRegExp(pattern, flags string) (*RegExp, error) {
	r := &RegExp{
		Pattern: pattern,
		Flags:   flags,
	}

	// 解析标志 (规范 12.2.5.1 / 22.2.3.1: RegularExpressionFlags 不得重复)。
	// 仅对合法标志字符判重; 非法字符维持既有忽略行为 —— 否则像
	// `"error"` 这类非规范 flags 里的重复 'r' 会误报 SyntaxError,
	// 破坏既有 S15.10.4.1_A8_T* 用例的 ToString 异常传播顺序。
	seenFlags := map[rune]bool{}
	for _, f := range flags {
		if !isRegExpFlagRune(f) {
			// 规范 22.2.3.1: 标志里出现 g/i/m/s/u/v/y/d 之外的字符必须
			// 抛 SyntaxError (round74: 此前静默忽略, S15.10.3.1_A2_* /
			// S15.10.4.1_A2_* 族因此漏报)。
			return nil, fmt.Errorf("SyntaxError: Invalid regular expression: %s: invalid flags", pattern)
		}
		if seenFlags[f] {
			return nil, fmt.Errorf("SyntaxError: Invalid regular expression: %s: invalid flags", pattern)
		}
		seenFlags[f] = true
		switch f {
		case 'g':
			r.Global = true
		case 'i':
			r.IgnoreCase = true
		case 'm':
			r.Multiline = true
		case 's':
			r.DotAll = true
		case 'y':
			// y (sticky): 匹配必须从 lastIndex 处开始
			r.Sticky = true
		case 'u':
			// u (unicode): 按 Unicode 码点处理模式
			r.Unicode = true
		case 'v':
			// v (unicodeSets, ES2024): 类集合语法, 与 u 互斥
			r.UnicodeSets = true
		case 'd':
			// d (hasIndices): exec 结果附带 indices 匹配位置
			r.HasIndices = true
		}
	}

	// u 与 v 互斥 (ES2024 sec-regexp-pattern-flags): 同用 → SyntaxError
	if r.Unicode && r.UnicodeSets {
		return nil, fmt.Errorf("SyntaxError: Invalid regular expression: %s: invalid flags", pattern)
	}

	// u 模式禁用 Annex B 兼容扩展的早错 (unicode_restricted_* 族):
	// IdentityEscape[~U] / LegacyOctalEscapeSequence / 区间里的 ClassEscape /
	// 独立括号。必须在两条引擎路径之前统一拦, RE2 与 regexp2 都放宽了它们。
	if r.Unicode {
		if uerr := checkUnicodeAnnexBErrors(pattern); uerr != nil {
			return nil, fmt.Errorf("SyntaxError: Invalid regular expression: %s", pattern)
		}
	}

	// lookaround 不可量词化早错误 (rvDg77 补充, round4 泛化到 lookahead):
	// (?<=…)? 等 .NET 会放行；u/v 标志下 (?=…)? 按规范也必须 SyntaxError。
	if err := checkAssertionsNotQuantifiable(pattern, r.Unicode || r.UnicodeSets); err != nil {
		return nil, fmt.Errorf("SyntaxError: Invalid regular expression: %s", pattern)
	}

	// 组名早错误 + 组名转义解码 (rvDg77): 必须在两条引擎路径之前统一做 ——
	// RE2 会放行 (?<$> 这类非法名, .NET 拒绝名字里的 \uXXXX 转义形态。
	if derr := checkDuplicateGroupNames(pattern); derr != nil {
		return nil, fmt.Errorf("SyntaxError: Invalid regular expression: %s: %s", pattern, derr)
	}
	cleaned, gerr := preprocessGroupNames(pattern)
	if gerr != nil {
		return nil, fmt.Errorf("SyntaxError: Invalid regular expression: %s: Invalid capture group name", pattern)
	}
	pattern = cleaned
	r.Pattern = pattern

	// regexp-modifiers (ES2025) 组头早错误校验: (?mods-removed:...)。
	// 规则: 修饰符只能是 dimgsvy（g/u 不可作内联修饰符），添加/移除集合
	// 各自不得重复、二者不得重叠。(?s-s:a) 这类必须 SyntaxError。
	// （test262 RegExp/syntax-err-arithmetic-modifiers-* 族）
	if err := checkModifiersGroup(pattern); err != nil {
		return nil, fmt.Errorf("SyntaxError: Invalid regular expression: %s: %s", pattern, err)
	}

	// 转换 JS 正则到 Go 正则
	goPattern := jsToGoRegex(pattern, r.IgnoreCase, r.Multiline, r.DotAll, r.Unicode, r.UnicodeSets)
	re, err := regexp.Compile(goPattern)
	if err == nil && !r.Multiline {
		if ns, ok := disableStartAnchors(goPattern); ok {
			if nre, nerr := regexp.Compile(ns); nerr == nil {
				r.noStartRegexp = nre
			}
		}
	}
	if err != nil {
		// T2 根因单 rvDg77: RE2 无回溯, lookbehind / \k<name> / \1 / (?i-:…)
		// 一律编译失败。用 regexp2 降级重试 —— 只有原本必败的模式才走到这,
		// RE2 主路径行为不变 (零退潮是结构保证)。
		// T2 第二层 (2026-11-18): 含命名组的模式也降级 —— RE2 组名只认
		// ASCII word 字符, `(?<$>a)` / `(?<π>a)` 这类 JS 合法组名 RE2 必败
		// 而从未落到降级引擎。降级前统一重写组名 (见 renameGroupsForFallback)。
		if !hasFallbackTrigger(pattern, r) && !strings.Contains(pattern, "(?<") {
			return nil, fmt.Errorf("SyntaxError: Invalid regular expression: %s", pattern)
		}
		fbPattern := pattern
		if strings.Contains(pattern, "(?<") {
			fbPattern, r.FallbackGroupNames = renameGroupsForFallback(pattern)
		}
		re2, ferr := compileFallback(fbPattern, r)
		if ferr != nil {
			return nil, fmt.Errorf("SyntaxError: Invalid regular expression: %s", pattern)
		}
		r.Regexp2 = re2
		return r, nil
	}
	r.Regexp = re
	return r, nil
}

// jsToGoRegex 将 JS 正则模式转换为 Go 正则模式 (简化)。
func jsToGoRegex(pattern string, ignoreCase, multiline, dotAll, unicode, unicodeSets bool) string {
	// Go 的 regexp 使用 RE2 语法，大部分与 JS 兼容
	// 主要差异: JS 的 \d, \w, \s 等在 Go 中需要使用 (?i) 等标志
	// \uXXXX / \u{...} 是 JS 有而 RE2 没有的 —— 先翻译成 \x{...}
	result := pattern
	if unicodeSets {
		// v 标志 (unicodeSets, ES2024): 类集合语法 (嵌套类/集合运算/\q 字符串)
		// 物化为 RE2 区间。属性转义 \p{...} 由类集合解析器一并处理, 不再走
		// translatePropertyEscapes (两遍处理会互相干扰)。
		var err error
		result, err = translateVModeClasses(result)
		if err != nil {
			// 语法错误: 注入超出 Unicode 上限的码点令 RE2 必然编译失败
			// (规格要求的 SyntaxError), 与既有 Translate 失败路径同款。
			result = `\x{110000}`
		} else {
			// 类集合解析器只处理字符类内的 \p{...}; 类外裸属性转义
			// (如 /\p{Script=Han}/v) 仍需在此翻译为 RE2 区间。
			result = translateBarePropertyEscapes(result)
		}
	} else if unicode {
		// \p{...}/\P{...} 属性转义 (rFXXbq: RegExp/property-escapes 447 例):
		// RE2 只认短类别 (Lu) / 规范脚本名 (Greek) / 35 个二元属性;
		// JS 的 Name=Value 形态、长类别名、4 字母脚本别名、派生二元属性
		// 在此统一翻译成 RE2 等价形式。
		result = translatePropertyEscapes(result)
	}
	if !unicodeSets {
		result = translateAnnexBLegacy(result, unicode)
	}
	result = translateUnicodeEscapes(result, unicode)

	// T2 第三层 (2026-11-18): 非 u 模式的裸 '.' 物化为**单码元**类。
	// JS 的 '.' 匹配一个 UTF-16 码元 —— astral 字符是两个码元, 单个 '.'
	// 永远吃不下 ("\u{10300}" 对 ^.$ 必不匹配, 即使 (?s:.) 也不行)。
	// RE2 按码点匹配, '.' 会把整个 astral rune 吃掉 —— 语义偏差
	// (regexp-modifiers add-dotAll 等 5 例)。物化后顺带修掉既有偏差:
	// 非 s 时 JS 还排除 \r / \u2028 / \u2029, RE2 的 '.' 只排除 \n。
	// u/v 模式 '.' 按码点读, RE2 原生语义正确, 不动。
	if !unicode && !unicodeSets {
		result = materializeJSDots(result, dotAll)
	}

	// 添加标志前缀
	prefix := ""
	if ignoreCase {
		prefix += "i"
	}
	if multiline {
		prefix += "m"
	}
	if dotAll {
		// Go 的 regexp 不直接支持 s 标志，但可以用 (?s) 前缀
		prefix += "s"
	}
	if prefix != "" {
		result = "(?" + prefix + ")" + result
	}

	return result
}

// translateAnnexBLegacy 翻译 Annex B 允许但 RE2 不接受的 JS 正则形态
// (round74 根因簇, S15.10.2.13_* / S15.10.2.10_* / S15.10.4.1_A8_* 族):
//   - `[]` (空字符类, 永不匹配) → `[^\x{0}-\x{10FFFF}]`;
//   - `[^]` (匹配任意码元) → `[\x{0}-\x{10FFFF}]`;
//   - 字符类内 `\b` → 退格 U+0008 (`\x{8}`) (universe 内外均合法);
//   - 非 unicode 模式下 `\c` + ASCII 字母 → 控制字符 (码点 & 0x1F)。
//
// 只在类外/类内边界扫描, 转义序列原样保留。
func translateAnnexBLegacy(pattern string, unicode bool) string {
	if !strings.ContainsAny(pattern, "[]\\") {
		return pattern
	}
	var b strings.Builder
	b.Grow(len(pattern) + 8)
	inClass := false
	for i := 0; i < len(pattern); {
		c := pattern[i]
		if c == '\\' {
			if i+1 >= len(pattern) {
				b.WriteByte(c)
				i++
				continue
			}
			n := pattern[i+1]
			if inClass && n == 'b' {
				b.WriteString(`\x{8}`)
				i += 2
				continue
			}
			if !unicode && n == 'c' && i+2 < len(pattern) {
				ch := pattern[i+2]
				if (ch >= 'A' && ch <= 'Z') || (ch >= 'a' && ch <= 'z') {
					b.WriteString(fmt.Sprintf(`\x{%X}`, ch&0x1f))
					i += 3
					continue
				}
			}
			b.WriteByte(c)
			b.WriteByte(n)
			i += 2
			continue
		}
		if !inClass && c == '[' {
			if i+1 < len(pattern) && pattern[i+1] == ']' {
				b.WriteString(`[^\x{0}-\x{10FFFF}]`)
				i += 2
				continue
			}
			if i+2 < len(pattern) && pattern[i+1] == '^' && pattern[i+2] == ']' {
				b.WriteString(`[\x{0}-\x{10FFFF}]`)
				i += 3
				continue
			}
			inClass = true
			b.WriteByte(c)
			i++
			continue
		}
		if inClass && c == ']' {
			inClass = false
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

// translateUnicodeEscapes 把 JS 正则的 \uXXXX 与 \u{HexDigits} 转义翻译成
// RE2 的 \x{HexDigits} (字符类内外都成立, [\u4e00-\u9fa5] 判 CJK 靠它)。
//
// 规则 (与 Node v22 逐条对齐):
//   - \uXXXX (4 位十六进制) → \x{XXXX}。两种模式都合法、语义相同;
//   - \u{X...} (1..6 位十六进制) 且带 u 标志 → \x{X...};
//   - \u{X...} **不带** u 标志 → 去掉反斜杠留字面 u (Annex B 的
//     IdentityEscape), 后面的 {...} 原样保留 —— Node 里 /\u{2}/ 真的匹配
//     "uu" (u + 量词), /\u{1F600}/ 匹配字面 "u{1F600}", RE2 对这两种
//     {...} 的解释恰好一致;
//   - 畸形 \u (后面既不是 4 位 hex 也不是 {hex}): 无 u 标志按 IdentityEscape
//     译成字面 u (Node 里 new RegExp("\\uz") 合法); 带 u 标志原样保留,
//     交给 regexp.Compile 报错 —— 与 JS 的 SyntaxError 一致;
//   - \\u... (转义的反斜杠后跟字面 u) 原样保留 —— 那是"反斜杠+u"两个
//     字符, 不是 unicode 转义。
//
// 已知局限: 非 u 标志下的代理对 (\uD83D\uDE00) 会被译成两个孤立的
// \x{d83d}\x{de00}, 匹配不了真实 UTF-8 文本里的 astral 字符 —— RE2 按
// 码点匹配, 没有码单元语义。需要 astral 匹配时写 \u{1F600} 形态。
func translateUnicodeEscapes(pattern string, unicode bool) string {
	// 没出现 \u 候选就别拷贝整串 (绝大多数模式不含它)
	hasCandidate := false
	for i := 0; i+1 < len(pattern); i++ {
		if pattern[i] == '\\' && pattern[i+1] == 'u' {
			hasCandidate = true
			break
		}
	}
	if !hasCandidate {
		return pattern
	}

	var b strings.Builder
	b.Grow(len(pattern))
	for i := 0; i < len(pattern); {
		c := pattern[i]
		if c != '\\' || i+1 >= len(pattern) {
			b.WriteByte(c)
			i++
			continue
		}
		next := pattern[i+1]
		// \\ : 转义的反斜杠, 其后的字符不参与转义解释
		if next == '\\' {
			b.WriteString(`\\`)
			i += 2
			continue
		}
		if next != 'u' {
			b.WriteByte(c)
			i++
			continue
		}
		// \uXXXX → \x{XXXX} (两种标志下语义一致)
		if i+6 <= len(pattern) && isHexRun(pattern[i+2:i+6]) {
			b.WriteString(`\x{`)
			b.WriteString(pattern[i+2 : i+6])
			b.WriteByte('}')
			i += 6
			continue
		}
		// \u{HexDigits}
		if i+2 < len(pattern) && pattern[i+2] == '{' {
			if end := strings.IndexByte(pattern[i+3:], '}'); end >= 0 {
				hex := pattern[i+3 : i+3+end]
				if len(hex) >= 1 && len(hex) <= 6 && isHexRun(hex) {
					if unicode {
						b.WriteString(`\x{`)
						b.WriteString(hex)
						b.WriteByte('}')
						i += 3 + end + 1
						continue
					}
					// 无 u 标志: IdentityEscape —— 字面 u, {...} 原样保留
					b.WriteByte('u')
					i += 2
					continue
				}
			}
		}
		// 畸形 \u
		if unicode {
			// 带 u 标志时 JS 是 SyntaxError, 原样留给 RE2 报错
			b.WriteByte(c)
			i++
			continue
		}
		// 无 u 标志: IdentityEscape → 字面 u
		b.WriteByte('u')
		i += 2
	}
	return b.String()
}

// jsDotAllClass / jsDotClass: 非 u 模式裸 '.' 的码元物化类。
// jsDotClass 在此基础上排除 JS 行终止符 \n \r \u2028 \u2029 (RE2 默认
// '.' 只排除 \n, \r 与 U+2028/2029 会漏排 —— 顺带修正)。
const jsDotAllClass = `[\x{0}-\x{FFFF}]`
const jsDotClass = `[\x{0}-\x{9}\x{B}-\x{C}\x{E}-\x{2027}\x{202A}-\x{FFFF}]`

// materializeJSDots 把模式中**类外**的裸 '.' 替换为单码元字符类
// (非 u 模式专用, 见 jsToGoRegex 内注释)。扫描器跟踪:
//   - 字符类内/外与转义 (\. 的字面点、[.] 类内的点都不动);
//   - **dotAll 作用域栈**: 修饰符组 (?s:…) / (?-s:…) 只影响组内点号
//     (regexp-modifiers nesting-* / *-does-not-affect-* 族依赖此语义),
//     普通分组继承当前状态, 组尾 ')' 回弹; (?s) 内联开关永久改当前态
//     (Annex B, 仅非 u 模式合法 —— 本函数恰好只在这些模式下调用)。
//
// 修饰符头只认 i/m/s 与 '-', 语法合法性由 checkModifiersGroup 在入口
// 统一早错误, 此处不做二次校验。
func materializeJSDots(pattern string, dotAll bool) string {
	if !strings.Contains(pattern, ".") {
		return pattern
	}
	var b strings.Builder
	b.Grow(len(pattern) + 16)
	inClass := false
	type frame struct{ dotAll bool }
	stack := []frame{{dotAll: dotAll}}
	cur := func() bool { return stack[len(stack)-1].dotAll }
	classFor := func(da bool) string {
		if da {
			return jsDotAllClass
		}
		return jsDotClass
	}
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if c == '\\' && i+1 < len(pattern) {
			b.WriteByte(c)
			b.WriteByte(pattern[i+1])
			i++
			continue
		}
		if c == '[' {
			inClass = true
		} else if c == ']' {
			// JS 正则空类 [] 与 ] 的开闭语义较怪 (空类从不匹配、] 单独
			// 出现是字面字符), 这里维持朴素开闭 —— 与既有扫描器同口径。
			inClass = false
		}
		if c == '(' && !inClass {
			// 先记一层普通分组状态; 若是修饰符组头再覆盖栈顶。
			stack = append(stack, stack[len(stack)-1])
			if i+1 < len(pattern) && pattern[i+1] == '?' {
				// 解析 (?imnsx-imnsx[: …]) 修饰符段
				j := i + 2
				add, remove := "", ""
				removeNext := false
				header := true
			seg:
				for j < len(pattern) {
					ch := pattern[j]
					switch ch {
					case 'i', 'm', 's', 'g', 'v', 'y', 'd':
						if removeNext {
							remove += string(ch)
						} else {
							add += string(ch)
						}
						j++
					case '-':
						removeNext = true
						j++
					case ':':
						break seg
					default:
						// 非修饰符组 (?<=、(?<!、(?<name>、(?: 等不加态
						header = false
						break seg
					}
				}
				if header && j < len(pattern) && pattern[j] == ':' {
					da := cur()
					if strings.ContainsRune(remove, 's') {
						da = false
					}
					if strings.ContainsRune(add, 's') {
						da = true
					}
					stack[len(stack)-1] = frame{dotAll: da}
					if strings.ContainsRune(remove, 'i') || strings.ContainsRune(remove, 'm') {
						// RE2 无标志减除语法 (?-i:…) —— 组头原样保留,
						// 令 RE2 必然编译失败走降级引擎 (regexp2/.NET 原生
						// 支持减除; 降级收到的是原始模式, 点号物化不参与)。
						b.WriteString(pattern[i : j+1])
						i = j
						continue
					}
					// 仅加标志 (i/m) 或纯 s: 重建 RE2 合法组头。s 已物化,
					// 不进组头; i/m 原生支持加形态。
					b.WriteByte('(')
					b.WriteByte('?')
					if strings.ContainsRune(add, 'i') {
						b.WriteByte('i')
					}
					if strings.ContainsRune(add, 'm') {
						b.WriteByte('m')
					}
					b.WriteByte(':')
					i = j
					continue
				}
				// 非修饰符组: 普通分组, 已入栈
				b.WriteByte(c)
				continue
			}
			b.WriteByte(c)
			continue
		}
		if c == ')' && !inClass {
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
			b.WriteByte(c)
			continue
		}
		// (?s) 内联开关 (无 ':'): 永久改当前态。注意上面已把 '(' 当分组
		// 入栈, 而内联开关不占一层组 —— 弹掉它。
		if c == '?' && !inClass && i+1 < len(pattern) {
			// 判断是否形如 ( ? s ) / ( ? s-i ) 的内联开关: 回看是否刚入栈
			// 的 '(' 前缀。此分支只在 '(' 后紧跟 '?' 且非 ':/</=/!' 时到达
			// (修饰符带 ':' 的情况已在上面 continue)。
			j := i + 1
			for j < len(pattern) && strings.IndexByte("ims-", pattern[j]) >= 0 {
				j++
			}
			if j < len(pattern) && pattern[j] == ')' && j > i+1 {
				// 内联开关: 弹掉刚入栈的普通分组层, 改父层状态
				if len(stack) > 1 {
					stack = stack[:len(stack)-1]
				}
				if strings.ContainsRune(pattern[i+1:j], 's') {
					stack[len(stack)-1].dotAll = true
				}
				b.WriteString(pattern[i+1 : j+1]) // "s)" 等, '(' 已写出
				i = j
				continue
			}
		}
		if c == '.' && !inClass {
			b.WriteString(classFor(cur()))
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// isHexRun 报告 s 是否全为十六进制数字且非空。
func isHexRun(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

var RegExpProto Value

func SetRegExpProto(p Value) { RegExpProto = p }

// Lock 加锁 (供外部包使用)。
func (r *RegExp) Lock() {
	r.mu.Lock()
}

// Unlock 解锁 (供外部包使用)。
func (r *RegExp) Unlock() {
	r.mu.Unlock()
}

// ===== Unicode 属性转义 (\p{...} / \P{...}) 翻译 =====
//
// ES2018 u 标志下的属性转义语法比 RE2 宽得多 (rFXXbq: property-escapes 447 例):
//   - \p{General_Category=Uppercase_Letter} 长属性名 + 长值;
//   - \p{sc=Greek} / \p{Script_Extensions=Hani} 值形态;
//   - 4 字母脚本别名 (Zyyy/Zinh/Hans/Hrkt/...);
//   - 派生/二元属性 (Alphabetic/Cased/Dash/...) —— RE2 只认短类别与
//     规范脚本名, 二元属性一律不认, 必须物化成显式码点区间。
//
// 翻译策略: 类别/脚本名直接映射 (RE2 原生支持, 模式短); 其余属性用
// unicode 包的 RangeTable 合成区间并物化为 [\x{a}-\x{b}...] 类; 不认识的
// 名字原样保留, 由 regexp.Compile 报 SyntaxError —— 恰与规范"未知属性抛
// SyntaxError"对齐。

// propGCLongToShort: General_Category 长值 (规范化) → RE2 短键。
var propGCLongToShort = map[string]string{
	"uppercase_letter": "Lu", "lowercase_letter": "Ll", "titlecase_letter": "Lt",
	"modifier_letter": "Lm", "other_letter": "Lo", "letter": "L", "cased_letter": "LC",
	"nonspacing_mark": "Mn", "spacing_combining_mark": "Mc", "enclosing_mark": "Me", "mark": "M",
	"decimal_number": "Nd", "letter_number": "Nl", "other_number": "No", "number": "N",
	"connector_punctuation": "Pc", "dash_punctuation": "Pd", "open_punctuation": "Ps",
	"close_punctuation": "Pe", "initial_punctuation": "Pi", "final_punctuation": "Pf",
	"other_punctuation": "Po", "punctuation": "P",
	"math_symbol": "Sm", "currency_symbol": "Sc", "modifier_symbol": "Sk", "other_symbol": "So", "symbol": "S",
	"space_separator": "Zs", "line_separator": "Zl", "paragraph_separator": "Zp", "separator": "Z",
	"control": "Cc", "cntrl": "Cc", "format": "Cf", "surrogate": "Cs",
	"private_use": "Co", "unassigned": "Cn", "other": "C",
	"digit": "Nd", "combining_mark": "M", "space": "Zs", "punct": "P",
}

// propNounder: 查表键归一 —— 去除 '_'。属性名规范 (UnicodeMatchProperty)
// 对 '_' 不敏感, 而本文件的表键多带 '_'。
func propNounder(s string) string {
	return strings.ReplaceAll(s, "_", "")
}

// propGCLongToShortNounder: init 时构建的 "剥 '_' 小写 GC 长值 → 短键" 表,
// 供无值形态 (\p{Close_Punctuation}) 与有值形态共用语义。
var propGCLongToShortNounder = func() map[string]string {
	m := map[string]string{}
	for k, v := range propGCLongToShort {
		m[strings.ToLower(propNounder(k))] = v
	}
	return m
}()

// propGCShort: General_Category 短值 (规范化小写) → RE2 键。
var propGCShort = map[string]string{
	"lu": "Lu", "ll": "Ll", "lt": "Lt", "lm": "Lm", "lo": "Lo", "l": "L", "lc": "LC",
	"mn": "Mn", "mc": "Mc", "me": "Me", "m": "M",
	"nd": "Nd", "nl": "Nl", "no": "No", "n": "N",
	"pc": "Pc", "pd": "Pd", "ps": "Ps", "pe": "Pe", "pi": "Pi", "pf": "Pf", "po": "Po", "p": "P",
	"sm": "Sm", "sc": "Sc", "sk": "Sk", "so": "So", "s": "S",
	"zs": "Zs", "zl": "Zl", "zp": "Zp", "z": "Z",
	"cc": "Cc", "cf": "Cf", "cs": "Cs", "co": "Co", "c": "C",
	"cn": "Cn", // Unassigned 短码 (与 Cc 控制字符区分)
}

// propScriptAliases: JS 4 字母脚本别名 → RE2 规范脚本名。
var propScriptAliases = map[string]string{
	"zyyy": "Common", "qaai": "Inherited", "zinh": "Inherited",
	"hrkt": "Hiragana",                          // Katakana_Or_Hiragana 近似为 Hiragana
	"jpan": "Han", "hans": "Han", "hant": "Han", // 日/简/繁汉字近似为 Han
	"kore": "Hangul",
	"latn": "Latin", "grek": "Greek", "cyrl": "Cyrillic", "arab": "Arabic", "hebr": "Hebrew",
	// T2 第三层 (2026-11-18): 此前只收了"生僻"脚本码, 常用脚本的四字母码
	// 反而漏了 —— \p{Script=Beng} / \p{Script_Extensions=Beng} 等别名形态
	// 直接 SyntaxError (property-escapes/generated 族 16 个文件)。
	"beng": "Bengali", "brah": "Brahmi", "hira": "Hiragana", "knda": "Kannada",
	"mlym": "Malayalam", "bali": "Balinese", "nbat": "Nabataean", "sind": "Khudawadi",
	"deva": "Devanagari", "brai": "Braille", "hani": "Han", "hang": "Hangul",
	"kana": "Katakana", "bopo": "Bopomofo", "armn": "Armenian", "geor": "Georgian",
	"thai": "Thai", "laoo": "Lao", "tibt": "Tibetan", "mymr": "Myanmar", "khmr": "Khmer",
	// ISO 15924 四字母码全表 (test262 用例覆盖面, rFXXbq)
	"adlm": "Adlam", "hluw": "Anatolian_Hieroglyphs",
	"avst": "Avestan", "bamu": "Bamum", "bass": "Bassa_Vah", "batk": "Batak",
	"bhks": "Bhaiksuki", "bugi": "Buginese", "buhd": "Buhid", "cakm": "Chakma",
	"cans": "Canadian_Aboriginal", "cari": "Carian", "aghb": "Caucasian_Albanian",
	"cher": "Cherokee", "chrs": "Chorasmian", "copt": "Coptic", "qaac": "Coptic",
	"xsux": "Cuneiform", "cprt": "Cypriot", "cpmn": "Cypro_Minoan",
	"dsrt": "Deseret", "diak": "Dives_Akuru", "dogr": "Dogra", "dupl": "Duployan",
	"egyp": "Egyptian_Hieroglyphs", "elba": "Elbasan", "elym": "Elymaic",
	"ethi": "Ethiopic", "glag": "Glagolitic", "goth": "Gothic", "gran": "Grantha",
	"gujr": "Gujarati", "gong": "Gunjala_Gondi", "guru": "Gurmukhi",
	"rohg": "Hanifi_Rohingya", "hano": "Hanunoo", "hatr": "Hatran",
	"armi": "Imperial_Aramaic", "phli": "Inscriptional_Pahlavi",
	"prti": "Inscriptional_Parthian", "java": "Javanese", "kthi": "Kaithi",
	"kali": "Kayah_Li", "khar": "Kharoshthi", "kits": "Khitan_Small_Script",
	"khoj": "Khojki", "krai": "Kirat_Rai", "lepc": "Lepcha", "limb": "Limbu",
	"lina": "Linear_A", "linb": "Linear_B", "lyci": "Lycian", "lydi": "Lydian",
	"mahj": "Mahajani", "maka": "Makasar", "mand": "Mandaic", "mani": "Manichaean",
	"marc": "Marchen", "gonm": "Masaram_Gondi", "medf": "Medefaidrin",
	"mtei": "Meetei_Mayek", "mend": "Mende_Kikakui", "merc": "Meroitic_Cursive",
	"mero": "Meroitic_Hieroglyphs", "plrd": "Miao", "mong": "Mongolian",
	"mroo": "Mro", "mult": "Multani", "narb": "Old_North_Arabian",
	"nagm": "Nag_Mundari", "nand": "Nandinagari", "talu": "New_Tai_Lue",
	"nkoo": "Nko", "nshu": "Nushu", "hmnp": "Nyiakeng_Puachue_Hmong",
	"ogam": "Ogham", "olck": "Ol_Chiki", "hung": "Old_Hungarian",
	"ital": "Old_Italic", "perm": "Old_Permic", "xpeo": "Old_Persian",
	"sogo": "Old_Sogdian", "sarb": "Old_South_Arabian", "orkh": "Old_Turkic",
	"ougr": "Old_Uyghur", "orya": "Oriya", "osge": "Osage", "osma": "Osmanya",
	"hmng": "Pahawh_Hmong", "palm": "Palmyrene", "pauc": "Pau_Cin_Hau",
	"phag": "Phags_Pa", "phnx": "Phoenician", "phlp": "Psalter_Pahlavi",
	"rjng": "Rejang", "runr": "Runic", "samr": "Samaritan", "saur": "Saurashtra",
	"shrd": "Sharada", "shaw": "Shavian", "sidd": "Siddham", "sgnw": "SignWriting",
	"sinh": "Sinhala", "sogd": "Sogdian", "sora": "Sora_Sompeng",
	"soyo": "Soyombo", "sund": "Sundanese", "sunu": "Sunuwar",
	"sylo": "Syloti_Nagri", "syrc": "Syriac", "tglg": "Tagalog",
	"tagb": "Tagbanwa", "tale": "Tai_Le", "lana": "Tai_Tham", "tavt": "Tai_Viet",
	"takr": "Takri", "taml": "Tamil", "tang": "Tangut", "tnsa": "Tangsa",
	"telu": "Telugu", "thaa": "Thaana", "tfng": "Tifinagh", "tirh": "Tirhuta",
	"ugar": "Ugaritic", "vaii": "Vai", "vith": "Vithkuqi", "wcho": "Wancho",
	"wara": "Warang_Citi", "yezi": "Yezidi", "yiii": "Yi", "zanb": "Zanabazar_Square",
	"zzzz": "Common", // Unknown 近似 (RE2 无 Unknown 表)
}

// propCanonicalName 规范化属性名: 仅去 '_', 保留大小写。
// 规范 (UnicodeMatchProperty) 对属性名做**大小写敏感**匹配
// (loose-matching-11: \p{gC=...} 必须 SyntaxError), 只忽略 '_'。
func propCanonicalName(s string) string {
	return strings.ReplaceAll(s, "_", "")
}

// propCanonicalValue 规范化属性值: 仅转小写。
// 规范 (UnicodeMatchPropertyValue) 对值做大小写不敏感匹配, 但**不**忽略
// '_' 与空格 (loose-matching-12: \p{gc=uppercaseletter} 必须 SyntaxError)。
func propCanonicalValue(s string) string {
	return strings.ToLower(s)
}

// translateBarePropertyEscapes 只翻译字符类之外的 \p{...}/\P{...} (v 模式)。
// translateVModeClasses 已经把类集合内部的属性转义物化成 RE2 区间, 这里不能再
// 整串跑 translatePropertyEscapes (会重写已物化区间、并误判类内量词花括号)。
// 类深度用方括号计数; v 模式类内嵌套, 逐层加减即可正确跳过。
func translateBarePropertyEscapes(pattern string) string {
	var b strings.Builder
	b.Grow(len(pattern))
	depth := 0
	for i := 0; i < len(pattern); {
		c := pattern[i]
		if c == '\\' && i+1 < len(pattern) {
			next := pattern[i+1]
			if depth == 0 && (next == 'p' || next == 'P') && i+2 < len(pattern) && pattern[i+2] == '{' {
				end := strings.IndexByte(pattern[i+3:], '}')
				if end >= 0 {
					raw := pattern[i : i+3+end+1]
					// RE2 原生认识的属性 (ASCII/Han/General_Category 短名等) 保留原样:
					// v 模式 + i 下的补集大小写折叠由 RE2 原生语义处理更准确; 只有
					// RE2 不认的 (Script=Han 带值形态/长名/4 字母别名) 才物化。
					if _, cerr := regexp.Compile(raw); cerr == nil {
						b.WriteString(raw)
					} else {
						content := pattern[i+3 : i+3+end]
						// 「属性为字符串」(UTS #51 ED-27): \p{RGI_Emoji} 等
						// 在类外求值为多码点串集, 物化成 (?:串1|串2|...) 交替。
						// csEmit 自带的非捕获组让后续量词 (+/*) 作用于整个集合,
						// 与 ClassSetOperand 的语义一致。
						if strs, ok := unicode17EmojiSequences(propCanonicalName(content)); ok &&
							strings.IndexByte(content, '=') < 0 && next == 'p' {
							if repl, cerr := csEmit(&csSet{strings: strs}, false); cerr == nil {
								b.WriteString(repl)
							} else {
								b.WriteString(`\x{110000}`)
							}
						} else if repl, ok := translateOnePropertyEscape(next == 'P', content, false); ok {
							b.WriteString(repl)
						} else {
							b.WriteString(`\x{110000}`)
						}
					}
					i += 3 + end + 1
					continue
				}
			}
			// 普通转义/双反斜杠: 原样成对拷贝, 避免把 \" 的下一字节误当类括号。
			b.WriteByte(c)
			b.WriteByte(next)
			i += 2
			continue
		}
		switch c {
		case '[':
			depth++
		case ']':
			if depth > 0 {
				depth--
			}
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

// translatePropertyEscapes 把 u 标志模式中的 \p{...}/\P{...} 翻译为 RE2 语法。
// 只在 u 标志下调用 (Annex B: 非 u 模式 \p 是 IdentityEscape)。
func translatePropertyEscapes(pattern string) string {
	var b strings.Builder
	b.Grow(len(pattern))
	inClass := false // 简化的字符类上下文追踪 (u 模式类内 \p 不得作区间端点)
	for i := 0; i < len(pattern); {
		c := pattern[i]
		if c != '\\' || i+1 >= len(pattern) {
			if c == '[' {
				inClass = true
			} else if c == ']' && inClass {
				inClass = false
			} else if c == '{' && !inClass && !isUQuantifierAt(pattern, i) && !isUnicodeBraceEscapeAt(pattern, i) {
				// u 模式裸 '{' 只能是量词语法的一部分 (sec-patterns):
				// `/\p{...}/u` 这类把 '{' 当字面的写法必须 SyntaxError。
				// 注入越界码点令 RE2 必然编译失败。
				b.WriteString(`\x{110000}`)
				i++
				continue
			}
			b.WriteByte(c)
			i++
			continue
		}
		next := pattern[i+1]
		if next == '\\' {
			b.WriteString(`\\`)
			i += 2
			continue
		}
		if next != 'p' && next != 'P' {
			if inClass && next == '[' {
				inClass = false // \[ 是字面 '[', 不开类
			}
			b.WriteByte(c)
			if next == '{' {
				// \{ 是字面 '{'，不能被下一轮当成裸量词花括号。
				b.WriteByte('{')
				i += 2
				continue
			}
			i++
			continue
		}
		if i+2 >= len(pattern) || pattern[i+2] != '{' {
			// u 模式 \p/\P 必须跟 '{' (grammar-extension-no-braces-*)。
			b.WriteString(`\x{110000}`)
			i += 2
			continue
		}
		end := strings.IndexByte(pattern[i+3:], '}')
		if end < 0 {
			b.WriteByte(c)
			i++
			continue
		}
		content := pattern[i+3 : i+3+end]
		// 规范 sec-character-class: u 模式 ClassRange 的端点不能是 \p{...}
		// (character-class-range-end/-start/-no-dash-start, 如 [\p{Hex}-z]/
		// [a-\p{Lu}]/[\p{Hex}--]/[--\p{Hex}]) —— 一律 SyntaxError。此处
		// 注入超出 Unicode 上限的码点 \x{110000}, 使 RE2 必然编译失败
		// (RE2 对已知键如 \p{Lu} 原本会静默接受, 不能靠原样保留报错)。
		if inClass {
			after := byte(0)
			if i+3+end+1 < len(pattern) {
				after = pattern[i+3+end+1]
			}
			prevDash := i > 0 && pattern[i-1] == '-'
			if (after == '-' && i+3+end+2 < len(pattern) && pattern[i+3+end+2] != ']') || prevDash {
				b.WriteString(`\x{110000}`)
				i += 3 + end + 1
				continue
			}
		}
		replacement, ok := translateOnePropertyEscape(next == 'P', content, inClass)
		if ok {
			b.WriteString(replacement)
		} else {
			// 语法上不可识别 → 规范一律 SyntaxError。不能原样保留交 RE2:
			// RE2 对 \p 名是**大小写不敏感**匹配 (\p{ANY}/\p{Ascii}/\p{assigned}
			// 都能编译过), case 变体会静默漏过。注入超出 Unicode 上限的
			// \x{110000} 令 RE2 必然报错 (规格要求的 SyntaxError)。
			b.WriteString(`\x{110000}`)
		}
		i += 3 + end + 1
	}
	return b.String()
}

// isUnicodeBraceEscapeAt 判断 pattern[i:] (pattern[i]=='{') 是否属于 \u{...}
// 转义（其花括号是转义语法的一部分，不是裸量词花括号）。
func isUnicodeBraceEscapeAt(pattern string, i int) bool {
	if i < 2 || pattern[i-1] != 'u' || pattern[i-2] != '\\' {
		return false
	}
	// 反斜杠必须未被转义（连续反斜杠个数为奇数）。
	bs := 0
	for j := i - 2; j >= 0 && pattern[j] == '\\'; j-- {
		bs++
	}
	if bs%2 == 0 {
		return false
	}
	end := strings.IndexByte(pattern[i+1:], '}')
	if end < 1 {
		return false
	}
	return isHexRun(pattern[i+1 : i+1+end])
}

// isUQuantifierAt 判断 pattern[i:] (pattern[i]=='{') 是否构成 u 模式合法量词
// {n} / {n,} / {n,m}；u 模式下裸 '{' 不作字面量。
func isUQuantifierAt(pattern string, i int) bool {
	j := i + 1
	start := j
	for j < len(pattern) && pattern[j] >= '0' && pattern[j] <= '9' {
		j++
	}
	if j == start {
		return false
	}
	if j < len(pattern) && pattern[j] == ',' {
		j++
		for j < len(pattern) && pattern[j] >= '0' && pattern[j] <= '9' {
			j++
		}
	}
	return j < len(pattern) && pattern[j] == '}'
}

// translateOnePropertyEscape 翻译单个属性转义内容, negated 为 \P 时真。
// 第二返回值 false 表示不认识 (调用方原样保留 → SyntaxError)。
func translateOnePropertyEscape(negated bool, content string, inClass bool) (string, bool) {
	// Unicode 17.0.0 数据表解析（object/unicode17_props.go）：属性名/值
	// 的大小写与 '_' 规则、白名单二元属性、Script_Extensions 覆盖语义都在
	// 那里实现；此处只负责格式化（类内只写内容，类外写完整 [...]）。
	ranges, ok := unicode17Resolve(content)
	if !ok {
		return "", false
	}
	return unicode17Format(ranges, negated, inClass), true
}

// propScriptClass 生成脚本字符类。Go 1.26 的 RE2 对 \p{name} 只认
// **单词**规范名 (Han/Latin/Greek 可用; Tai_Le/Canadian_Aboriginal/
// Hanifi_Rohingya 等多词名报 invalid character class range —— 与旧版
// toolchain 行为不同, rFXXbq 夜批实测)。含 '_' 的多词脚本名一律用
// unicode.Scripts 的 RangeTable 物化成显式码点区间; 单词名仍走 RE2
// 原生键 (模式短, 编译快)。
func propScriptClass(script string, negated bool) string {
	if strings.Contains(script, "_") {
		if rt, ok := unicode.Scripts[script]; ok {
			return propMaterialize([]*unicode.RangeTable{rt}, negated)
		}
	}
	return propSimpleClass(script, negated)
}

// propGCClass 由 GC 短码生成字符类 (LC 与 Cn 需要特殊处理)。
func propGCClass(short string, negated bool) string {
	if short == "LC" {
		// RE2 无 Cased_Letter: 展开为并集
		return propRangeClass([]string{"Lu", "Ll", "Lt"}, negated)
	}
	if short == "Cn" {
		// RE2 无 Cn 表: 物化为全空间减去所有已分配类别的取补区间
		var tables []*unicode.RangeTable
		for _, rt := range unicode.Categories {
			tables = append(tables, rt)
		}
		return propMaterialize(tables, !negated)
	}
	return propSimpleClass(short, negated)
}

// propScriptCanonical: init 时从 unicode.Scripts 构建的
// "规范化脚本名 → RE2 键" 全表 (含 Canadian_Aboriginal 等多词名)。
var propScriptCanonical = func() map[string]string {
	m := map[string]string{}
	for k := range unicode.Scripts {
		m[propCanonicalName(k)] = k
	}
	return m
}()

// propScriptValueCanonical: init 时构建的 "小写脚本名 → 规范名" 表
// (供属性值匹配使用, 值匹配大小写不敏感)。
var propScriptValueCanonical = func() map[string]string {
	m := map[string]string{}
	for k := range unicode.Scripts {
		m[strings.ToLower(k)] = k
	}
	return m
}()

// propScriptValueName 属性值形态的脚本名匹配 (大小写不敏感,
// UnicodeMatchPropertyValue 语义): 别名 → 小写全表。没有命中即不认识
// —— 不做 Title-case 还原兜底: 那会把任意垃圾值 (\p{Script=H_e_h}) 放行,
// 而 RE2 又只对大小写不敏感、'_' 敏感的名字报错, 漏掉规范要求的
// SyntaxError (non-existent-property-value-Script 族)。
func propScriptValueName(v string) (string, bool) {
	lv := strings.ToLower(v)
	if a, ok := propScriptAliases[lv]; ok {
		return a, true
	}
	if a, ok := propScriptValueCanonical[lv]; ok {
		return a, true
	}
	return "", false
}

// propScriptName 无值形态的脚本名匹配: 属性名大小写敏感
// (UnicodeMatchProperty 语义)。别名 (ISO 15924 码) 仅接受规范大小写
// (首字母大写), 全名须与 unicode.Scripts 键精确一致。
func propScriptName(cname string) (string, bool) {
	if len(cname) == 4 {
		canonical := strings.ToUpper(cname[:1]) + cname[1:]
		if canonical != cname {
			return "", false
		}
		if a, ok := propScriptAliases[strings.ToLower(cname)]; ok {
			return a, true
		}
	}
	if cname == "" {
		return "", false
	}
	if a, ok := propScriptCanonical[cname]; ok {
		return a, true
	}
	return "", false
}

// propSimpleClass 单键类 (RE2 原生支持 \p{...} / \P{...})。
func propSimpleClass(key string, negated bool) string {
	if negated {
		return `\P{` + key + `}`
	}
	return `\p{` + key + `}`
}

// propRangeClass 键并集类: RE2 原生键的组合 (如 LC = Lu∪Ll∪Lt)。
func propRangeClass(keys []string, negated bool) string {
	var b strings.Builder
	b.WriteString("[")
	if negated {
		b.WriteString("^")
	}
	for _, k := range keys {
		b.WriteString(`\p{`)
		b.WriteString(k)
		b.WriteString("}")
	}
	b.WriteString("]")
	return b.String()
}

// propBinaryRanges Any/ASCII/Assigned 的专用形态。
func propBinaryRanges(name string, negated bool) string {
	switch name {
	case "any":
		if negated {
			return `[^\s\S]`
		}
		return `[\s\S]`
	case "ascii":
		if negated {
			return `[^\x00-\x7F]`
		}
		return `[\x00-\x7F]`
	case "assigned":
		// RE2 无 Cn 表; 代理码元在 RE2 rune 语义下不单独出现, 用 Any 近似。
		if negated {
			return `[^\s\S]`
		}
		return `[\s\S]`
	}
	return `\p{` + name + `}`
}

// propMaterialize 把若干 RangeTable 合并物化为显式 RE2 字符类。
// 超出 BMP 的码点用 \x{...} 表示; negated 输出取补类。
func propMaterialize(tables []*unicode.RangeTable, negated bool) string {
	type iv struct{ lo, hi rune }
	var ranges []iv
	for _, t := range tables {
		if t == nil {
			continue
		}
		// RangeTable 的 Stride 语义: Stride==1 为连续区间 [Lo,Hi];
		// Stride>1 为等差离散码点 (Lo, Lo+Stride, ... ≤ Hi), 逐点展开。
		for _, r := range t.R16 {
			lo, hi, st := rune(r.Lo), rune(r.Hi), rune(r.Stride)
			if st <= 1 {
				ranges = append(ranges, iv{lo, hi})
				continue
			}
			for c := lo; c <= hi; c += st {
				ranges = append(ranges, iv{c, c})
			}
		}
		for _, r := range t.R32 {
			lo, hi, st := rune(r.Lo), rune(r.Hi), rune(r.Stride)
			if st <= 1 {
				ranges = append(ranges, iv{lo, hi})
				continue
			}
			for c := lo; c <= hi; c += st {
				ranges = append(ranges, iv{c, c})
			}
		}
	}
	if len(ranges) == 0 {
		if negated {
			return `[\s\S]`
		}
		return `[^\s\S]`
	}
	sort.Slice(ranges, func(i, j int) bool { return ranges[i].lo < ranges[j].lo })
	merged := []iv{ranges[0]}
	for _, r := range ranges[1:] {
		if r.lo <= merged[len(merged)-1].hi+1 {
			if r.hi > merged[len(merged)-1].hi {
				merged[len(merged)-1].hi = r.hi
			}
		} else {
			merged = append(merged, r)
		}
	}
	if negated {
		// 取补: 遍历 [0, 0x10FFFF] 的间隙 (代理区保留 —— JS 串可含码元)
		var comp []iv
		prev := rune(-1)
		for _, r := range merged {
			if r.lo > prev+1 {
				comp = append(comp, iv{prev + 1, r.lo - 1})
			}
			if r.hi > prev {
				prev = r.hi
			}
		}
		if prev < 0x10FFFF {
			comp = append(comp, iv{prev + 1, 0x10FFFF})
		}
		merged = comp
	}
	var b strings.Builder
	b.WriteString("[")
	for _, r := range merged {
		if r.lo == r.hi {
			b.WriteString(fmt.Sprintf(`\x{%X}`, r.lo))
		} else {
			b.WriteString(fmt.Sprintf(`\x{%X}-\x{%X}`, r.lo, r.hi))
		}
	}
	b.WriteString("]")
	return b.String()
}

// propDerivedBinary: 派生二元属性 → RE2 原生键并集 (UCD 派生规则近似)。
var propDerivedBinaryRaw = map[string][]string{
	"ASCII_Hex_Digit": {"ASCII_Hex_Digit"},
	"Alphabetic":      {"L", "Nl", "Other_Alphabetic"},
	"Case_Ignorable":  {"Mn", "Me", "Cf", "Lm", "Sk"},
	"Cased":           {"Lu", "Ll", "Lt", "Other_Lowercase", "Other_Uppercase"},
	"Dash":            {"Pd"},
	"Hex_Digit":       {"Nd", "Hex_Digit"},
	"ID_Continue":     {"L", "Nl", "Mn", "Mc", "Nd", "Pc", "Other_ID_Continue"},
	"ID_Start":        {"L", "Nl", "Other_ID_Start"},
	"Ideographic":     {"Ideographic"},
	"Lowercase":       {"Ll", "Other_Lowercase"},
	"Math":            {"Sm", "Other_Math"},
	"Quotation_Mark":  {"Pi", "Pf", "Quotation_Mark"},
	"Uppercase":       {"Lu", "Other_Uppercase"},
	"XID_Continue":    {"L", "Nl", "Mn", "Mc", "Nd", "Pc", "Other_ID_Continue"},
	"XID_Start":       {"L", "Nl", "Other_ID_Start"},
}

// propSpecBinary 是规范 (sec-runtime-semantics-unicodematchproperty-p)
// 支持的二元属性白名单 (字面键带 '_', 查询统一走 init 包装的剥 '_' 键)。
var propSpecBinaryRaw = map[string]bool{
	"ASCII_Hex_Digit":              true,
	"Alphabetic":                   true,
	"Any":                          true,
	"Assigned":                     true,
	"Bidi_Control":                 true,
	"Bidi_Mirrored":                true,
	"Case_Ignorable":               true,
	"Cased":                        true,
	"Changes_When_Casefolded":      true,
	"Changes_When_Casemapped":      true,
	"Changes_When_Lowercased":      true,
	"Changes_When_NFKC_Casefolded": true,
	"Changes_When_Titlecased":      true,
	"Changes_When_Uppercased":      true,
	"Dash":                         true,
	"Default_Ignorable_Code_Point": true,
	"Deprecated":                   true,
	"Diacritic":                    true,
	"Emoji":                        true,
	"Emoji_Component":              true,
	"Emoji_Modifier":               true,
	"Emoji_Modifier_Base":          true,
	"Emoji_Presentation":           true,
	"Extended_Pictographic":        true,
	"Extender":                     true,
	"Grapheme_Base":                true,
	"Grapheme_Extend":              true,
	"Hex_Digit":                    true,
	"IDS":                          true,
	"IDS_Binary_Operator":          true,
	"IDS_Trinary_Operator":         true,
	"ID_Continue":                  true,
	"ID_Start":                     true,
	"Ideographic":                  true,
	"Join_Control":                 true,
	"Logical_Order_Exception":      true,
	"Lowercase":                    true,
	"Math":                         true,
	"Noncharacter_Code_Point":      true,
	"Pattern_Syntax":               true,
	"Pattern_White_Space":          true,
	"Quotation_Mark":               true,
	"Radical":                      true,
	"Regional_Indicator":           true,
	"Sentence_Terminal":            true,
	"Soft_Dotted":                  true,
	"Terminal_Punctuation":         true,
	"Unified_Ideograph":            true,
	"Uppercase":                    true,
	"Variation_Selector":           true,
	"White_Space":                  true,
	"XID_Continue":                 true,
	"XID_Start":                    true,
}

// propBinaryTable 返回规范支持且 unicode 包有表的二元属性
// (键为规范化名)。ok=false 表示没有对应表 (调用方原样保留 → SyntaxError)。
func propBinaryTable(cname string) (*unicode.RangeTable, bool) {
	if !propSpecBinary[propNounder(cname)] {
		return nil, false
	}
	goName, ok := propPropertiesAlias[propNounder(cname)]
	if !ok {
		return nil, false
	}
	rt, ok := unicode.Properties[goName]
	return rt, ok
}

// propBinaryAlias: JS 二元属性名**别名** (UnicodeMatchProperty 第二步,
// 键为规范化名 —— 大小写敏感、'_' 已剥除) → 规范名。值仍须过
// propSpecBinary 白名单与 unicode.Properties 表检查。
// 来源 UCD PropertyAliases.txt 缩写 (大小写原样保留)。
var propBinaryAliasRaw = map[string]string{
	"AHex":    "ASCII_Hex_Digit",
	"Alpha":   "Alphabetic",
	"BidiC":   "Bidi_Control",
	"BidiM":   "Bidi_Mirrored",
	"CI":      "Case_Ignorable",
	"DI":      "Default_Ignorable_Code_Point",
	"Dep":     "Deprecated",
	"Dia":     "Diacritic",
	"EBase":   "Emoji_Modifier_Base",
	"EComp":   "Emoji_Component",
	"EMod":    "Emoji_Modifier",
	"EPres":   "Emoji_Presentation",
	"Ext":     "Extender",
	"ExtPict": "Extended_Pictographic",
	"GrBase":  "Grapheme_Base",
	"GrExt":   "Grapheme_Extend",
	"Hex":     "Hex_Digit",
	"IDC":     "ID_Continue",
	"IDSB":    "IDS_Binary_Operator",
	"IDST":    "IDS_Trinary_Operator",
	"Ideo":    "Ideographic",
	"JoinC":   "Join_Control",
	"LOE":     "Logical_Order_Exception",
	"Lower":   "Lowercase",
	"NChar":   "Noncharacter_Code_Point",
	"PatSyn":  "Pattern_Syntax",
	"PatWS":   "Pattern_White_Space",
	"QMark":   "Quotation_Mark",
	"RI":      "Regional_Indicator",
	"SD":      "Soft_Dotted",
	"STerm":   "Sentence_Terminal",
	"Term":    "Terminal_Punctuation",
	"UIdeo":   "Unified_Ideograph",
	"Upper":   "Uppercase",
	"VS":      "Variation_Selector",
	"WSpace":  "White_Space",
	"XIDC":    "XID_Continue",
	"XIDS":    "XID_Start",
	"space":   "White_Space",
}

// propBinaryAlias: init 时把别名键剥 '_' (属性名在 translateOnePropertyEscape
// 入口已被 propCanonicalName 剥 '_', 两侧必须同键形)。
var propBinaryAlias = func() map[string]string {
	m := make(map[string]string, len(propBinaryAliasRaw))
	for k, v := range propBinaryAliasRaw {
		m[propNounder(k)] = v
	}
	return m
}()

// propSpecBinary / propPropertiesAlias / propDerivedBinary: 查询键统一剥
// '_' (canonicalName 已剥 '_', 表键带 '_', 如 ASCIIHexDigit→ASCII_Hex_Digit)。
var propSpecBinary = func() map[string]bool {
	m := make(map[string]bool, len(propSpecBinaryRaw))
	for k, v := range propSpecBinaryRaw {
		m[propNounder(k)] = v
	}
	return m
}()

var propPropertiesAlias = func() map[string]string {
	m := make(map[string]string, len(propPropertiesAliasRaw))
	for k, v := range propPropertiesAliasRaw {
		m[propNounder(k)] = v
	}
	return m
}()

var propDerivedBinary = func() map[string][]string {
	m := make(map[string][]string, len(propDerivedBinaryRaw))
	for k, v := range propDerivedBinaryRaw {
		m[propNounder(k)] = v
	}
	return m
}()

// propPropertiesAlias: 规范化 JS 二元属性名 → unicode.Properties 键。
// propPropertiesAlias: JS 二元属性名 (规范大小写, 属性名匹配大小写敏感) →
// unicode.Properties 键。查询走 init 包装的剥 '_' 键版 propPropertiesAlias。
var propPropertiesAliasRaw = map[string]string{
	"ASCII_Hex_Digit":                    "ASCII_Hex_Digit",
	"Bidi_Control":                       "Bidi_Control",
	"Dash":                               "Dash",
	"Deprecated":                         "Deprecated",
	"Diacritic":                          "Diacritic",
	"Extender":                           "Extender",
	"Hex_Digit":                          "Hex_Digit",
	"Hyphen":                             "Hyphen",
	"IDS_Binary_Operator":                "IDS_Binary_Operator",
	"IDS_Trinary_Operator":               "IDS_Trinary_Operator",
	"Ideographic":                        "Ideographic",
	"Join_Control":                       "Join_Control",
	"Logical_Order_Exception":            "Logical_Order_Exception",
	"Noncharacter_Code_Point":            "Noncharacter_Code_Point",
	"Other_Alphabetic":                   "Other_Alphabetic",
	"Other_Default_Ignorable_Code_Point": "Other_Default_Ignorable_Code_Point",
	"Other_Grapheme_Extend":              "Other_Grapheme_Extend",
	"Other_ID_Continue":                  "Other_ID_Continue",
	"Other_ID_Start":                     "Other_ID_Start",
	"Other_Lowercase":                    "Other_Lowercase",
	"Other_Math":                         "Other_Math",
	"Other_Uppercase":                    "Other_Uppercase",
	"Pattern_Syntax":                     "Pattern_Syntax",
	"Pattern_White_Space":                "Pattern_White_Space",
	"Prepended_Concatenation_Mark":       "Prepended_Concatenation_Mark",
	"Quotation_Mark":                     "Quotation_Mark",
	"Radical":                            "Radical",
	"Regional_Indicator":                 "Regional_Indicator",
	"Sentence_Terminal":                  "Sentence_Terminal",
	"Soft_Dotted":                        "Soft_Dotted",
	"Terminal_Punctuation":               "Terminal_Punctuation",
	"Unified_Ideograph":                  "Unified_Ideograph",
	"Variation_Selector":                 "Variation_Selector",
	"White_Space":                        "White_Space",
}

// propRangeTableByName 按规范化键取 RE2 原生类别/脚本的 RangeTable
// (供派生属性区间物化使用)。
func propRangeTableByName(goKey string) *unicode.RangeTable {
	if rt, ok := unicode.Categories[goKey]; ok {
		return rt
	}
	if rt, ok := unicode.Scripts[goKey]; ok {
		return rt
	}
	return unicode.Properties[goKey]
}

// checkModifiersGroup 扫描 pattern 中的内联修饰符组 "(?...:...)" 头部，
// 校验 regexp-modifiers 语法（ES2025）。非法组头返回错误描述，合法返回 nil。
// 只认 "(?" 后直接跟字母/'-'/':' 的情形；lookaround、命名组、(?:...) 等放行。
func checkModifiersGroup(pattern string) error {
	inClass := false
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '\\':
			i++ // 跳过转义字符
		case '[':
			inClass = true
		case ']':
			inClass = false
		case '(':
			if !inClass && i+1 < len(pattern) && pattern[i+1] == '?' {
				j := i + 2
				if j >= len(pattern) {
					return nil
				}
				switch pattern[j] {
				case '=', '!', '<':
					continue // lookaround / 命名组 (?<name>
				}
				// 读到 ':' 为止（或提前终止字符则不是组头）
				var header []byte
				for j < len(pattern) && pattern[j] != ':' && pattern[j] != ')' &&
					pattern[j] != '(' && pattern[j] != '[' {
					header = append(header, pattern[j])
					j++
				}
				if j >= len(pattern) {
					continue
				}
				if pattern[j] != ':' {
					// 修饰符形态 `(?mods-removed)` 必须用 ':' 收尾; 少了 ':'
					// 属于 static semantics early error (ES2025 regexp-modifiers)。
					if bytes.ContainsRune(header, '-') {
						return fmt.Errorf("modifier group missing ':'")
					}
					continue // 非组头形态，交给既有语法处理
				}
				// header 形如 "ims" / "ims-s" / "s"
				add, rm := string(header), ""
				if k := bytes.IndexByte(header, '-'); k >= 0 {
					add, rm = string(header[:k]), string(header[k+1:])
				}
				if add == "" && rm == "" && bytes.ContainsRune(header, '-') {
					// (?-:) 有 '-' 但两集合全空: 规范要求至少一个修饰符
					// (test262 syntax-err-arithmetic-modifiers-both-empty)。
					// 注意排除 (?:) 非捕获组 —— header 为空但无 '-'。
					return fmt.Errorf("empty modifiers")
				}
				seen := map[byte]bool{}
				for _, c := range []byte(add) {
					if !isModifierFlag(c) {
						return fmt.Errorf("invalid regular expression flags")
					}
					if seen[c] {
						return fmt.Errorf("duplicate flag in modifier")
					}
					seen[c] = true
				}
				seenRm := map[byte]bool{}
				for _, c := range []byte(rm) {
					if !isModifierFlag(c) {
						return fmt.Errorf("invalid regular expression flags")
					}
					if seenRm[c] {
						return fmt.Errorf("duplicate flag in modifier")
					}
					seenRm[c] = true
					if seen[c] {
						return fmt.Errorf("flag appears in both add and remove modifiers")
					}
				}
				i = j // 跳过组头（':' 由外层下次循环消费）
			}
		}
	}
	return nil
}

func isModifierFlag(c byte) bool {
	// ES2025 regexp-modifiers 定稿口径: 内联修饰符只有 i / m / s
	// (g/u 从不内联; d/v/y 是独立标志不是内联修饰符 —— test262
	// early-err-modifiers-other-code-point-{d,y,v} 全部要求 SyntaxError)。
	switch c {
	case 'i', 'm', 's':
		return true
	}
	return false
}

// disableStartAnchors 把 RE2 模式里字符类外的 ^ (绝对起始锚点) 替换成永远
// 不匹配的断言 (?:\b\B)。用于 lastIndex>0 的切片匹配: JS 的 ^ 只认整个输入
// 的起点, 切片后却会认切片起点。返回 (新模式, 是否有替换)。
func disableStartAnchors(pattern string) (string, bool) {
	var b strings.Builder
	changed := false
	inClass := false
	escaped := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if escaped {
			b.WriteByte(c)
			escaped = false
			continue
		}
		if c == '\\' {
			b.WriteByte(c)
			escaped = true
			continue
		}
		if c == '[' {
			inClass = true
			b.WriteByte(c)
			continue
		}
		if c == ']' {
			inClass = false
			b.WriteByte(c)
			continue
		}
		if c == '^' && !inClass {
			b.WriteString(`(?:\b\B)`)
			changed = true
			continue
		}
		b.WriteByte(c)
	}
	if !changed {
		return pattern, false
	}
	return b.String(), true
}
