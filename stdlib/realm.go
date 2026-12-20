package stdlib

// realm.go —— T2-0a 第二批·补落库二（写通路）。
//
// 目标（docs/performance.md §12.43/§12.44）：Worker 并发建域时建域期对
// 内建原型槽位的写不得落在 stdlib/object 包级变量上 —— 那些写与运行中
// VM 的执行期读构成数据竞争。方案：
//
//   - SetupGlobalsRealm：与 SetupGlobals 完全相同的建域序列，但所有
//     建域期 proto 写显式写进本批传入的 *object.RealmRegistry（reg），
//     不碰任何包级变量；建域彼此完全并发、也不与执行互斥。
//   - SetupGlobals（boot 主路径）= setupGlobals(nil)：reg 为 nil 时每个
//     写点回落包级变量 —— 主路径行为与改前逐字节一致。
//   - stdlibErrorProto / promiseCtor / promiseProtoThen 三个 stdlib 包级
//     变量同批 per-realm 化：建域写经 reg 承载，运行期读走 realm 感知
//     getter（currentXxx），主路径回落包级。
//
// 读侧的 realm 感知解析（执行期）由 object.CurrentRealm / vm 解析器桥
// （补落库一，07143c7）承担；本文件只补建域期写与少量建域期读。
//
// 术语约定：本文件中 reg *object.RealmRegistry 为 nil 表示主 realm
//（boot 路径）—— 写回落包级变量，读回落包级 getter。

import "github.com/14752222/Gox/object"

// ===== 建域期写辅助（reg == nil → 包级回落）=====

func setRealmArrayProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetArrayProto(p)
		return
	}
	object.SetArrayProto(p)
}

func setRealmStringProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetStringProto(p)
		return
	}
	object.SetStringProto(p)
}

func setRealmNumberProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetNumberProto(p)
		return
	}
	object.SetNumberProto(p)
}

func setRealmBooleanProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetBooleanProto(p)
		return
	}
	object.SetBooleanProto(p)
}

func setRealmBigIntProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetBigIntProto(p)
		return
	}
	object.SetBigIntProto(p)
}

func setRealmSymbolProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetSymbolProto(p)
		return
	}
	object.SetSymbolProto(p)
}

func setRealmObjectPrototype(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetObjectPrototype(p)
		return
	}
	object.SetObjectPrototype(p)
}

func setRealmFunctionPrototype(reg *object.RealmRegistry, v object.Value) {
	if reg != nil {
		reg.SetFunctionPrototype(v)
		return
	}
	object.SetFunctionPrototype(v)
}

// setRealmThrowTypeError 建域期写本 realm 的 %ThrowTypeError%% 槽位。
func setRealmThrowTypeError(reg *object.RealmRegistry, v object.Value) {
	if reg != nil {
		reg.SetThrowTypeError(v)
		return
	}
	object.SetThrowTypeError(v)
}

func setRealmGeneratorFunctionPrototype(reg *object.RealmRegistry, v object.Value) {
	if reg != nil {
		reg.SetGeneratorFunctionPrototype(v)
		return
	}
	object.SetGeneratorFunctionPrototype(v)
}

func setRealmGeneratorPrototype(reg *object.RealmRegistry, v object.Value) {
	if reg != nil {
		reg.SetGeneratorPrototype(v)
		return
	}
	object.SetGeneratorPrototype(v)
}

func setRealmAsyncFunctionPrototype(reg *object.RealmRegistry, v object.Value) {
	if reg != nil {
		reg.SetAsyncFunctionPrototype(v)
		return
	}
	object.SetAsyncFunctionPrototype(v)
}

func setRealmAsyncGeneratorFunctionPrototype(reg *object.RealmRegistry, v object.Value) {
	if reg != nil {
		reg.SetAsyncGeneratorFunctionPrototype(v)
		return
	}
	object.SetAsyncGeneratorFunctionPrototype(v)
}

func setRealmAsyncIteratorProto(reg *object.RealmRegistry, v object.Value) {
	if reg != nil {
		reg.SetAsyncIteratorProto(v)
		return
	}
	object.SetAsyncIteratorProto(v)
}

func setRealmAsyncGeneratorProto(reg *object.RealmRegistry, v object.Value) {
	if reg != nil {
		reg.SetAsyncGeneratorProto(v)
		return
	}
	object.SetAsyncGeneratorProto(v)
}

func setRealmIteratorProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetIteratorProto(p)
		return
	}
	object.SetIteratorProto(p)
}

func setRealmDateProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetDateProto(p)
		return
	}
	object.SetDateProto(p)
}

func setRealmMapProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetMapProto(p)
		return
	}
	object.SetMapProto(p)
}

func setRealmSetProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetSetProto(p)
		return
	}
	object.SetSetProto(p)
}

func setRealmPromiseProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetPromiseProto(p)
		return
	}
	object.SetPromiseProto(p)
}

func setRealmRegExpProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetRegExpProto(p)
		return
	}
	object.SetRegExpProto(p)
}

func setRealmDataViewProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetDataViewProto(p)
		return
	}
	object.SetDataViewProto(p)
}

func setRealmTemporalProto(reg *object.RealmRegistry, t object.ObjectType, p object.Value) {
	if reg != nil {
		reg.SetTemporalProto(t, p)
		return
	}
	object.SetTemporalProto(t, p)
}

