package vm

// ShadowRealm 的两个执行桥注册点。stdlib 不能 import vm (反向依赖已存在),
// 故"执行源码"与"跨 realm 调用闭包"都在 vm 侧实现, 经 object 包的函数桥暴露。

import (
	"errors"

	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

var errBadRealmState = errors.New("ShadowRealm: invalid realm state")

func init() {
	// 在给定 realm 的全局环境里编译并执行源码。
	// 语法/编译错误以 syntax=true 返回 (调用方抛 SyntaxError 到调用 realm);
	// 运行期抛出以 err!=nil 返回 (调用方按规范包装为 TypeError)。
	object.SetRealmExec(func(st interface{}, source string) (object.Value, error, bool) {
		rs, ok := st.(*object.ShadowRealmState)
		if !ok {
			return nil, errBadRealmState, false
		}
		globals, ok := rs.Env.(*runtime.Environment)
		if !ok {
			return nil, errBadRealmState, false
		}
		c, err := compileSource(source, false)
		if err != nil {
			return nil, nil, true
		}
		vm := NewWithRealm(c.Bytes(), c.Constants(), c.NumLocals(), globals, rs.Registry)
		if err := vm.RunCompiled(c); err != nil {
			return nil, err, false
		}
		return vm.LastPopped(), nil, false
	})

	// 在给定 realm 里调用可调用对象。调用期间把当前 VM 的 globals/realm
	// 临时切到目标 realm —— 被调闭包中的全局引用必须解析到它自己的域,
	// 完成后恢复 (含异常路径, 由 defer 保证)。
	object.SetCallInRealm(func(st interface{}, fn object.Value, args []object.Value) (object.Value, error) {
		rs, ok := st.(*object.ShadowRealmState)
		if !ok {
			return nil, errBadRealmState
		}
		globals, ok := rs.Env.(*runtime.Environment)
		if !ok {
			return nil, errBadRealmState
		}
		cur := state.current()
		if cur == nil {
			return nil, errors.New("ShadowRealm: no active VM")
		}
		prevGlobals, prevRealm := cur.globals, cur.realm
		cur.globals, cur.realm = globals, rs.Registry
		defer func() { cur.globals, cur.realm = prevGlobals, prevRealm }()
		return cur.callFunction(fn, object.UndefinedSingleton, args)
	})

	object.SetCurrentModuleBase(func() string {
		cur := state.current()
		if cur == nil {
			return ""
		}
		return cur.ModuleBase()
	})

	// 在目标 realm 中加载模块并读取具名导出。用调用方 VM 的 moduleBase 解析
	// 相对说明符, 让 ./fixture.js 相对当前用例文件定位。
	object.SetImportValue(func(st interface{}, basePath, specifier, exportName string) (object.Value, error) {
		rs, ok := st.(*object.ShadowRealmState)
		if !ok {
			return nil, errBadRealmState
		}
		globals, ok := rs.Env.(*runtime.Environment)
		if !ok {
			return nil, errBadRealmState
		}
		c, err := compileSource("", false)
		if err != nil {
			return nil, err
		}
		modVM := NewWithRealm(c.Bytes(), c.Constants(), c.NumLocals(), globals, rs.Registry)
		modVM.SetModuleBase(basePath)
		mod, err := modVM.loadModule(specifier)
		if err != nil {
			return nil, err
		}
		ns := mod.buildNamespace(nil)
		v, found := ns.GetProperty(exportName)
		if !found || v == nil {
			return nil, errors.New("ShadowRealm.importValue: export not found")
		}
		return v, nil
	})
}
