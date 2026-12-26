package stdlib

import (
	"strings"

	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/runtime"
)

// setupEvalAndMisc 注册 eval、AggregateError，并把 Function.prototype
// 变成可调用对象 (规范: Function.prototype() 返回 undefined)。
//
// eval 语义说明: 实现为全局 eval (间接 eval)。direct eval 需要访问调用
// 处的局部作用域，而本运行时函数局部变量由 VM 栈槽承载、不进环境链，
// 因此 eval 中只能访问全局绑定 —— 这与大多数脚本化用途 (解析表达式/
// JSON 片段/动态构建对象) 兼容。
// pendingDirectEvalInit 是「本次 eval 调用发生在类字段初始化器内、且是
// 直接 eval」的一次性标志。vm 在消费 OP_EVAL_MARK 后、确认被调恰为全局
// eval 内建时经 MarkDirectEvalInit 置位; eval 内建被调用时立即消费。
// 置位与消费在同一次 OP_CALL 分派内紧邻发生, 故不会跨调用泄漏。
var pendingDirectEvalInit bool

// MarkDirectEvalInit 由 vm 包在确认「本次调用是字段初始化器内的直接 eval」
// 后调用 (VM 依赖 stdlib, 故标志放这里; stdlib 不反向依赖 vm)。
func MarkDirectEvalInit() { pendingDirectEvalInit = true }

// evalInitRejectsRestricted 报告「类字段初始化器内直接 eval」的源码是否
// 触发补充早错 (sec-performeval-rules-in-initializer): 直接 eval 的
// StatementList 含 arguments 引用、或含 super(...) 调用时是 SyntaxError。
//
// 实现复用解析器已有的「字段初始化器内 arguments / super(...) 早错」判定:
// 把源码原样嵌进一个合成 class 的字段初始化器 (立即调用的箭头函数体) 编译
// 一遍, 只有解析器报出「... 在字段初始化器内不允许」这一族早错时才算命中。
// 之所以用箭头体而非普通函数体, 是要与规范的 ContainsArguments 保持一致:
// 递归进箭头函数、止于普通函数 (普通函数有自己的 arguments, 其内的
// arguments 不算)。仅按消息判定可避免把 super.x 属性访问 / new.target
// (初始化器内直接 eval 语境下合法) 误判成早错。
//
// 该检查只在初始化器内直接 eval 这一罕见路径上多编译一次, 普通脚本/模块
// 与间接 eval 零开销。
func evalInitRejectsRestricted(src string) bool {
	synthetic := "(class { x = (() => {\n" + src + "\n})() })"
	_, err := object.CompileSource(synthetic)
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "is not allowed in class field initializer")
}

