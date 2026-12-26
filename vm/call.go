package vm

import (
	"fmt"

	"github.com/14752222/Gox/bytecode"
	"github.com/14752222/Gox/object"
)

// inBuiltinRealm 在内建函数/方法体执行期间把当前内建 realm 设为该内建所属
// realm，返回后恢复。新抛出的 NewTypeError 等据此绑定正确 realm 的错误原型。
// 两侧 realm 相同时（主路径皆 nil）零切换开销。
func (vm *VM) inBuiltinRealm(realm *object.RealmRegistry, call func() object.Value) object.Value {
	if realm == vm.builtinRealm {
		return call()
	}
	prev := vm.builtinRealm
	vm.builtinRealm = realm
	defer func() { vm.builtinRealm = prev }()
	return call()
}

// constructValue 实现 new fn(...args) 的核心语义 (供 object.ConstructFunction 桥):
// 内建构造器直接调用; 闭包先以 fn.prototype 为原型建 this, 返回对象则用之。
func (vm *VM) constructValue(fn object.Value, args []object.Value) (object.Value, error) {
	// 绑定函数 [[Construct]]: 前置绑定参数并解绑到 target (newTarget 与
	// 构造器同值 ⇒ SameValue 分支把 newTarget 归为 target)。
	for {
		b, ok := fn.(*object.BuiltinFunction)
		if !ok || b.BoundTarget == nil || !object.IsConstructor(fn) {
			break
		}
		if len(b.BoundArgs) > 0 {
			na := make([]object.Value, 0, len(b.BoundArgs)+len(args))
			na = append(na, b.BoundArgs...)
			na = append(na, args...)
			args = na
		}
		fn = b.BoundTarget
	}
	if b, ok := fn.(*object.BuiltinFunction); ok {
		// 与 OP_NEW 内建分支同口径: 置位构造调用窗口与 new.target, 供
		// RequiresNew 构造器 (ArrayBuffer/SharedArrayBuffer 等) 判定
		// IsConstructCall()/PendingConstructTarget(); 返回 *Error 时按
		// 抛出信号转成 error (回调桥据此设置异常, 如 species 构造失败)。
		prevTarget := object.PendingConstructTarget()
		if b.RequiresNew {
			object.EnterConstructCall()
			object.SetPendingConstructTarget(fn)
		} else {
			object.SetPendingConstructTarget(nil)
		}
		r := vm.inBuiltinRealm(b.Realm, func() object.Value { return b.Fn(args...) })
		if b.RequiresNew {
			object.LeaveConstructCall()
		}
		object.SetPendingConstructTarget(prevTarget)
		if r == nil {
			return object.UndefinedSingleton, nil
		}
		if errObj, isErr := r.(*object.Error); isErr && (!b.ReturnIsValue || errObj.ForceThrow) {
			var thrownVal object.Value = errObj
			if errObj.Original != nil {
				thrownVal = errObj.Original
			}
			return nil, &ThrowError{Value: thrownVal}
		}
		return r, nil
	}
	// 闭包构造必须与 OP_NEW 同口径: 派生类的 super(...) 依赖 pendingNewTarget
	// 走「父构造结果替换本帧 this」分支, 否则 `class D extends Uint8Array{}`
	// 经 Reflect.construct / SpeciesCreate 构造出来的只是普通对象 (实例方法
	// 全部报 receiver must be a TypedArray)。
	if c, ok := fn.(*object.Closure); ok {
		if c.IsArrow || (c.Fn != nil && (c.Fn.IsGenerator || c.Fn.IsAsync)) {
			return object.UndefinedSingleton, fmt.Errorf("TypeError: %s is not a constructor", describeCallee(fn))
		}
	}
	proto, pev := object.ConstructProtoFromNewTarget(fn, nil)
	if pev != nil {
		if e, ok := pev.(*object.Error); ok && e.Original != nil {
			return nil, &ThrowError{Value: e.Original}
		}
		return nil, &ThrowError{Value: pev}
	}
	var newObj object.Value
	if proto != nil && object.IsObjectLike(proto) {
		newObj = object.NewObjectWithProto(proto)
	} else {
		newObj = object.NewPlainObject()
	}
	// 闭包构造走 callClosure + runFrom (与 OP_NEW 同路径): 派生类的 super(...)
	// 依赖 pendingNewTarget 走「父构造结果替换本帧 this」分支, 且隐式返回
	// undefined 时须采用构造器帧最终的 this。否则 `class D extends Uint8Array{}`
	// 经 Reflect.construct / SpeciesCreate 构造出来的只是普通对象 (实例方法
	// 全部报 receiver must be a TypedArray)。
	if c, ok := fn.(*object.Closure); ok {
		bound := &object.Closure{
			Fn:             c.Fn,
			Env:            c.Env,
			This:           newObj,
			NewTarget:      c.NewTarget,
			IsArrow:        c.IsArrow,
			CapturedLocals: c.CapturedLocals,
			CreatedAtFrame: c.CreatedAtFrame,
			IterEpoch:      c.IterEpoch,
		}
		prevNT, prevHas := vm.pendingNewTarget, vm.hasPendingNewTarget
		vm.pendingNewTarget = fn
		vm.hasPendingNewTarget = true
		startIdx := vm.frameIdx + 1
		if err := vm.callClosure(bound, args); err != nil {
			vm.pendingNewTarget, vm.hasPendingNewTarget = prevNT, prevHas
			vm.unwindFramesTo(startIdx)
			return nil, err
		}
		ctorFrame := vm.frames[startIdx]
		// T2-4 帧池化: 本帧指针被持有到 runFrom 之后 (super() 换掉的 this
		// 只体现在该帧上), 打 pin 防止弹栈后入池被复用改写。
		if ctorFrame != nil {
			ctorFrame.pinned = true
		}
		if err := vm.runFrom(startIdx); err != nil {
			vm.pendingNewTarget, vm.hasPendingNewTarget = prevNT, prevHas
			vm.unwindFramesTo(startIdx)
			return nil, err
		}
		vm.pendingNewTarget, vm.hasPendingNewTarget = prevNT, prevHas
		var ctorThis object.Value
		if ctorFrame != nil {
			ctorThis = ctorFrame.This
		}
		result := vm.stack.Pop()
		if object.IsObjectValue(result) {
			return result, nil
		}
		if object.IsTemporalExotic(result) {
			// 派生类 super() 返回 Temporal 内建实例: 内部槽寄存到派生类 this。
			target := ctorThis
			if target == nil || target == newObj {
				target = newObj
			}
			if object.StoreTemporalSlot(target, result) {
				return target, nil
			}
			return result, nil
		}
		if ctorThis != nil && ctorThis != newObj {
			return ctorThis, nil
		}
		return newObj, nil
	}
	r, err := vm.callFunction(fn, newObj, args)
	if err != nil {
		return nil, err
	}
	// 构造器返回对象则以其为结果, 否则用新建的 this
	if r != nil && object.IsObjectValue(r) {
		return r, nil
	}
	return newObj, nil
}

