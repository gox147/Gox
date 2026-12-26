package object

import (
	"fmt"
	"sort"
	"strings"
)

// ParameterInfo 存储函数参数的元数据。
type ParameterInfo struct {
	Name    string // 参数名
	Default bool   // 是否有默认值
	Rest    bool   // 是否是剩余参数 (...)
}

// CompiledFunction 表示已编译为字节码的函数。
// 这是函数的"静态"形式，包含字节码但不包含运行时环境。
// 当函数被调用时，会创建一个 Closure 来绑定环境。
type CompiledFunction struct {
	// Instructions 是函数体的字节码 (编译后的指令序列)
	Instructions []byte
	// NumLocals 是函数所需的局部变量槽位数 (含外层捕获)
	NumLocals int
	// NumParameters 是参数个数
	NumParameters int
	// Length 是函数对象 length 自有属性的值 = 规范的 ExpectedArgumentCount:
	// 从左数形参, 遇到第一个"带默认值"或"rest"的形参即停 (rest 不计入;
	// 解构形参无默认值时算 1 个)。由编译器按 bytecode.FunctionMetadata.Length
	// 填入 (ECMA-262 §15.1.4 / §10.2.11 SetFunctionLength)。
	Length int
	// Parameters 是参数元数据 (名称、默认值、剩余参数标志)
	Parameters []ParameterInfo
	// Name 是函数名 (匿名函数为 "")
	Name string
	// IsArrow 标识是否为箭头函数
	IsArrow bool
	// IsMethod 标识该函数是否由"方法定义"产出 (对象字面量简洁方法 /
	// 访问器 / class 方法)。这类函数没有 [[Construct]], 除 generator /
	// async-generator 方法外无 prototype 自有属性 (OwnPropertyStore 用)。
	IsMethod bool
	// IsGenerator 标识是否为生成器函数 (function*)
	IsGenerator bool
	// IsAsync 标识是否为 async 函数
	IsAsync bool
	// IsAsyncGenerator 标识 async generator 的 wrapper (IsAsync=true 且
	// IsGenerator=false，需要显式区分于普通 async 函数)。决定函数对象
	// [[Prototype]] 与 .prototype 实例原型的种类。
	IsAsyncGenerator bool
	// SourceText 是函数的 [[SourceText]]: 用户定义的函数/方法/类构造器是
	// 精确的源码切片, toString 原样返回; 内建/合成函数留空 (toString 回退
	// NativeFunction 形态 "function name() { [native code] }")。
	SourceText string
	// IsStrict 报告函数体是否严格模式 (继承 + 指令 + 类/模块强制)。
	// VM 据此决定 this 归一与未声明赋值语义。
	IsStrict bool
	// IsDerivedConstructor 标识该函数是带 extends 的类构造器 (派生构造器)。
	// 由编译器经 FunctionMetadata 透传; VM 构造返回路径据此校验 super() 是否已调用。
	IsDerivedConstructor bool
	// BaseSlot 是函数自身变量的起始槽位 (= 外层作用域的变量数)
	// 参数和局部变量从 BaseSlot 开始排列
	BaseSlot int
	// ArgumentsSlot 是 arguments 对象的槽位 (-1 表示未使用)
	ArgumentsSlot int
	// HasNonSimpleParams 报告形参列表是否「非简单」(任一形参带默认值 / rest /
	// 解构模式)。规范 sec-evaldeclarationinstantiation 5.d.ii: 调用方为非简单
	// 形参列表时, 直接 eval 里 `var arguments` 声明是 SyntaxError —— VM 在
	// 消费直接 eval 标记时读此位, 经桥传给 eval 内建。由编译器从 AST 写入
	// FunctionMetadata.HasNonSimpleParams, 装配时透传 (见 vm.metaToCompiledFunction)。
	HasNonSimpleParams bool
	// SkipArguments 为真表示函数体从未读取 arguments 槽位 (编译期指令流
	// 扫描得出, 见 compiler.argumentsObserved)。VM 调用时跳过 arguments
	// 对象物化 (T2-4 热点优化: 省 2 次堆分配/调用)。
	SkipArguments bool
	// SelfSlot 是命名函数表达式的自引用槽位 (-1 表示无)。
	// 函数被调用时 VM 把闭包自身写入该槽，函数体内通过名字
	// 引用自身 (递归) 即读取此槽。
	SelfSlot int
	// Positions 是函数体语句的源码位置表 (offset 升序, 可为 nil)。
	// 运行时错误渲染源码帧用 (T05)。
	Positions []SrcPos
	// ParamPrologueEnd 是形参绑定前导段 (默认值/解构) 在 Instructions 中的
	// 结束偏移 (0 表示无前导段)。生成器函数在调用时先同步执行 [0, 该偏移)
	// 完成形参绑定, 函数体留待首次 next()。见 bytecode.FunctionMetadata。
	ParamPrologueEnd int
	// DeferParams 为真表示形参绑定不由调用时的前导段完成, 而留给内层驱动
	// (__spawn) 在首次驱动时执行。仅用于普通 async 函数的内层 generator:
	// 其形参求值抛错须返回 rejected Promise (而非生成器那样的同步抛出)。
	DeferParams bool
	// PrivateEnvs 是本函数编译期可见的词法私有名环境链 (由外到内), 由
	// bytecode.FunctionMetadata 透传。VM 在直接 eval 调用点据此还原调用者
	// 的 PrivateEnvironment (MakePrivateReference 继承调用者私有环境)。
	PrivateEnvs []PrivateEnvDesc
	// Constants 是函数字节码引用的常量池 (用于跨模块调用)
	// 为 nil 时使用 VM 的全局常量池
	Constants []Value
}

// PrivateEnvDesc 描述一层词法私有名环境在帧中的存放位置 (与
// bytecode.PrivateEnvDesc 同构; object 与 bytecode 互不依赖, 由 vm 层转换)。
type PrivateEnvDesc struct {
	Slot  int
	Names []string
}

// SrcPos 是语句的源码位置。Offset 是语句首条指令在**所属编译单元**
// (主脚本或函数体) 指令流里的位置 —— 不同编译单元的 offset 空间独立。
// 与 bytecode.SrcPos 结构相同但独立定义 (object 与 bytecode 互不依赖,
// 由 vm 层在加载函数时转换)。
type SrcPos struct {
	Offset int
	Line   int
	Col    int
}

// SortSrcPos 按 Offset 升序排序。
func SortSrcPos(s []SrcPos) {
	sort.Slice(s, func(i, j int) bool { return s[i].Offset < s[j].Offset })
}

