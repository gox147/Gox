package compiler

import (
	"fmt"

	"github.com/14752222/Gox/ast"
	"github.com/14752222/Gox/bytecode"
	"github.com/14752222/Gox/object"
)

func (c *Compiler) compileClassDeclaration(node *ast.ClassDeclaration) error {
	if err := c.compileClassBody(node.Name.Value, node.SuperClass, node.Methods, node.Statics, node.Fields, node.Source); err != nil {
		return err
	}
	// 类值在栈顶 → 声明类名并绑定
	className := node.Name.Value
	// 类声明的绑定是**可变**的词法绑定 (规范 CreateMutableBinding), 与 let
	// 同类, 不是 const —— `class C {}; C = 1;` 合法。此前误按 isConst=true
	// 登记 (且局部槽用 OP_STORE_CONST), 在 IsConst 尚无人读取时无害; 一旦
	// 赋值路径开始查 IsConst (OP_STORE_CONST_GUARD), 这个错标就会让
	// `classBinding = 44` 误抛 TypeError (test262 eval-gtbndng-local-bndng-cls)。
	sym, err := c.declareOnce(className, false, false)
	if err != nil {
		return err
	}
	if c.isGlobalScope() && !c.moduleMode {
		nameIdx := c.constants.AddConstant(object.NewString(className))
		c.emitter.Emit(bytecode.OP_DECLARE, nameIdx)
	} else {
		c.emitter.Emit(bytecode.OP_STORE, uint16(sym.Slot))
	}
	return nil
}

// compileClassBody 编译 class 声明/表达式共有的主体部分
// (constructor + prototype + 实例/静态方法 + extends)。
// 返回时类值 (constructor) 在栈顶。
// privateKey 把裸私有名 (#x 形式或已去 # 的裸名) 编成混编码属性键。
// name 容忍带/不带 # 两种形式。

// privateEnvFrame 是一层 class 私有名环境: 本次类求值的运行时键前缀存放在
// 外层帧的隐藏局部槽 slot 中 (由 OP_NEW_PRIVATE_BASE 生成, 每次求值唯一),
// names 是该 class 源码声明的私有裸名集合。编译私有引用时从内向外查找声明
// 它的最近一层 —— 嵌套类因此可以访问外层类的私有名, 内层同名则遮蔽外层。
type privateEnvFrame struct {
	slot  int
	names map[string]bool
}

func barePrivateName(name string) string {
	if len(name) > 0 && name[0] == '#' {
		return name[1:]
	}
	return name
}

// SetEvalPrivateKeys 为直接 eval 编译单元注入调用点可见的私有名 → 运行时键
// 映射 (见 Compiler.evalPrivateKeys)。
func (c *Compiler) SetEvalPrivateKeys(keys map[string]string) {
	if len(keys) == 0 {
		c.evalPrivateKeys = nil
		return
	}
	c.evalPrivateKeys = keys
}

// snapshotPrivateEnvs 把当前编译期可见的词法私有名环境链拍成元数据快照,
// 随 FunctionMetadata 下传, 供 VM 在直接 eval 调用点还原调用者私有环境。
func (c *Compiler) snapshotPrivateEnvs() []bytecode.PrivateEnvDesc {
	if len(c.privateEnvs) == 0 {
		return nil
	}
	out := make([]bytecode.PrivateEnvDesc, 0, len(c.privateEnvs))
	for _, e := range c.privateEnvs {
		names := make([]string, 0, len(e.names))
		for n := range e.names {
			names = append(names, n)
		}
		out = append(out, bytecode.PrivateEnvDesc{Slot: e.slot, Names: names})
	}
	return out
}

// collectPrivateNames 汇总当前 class 源码声明的私有裸名 (实例/静态方法、
// 访问器与字段)。
func collectPrivateNames(methods, statics []*ast.ClassMethod, fields []*ast.ClassField) map[string]bool {
	names := make(map[string]bool)
	for _, m := range methods {
		if m.IsPrivate {
			names[barePrivateName(m.Name)] = true
		}
	}
	for _, m := range statics {
		if m.IsPrivate {
			names[barePrivateName(m.Name)] = true
		}
	}
	for _, f := range fields {
		if f.IsPrivate {
			names[barePrivateName(f.Name)] = true
		}
	}
	return names
}

// privateKey 仅作为旧路径/兜底保留: 生成编译期常量键 (不含每次求值标识)。
func (c *Compiler) privateKey(name string) string {
	n := barePrivateName(name)
	if c.currentPrivatePrefix == "" {
		return "\x00<nowhere>:" + n
	}
	return "\x00" + c.currentPrivatePrefix + ":" + n
}

// emitPrivateKey 把私有键压栈: 运行期前缀 (槽中字符串, 以 ':' 结尾) + 裸名。
func (c *Compiler) emitPrivateKey(name string) error {
	n := barePrivateName(name)
	slot := -1
	for i := len(c.privateEnvs) - 1; i >= 0; i-- {
		if c.privateEnvs[i].names[n] {
			slot = c.privateEnvs[i].slot
			break
		}
	}
	if slot < 0 && len(c.privateEnvs) > 0 {
		// 兜底: 保留旧行为 (内层 class 前缀), 正常声明名都会在上方解析命中。
		slot = c.privateEnvs[len(c.privateEnvs)-1].slot
	}
	if slot >= 0 {
		c.emitter.Emit(bytecode.OP_LOAD, uint16(slot))
		idx := c.constants.AddConstant(object.NewString(n))
		c.emitter.Emit(bytecode.OP_CONST, idx)
		c.emitter.EmitNoOperand(bytecode.OP_ADD)
		return nil
	}
	// 直接 eval 单元: 本编译单元没有外层 class 的私有槽, 改用调用点继承的
	// per-evaluation 运行时键 (与外层类的 brand 完全一致)。
	if len(c.evalPrivateKeys) > 0 {
		if key, ok := c.evalPrivateKeys[n]; ok {
			idx := c.constants.AddConstant(object.NewString(key))
			c.emitter.Emit(bytecode.OP_CONST, idx)
			return nil
		}
	}
	if c.currentPrivatePrefix == "" {
		return fmt.Errorf("compiler: '#%s' is not allowed outside class", n)
	}
	idx := c.constants.AddConstant(object.NewString(c.privateKey(name)))
	c.emitter.Emit(bytecode.OP_CONST, idx)
	return nil
}

