package object

// Proxy 表示 JavaScript 的 Proxy 对象。
//
// Proxy 包装一个目标 (target) 和一个处理器 (handler)，
// 当对 Proxy 进行属性访问、调用、构造等操作时，会转发到 handler
// 上对应的 trap 函数 (如 get, set, apply, construct)。
//
// 注意: 这里的 Proxy 类型只负责存储 Target 和 Handler 以及 trap 查找。
// 实际的 trap 转发逻辑在 vm 包中完成 (因为 trap 是 JS 闭包，需要 VM
// 来执行)。这保持了 object → vm 的单向依赖。
type Proxy struct {
	// Target 是被代理的目标对象
	Target Value
	// Handler 是包含 trap 函数的处理器对象
	Handler Value
	// IsRevoked 标记代理是否已被 revoke (简化，预留)
	IsRevoked bool
	// WasCallable / WasConstructor 在创建时快照 target 的能力
	// (ProxyCreate: 包装可调用 target 的代理自带 [[Call]], 可构造 target
	// 自带 [[Construct]])。规范里 revoke 置空 [[ProxyTarget]]/[[ProxyHandler]]
	// 但**不移除内部方法** —— IsCallable/IsConstructor (typeof、instanceof
	// 判定) 仍为 true, 只有真正 invoke/construct 时经 revoked 校验抛 TypeError
	// (Proxy/revocable/target-is-revoked-function-proxy、
	// Function/internals/Construct/base-ctor-revoked-proxy, T5 r8dXes)。
	WasCallable    bool
	WasConstructor bool
	// PrivateBrands 记录直接安装在本 Proxy 对象上的私有元素键 (含 brand 标记)。
	// 规范里 PrivateFieldAdd / PrivateMethodOrAccessorAdd 作用于构造器返回的
	// Proxy 对象自身, 不经过 trap; Gox 以 \x00 混编码字符串键实现私有名,
	// 需据此区分"构造返回的代理实例"(持有私有元素) 与事后 new Proxy(c,{})
	// 包装出的代理(不持有私有元素, 访问必须 TypeError)。
	PrivateBrands map[string]bool
}

func (p *Proxy) Type() ObjectType { return PROXY_OBJ }
func (p *Proxy) Inspect() string  { return "[object Proxy]" }
func (p *Proxy) IsTruthy() bool   { return true }

// GetProperty / SetProperty 不在此处理。
// 属性访问必须经过 VM 的 trap 转发，因此这里返回未找到/静默忽略。
// VM 在检测到 *object.Proxy 时不会调用这两个方法，而是走 proxy 路径。
func (p *Proxy) GetProperty(name string) (Value, bool) {
	if p.IsRevoked {
		return nil, false
	}
	if trap := GetProxyTrap(p.Handler, "get"); trap != nil {
		// 经 get trap 转发 (this 绑定 handler)。trap 内异常通过
		// 回调错误桥留待调用方用 TakeCallbackError 拾取。
		r := CallFunction(trap, p.Handler, p.Target, NewString(name), p)
		if r == nil {
			return nil, false
		}
		return r, true
	}
	if p.Target != nil {
		return p.Target.GetProperty(name)
	}
	return nil, false
}
func (p *Proxy) SetProperty(name string, val Value) {
	if p.IsRevoked {
		return
	}
	if trap := GetProxyTrap(p.Handler, "set"); trap != nil {
		CallFunction(trap, p.Handler, p.Target, NewString(name), val, p)
		return
	}
	if p.Target != nil {
		p.Target.SetProperty(name, val)
	}
}