func (f *CompiledFunction) Type() ObjectType { return COMPILED_FUNCTION_OBJ }
func (f *CompiledFunction) Inspect() string {
	name := f.Name
	if name == "" {
		name = "anonymous"
	}
	return fmt.Sprintf("[Function: %s]", name)
}

func (f *CompiledFunction) IsTruthy() bool { return true }

func (f *CompiledFunction) GetProperty(name string) (Value, bool) {
	switch name {
	case "name":
		return NewString(f.Name), true
	case "length":
		return NewInt(int64(f.Length)), true
	}
	return nil, false
}

func (f *CompiledFunction) SetProperty(name string, val Value) {
	// 函数属性不可设置
}

// Closure 表示一个绑定了词法环境的函数。
// 闭包 = 编译后的函数 + 捕获的环境 + this 绑定 + 捕获的局部变量。
// 每次函数声明或函数表达式求值时创建闭包。
type Closure struct {
	Fn   *CompiledFunction // 被闭包的函数
	Env  Environment       // 捕获的词法环境 (全局环境)
	This Value             // this 绑定 (箭头函数复用外层 this)
	// NewTarget 是词法捕获的 new.target。仅两类闭包会设置:
	//   - 箭头函数: 创建时捕获所在帧生效的 new.target (与 This 同型);
	//   - 直接 eval 的包装闭包: VM 把调用者帧的 new.target 经桥传入, 由 eval
	//     内建写在闭包上 (stdlib 无法直接触达 VM 帧)。
	// 其余 (普通函数/方法/构造器) 恒为 nil —— 其 new.target 由调用形态决定
	// (OP_NEW / super() 经 pendingNewTarget 写入), 见 vm.callClosure。
	NewTarget      Value
	// DirectEvalArgs 仅由直接 eval 的包装闭包设置: 调用者帧的 arguments 对象。
	// callClosure / callClosureFast 装配帧时把它直接装入包装函数的 arguments
	// 槽, 使 eval 源码词法继承调用者的 arguments (而非新造一个空 arguments)。
	DirectEvalArgs Value
	IsArrow        bool    // 是否为箭头函数
	CapturedLocals []Value // 捕获的外层局部变量
	CreatedAtFrame int     // 创建时的帧索引 (用于递归自引用检测)
	// IterEpoch 是创建该闭包时, 创建帧已执行的迭代边界次数 (见 vm.Frame.Epoch)。
	// 迭代边界只应定版"每轮新建"的词法绑定 (LoopEpoch 之后的 slot), 共享绑定
	// (var / 外层 let) 的写入仍需传播给更早迭代的闭包 —— 靠它与帧的 SealMarks
	// 比较来判定 (rUm0q6)。
	IterEpoch int
	Proto     Value            // prototype 属性 (new 实例的原型; 箭头函数无)
	Props     map[string]Value // 其他可设置属性 (如 class 的静态方法)
	// propKeyOrder 记录非结构性自有字符串键 (Props / PropDescs 里的键, 不含
	// length/name/prototype) 的**插入顺序**, 供 OwnKeys / EnumerableOwnKeys 按
	// 规范的 OrdinaryOwnPropertyKeys (整数键升序 → 字符串键插入序) 输出 —— 此前
	// 直接对 map 名排序, 既非插入序也不满足规范。
	propKeyOrder []string
	// funcSymStore 是函数对象的 Symbol 键自有属性槽 (嵌入复用), 使 *Closure 满足
	// SymbolPropertyStore —— 否则 `f[sym] = 1` 被静默丢弃。
	funcSymStore
	// NonEnumProps 记录 Props 中"不可枚举"的键 (内置静态成员 / class 静态
	// 方法/访问器)。普通赋值 (f.custom = 1) 与 class 静态字段不在此列,
	// 因此 Object.keys(fn) 能列出它们而排除掉方法/内置成员。
	NonEnumProps map[string]bool
	// PropDescs 存储 Object.defineProperty 显式定义过的自有属性描述符
	// (按属性名)。读取优先于 Props 与 name/length/prototype 的结构体语义,
	// 使 defineProperty 定义的访问器/不可写属性在函数对象上可观测,
	// 见 OwnPropertyStore。
	PropDescs map[string]PropertyDescriptor
	// FuncPrototype 是函数对象自身的 [[Prototype]] (与实例侧的 Proto 不同)。
	// 按函数种类指向 %Function.prototype% / %GeneratorFunction.prototype% /
	// %AsyncFunction.prototype% / %AsyncGeneratorFunction.prototype%。
	// 由 vm.createClosure 赋值；nil 时回退到全局 %Function.prototype%。
	FuncPrototype Value
	// NonExtensible 承载用户函数对象的 [[Extensible]] 槽位 (round71:
	// Object.preventExtensions/seal/freeze 此前对闭包无效)。
	NonExtensible bool
	// privateMethodKeys 记录本函数对象 (class 构造器) 上以私有键定义的
	// **静态私有方法/访问器** (不含静态私有字段)。静态私有字段与静态私有
	// 方法都挂在构造器函数对象上且都不可枚举, 单靠描述符无法区分; 由
	// OP_SET_METHOD_DYN 在定义时登记, 供 PrivateSet 只读判定查询。
	privateMethodKeys map[string]bool
}

// MarkPrivateMethod 登记 pk 为静态私有方法键。
func (c *Closure) MarkPrivateMethod(pk string) {
	if c == nil || pk == "" {
		return
	}
	if c.privateMethodKeys == nil {
		c.privateMethodKeys = make(map[string]bool)
	}
	c.privateMethodKeys[pk] = true
}

// IsPrivateMethod 报告 pk 是否为登记的静态私有方法键。
func (c *Closure) IsPrivateMethod(pk string) bool {
	if c == nil || c.privateMethodKeys == nil {
		return false
	}
	return c.privateMethodKeys[pk]
}

func (c *Closure) Type() ObjectType { return CLOSURE_OBJ }
func (c *Closure) Inspect() string {
	if c.Fn != nil {
		return c.Fn.Inspect()
	}
	return "[Closure]"
}

func (c *Closure) IsTruthy() bool { return true }

