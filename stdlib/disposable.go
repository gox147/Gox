package stdlib

// DisposableStack / AsyncDisposableStack 的全局装配 (ES2023/ES2024 explicit
// resource management)。实例类型与内部槽在 object/disposable.go。
//
// 此前这两个全局构造器完全缺失, built-ins 套件里两族共 197 例全部以
// "DisposableStack is not defined" / "AsyncDisposableStack is not defined"
// 失败。Symbol.dispose / Symbol.asyncDispose / SuppressedError / VM 的
// for-await 释放钩子早已就位 (见 object/symbol.go、object/error.go、
// vm/iterators.go), 这里只补构造器本体与原型方法。

import (
	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// requireDisposableStack 品牌检查: this 必须是 *DisposableStack 且 async 标志
// 与期望一致 (同步栈方法拒收异步栈实例, 反之亦然)。返回 (实例, nil) 或
// (nil, TypeError 值)。
func requireDisposableStack(this object.Value, wantAsync bool, label, method string) (*object.DisposableStack, object.Value) {
	// AsDisposableStack 同时认得内建实例本体与派生类实例上寄存的内部槽。
	d := object.AsDisposableStack(this)
	if d == nil || d.Async != wantAsync {
		return nil, thisTypeError(label, method, this)
	}
	return d, nil
}

// disposedRef 抛 ReferenceError (栈已 disposed 时再 adopt/defer/use/move)。
func disposedRef(method string) object.Value {
	return object.NewErrorWithName("ReferenceError", method+": the stack is already disposed")
}

// wrapSuppressed 按规范 DisposeResources 聚合错误: 新错误 result 压制旧错误
// completion, 得到 SuppressedError{error: result, suppressed: completion}。
func wrapSuppressed(result, completion object.Value) object.Value {
	return object.NewSuppressedError(result, completion)
}

// drainDispose 同步释放整栈 (LIFO)。返回首个/聚合后的错误值, 无错误返回 nil。
// 每个 disposeFn 调用后经 TakeCallbackErrorValue 捕获用户回调抛错。
func drainDispose(d *object.DisposableStack) object.Value {
	resources := d.DrainResources()
	var completion object.Value // 原始抛出值 (unwrap 后); nil = NormalCompletion
	for i := len(resources) - 1; i >= 0; i-- {
		res := resources[i]
		if res == nil {
			continue
		}
		res()
		// TakeThrownValue 同时消费 error 槽与值槽, 返回可被 VM throwIfError
		// 识别的异常值: 非 *object.Error 的原始抛出值 (如 class MyError
		// extends Error 的实例在 Go 层是 *Object) 会被包装, 原始值挂 Original。
		// 两槽成对消费, 杜绝残留信号在调用方 checkCallbackErr 处被重新击落
		// (典型表现: catch 到 SuppressedError 后 catch 块第一句又抛 TypeError)。
		thrown := object.TakeThrownValue()
		if thrown == object.UndefinedSingleton {
			continue // 本次回调正常返回
		}
		raw := unwrapThrown(thrown)
		if completion != nil {
			completion = wrapSuppressed(raw, completion)
		} else {
			completion = raw
		}
	}
	if completion == nil {
		return nil
	}
	return forThrow(completion)
}

// forThrow 把错误值变成能被 VM throwIfError 识别的形式: *Error 直接返回,
// 其余 (如 class X extends Error 的实例在 Go 层是 *Object) 包装一次。
func forThrow(v object.Value) object.Value {
	if _, ok := v.(*object.Error); ok {
		return v
	}
	w := object.NewErrorWithName("Error", "")
	w.Original = v
	return w
}

// drainDisposeAsync 异步释放整栈 (LIFO), 供 disposeAsync 使用。
//
// 规范 DisposeResources (async 分支) 对每个资源 Call(method, V) 后必须
// Await(result): 异步 dispose 回调返回的 Promise 要等待其结算, 同步返回的
// 普通值也要经过一次 microtask。因此这里用 Promise job 串行驱动, 每个
// 资源之间让出一个微任务 tick —— 这既满足 rejects-with-error-as-is
// (async 回调的 rejection 须被捕获), 也满足 explicit-await-for-null
// (即使无资源, disposeAsync 也要异步结算, 让先排队的 job 先执行)。
//
// 错误聚合与同步版一致: 后释放的错误压制先前错误, 最终 SuppressedError。
// 所有资源无论如何都会被释放 (某个抛错不中断后续释放)。
func drainDisposeAsync(d *object.DisposableStack, p *object.Promise) {
	resources := d.DrainResources()
	var completion object.Value // 原始错误值; nil = NormalCompletion

	var step func(i int)
	step = func(i int) {
		if i < 0 {
			// 全部释放完成, 结算外层 promise。
			// rejection reason 必须是原始抛出值 (assert.throwsAsync(MyError)
			// 按 instanceof 判定); 不能用 forThrow 包装成通用 Error。
			if completion != nil {
				p.Reject(completion)
			} else {
				p.Resolve(object.UndefinedSingleton)
			}
			return
		}
		res := resources[i]
		if res == nil {
			step(i - 1)
			return
		}
		result := res()
		// 同步抛错 (throw x 在普通回调里): 同时消费两槽。
		if thrown := object.TakeThrownValue(); thrown != object.UndefinedSingleton {
			raw := unwrapThrown(thrown)
			if completion != nil {
				completion = wrapSuppressed(raw, completion)
			} else {
				completion = raw
			}
			object.EnqueuePromiseJob(func() { step(i - 1) })
			return
		}
		// 结果是 Promise: Await 它 (成功继续, rejection 记为错误)。
		// Then/Catch 回调本身已在 microtask 中执行, 直接续跑 step 即可,
		// 不要再嵌一层 EnqueuePromiseJob (否则多一个微任务 tick)。
		if pr, ok := result.(*object.Promise); ok {
			pr.Then(object.NewBuiltin("__dsp_next", func(args ...object.Value) object.Value {
				step(i - 1)
				return object.UndefinedSingleton
			}))
			pr.Catch(object.NewBuiltin("__dsp_err", func(args ...object.Value) object.Value {
				raw := argAt(args, 0)
				if completion != nil {
					completion = wrapSuppressed(raw, completion)
				} else {
					completion = raw
				}
				step(i - 1)
				return object.UndefinedSingleton
			}))
			return
		}
		// 非 Promise 值: Await 语义也要经过一次 microtask 再续跑。
		object.EnqueuePromiseJob(func() { step(i - 1) })
	}
	// 同步起步: 空栈时无资源可 Await, disposeAsync 直接结算
	// (explicit-await-skipped-when-empty 期望 job1/dispose/job2 顺序);
	// 有资源时每个资源的 Await 自然让出 microtask。
	step(len(resources) - 1)
}

// addResourceFromValue 实现 AddDisposableResource: 从 value 取 dispose 方法
// (GetMethod), 压入资源栈。hint 为 sync/async 决定取 @@dispose 还是先 @@asyncDispose。
// 返回错误值 (TypeError) 或 nil。
func addResourceFromValue(d *object.DisposableStack, value object.Value, hintAsync bool) object.Value {
	if value == nil || value == object.UndefinedSingleton || value == object.NullSingleton {
		// 规范 AddDisposableResource: V 为 null/undefined 时 method=undefined,
		// 但仍压入一条资源 (DisposeResource 记录)。对 async 栈, DisposeResources
		// 会对每条资源执行 Await —— 即便 method 为 undefined 也要经过一次
		// microtask (test262 explicit-await-for-null/undefined)。故这里压入一个
		// "返回已 resolve Promise" 的空释放器来模拟这次 Await。sync 栈则无需
		// Await, 不入栈 (行为等价, 且保持同步 dispose 立即结算)。
		if hintAsync {
			d.PushResource(func() object.Value {
				p := object.NewPromise()
				p.Resolve(object.UndefinedSingleton)
				return p
			})
		}
		return nil
	}
	if !object.IsObjectValue(value) {
		return object.NewTypeError("DisposableStack.use: value must be an object")
	}
	var method object.Value
	if hintAsync {
		if m, found, errv := symbolGetViaChain(value, object.SymbolAsyncDispose()); errv != nil {
			return errv
		} else if found && m != object.UndefinedSingleton && m != object.NullSingleton {
			if !object.IsCallable(m) {
				return object.NewTypeError("Symbol.asyncDispose is not a function")
			}
			method = m
		}
		if method == nil {
			if m, found, errv := symbolGetViaChain(value, object.SymbolDispose()); errv != nil {
				return errv
			} else if found && m != object.UndefinedSingleton && m != object.NullSingleton {
				if !object.IsCallable(m) {
					return object.NewTypeError("Symbol.dispose is not a function")
				}
				method = m
			}
		}
	} else {
		if m, found, errv := symbolGetViaChain(value, object.SymbolDispose()); errv != nil {
			return errv
		} else if found && m != object.UndefinedSingleton && m != object.NullSingleton {
			if !object.IsCallable(m) {
				return object.NewTypeError("Symbol.dispose is not a function")
			}
			method = m
		}
	}
	if method == nil {
		return object.NewTypeError("value does not have a dispose method")
	}
	target := value
	d.PushResource(func() object.Value {
		return object.CallFunction(method, target)
	})
	return nil
}

// setupDisposableStack 装配一个栈类型的构造器与原型。
// async=true 装配 AsyncDisposableStack, 否则装配 DisposableStack。
func setupDisposableStack(env *runtime.Environment, async bool) {
	label := "DisposableStack"
	if async {
		label = "AsyncDisposableStack"
	}
	// 内建原型对象的 [[Prototype]] 是 %Object.prototype% (规范 17 内建对象原型),
	// 用 NewPlainObject 而非 NewObject (后者 proto=null, 会让
	// Object.getPrototypeOf(DisposableStack.prototype) 断言失败)。
	proto := object.NewPlainObject()

	// ---- adopt(value, onDispose) ----
	adopt := object.NewBuiltinMethod("adopt", func(this object.Value, args ...object.Value) object.Value {
		d, errv := requireDisposableStack(this, async, label, "adopt")
		if errv != nil {
			return errv
		}
		if d.Disposed {
			return disposedRef("adopt")
		}
		if len(args) < 2 || !object.IsCallable(args[1]) {
			return object.NewTypeError("adopt: onDispose must be callable")
		}
		value := args[0]
		onDispose := args[1]
		d.PushResource(func() object.Value {
			return object.CallFunction(onDispose, object.UndefinedSingleton, value)
		})
		return value
	})
	adopt.SetFunctionLength(2)
	proto.SetBuiltinProperty("adopt", adopt)

	// ---- defer(onDispose) ----
	deferFn := object.NewBuiltinMethod("defer", func(this object.Value, args ...object.Value) object.Value {
		d, errv := requireDisposableStack(this, async, label, "defer")
		if errv != nil {
			return errv
		}
		if d.Disposed {
			return disposedRef("defer")
		}
		if len(args) < 1 || !object.IsCallable(args[0]) {
			return object.NewTypeError("defer: onDispose must be callable")
		}
		onDispose := args[0]
		d.PushResource(func() object.Value {
			return object.CallFunction(onDispose, object.UndefinedSingleton)
		})
		return object.UndefinedSingleton
	})
	deferFn.SetFunctionLength(1)
	proto.SetBuiltinProperty("defer", deferFn)

	// ---- use(value) ----
	use := object.NewBuiltinMethod("use", func(this object.Value, args ...object.Value) object.Value {
		d, errv := requireDisposableStack(this, async, label, "use")
		if errv != nil {
			return errv
		}
		if d.Disposed {
			return disposedRef("use")
		}
		value := object.Value(object.UndefinedSingleton)
		if len(args) > 0 {
			value = args[0]
		}
		if errv := addResourceFromValue(d, value, async); errv != nil {
			return errv
		}
		return value
	})
	use.SetFunctionLength(1)
	proto.SetBuiltinProperty("use", use)

	// ---- move() ----
	move := object.NewBuiltinMethod("move", func(this object.Value, args ...object.Value) object.Value {
		d, errv := requireDisposableStack(this, async, label, "move")
		if errv != nil {
			return errv
		}
		if d.Disposed {
			return disposedRef("move")
		}
		resources := d.DrainResources()
		d.Disposed = true
		// 规范 move 第 4 步: OrdinaryCreateFromConstructor(%DisposableStack%,
		// "%DisposableStack.prototype%") —— 新栈原型恒为内建原型, 即便在
		// 派生类实例上调用 (assert: !(stack2 instanceof MyDisposableStack))。
		// 传 nil 让实例回落到 GetDisposableStackProto() 默认原型。
		var nd *object.DisposableStack
		if async {
			nd = object.NewAsyncDisposableStack(nil)
		} else {
			nd = object.NewDisposableStack(nil)
		}
		nd.RestoreResources(resources)
		return nd
	})
	move.SetFunctionLength(0)
	proto.SetBuiltinProperty("move", move)

	// ---- dispose() / disposeAsync() ----
	if async {
		disposeAsync := object.NewBuiltinMethod("disposeAsync", func(this object.Value, args ...object.Value) object.Value {
			d := object.AsDisposableStack(this)
			p := object.NewPromise()
			if d == nil || !d.Async {
				p.Reject(object.NewTypeError("disposeAsync: incompatible receiver"))
				return p
			}
			if d.Disposed {
				// 已 disposed 也要异步结算 (让出微任务), 与规范一致。
				object.EnqueuePromiseJob(func() { p.Resolve(object.UndefinedSingleton) })
				return p
			}
			d.Disposed = true
			drainDisposeAsync(d, p)
			return p
		})
		disposeAsync.SetFunctionLength(0)
		proto.SetBuiltinProperty("disposeAsync", disposeAsync)
		// @@asyncDispose / @@dispose 指向对应方法, 描述符 writable:true (规范要求)。
		proto.DefineOwnSymbolProperty(object.SymbolAsyncDispose(),
			object.BuiltinSymbolMethodProperty(disposeAsync))
	} else {
		dispose := object.NewBuiltinMethod("dispose", func(this object.Value, args ...object.Value) object.Value {
			d, errv := requireDisposableStack(this, false, label, "dispose")
			if errv != nil {
				return errv
			}
			if d.Disposed {
				return object.UndefinedSingleton
			}
			d.Disposed = true
			if errv := drainDispose(d); errv != nil {
				return errv
			}
			return object.UndefinedSingleton
		})
		dispose.SetFunctionLength(0)
		proto.SetBuiltinProperty("dispose", dispose)
		// @@dispose 指向 dispose, 描述符 writable:true (规范要求)。
		proto.DefineOwnSymbolProperty(object.SymbolDispose(),
			object.BuiltinSymbolMethodProperty(dispose))
	}

	// ---- disposed getter ----
	getter := object.NewBuiltinMethod("get disposed", func(this object.Value, args ...object.Value) object.Value {
		d := object.AsDisposableStack(this)
		if d == nil || d.Async != async {
			return object.NewTypeError("get disposed: incompatible receiver")
		}
		if d.Disposed {
			return object.TrueSingleton
		}
		return object.FalseSingleton
	})
	getter.SetFunctionLength(0)
	proto.DefineBuiltinAccessor("disposed", getter, nil)

	// ---- @@toStringTag ----
	setToStringTag(proto, label)

	// ---- 构造器本体 ----
	ctor := object.NewBuiltin(label, func(args ...object.Value) object.Value {
		// 规范 DisposableStack ( ): "If NewTarget is undefined, throw a
		// TypeError exception." 普通调用时 constructCallDepth=0。
		if !object.IsConstructCall() {
			return object.NewTypeError("%s is not a function", label)
		}
		// GetPrototypeFromConstructor(new.target, "%...prototype%"):
		// 直接 new 时 new.target 是内建自身; 子类 super() / 自定义 newTarget
		// 时取 new.target.prototype。非对象时回落到内建默认原型 (nil)。
		var instProto object.Value
		if nt := object.PendingConstructTarget(); nt != nil {
			if p, found := nt.GetProperty("prototype"); found && object.IsObjectValue(p) {
				instProto = p
			}
		}
		if async {
			return object.NewAsyncDisposableStack(instProto)
		}
		return object.NewDisposableStack(instProto)
	})
	ctor.SetFunctionLength(0)
	ctor.RequiresNew = true
	setCtorPrototype(ctor, proto)
	proto.SetBuiltinProperty("constructor", ctor)
	if async {
		object.SetAsyncDisposableStackProto(proto)
	} else {
		object.SetDisposableStackProto(proto)
	}
	env.Declare(label, ctor, false)
}

// setupDisposables 由 SetupGlobals 调用。
func setupDisposables(env *runtime.Environment) {
	setupDisposableStack(env, false)
	setupDisposableStack(env, true)
}