func (c *Compiler) compileClassBody(className string, superClass ast.Expression, methods, statics []*ast.ClassMethod, fields []*ast.ClassField, classSrc string) error {
	// 类体恒严格: 类方法 (含**隐式**构造器)、字段初始化器都按 strict 编译。
	// 显式方法走 compileFunctionWithStrict(true,...); 这里整体置 true 是为了
	// 让 compileClassConstructor 的 meta.IsStrict (c.strict) 也拿到 true ——
	// 隐式构造器没有 AST 节点, 只能靠上下文盖章 (设计风险 #8)。
	prevStrict := c.strict
	c.strict = true
	defer func() { c.strict = prevStrict }()

	// 类内部不可变名字绑定 (规范 ClassDefinitionEvaluation 的 classBinding):
	// 类求值期间 (含 extends 表达式 / 方法体 / 构造器 / 字段初始化器 / 静态块)
	// 的类名解析到这个外层帧隐藏槽 (值 = 构造器), 而非外层同名变量。槽在
	// heritage 求值前就位但值为 nil (TDZ): `class x extends x {}` 里读 x 抛
	// ReferenceError (name-binding/in-extends-expression-assigned); 待构造器
	// 造好后再写入类值 (下方 OP_DUP + OP_STORE), 之后方法体读到类自身
	// (scope-name-lex-close 族)。
	classBindSlot := -1
	prevClassBindName, prevClassBindSlot := c.classBindingName, c.classBindingSlot
	if className != "" && className != "<anonymous>" {
		classBindSlot = c.allocHiddenSlot()
		c.classBindingName = className
		c.classBindingSlot = classBindSlot
	}
	defer func() { c.classBindingName, c.classBindingSlot = prevClassBindName, prevClassBindSlot }()

	// 父类名 (super 引用目标)。Identifier 形式直接用其名; 任意表达式形式
	// (如 `extends Temporal.Duration` / `extends mixin(Base)`) 先把表达式
	// 求值到一个**合成局部变量**, 再把该变量名当作 superName —— 这样后续
	// constructor / super() / 静态 super / eval-home 全部沿用同一套
	// emitSuperLoad(名字) 机制, 无需为每种语境另设表达式求值路径。
	superName := ""
	if superClass != nil {
		if ident, ok := superClass.(*ast.Identifier); ok && ident.Value != className {
			superName = ident.Value
		} else {
			c.superClassSeq++
			tmp := fmt.Sprintf("\x00super#%d", c.superClassSeq)
			// 先算父类表达式 (仅在当前位置求值一次, 符合规范 ClassDefinition
			// 对 ClassHeritage 的单次求值语义)。
			if err := c.compileExpression(superClass); err != nil {
				return err
			}
			sym, err := c.declareOnce(tmp, false, false)
			if err != nil {
				return err
			}
			if c.isGlobalScope() && !c.moduleMode {
				c.emitter.EmitNoOperand(bytecode.OP_DUP)
				nameIdx := c.constants.AddConstant(object.NewString(tmp))
				c.emitter.Emit(bytecode.OP_DECLARE, nameIdx)
				c.emitter.EmitNoOperand(bytecode.OP_POP)
			} else {
				c.emitter.Emit(bytecode.OP_STORE, uint16(sym.Slot))
			}
			superName = tmp
		}
	}

	// 私有名前缀: 类名 + 全局序号保证唯一 (同名类/嵌套类互不串槽)。
	// 序号只用于键混编, 不影响任何可观察行为。整块前移——计算属性名里的
	// 私有名 (`[self.#f] = 1`) 在类定义期求值, 需要此时 privateEnvs 已就位。
	c.privateClassSeq++

	prevPrefix := c.currentPrivatePrefix
	c.currentPrivatePrefix = fmt.Sprintf("%s\x01%d", className, c.privateClassSeq)

	// 每次 class 求值生成专属私有键前缀 (运行期唯一 brand), 并存进隐藏局部
	// 槽; 本类声明的私有名解析到该槽。嵌套类私有名解析沿 privateEnvs 栈
	// 向外查找声明帧。
	privNames := collectPrivateNames(methods, statics, fields)
	privSlot := -1
	prevEnvLen := len(c.privateEnvs)
	if len(privNames) > 0 {
		privSlot = c.allocHiddenSlot()
		c.emitter.EmitNoOperand(bytecode.OP_NEW_PRIVATE_BASE)
		c.emitter.Emit(bytecode.OP_STORE, uint16(privSlot))
		c.privateEnvs = append(c.privateEnvs, privateEnvFrame{slot: privSlot, names: privNames})
	}
	defer func() { c.privateEnvs = c.privateEnvs[:prevEnvLen] }()

	// 实例字段计算键预求值 (r85): 规范 ClassDefinitionEvaluation 按
	// ClassElementList 逐个执行 ClassElementEvaluation, FieldDefinition 的
	// ClassElementName (ComputedPropertyName) 在**类定义时**求值并
	// ToPropertyKey, 而非每次构造实例时求值。旧实现把计算键编进构造器,
	// 导致 `class C { [noRef] = fn(); }` / `[obj]` (ToPrimitive 抛错) 在类
	// 定义处不抛异常。这里在外层上下文按定义顺序求值收进隐藏数组, 供构造器
	// 捕获读取 (与静态计算键的 r4hv9u 通道同构)。
	instKeysName := ""
	instKeyCount := 0
	for _, f := range fields {
		if f.ComputedKey != nil {
			instKeyCount++
		}
	}
	if instKeyCount > 0 {
		for _, f := range fields {
			if f.ComputedKey == nil {
				continue
			}
			// 规范 ComputedPropertyName: 求值 GetValue 后做 ToPropertyKey;
			// OP_TO_PROPERTY_KEY 要求栈下有非 null/undefined 基对象, 用临时
			// 空对象垫底并在转换后弹掉 (转换后的字符串/Symbol 键幂等)。
			c.emitter.EmitNoOperand(bytecode.OP_NEW_OBJECT)
			if err := c.compileExpression(f.ComputedKey); err != nil {
				return err
			}
			c.emitter.EmitNoOperand(bytecode.OP_TO_PROPERTY_KEY)
			c.emitter.EmitNoOperand(bytecode.OP_SWAP)
			c.emitter.EmitNoOperand(bytecode.OP_POP)
		}
		c.emitter.Emit(bytecode.OP_NEW_ARRAY, uint16(instKeyCount))
		c.instKeySeq++
		instKeysName = fmt.Sprintf("\x00instkeys#%d", c.instKeySeq)
		sym, err := c.declareOnce(instKeysName, false, false)
		if err != nil {
			return err
		}
		if c.isGlobalScope() && !c.moduleMode {
			c.emitter.EmitNoOperand(bytecode.OP_DUP)
			nameIdx := c.constants.AddConstant(object.NewString(instKeysName))
			c.emitter.Emit(bytecode.OP_DECLARE, nameIdx)
			c.emitter.EmitNoOperand(bytecode.OP_POP)
		} else {
			c.emitter.Emit(bytecode.OP_STORE, uint16(sym.Slot))
		}
	}

	// 找到 constructor (显式或默认)
	var ctor *ast.ClassMethod
	for _, m := range methods {
		if m.IsConstructor {
			ctor = m
			break
		}
	}

	// 私有名前缀: 类名 + 全局序号保证唯一 (同名类/嵌套类互不串槽)。
	// 序号只用于键混编, 不影响任何可观察行为。
	// (c.privateClassSeq++ 已随前缀块前移到计算键预求值之前)

	// 实例语境 home (roiE5Z): constructor / 实例方法 / 字段初始化器的
	// [[HomeObject]] = <className>.prototype。匿名类表达式没有可加载的
	// 类名 (LOAL_GLOBAL 无从解析), 不设 home —— 其中的直接 eval 保持
	// "super.x → SyntaxError" 的现状。
	prevHome := c.evalHome
	if className != "" && className != "<anonymous>" {
		c.evalHome = evalHomeCtx{Name: className, SuperName: superName}
	}
	defer func() { c.evalHome = prevHome }()

	// 编译 constructor
	prevSuper := c.currentSuperClass
	c.currentSuperClass = superName
	prevSH := c.superHome
	c.superHome = superHomeCtx{Kind: superHomeClassInstance, Name: className, SuperName: superName}
	ctorMeta, err := c.compileClassConstructor(fields, ctor, className, superName, instKeysName, privSlot)
	c.superHome = prevSH
	if err == nil {
		// 类构造器的 [[SourceText]] 是整个 class 定义 (显式与隐式构造器一致)。
		ctorMeta.SourceText = classSrc
	}
	if err != nil {
		return err
	}
	c.currentSuperClass = prevSuper
	ctorIdx := c.constants.AddConstant(ctorMeta)
	c.emitter.Emit(bytecode.OP_FUNCTION, ctorIdx) // [ctor]
	// 类内部名字绑定 = 构造器: 先于方法/静态成员编译落槽, 供其体内的类名
	// 解析 (OP_LOAD 该槽) 读到类自身。
	if classBindSlot >= 0 {
		c.emitter.EmitNoOperand(bytecode.OP_DUP)
		c.emitter.Emit(bytecode.OP_STORE, uint16(classBindSlot))
	}

	// 创建 prototype 对象
	c.emitter.EmitNoOperand(bytecode.OP_NEW_OBJECT) // [ctor, proto]

	// 规范 ClassDefinitionEvaluation 步骤 15: 在实例原型上先定义 constructor
	// 自有属性 (不可枚举/可写/可配置), **早于**方法定义 —— 于是显式/computed
	// 名为 "constructor" 的方法定义会随后覆盖它 (computed-property-names/
	// class/method/constructor.js 依赖这一顺序)。OP_SET_CTOR 不动栈
	// ([ctor, proto])。
	c.emitter.EmitNoOperand(bytecode.OP_SET_CTOR)

	// 实例方法挂到 prototype
	for _, m := range methods {
		if m.IsConstructor {
			continue
		}
		if err := c.compileClassMethodToObject(m, className, superName); err != nil {
			return err
		}
	} // [ctor, proto]

	// extends: proto.Proto = SuperClass.prototype, ctor.[[Prototype]] = SuperClass
	if superName != "" {
		// ctor.[[Prototype]] = SuperClass (规范 ClassDefinitionEvaluation 步骤:
		// 派生类构造器自身的 [[Prototype]] 须为父类构造器, 使静态成员与
		// @@species 访问器可继承)。栈: [ctor, proto] → SWAP → [proto, ctor]
		c.emitter.EmitNoOperand(bytecode.OP_SWAP)
		c.emitSuperLoad(superName) // [proto, ctor, Super]
		// OP_SET_PROTO 取下方对象 (ctor) 设其原型 → [proto, ctor]
		c.emitter.EmitNoOperand(bytecode.OP_SET_PROTO)
		c.emitter.EmitNoOperand(bytecode.OP_SWAP) // [ctor, proto]

		// 栈: [ctor, proto] → LOAD_GLOBAL Super → GET_PROP prototype → [ctor, proto, parent]
		c.emitSuperLoad(superName)
		pidx := c.constants.AddConstant(object.NewString("prototype"))
		c.emitter.Emit(bytecode.OP_GET_PROP, pidx)
		// OP_SET_PROTO: 弹出 parent, 设置下方对象 (proto) 的原型 → [ctor, proto]
		c.emitter.EmitNoOperand(bytecode.OP_SET_PROTO)
	}

	// ctor.prototype = proto → [ctor]
	pidx := c.constants.AddConstant(object.NewString("prototype"))
	c.emitter.Emit(bytecode.OP_SET_PROP, pidx)

	// 静态成员: 在类定义求值处、按定义顺序执行 (方法定义与字段初始化器交错,
	// parser 把二者都放进 Statics 且保序)。其中的 `this` 必须是构造器本身、
	// 类名绑定也必须已指向构造器 —— 内联发射做不到 (this 会是外层函数的 this,
	// 而类名要到 class 声明语句末尾才绑定)。故把这些元素编进一个合成函数,
	// 再用 OP_CALL_METHOD 以 ctor 为 this 调用它。
	if len(statics) > 0 {
		// 静态语境 home (roiE5Z): static 方法 / 静态初始化块的 [[HomeObject]]
		// = 构造器本身。静态 super base = 父类构造器 (extends 时), Gox 未链接
		// ctor.__proto__, 故 SuperName 单独随标记带出。
		prevStaticHome := c.evalHome
		if className != "" && className != "<anonymous>" {
			c.evalHome = evalHomeCtx{Name: className, Static: true, SuperName: superName}
		}
		// 静态计算键预求值 (r4hv9u): 静态成员的 ComputedPropertyName 在外层函数
		// 上下文求值 (外层是生成器时 `static get [yield 9](){}` 合法), 而
		// __static_init__ 合成函数是非生成器帧 —— 故在外层按定义顺序求值收进数组
		// 作唯一实参传入, 合成函数内按序取用。
		passStaticKeys := false
		for _, m := range statics {
			if m.ComputedKey != nil {
				passStaticKeys = true
				break
			}
		}
		initMeta, err := c.compileStaticInitFn(className, superName, statics, passStaticKeys)
		c.evalHome = prevStaticHome
		if err != nil {
			return err
		}
		initIdx := c.constants.AddConstant(initMeta)
		// 栈: [ctor] → DUP → [ctor, ctor] → FUNCTION → [ctor, ctor, fn]
		//   → SWAP → [ctor, fn, ctor] → CALL_METHOD(0) → [ctor, result] → POP → [ctor]
		c.emitter.EmitNoOperand(bytecode.OP_DUP)
		c.emitter.Emit(bytecode.OP_FUNCTION, initIdx)
		c.emitter.EmitNoOperand(bytecode.OP_SWAP)
		if passStaticKeys {
			// [ctor, fn, ctor] → key1..keyN → NEW_ARRAY N → [ctor, fn, ctor, keys]
			// → CALL_METHOD(1) → [ctor, result]
			keyCount := 0
			for _, m := range statics {
				if m.ComputedKey == nil {
					continue
				}
				if err := c.compileExpression(m.ComputedKey); err != nil {
					return err
				}
				keyCount++
			}
			c.emitter.Emit(bytecode.OP_NEW_ARRAY, uint16(keyCount))
			c.emitter.Emit(bytecode.OP_CALL_METHOD, 1)
		} else {
			c.emitter.Emit(bytecode.OP_CALL_METHOD, 0)
		}
		c.emitter.EmitNoOperand(bytecode.OP_POP)
	}
	c.currentPrivatePrefix = prevPrefix
	return nil
}