func (c *Closure) GetProperty(name string) (Value, bool) {
	// 显式定义过的描述符 (Object.defineProperty) 优先: 访问器调用 getter
	// (this = 闭包本身), 数据属性返回描述符的值。
	if d, ok := c.PropDescs[name]; ok {
		if d.Deleted {
			// 该自有属性已被 delete: 跳过结构体/Props 回退, 沿原型链取 (规范)。
			return funcProtoLookupChain(c, name)
		}
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Getter != nil && IsCallable(acc.Getter) {
				return CallFunction(acc.Getter, c), true
			}
			return UndefinedSingleton, true
		}
		if d.Value == nil {
			return UndefinedSingleton, true
		}
		return d.Value, true
	}
	// 先查自定义属性 (如 class 的静态方法/静态访问器)
	if c.Props != nil {
		if val, ok := c.Props[name]; ok {
			// 访问器属性: 调用 getter (this = 类本身)
			if acc, isAcc := val.(*Accessor); isAcc {
				if acc.Getter != nil && IsCallable(acc.Getter) {
					return CallFunction(acc.Getter, c), true
				}
				return UndefinedSingleton, true
			}
			return val, true
		}
	}
	switch name {
	case "name":
		if c.Fn != nil {
			return NewString(c.Fn.Name), true
		}
		return NewString(""), true
	case "length":
		if c.Fn != nil {
			return NewInt(int64(c.Fn.Length)), true
		}
		return NewInt(0), true
	case "prototype":
		// 箭头函数、async 函数(非生成器)、方法定义 (对象字面量简洁方法 /
		// 访问器 / class 方法) 都没有 prototype 自有属性。GetProperty 的
		// found 返回值同时驱动 HasProperty (`'prototype' in fn`)，返回
		// true 会让 desc.get 等方法的 `in` 误判为真 (test262 getters-prop-desc
		// 等)；与 closureHasPrototypeOwn 保持同一口径。
		if !closureHasPrototypeOwn(c) {
			return nil, false
		}
		if c.Proto != nil {
			return c.Proto, true
		}
		// 惰性创建默认 prototype (含 constructor 自引用)
		p := NewObject()
		p.SetBuiltinProperty("constructor", c)
		// 实例原型 (fn.prototype) 的 [[Prototype]]:
		//   普通/async 函数 → %Object.prototype%; function* → %GeneratorPrototype%;
		//   async function* → %AsyncGeneratorPrototype%。(async 函数无 prototype,
		//   已在上方提前返回。)
		if c.Fn != nil {
			if c.Fn.IsAsyncGenerator {
				if gp := GetAsyncGeneratorProto(); gp != nil {
					p.Proto = gp
				}
			} else if c.Fn.IsGenerator {
				if gp := GetGeneratorPrototype(); gp != nil {
					p.Proto = gp
				}
			} else if op := GetObjectPrototype(); op != nil {
				p.Proto = op
			}
		} else if op := GetObjectPrototype(); op != nil {
			p.Proto = op
		}
		c.Proto = p
		return c.Proto, true
	case "call", "apply", "bind", "toString":
		// Function.prototype 共享方法实现见 funcproto.go
		return funcProtoLookup(c, name)
	}
	// 非严格用户函数: caller/arguments 保留宽松语义 (不得沿原型链命中
	// Function.prototype 上的毒化访问器抛出 TypeError)。
	if (name == "caller" || name == "arguments") && c.Fn != nil && !c.Fn.IsStrict {
		return nil, false
	}
	// 其余属性沿函数对象 [[Prototype]] 链查找 (如 .constructor → Function /
	// GeneratorFunction / AsyncFunction / AsyncGeneratorFunction)。
	if val, ok := funcProtoLookupChain(c, name); ok {
		return val, true
	}
	return nil, false
}

// writesFunctionSlot 报告一次对函数对象 length/name 的写入是否属于"类静态
// 成员定义"语义 —— 即被写入的值是函数或访问器。规范里类成员定义用
// DefinePropertyOrThrow (可覆盖 length/name), 而普通赋值 fn.name = "x" 因
// [[Writable]]: false 静默失败; 二者在 Gox 共用 OP_SET_PROP, 只能靠值形态区分。
func writesFunctionSlot(val Value) bool {
	if IsCallable(val) {
		return true
	}
	_, isAcc := val.(*Accessor)
	return isAcc
}

func (c *Closure) SetProperty(name string, val Value) {
	c.SetPropertyResult(name, val)
}

// SetPropertyResult 与 SetProperty 语义相同, 返回 [[Set]] 是否成功。
// false 时严格模式 VM 按 6.2.3.2 PutValue step 6.b 抛 TypeError。
func (c *Closure) SetPropertyResult(name string, val Value) bool {
	// 显式定义过的描述符优先: 访问器调用 setter (this = 闭包本身);
	// 不可写数据属性静默失败 (与 GetProperty 的 PropDescs 分支对称)。
	if d, ok := c.PropDescs[name]; ok {
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, c, val)
				return true
			}
			return false
		}
		if !d.Writable {
			return false
		}
		d.Value = val
		c.PropDescs[name] = d
		return true
	}
	// 规范: 函数对象的 length / name 是 { [[Writable]]: false } 自有属性
	// (SetFunctionName / 内建函数定义)。普通赋值在非严格模式静默失败。
	// Gox 把这两个值存在结构体字段 (Fn.NumParameters / Fn.Name) 里, 若放行
	// 赋值会写进 Props 并遮蔽结构值, 于是 Object.getOwnPropertyDescriptor
	// 报不可写、而 propertyHelper 的 isWritable 探针 (obj.length = x) 却能改
	// 成功 —— 自相矛盾。
	//
	// 例外: 类静态成员定义走的是同一 OP_SET_PROP (规范里是
	// DefinePropertyOrThrow), `class C { static name(){} }` 会把 name 落成
	// 一个函数/访问器 —— 这种"值是函数/访问器"的写入放行 (test262
	// *-init-fn-name-class 系列), 字符串/数字等普通赋值拒绝。
	if (name == "length" || name == "name") && !writesFunctionSlot(val) {
		return false
	}
	if name == "prototype" {
		if !closureHasPrototypeOwn(c) && c.NonExtensible {
			return false
		}
		c.Proto = val
		return true
	}
	// 已有访问器且写入的不是新访问器: 调用 setter (this = 类本身)
	if c.Props != nil {
		if cur, ok := c.Props[name]; ok {
			if acc, isAcc := cur.(*Accessor); isAcc {
				if _, valIsAcc := val.(*Accessor); !valIsAcc {
					if acc.Setter != nil && IsCallable(acc.Setter) {
						CallFunction(acc.Setter, c, val)
						return true
					}
					return false
				}
			}
		}
	}
	// 其余属性存入 Props (如 class 的静态方法/访问器)
	// 非严格用户函数对 caller/arguments 的赋值不触发原型链毒化 setter。
	skipProtoSetter := (name == "caller" || name == "arguments") && c.Fn != nil && !c.Fn.IsStrict
	if c.Props != nil {
		if _, exists := c.Props[name]; !exists && !skipProtoSetter {
			if acc := funcProtoAccessorSetter(c, name); acc != nil {
				if acc.Setter != nil && IsCallable(acc.Setter) {
					CallFunction(acc.Setter, c, val)
					return true
				}
				return false
			}
		}
	} else if !skipProtoSetter {
		if acc := funcProtoAccessorSetter(c, name); acc != nil {
			if acc.Setter != nil && IsCallable(acc.Setter) {
				CallFunction(acc.Setter, c, val)
				return true
			}
			return false
		}
	}
	if c.Props == nil {
		c.Props = make(map[string]Value)
	}
	if _, exists := c.Props[name]; !exists && c.NonExtensible {
		return false
	}
	noteFuncKey(&c.propKeyOrder, name)
	c.Props[name] = val
	// 默认按"内建/结构性"语义记为不可枚举; 用户赋值与 class 静态字段由 VM
	// 经 MarkEnumerable 显式转正 (见 vm OP_SET_PROP 等)。这样宿主在 setup
	// 期间用 SetProperty 注册的内建静态成员 (String.fromCharCode 等) 天然
	// 不可枚举, 无需逐点迁移。
	c.SetNonEnumerableProperty(name)
	return true
}