func setupEvalAndMisc(env *runtime.Environment, reg *object.RealmRegistry) {
	evalFn := object.NewBuiltin("eval", func(args ...object.Value) object.Value {
		// 立即消费一次性标志 (无论本参数是否为字符串, 标记都只属于本次调用)。
		restrictedInit := pendingDirectEvalInit
		pendingDirectEvalInit = false
		// 直接 eval 的上下文: 由 VM 在确认「本次调用是直接 eval」后写入调用者
		// 帧的 this 与严格性。取不到 (间接 eval / Go 侧调用) 时按**全局 eval**
		// 处理: this = globalThis (间接 eval 恒在全局 this 下执行, 与 node
		// 一致 —— 即便源码含 "use strict" 指令也如此), 严格性只看源码指令。
		evalThis, callerStrict, isDirect := object.TakeDirectEvalThis()
		directEvalArgs := object.TakeDirectEvalArguments()
		if !isDirect {
			directEvalArgs = nil
		}
		// 调用者命名函数表达式的自引用绑定 (严格直接 eval 下赋值为 TypeError)。
		selfName, selfVal, hasSelf := object.TakeDirectEvalSelfBinding()
		// 直接 eval 的 new.target 上下文: 调用者帧的 new.target 与「该语境是否
		// 允许 new.target」(仅非箭头函数体内直接 eval 允许)。与 this 桥同纪律,
		// 一并消费。非直接 eval 时 ok=false, 按全局 eval 处理 (禁止 new.target)。
		evalNewTarget, evalNTAllowed, hasEvalNT := object.TakeDirectEvalNewTarget()
		if !hasEvalNT {
			evalNTAllowed = false
		}
		// 类字段初始化器内直接 eval: 字段初始化器在构造器帧内联编译, 但规范
		// 上初始化器语境没有 [[Construct]] 目标, new.target 恒为 undefined,
		// 直接 eval 词法继承这一点 (允许出现, 值为 undefined; Node 实测一致)。
		// 否则会把构造器帧的 new.target 误带进 eval (test262
		// class/elements/**/direct-eval-err-contains-newtarget)。
		if restrictedInit {
			evalNewTarget = object.UndefinedSingleton
		}
		// 直接 eval 的 super home 上下文 (roiE5Z): 调用点函数有 [[HomeObject]]
		// (类方法/对象方法/字段初始化器等) 时, eval 源码的 super.x 合法并按该
		// home 解析; Has=false 的语境 (全局/普通函数/箭头内) super.x 仍
		// SyntaxError。super() 恒不合法 (18.2.1.1.2), 不随桥传递。
		superHome, _ := object.TakeDirectEvalSuperHome()
		// 直接 eval 的调用者私有环境 (私有名 → per-evaluation 键)。取出即清零,
		// 非直接 eval 丢弃, 防止泄漏给后续全局/间接 eval。
		privateKeys := object.TakeDirectEvalPrivateKeys()
		if !isDirect {
			privateKeys = nil
		}
		if !isDirect {
			evalThis = object.UndefinedSingleton
			if g, ok := env.Get("globalThis"); ok {
				evalThis = g
			}
		}
		if len(args) == 0 {
			return object.UndefinedSingleton
		}
		src, ok := args[0].(*object.String)
		if !ok {
			// 规范: 非字符串参数原样返回
			return args[0]
		}
		// 直接 eval 的「调用方非简单形参列表」补充早错 (规范
		// sec-evaldeclarationinstantiation 5.d.ii): 调用方函数带非简单形参
		// (默认值/rest/解构) 时, eval 代码顶层 var 声明名含 "arguments" 是
		// SyntaxError —— 无论 eval 代码是否严格。此时调用方函数的函数环境
		// 存在 lexical-ish 的 arguments 绑定 (参数环境), eval 的 var 声明
		// 与之冲突。须在执行 eval 体之前拦下 (否则 var 会落到全局)。
		if isDirect {
			if nonSimple, ok := object.TakeDirectEvalNonSimpleParams(); ok && nonSimple {
				for _, name := range object.EvalVarDeclaredNames(src.Value) {
					if name == "arguments" {
						return object.NewErrorWithName("SyntaxError",
							"SyntaxError: Cannot declare 'arguments' in direct eval code when the caller has non-simple parameter list")
					}
				}
			}
		}
		if restrictedInit && evalInitRejectsRestricted(src.Value) {
			// 返回 *object.Error → VM 作为异常抛出 (与 runGlobalEval 同口径)。
			// 在编译/执行 eval 体之前抛出, 故体副作用 (如 executed=true) 不会发生。
			return object.NewErrorWithName("SyntaxError",
				"SyntaxError: 'arguments' or 'super' call is not allowed in class field initializer")
		}
		return runGlobalEval(env, src.Value, evalThis, callerStrict, evalNewTarget, evalNTAllowed, superHome, selfName, selfVal, hasSelf, privateKeys, directEvalArgs)
	})
	evalFn.SetProperty("name", object.NewString("eval"))
	evalFn.SetFunctionLength(1)
	env.Declare("eval", evalFn, false)

	// ===== AggregateError (ES2021) =====
	// 规范 20.5.7.1.1 AggregateError(errors, message [, options]):
	//   1. O = OrdinaryCreateFromConstructor(NewTarget, "%AggregateError.prototype%",
	//        « [[ErrorData]], [[AggregateErrors]] »)
	//   2. message 非 undefined → ToString(message) (Symbol/abrupt 传播)
	//      → CreateNonEnumerableDataPropertyOrThrow(O, "message", msg)
	//   3. errorsList = IterableToList(errors) (GetIterator 协议, abrupt 传播)
	//      → CreateNonEnumerableDataPropertyOrThrow(O, "errors", ArrayFromList)
	//   4. InstallErrorCause(options) → 非枚举自有 cause
	//   5. Return O (length 2)。
	// 此前实现: 静默忽略不可迭代参数/迭代器异常 (仅 Iterate ok=false 置空),
	// errors/message 为可枚举属性, 未装 new.target 原型, 无 cause/options。
	var aggProto *object.Object
	aggFn := object.NewBuiltin("AggregateError", func(args ...object.Value) object.Value {
		e := &object.Error{Name: "AggregateError"}
		// 参数求值/处理顺序: message ToString 先于 errors 迭代 (规范步骤 +
		// order-of-args-evaluation 用例断言)。
		if len(args) > 1 && args[1] != nil && args[1] != object.UndefinedSingleton {
			msg, errV := errorValueToString(args[1])
			if errV != nil {
				return throwFromCtor(errV)
			}
			e.Message = msg
			e.DefineOwn("message", object.BuiltinProperty(object.NewString(msg)))
		}
		var errorsArg object.Value = object.UndefinedSingleton
		if len(args) > 0 && args[0] != nil {
			errorsArg = args[0]
		}
		list, errV := iterableToList(errorsArg)
		if errV != nil {
			return throwFromCtor(errV)
		}
		e.DefineOwn("errors", object.BuiltinProperty(object.NewArray(list)))
		if len(args) > 2 && args[2] != nil && args[2] != object.UndefinedSingleton {
			if errV := installErrorCause(e, args[2]); errV != nil {
				return throwFromCtor(errV)
			}
		}
		proto := object.Value(aggProto)
		if nt := object.PendingConstructTarget(); nt != nil && nt != object.UndefinedSingleton {
			p, errV := errorNewTargetProto(nt, "AggregateError", proto)
			if errV != nil {
				return throwFromCtor(errV)
			}
			proto = p
		}
		e.Proto = proto
		return e
	})
	aggFn.ReturnIsValue = true
	aggFn.SetFunctionLength(2)
	// AggregateError.prototype: [[Prototype]] = Error.prototype, 带
	// name/message/toString (规范 19.5.6; 此前是裸对象, verifyProperty 族失败)
	aggProto = object.NewObject()
	if ep := realmStdlibErrorProto(reg); ep != nil {
		aggProto.Proto = ep
	} else if op := realmObjProto(reg); op != nil {
		aggProto.Proto = op
	}
	aggProto.SetBuiltinProperty("name", object.NewString("AggregateError"))
	aggProto.SetBuiltinProperty("message", object.NewString(""))
	if ep := realmStdlibErrorProto(reg); ep != nil {
		if tv, ok := ep.GetProperty("toString"); ok {
			aggProto.SetBuiltinProperty("toString", tv)
		}
	}
	setCtorPrototype(aggFn, aggProto)
	aggProto.SetBuiltinProperty("constructor", aggFn)
	// errorCtors 注册 (B1 rwjnvX): AggregateError 实例是 *Error{Name:"AggregateError"},
	// 未显式绑定 Proto 的内部错误经注册表找到 aggFn.prototype。
	object.RegisterErrorConstructor("AggregateError", aggFn)
	env.Declare("AggregateError", aggFn, false)
	// 规范 19.5.6.2 同口径: AggregateError 构造器的 [[Prototype]] 是 %Error%
	// (B8 rm4Zcc, 与 NativeErrors/*/proto.js 同族)。
	if errCtor, ok := env.Get("Error"); ok {
		if eb, isB := errCtor.(*object.BuiltinFunction); isB {
			aggFn.FuncPrototype = eb
		}
	}

	// 注: %Function.prototype% 的可调用性 (Function.prototype() 返回 undefined)
	// 已由 setupFunctionIntrinsics 在装配期直接建好 (见 stdlib/function_proto.go)，
	// 此处不再替换该对象 —— 否则会与函数对象 [[Prototype]] 链上的同一对象失配。
}

