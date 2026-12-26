// Package compiler 将 AST 编译为字节码。
//
// 编译流程: AST → [Compiler] → Bytecode(Instructions + ConstantPool)
//
// 符号表管理变量作用域: 每个作用域是一个 SymbolScope，
// 包含 name → Symbol(slot, isConst) 映射。
// 新作用域在进入块和函数时创建。
package compiler

// Symbol 表示一个变量绑定。
type Symbol struct {
	Name    string
	Slot    int  // 在局部变量数组中的槽位号
	IsConst bool // 是否 const 绑定
	// IsFnSelf 标记命名函数表达式的自引用绑定: 它是不可变绑定, 但赋值
	// 语义不同于 const —— 严格模式抛 TypeError, 非严格模式静默忽略。
	IsFnSelf bool
	Depth    int // 作用域深度 (0=全局)

	// IsFnDecl 标记函数声明。同一作用域内函数声明允许重复，
	// 但 let/const/class 与任何已有声明同名都是编译期错误。
	IsFnDecl bool

	// IsVarLike 标记 var 绑定 (函数作用域)。var 与 var/function 同名互容；
	// let/const 与 var 同名（同一作用域层）仍是 SyntaxError。
	IsVarLike bool

	// Declared 标记声明已被正式编译认领。
	// prescanScope 先登记名字 (Declared=false)，编译到声明语句时认领；
	// 认领时发现已 Declared 即同一作用域内的真实重复声明。
	Declared bool
}

// SymbolScope 表示一个作用域层级的符号表。
type SymbolScope struct {
	store    map[string]*Symbol // 变量名 → 符号
	parent   *SymbolScope       // 外层作用域
	depth    int                // 作用域深度
	nextSlot int                // 下一个可用槽位
	// peak 记录同一函数层内曾分配到的最大槽位数 (高水位)。
	// 块作用域退出后父层 nextSlot 会回退, 但块内已编译的 OP_LOAD/STORE
	// 仍引用那些更高的槽号; 帧的 NumLocals 必须按峰值分配, 否则块内
	// TDZ 自引用 (如 `{ let x = x + 1; }`) 会触发 "LOAD slot N out of range"
	// 而不是规范的 ReferenceError。同一函数层的块共享这颗高水位, 函数层
	// 切换时另起一颗 (初值为 baseSlot = 父层 NumLocals)。
	peak *int

	// isFunc 标记这是函数作用域层 (函数体/顶层全局)。var 声明沿作用域链
	// 登记到最近的一层 —— 这就是 var 函数作用域语义在编译期的落点。
	isFunc bool

	// implicitArguments 指向本函数层隐式 arguments 对象的绑定 ("__arguments__")。
	// 它**不**登记在 store 里, 因此不会与 `let arguments` / 形参 `arguments`
	// 的符号解析冲突; 仅用于 var 提升阶段识别 `var arguments` 与 arguments
	// 对象共用同一可变绑定 (规范 10.2.11 FunctionDeclarationInstantiation)。
	implicitArguments *Symbol
}

// NewSymbolScope 创建新的作用域。
func NewSymbolScope(parent *SymbolScope) *SymbolScope {
	depth := 0
	nextSlot := 0
	var peak *int
	if parent != nil {
		depth = parent.depth + 1
		nextSlot = parent.nextSlot
		peak = parent.peak
	}
	if peak == nil {
		v := nextSlot
		peak = &v
	}
	return &SymbolScope{
		store:    make(map[string]*Symbol),
		parent:   parent,
		depth:    depth,
		nextSlot: nextSlot,
		peak:     peak,
	}
}

// Define 在当前作用域中定义新变量。
// 返回创建的 Symbol。如果变量已存在则覆盖 (允许重声明)。
func (s *SymbolScope) Define(name string, isConst bool) *Symbol {
	sym := &Symbol{
		Name:    name,
		Slot:    s.nextSlot,
		IsConst: isConst,
		Depth:   s.depth,
	}
	s.store[name] = sym
	s.nextSlot++
	if s.nextSlot > *s.peak {
		*s.peak = s.nextSlot
	}
	return sym
}

// Resolve 查找变量。先查本地，未命中递归查外层。
func (s *SymbolScope) Resolve(name string) *Symbol {
	if sym, ok := s.store[name]; ok {
		return sym
	}
	if s.parent != nil {
		return s.parent.Resolve(name)
	}
	return nil
}

// ResolveLocal 只在本层作用域查找 (不向外层回溯)。
// 变量预声明需要它: 判定"当前作用域内是否已有该绑定"时不能命中外层同名变量。
func (s *SymbolScope) ResolveLocal(name string) *Symbol {
	if sym, ok := s.store[name]; ok {
		return sym
	}
	return nil
}

// NumLocals 返回当前作用域及其父作用域中的总变量数。
// 取本函数层高水位与当前 nextSlot 的较大者 —— 块作用域退出后仍须容纳
// 块内已发射指令引用的槽位 (见 peak 字段注释)。
func (s *SymbolScope) NumLocals() int {
	if *s.peak > s.nextSlot {
		return *s.peak
	}
	return s.nextSlot
}

// HasLocal 检查变量是否在当前作用域中定义。
func (s *SymbolScope) HasLocal(name string) bool {
	_, ok := s.store[name]
	return ok
}

// Depth 返回作用域深度。
func (s *SymbolScope) Depth() int { return s.depth }

// Parent 返回父作用域。
func (s *SymbolScope) Parent() *SymbolScope { return s.parent }

// NewFunctionScope 创建函数作用域层 (函数体 / 顶层全局)。
// var 声明沿链登记到最近的这一层。
func NewFunctionScope(parent *SymbolScope) *SymbolScope {
	sc := NewSymbolScope(parent)
	sc.isFunc = true
	if parent != nil {
		// 子函数另起高水位, 初值取父层 NumLocals (= baseSlot): 既保证帧
		// locals 覆盖捕获前缀, 又不把父函数里其它块的槽位算进本函数。
		v := parent.NumLocals()
		sc.peak = &v
		if sc.nextSlot < v {
			sc.nextSlot = v
		}
	}
	return sc
}

// IsFuncLayer 报告当前作用域是否函数作用域层。
func (s *SymbolScope) IsFuncLayer() bool { return s.isFunc }

// FuncLayer 返回沿 parent 链向上最近的函数作用域层 (含自身)。
// 顶层全局 scope 由 NewFunctionScope 构造, 链上必有; 兜底返回最外层。
func (s *SymbolScope) FuncLayer() *SymbolScope {
	cur := s
	for cur != nil && !cur.isFunc {
		if cur.parent == nil {
			return cur
		}
		cur = cur.parent
	}
	return cur
}