func (vm *VM) callFunction(fn object.Value, this object.Value, args []object.Value) (result object.Value, err error) {
	// 微任务检查点 (ES perform-microtask-checkpoint): frameIdx == -1 表示
	// 这是一次顶层 Go→JS 调用 (定时器/空闲/严格回调、GUI 事件派发等),
	// JS 栈将在返回时清空, 故返回前 drain Promise Jobs。脚本执行期
	// (frameIdx >= 0) 的回调桥调用不 drain —— job 必须等同步代码跑完。
	topLevel := vm.frameIdx == -1
	defer func() {
		if topLevel {
			vm.drainMicrotasks()
		}
	}()
	// Rx 单元可直接调用: count() 等价 count.value (GetX 语义)
	//
	// computed 求值抛错时 RxValue 会把原始抛出值写进回调桥双槽 (rvE6lH 方案 a)。
	// 这里必须立刻取走并以 error 返回 —— 交给外层桥重新 SetCallbackError,
	// throw 出的原值才不会滞留在值槽里被下一个两槽消费者误读 (静默错值)。
	if obs, ok := fn.(object.ObservableState); ok {
		v := obs.RxValue()
		if err := object.TakeCallbackError(); err != nil {
			object.TakeCallbackErrorValue()
			return object.UndefinedSingleton, err
		}
		return v, nil
	}
	switch callee := fn.(type) {
	case *object.BuiltinFunction:
		result := vm.inBuiltinRealm(callee.Realm, func() object.Value { return callee.Fn(args...) })
		if result == nil {
			return object.UndefinedSingleton, nil
		}
		// 返回值是 *Error 且不是 ReturnIsValue 构造器 (如 Error) 时是抛出信号:
		// 与 OP_CALL/invokeWithThis 的 throwIfError 保持一致, 否则
		// Error.call(obj) 经 Function.prototype.call 回调桥会把 Error 值
		// 当异常抛出。回调桥包装过的非 Error 抛出值要还原 Original。
		if errObj, isErr := result.(*object.Error); isErr && (!callee.ReturnIsValue || errObj.ForceThrow) {
			var thrownVal object.Value = errObj
			if errObj.Original != nil {
				thrownVal = errObj.Original
			}
			return nil, &ThrowError{Value: thrownVal}
		}
		return result, nil

	case *object.BuiltinMethod:
		result := vm.inBuiltinRealm(callee.Realm, func() object.Value { return callee.Fn(this, args...) })
		if result == nil {
			return object.UndefinedSingleton, nil
		}
		// 内建方法以"返回 *Error"作为抛出信号 (与 OP_CALL 的 throwIfError
		// 一致)。经此桥 (object.CallFunction) 调用或展开 getter 时, 若不
		// 在此转换, 返回值会被当作普通值持有 —— e.g. Date.prototype.
		// getUTCFullYear.call({}) 应抛 TypeError 却返回 Error 对象。
		// ReturnIsValue 方法 (Function.prototype.call/apply/bind) 转发目标
		// 合法返回的 Error 值, 不视为抛出信号。
		if errObj, isErr := result.(*object.Error); isErr && (!callee.ReturnIsValue || errObj.ForceThrow) {
			var thrownVal object.Value = errObj
			if errObj.Original != nil {
				thrownVal = errObj.Original
			}
			return nil, &ThrowError{Value: thrownVal}
		}
		return result, nil

	case *object.Proxy:
		// Go 侧回调桥对代理的 [[Call]] (此前缺分支, p.call(...) / Reflect.apply
		// 等桥路径报 "[object Proxy] is not a function" —— trap-is-null/undefined
		// 嵌套转发族): 代理可调用按 target 决定, 分发走 proxyApply (含嵌套
		// target 递归转发与 revoked 前置校验)。
		if callee.IsRevoked {
			return nil, typeErrorThrow("Cannot perform 'apply' on a proxy that has been revoked")
		}
		if !object.IsCallable(callee) {
			return nil, fmt.Errorf("TypeError: %s is not a function", describeCallee(fn))
		}
		res, err := vm.proxyApply(callee, this, args)
		if err != nil {
			return nil, err
		}
		if res == nil {
			return object.UndefinedSingleton, nil
		}
		return res, nil

	case *object.Closure:
		// 绑定 this: 箭头函数复用自身的词法 this; 非箭头函数一律以传入的
		// this 作接收者 (this 为 nil 即"无接收者", 等价 undefined —— 交给
		// callClosure 按 sloppy 归一到 globalThis, 不再沿用闭包创建时的 this)。
		bound := callee
		if !callee.IsArrow {
			bound = &object.Closure{
				Fn:             callee.Fn,
				Env:            callee.Env,
				This:           this,
				NewTarget:      callee.NewTarget,
				IsArrow:        callee.IsArrow,
				CapturedLocals: callee.CapturedLocals,
				CreatedAtFrame: callee.CreatedAtFrame,
			}
		}
		// generator 函数: 不执行函数体, 返回 Generator 对象 (对齐 OP_CALL;
		// 否则生成器体被同步执行, 首个 yield 触发 "yield outside generator")。
		// 有形参前导段时先跑前导帧同步绑定形参, 再取出冻结好的 Generator。
		if bound.Fn != nil && bound.Fn.IsGenerator {
			if genHasPrologue(bound.Fn) {
				startIdx := vm.frameIdx + 1
				if err := vm.setupGenPrologueFrame(bound, args); err != nil {
					vm.unwindFramesTo(startIdx)
					return nil, err
				}
				if err := vm.runFrom(startIdx); err != nil {
					vm.unwindFramesTo(startIdx)
					return nil, err
				}
				return vm.stack.Pop(), nil
			}
			return object.NewGenerator(bound, args), nil
		}
		// 记录当前帧索引，新帧从这里 +1
		startIdx := vm.frameIdx + 1
		if err := vm.callClosure(bound, args); err != nil {
			// 子帧内抛出且未被捕获: 回收已压入的帧, 否则帧栈损坏,
			// 调用方 (回调桥) 继续执行时会跑飞
			vm.unwindFramesTo(startIdx)
			return nil, err
		}
		// 执行子帧直到返回
		if err := vm.runFrom(startIdx); err != nil {
			vm.unwindFramesTo(startIdx)
			return nil, err
		}
		// 返回值在栈顶
		return vm.stack.Pop(), nil
	}
	return nil, fmt.Errorf("TypeError: %s is not a function", describeCallee(fn))
}