// trimTrailingSemicolons 去掉源码首尾空白与末尾分号, 让单个表达式能进
// `return (<expr>)` 包装。规范里 eval 的完成值取最后一条语句的值, 而
// `eval("this;")` 与 `eval("this")` 等价 —— 末尾分号不应改变结果。
//
// 只处理后缀分号 (可多个, 容忍中间空白); 不试图处理多语句 (那由多语句
// 包装兜底)。全部是分号/空白时返回空串。
func trimTrailingSemicolons(src string) string {
	s := strings.TrimSpace(src)
	for strings.HasSuffix(s, ";") {
		s = strings.TrimSpace(s[:len(s)-1])
	}
	return s
}

// startsWithBrace 报告已 TrimSpace 的源码是否以 `{` 开头 —— 即命中
// ExpressionStatement 的 lookahead 限制 (规范 12.2: lookahead ∉ { {, function,
// async function, class, let [ })。这类源码不能走 `return (<expr>)` 包装。
//
// 本函数只判 `{` 这一种 (r9HBA8 的实际触发形态); 其余 lookahead 关键字
// (function/class/let [) 未纳入 —— 它们的表达式包装在 Gox 里与规范的分野
// 尚未有测试覆盖, 留作后续 (见本次改动说明的「未做项」)。
func startsWithBrace(src string) bool {
	return len(src) > 0 && src[0] == '{'
}

