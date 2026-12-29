package vm

import (
	"fmt"
	"strings"

	"github.com/14752222/Gox/ast"
	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/tools/tstransform"
)

// deferredNamespaceState 承载 `import defer * as ns from "..."` 的延迟语义。
//
// 规范里模块命名空间是 exotic object: [[Deferred]] 为真时, 大部分内部方法要先
// EvaluateSync 目标模块, 只有符号键与 "then" 走 OrdinaryGet (避免把 thenable
// 探测当成求值触发)。Gox 没有独立命名空间对象类型, 这里用 Proxy + 空 target
// 实现同一组分发: target 一开始就是不可扩展、原型为 null 的对象, 首次触发时
// 才把真正 buildNamespace 的属性拷进去。
type deferredNamespaceState struct {
	vm         *VM
	spec       string // 原始说明符, 仅用于报错
	absPath    string // 解析后的绝对路径, 触发时直接用它命中模块缓存
	attrs      []ast.ImportAttribute
	target     *object.Object
	evaluated  bool
	evaluating bool
	failure    object.Value // 非 nil 表示求值失败, 后续触碰重抛同一错误
}

// newDeferredNamespace 为一个 defer import 建延迟命名空间。
//
// 返回 (namespace, error): error 非 nil 表示**链接期**就要失败 (路径解析或
// 模块源码编译错误), 调用方应像普通 OP_IMPORT 一样把它抛出去。
//
// 顶层 await 的模块是规范明确的例外: InnerModuleEvaluation 会沿 defer 边
// GatherAsynchronousTransitiveDependencies, 即使本体延迟, 异步依赖也要在
// 加载期求值。这里保守处理直接带 TLA 的模块 —— 立刻走原 loadModuleFile,
// 返回普通命名空间, 保持既有 TLA 用例通过。
func (vm *VM) newDeferredNamespace(spec string) (object.Value, error) {
	realSpec, attrs := ast.DecodeModuleSpecifier(spec)
	if err := validateModuleAttributes(attrs); err != nil {
		return nil, err
	}
	absPath, err := vm.resolveModule(realSpec)
	if err != nil {
		return nil, err
	}
	attrSuffix := ""
	if i := strings.IndexByte(spec, ast.ModuleSpecAttrSep[0]); i >= 0 {
		attrSuffix = spec[i:]
	}
	nsKey := absPath + attrSuffix
	// 同一模块的延迟命名空间恒等 (静态 import defer / 动态 import.defer /
	// 跨模块 re-export): 首次创建后缓存, 后续直接返回同一 Proxy。
	if vm.deferredNamespaces != nil {
		if cached, ok := vm.deferredNamespaces[nsKey]; ok {
			return cached, nil
		}
	} else {
		vm.deferredNamespaces = map[string]object.Value{}
	}

	// 预编译一次只为两件事: 提前暴露源码语法错误 + 探测 TLA。
	// 真正的执行仍在首次触发时进行 (loadModuleFile 会再编译一次; defer
	// import 数量少, 这点重复开销换来语义正确是划算的)。
	code, compileErr := vm.moduleSourceForProbe(absPath)
	if compileErr != nil {
		return nil, compileErr
	}
	hasTLA, probeErr := vm.probeDeferredGraph(absPath, code, map[string]bool{})
	if probeErr != nil {
		return nil, probeErr
	}
	if hasTLA {
		mod, err := vm.loadModuleFile(spec, absPath, attrs)
		if err != nil {
			return nil, err
		}
		ns := mod.buildNamespace(nil)
		vm.deferredNamespaces[nsKey] = ns
		return ns, nil
	}

	target := object.NewObjectWithProto(nil)
	target.Extensible = false // namespace exotic object 恒不可扩展
	// 延迟命名空间恒自有 @@toStringTag = "Deferred Module" (不可写/不可枚举/
	// 不可配置), 求值后拷贝导出属性时必须保留它而不是覆盖成 "Module"。
	target.DefineOwnSymbolProperty(object.GetGlobalSymbol("Symbol.toStringTag"), object.PropertyDescriptor{
		Value:        object.NewString("Deferred Module"),
		Writable:     false,
		Enumerable:   false,
		Configurable: false,
	})
	st := &deferredNamespaceState{
		vm:      vm,
		spec:    spec,
		absPath: absPath,
		attrs:   attrs,
		target:  target,
	}
	handler := object.NewObject()
	handler.SetBuiltinProperty("get", object.NewBuiltin("get", func(args ...object.Value) object.Value {
		key := args[1]
		if sym, ok := key.(*object.Symbol); ok {
			return st.ordinarySymbolGet(sym, args[2])
		}
		if name, ok := key.(*object.String); ok && name.Value == "then" {
			return st.ordinaryGet("then", args[2])
		}
		if errVal := st.ensure(); errVal != nil {
			return errVal
		}
		if name, ok := key.(*object.String); ok {
			return st.ordinaryGet(name.Value, args[2])
		}
		return object.UndefinedSingleton
	}))
	handler.SetBuiltinProperty("has", object.NewBuiltin("has", func(args ...object.Value) object.Value {
		key := args[1]
		if sym, isSym := key.(*object.Symbol); isSym {
			return object.NewBoolean(st.target.HasOwnSymbolProperty(sym))
		}
		if name, ok := key.(*object.String); ok && name.Value == "then" {
			return object.NewBoolean(false)
		}
		if errVal := st.ensure(); errVal != nil {
			return errVal
		}
		if name, ok := key.(*object.String); ok && st.target.HasOwn(name.Value) {
			return object.NewBoolean(true)
		}
		return object.NewBoolean(false)
	}))
	handler.SetBuiltinProperty("ownKeys", object.NewBuiltin("ownKeys", func(args ...object.Value) object.Value {
		if errVal := st.ensure(); errVal != nil {
			return errVal
		}
		keys := st.target.OwnKeys()
		syms := st.target.SymbolKeys()
		elems := make([]object.Value, 0, len(keys)+len(syms))
		for _, k := range keys {
			elems = append(elems, object.NewString(k))
		}
		for _, sym := range syms {
			elems = append(elems, sym)
		}
		return object.NewArray(elems)
	}))
	handler.SetBuiltinProperty("getOwnPropertyDescriptor", object.NewBuiltin("getOwnPropertyDescriptor", func(args ...object.Value) object.Value {
		key := args[1]
		if sym, isSym := key.(*object.Symbol); isSym {
			if desc, found := st.target.GetSymbolPropertyDescriptor(sym); found {
				return deferredDescriptorObject(desc)
			}
			return object.UndefinedSingleton
		}
		if name, ok := key.(*object.String); ok && name.Value == "then" {
			return object.UndefinedSingleton
		}
		if errVal := st.ensure(); errVal != nil {
			return errVal
		}
		if name, ok := key.(*object.String); ok {
			if desc, found := st.target.OwnDescriptor(name.Value); found && !desc.Deleted {
				return deferredDescriptorObject(desc)
			}
		}
		return object.UndefinedSingleton
	}))
	// 以下操作按规范**不触发**求值; target 不可扩展 + 属性不可写/不可配置,
	// 因此一律拒绝写入/删除/换原型即可 (用例均 catch 掉 TypeError)。
	handler.SetBuiltinProperty("set", object.NewBuiltin("set", func(args ...object.Value) object.Value {
		return object.NewBoolean(false)
	}))
	handler.SetBuiltinProperty("defineProperty", object.NewBuiltin("defineProperty", func(args ...object.Value) object.Value {
		key := args[1]
		if _, isSym := key.(*object.Symbol); isSym {
			return object.NewBoolean(false)
		}
		if name, ok := key.(*object.String); ok && name.Value == "then" {
			return object.NewBoolean(false)
		}
		if errVal := st.ensure(); errVal != nil {
			return errVal
		}
		return object.NewBoolean(false)
	}))
	handler.SetBuiltinProperty("deleteProperty", object.NewBuiltin("deleteProperty", func(args ...object.Value) object.Value {
		key := args[1]
		if _, isSym := key.(*object.Symbol); isSym {
			return object.NewBoolean(false)
		}
		if name, ok := key.(*object.String); ok && name.Value == "then" {
			return object.NewBoolean(false)
		}
		if errVal := st.ensure(); errVal != nil {
			return errVal
		}
		return object.NewBoolean(false)
	}))
	handler.SetBuiltinProperty("getPrototypeOf", object.NewBuiltin("getPrototypeOf", func(args ...object.Value) object.Value {
		return object.NullSingleton
	}))
	handler.SetBuiltinProperty("setPrototypeOf", object.NewBuiltin("setPrototypeOf", func(args ...object.Value) object.Value {
		if proto, ok := args[1].(*object.Null); ok && proto == object.NullSingleton {
			return object.NewBoolean(true)
		}
		return object.NewBoolean(false)
	}))
	handler.SetBuiltinProperty("isExtensible", object.NewBuiltin("isExtensible", func(args ...object.Value) object.Value {
		return object.NewBoolean(false)
	}))
	handler.SetBuiltinProperty("preventExtensions", object.NewBuiltin("preventExtensions", func(args ...object.Value) object.Value {
		return object.NewBoolean(true)
	}))

	proxy, perr := object.NewProxy(target, handler)
	if perr != nil {
		return nil, fmt.Errorf("import defer: 创建延迟命名空间失败: %v", perr)
	}
	vm.deferredNamespaces[nsKey] = proxy
	return proxy, nil
}

