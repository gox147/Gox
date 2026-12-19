// Package runtime 提供 JavaScript 运行时的基础组件:
// - Environment: 作用域环境链 (块作用域 + const 检查)
// - Iterator: 迭代器协议 (for...of)
package runtime

import (
	"fmt"
	"sort"

	"github.com/14752222/Gox/object"
)

// Binding 表示变量绑定。
type Binding struct {
	Value   object.Value
	IsConst bool // const 声明的变量不可重新赋值

	// IsLexical 标记用户代码的顶层词法声明 (let/const/class/import 绑定)。
	// 内置全局 (console/Math 等) 与赋值创建的全局没有此标记，
	// 因此 let 可以遮蔽它们 —— 与浏览器全局词法环境语义一致。
	IsLexical bool

	// IsFnDecl 标记顶层函数声明。函数声明允许互相重定义，
	// 但与词法声明同名时双向冲突 (规范: SyntaxError)。
	IsFnDecl bool

	// IsVar 标记顶层 var 声明。var 是全局对象 (globalThis) 的自有属性，
	// 与 let/const/class 的词法绑定相对 (后者不属于 globalThis)。
	IsVar bool

	// IsImplicit 标记"隐式赋值创建的全局" (非严格模式下对未声明名字赋值)。
	// 也是 globalThis 的自有属性，但可配置 (可 delete)，与 var 的不可配置相对。
	IsImplicit bool

	// Desc 非 nil 时覆盖绑定的默认描述符 (Object.defineProperty(globalThis,...))。
	Desc *object.PropertyDescriptor

	// lazy 非空表示这是一个尚未物化的惰性全局 (T3-5 冷启动):
	// 名字立即可见 (BindingNames/作用域解析/typeof)，但构造整棵内建
	// 对象树的开销推迟到首次读取。物化后置 nil (见 materialize)。
	// 只可能出现在全局环境；块作用域环境不会持有此字段。
	lazy func() object.Value
}

// Environment 实现词法作用域环境。
// 通过 outer 指针形成作用域链，支持块作用域和变量遮蔽。
// 满足 object.Environment 接口。
type Environment struct {
	store map[string]Binding // 变量名 → 绑定
	outer *Environment       // 外层作用域 (nil 表示全局作用域)

	// realm 记录本环境所属的独立 realm 注册表 (nil 表示主 realm)。
	// 供执行期解析该环境所属 realm 的规范内建 (如 %ThrowTypeError%)。
	realm *object.RealmRegistry

	// version 随每次绑定变更自增 (T2-4 热点优化)。VM 的全局读取内联
	// 缓存 (OP_LOAD_GLOBAL) 以它做失效判据: 缓存快照版本 != 当前版本
	// 即整体作废。热路径只有 Get/读取, 不触碰 version。
	version uint64

	// globalThisVer 只在「globalThis 这个名字的绑定本身」发生变更时自增
	// (T3-4 热点优化三)。VM 的 globalThis memo (vm/frames.go
	// globalThisValue) 以它做失效判据 —— 整体 version 会被普通全局赋值
	// (OP_STORE_GLOBAL, 如 `t = add(t, i)` 的循环) 高频打穿, 用它判失效
	// 会让 memo 在循环段每迭代重做一次字符串 map 查找。globalThis 绑定
	// 自身几乎从不变化, 按名字收窄失效面后 memo 命中率回到 ~100%。
	// 判据口径: 任何以 name=="globalThis" 落到全局环境写路径的操作
	// (Set/Declare/DeclareGlobal/DeclareGlobalVar/DeclareImplicit/
	// SetGlobalBindingValue/DefineGlobalBinding/DeleteGlobalBinding/
	// DeclareLazy/materialize) 都自增; 无名字参数的整体复制 (CopyTo)
	// 无条件自增兜底。
	globalThisVer uint64

	// bindingValueVer 是「绑定槽纪元」(T3-4 第三十三批): 只在可能整槽覆写
	// 既有绑定的写路径上自增。VM 的 const 直读缓存以 ValueEpoch() 做失效
	// 判据 —— 判据口径见 bumpValueVer 注释。热循环的 let 写 (Set) 不在
	// 失效面上, 这是它区别于全量 version 的关键。
	bindingValueVer uint64
}