// MarkEnumerable 把函数对象上的自有属性标记为可枚举 (用户赋值 / class 静态
// 字段)。与 SetNonEnumerableProperty 相对。
func (c *Closure) MarkEnumerable(name string) {
	if c.NonEnumProps != nil {
		delete(c.NonEnumProps, name)
	}
}

// IsExtensible / PreventExtensions / freezeProperties 让 *Closure 满足
// extensibility / ExtensibleObject 接口 (Object.preventExtensions/seal/freeze)。
func (c *Closure) IsExtensible() bool { return !c.NonExtensible }
func (c *Closure) PreventExtensions() {
	c.NonExtensible = true
	c.MarkNonExtensible()
}

func (c *Closure) freezeProperties(freeze bool) {
	if c.PropDescs == nil {
		c.PropDescs = make(map[string]PropertyDescriptor)
	}
	// 结构性自有属性 length / name / prototype 也要落成不可配置 (freeze 时
	// 还不可写) 的描述符, 否则 isFrozen 仍会看到可配置的虚拟属性。
	if d, ok := c.PropDescs["length"]; ok {
		if !d.Deleted {
			d.Configurable = false
			if freeze {
				d.Writable = false
			}
			c.PropDescs["length"] = d
		}
	} else {
		n := 0
		if c.Fn != nil {
			n = c.Fn.Length
		}
		d := closureLengthDescriptor(n)
		d.Configurable = false
		d.Writable = false
		c.PropDescs["length"] = d
	}
	if d, ok := c.PropDescs["name"]; ok {
		if !d.Deleted {
			d.Configurable = false
			if freeze {
				d.Writable = false
			}
			c.PropDescs["name"] = d
		}
	} else if d, ok := functionNameDescriptor(c); ok {
		d.Configurable = false
		d.Writable = false
		c.PropDescs["name"] = d
	}
	if closureHasPrototypeOwn(c) {
		if d, ok := c.PropDescs["prototype"]; ok {
			if !d.Deleted {
				d.Configurable = false
				if freeze {
					d.Writable = false
				}
				c.PropDescs["prototype"] = d
			}
		} else {
			v, _ := c.GetProperty("prototype")
			if v == nil {
				v = UndefinedSingleton
			}
			c.PropDescs["prototype"] = PropertyDescriptor{
				Value: v, Writable: !freeze, Enumerable: false, Configurable: false,
			}
		}
	}
	// 其余显式描述符: 统一非配置 / 冻结。
	for k, d := range c.PropDescs {
		if d.Deleted {
			continue
		}
		d.Configurable = false
		if freeze {
			d.Writable = false
		}
		c.PropDescs[k] = d
	}
	// Props 里尚未物化为描述符的普通属性 (赋值 / class 静态成员) 逐个物化。
	for k, v := range c.Props {
		if isFunctionStructuralKey(k) {
			continue
		}
		if _, exists := c.PropDescs[k]; exists {
			continue
		}
		if acc, isAcc := v.(*Accessor); isAcc {
			c.PropDescs[k] = PropertyDescriptor{
				Value: acc, Writable: false, Enumerable: !c.NonEnumProps[k], Configurable: false,
			}
			continue
		}
		c.PropDescs[k] = PropertyDescriptor{
			Value: v, Writable: !freeze, Enumerable: !c.NonEnumProps[k], Configurable: false,
		}
	}
	c.freezeSymbolProps(freeze)
}

