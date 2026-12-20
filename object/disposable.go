package object

// DisposableStack / AsyncDisposableStack —— ES2023/ES2024 explicit resource
// management 的两个内建构造器对应的实例类型 (规范 sec-disposablestack-objects /
// sec-asyncdisposablestack-objects)。
//
// 基础设施 (Symbol.dispose / Symbol.asyncDispose / SuppressedError / VM 的
// for-await 释放) 早已就位, 唯独这两个全局构造器本体缺失 —— built-ins 套件里
// DisposableStack / AsyncDisposableStack 家族共 197 例全部报
// "XXX is not defined" (0% 通过)。这里补上实例类型与内部槽, 方法装配在
// stdlib/disposable.go。
//
// 每个实例持有:
//   - [[DisposableState]]: pending / disposed (供 disposed getter 与
//     "已 disposed 后再用抛 ReferenceError" 判定)
//   - [[DisposeCapability]]: 资源栈, 后进先出 (LIFO) 释放
//   - async 品牌位: 区分同步栈与异步栈 —— 二者的方法必须互不误收
//     (defer.call(asyncStack) 应抛 TypeError)
//   - proto: 实例级原型 (支持 new.target 自定义原型 / 子类)

// disposableResource 是一条待释放资源。规范里的 DisposableResource Record
// 含 [[ResourceValue]] / [[Hint]] / [[DisposeMethod]] 三槽, 这里把 hint 折叠进
// 方法闭包: disposeFn 已经捕获了正确的 this 与参数, 调用即完成一次释放;
// resultErr 非 nil 表示这次释放抛出的错误 (供 DisposeResources 聚合)。
type disposableResource struct {
	disposeFn func() Value
}

// DisposableStack 是同步显式资源管理栈实例。
type DisposableStack struct {
	Disposed  bool // [[DisposableState]]: false=pending, true=disposed
	resources []disposableResource
	proto     Value
	// Async 品牌: true 表示这是 AsyncDisposableStack 实例。同步栈方法拒收
	// Async=true, 异步栈方法拒收 Async=false (RequireInternalSlot 的品牌检查)。
	Async bool
	// bag 承载实例的普通自有属性 (expando / defineProperty)。
	bag           PropBag
	nonExtensible bool
}

func (d *DisposableStack) Type() ObjectType { return OBJECT_OBJ }
func (d *DisposableStack) Inspect() string {
	if d.Async {
		return "[object AsyncDisposableStack]"
	}
	return "[object DisposableStack]"
}
func (d *DisposableStack) IsTruthy() bool { return true }

// IsExtensible / PreventExtensions: 内建实例由 OrdinaryCreateFromConstructor
// 创建, [[Extensible]] 初值为 true (Object.isExtensible(stack) === true)。
func (d *DisposableStack) IsExtensible() bool           { return !d.nonExtensible }
func (d *DisposableStack) PreventExtensions()           { d.nonExtensible = true }
func (d *DisposableStack) freezeProperties(freeze bool) { d.bag.Freeze(freeze) }

func (d *DisposableStack) OwnKeys() []string           { return d.bag.OwnKeys() }
func (d *DisposableStack) EnumerableOwnKeys() []string { return d.bag.EnumerableOwnKeys() }
func (d *DisposableStack) HasOwn(name string) bool     { return d.bag.HasOwn(name) }
func (d *DisposableStack) OwnDescriptor(n string) (PropertyDescriptor, bool) {
	return d.bag.OwnDescriptor(n)
}
func (d *DisposableStack) DefineOwn(name string, desc PropertyDescriptor) bool {
	return d.bag.DefineOwn(name, desc)
}
func (d *DisposableStack) DeleteOwn(name string) bool { return d.bag.DeleteOwn(name) }

// GetProperty 沿实例级原型 (或全局默认原型) 查找方法 —— 与 *Map 同构。
// 关键: 必须以 d 自身为 receiver, 否则原型上的 getter (如 disposed) 的 this
// 会绑到原型对象而非实例, 触发品牌检查失败。
func (d *DisposableStack) GetProperty(name string) (Value, bool) {
	if v, ok := d.bag.Get(name, d); ok {
		return v, true
	}
	p := d.proto
	if p == nil {
		p = d.defaultProto()
	}
	if obj, ok := p.(*Object); ok {
		return obj.GetPropertyWithReceiver(name, d)
	}
	if p != nil {
		return p.GetProperty(name)
	}
	return nil, false
}