// moduleSourceForProbe 读出模块源码 (TS 家族先转译), 只供 defer 预编译探测用。
func (vm *VM) moduleSourceForProbe(absPath string) (string, error) {
	orig, err := osReadFile(absPath)
	if err != nil {
		return "", fmt.Errorf("Cannot find module '%s'", absPath)
	}
	if !tstransform.IsTS(absPath) {
		return string(orig), nil
	}
	res, err := tstransform.TransformCached(orig, absPath)
	if err != nil {
		return "", err
	}
	return string(res.Code), nil
}

// probeDeferredGraph 只做**链接期**检查: 解析 defer 目标及其整棵静态依赖图,
// 提前暴露路径解析错误 / 语法错误, 并报告图里是否有顶层 await。
//
// 规范 LoadRequestedModules 不因 import defer 跳过 —— 即使模块本体延迟,
// 依赖图仍要能加载 (test262: errors/resolution-error)。hasTLA 为真时走
// InnerModuleEvaluation 的 GatherAsynchronousTransitiveDependencies 例外,
// 由调用方改成加载期求值。
func (vm *VM) probeDeferredGraph(absPath, code string, seen map[string]bool) (bool, error) {
	if seen[absPath] {
		return false, nil
	}
	seen[absPath] = true
	c, err := compileSource(code, true)
	if err != nil {
		if strings.Contains(err.Error(), "SyntaxError") || strings.Contains(err.Error(), "parse error") {
			return false, &moduleSyntaxError{msg: err.Error()}
		}
		return false, err
	}
	hasTLA := c.HasTopLevelAwait()

	savedBase := vm.moduleBase
	vm.moduleBase = dirOf(absPath)
	defer func() { vm.moduleBase = savedBase }()
	for _, key := range c.StaticImports() {
		spec, _ := ast.DecodeModuleSpecifier(key)
		if _, ok := object.LookupBuiltinModule(spec); ok {
			continue
		}
		depAbs, err := vm.resolveModule(spec)
		if err != nil {
			return false, err
		}
		depCode, err := vm.moduleSourceForProbe(depAbs)
		if err != nil {
			return false, err
		}
		depTLA, err := vm.probeDeferredGraph(depAbs, depCode, seen)
		if err != nil {
			return false, err
		}
		if depTLA {
			hasTLA = true
		}
	}
	return hasTLA, nil
}