// compileStaticInitFn 把类的静态元素 (静态方法 + 静态字段) 编成一个合成函数。
// 调用者以构造器为 this 调用它, 于是函数内 OP_THIS 即构造器; 函数作用域内
// 额外把类名绑定到一个局部槽 (= this), 满足 `static b = C.a + 1` 这类
// 「静态初始化器里引用类名」的规范语义。返回时类名的槽位由 VM 在入口按
// 下面的 STORE 序列写入。
//
// passStaticKeys: 调用方已在外层作用域按定义顺序求值全部静态 ComputedPropertyName
// 并收进数组作唯一实参 (r4hv9u)。此时合成函数多一个 __static_keys__ 形参槽
// (slot 0), 静态计算键一律从该数组按序取 (见 emitStaticKey), 不在本函数内
// 编译 ——本函数是非生成器帧, yield 等外层上下文构造在此无法执行。

func (c *Compiler) compileStaticInitFn(className, superName string, statics []*ast.ClassMethod, passStaticKeys bool) (*bytecode.FunctionMetadata, error) {
	prevScope := c.scope
	baseSlot := prevScope.NumLocals()
	fnScope := NewFunctionScope(prevScope)
	c.scope = fnScope

	// __static_keys__ 形参槽 (r4hv9u): 预求值的静态计算键数组, 必须是 slot 0
	// (VM 按 baseSlot+i 放置实参)。无静态计算键时不声明, 合成函数签名不变。
	keysSlot := -1
	if passStaticKeys {
		sym := fnScope.Define("__static_keys__", false)
		sym.Declared = true
		keysSlot = sym.Slot
	}
	prevKeysSlot := c.staticKeysSlot
	prevKeysUsed := c.staticKeysUsed
	c.staticKeysSlot = keysSlot
	c.staticKeysUsed = 0
	defer func() {
		c.staticKeysSlot = prevKeysSlot
		c.staticKeysUsed = prevKeysUsed
	}()

	// arguments 槽位 (静态初始化器内引用 arguments 是 parser 层早错, 但函数帧
	// 需要一个槽; 与 compileFunctionSelf 同口径)。
	argSym := fnScope.Define("__arguments__", false)
	argSym.Declared = true
	argumentsSlot := argSym.Slot
	prevArgumentsSlot := c.currentArgumentsSlot
	c.currentArgumentsSlot = argumentsSlot

	// 类名绑定: 局部槽指向构造器 (类体求值期间 ClassNameBinding 已初始化)。
	nameSlot := -1
	if className != "" && className != "<anonymous>" {
		sym := fnScope.Define(className, false)
		sym.Declared = true
		nameSlot = sym.Slot
	}

	prevEmitter := c.emitter
	c.emitter = NewEmitter()
	prevSrcPositions := c.srcPositions
	c.srcPositions = nil
	prevControlStack := c.controlStack
	c.controlStack = nil
	prevPendingLabel := c.pendingLabel
	c.pendingLabel = ""
	prevTryScopes := c.tryScopes
	c.tryScopes = nil
	prevFinallyRetSlot := c.finallyRetSlot
	c.finallyRetSlot = -1
	defer func() {
		c.tryScopes = prevTryScopes
		c.finallyRetSlot = prevFinallyRetSlot
	}()

	// 类名槽 = this (构造器)。
	if nameSlot >= 0 {
		c.emitter.EmitNoOperand(bytecode.OP_THIS)
		c.emitter.Emit(bytecode.OP_STORE, uint16(nameSlot))
	}
	// 类对象 = this, 压在栈底供各元素写入 (compileStaticElements 假定它在栈顶)。
	c.emitter.EmitNoOperand(bytecode.OP_THIS)
	prevSH := c.superHome
	c.superHome = superHomeCtx{Kind: superHomeClassStatic, Name: className, SuperName: superName}
	if err := c.compileStaticElements(superName, statics); err != nil {
		c.superHome = prevSH
		return nil, err
	}
	c.superHome = prevSH
	c.emitter.EmitNoOperand(bytecode.OP_RETURN_VOID)

	fnIns := c.emitter.Bytes()
	fnSrcPositions := c.srcPositions
	c.srcPositions = prevSrcPositions
	c.emitter = prevEmitter
	c.scope = prevScope
	c.currentArgumentsSlot = prevArgumentsSlot
	c.controlStack = prevControlStack
	c.pendingLabel = prevPendingLabel
	c.tryScopes = prevTryScopes
	c.finallyRetSlot = prevFinallyRetSlot

	var initParams []bytecode.ParameterSpec
	numParams := 0
	if passStaticKeys {
		initParams = []bytecode.ParameterSpec{{Name: "__static_keys__"}}
		numParams = 1
	}
	meta := bytecode.NewFunctionMetadata("__static_init__", fnIns, fnScope.NumLocals(), numParams, initParams, false)
	meta.BaseSlot = baseSlot
	meta.CapturePrefixLen = computeCapturePrefixLen(fnIns, baseSlot, c.constants)
	meta.ArgumentsSlot = argumentsSlot
	meta.SkipArguments = !argumentsObserved(fnIns, argumentsSlot, c.constants)
	meta.IsStrict = true
	meta.Positions = toSrcPosList(fnSrcPositions)
	meta.PrivateEnvs = c.snapshotPrivateEnvs()
	return meta, nil
}