// HasProperty 实现代理的 [[HasProperty]] (has trap 分发), 供 OrdinaryHasProperty
// 的父链查询使用 (TypedArray 原型链上挂 Proxy 时, "prop in ta" 必须经父的
// has trap 而不是 get trap —— abrupt-from-ordinary-has-parent-hasproperty 族)。
// trap 内异常经回调错误桥, 由调用方 TakeCallbackError 拾取。
func (p *Proxy) HasProperty(name string) bool {
	if p.IsRevoked {
		panic(NewTypeError("Cannot perform 'has' on a proxy that has been revoked"))
	}
	if trap := GetProxyTrap(p.Handler, "has"); trap != nil {
		r := CallFunction(trap, p.Handler, p.Target, NewString(name))
		if r == nil {
			return false
		}
		return IsTruthyValue(r)
	}
	if p.Target != nil {
		if hp, ok := p.Target.(interface{ HasProperty(string) bool }); ok {
			return hp.HasProperty(name)
		}
		_, found := p.Target.GetProperty(name)
		return found
	}
	return false
}

// NewProxy 创建代理对象。
// target 必须是对象或可调用函数，handler 必须是对象。
// 返回错误时，对应值为 nil。
func NewProxy(target, handler Value) (*Proxy, *Error) {
	// 目标必须是对象类引用类型 (对象/数组/函数/Map/Set/Proxy/RegExp 等)
	if !IsObjectLike(target) && !IsCallable(target) {
		return nil, NewTypeError("Cannot create proxy with a non-object as target or handler")
	}

	// handler 必须是对象
	if !IsObjectLike(handler) {
		return nil, NewTypeError("Cannot create proxy with a non-object as target or handler")
	}

	return &Proxy{
		Target:         target,
		Handler:        handler,
		WasCallable:    IsCallable(target),
		WasConstructor: IsConstructor(target),
	}, nil
}

// IsObjectLike 粗略判断一个值是否为"对象类"引用类型 (允许作为 handler)。
// IsArrayValue 实现规范的 IsArray (sec-isarray): 数组为真; Proxy 递归看
// target (revoked proxy 抛 TypeError); 其余一律假。
// Array.isArray / ArraySpeciesCreate 的 IsArray 步骤共用此实现, 避免两处
// 各写一份导致结论分叉。
func IsArrayValue(v Value) bool {
	switch a := v.(type) {
	case *Array:
		return true
	case *Proxy:
		if a.IsRevoked || a.Target == nil {
			panic(NewTypeError("Cannot perform 'IsArray' on a proxy that has been revoked"))
		}
		return IsArrayValue(a.Target)
	}
	return false
}

func IsObjectLike(v Value) bool {
	// 原始值包装对象 (new Boolean/Number/String/Symbol) 的 Type() 返回其
	// 包装的原始类型 (供 instanceof 判定), 但它们在语义上是对象 ——
	// 须在 Type() 分支之前拦下, 否则会被当成原始值。
	if _, ok := v.(*PrimitiveObject); ok {
		return true
	}
	switch v.Type() {
	case OBJECT_OBJ, ARRAY_OBJ, MAP_OBJ, SET_OBJ, ERROR_OBJ, ITERATOR_OBJ,
		CLOSURE_OBJ, BUILTIN_OBJ, PROXY_OBJ, REGEXP_OBJ, PROMISE_OBJ, DATE_OBJ,
		TEMPORAL_INSTANT_OBJ, TEMPORAL_PLAIN_DATETIME_OBJ, TEMPORAL_PLAIN_DATE_OBJ,
		TEMPORAL_PLAIN_TIME_OBJ, TEMPORAL_PLAIN_YM_OBJ, TEMPORAL_PLAIN_MD_OBJ,
		TEMPORAL_ZONED_DATETIME_OBJ, TEMPORAL_DURATION_OBJ, TEMPORAL_TIMEZONE_OBJ,
		TEMPORAL_CALENDAR_OBJ,
		GENERATOR_OBJ, ASYNC_GENERATOR_OBJ, GLOBAL_OBJ, WEAKREF_OBJ:
		// WEAKREF_OBJ 此前刻意排除 (WeakRef 实例无 Proto 字段, 结果回传路径
		// 会把无原型的内建实例当规范对象返回)。现已补实例级 proto 槽位
		// (SetInstanceProto / ProtoOf 分支), WeakRef 是规范对象, 须参与
		// instanceof 与 IsObjectLike 判定 (subclass-WeakRef 族)。
		return true
	}
	return false
}