// ensure 在首次规范触发点求值目标模块, 并把真实命名空间属性拷到 proxy target。
// 失败时缓存错误值, 让后续触碰得到同一个抛出值 (规范里模块只求值一次)。
func (st *deferredNamespaceState) ensure() object.Value {
	if st.evaluated {
		return nil
	}
	if st.failure != nil {
		return st.failure
	}
	if st.evaluating {
		errVal := object.NewErrorWithName("TypeError",
			"deferred namespace is being evaluated")
		st.failure = errVal
		return errVal
	}
	st.evaluating = true
	defer func() { st.evaluating = false }()

	mod, err := st.vm.loadModuleFile(st.spec, st.absPath, st.attrs)
	if err != nil {
		st.failure = object.NewErrorWithName("Error", err.Error())
		return st.failure
	}
	if rec := mod.rec; rec != nil {
		if rec.status == moduleRejected {
			errVal := object.NewErrorWithName("Error", rec.errText)
			st.failure = errVal
			return errVal
		}
	}
	ns := mod.buildNamespace(nil)
	st.target.Extensible = true
	for _, k := range ns.OwnKeys() {
		if desc, found := ns.OwnDescriptor(k); found {
			st.target.DefineOwnProperty(k, desc)
		}
	}
	for _, sym := range ns.SymbolKeys() {
		if object.IsToStringTagSymbol(sym) {
			continue // 保留延迟命名空间自己的 "Deferred Module" 标签
		}
		if desc, found := ns.GetSymbolPropertyDescriptor(sym); found {
			st.target.DefineOwnSymbolProperty(sym, desc)
		}
	}
	st.target.Extensible = false
	st.evaluated = true
	return nil
}