// emitStaticKey 发射「静态成员计算键的取值」: 把 __static_keys__ 数组的第
// staticKeysUsed 个元素压栈 (与 compileClassBody 预求值的顺序一致), 消费计数 +1。
// staticKeysSlot < 0 (无预求值通道) 时退化为原地编译表达式 ——正常路径不会
// 走到 (compileClassBody 只在存在静态计算键时才传数组)。

func (c *Compiler) emitStaticKey(key ast.Expression) error {
	if c.staticKeysSlot < 0 {
		return c.compileExpression(key)
	}
	c.emitter.Emit(bytecode.OP_LOAD, uint16(c.staticKeysSlot))
	idx := c.constants.AddConstant(object.NewInt(int64(c.staticKeysUsed)))
	c.emitter.Emit(bytecode.OP_CONST, idx)
	c.emitter.EmitNoOperand(bytecode.OP_GET_INDEX)
	c.staticKeysUsed++
	return nil
}

// compileStaticElements 发射静态方法/字段的挂载序列。
// 前提: 类对象 (构造器) 已在栈顶; 本函数保持其正好一份留在栈顶。
// 静态字段初始化器按定义顺序求值, this 即该构造器。

func (c *Compiler) compileStaticElements(superName string, statics []*ast.ClassMethod) error {
	prevSuper := c.currentSuperClass
	c.currentSuperClass = superName
	defer func() { c.currentSuperClass = prevSuper }()

	for _, m := range statics {
		// 静态初始化块 static { ... }: 与静态字段同层, 按定义顺序执行。
		// 规范 ClassStaticBlock 是一个 OrdinaryFunctionCreate, 有自己的作用域
		// (var 不泄漏) 且 this = 构造器本身 ⇒ 编成独立合成函数, 再以当前
		// 类对象为 this 调用 (与 compileClassBody 调用 __static_init__ 同一手法)。
		// 栈: [obj] → DUP → [obj, obj] → FUNCTION → [obj, obj, fn]
		//   → SWAP → [obj, fn, obj] → CALL_METHOD(0) → [obj, result] → POP → [obj]
		if m.IsStaticBlock {
			meta, err := c.compileFunctionWithStrict(true, "", nil, m.Body, false, false, false)
			if err != nil {
				return err
			}
			midx := c.constants.AddConstant(meta)
			c.emitter.EmitNoOperand(bytecode.OP_DUP)
			c.emitter.Emit(bytecode.OP_FUNCTION, midx)
			c.emitter.EmitNoOperand(bytecode.OP_SWAP)
			c.emitter.Emit(bytecode.OP_CALL_METHOD, 0)
			c.emitter.EmitNoOperand(bytecode.OP_POP)
			continue
		}
		// 静态字段 (static f = expr / static #x = expr): 解析器把它放进
		// Statics 且 Body 为 nil。
		// 栈: [obj] → DUP → [obj, obj] → 值 → 键 → SET_* → [obj]
		if m.Body == nil {
			if m.IsPrivate {
				// 静态私有字段: [obj] → DUP → 值 → key → PrivateFieldAdd → [obj]
				c.emitter.EmitNoOperand(bytecode.OP_DUP)
				if m.FieldValue != nil {
					if err := c.compileFieldInitValue(m.FieldValue); err != nil {
						return err
					}
				} else {
					c.emitter.EmitNoOperand(bytecode.OP_UNDEFINED)
				}
				if err := c.emitPrivateKey(m.Name); err != nil {
					return err
				}
				c.emitter.EmitNoOperand(bytecode.OP_DEFINE_PRIVATE_FIELD)
				continue
			}
			if m.ComputedKey != nil {
				// 计算键静态字段: static [expr] = value
				c.emitter.EmitNoOperand(bytecode.OP_DUP)
				if m.FieldValue != nil {
					if err := c.compileFieldInitValue(m.FieldValue); err != nil {
						return err
					}
				} else {
					c.emitter.EmitNoOperand(bytecode.OP_UNDEFINED)
				}
				if err := c.emitStaticKey(m.ComputedKey); err != nil {
					return err
				}
				c.emitter.EmitNoOperand(bytecode.OP_SWAP)
				c.emitter.EmitNoOperand(bytecode.OP_SET_INDEX)
				c.emitter.EmitNoOperand(bytecode.OP_POP)
				continue
			}
			// 命名静态字段: static f = value / 裸 static f
			c.emitter.EmitNoOperand(bytecode.OP_DUP) // [obj, obj]
			if m.FieldValue != nil {
				if err := c.compileFieldInitValue(m.FieldValue); err != nil {
					return err
				}
			} else {
				c.emitter.EmitNoOperand(bytecode.OP_UNDEFINED)
			}
			keyIdx := c.constants.AddConstant(object.NewString(m.Name))
			c.emitter.Emit(bytecode.OP_SET_PROP, keyIdx) // [obj]
			continue
		}
		// 静态**私有**方法/访问器: 必须走混编码键 (与实例私有方法同键空间),
		// 否则会被写成名为 "#m" 的公有属性 —— 既让 this.#m 解析不到 (rWVt9D),
		// 又把私有成员泄漏给类外常规访问。
		if m.IsPrivate {
			// class 静态方法是"方法定义": 无 [[Construct]] / 无 prototype。
			c.methodFnDepth++
			meta, err := c.compileFunctionWithStrict(true, m.Name, m.Parameters, m.Body, false, m.IsGenerator, m.IsAsync)
			c.methodFnDepth--
			if err == nil {
				meta.SourceText = m.Source
			}
			if err != nil {
				return err
			}
			midx := c.constants.AddConstant(meta)
			c.emitter.Emit(bytecode.OP_FUNCTION, midx) // [obj, fn]
			if err := c.emitPrivateKey(m.Name); err != nil {
				return err
			}
			switch {
			case m.IsGetter:
				c.emitter.EmitNoOperand(bytecode.OP_SET_GETTER_DYN_NE)
			case m.IsSetter:
				c.emitter.EmitNoOperand(bytecode.OP_SET_SETTER_DYN_NE)
			default:
				c.emitter.EmitNoOperand(bytecode.OP_SET_METHOD_DYN)
			}
			continue
		}
		// 编译静态方法函数
		// class 静态方法是"方法定义": 无 [[Construct]] / 无 prototype。
		fnName := m.Name
		if m.IsGetter {
			fnName = "get " + m.Name
		} else if m.IsSetter {
			fnName = "set " + m.Name
		}
		c.methodFnDepth++
		meta, err := c.compileFunctionWithStrict(true, fnName, m.Parameters, m.Body, false, m.IsGenerator, m.IsAsync)
		c.methodFnDepth--
		if err != nil {
			return err
		}
		meta.SourceText = m.Source
		midx := c.constants.AddConstant(meta)
		c.emitter.Emit(bytecode.OP_FUNCTION, midx) // [obj, fn]
		if m.ComputedKey != nil {
			// 动态键静态方法: [obj, fn] → key → [obj, fn, key] → DYN 定义指令
			if err := c.emitStaticKey(m.ComputedKey); err != nil {
				return err
			}
			c.emitter.EmitNoOperand(bytecode.OP_SWAP)
			namePrefix := uint16(0)
			if m.IsGetter {
				namePrefix = 1
			} else if m.IsSetter {
				namePrefix = 2
			}
			c.emitter.Emit(bytecode.OP_SET_FUNCTION_NAME, namePrefix)
			c.emitter.EmitNoOperand(bytecode.OP_SWAP)
			switch {
			case m.IsGetter:
				c.emitter.EmitNoOperand(bytecode.OP_SET_GETTER_DYN_NE)
			case m.IsSetter:
				c.emitter.EmitNoOperand(bytecode.OP_SET_SETTER_DYN_NE)
			default:
				c.emitter.EmitNoOperand(bytecode.OP_SET_METHOD_DYN)
			}
			continue
		}
		keyIdx := c.constants.AddConstant(object.NewString(m.Name))
		switch {
		case m.IsGetter:
			c.emitter.Emit(bytecode.OP_SET_GETTER_NE, keyIdx) // [obj]
		case m.IsSetter:
			c.emitter.Emit(bytecode.OP_SET_SETTER_NE, keyIdx) // [obj]
		default:
			c.emitter.Emit(bytecode.OP_SET_METHOD, keyIdx) // [obj]
		}
	}
	return nil
}