// BuiltinFunction 表示用 Go 实现的内建函数。
// 用于 console.log, Math.abs, JSON.stringify 等不需要 this 的函数。
type BuiltinFunction struct {
	Name       string
	Fn         func(args ...Value) Value
	Properties map[string]Value // 静态属性 (如 String.fromCharCode)
	// propKeyOrder 记录 Properties / PropDescs 里非结构性自有字符串键的插入顺序
	// (见 *Closure.propKeyOrder 的说明), 供 OwnKeys / EnumerableOwnKeys 按规范顺序输出。
	propKeyOrder []string
	// funcSymStore 是内建函数对象的 Symbol 键自有属性槽 (嵌入复用)。
	funcSymStore
	// NonEnumProps 记录 Properties 中"不可枚举"的键 (内置静态成员)。
	// 用户赋值 (String.qq = 5) 不在此列, 故 Object.keys(String) 只列用户
	// 新增的属性。见 OwnPropertyStore / EnumerableOwnKeys。
	NonEnumProps map[string]bool
	// PropDescs 存储 Object.defineProperty 显式定义过的自有属性描述符,
	// 读取优先于 Properties 与 name/length 的结构体语义, 见 OwnPropertyStore。
	PropDescs map[string]PropertyDescriptor
	// ReturnIsValue 为 true 时，Fn 返回的 *Error 是"普通值"而非异常，
	// VM 不会将其抛出。典型例子: Error/TypeError 等错误构造器——
	// new Error("x") 与 Error("x") 都应返回错误对象本身，而不是 throw。
	ReturnIsValue bool
	// FuncPrototype 是函数对象自身的 [[Prototype]]。nil 时回退到全局
	// %Function.prototype% (绝大多数内置函数如此)。
	FuncPrototype Value
	// NotConstructable 为 true 时该内建函数**不实现 [[Construct]]** ——
	// 规范里大量内建函数 (原型方法、getter、命名空间函数如 Temporal.Now.*)
	// 都没有 [[Construct]]，`new f()` 须抛 TypeError，且
	// isConstructor(f) (经 Reflect.construct 的 newTarget 校验) 须为 false。
	// Gox 此前把所有内建一律当可构造 (OP_NEW 直接调 Fn)，导致 Test262 的
	// not-a-constructor 族整体失败。
	NotConstructable bool
	// 绑定函数 (Function.prototype.bind 产物) 的 [[BoundTargetFunction]] /
	// [[BoundThis]] / [[BoundArguments]]。非绑定函数三者恒 nil/空。
	// [[Construct]] 需要它们把 new.target 与构造参数按规范转发到底层目标。
	BoundTarget Value
	BoundThis   Value
	BoundArgs   []Value
	// Realm 是该内建函数所属的独立 realm 注册表 (nil 表示主 realm)。
	// 目前仅 Array 构造器在建域期写入, 供 ArraySpeciesCreate 的跨 realm
	// %Array% 判定 (GetFunctionRealm) 使用。
	Realm *RealmRegistry
	// RequiresNew 为 true 时该内建函数只能经 `new` 调用:
	// 作为普通函数调用 (NewTarget 为 undefined) 须抛 TypeError。
	// 规范里 Temporal 的构造器 (PlainDate/Duration/Instant/...) 属此类 ——
	// `Temporal.PlainDate(1970,1,1)` 必须报错, 只有 `new Temporal.PlainDate(...)`
	// 合法。VM 在用 `new` 调用内建时经 EnterConstructCall 置位,
	// 构造器体以 object.IsConstructCall() 读取。
	RequiresNew bool
	// ResolvesNewTargetProto 标记该内建构造器在自身构造流程里按规范顺序
	// 解析 newTarget.prototype (OrdinaryCreateFromConstructor)。Reflect.construct
	// 对这类构造器不得抢先读取 newTarget.prototype —— 否则参数/内部槽校验
	// 本应优先抛出的错误 (如 ArrayBuffer 的 RangeError) 会被原型 getter
	// 的异常掩盖。目前由 ArrayBuffer / SharedArrayBuffer 置位。
	ResolvesNewTargetProto bool
	// IsTypedArrayCtor 标记本内建函数是某个 TypedArray 构造器
	// (Uint8Array 等)。VM 据此识别派生类 super(...) 的父构造器调用,
	// 把返回的 TypedArray 实例回填为派生构造器帧的 this (super() 走
	// [[Construct]] 而非普通调用, 见 vm.invokeWithThis)。
	IsTypedArrayCtor bool
	// Length 是函数对象 length 自有属性的值 (规范形参个数)。
	//
	// T3-5 第二十三批: 此前内建函数的 length 只存在于 PropDescs 里 —— 于是
	// 每个内建函数都要为它建一张 map 并分配一个描述符, 而 SetupGlobals 末尾
	// 的 applyBuiltinLengths 又会逐个写一遍, 这条路径在本机剖面里占初始化
	// 时间的约 6%。GetProperty / OwnDescriptor 的 "length" 分支本就按规范
	// 硬编码了不可写/不可枚举/可配置, 所以结构体字段足以承载它, 语义不变,
	// 却省掉每个函数一次 map 建立。用户显式 defineProperty 的 length 仍写
	// PropDescs, 优先级不变。
	Length int
	// NonExtensible / Frozen 承载内建函数对象的 [[Extensible]] 槽位与冻结态
	// (round16 %ThrowTypeError% 需 Object.isFrozen===true / isExtensible===false)。
	// 零值即可扩展、未冻结，与改前行为一致。
	NonExtensible bool
	Frozen        bool
}

// IsExtensible / PreventExtensions / freezeProperties 让 *BuiltinFunction 满足
// extensibility / ExtensibleObject 接口（Object.freeze/seal/isFrozen 路径）。
func (b *BuiltinFunction) IsExtensible() bool { return !b.NonExtensible }
func (b *BuiltinFunction) PreventExtensions() {
	b.NonExtensible = true
	b.MarkNonExtensible()
}

func (b *BuiltinFunction) freezeProperties(freeze bool) {
	b.Frozen = freeze
	b.freezeSymbolProps(freeze)
	if len(b.PropDescs) > 0 {
		for k, d := range b.PropDescs {
			if d.Deleted {
				continue
			}
			d.Configurable = false
			if freeze {
				d.Writable = false
			}
			b.PropDescs[k] = d
		}
	}
	if len(b.Properties) > 0 {
		// 把未显式定义的自有属性逐个物化为不可配置描述符。
		if b.PropDescs == nil {
			b.PropDescs = make(map[string]PropertyDescriptor)
		}
		for k, v := range b.Properties {
			if _, ok := b.PropDescs[k]; ok {
				continue
			}
			b.PropDescs[k] = PropertyDescriptor{
				Value: v, Writable: !freeze,
				Enumerable: !b.NonEnumProps[k], Configurable: false,
			}
		}
	}
}

// constructCallDepth 记录当前是否处于"内建经 new 调用"的同步窗口。
// VM 的 OP_NEW 内建分支在调用 Fn 前置位、返回后复位。
var constructCallDepth int

// EnterConstructCall / LeaveConstructCall 由 VM 在内建构造调用前后配对调用。
func EnterConstructCall() { constructCallDepth++ }
func LeaveConstructCall() { constructCallDepth-- }

// IsConstructCall 报告当前是否处在内建经 new 调用的窗口内。
func IsConstructCall() bool { return constructCallDepth > 0 }

// pendingConstructTarget 由 VM 在内建构造调用窗口内置位: 直接 new 时是
// 内建自身, super() 转发时是派生类构造器 —— 抽象基类 (Iterator) 据此实现
// "NewTarget 为 undefined 或活动函数对象则 TypeError"。
var pendingConstructTarget Value

// SetPendingConstructTarget 由 VM 在构造窗口开启时调用。
func SetPendingConstructTarget(v Value) { pendingConstructTarget = v }

// PendingConstructTarget 返回当前构造窗口的 new.target (未置位时 nil)。
func PendingConstructTarget() Value { return pendingConstructTarget }