func (st *deferredNamespaceState) ordinaryGet(name string, receiver object.Value) object.Value {
	if desc, found := st.target.OwnDescriptor(name); found && !desc.Deleted {
		if acc, ok := desc.Value.(*object.Accessor); ok {
			if acc.Getter != nil && object.IsCallable(acc.Getter) {
				return object.CallFunction(acc.Getter, receiver)
			}
			return object.UndefinedSingleton
		}
		if desc.Value == nil {
			return object.UndefinedSingleton
		}
		return desc.Value
	}
	return object.UndefinedSingleton
}

func (st *deferredNamespaceState) ordinarySymbolGet(sym *object.Symbol, receiver object.Value) object.Value {
	if desc, found := st.target.GetSymbolPropertyDescriptor(sym); found && desc.Value != nil {
		if acc, ok := desc.Value.(*object.Accessor); ok {
			if acc.Getter != nil && object.IsCallable(acc.Getter) {
				return object.CallFunction(acc.Getter, receiver)
			}
			return object.UndefinedSingleton
		}
		return desc.Value
	}
	return object.UndefinedSingleton
}

// deferredDescriptorObject 把内部描述符变成 Object.getOwnPropertyDescriptor
// 期望的普通对象 (proxy trap 返回值), 避免 non-configurable 属性被 trap 返回
// undefined 时触发 invariant 报错。
func deferredDescriptorObject(desc object.PropertyDescriptor) object.Value {
	o := object.NewObjectWithProto(nil)
	if acc, ok := desc.Value.(*object.Accessor); ok {
		get := acc.Getter
		set := acc.Setter
		if get == nil {
			get = object.UndefinedSingleton
		}
		if set == nil {
			set = object.UndefinedSingleton
		}
		o.SetProperty("get", get)
		o.SetProperty("set", set)
	} else {
		v := desc.Value
		if v == nil {
			v = object.UndefinedSingleton
		}
		o.SetProperty("value", v)
		o.SetProperty("writable", object.NewBoolean(desc.Writable))
	}
	o.SetProperty("enumerable", object.NewBoolean(desc.Enumerable))
	o.SetProperty("configurable", object.NewBoolean(desc.Configurable))
	return o
}