// compileClassExpression 编译 class 表达式。
// 与声明的差别: 类名不进作用域 (匿名类 Name 为 nil), 类值直接
// 作为表达式结果留在栈顶。

func (c *Compiler) compileClassExpression(node *ast.ClassExpression) error {
	return c.compileClassExpressionNamed(node, "")
}

// compileClassExpressionNamed 编译类表达式; 匿名类在 NamedEvaluation 语境下
// 用 nameHint 作为类名 (会体现在构造函数闭包的 name 上)。

func (c *Compiler) compileClassExpressionNamed(node *ast.ClassExpression, nameHint string) error {
	className := nameHint
	if node.Name != nil {
		className = node.Name.Value
	}
	if className == "" {
		className = "<anonymous>"
	}
	return c.compileClassBody(className, node.SuperClass, node.Methods, node.Statics, node.Fields, node.Source)
}

// compileFieldInitValue 在「类字段初始化器」上下文中编译字段值表达式:
// 编译期间置 inClassFieldInit, 使其中的直接 eval 调用发射 OP_EVAL_MARK。
// 用 defer 保证任何返回路径都恢复, 避免标志泄漏到后续兄弟字段/方法。

func (c *Compiler) compileFieldInitValue(v ast.Expression) error {
	prev := c.inClassFieldInit
	c.inClassFieldInit = true
	defer func() { c.inClassFieldInit = prev }()
	return c.compileExpression(v)
}