// globalThisBindingName 是 globalThis 绑定在全局环境里的名字。
// 收窄失效面用: 写路径按名字比对, 只有不等于它的写才跳过 globalThisVer。

const globalThisBindingName = "globalThis"

// GlobalThisVer 返回 globalThis 绑定自身的变更版本号 (见 globalThisVer)。
func (e *Environment) GlobalThisVer() uint64 { return e.globalThisVer }

// noteGlobalThisWrite 在写路径收尾调用: name 命中 globalThis 绑定时自增
// 专用版本号。必须与 bumpVersion 成对出现, 保持「任何写都可见」语义。
func (e *Environment) noteGlobalThisWrite(name string) {
	if name == globalThisBindingName {
		e.globalThisVer++
	}
}

// Version 返回绑定变更版本号。
func (e *Environment) Version() uint64 { return e.version }

// bumpVersion 在任何写路径后自增版本。不导出: 失效判据只要求
// "写入后版本单调变化"。
func (e *Environment) bumpVersion() { e.version++ }

// bindingValueVer 是「绑定槽纪元」: 只在**可能整槽覆写既有绑定**的写路径上
// 自增 (T3-4 第三十三批)。VM 的 const 直读缓存 (OP_LOAD_GLOBAL) 以它做失效
// 判据 —— const 绑定的值不能用普通 Set 改 (必抛 TypeError)，只能被
// defineProperty / globalThis.x= / eval 赋值这类走 Declare*/define* 整槽
// 覆写的路径改变，而这些路径都是冷路径。全量 version 会被热循环里的 let
// 写每轮 bump (props_hot 每迭代 2 次)，拿它判失效会让 const 缓存命中率
// 归零 —— 与 globalThisVer 的收窄理由同源 (见上)。
//
// 判据口径 (与 bumpValueVer 的调用点一一对应):
//   - DeclareLazy / materialize / Declare / DeclareGlobal / DeclareGlobalVar /
//     DeclareImplicit / SetGlobalBindingValue / DefineGlobalBinding /
//     DeleteGlobalBinding: 自增 (都可能覆写或重建一个 const 槽)。
//   - Set: 不自增 —— 对 const 绑定必抛 (值未变)，对非 const 绑定的修改
//     只影响未被缓存的名字 (const 直读缓存只缓存 IsConst 名字)。
//     这是本纪元区别于全量 version 的关键: 热循环的 let 写从此不 ∈ 失效面。
//   - CopyTo: 目标环境无条件自增兜底。
//
// 块作用域环境 (outer != nil) 不自增: OP_LOAD_GLOBAL 只从全局环境读，
// 子环境上的这些写不可能改变全局 const 绑定 (Declare 在子环境上只建新绑定)。

// ValueEpoch 返回绑定槽纪元 (见 bindingValueVer 注释)。
func (e *Environment) ValueEpoch() uint64 { return e.bindingValueVer }

// bumpValueVer 在「可能整槽覆写既有绑定」的写路径上自增纪元。
// 只在全局环境 (outer == nil) 自增 —— OP_LOAD_GLOBAL 只读全局环境，
// 子环境上的写不影响其 const 直读缓存。
func (e *Environment) bumpValueVer() {
	if e.outer == nil {
		e.bindingValueVer++
	}
}

// NewEnvironment 创建全局环境。
func NewEnvironment() *Environment {
	return &Environment{
		store: make(map[string]Binding),
		outer: nil,
	}
}

// NewEnclosedEnvironment 创建嵌套环境 (块作用域)。
func NewEnclosedEnvironment(outer *Environment) *Environment {
	return &Environment{
		store: make(map[string]Binding),
		outer: outer,
	}
}