func (b *BuiltinFunction) Type() ObjectType { return BUILTIN_OBJ }
func (b *BuiltinFunction) Inspect() string {
	return fmt.Sprintf("[Function: %s]", b.Name)
}

func (b *BuiltinFunction) IsTruthy() bool { return true }

func (b *BuiltinFunction) GetProperty(name string) (Value, bool) {
	// 显式定义过的描述符 (Object.defineProperty) 优先。
	if d, ok := b.PropDescs[name]; ok {
		if d.Deleted {
			return funcProtoLookupChain(b, name)
		}
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Getter != nil && IsCallable(acc.Getter) {
				return CallFunction(acc.Getter, b), true
			}
			return UndefinedSingleton, true
		}
		if d.Value == nil {
			return UndefinedSingleton, true
		}
		return d.Value, true
	}
	// 先查自定义属性
	if b.Properties != nil {
		if val, ok := b.Properties[name]; ok {
			return val, true
		}
	}
	switch name {
	case "name":
		return NewString(b.Name), true
	case "length":
		return NewInt(int64(b.Length)), true
	case "call", "apply", "bind", "toString":
		return funcProtoLookup(b, name)
	}
	// 其余属性沿函数对象 [[Prototype]] 链查找 (如 .constructor)。
	if val, ok := funcProtoLookupChain(b, name); ok {
		return val, true
	}
	return nil, false
}

func (b *BuiltinFunction) SetProperty(name string, val Value) {
	b.SetPropertyResult(name, val)
}

// SetPropertyResult 与 SetProperty 语义相同, 返回 [[Set]] 是否成功。
// false 时严格模式 VM 按 6.2.3.2 PutValue step 6.b 抛 TypeError。
func (b *BuiltinFunction) SetPropertyResult(name string, val Value) bool {
	// 显式定义过的描述符优先 (与 GetProperty / OwnDescriptor 的优先级对称):
	// 访问器调用 setter; 不可写则静默失败, 可写则只改值。
	if d, ok := b.PropDescs[name]; ok {
		if d.Deleted {
			if acc := funcProtoAccessorSetter(b, name); acc != nil {
				if acc.Setter != nil && IsCallable(acc.Setter) {
					CallFunction(acc.Setter, b, val)
					return true
				}
				return false
			}
		} else {
			if acc, isAcc := d.Value.(*Accessor); isAcc {
				if acc.Setter != nil && IsCallable(acc.Setter) {
					CallFunction(acc.Setter, b, val)
					return true
				}
				return false
			}
			if !d.Writable {
				return false
			}
			d.Value = val
			b.PropDescs[name] = d
			return true
		}
	}
	// 规范: length / name 是 { [[Writable]]: false } 自有属性。Gox 里内建名
	// 由 NewBuiltin 的结构体字段给 (等价 SetFunctionName), 因此这里的赋值只
	// 会让"描述符说不可写、isWritable 探针却能改"自相矛盾 —— 直接拒绝。
	// 需要改内建 length 请用 DefineOwn (显式写 PropDescs)。
	switch name {
	case "length", "name":
		return false
	}
	// 无自有数据属性: 沿 [[Prototype]] 链找访问器 setter (如 Function.prototype
	// 上的毒化 caller/arguments 访问器 —— 赋值须抛 TypeError)。
	if acc := funcProtoAccessorSetter(b, name); acc != nil {
		if acc.Setter != nil && IsCallable(acc.Setter) {
			CallFunction(acc.Setter, b, val)
			return true
		}
		return false
	}
	if b.Properties != nil {
		if _, exists := b.Properties[name]; exists {
			b.Properties[name] = val
			return true
		}
	}
	if b.NonExtensible {
		return false
	}
	if b.Properties == nil {
		b.Properties = make(map[string]Value)
	}
	noteFuncKey(&b.propKeyOrder, name)
	b.Properties[name] = val
	// 默认不可枚举 (内建静态成员语义); 用户赋值由 VM 经 MarkEnumerable 转正。
	if b.NonEnumProps == nil {
		b.NonEnumProps = make(map[string]bool)
	}
	b.NonEnumProps[name] = true
	return true
}

// MarkEnumerable 把内建函数对象上的自有属性标记为可枚举 (用户赋值)。
func (b *BuiltinFunction) MarkEnumerable(name string) {
	if b.NonEnumProps != nil {
		delete(b.NonEnumProps, name)
	}
}