// compileClassConstructor 编译 class 的 constructor 函数。
// 若无显式 constructor 则生成默认构造。
// 实例字段赋值指令插入 constructor 开头。

func (c *Compiler) compileClassConstructor(fields []*ast.ClassField, ctor *ast.ClassMethod, className, superName, instKeysName string, classPrivSlot int) (*bytecode.FunctionMetadata, error) {
	prevDerivedPrivSlot := c.derivedCtorPrivateSlot
	c.derivedCtorPrivateSlot = classPrivSlot
	defer func() { c.derivedCtorPrivateSlot = prevDerivedPrivSlot }()
	prevInstKeysName, prevInstKeysUsed := c.instKeysName, c.instKeysUsed
	c.instKeysName, c.instKeysUsed = instKeysName, 0
	defer func() {
		c.instKeysName, c.instKeysUsed = prevInstKeysName, prevInstKeysUsed
	}()
	prevScope := c.scope
	baseSlot := prevScope.NumLocals()
	fnScope := NewFunctionScope(prevScope)
	c.scope = fnScope

	paramSpecs := []bytecode.ParameterSpec{}
	paramSlots := []int{}
	if ctor != nil {
		for i, param := range ctor.Parameters {
			if param.Pattern != nil {
				// 解构模式参数: 隐藏槽存原始实参, 函数入口处解构到各绑定
				// (与 compileFunctionSelf 同口径; 默认值/解构由 compileParamBinding 生成)。
				name := fmt.Sprintf("__param_%d", i)
				paramSpecs = append(paramSpecs, bytecode.ParameterSpec{Name: name, HasDefault: param.Default != nil, IsRest: param.Rest})
				sym := fnScope.Define(name, false)
				paramSlots = append(paramSlots, sym.Slot)
				continue
			}
			paramSpecs = append(paramSpecs, bytecode.ParameterSpec{Name: param.Name, HasDefault: param.Default != nil, IsRest: param.Rest})
			sym := fnScope.Define(param.Name, false)
			sym.Declared = true  // 参数是真实声明: 函数体内 let 同名 → SyntaxError
			sym.IsVarLike = true // 参数即 var 绑定: 函数体内 var 同名复用此绑定
			paramSlots = append(paramSlots, sym.Slot)
		}
	}

	// 预留 arguments 槽位
	argSym := fnScope.Define("__arguments__", false)
	argSym.Declared = true
	argumentsSlot := argSym.Slot
	prevArgumentsSlot := c.currentArgumentsSlot
	c.currentArgumentsSlot = argumentsSlot

	// 编译函数体
	prevEmitter := c.emitter
	c.emitter = NewEmitter()
	// 函数体的 srcPositions 是独立 offset 空间 (独立 emitter), 切换到新表;
	// 编译完存进 FunctionMetadata.Positions, 与外层表互不污染 (T05)。
	prevSrcPositions := c.srcPositions
	c.srcPositions = nil
	prevControlStack := c.controlStack
	c.controlStack = nil
	prevPendingLabel := c.pendingLabel
	c.pendingLabel = ""
	prevTryScopes := c.tryScopes
	c.tryScopes = nil
	prevFinallyRetSlot := c.finallyRetSlot
	c.finallyRetSlot = -1
	// using 释放作用域同样不跨函数边界: 内层函数体里出现的 using 只属于它自己。
	prevDisposeResources := c.disposeResources
	c.disposeResources = nil
	// defer: 保证错误早退路径也恢复, 否则 compileTryStatement 的 [:len-1] 会 panic (rCzckg 回归)。
	defer func() {
		c.tryScopes = prevTryScopes
		c.finallyRetSlot = prevFinallyRetSlot
		c.disposeResources = prevDisposeResources
	}()

	// 参数默认值 + 解构模式绑定: 必须先于字段初始化与构造体执行
	// (规范: 参数在函数体运行前绑定)。ctor == nil 时无参数, 自然跳过。
	var ctorDeclaredParams []*ast.Parameter
	if ctor != nil {
		ctorDeclaredParams = ctor.Parameters
	}
	if err := c.compileParamBinding(ctorDeclaredParams, paramSlots); err != nil {
		return nil, err
	}

	// 隐式 constructor + 有父类: 语义等价于 constructor(...args){ super(...args) }。
	// 必须先转发父构造 (父类实例字段 + 父构造体) 再跑本类字段初始化 —— 顺序与规范
	// 一致 (父字段先于子字段)。旧实现隐式构造是空体, 父类实例字段从不初始化
	// (静默全 undefined) —— 即 rCzckg。
	if ctor == nil && superName != "" {
		// [fn] → [fn, this] → [fn, this, arguments] → CALL_METHOD_SPREAD
		c.emitSuperLoad(superName)
		c.emitter.EmitNoOperand(bytecode.OP_THIS)
		c.emitter.Emit(bytecode.OP_LOAD, uint16(argumentsSlot))
		// 隐式构造也是 super(...): new.target 沿链传给父构造器。
		c.emitter.EmitNoOperand(bytecode.OP_NEW_TARGET_MARK)
		c.emitter.EmitNoOperand(bytecode.OP_CALL_METHOD_SPREAD)
		// super() 的返回值 (父构造结果) 丢弃: 隐式构造体里没有表达式语句层。
		c.emitter.EmitNoOperand(bytecode.OP_POP)
		// 隐式派生构造器没有构造体可挂 super() 调用点, 字段在这里就地初始化
		// (super() 返回后 this 已绑定; 与显式构造器的 super() 调用点后发射等价)。
		if err := c.emitInstanceFieldInits(fields, classPrivSlot); err != nil {
			return nil, err
		}
	}

	// 实例字段初始化:
	//   - 基类 (无 extends): 构造器入口即初始化 (规范: 无 super 时字段在
	//     进入构造体前依次定义)。
	//   - 派生类: 必须等 super() 返回、this 绑定成立之后才能初始化 ——
	//     字段定义的目标对象是 super() 产出的对象, 不是构造器入口那个占位
	//     this。super() 返回对象 (return override / 内建基类) 时两回事,
	//     故把字段发射移到 super() 调用点之后 (见 compileCallExpression)。
	//     重复 super() 由 VM 抛 ReferenceError, 字段也只初始化一次。
	if superName == "" {
		if err := c.emitInstanceFieldInits(fields, classPrivSlot); err != nil {
			return nil, err
		}
	} else {
		prevDerivedFields := c.derivedCtorFields
		c.derivedCtorFields = fields
		defer func() { c.derivedCtorFields = prevDerivedFields }()
	}

	// constructor 体
	// 防御: ctor 理论上恒有 Body (parseClassMember 只在 '(' 形状下置
	// IsConstructor), 但历史上有字段名 constructor 混进来的形状
	// (IsConstructor=true + Body=nil, 2026-10-05 修于 parser 层);
	// 这里 nil 检查保证再出现时是编译错而不是进程 panic。
	if ctor != nil && ctor.Body != nil {
		if err := c.compileStatements(ctor.Body.Statements); err != nil {
			return nil, err
		}
	}
	c.emitter.EmitNoOperand(bytecode.OP_RETURN_VOID)

	fnIns := c.emitter.Bytes()
	fnSrcPositions := c.srcPositions
	c.srcPositions = prevSrcPositions
	c.emitter = prevEmitter
	c.scope = prevScope
	c.currentArgumentsSlot = prevArgumentsSlot
	c.controlStack = prevControlStack
	c.pendingLabel = prevPendingLabel
	c.tryScopes = prevTryScopes
	c.finallyRetSlot = prevFinallyRetSlot

	// 类构造函数 (类值本身) 的 name 应为**类名** (规范 ClassDefinitionEvaluation
	// 步骤 SetFunctionName(F, className)); 匿名类先留空, 由 NamedEvaluation
	// 语境补名。此前硬编码 "constructor" 会让 `class X{}.name` 错误地是
	// "constructor"。
	ctorName := className
	if ctorName == "<anonymous>" {
		ctorName = ""
	}
	meta := bytecode.NewFunctionMetadata(ctorName, fnIns, fnScope.NumLocals(), len(paramSpecs), paramSpecs, false)
	meta.BaseSlot = baseSlot
	meta.CapturePrefixLen = computeCapturePrefixLen(fnIns, baseSlot, c.constants)
	meta.ArgumentsSlot = argumentsSlot
	meta.SkipArguments = !argumentsObserved(fnIns, argumentsSlot, c.constants)
	meta.HasNonSimpleParams = ctor != nil && hasNonSimpleParams(ctor.Parameters)
	meta.IsStrict = c.strict
	// 带 extends 的类构造器是派生构造器: super() 前 this 处于 TDZ, 正常返回
	// 前必须调用过 super(), 否则抛 ReferenceError (由 VM 构造返回路径校验)。
	meta.IsDerivedConstructor = superName != ""
	meta.Positions = toSrcPosList(fnSrcPositions)
	meta.PrivateEnvs = c.snapshotPrivateEnvs()
	return meta, nil
}