// looksLikeDeclaration 报告源码在语句位置是否以声明语句开头 (var/let/const/
// function/class/async function ...)。这类源码不能走表达式包装 return (expr):
// 括号会把声明改写成表达式 (class C {} → ClassExpression), eval 完成值也从
// 规范要求的 undefined 变成类/函数值 (cptn-decl 一族), 且 function(){} 这类
// 非法声明会被包装成合法表达式。交给多语句包装按语句表解析。
func looksLikeDeclaration(src string) bool {
	s := strings.TrimLeft(src, " \t\r\n\f\v")
	isSpace := func(b byte) bool {
		return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == '\f' || b == '\v'
	}
	isNameStart := func(b byte) bool {
		return b == '_' || b == '$' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b >= 0x80
	}
	// 关键字后必须有空白 (或 function 后直接 '*'), 去掉空白后看声明的名字起点。
	afterKeyword := func(kw string) (string, bool) {
		if !strings.HasPrefix(s, kw) {
			return "", false
		}
		rest := s[len(kw):]
		if rest == "" || !isSpace(rest[0]) {
			return "", false
		}
		return strings.TrimLeft(rest, " \t\r\n\f\v"), true
	}
	for _, kw := range []string{"var", "let", "const", "class"} {
		if rest, ok := afterKeyword(kw); ok {
			if rest != "" && (isNameStart(rest[0]) || rest[0] == '{' || rest[0] == '[') {
				return true
			}
		}
	}
	if rest, ok := afterKeyword("function"); ok {
		if strings.HasPrefix(rest, "*") {
			rest = strings.TrimLeft(rest[1:], " \t\r\n")
			if rest == "" {
				return false
			}
		}
		return rest != "" && (isNameStart(rest[0]) || rest[0] == '(')
	}
	if rest, ok := afterKeyword("async"); ok {
		if strings.HasPrefix(rest, "function") {
			r := rest[len("function"):]
			if strings.HasPrefix(r, "*") || (r != "" && isSpace(r[0])) {
				return true
			}
		}
	}
	return false
}

// splitStrictDirective 从源码里剥出前导的 "use strict" 指令 (若存在)。
// 返回 (strict, rest): strict 表示源码带严格指令; rest 是剥掉指令与紧随其
// 分号后的剩余源码。
//
// 只认**最前**位置、无转义的精确 `use strict` 字符串字面量 (与解析器
// isUseStrictDirective 同口径); 且只剥一条 —— 规范里严格指令必须落在
// Directive Prologue 首部, 这里够用。用途: 表达式包装要把指令放在包装
// **函数体首部**再 return 表达式, 而不是塞进括号变序列表达式 —— Gox 解析
// 器不支持 `(a; b)` 序列, 塞进去会整段编译失败退回多语句包装、丢掉完成值。
func splitStrictDirective(src string) (bool, string) {
	s := strings.TrimLeft(src, " \t\r\n")
	if len(s) == 0 {
		return false, src
	}
	q := s[0]
	if q != '"' && q != '\'' {
		return false, src
	}
	end := strings.IndexByte(s[1:], q)
	if end < 0 {
		return false, src
	}
	body := s[1 : 1+end]
	if body != "use strict" {
		return false, src
	}
	rest := strings.TrimLeft(s[end+2:], " \t\r\n")
	// 指令后可有 (也可没有) 分号; 有则连同它一起剥掉。
	if strings.HasPrefix(rest, ";") {
		rest = rest[1:]
	}
	return true, rest
}