// unwindFramesTo 回收 frameIdx >= startIdx 的所有帧。
// 用于嵌套调用 (回调桥) 抛出未捕获异常后的帧栈恢复。
// 每层帧在压栈时保留了调用点的栈高度, 回收时把本帧残留的栈值一并清掉。

func (vm *VM) createClosure(meta *bytecode.FunctionMetadata, frame *Frame) *object.Closure {
	// 保存当前帧的常量池引用
	// T2-4 热点优化: 同一 FunctionMetadata 的 CompiledFunction 按 VM 缓存
	// 复用。timers10k 剖面: 每次闭包创建都走 metaToCompiledFunction 新建
	// CompiledFunction + Parameters 切片 + Positions 拷贝 (3 个堆对象/闭包,
	// 1 万次 setTimeout ≈ 3 万次分配)。CompiledFunction 创建后只读
	// (JS 可见状态挂在 Closure 上), 复用安全; 缓存按 VM 隔离, 无跨 VM 竞态。
	fn := vm.compiledFunctionFor(meta, frame.Constants.Constants)

	// 捕获外层局部变量: 共享当前帧的 Locals 数组本身，而不是拷一份快照。
	//
	// 拷快照会让兄弟闭包各自持有副本 —— 离开创建帧后它们就彻底失联，于是
	// `const [inc, get] = mk(); inc(); get()` 读不到彼此的修改。
	// 共享同一个数组后，写操作 (OP_STORE → SharedCells) 对所有捕获者同时可见；
	// 该数组随闭包存活 (GC 保活)，等价于 ECMAScript 的 binding cell 逃逸到堆。
	//
	// ⚠ 帧从闭包装配而来时 (callClosure 用 CapturedLocals 拷出新 Locals,
	// 原始 binding cell 在 frame.SharedCells), 必须取 SharedCells 作捕获数组:
	// 取帧 Locals 会让「在 getter/method 体内创建的闭包」捕获 getter 帧的
	// 私有拷贝 —— getter 每次属性访问都被重新调用, 内层闭包每次读到创建时
	// 的快照, 与外层 cell 失联 (r6e5qp: `make().foo()` 恒 1, 本应累加;
	// test262 async-generator yield* 委托的 nextCount 记序模式全被它挡下)。
	var captured []object.Value
	if meta.BaseSlot > 0 {
		// 捕获前缀的精确上界 (编译期扫描指令流得出, 见 compiler.computeCapturePrefixLen)。
		// BaseSlot 是外层作用域槽总数的粗粒度上界, 会把创建帧自身的局部也
		// 捎带进前缀; CapturePrefixLen 只覆盖本函数真正引用的外层 slot。
		prefixLen := meta.CapturePrefixLen
		if prefixLen <= 0 {
			prefixLen = meta.BaseSlot
		}
		// frame.SharedCells 是本帧外层的原始 binding cell 数组 (callClosure
		// 装配闭包帧时 frame.Locals 只是它的拷贝)。捕获前缀整体落在 cell
		// 数组内时直接共享它: 内层闭包与共享链不断。否则 (前缀需要本帧
		// 自身的局部) 整段取帧数组 —— 自身段本就随每次调用新建, 帧数组
		// 作宿主是安全的 (被闭包保活)。
		//
		// 反例 (r6e5qp): getter 体内再定义的闭包若按帧数组捕获, getter 每次
		// 属性访问都重新调用, 内层闭包读到的是本次帧的私有快照, 与外层
		// cell 失联 —— make().foo() 恒返回 1; test262 async-generator yield*
		// 委托的 get-next/nextCount 记序模式全被它挡下。
		src := frame.Locals
		if len(frame.SharedCells) > 0 && prefixLen <= len(frame.SharedCells) {
			src = frame.SharedCells
		}
		// 裁剪到 prefixLen: 闭包只会访问 slot < prefixLen, 不裁剪会让整帧
		// Locals 在调用时被拷进内层 slot 区, 把尚未初始化的绑定"填上"外层
		// 残留值, TDZ 检测随之失效; 且前缀必须覆盖 prefixLen, 否则内层
		// LOAD 读到 NewFrame 的 nil 误报 TDZ。
		if prefixLen <= len(src) {
			captured = src[:prefixLen]
		} else {
			captured = src
		}
	}

	// this 绑定: 只有箭头函数 (以及编译器合成的 async 内层 generator —
	// 见 LexicalThis) 在创建时按词法捕获所在帧的 this (含主帧的 globalThis);
	// 其它非箭头函数的 this 由**调用形态**决定, 不在此绑定 —— 留 nil, 由
	// callClosure 按 sloppy 规则归一 (裸调用 → globalThis)。若给所有非箭头
	// 都写入外层 this, 裸调用会错误继承创建处的方法 this。
	var thisVal object.Value
	if meta.IsArrow || meta.LexicalThis {
		thisVal = vm.frameThis(frame)
	}

	// new.target 绑定: 只有箭头函数按词法捕获所在帧生效的 new.target (与 this
	// 同型)。箭头对 new.target 词法透明, 其取值必须解析到词法外层非箭头函数
	// —— 在**创建时**捕获才能跨越「箭头被返回后于别处调用」的情形 (rNAtZs)。
	// 非箭头留 nil, 由 callClosure 依调用形态 (OP_NEW / super 传递 / 普通调用)
	// 决定。async 内层合成 generator (LexicalThis) 不捕获: async 函数本身是
	// 普通函数, 其 new.target 与是否合成 generator 无关。
	var newTargetVal object.Value
	if meta.IsArrow {
		newTargetVal = vm.frameNewTarget(frame)
	}

	// M2: 记录"这个函数属于哪个源码单元" —— 模块导出的函数被入口调用时,
	// 抛错帧属于模块的 .ts, 而不是当前(入口)VM 的单元。只登记模块单元:
	// 入口函数的帧可直接回退 mainUnit, 登记它们只会让注册表无谓增长。
	if vm.units != nil && vm.mainUnit != nil && vm.mainUnit.isModule {
		vm.units.put(fn, vm.mainUnit)
	}
	// 函数对象自身的 [[Prototype]]: 按函数种类选择内建原型
	// (普通/箭头/类构造器 → %Function.prototype%; function* →
	// %GeneratorFunction.prototype%; async function → %AsyncFunction.prototype%;
	// async function* → %AsyncGeneratorFunction.prototype%)。这些原型对象由
	// stdlib 装配并注册 (object.GetXxxPrototype); 尚未注册时保持 nil，
	// 由 object.FuncPrototypeOf 回退到全局 %Function.prototype%。
	funcProto := object.FuncPrototypeForCompiled(fn)

	return &object.Closure{
		Fn:             fn,
		Env:            vm.globals,
		This:           thisVal,
		NewTarget:      newTargetVal,
		IsArrow:        meta.IsArrow,
		CapturedLocals: captured,
		CreatedAtFrame: vm.frameIdx,
		IterEpoch:      frame.Epoch,
		FuncPrototype:  funcProto,
	}
}

