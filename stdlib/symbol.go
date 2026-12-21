package stdlib

import (
	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// setupSymbolFunction 设置 Symbol() 调用函数。
// 在 JS 中 Symbol() 是函数而非构造器，不能用 new 调用。
func setupSymbolFunction(env *runtime.Environment, reg *object.RealmRegistry) {
	// Symbol(description): 参数按规范 ToString(description) 转换 (Symbol
	// 参数抛 TypeError, 对象走 ToPrimitive(string) 且钩子异常原样传播);
	// description 为 undefined 时 [[Description]] 是 undefined (与
	// Symbol('') 的空串描述区分, description getter 依赖这一区别)。
	var symbolFn *object.BuiltinFunction
	symbolFn = object.NewBuiltin("Symbol", func(args ...object.Value) object.Value {
		// 规范 20.4.1.1 step 1: NewTarget 不为 undefined 时抛 TypeError。
		// Symbol 函数对象本身有 [[Construct]] (isConstructor(Symbol) 为 true),
		// 只是经 new / super() 调用时函数体抛 TypeError —— 不能用
		// NotConstructable 标记 (那会让 isConstructor(Symbol) 变成 false)。
		// RequiresNew 仅用于让 VM 在经 new 调用时开启构造窗口;
		// 这里再核对 pending target 是本函数 (或派生构造器的 new.target,
		// 即 super() 到 Symbol), 避免 new Promise(() => Symbol()) 这类
		// 嵌套普通调用被外层构造窗口误伤。
		if object.IsConstructCall() {
			target := object.PendingConstructTarget()
			if target == symbolFn {
				return object.NewTypeError("Symbol is not a constructor")
			}
			if _, isClosure := target.(*object.Closure); isClosure {
				// class X extends Symbol {} 的 super() (new.target 是派生构造器)
				return object.NewTypeError("Symbol is not a constructor")
			}
		}
		if len(args) == 0 || args[0] == nil || isUndefinedValue(args[0]) {
			return object.NewSymbolUndefinedDescription()
		}
		desc, errv := errorValueToString(args[0])
		if errv != nil {
			return errv
		}
		return object.NewSymbol(desc)
	})
	symbolFn.RequiresNew = true
	symbolFn.SetFunctionLength(0)

	// Symbol.for(key): 全局 Symbol 注册表。key 按规范 ToString(key) 转换。
	forFn := object.NewBuiltin("for", func(args ...object.Value) object.Value {
		key := "undefined"
		if len(args) > 0 && args[0] != nil {
			s, errv := errorValueToString(args[0])
			if errv != nil {
				return errv
			}
			key = s
		}
		return object.GetGlobalSymbol(key)
	})
	forFn.SetFunctionLength(1)
	symbolFn.DefineOwn("for", object.BuiltinProperty(forFn))

	// Symbol.keyFor(sym): 参数必须是 Symbol 原始值 (包装对象也不行),
	// 否则抛 TypeError。
	keyForFn := object.NewBuiltin("keyFor", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewTypeError("Symbol.keyFor requires that 'sym' be a Symbol")
		}
		sym, ok := args[0].(*object.Symbol)
		if !ok {
			return object.NewTypeError("Symbol.keyFor requires that 'sym' be a Symbol")
		}
		if key, found := object.KeyForSymbol(sym); found {
			return object.NewString(key)
		}
		return object.UndefinedSingleton
	})
	keyForFn.SetFunctionLength(1)
	symbolFn.DefineOwn("keyFor", object.BuiltinProperty(keyForFn))

	// Well-known symbols: 规范 20.4.2.x 的属性描述符一律是
	// { [[Writable]]: false, [[Enumerable]]: false, [[Configurable]]: false }。
	// 必须走 DefineOwn + BuiltinConstProperty —— SetProperty 会把它们定义成
	// 可写可配置, Symbol/*/prop-desc.js 逐位比对描述符时失败。
	// 必须走 GetGlobalSymbol 注册表 (而非 NewSymbol): 引擎内部
	// (GetIterable / 迭代协议) 与 JS 侧 Symbol.iterator 必须是同一
	// Symbol 实例, 否则 SymbolProperties 按 ID 存储后互查不到。
	wellKnown := []struct {
		name string
		sym  *object.Symbol
	}{
		{"iterator", object.GetGlobalSymbol("Symbol.iterator")},
		{"asyncIterator", object.GetGlobalSymbol("Symbol.asyncIterator")},
		{"toPrimitive", object.GetGlobalSymbol("Symbol.toPrimitive")},
		{"toStringTag", object.GetGlobalSymbol("Symbol.toStringTag")},
		{"hasInstance", object.GetGlobalSymbol("Symbol.hasInstance")},
		{"species", object.GetGlobalSymbol("Symbol.species")},
		{"match", object.GetGlobalSymbol("Symbol.match")},
		{"replace", object.GetGlobalSymbol("Symbol.replace")},
		{"search", object.GetGlobalSymbol("Symbol.search")},
		{"split", object.GetGlobalSymbol("Symbol.split")},
		{"isConcatSpreadable", object.GetGlobalSymbol("Symbol.isConcatSpreadable")},
		{"unscopables", object.GetGlobalSymbol("Symbol.unscopables")},
		{"matchAll", object.GetGlobalSymbol("Symbol.matchAll")},
		// ES2023 explicit resource management: using / await using 的释放协议键。
		// 与其它 well-known symbol 一样必须走 GetGlobalSymbol 注册表 ——
		// VM 的 OP_DISPOSE_ADD/EXIT 按同一实例取方法。
		{"dispose", object.SymbolDispose()},
		{"asyncDispose", object.SymbolAsyncDispose()},
	}
	for _, wk := range wellKnown {
		symbolFn.DefineOwn(wk.name, object.BuiltinConstProperty(wk.sym))
	}

	// ===== %Symbol.prototype% =====
	// Symbol 原始值没有自有属性: 属性访问 (含 @@toStringTag) 一律沿这个
	// 原型对象查找。规范里它携带 @@toStringTag = "Symbol"，因此
	// Object.prototype.toString.call(Symbol('x')) === "[object Symbol]"，
	// 而 `delete Symbol.prototype[Symbol.toStringTag]` 之后回落 "[object Object]"。
	symbolProto := object.NewObjectWithProto(realmObjProto(reg))
	symbolProto.SetBuiltinProperty("constructor", symbolFn)
	// Symbol.prototype.toString / valueOf (ES2024 20.4.3.3 / 20.4.3.4)。
	// toString 同时是 Symbol 原始值经隐式装箱取到的方法。
	symbolProto.SetBuiltinProperty("toString", object.NewBuiltinMethod("toString", func(this object.Value, args ...object.Value) object.Value {
		if sym, ok := thisSymbolValue(this); ok {
			return object.NewString(sym.Inspect())
		}
		return object.NewTypeError("Symbol.prototype.toString requires that 'this' be a Symbol")
	}))
	symbolProto.SetBuiltinProperty("valueOf", object.NewBuiltinMethod("valueOf", func(this object.Value, args ...object.Value) object.Value {
		if sym, ok := thisSymbolValue(this); ok {
			return sym
		}
		return object.NewTypeError("Symbol.prototype.valueOf requires that 'this' be a Symbol")
	}))
	// ES2024 20.4.3.2 %Symbol.prototype%[description]: 只读访问器,
	// { enumerable: false, configurable: true }。this 非 Symbol/包装对象
	// 抛 TypeError; [[Description]] 为 undefined (Symbol()/Symbol(undefined))
	// 返回 undefined, Symbol('') 返回空串。此前把 Description == "" 一律
	// 当作 undefined, 导致 Symbol('').description 返回 undefined。
	symbolProto.DefineBuiltinAccessor("description",
		object.NewBuiltinMethod("get description", func(this object.Value, args ...object.Value) object.Value {
			sym, ok := thisSymbolValue(this)
			if !ok {
				return object.NewTypeError("Symbol.prototype.description requires that 'this' be a Symbol")
			}
			if !sym.HasDescription {
				return object.UndefinedSingleton
			}
			return object.NewString(sym.Description)
		}), nil)
	setToStringTag(symbolProto, "Symbol")
	setCtorPrototype(symbolFn, symbolProto)
	setRealmSymbolProto(reg, symbolProto)

	env.Declare("Symbol", symbolFn, false)
}

// thisSymbolValue 实现规范 thisSymbolValue(value): 接受 Symbol 原始值或
// Symbol 包装对象 (Object(Symbol())), 其余返回 false。
func thisSymbolValue(v object.Value) (*object.Symbol, bool) {
	if s, ok := v.(*object.Symbol); ok {
		return s, true
	}
	if w, ok := v.(*object.PrimitiveObject); ok {
		if s, ok := w.Primitive.(*object.Symbol); ok {
			return s, true
		}
	}
	return nil, false
}