// runGlobalEval 编译并同步执行源码，返回最后一个语句的值。
// 源码在全局环境中执行 (eval 内声明的 var/let 进入全局)。
//
// 编译经 object.CompileSource 桥完成 (由 vm 包注册实现), stdlib 不直接
// 依赖 lexer/parser/compiler 前端包。
//
// this 语义 (规范 sec-performeval): eval 代码的 thisValue 由调用方传入:
//   - 直接 eval (evalThis = 调用者帧的 this): this 绑定与调用者一致;
//   - 间接 eval / Go 侧调用 (evalThis = undefined): 全局 eval, this = globalThis。
//
// 包装函数自身是 sloppy 函数, 会把 undefined/null 接收者按 sloppy 归一为
// globalThis —— 这正好覆盖「间接 eval / 全局直接 eval」的全局 this 口径。
// 当 eval 源码自带 "use strict" 指令时, 包装函数 (因函数体首个指令即严格
// 指令) 编译出的 Fn.IsStrict 为 true, callClosure 遂**原样保留** thisValue
// (undefined 不被归一) —— 与规范「严格 eval 代码的 thisValue 原样」一致。
//
// superHome 是直接 eval 调用点的 super home 上下文 (roiE5Z, 见
// object.EvalSuperHome): Has 为真时经带选项的编译桥进入 eval 单元, 让
// 源码里的 SuperProperty (super.x) 合法并按 home 解析; SuperCall (super())
// 恒 SyntaxError (编译单元不放行)。
//
// 完成值策略: 若源码是单个表达式，包装为 `return (<expr>)` 捕获其值
// (覆盖 eval 的绝大多数用途)；多语句源码退回普通函数包装，完成值为
// undefined (函数体结尾是隐式 return void，编译器不保留语句完成值)。
func runGlobalEval(env *runtime.Environment, src string, evalThis object.Value, callerStrict bool, evalNewTarget object.Value, allowNewTarget bool, superHome object.EvalSuperHome, selfName string, selfVal object.Value, hasSelf bool, privateKeys map[string]string, directEvalArgs object.Value) object.Value {
	// parseErr 记录最后一次解析/编译失败的原因, 用于拼进 SyntaxError 帮助定位
	var parseErr string
	buildAndRun := func(body string, callArgs []object.Value, completion bool) object.Value {
		// 编译: 语境三选一, 全部走 eval 专用编译桥 (evalTopLevel=true,
		// 看板 rabcWh: eval 源码按 Script goal 解析, 顶层 using / await using
		// 声明是 SyntaxError, 块内/函数体内的 using 仍合法) ——
		//   1) superHome.Has: 带选项编译桥 (super home [+ new.target] 语境,
		//      roiE5Z: 方法内直接 eval 的 super.x 合法, super() 恒拦);
		//   2) allowNewTarget: 仅「非箭头函数体内的直接 eval」放行 new.target;
		//   3) 其余 (global/indirect/箭头 eval): 整单元禁止 new.target,
		//      无 home 语境时 super.x 也维持 SyntaxError。
		// 禁止时含 new.target / super.x 的源码报 SyntaxError —— 与规范早错
		// 一致 (本函数多语句包装那轮会再次尝试并保留该错误消息, 故不会被后退
		// 的包装掩盖)。
		var fn *object.CompiledFunction
		var err error
		if completion {
			// 多语句包装: 开启语句完成值追踪 (规范 sec-performeval: eval 返回
			// 脚本语句表的完成值, 而非恒 undefined)。
			fn, err = object.CompileSourceWithOpts(body, object.EvalCompileOptions{
				AllowNewTarget:      allowNewTarget,
				EvalTopLevel:        true,
				SuperHome:           superHome,
				EvalCompletionValue: true,
				VisiblePrivateKeys:  privateKeys,
				DirectEvalArguments: directEvalArgs,
			})
		} else {
			switch {
			case superHome.Has || len(privateKeys) > 0 || allowNewTarget || directEvalArgs != nil:
				fn, err = object.CompileSourceWithOpts(body, object.EvalCompileOptions{
					AllowNewTarget:      allowNewTarget,
					EvalTopLevel:        true,
					SuperHome:           superHome,
					VisiblePrivateKeys:  privateKeys,
					DirectEvalArguments: directEvalArgs,
				})
			default:
				fn, err = object.CompileSourceEval(body)
			}
		}
		if err != nil {
			// 记录最近一次失败原因 (多语句包装那轮的错误最贴近源码位置)
			parseErr = err.Error()
			return nil // 由外层换包装重试
		}
		closure := &object.Closure{Fn: fn, Env: env, DirectEvalArgs: directEvalArgs}
		// 直接 eval 的 new.target 与调用者一致 (词法继承): 把调用者帧生效的
		// new.target 写到包装闭包上, callClosure 装配帧时据此写入帧 (见 vm)。
		if allowNewTarget {
			closure.NewTarget = evalNewTarget
		}
		result := object.CallFunction(closure, evalThis, callArgs...)
		if cbErr := object.TakeCallbackError(); cbErr != nil {
			// 回调桥报告了 eval 代码里的 JS 异常。必须把异常重新交给 VM 的
			// throw 流程 —— 直接 return result 会把它静默吞成 undefined
			// (调用方拿到 undefined 而非抛出)。典型症状: eval("未声明名")
			// 本应抛 ReferenceError 却返回 undefined (rYVgne)。
			//
			// 优先取原始抛出值还原错误对象: 保住错误类型与 catch 侧 === 语义；
			// 取不到才按 Go 侧错误字符串兜底包一层 (非 Error 抛出值无法经内建
			// 返回值原样抛出，这里与 callbackThrown/solidCallbackError 同口径)。
			if thrown := object.TakeCallbackErrorValue(); thrown != object.UndefinedSingleton {
				if e, ok := thrown.(*object.Error); ok {
					return e
				}
			}
			return object.NewErrorWithName("Error", cbErr.Error())
		}
		return result
	}

	// 前导 "use strict" 指令: 剥出来放进包装体首部 —— 这样包装函数本身成为
	// 严格函数, callClosure 会原样保留 thisValue (不把 undefined 归一为
	// globalThis), 与规范「严格 eval 代码的 thisValue 原样」一致。剩下的是
	// 不含该指令的源码 (通常只剩一个表达式)。
	//
	// eval 代码的严格性 = 源码含指令 OR 调用者严格 (规范 PerformEval:
	// strictCaller 为真时 eval 代码恒严格)。两条来源任一成立就要让包装函数
	// 严格, 否则 thisValue 会被错误地 sloppy 归一。
	strictSource, body := splitStrictDirective(src)
	directive := ""
	if strictSource || callerStrict {
		directive = "\"use strict\";\n"
		// 调用者严格而源码自身无指令时: 注入的 "use strict" 只为给包装函数
		// 盖严格性, 不属于用户源码, 不该成为语句完成值 —— 补一条 void 0
		// 表达式把完成值复位为 undefined。
		if callerStrict && !strictSource {
			directive += "void 0;\n"
		}
	}
	// 命名函数表达式自引用绑定注入: 仅在严格语境下注入不可变 const 绑定
	// (规范: 严格模式下对名字赋值抛 TypeError; 非严格模式应静默忽略, 但 Gox
	// 的局部绑定本就不可写, 注入 const 反而会在非严格抛出, 故只处理严格)。
	selfParam, selfDecl := "", ""
	var callArgs []object.Value
	if hasSelf && selfName != "" && (strictSource || callerStrict) {
		selfParam = "__gox_eval_self__"
		selfDecl = " const " + selfName + " = " + selfParam + ";\n"
		callArgs = []object.Value{selfVal}
	}

	// 1) 表达式包装: <directive> return (<expr>) —— 去掉末尾分号, 否则
	// `return (expr;)` 是语法错误, 会错误地退回多语句包装并丢掉完成值
	// (典型症状: eval("this;") 本应返回 this 却得 undefined)。
	//
	// 但 ExpressionStatement 有 lookahead 限制 (规范 12.2): 以 `{` 开头的源码
	// 在语句位置**不是** ExpressionStatement 而是 BlockStatement。若仍塞进
	// `return (...)`, `{length: 3000}/1/g;` 会被读成对象字面量除法并落到运行期
	// (报 `g is not defined`)。这类源码必须交给下面的多语句包装按语句表解析。
	// 见 test262 language/statementList/eval-block-with-statment-regexp-literal-flags.js
	// (看板 r9HBA8)。
	if expr := trimTrailingSemicolons(body); expr != "" && !startsWithBrace(expr) && !looksLikeDeclaration(expr) {
		if r := buildAndRun("(function("+selfParam+"){\n"+directive+selfDecl+" return ("+expr+") })", callArgs, false); r != nil {
			return r
		}
	}
	// 2) 多语句包装: 函数体 (指令仍置于体首, 保证严格语义)
	if r := buildAndRun("(function("+selfParam+"){\n"+directive+selfDecl+src+"\n})", callArgs, true); r != nil {
		return r
	}
	if parseErr != "" {
		return object.NewErrorWithName("SyntaxError", "eval: invalid source ("+parseErr+")")
	}
	return object.NewErrorWithName("SyntaxError", "eval: invalid source")
}