// nonConstructableBuiltins 是规范明确**不带** [[Construct]] 的内建函数名
// (来源: test262 各 */not-a-constructor.js 用例 + species 用的 parseInt)。
// 绝大多数原型方法已走 BuiltinMethod (天然不可构造); 这里收编以
// NewBuiltin 形式注册的静态/命名空间/原型函数 (rFXXbq: 200 例 not-a-
// constructor 族)。注意 Promise/Proxy 本身可构造, 不在名单。
var nonConstructableBuiltins = map[string]bool{
	"Symbol.iterator": true, "Symbol.matchAll": true, "Symbol.search": true,
	"UTC": true, "abs": true, "acos": true, "acosh": true, "add": true,
	"adopt": true, "all": true, "allKeyed": true, "allSettled": true,
	"allSettledKeyed": true, "and": true, "any": true, "apply": true,
	"asIntN": true, "asUintN": true, "asin": true, "asinh": true,
	"assign": true, "atan": true, "atan2": true, "atanh": true,
	"cbrt": true, "ceil": true, "clz32": true, "compare": true,
	"compareExchange": true, "construct": true, "cos": true, "cosh": true,
	"create": true, "decodeURI": true, "decodeURIComponent": true,
	"defer": true, "defineProperties": true, "defineProperty": true,
	"deleteProperty": true, "deref": true, "dispose": true,
	"disposeAsync": true, "encodeURI": true, "encodeURIComponent": true,
	"entries": true, "escape": true, "eval": true, "exchange": true,
	"exp": true, "expm1": true, "f16round": true, "floor": true,
	"for": true, "freeze": true, "from": true, "fromAsync": true,
	"fromBase64": true, "fromHex": true,
	"fromCharCode": true, "fromCodePoint": true, "fromEntries": true,
	"fromEpochMilliseconds": true, "fromEpochNanoseconds": true,
	"fround": true, "get": true, "getOrInsert": true,
	"getOrInsertComputed": true, "getOwnPropertyDescriptor": true,
	"getOwnPropertyDescriptors": true, "getOwnPropertyNames": true,
	"getOwnPropertySymbols": true, "getPrototypeOf": true, "has": true,
	"hasOwn": true, "hypot": true, "imul": true, "instant": true,
	"isError": true,
	"is":      true, "isArray": true, "isExtensible": true, "isFinite": true,
	"isFrozen": true, "isInteger": true, "isLockFree": true, "isNaN": true,
	"isRawJSON": true, "isSafeInteger": true, "isSealed": true,
	"isView": true, "keyFor": true, "keys": true, "load": true,
	"localeCompare": true, "log": true, "log10": true, "log1p": true,
	"log2": true, "max": true, "min": true, "move": true, "next": true,
	"notify": true, "now": true, "of": true, "or": true, "ownKeys": true,
	"wait": true, "waitAsync": true,
	"parse": true, "parseFloat": true, "parseInt": true, "pause": true,
	"plainDateTimeISO": true, "pow": true, "preventExtensions": true,
	"race": true, "random": true, "raw": true, "rawJSON": true,
	"register": true, "reject": true, "resolve": true, "return": true,
	"revoke":    true,
	"revocable": true, "round": true, "seal": true, "set": true,
	"setDate": true, "setFullYear": true, "setHours": true,
	"setMilliseconds": true, "setMinutes": true, "setMonth": true,
	"setPrototypeOf": true, "setSeconds": true, "setUTCDate": true,
	"setUTCFullYear": true, "setUTCHours": true, "setUTCMilliseconds": true,
	"setUTCMinutes": true, "setUTCMonth": true, "setUTCSeconds": true,
	"sign": true, "sin": true, "sinh": true, "slice": true,
	"sliceToImmutable": true, "sqrt": true, "stack": true, "store": true,
	"stringify": true, "sub": true, "sumPrecise": true, "tan": true,
	"tanh": true, "throw": true, "timeZoneId": true,
	"toLocaleLowerCase": true, "toLocaleUpperCase": true, "toString": true,
	"transferToImmutable": true, "trunc": true, "try": true,
	"unregister": true, "use": true, "values": true, "xor": true,
	"zonedDateTimeISO": true,
}

// NewBuiltin 创建内建函数的便捷函数。
// NotConstructable 按 nonConstructableBuiltins 名单判定
// (rFXXbq: not-a-constructor 族, 200 例)。
// 匹配同时接受全名与"最后一个 '.' 之后的裸名" —— 部分注册点用
// 限定名 (如 "Reflect.getPrototypeOf"), 名单按裸名登记
// (T4 r8DmKW: 此前限定名漏匹配, Reflect 全系 not-a-constructor 用例
// 的 isConstructor 误判 true)。
func NewBuiltin(name string, fn func(args ...Value) Value) *BuiltinFunction {
	_, nonCtor := nonConstructableBuiltins[name]
	if !nonCtor {
		if i := strings.LastIndexByte(name, '.'); i >= 0 {
			_, nonCtor = nonConstructableBuiltins[name[i+1:]]
		}
	}
	return &BuiltinFunction{Name: name, Fn: fn, NotConstructable: nonCtor}
}

// SetFunctionLength 以内建语义设置函数对象的 length 自有属性:
// 值为 n, 描述符 { [[Writable]]: false, [[Enumerable]]: false,
// [[Configurable]]: true }。
//
// 必须写结构体字段而不是 SetProperty: 后者只写 Properties, 而 OwnDescriptor
// ("length") 走的是结构体分支, 于是会出现 `Function.length === 1` 但
// `getOwnPropertyDescriptor(Function,"length").value === 0` 的口径分裂
// (built-ins/Function 类用例会因此挂)。
//
// T3-5 第二十三批: 由「写 PropDescs」改为「写 Length 字段」—— 见字段注释。
// 语义不变, 闸门 stdlib/builtin_lengths_test.go。
func (b *BuiltinFunction) SetFunctionLength(n int) {
	// T3-5 第二十三批: 结构体 Length 是唯一真相源 (见 BuiltinFunction.Length)。
	//
	// 用户显式 defineProperty(f, "length", {...}) 走 *BuiltinFunction.DefineOwn
	// 的 length 分支, 那里**同时**写 PropDescs 与这个字段 —— 否则 delete
	// f.length 再重新 defineProperty 的序列会让两份取值互相看不见。
	// 这条分支曾被怀疑拖慢 fib28 而短暂撤回过, 三方差分实测差 0.3% (噪声内),
	// 见 docs/performance.md §3.4.9。
	b.Length = n
}

// SetFunctionLength 是 BuiltinMethod 的同语义版本 —— 同样写结构体 Length
// 字段 (T3-5 第二十三批), GetProperty 与 getOwnPropertyDescriptor 都读它,
// 口径天然一致。
func (b *BuiltinMethod) SetFunctionLength(n int) {
	b.DefineOwn("length", PropertyDescriptor{Value: NewInt(int64(n)), Writable: false, Enumerable: false, Configurable: true})
}

// NamePropertyOf 返回函数类值 (Closure / BuiltinFunction / BuiltinMethod) 上
// "name" 自有属性的描述符。ok=false 表示该值不是函数类, 没有 name 自有属性。
//
// 规范里函数的 name 是 { writable:false, enumerable:false, configurable:true }
// 的数据属性 (SetFunctionName / 内建函数定义)。Gox 的 name 值存在结构体字段
// 里 (而非 Object.Properties), 故 getOwnPropertyDescriptor / hasOwnProperty
// 需要这个统一的读取口来"看见"它。
//
// Closure 的 Props 若显式带了 "name" (例如类静态方法 `static name(){}`),
// 以存储值为准 —— 与 Closure.GetProperty 的查找优先级一致。
func NamePropertyOf(v Value) (PropertyDescriptor, bool) {
	fnName := func(name string) PropertyDescriptor {
		return PropertyDescriptor{Value: NewString(name), Writable: false, Enumerable: false, Configurable: true}
	}
	switch f := v.(type) {
	case *Closure:
		if f.Props != nil {
			if val, ok := f.Props["name"]; ok {
				return PropertyDescriptor{Value: val, Writable: false, Enumerable: false, Configurable: true}, true
			}
		}
		if f.Fn != nil {
			return fnName(f.Fn.Name), true
		}
		return fnName(""), true
	case *BuiltinFunction:
		return fnName(f.Name), true
	case *BuiltinMethod:
		return fnName(f.Name), true
	}
	return PropertyDescriptor{}, false
}