// Get 查找变量。先查本地 store，未命中递归查 outer。
// 返回值和是否找到。
func (e *Environment) Get(name string) (object.Value, bool) {
	obj, ok := e.store[name]
	if ok {
		if obj.lazy != nil {
			// 惰性全局首次读取: 物化后重读 (共享工厂可能整组 Declare)。
			e.materialize(name)
			obj, ok = e.store[name]
			if !ok {
				return nil, false
			}
		}
		return obj.Value, true
	}
	if e.outer != nil {
		return e.outer.Get(name)
	}
	return nil, false
}

// GetBindingValue 是 Get 的三值版 (T3-4 第三十三批): 一次 map 查找同时
// 返回 (值, 是否存在, 是否 const 绑定, 是否函数声明绑定)。OP_LOAD_GLOBAL
// 的重填路径用它 —— 若先 Get 再 IsConst 就是两次字符串哈希, 在「每迭代都
// 重填的非 const 名字」(calls_hot 的 `add`) 上把 const 缓存的收益吃回去。
// 第三十四批带出 isFnDecl: fn 声明绑定比照 const 入绑定槽纪元直读缓存,
// 语义分界是 Set 命中 IsFnDecl 槽会 bump 纪元 (见 Set 内注释)。惰性绑定
// 物化后重读, 与 Get 逐字节同语义。
func (e *Environment) GetBindingValue(name string) (val object.Value, found, isConst, isFnDecl bool) {
	obj, ok := e.store[name]
	if ok {
		if obj.lazy != nil {
			e.materialize(name)
			obj, ok = e.store[name]
			if !ok {
				return nil, false, false, false
			}
		}
		return obj.Value, true, obj.IsConst, obj.IsFnDecl
	}
	if e.outer != nil {
		return e.outer.GetBindingValue(name)
	}
	return nil, false, false, false
}

// DeclareLazy 声明惰性全局绑定 (T3-5 冷启动惰性化)。
//
// name 立即出现在 BindingNames / hasOwnProperty / 作用域解析里 —— 可见性
// 语义与立即 Declare 完全一致；但 factory 的构造开销 (整棵内建对象树)
// 推迟到首次 Get。
//
// factory 的约定 (二选一):
//   - 单名字惰性: 返回具体值，由 materialize 写入绑定 (如 Temporal)。
//   - 多名字共享工厂: factory 自己把同组绑定全部 Declare 进环境并返回
//     nil (如 TypedArray 家族 —— 物化任意一个名字即整组就绪)。
//
// 声明占位必须在 SetupGlobals 主流程完成前就绪，因为全局收尾
// (applyBuiltinLengths / linkBuiltinPrototypes / @@species) 对惰性根
// 的收尾动作由 factory 在物化时自行补做 (见各处 IsLazyName 跳过逻辑)。
func (e *Environment) DeclareLazy(name string, factory func() object.Value) {
	e.store[name] = Binding{lazy: factory}
	e.bumpVersion()
	e.noteGlobalThisWrite(name)
	e.bumpValueVer()
}

// IsLazyName 报告 name 是否为尚未物化的惰性绑定。
// 供 SetupGlobals 的收尾遍历跳过惰性根 —— 对应收尾由惰性工厂在物化时
// 自行补做，避免惰性化被收尾遍历的 env.Get 变相打回全量物化。
func (e *Environment) IsLazyName(name string) bool {
	b, ok := e.store[name]
	return ok && b.lazy != nil
}

// materialize 物化惰性绑定: 调用工厂、写入值。先清 lazy 标记再调工厂，
// 防止工厂内部 Get 同名绑定自递归；工厂若整组 Declare (共享工厂)，
// 返回 nil，物化值已由 Declare 写入。
func (e *Environment) materialize(name string) {
	b, ok := e.store[name]
	if !ok || b.lazy == nil {
		return
	}
	factory := b.lazy
	b.lazy = nil
	e.store[name] = b
	if v := factory(); v != nil {
		// 单名字惰性: 工厂返回值写入绑定 (工厂未自行 Declare 的情形)。
		if cur, ok2 := e.store[name]; ok2 && cur.lazy == nil && cur.Value == nil {
			cur.Value = v
			e.store[name] = cur
		}
	}
	e.bumpVersion()
	e.noteGlobalThisWrite(name)
	e.bumpValueVer()
}