func setRealmTypedArrayProto(reg *object.RealmRegistry, name string, p object.Value) {
	if reg != nil {
		reg.SetTypedArrayProto(name, p)
		return
	}
	object.SetTypedArrayProto(name, p)
}

func setRealmTypedArrayCtorProto(reg *object.RealmRegistry, v object.Value) {
	if reg != nil {
		reg.SetTypedArrayCtorProto(v)
		return
	}
	object.SetTypedArrayCtorProto(v)
}

// stdlib 侧三个包级槽位的写（reg == nil → 包级变量，boot 路径语义不变）。

func setRealmStdlibErrorProto(reg *object.RealmRegistry, p *object.Object) {
	if reg != nil {
		reg.SetStdlibErrorProto(p)
		return
	}
	stdlibErrorProto = p
}

func setRealmPromiseCtor(reg *object.RealmRegistry, v object.Value) {
	if reg != nil {
		reg.SetPromiseCtor(v)
		return
	}
	promiseCtor = v
}

func setRealmPromiseProtoThen(reg *object.RealmRegistry, v object.Value) {
	if reg != nil {
		reg.SetPromiseProtoThen(v)
		return
	}
	promiseProtoThen = v
}

// ===== 执行期读辅助（realm 感知，主路径回落包级）=====

// currentStdlibErrorProto 返回当前执行语境的 %Error.prototype%（stdlib 侧
// 回退链用，见 eval.go / object_methods.go）。
func currentStdlibErrorProto() *object.Object {
	if r := object.CurrentRealm(); r != nil {
		if v, ok := r.GetStdlibErrorProto().(*object.Object); ok && v != nil {
			return v
		}
	}
	return stdlibErrorProto
}

// currentPromiseCtor 返回当前执行语境的 %Promise% 构造器。
func currentPromiseCtor() object.Value {
	if r := object.CurrentRealm(); r != nil {
		if v := r.GetPromiseCtor(); v != nil {
			return v
		}
	}
	return promiseCtor
}

// currentPromiseProtoThen 返回当前执行语境的 %Promise.prototype%.then 内建值。
func currentPromiseProtoThen() object.Value {
	if r := object.CurrentRealm(); r != nil {
		if v := r.GetPromiseProtoThen(); v != nil {
			return v
		}
	}
	return promiseProtoThen
}

// ===== 建域期读辅助（reg == nil → 包级 getter）=====

// 建域期原型对象之间的链接读必须解析"正在构建的 realm"（包级 getter 在
// 并发建域时读到的是主 realm 的旧值）。下列辅助与 SetupGlobals 内部
// 既有读点一一对应。

func realmObjProto(reg *object.RealmRegistry) object.Value {
	if reg != nil {
		if v := reg.GetObjectPrototype(); v != nil {
			return v
		}
	}
	return object.GetObjectPrototype()
}

func realmFuncProto(reg *object.RealmRegistry) object.Value {
	if reg != nil {
		if v := reg.GetFunctionPrototype(); v != nil {
			return v
		}
	}
	return object.GetFunctionPrototype()
}

func realmSymbolProto(reg *object.RealmRegistry) object.Value {
	if reg != nil {
		if v := reg.GetSymbolProto(); v != nil {
			return v
		}
	}
	return object.GetSymbolProto()
}

func realmGenProto(reg *object.RealmRegistry) object.Value {
	if reg != nil {
		if v := reg.GetGeneratorPrototype(); v != nil {
			return v
		}
	}
	return object.GetGeneratorPrototype()
}

func realmIterProto(reg *object.RealmRegistry) object.Value {
	if reg != nil {
		if v := reg.GetIteratorProto(); v != nil {
			return v
		}
	}
	return object.GetIteratorProto()
}

// realmStdlibErrorProto 建域期读本 realm 的 %Error.prototype%（reg == nil
// → 包级）。setupEvalAndMisc 装配 AggregateError 原型链用。
func realmStdlibErrorProto(reg *object.RealmRegistry) *object.Object {
	if reg != nil {
		if v, ok := reg.GetStdlibErrorProto().(*object.Object); ok && v != nil {
			return v
		}
		return nil
	}
	return stdlibErrorProto
}

// realmDirect 兜底：建域期直接读本 realm 的已注册槽位（不回落 —— 调用点
// 语义是"读我刚注册的那个对象"）。仅在 reg != nil 的建域路径使用；
// reg == nil 时走包级 getter。
// currentObjProtoRef 执行期取当前语境的 %Object.prototype%（realm 感知，
// 回落 stdlib 包级 objectPrototype 引用）。
func currentObjProtoRef() object.Value {
	if r := object.CurrentRealm(); r != nil {
		if v := r.GetObjectPrototype(); v != nil {
			return v
		}
	}
	return objectPrototype
}

func realmDirect(reg *object.RealmRegistry, fromReg func(*object.RealmRegistry) object.Value, pkg func() object.Value) object.Value {
	if reg != nil {
		return fromReg(reg)
	}
	return pkg()
}

func setRealmArrayBufferProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetArrayBufferProto(p)
		return
	}
	object.SetArrayBufferProto(p)
}

func setRealmSharedArrayBufferProto(reg *object.RealmRegistry, p object.Value) {
	if reg != nil {
		reg.SetSharedArrayBufferProto(p)
		return
	}
	object.SetSharedArrayBufferProto(p)
}