// trackClosure 记录闭包到当前帧的 CreatedClosures 列表。
// 用于 OP_STORE 时将外层变量修改传播到所有子闭包 (outer → closure)。

func (vm *VM) trackClosure(closure *object.Closure) {
	frame := vm.currentFrame()
	frame.CreatedClosures = append(frame.CreatedClosures, closure)
}

// callClosure 调用闭包函数。
// 创建新帧，复制捕获的局部变量，放置参数。

// sameConstantSlice 判断 pool 包装的常量切片与 slice 是否为同一底层数组。
// 空切片与空切片视为相同 (两种包装的 Get 行为一致: 越界返回 undefined)。
func sameConstantSlice(pool *bytecode.ConstantPool, slice []object.Value) bool {
	if pool == nil {
		return false
	}
	pc := pool.Constants
	if len(pc) != len(slice) {
		return false
	}
	if len(slice) == 0 {
		return true
	}
	return &pc[0] == &slice[0]
}

func (vm *VM) callClosure(closure *object.Closure, args []object.Value) error {
	fn := closure.Fn
	if fn == nil {
		return fmt.Errorf("VM: closure has no function")
	}

	// 检查调用栈深度 (jsThrow 使栈溢出 RangeError 能被 try/catch 捕获，
	// 也能经回调桥的 rethrowBridgeError 正确转回 JS 抛出流程)
	if vm.frameIdx >= MaxFrames-1 {
		return &jsThrow{Name: "RangeError", Message: "Maximum call stack size exceeded"}
	}

	// 创建新帧: 使用闭包自带的常量池 (跨模块时不同于 vm.constants)
	// T2-4 热点优化: 同模块调用 (fn.Constants 与 vm.constants 底层数组同一)
	// 直接复用 VM 的常量池包装, 免去每次调用一次 &ConstantPool{} 堆分配
	// (fib28 剖面: 每次调用 1 个, 占全部分配的 ~16%)。
	constants := vm.constants
	if fn.Constants != nil && !sameConstantSlice(vm.constants, fn.Constants) {
		constants = &bytecode.ConstantPool{Constants: fn.Constants}
	}
	frame := vm.acquireFrame(fn.Instructions, constants, fn.NumLocals)
	frame.Closure = closure
	frame.ArgCount = len(args)
	// 派生构造器: 本帧 super() 尚未调用; 构造返回路径据此校验 this 的 TDZ。
	frame.IsDerivedConstructor = fn.IsDerivedConstructor
	frame.SuperCalled = false
	// 本帧生效的 this: 箭头取词法捕获, 非箭头按 sloppy 归一 (裸调用 → globalThis)。
	frame.This = vm.resolveFrameThis(closure)
	// 本帧的 new.target:
	//   - 箭头函数: 取创建时词法捕获的 NewTarget (闭包携带), 与调用形态无关;
	//   - 构造调用 (OP_NEW) 或 super() 传递 (OP_NEW_TARGET_MARK): 取
	//     pendingNewTarget;
	//   - 其余: 取闭包自带的 NewTarget (直接 eval 包装闭包由 stdlib 写入调用者
	//     的 new.target; 普通函数为 nil ⇒ undefined)。
	// pendingNewTarget 是一次性的 (仅对紧邻的这次调用有效), 无论是否消费都清零。
	if closure.IsArrow {
		frame.NewTarget = closure.NewTarget
	} else if vm.hasPendingNewTarget {
		frame.NewTarget = vm.pendingNewTarget
	} else {
		frame.NewTarget = closure.NewTarget
	}
	if frame.NewTarget == nil {
		frame.NewTarget = object.UndefinedSingleton
	}
	vm.hasPendingNewTarget = false
	vm.pendingNewTarget = nil
	// 记录进入本帧时的栈高度, 返回时据此截断清理本帧残留栈值
	frame.StackBase = vm.stack.Len()

	// 复制捕获的外层局部变量作为初值
	if len(closure.CapturedLocals) > 0 {
		copy(frame.Locals, closure.CapturedLocals)
	}
	// 但写入必须回流到共享的 binding cell，供兄弟闭包与后续调用观察
	frame.SharedCells = closure.CapturedLocals

	// 放置参数: 参数从 BaseSlot 开始排列
	baseSlot := fn.BaseSlot

	// 检查是否有 rest 参数 (最后一个参数)
	hasRest := len(fn.Parameters) > 0 && fn.Parameters[len(fn.Parameters)-1].Rest
	restParamIndex := len(fn.Parameters) - 1

	if hasRest {
		// 非 rest 参数正常放置
		numRegular := restParamIndex
		for i := 0; i < numRegular; i++ {
			slot := baseSlot + i
			if slot < len(frame.Locals) {
				if i < len(args) {
					frame.Locals[slot] = args[i]
				} else {
					frame.Locals[slot] = object.UndefinedSingleton
				}
			}
		}
		// rest 参数: 收集剩余参数到数组
		var restElements []object.Value
		if len(args) > numRegular {
			restElements = make([]object.Value, len(args)-numRegular)
			copy(restElements, args[numRegular:])
		}
		restSlot := baseSlot + restParamIndex
		if restSlot < len(frame.Locals) {
			frame.Locals[restSlot] = object.NewArray(restElements)
		}
	} else {
		// 无 rest: 仅放置声明的前 NumParameters 个参数, 多余实参只进入 arguments
		placeCount := len(args)
		if placeCount > fn.NumParameters {
			placeCount = fn.NumParameters
		}
		for i := 0; i < placeCount; i++ {
			slot := baseSlot + i
			if slot < len(frame.Locals) {
				frame.Locals[slot] = args[i]
			}
		}
		// 剩余参数填充 undefined
		for i := placeCount; i < fn.NumParameters; i++ {
			slot := baseSlot + i
			if slot < len(frame.Locals) {
				frame.Locals[slot] = object.UndefinedSingleton
			}
		}
	}

	// 创建 arguments 对象 (类数组, 含全部实参)。放在参数放置之后, 避免被参数覆盖。
	// T2-4 热点优化: 函数体从未引用 arguments (编译期扫描 SkipArguments) 时
	// 跳过物化 —— 免去 argsCopy 切片 + arguments 数组两次堆分配/调用。
	if closure.DirectEvalArgs != nil && fn.ArgumentsSlot >= 0 && fn.ArgumentsSlot < len(frame.Locals) {
		// 直接 eval 包装函数: 词法继承调用者帧的 arguments 对象。
		frame.Locals[fn.ArgumentsSlot] = closure.DirectEvalArgs
	} else if !fn.SkipArguments && fn.ArgumentsSlot >= 0 && fn.ArgumentsSlot < len(frame.Locals) {
		argsCopy := make([]object.Value, len(args))
		copy(argsCopy, args)
		frame.Locals[fn.ArgumentsSlot] = newArgumentsObject(closure, argsCopy, frame, fn.BaseSlot)
	}

	// 命名函数表达式的自引用: 名字槽位指向闭包自身 (递归入口)
	if fn.SelfSlot >= 0 && fn.SelfSlot < len(frame.Locals) {
		frame.Locals[fn.SelfSlot] = closure
	}

	vm.pushFrame(frame)
	return nil
}