// SetFunctionName 实现规范 SetFunctionName(F, name) 的结果落地: 把函数值的
// name 自有属性改成 name (描述符恒为 {writable:false, enumerable:false,
// configurable:true}, 由 NamePropertyOf 统一给出)。
//
// 编译期已知名字的函数直接把名字编进 FunctionMetadata; 计算属性名的方法/
// 访问器/匿名函数值只能在运行期拿到键, 由 OP_SET_FUNCTION_NAME 调本函数。
// Closure 的 name 优先读 Props["name"] (与 NamePropertyOf / GetProperty 的
// 优先级一致), 故写 Props 即可且不会污染共享的 CompiledFunction。
func SetFunctionName(v Value, name string) {
	switch f := v.(type) {
	case *Closure:
		if f.Props == nil {
			f.Props = make(map[string]Value)
		}
		f.Props["name"] = NewString(name)
	case *BuiltinFunction:
		f.Name = name
	case *BuiltinMethod:
		f.Name = name
	}
}

// BuiltinMethod 表示需要 this 绑定的内建方法。
// 用于 Array.prototype.push, String.prototype.toUpperCase 等原型方法。
// this 作为第一个参数传递，实际参数从 args 切片获取。
type BuiltinMethod struct {
	Name string
	Fn   func(this Value, args ...Value) Value
	// ReturnIsValue 为 true 时 Fn 返回的 *Error 是普通返回值而非抛出信号
	// (Function.prototype.call/apply/bind 等转发方法: 目标可以合法返回
	// 一个 Error 对象, 如 Error.call(obj)/Reflect.apply(Error, ...)).
	ReturnIsValue bool
	// Length 是函数的 length 属性值（规范形参个数，不含 rest/默认值之后的）。
	// 零值即 0，与此前行为一致；由各内建安装点按规范设置。
	Length int
	// propKeyOrder 记录 PropDescs 里非结构性自有字符串键的插入顺序 (见
	// *Closure.propKeyOrder 的说明)。
	propKeyOrder []string
	// funcSymStore 是内建方法的 Symbol 键自有属性槽 (嵌入复用)。
	funcSymStore
	// PropDescs 存储 Object.defineProperty 显式定义过的自有属性描述符,
	// 见 OwnPropertyStore。
	PropDescs map[string]PropertyDescriptor
	// FuncPrototype 是函数对象自身的 [[Prototype]]。nil 时回退到全局
	// %Function.prototype%。
	FuncPrototype Value
	// Realm 是该内建方法所属的独立 realm 注册表 (nil 表示主 realm)。
	// 与 BuiltinFunction.Realm 同义：跨 realm 调用时抛出的 TypeError 等
	// 须归属本方法所属 realm。
	Realm *RealmRegistry
}

func (b *BuiltinMethod) Type() ObjectType { return BUILTIN_OBJ }
func (b *BuiltinMethod) Inspect() string {
	return fmt.Sprintf("[Function: %s]", b.Name)
}

func (b *BuiltinMethod) IsTruthy() bool { return true }

func (b *BuiltinMethod) GetProperty(name string) (Value, bool) {
	// 显式定义过的描述符 (Object.defineProperty) 优先。
	if d, ok := b.PropDescs[name]; ok {
		if d.Deleted {
			return funcProtoLookupChain(b, name)
		}
		if acc, isAcc := d.Value.(*Accessor); isAcc {
			if acc.Getter != nil && IsCallable(acc.Getter) {
				return CallFunction(acc.Getter, b), true
			}
			return UndefinedSingleton, true
		}
		if d.Value == nil {
			return UndefinedSingleton, true
		}
		return d.Value, true
	}
	switch name {
	case "name":
		return NewString(b.Name), true
	case "length":
		return NewInt(int64(b.Length)), true
	case "call", "apply", "bind", "toString":
		return funcProtoLookup(b, name)
	}
	if val, ok := funcProtoLookupChain(b, name); ok {
		return val, true
	}
	return nil, false
}

func (b *BuiltinMethod) SetProperty(name string, val Value) {
	// 不可设置
}

// NewBuiltinMethod 创建内建方法的便捷函数
func NewBuiltinMethod(name string, fn func(this Value, args ...Value) Value) *BuiltinMethod {
	return &BuiltinMethod{Name: name, Fn: fn}
}

// ConstructProtoFromNewTarget 实现规范 GetPrototypeFromConstructor
// (sec-getprototypefromconstructor) 的对象分配路径:
//  1. 读 newTarget.prototype (可能触发 getter, 异常经回调桥返回);
//  2. 是对象 → 用它;
//  3. 否则按 GetFunctionRealm(newTarget): 闭包经其 Env 取该 realm 的
//     Object 构造器并读其 prototype; Proxy 解引用到 target 再判定;
//  4. 都拿不到时回落 defaultProto (调用方所在 realm 的缺省原型)。
//
// 返回 (proto, errVal): errVal 非 nil 时必须立即抛出, 不得继续构造。
// 此前闭包构造路径直接 `newObj.Proto = fn.prototype` —— prototype 非对象
// (如设为 null) 时造出 null 原型对象, 且跨 realm newTarget 的缺省原型
// 一律落到当前 realm 的 Object.prototype (realm 相关用例整族失败)。
func ConstructProtoFromNewTarget(nt Value, defaultProto Value) (Value, Value) {
	if nt == nil || nt == UndefinedSingleton || nt == NullSingleton {
		return defaultProto, nil
	}
	pv, found := nt.GetProperty("prototype")
	if ev := TakeThrownValue(); ev != UndefinedSingleton {
		return nil, ev
	}
	if found && IsObjectLike(pv) {
		return pv, nil
	}
	// GetFunctionRealm 回落: Proxy 逐层解引用到 target, 闭包查其词法环境。
	cur := nt
	for depth := 0; depth < 64 && cur != nil; depth++ {
		if p, ok := cur.(*Proxy); ok {
			if p.IsRevoked || p.Target == nil {
				return nil, NewTypeError("Cannot get function realm of a revoked proxy")
			}
			cur = p.Target
			continue
		}
		break
	}
	if c, ok := cur.(*Closure); ok && c.Env != nil {
		if ov, ok := c.Env.Get("Object"); ok && ov != nil {
			op, found2 := ov.GetProperty("prototype")
			if ev := TakeThrownValue(); ev != UndefinedSingleton {
				return nil, ev
			}
			if found2 && IsObjectLike(op) {
				return op, nil
			}
		}
	}
	return defaultProto, nil
}