// GetProxyTrap 从 handler 对象中查找 trap 函数。
// 如果 handler 不是对象或没有对应 trap，返回 nil。
// trap 名称如 "get", "set", "apply", "construct", "has" 等。
func GetProxyTrap(handler Value, trapName string) Value {
	trap, present := GetProxyTrapMethod(handler, trapName)
	if !present {
		return nil
	}
	return trap
}

// GetProxyTrapMethod 实现规范的 GetMethod(handler, trapName) 语义:
//   - 属性不存在 / 值为 undefined / null → (nil, false): 调用方转发 target;
//   - 属性存在但不可调用 → (值, true): 调用方必须抛 TypeError
//     ("'%s' trap must be callable", trap-is-not-callable 族, T5 r8dXes);
//   - 属性存在且可调用 → (trap, true)。
//
// 注意与 GetProxyTrap 的区别: 后者把「存在但不可调用」也静默降级为 nil,
// 会吃掉本该抛出的 TypeError。
func GetProxyTrapMethod(handler Value, trapName string) (Value, bool) {
	// handler 可以是任意对象, 包括 Proxy (如 new Proxy(handler, check)):
	// 读取 trap 属性本身要经其 [[Get]] (get trap), 不能仅支持 *Object。
	gp, ok := handler.(interface {
		GetProperty(string) (Value, bool)
	})
	if !ok {
		return nil, false
	}
	val, found := gp.GetProperty(trapName)
	if !found || val == nil {
		return nil, false
	}
	switch val.(type) {
	case *Undefined, *Null:
		return nil, false
	}
	return val, true
}

// ProxyGetSymbolThroughTrap 经 proxy 的 get trap 读取 Symbol 键属性
// (规范 Get(O, P) 对 proxy 的语义, 键以原值传给 trap)。
// 关键点: get trap 可在读取中撤销代理 (惰性 revoke) —— trap 执行完毕后
// 代理可能已失效, 调用方若在取值后继续做规范判定 (如 IsArray), 必须重查
// 撤销状态 (is-concat-spreadable-is-array-proxy-revoked 族, T5 r8dXes)。
// 返回 (值, 是否存在, thrown): thrown 非 nil 表示读取途中抛出异常, 调用方
// 必须如实上抛, 不得静默降级。
func ProxyGetSymbolThroughTrap(p *Proxy, sym *Symbol) (Value, bool, Value) {
	if p.IsRevoked || p.Target == nil {
		return nil, false, NewErrorWithName("TypeError", "Cannot perform 'get' on a proxy that has been revoked")
	}
	if trap := GetProxyTrap(p.Handler, "get"); trap != nil {
		r := CallFunction(trap, p.Handler, p.Target, sym, p)
		if r == nil {
			return nil, false, TakeThrownValue()
		}
		return r, true, nil
	}
	// 无 get trap: 转发 target (嵌套 proxy 递归, 与 vm.proxyForwardGet 同口径)
	if tp, ok := p.Target.(*Proxy); ok {
		return ProxyGetSymbolThroughTrap(tp, sym)
	}
	if desc, found := LookupSymbolPropertyDescriptorChain(p.Target, sym); found {
		if acc, isAcc := desc.Value.(*Accessor); isAcc {
			if acc.Getter != nil && IsCallable(acc.Getter) {
				gv := CallFunction(acc.Getter, p.Target)
				if gv == nil {
					return nil, false, TakeThrownValue()
				}
				return gv, true, nil
			}
			return nil, false, nil
		}
		if desc.Value != nil {
			return desc.Value, true, nil
		}
	}
	return nil, false, nil
}

// IsProxy 判断值是否为代理。
func IsProxy(v Value) bool {
	_, ok := v.(*Proxy)
	return ok
}

// ProxyTrapNames 是所有支持的 trap 名称列表。
var ProxyTrapNames = []string{
	"get", "set", "has", "deleteProperty",
	"getPrototypeOf", "setPrototypeOf", "isExtensible",
	"preventExtensions", "ownKeys", "getOwnPropertyDescriptor",
	"defineProperty", "apply", "construct",
}
