package stdlib

import (
	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// setupIteratorGlobal 注册 ES2025/ES2026 Iterator 全局对象。
//
// 规范要点 (rFXXbq 批次对齐):
//   - Iterator 是抽象构造器: 普通调用抛 TypeError; new Iterator() /
//     class X extends Iterator 的 super() 合法, 得到带 Iterator.prototype
//     原型、自有 next: undefined 的普通对象 (RequiresNew + 构造窗口判定);
//   - Iterator.prototype 挂全部 helper 方法 (规范语义工厂在
//     object.IteratorHelperMethod), 外加 @@iterator / @@toStringTag /
//     @@dispose;
//   - Iterator.from 包装任意 (类) 迭代器, return() 转发到底层。
func setupIteratorGlobal(reg *object.RealmRegistry) *object.BuiltinFunction {
	var fn *object.BuiltinFunction
	fn = object.NewBuiltin("Iterator", func(args ...object.Value) object.Value {
		// 27.5.1 Iterator ( ): "If NewTarget is undefined or the active
		// function object, throw a TypeError" —— 直接调用与直接
		// new Iterator() 都非法, 只有子类 super() / Reflect.construct
		// (自定义 newTarget) 合法。OP_NEW / invokeWithThis 在构造窗口
		// 内置 pendingConstructTarget 供判定。
		if !object.IsConstructCall() {
			return object.NewTypeError("Iterator is not a function")
		}
		if nt := object.PendingConstructTarget(); nt == nil || nt == object.Value(fn) {
			return object.NewTypeError("Iterator: abstract class, new.target must be a subclass")
		}
		// OrdinaryCreateFromConstructor(NewTarget, "%Iterator.prototype%"):
		// 默认原型取 Iterator.prototype; extends Iterator 的 super() 路径
		// 由 vm (invokeWithThis) 按派生类 prototype 覆盖实例原型。
		o := object.NewObject()
		if p := object.GetIteratorProto(); p != nil {
			o.Proto = p
		}
		return o
	})
	fn.RequiresNew = true

	// Iterator.from(iterableOrIterator): 返回包装迭代器。
	fromFn := object.NewBuiltin("from", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewTypeError("Iterator.from requires an argument")
		}
		o := args[0]
		if _, isJI := o.(*object.JSIterator); isJI {
			return o // 已是增强迭代器
		}
		// 规范: 有 @@iterator 方法 → GetIterator; 否则要求可调用 next。
		// Iterate 覆盖 Array/String/Map/Set/用户对象 (含符号键协议)。
		if next, ok := object.Iterate(o); ok {
			var it *object.JSIterator
			it = &object.JSIterator{Name: "Iterator", NextFn: func() (object.Value, bool) {
				v, done := next()
				if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
					it.PendingErr = ev
					return object.UndefinedSingleton, true
				}
				if done {
					it.MarkExhausted()
				}
				if v == nil {
					v = object.UndefinedSingleton
				}
				return v, done
			}}
			// return() 转发到底层 (get-return-method-when-call-return)。
			it.ReturnHook = func() object.Value { return object.CloseIterator(o) }
			return it
		}
		next, found := o.GetProperty("next")
		if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
			return ev
		}
		if !found || !object.IsCallable(next) {
			return object.NewTypeError("Iterator.from: %s is not an iterator", toStr(args[0]))
		}
		var it *object.JSIterator
		it = &object.JSIterator{Name: "Iterator", NextFn: func() (object.Value, bool) {
			r := object.CallFunction(next, o)
			if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
				it.PendingErr = ev
				return object.UndefinedSingleton, true
			}
			res, ok := r.(*object.Object)
			if !ok {
				it.PendingErr = object.NewTypeError("Iterator.from: next() must return an object")
				return object.UndefinedSingleton, true
			}
			if dv, found := res.GetProperty("done"); found {
				if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
					it.PendingErr = ev
					return object.UndefinedSingleton, true
				}
				if b, isB := dv.(*object.Boolean); isB && b.Value {
					it.MarkExhausted()
					return object.UndefinedSingleton, true
				}
			} else if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
				it.PendingErr = ev
				return object.UndefinedSingleton, true
			}
			if vv, found := res.GetProperty("value"); found {
				if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
					it.PendingErr = ev
					return object.UndefinedSingleton, true
				}
				if vv != nil {
					return vv, false
				}
			} else if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
				it.PendingErr = ev
				return object.UndefinedSingleton, true
			}
			return object.UndefinedSingleton, false
		}}
		// return() 转发到底层 (get-return-method-when-call-return)。
		it.ReturnHook = func() object.Value { return object.CloseIterator(o) }
		return it
	})
	fromFn.SetFunctionLength(1)
	fromFn.NotConstructable = true // from/non-constructible: Iterator.from 无 [[Construct]]
	fn.SetProperty("from", fromFn)

	// ES2026 Iterator.concat(...iterables) — 顺序拼接（规范 27.1.3.1）：
	// 调用时只校验每个实参是 Object 并 GetMethod(@@iterator)（不调用、不打开
	// 迭代器）；步进到某个 iterable 时才调用其 [[OpenMethod]] 创建内部迭代器，
	// 内部迭代器 done 后再推进下一个；步进抛错不关闭当前迭代器，立即完成。
	type concatRec struct {
		iterable   object.Value
		openMethod object.Value
	}
	concatFn := object.NewBuiltin("concat", func(args ...object.Value) object.Value {
		sym := object.GetGlobalSymbol("Symbol.iterator")
		if sym == nil {
			return object.NewTypeError("Iterator.concat: Symbol.iterator unavailable")
		}
		recs := make([]concatRec, 0, len(args))
		for _, item := range args {
			if item == nil || !object.IsObjectLike(item) {
				return object.NewTypeError("Iterator.concat: argument is not an object")
			}
			method, errv := zipGetSymbolMethod(item, sym)
			if errv != nil {
				return errv
			}
			if method == nil {
				return object.NewTypeError("Iterator.concat: argument is not iterable")
			}
			recs = append(recs, concatRec{iterable: item, openMethod: method})
		}
		idx := 0
		var inner object.Value
		var innerNext object.Value
		var it *object.JSIterator
		fail := func(errv object.Value) (object.Value, bool) {
			it.PendingErr = errv
			return object.UndefinedSingleton, true
		}
		it = &object.JSIterator{Name: "Iterator Helper", IsHelper: true, NextFn: func() (object.Value, bool) {
			for {
				if inner == nil {
					if idx >= len(recs) {
						it.MarkExhausted()
						return object.UndefinedSingleton, true
					}
					rec := recs[idx]
					iter := object.CallFunction(rec.openMethod, rec.iterable)
					if thr := callbackThrown(); thr != nil {
						return fail(thr)
					}
					if iter == nil || !object.IsObjectLike(iter) {
						return fail(object.NewTypeError("Iterator.concat: @@iterator must return an object"))
					}
					nextV, errv := zipGetStrProp(iter, "next")
					if errv != nil {
						return fail(errv)
					}
					inner = iter
					innerNext = nextV
				}
				if !object.IsCallable(innerNext) {
					return fail(object.NewTypeError("Iterator.concat: next is not a function"))
				}
				res := object.CallFunction(innerNext, inner)
				if thr := callbackThrown(); thr != nil {
					return fail(thr)
				}
				if res == nil || !object.IsObjectLike(res) {
					return fail(object.NewTypeError("Iterator.concat: next() must return an object"))
				}
				doneV, errv := zipGetStrProp(res, "done")
				if errv != nil {
					return fail(errv)
				}
				if doneV != nil && doneV.IsTruthy() {
					inner = nil
					innerNext = nil
					idx++
					continue
				}
				val, errv := zipGetStrProp(res, "value")
				if errv != nil {
					return fail(errv)
				}
				if val == nil {
					val = object.UndefinedSingleton
				}
				return val, false
			}
		}}
		// return() 转发语义：只转发到当前正在使用的内部迭代器一次；
		// 未开始/已耗尽/已因 abrupt completion 完成时不转发。
		it.ReturnHook = func() object.Value {
			if inner == nil {
				return nil
			}
			rec := &zipIterRec{obj: inner, nextFn: innerNext}
			inner = nil
			innerNext = nil
			tv, isT := zipCloseOne(rec, nil, false)
			if isT {
				return tv
			}
			return nil
		}
		return it
	})
	concatFn.NotConstructable = true
	fn.SetProperty("concat", concatFn)

	setupZipMethods(fn)

	proto := object.NewObject()
	setCtorPrototype(fn, proto)
	// Iterator.prototype.constructor 是访问器 (getter 返回 %Iterator%,
	// setter 为 SetterThatIgnoresPrototypeProperties), 不是数据属性
	// (constructor/prop-desc.js + constructor/weird-setter.js)。
	weirdSetter := func(home object.Value, name string, sym *object.Symbol) object.Value {
		return object.NewBuiltinMethod("set", func(this object.Value, args ...object.Value) object.Value {
			if !object.IsObjectLike(this) {
				return object.NewTypeError("Iterator.prototype setter called on non-object")
			}
			if this == home {
				return object.NewTypeError("Cannot assign to read only property on Iterator.prototype")
			}
			v := object.Value(object.UndefinedSingleton)
			if len(args) > 0 && args[0] != nil {
				v = args[0]
			}
			o, ok := this.(*object.Object)
			if !ok {
				return object.NewTypeError("Iterator.prototype setter: unsupported receiver")
			}
			if sym != nil {
				if _, exists := o.GetSymbolPropertyDescriptor(sym); !exists {
					o.DefineOwnSymbolProperty(sym, object.DataProperty(v))
					return object.UndefinedSingleton
				}
				o.SetSymbolProperty(sym, v)
				return object.UndefinedSingleton
			}
			if _, exists := o.OwnDescriptor(name); !exists {
				o.DefineOwnProperty(name, object.DataProperty(v))
				return object.UndefinedSingleton
			}
			o.SetProperty(name, v)
			return object.UndefinedSingleton
		})
	}
	proto.DefineBuiltinAccessor("constructor",
		object.NewBuiltinMethod("get constructor", func(this object.Value, args ...object.Value) object.Value {
			return fn
		}),
		weirdSetter(proto, "constructor", nil))
	setRealmIteratorProto(reg, proto)

	// 实例直接原型 (中间层): 其 [[Prototype]] = Iterator.prototype。
	// 规范中各内建迭代器有独立原型且其原型是 Iterator.prototype,
	// 这一层保证 `Object.getPrototypeOf(Object.getPrototypeOf([][Symbol.iterator]()))`
	// 恰为 Iterator.prototype。
	instanceProto := object.NewObject()
	instanceProto.Proto = proto
	if reg == nil {
		object.SetIteratorInstanceProto(instanceProto)
	}

	// %IteratorHelperPrototype% (规范 27.1.2.1): Iterator helper 与
	// Iterator.concat/zip 返回值的直接原型, [[Prototype]] 为
	// Iterator.prototype, 自带 next/return 与 @@toStringTag "Iterator Helper"。
	helperProto := object.NewObject()
	helperProto.Proto = proto
	helperProto.SetBuiltinProperty("next", object.IteratorHelperNextMethod())
	helperProto.SetBuiltinProperty("return", object.IteratorHelperReturnMethod())
	if helperTagSym := object.GetGlobalSymbol("Symbol.toStringTag"); helperTagSym != nil {
		helperProto.DefineOwnSymbolProperty(helperTagSym, object.PropertyDescriptor{
			Value:        object.NewString("Iterator Helper"),
			Configurable: true,
		})
	}
	object.SetIteratorHelperProto(helperProto)

	// helper 方法: 规范语义工厂 (object.IteratorHelperMethod)。
	for _, name := range object.IteratorHelperNames() {
		proto.SetBuiltinProperty(name, object.IteratorHelperMethod(name))
	}

	// Iterator.prototype[Symbol.iterator]: 返回 this。描述符为方法属性
	// { writable: true, enumerable: false, configurable: true }。
	iterSym := object.GetGlobalSymbol("Symbol.iterator")
	if iterSym != nil {
		object.SetWellKnownSymbolMethod(proto, iterSym,
			object.NewBuiltinMethod("[Symbol.iterator]", func(this object.Value, args ...object.Value) object.Value {
				return this
			}))
	}

	// Iterator.prototype[Symbol.toStringTag]: 访问器
	// { get: 恒返回 "Iterator", set: weird setter, enumerable: false,
	//   configurable: true }。
	if tagSym := object.GetGlobalSymbol("Symbol.toStringTag"); tagSym != nil {
		proto.DefineSymbolAccessorNonEnumerable(tagSym,
			object.NewBuiltinMethod("get [Symbol.toStringTag]", func(this object.Value, args ...object.Value) object.Value {
				return object.NewString("Iterator")
			}),
			weirdSetter(proto, "", tagSym))
	}

	// Iterator.prototype[Symbol.dispose] (ES2026 explicit resource mgmt):
	// GetMethod(this, "return"); 非 undefined 则调用, 返回 undefined。
	// 描述符为方法属性 (writable: true, enumerable: false, configurable: true)。
	if disposeSym := object.GetGlobalSymbol("Symbol.dispose"); disposeSym != nil {
		object.SetWellKnownSymbolMethod(proto, disposeSym,
			object.NewBuiltinMethod("[Symbol.dispose]", func(this object.Value, args ...object.Value) object.Value {
				if !object.IsObjectLike(this) {
					return object.NewTypeError("Iterator.prototype[Symbol.dispose] called on non-object")
				}
				rv, found := this.GetProperty("return")
				if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
					return ev
				}
				if found && rv != nil && rv != object.UndefinedSingleton && rv != object.NullSingleton {
					if !object.IsCallable(rv) {
						return object.NewTypeError("Iterator.prototype[Symbol.dispose]: return is not a function")
					}
					object.CallFunction(rv, this)
					if ev := object.TakeThrownValue(); ev != object.UndefinedSingleton {
						return ev
					}
				}
				return object.UndefinedSingleton
			}))
	}

	return fn
}