// Set 修改变量值。
// 在作用域链中查找变量并修改。如果变量是 const 绑定，返回错误。
// 如果变量不存在，返回错误 (应该先 Declare)。
func (e *Environment) Set(name string, val object.Value) error {
	binding, ok := e.store[name]
	if ok {
		if binding.lazy != nil {
			// 赋值前先物化 (globalThis.Temporal = x 语义 = 覆盖内建值)。
			e.materialize(name)
			binding, ok = e.store[name]
			if !ok {
				return fmt.Errorf("ReferenceError: Assignment to undeclared variable: %s", name)
			}
		}
		if binding.IsConst {
			return fmt.Errorf("TypeError: Assignment to constant variable: %s", name)
		}
		binding.Value = val
		e.store[name] = binding
		e.bumpVersion()
		e.noteGlobalThisWrite(name)
		// T3-4 第三十四批: fn 声明绑定允许被普通赋值改写 (与 const 的唯一
		// 语义差别), 而 fn 直读缓存与 const 直读缓存共用「绑定槽纪元」做
		// 失效判据。赋值命中 IsFnDecl 槽时必须 bump 纪元, 否则缓存会藏旧
		// 函数值 (vm/global_fndecl_ic_gate_test.go 场景 C/C2/C3 钉死)。
		// let / var / 隐式全局的热写不在此列 —— 它们不入该缓存, 热循环
		// 的失效面保持与第三十三批一致 (Set 不 bump 纪元)。
		if binding.IsFnDecl {
			e.bumpValueVer()
		}
		return nil
	}
	if e.outer != nil {
		return e.outer.Set(name, val)
	}
	// 变量不存在: 在非严格模式下会创建全局变量
	// 严格模式下应该报 ReferenceError
	// 这里选择在全局环境中创建 (模拟非严格模式)
	return fmt.Errorf("ReferenceError: Assignment to undeclared variable: %s", name)
}

// Declare 声明新变量 (let/const)。
// 变量在当前作用域中创建。
func (e *Environment) Declare(name string, val object.Value, isConst bool) {
	e.store[name] = Binding{
		Value:   val,
		IsConst: isConst,
	}
	e.bumpVersion()
	e.noteGlobalThisWrite(name)
	e.bumpValueVer()
}

// DeclareGlobal 执行顶层声明并写入全局环境，同时实现全局重声明检查:
//   - 词法声明 (let/const/class/import) 与已有词法声明或函数声明冲突 → SyntaxError
//   - 函数声明允许互相重定义，但与已有词法声明冲突 → SyntaxError
//   - 与无标记的绑定 (内置全局、赋值创建的全局) 不冲突，词法声明可遮蔽之
//
// REPL 每行输入独立编译，重声明只能在执行声明指令时对照持久化的
// 全局环境发现，因此检查放在运行时而非编译期。
func (e *Environment) DeclareGlobal(name string, val object.Value, isConst, isFnDecl bool) error {
	if existing, ok := e.store[name]; ok {
		// 已有词法绑定: 任何重声明都冲突。
		if existing.IsLexical {
			return fmt.Errorf("SyntaxError: Identifier '%s' has already been declared", name)
		}
		// 已有 var / 函数声明绑定: 与之同名的词法声明冲突。
		if !isFnDecl && (existing.IsVar || existing.IsFnDecl) {
			return fmt.Errorf("SyntaxError: Identifier '%s' has already been declared", name)
		}
	}
	// bumpVersion 是必须的, 不是可选项 (第三十七批闸门抓出的真 bug):
	// T2-4 的全局读取 IC 按 (名字, version) 缓存 val+**found**, 其中
	// found=false (not-found) 也入缓存 —— 绑定集合**新增成员**而不 bump
	// version, 声明前的 not-found 读就会在声明之后被永久回放
	// ("let y 声明后 y 仍 not defined", vm/global_declare_ic_gate_test.go
	// 钉死)。version 的失效契约是「绑定表的任何可见变化」, 成员增删与
	// 值覆写同属此列: Declare / DeclareLazy / DeclareImplicit / delete
	// 均已 bump, 此处补齐。
	e.store[name] = Binding{
		Value:     val,
		IsConst:   isConst,
		IsLexical: !isFnDecl,
		IsFnDecl:  isFnDecl,
	}
	e.bumpVersion()
	e.noteGlobalThisWrite(name)
	e.bumpValueVer()
	return nil
}