func (d *DisposableStack) SetProperty(name string, val Value) {
	BagSetProperty(&d.bag, &d.nonExtensible, d, name, val)
}

func (d *DisposableStack) defaultProto() Value {
	if d.Async {
		return GetAsyncDisposableStackProto()
	}
	return GetDisposableStackProto()
}

// GetProto 返回实例 [[Prototype]] (供 Object.getPrototypeOf / 原型链遍历)。
func (d *DisposableStack) GetProto() Value {
	if d.proto != nil {
		return d.proto
	}
	return d.defaultProto()
}

func (d *DisposableStack) SetProto(p Value) { d.proto = p }

// PushResource 压入一条待释放资源 (LIFO)。
func (d *DisposableStack) PushResource(disposeFn func() Value) {
	d.resources = append(d.resources, disposableResource{disposeFn: disposeFn})
}

// DrainResources 取出并清空当前资源栈 (供 move() 转移所有权 / dispose() 释放)。
// 返回可调用的释放闭包切片, 顺序为压栈顺序 (调用方负责 LIFO 逆序遍历)。
func (d *DisposableStack) DrainResources() []func() Value {
	out := make([]func() Value, 0, len(d.resources))
	for _, r := range d.resources {
		out = append(out, r.disposeFn)
	}
	d.resources = nil
	return out
}

// RestoreResources 恢复一批资源 (供 move() 写入新栈)。
func (d *DisposableStack) RestoreResources(fns []func() Value) {
	for _, fn := range fns {
		d.resources = append(d.resources, disposableResource{disposeFn: fn})
	}
}

// ===== 内建原型引用 (由 stdlib 装配时注册) =====

var disposableStackProto Value
var asyncDisposableStackProto Value

func SetDisposableStackProto(p Value)      { disposableStackProto = p }
func GetDisposableStackProto() Value       { return disposableStackProto }
func SetAsyncDisposableStackProto(p Value) { asyncDisposableStackProto = p }
func GetAsyncDisposableStackProto() Value  { return asyncDisposableStackProto }

// ===== 派生类实例内部槽寄存 (class X extends DisposableStack) =====
//
// JS 派生类实例的 this 是普通 *Object (原型为 X.prototype), super() 调用
// DisposableStack 内建构造器返回一个 *DisposableStack 内建实例。规范要求
// 内建方法 (如 move) 忽略子类构造、只认内部槽, 故把内建实例寄存到宿主
// 普通对象上, 品牌检查时再取回 —— 与 Temporal 的 temporalSlot 同构。

// StoreDisposableSlot 把内建 DisposableStack 实例寄存到 obj (通常是派生类
// this 普通对象)。obj 非 *Object 时返回 false。
func StoreDisposableSlot(obj Value, d *DisposableStack) bool {
	o, ok := obj.(*Object)
	if !ok {
		return false
	}
	o.disposableSlot = d
	return true
}

// LoadDisposableSlot 读取 obj 上寄存的 DisposableStack 内建实例 (无则 nil)。
func LoadDisposableSlot(obj Value) *DisposableStack {
	if o, ok := obj.(*Object); ok {
		d, _ := o.disposableSlot.(*DisposableStack)
		return d
	}
	return nil
}

// AsDisposableStack 把 v 归一为具体的 DisposableStack 内建实例:
// v 本身即 *DisposableStack → 直接返回; v 是寄存在普通对象 (派生类实例)
// 上的内建实例 → 返回寄存值。供 stdlib 品牌检查统一调用。
func AsDisposableStack(v Value) *DisposableStack {
	if d, ok := v.(*DisposableStack); ok {
		return d
	}
	return LoadDisposableSlot(v)
}

// NewDisposableStack 创建一个同步栈实例, 可指定实例级原型 (new.target)。
func NewDisposableStack(proto Value) *DisposableStack {
	return &DisposableStack{proto: proto}
}

// NewAsyncDisposableStack 创建一个异步栈实例, 可指定实例级原型 (new.target)。
func NewAsyncDisposableStack(proto Value) *DisposableStack {
	return &DisposableStack{proto: proto, Async: true}
}