// compileParamBinding 在函数入口生成参数默认值与解构模式绑定序列。
// 调用前提: 函数帧已建立, VM 已按 ParameterSpec 把实参放进 paramSlots 对应槽位
// (rest 参数已收集成数组)。普通函数与 class constructor 共用此逻辑。
//
//   - 默认值: 仅当槽内值**恰为 undefined** 时用默认表达式替换 (规范 9.2.10:
//     null 不触发默认, 会原样进入解构并触发 RequireObjectCoercible)。
//   - 解构模式: LOAD 隐藏槽 → 解构到各绑定 (默认值已在此之前填入隐藏槽)。

func (c *Compiler) compileClassMethodToObject(m *ast.ClassMethod, className, superName string) error {
	prevSuper := c.currentSuperClass
	c.currentSuperClass = superName
	prevSH := c.superHome
	c.superHome = superHomeCtx{Kind: superHomeClassInstance, Name: className, SuperName: superName}
	// class 方法是"方法定义": 无 [[Construct]] / 无 prototype (构造函数走
	// compileClassConstructor, 不经此路径, 保留 prototype)。
	// 访问器 name 按规范带 get/set 前缀 (10.2.9 SetFunctionName)。
	fnName := m.Name
	if !m.IsPrivate {
		if m.IsGetter {
			fnName = "get " + m.Name
		} else if m.IsSetter {
			fnName = "set " + m.Name
		}
	}
	c.methodFnDepth++
	meta, err := c.compileFunctionWithStrict(true, fnName, m.Parameters, m.Body, false, m.IsGenerator, m.IsAsync)
	c.methodFnDepth--
	c.superHome = prevSH
	c.currentSuperClass = prevSuper
	if err != nil {
		return err
	}
	meta.SourceText = m.Source
	// 计算键方法 (含 getter/setter) 一律走 *_DYN 变体: 弹 fn 与 key、留 obj,
	// 不需要为写入"消耗副本"而 DUP —— 那是旧 SET_INDEX 路径 (弹三元组) 的
	// 包袱。类方法在此顺带拿到正确的不可枚举描述符。
	midx := c.constants.AddConstant(meta)
	c.emitter.Emit(bytecode.OP_FUNCTION, midx)
	if m.IsPrivate {
		if err := c.emitPrivateKey(m.Name); err != nil {
			return err
		}
		switch {
		case m.IsGetter:
			c.emitter.EmitNoOperand(bytecode.OP_SET_GETTER_DYN_NE)
		case m.IsSetter:
			c.emitter.EmitNoOperand(bytecode.OP_SET_SETTER_DYN_NE)
		default:
			c.emitter.EmitNoOperand(bytecode.OP_SET_METHOD_DYN)
		}
		return nil
	}
	if m.ComputedKey != nil {
		// 动态键: 栈 [obj(, obj), fn] → key → [obj, (obj,) fn, key]
		// → *_DYN 弹 fn 与 key、留 obj (键在栈顶, 与 SET_*_DYN 同序)。
		if err := c.compileExpression(m.ComputedKey); err != nil {
			return err
		}
		// 计算键方法/访问器运行期按实际键命名 (SetFunctionName):
		// [fn, key] → SWAP → [key, fn] → 命名 → SWAP → [fn, key]。
		c.emitter.EmitNoOperand(bytecode.OP_SWAP)
		namePrefix := uint16(0)
		if m.IsGetter {
			namePrefix = 1
		} else if m.IsSetter {
			namePrefix = 2
		}
		c.emitter.Emit(bytecode.OP_SET_FUNCTION_NAME, namePrefix)
		c.emitter.EmitNoOperand(bytecode.OP_SWAP)
		switch {
		case m.IsGetter:
			c.emitter.EmitNoOperand(bytecode.OP_SET_GETTER_DYN_NE)
		case m.IsSetter:
			c.emitter.EmitNoOperand(bytecode.OP_SET_SETTER_DYN_NE)
		default:
			c.emitter.EmitNoOperand(bytecode.OP_SET_METHOD_DYN)
		}
		return nil
	}
	propKey := m.Name
	if m.IsPrivate {
		propKey = c.privateKey(m.Name)
	}
	keyIdx := c.constants.AddConstant(object.NewString(propKey))
	// 类方法/访问器: 描述符 enumerable:false (SET_METHOD / SET_*_NE), 与对象
	// 字面量方法 (SET_PROP, enumerable:true) 相对 —— 规范 MakeMethod 用
	// DefineProperty 而非赋值。
	if m.IsGetter {
		c.emitter.Emit(bytecode.OP_SET_GETTER_NE, keyIdx)
	} else if m.IsSetter {
		c.emitter.Emit(bytecode.OP_SET_SETTER_NE, keyIdx)
	} else {
		c.emitter.Emit(bytecode.OP_SET_METHOD, keyIdx)
	}
	return nil
}