// DeclareGlobalVar 执行顶层 var 的绑定创建 (提升期 undefined 初始化，随后由
// OP_STORE_GLOBAL 赋值)。var 是 globalThis 的自有属性 (不可配置)，因此
// IsLexical=false、IsVar=true —— 与 let/const 的词法绑定区分开。
//
//   - 与已有词法绑定 (let/const/class) 同名 → SyntaxError
//   - 与已有 var/函数声明/内建全局同名 → 允许 (var 可重声明)
//   - 已有函数声明且本次是提升占位 (undefined) → 保留函数值，避免覆盖
func (e *Environment) DeclareGlobalVar(name string, val object.Value) error {
	if existing, ok := e.store[name]; ok {
		if existing.IsLexical {
			return fmt.Errorf("SyntaxError: Identifier '%s' has already been declared", name)
		}
		if existing.IsFnDecl && val == object.UndefinedSingleton {
			return nil
		}
	}
	e.store[name] = Binding{Value: val, IsVar: true}
	e.bumpVersion()
	e.noteGlobalThisWrite(name)
	e.bumpValueVer()
	return nil
}

// DeclareImplicit 创建"隐式赋值全局"绑定 (非严格模式下对未声明名字赋值，
// 或 globalThis.x = v 落到未声明绑定)。它是 globalThis 的自有属性且可配置
// (可 delete)，与 var 的不可配置相对。
func (e *Environment) DeclareImplicit(name string, val object.Value) {
	e.store[name] = Binding{Value: val, IsImplicit: true}
	e.bumpVersion()
	e.noteGlobalThisWrite(name)
	e.bumpValueVer()
}

// BindingNames 返回全局环境中全部绑定名 (字典序，保证确定性)。
// 供 GlobalObject 枚举 globalThis 的自有属性。
func (e *Environment) BindingNames() []string {
	names := make([]string, 0, len(e.store))
	for k := range e.store {
		names = append(names, k)
	}
	sort.Strings(names)
	return names
}

// BindingInfoOf 返回全局环境里 name 绑定的元信息 (存在性 / 值 / 种类标记)。
func (e *Environment) BindingInfoOf(name string) object.GlobalBindingInfo {
	e.materialize(name) // 惰性绑定被反射 (getOwnPropertyDescriptor 等) 触及时给出真实值
	b, ok := e.store[name]
	if !ok {
		return object.GlobalBindingInfo{Exists: false}
	}
	info := object.GlobalBindingInfo{
		Exists:     true,
		Value:      b.Value,
		IsConst:    b.IsConst,
		IsLexical:  b.IsLexical,
		IsVar:      b.IsVar,
		IsFnDecl:   b.IsFnDecl,
		IsImplicit: b.IsImplicit,
	}
	if b.Desc != nil {
		info.HasDesc = true
		info.Desc = *b.Desc
	}
	return info
}

// SetGlobalBindingValue 直接改写已有全局绑定的值 (Object.defineProperty 等
// 精确控制路径使用)，同时记录描述符覆盖。
func (e *Environment) SetGlobalBindingValue(name string, val object.Value, desc object.PropertyDescriptor) bool {
	e.materialize(name) // 覆写前先物化，防止残留的惰性标记把已定义值顶掉
	b, ok := e.store[name]
	if !ok {
		return false
	}
	b.Value = val
	d := desc
	b.Desc = &d
	e.store[name] = b
	e.bumpVersion()
	e.noteGlobalThisWrite(name)
	e.bumpValueVer()
	return true
}