// setupWeakRefGlobals 注册 WeakRef 与 FinalizationRegistry。
//
// 运行时对象由 Go GC 管理，解释器持有强引用链，因此无法观测"对象被
// 回收"。这里的实现保持 API 兼容: WeakRef.deref() 在目标存在时返回它；
// FinalizationRegistry 的清理回调不会自动触发 (cleanupSome 可手动触发)。
func setupWeakRefGlobals(env *runtime.Environment, reg *object.RealmRegistry) {
	// weakProto 在构造器闭包创建之后才装配, 故先声明捕获变量再赋值 ——
	// 构造 WeakRef 实例时挂上默认原型, instanceof / getPrototypeOf 才成立。
	var weakRefProto object.Value
	weakRefFn := object.NewBuiltin("WeakRef", func(args ...object.Value) object.Value {
		var target object.Value
		if len(args) > 0 {
			target = args[0]
		}
		if target != nil && !object.IsObjectValue(target) {
			return object.NewTypeError("WeakRef: target must be an object, got %s", toStr(target))
		}
		wr := object.NewWeakRef(target)
		if weakRefProto != nil {
			wr.SetProto(weakRefProto)
			if nt := object.PendingConstructTarget(); nt != nil {
				if ctor, ok := nt.(interface{ GetProperty(string) (object.Value, bool) }); ok {
					if pv, found := ctor.GetProperty("prototype"); found && object.IsObjectValue(pv) {
						wr.SetProto(pv)
					}
				}
			}
		}
		return wr
	})
	// WeakRef.prototype: 实例的 deref 是虚拟属性 (object.WeakRef.GetProperty),
	// 但 %WeakRef.prototype% 上此前没有可见的函数对象 —— WeakRef.prototype.deref
	// === undefined (T4 r8DmKW: not-a-constructor 族)。这里补注册。
	weakProto := object.NewObjectWithProto(realmObjProto(reg))
	weakRefProto = weakProto
	weakProto.SetBuiltinProperty("constructor", weakRefFn)
	weakProto.SetBuiltinProperty("deref", object.NewBuiltinMethod("deref", func(this object.Value, args ...object.Value) object.Value {
		wr, ok := this.(*object.WeakRef)
		if !ok {
			return object.NewTypeError("Method WeakRef.prototype.deref called on incompatible receiver")
		}
		if wr.Target == nil {
			return object.UndefinedSingleton
		}
		return wr.Target
	}))
	setCtorPrototype(weakRefFn, weakProto)
	env.Declare("WeakRef", weakRefFn, false)

	regFn := object.NewBuiltin("FinalizationRegistry", func(args ...object.Value) object.Value {
		var cleanup object.Value = object.UndefinedSingleton
		if len(args) > 0 {
			cleanup = args[0]
		}
		if cleanup != object.UndefinedSingleton && !object.IsCallable(cleanup) {
			return object.NewTypeError("FinalizationRegistry: cleanup callback must be a function")
		}
		return object.NewFinalizationRegistry(cleanup)
	})
	// FinalizationRegistry.prototype: register/unregister 同为虚拟属性,
	// 补注册到 %FinalizationRegistry.prototype% (T4 r8DmKW)。
	regProto := object.NewObjectWithProto(realmObjProto(reg))
	regProto.SetBuiltinProperty("constructor", regFn)
	regProto.SetBuiltinProperty("register", object.NewBuiltinMethod("register", func(this object.Value, args ...object.Value) object.Value {
		reg, ok := this.(*object.FinalizationRegistry)
		if !ok {
			return object.NewTypeError("Method FinalizationRegistry.prototype.register called on incompatible receiver")
		}
		if len(args) == 0 || !object.IsObjectValue(args[0]) {
			return object.NewTypeError("FinalizationRegistry.register: target must be an object")
		}
		var held object.Value = object.UndefinedSingleton
		if len(args) > 1 {
			held = args[1]
		}
		token := args[0]
		if len(args) > 2 && args[2] != object.UndefinedSingleton {
			if !object.IsObjectValue(args[2]) {
				return object.NewTypeError("FinalizationRegistry.register: unregister token must be an object")
			}
			token = args[2]
		}
		reg.Register(args[0], held, token)
		return object.UndefinedSingleton
	}))
	regProto.SetBuiltinProperty("unregister", object.NewBuiltinMethod("unregister", func(this object.Value, args ...object.Value) object.Value {
		reg, ok := this.(*object.FinalizationRegistry)
		if !ok {
			return object.NewTypeError("Method FinalizationRegistry.prototype.unregister called on incompatible receiver")
		}
		if len(args) == 0 || !object.IsObjectValue(args[0]) {
			return object.NewTypeError("FinalizationRegistry.unregister: token must be an object")
		}
		return object.NewBoolean(reg.Unregister(args[0]))
	}))
	setCtorPrototype(regFn, regProto)
	env.Declare("FinalizationRegistry", regFn, false)
}

// setupGlobalThis 注册 globalThis —— 由全局环境背书的对象。
// 读写 globalThis.x 即读写全局绑定。
//
// [[Prototype]] 指向 %Object.prototype%: 使 globalThis.hasOwnProperty /
// toString / valueOf 等方法可达 (规范里全局对象的原型链含 Object.prototype)。
func setupGlobalThis(env *runtime.Environment, reg *object.RealmRegistry) {
	g := object.NewGlobalObject(env)
	g.Proto = realmObjProto(reg)
	env.Declare("globalThis", g, false)
}