// emitInstanceKey 发射「实例字段计算键的取值」: 优先从外层预求值数组
// (compileClassBody 存入 `\x00instkeys#N`) 按定义顺序取第 instKeysUsed 项,
// 保证 ComputedPropertyName 在类定义期求值; 无预求值通道时退化为原地编译。
func (c *Compiler) emitInstanceKey(key ast.Expression) error {
	if c.instKeysName == "" {
		return c.compileExpression(key)
	}
	sym := c.scope.Resolve(c.instKeysName)
	if sym == nil {
		return c.compileExpression(key)
	}
	c.emitLoad(sym)
	idx := c.constants.AddConstant(object.NewInt(int64(c.instKeysUsed)))
	c.emitter.Emit(bytecode.OP_CONST, idx)
	c.emitter.EmitNoOperand(bytecode.OP_GET_INDEX)
	c.instKeysUsed++
	return nil
}

// emitInstanceFieldInits 发射实例字段初始化序列 (this.field = value /
// this[#x] = value / computed key), 栈上不留值 (每个字段自取 OP_THIS、
// 自弹操作数)。基类构造器入口与派生类 super() 返回后共用此序列。
func (c *Compiler) emitInstanceFieldInits(fields []*ast.ClassField, classPrivSlot int) error {
	// 规范 SuperCall step 10 / InitializeInstanceElements: 实例私有方法与
	// 访问器只在 super() 返回后才安装到实例 (基类则在构造体开始前)。Gox 把
	// 私有方法/访问器挂在原型上, 这里在实例上落一枚 "\x00privN:\x01brand"
	// 隐藏标记表示"本类私有方法/访问器已安装"; 标记落盘前, vm.privateBrandOK
	// 对原型链上的私有描述符一律判 brand 不匹配, 于是 super() 返回前的
	// this.#m / this.#getter 按规范抛 TypeError
	// (prod-private-{method,getter,setter}-before-super-return-* 族)。
	// classPrivSlot 仅指向**本类**的私有前缀槽 (-1 = 本类无私有成员): 嵌套类
	// 不得复用外层类的槽, 否则 Outer 构造与 Inner 的 super() 会重复写同一
	// brand 键 (privatefieldget-* 族)。该键以 NUL 开头, 与私有字段一样被
	// 常规枚举 API 过滤。
	if classPrivSlot >= 0 {
		slot := classPrivSlot
		brandIdx := c.constants.AddConstant(object.NewString("\x01brand"))
		c.emitter.EmitNoOperand(bytecode.OP_THIS)
		c.emitter.Emit(bytecode.OP_LOAD, uint16(slot))
		c.emitter.Emit(bytecode.OP_CONST, brandIdx)
		c.emitter.EmitNoOperand(bytecode.OP_ADD)
		c.emitter.EmitNoOperand(bytecode.OP_TRUE)
		c.emitter.EmitNoOperand(bytecode.OP_SWAP)
		c.emitter.EmitNoOperand(bytecode.OP_DEFINE_PRIVATE_FIELD)
	}
	for _, field := range fields {
		c.emitter.EmitNoOperand(bytecode.OP_THIS)
		if field.IsPrivate {
			// 私有字段: this[#name] = value —— 键是混编码字符串常量
			// (\x00<prefix>:<name>), 外部任何常规访问都摸不到。
			if field.Value != nil {
				if err := c.compileFieldInitValue(field.Value); err != nil {
					return err
				}
			} else {
				c.emitter.EmitNoOperand(bytecode.OP_UNDEFINED)
			}
			if err := c.emitPrivateKey(field.Name); err != nil {
				return err
			}
			// [this, val, key] → PrivateFieldAdd (弹三者; 已有同键/不可扩展抛 TypeError)
			c.emitter.EmitNoOperand(bytecode.OP_DEFINE_PRIVATE_FIELD)
			continue
		}
		if field.ComputedKey != nil {
			// 动态键字段: SET_INDEX 弹 [obj, key, val] 三元组, 需先 DUP this
			// 让写入消耗副本、原 this 留在栈底 (constructor 栈约定)。
			// [this] → DUP → [this, this] → val → key → SWAP → [this, this, key, val]
			// → SET_INDEX(弹3压1) → [this, val] → POP → [this]
			c.emitter.EmitNoOperand(bytecode.OP_DUP)
			if field.Value != nil {
				if err := c.compileFieldInitValue(field.Value); err != nil {
					return err
				}
			} else {
				c.emitter.EmitNoOperand(bytecode.OP_UNDEFINED)
			}
			if err := c.emitInstanceKey(field.ComputedKey); err != nil {
				return err
			}
			c.emitter.EmitNoOperand(bytecode.OP_SWAP)
			c.emitter.EmitNoOperand(bytecode.OP_SET_INDEX)
			c.emitter.EmitNoOperand(bytecode.OP_POP)
			continue
		}
		if field.Value != nil {
			if err := c.compileFieldInitValue(field.Value); err != nil {
				return err
			}
		} else {
			c.emitter.EmitNoOperand(bytecode.OP_UNDEFINED)
		}
		keyIdx := c.constants.AddConstant(object.NewString(field.Name))
		c.emitter.Emit(bytecode.OP_SET_PROP, keyIdx)
	}
	return nil
}