// DefineGlobalBinding 以完整描述符在全局环境上定义/新建绑定
// (Object.defineProperty(globalThis, ...) 用)。
func (e *Environment) DefineGlobalBinding(name string, desc object.PropertyDescriptor) error {
	e.materialize(name) // defineProperty 覆写惰性绑定: 物化后重定义，清掉 lazy 标记
	b, ok := e.store[name]
	if !ok {
		b = Binding{}
	}
	d := desc
	b.Value = desc.Value
	b.Desc = &d
	e.store[name] = b
	e.bumpVersion()
	e.noteGlobalThisWrite(name)
	e.bumpValueVer()
	return nil
}

// DeleteGlobalBinding 删除全局绑定。仅当它对应 globalThis 的自有可配置属性
// 时成功；不存在时也返回 true (规范 delete 对不存在属性返回 true)。
func (e *Environment) DeleteGlobalBinding(name string) bool {
	e.materialize(name) // delete 前先物化，描述符判定与普通内建一致
	b, ok := e.store[name]
	if !ok {
		return true
	}
	if b.IsLexical {
		// 词法绑定不是 globalThis 的属性: delete 无效果但返回 true。
		return true
	}
	desc := e.OwnDescriptorOf(name, b)
	if !desc.Configurable {
		return false
	}
	delete(e.store, name)
	e.bumpVersion()
	e.noteGlobalThisWrite(name)
	e.bumpValueVer()
	return true
}

// OwnDescriptorOf 计算某个绑定的 globalThis 自有属性描述符。
// 词法绑定 (let/const/class) 不是 globalThis 的自有属性，返回 Configurable=false
// 且不表示自身存在 (调用方需先用 IsLexical 判段)。
func (e *Environment) OwnDescriptorOf(name string, b Binding) object.PropertyDescriptor {
	if b.Desc != nil {
		return *b.Desc
	}
	switch {
	case b.IsVar, b.IsFnDecl:
		// 顶层 var / 函数声明: 可写、可枚举、不可配置。
		return object.PropertyDescriptor{
			Value: b.Value, Writable: true, Enumerable: true, Configurable: false,
		}
	case b.IsImplicit:
		// 隐式赋值全局: 可写、可枚举、可配置。
		return object.PropertyDescriptor{
			Value: b.Value, Writable: true, Enumerable: true, Configurable: true,
		}
	default:
		// 内建/宿主全局: 可写、不可枚举、可配置；const 内建 (NaN/Infinity/
		// undefined) 不可写也不可配置。
		if b.IsConst {
			return object.PropertyDescriptor{
				Value: b.Value, Writable: false, Enumerable: false, Configurable: false,
			}
		}
		return object.PropertyDescriptor{
			Value: b.Value, Writable: true, Enumerable: false, Configurable: true,
		}
	}
}

// IsConst 检查变量是否为 const 绑定。
// 沿作用域链查找。
func (e *Environment) IsConst(name string) bool {
	binding, ok := e.store[name]
	if ok {
		return binding.IsConst
	}
	if e.outer != nil {
		return e.outer.IsConst(name)
	}
	return false
}

// Outer 返回外层环境。
// 满足 object.Environment 接口。
func (e *Environment) Outer() object.Environment {
	if e.outer == nil {
		return nil
	}
	return e.outer
}

// SetRealmRegistry 绑定本环境所属的独立 realm 注册表。
func (e *Environment) SetRealmRegistry(r *object.RealmRegistry) { e.realm = r }

// RealmRegistry 返回本环境所属的独立 realm 注册表 (nil 表示主 realm)。
func (e *Environment) RealmRegistry() *object.RealmRegistry { return e.realm }

// GetInner 返回内部环境指针 (用于 VM 直接操作)
func (e *Environment) GetInner() *Environment {
	return e
}

// HasLocal 检查变量是否在当前作用域中定义 (不查外层)
func (e *Environment) HasLocal(name string) bool {
	_, ok := e.store[name]
	return ok
}

// CopyTo 将当前作用域的所有变量复制到目标环境 (用于函数调用参数传递)
func (e *Environment) CopyTo(target *Environment) {
	for name, binding := range e.store {
		target.store[name] = binding
	}
	target.bumpVersion()
	target.globalThisVer++
	target.bumpValueVer()
}