// newArgumentsObject 物化 arguments 对象。strict 或非简单形参列表对应
// UnmappedArgumentsObject: 自有 callee 为 {get/set: %ThrowTypeError%,
// enumerable:false, configurable:false} 的毒化访问器 (10.4.4.6).
//
// 非严格 + 简单形参列表则建立 [[ParameterMap]] (MappedArgumentsObject,
// 10.4.4.1): 每个已传实参的规范索引映射到对应形参绑定 cell, 使
// `arguments[i]` 与形参双向同步。映射的索引数 = min(形参数, 实参数)。
// baseSlot 是形参绑定在 frame.Locals 中的起始槽。
func newArgumentsObject(closure *object.Closure, args []object.Value, frame *Frame, baseSlot int) *object.Array {
	arr := object.NewArray(args)
	arr.IsArguments = true
	// arguments 是普通对象而非 Array 实例: [[Prototype]] 必须是
	// Object.prototype (10.4.4), 不能继承 Array.prototype 的数组方法。
	arr.SetProto(object.GetObjectPrototype())
	// 规范 CreateMapped/unmappedArgumentsObject: 自有 @@iterator =
	// %Array.prototype.values%（不可枚举, writable/configurable true）——
	// 原型换成 Object.prototype 后 `[...arguments]` 仍须可迭代。
	// 解析结果按 Array.prototype 身份缓存 (见 object.ArgumentsIteratorValue):
	// 这里是每个带形参函数调用的热路径, 逐次 GetGlobalSymbol 要拿互斥锁。
	if sym, vals := object.ArgumentsIteratorValue(); sym != nil && vals != nil {
		arr.DefineOwnSymbolProperty(sym, object.PropertyDescriptor{
			Value: vals, Writable: true, Enumerable: false, Configurable: true,
		})
	}
	if closure == nil || closure.Fn == nil {
		return arr
	}
	fn := closure.Fn
	if fn.IsStrict || fn.HasNonSimpleParams {
		reg := object.RealmOfEnvironment(closure.Env)
		if thrower := object.GetThrowTypeErrorForRealm(reg); thrower != nil {
			arr.DefineOwn("callee", object.PropertyDescriptor{
				Value:        object.NewAccessor(thrower, thrower),
				Writable:     false,
				Enumerable:   false,
				Configurable: false,
			})
		}
		return arr
	}
	// Mapped arguments: 索引 i → 形参 cell (frame.Locals[baseSlot+i])。
	// 用 slice 而非 map: GetProperty 是超热点路径, string-keyed map 查询会
	// 让 fib28 慢 22%; 整数索引 slice 无此开销。
	// 形参名去重是规范要求 (重复形参名不映射, 但简单列表里重复形参名在
	// sloppy 模式下合法) —— 用 seen 集合跳过重复名字的索引, 对应 cell 留 nil。
	if frame != nil && len(fn.Parameters) > 0 {
		n := len(args)
		if len(fn.Parameters) < n {
			n = len(fn.Parameters)
		}
		cells := make([]*object.Value, n)
		// 重复形参名不映射 (10.4.4.1: hasDuplicates 时该索引解除映射)。
		// n 很小 (常见 1~4) 时线性扫字符串只读比较, 比每次 make(map) 快;
		// 大形参列表退回 map, 避免 O(n²) 放大。
		var seenMap map[string]bool
		seenNames := make([]string, 0, n)
		any := false
		for i := 0; i < n; i++ {
			slot := baseSlot + i
			if slot < 0 || slot >= len(frame.Locals) || i >= len(fn.Parameters) {
				continue
			}
			name := fn.Parameters[i].Name
			if name == "" {
				continue
			}
			dup := false
			if n <= 16 {
				for _, s := range seenNames {
					if s == name {
						dup = true
						break
					}
				}
			} else {
				if seenMap == nil {
					seenMap = make(map[string]bool, n)
				}
				dup = seenMap[name]
				seenMap[name] = true
			}
			if dup {
				continue
			}
			seenNames = append(seenNames, name)
			cells[i] = &frame.Locals[slot]
			any = true
		}
		if any {
			arr.SetMappedCells(cells)
		}
	}
	return arr
}

// genHasPrologue 报告该生成器函数是否需要在调用时同步执行形参前导段
// (默认值/解构)。DeferParams 的例外是普通 async 函数的内层 generator:
// 它的形参绑定必须留在 __spawn 驱动路径内 (错误转 rejected Promise)。
