package parser

import (
	"fmt"

	"github.com/14752222/Gox/ast"
)

// ===== strict 模式的解析期早错 (r63RpV Phase 1) =====
//
// 规范 (ES2023 §11.2.2 / §14.1.2 / §15.1 等): 同一份形参列表里出现重复名、
// 或形参名叫 eval / arguments, 在严格模式下都是 SyntaxError; 非严格下前者
// 合法 (后位同名参数覆盖前位)。判定 strict 的时点必须在**函数体解析完之后**
// —— 因为 `function f(a, a) { "use strict"; }` 的严格性来自函数体内的指令,
// 而形参在指令之前就已解析完。故这些检查都在 parseFunctionBodyWithStrict
// 返回"生效 strict"之后调用。

// checkStrictFunctionParams 对"生效为 strict"的函数做形参名早错校验:
//   - 重复形参名 ⇒ SyntaxError;
//   - 形参名叫 eval / arguments ⇒ SyntaxError。
// 只报第一条错, 避免同一形参列表刷屏。
func (p *Parser) checkStrictFunctionParams(params []*ast.Parameter) {
	seen := map[string]bool{}
	for _, param := range params {
		if param == nil {
			continue
		}
		var names []string
		if param.Pattern != nil {
			collectPatternNames(param.Pattern, &names)
		} else if param.Name != "" {
			names = append(names, param.Name)
		}
		for _, name := range names {
			if seen[name] {
				p.addError(fmt.Sprintf(
					"SyntaxError: duplicate parameter name '%s' is not allowed in strict mode", name))
				return
			}
			seen[name] = true
			if name == "eval" || name == "arguments" {
				p.addError(fmt.Sprintf(
					"SyntaxError: '%s' is not a valid parameter name in strict mode", name))
				return
			}
		}
	}
}

// checkStrictFunctionName 报告「函数名 (BindingIdentifier) 在严格函数中为
// eval / arguments」的早错 (规范 14.1.2 FunctionDeclaration/FunctionExpression):
// 外层可能非严格 (`function arguments(){ "use strict"; }` 在 sloppy 代码里),
// 名字在指令之前就已解析, 故只能在函数体解析完、拿到生效 strict 之后再查。
func (p *Parser) checkStrictFunctionName(name *ast.Identifier) {
	if name != nil && (name.Value == "eval" || name.Value == "arguments") {
		p.addError(fmt.Sprintf(
			"SyntaxError: '%s' is not a valid function name in strict mode", name.Value))
	}
}

// checkStrictEvalArgumentsIdent 报告「eval / arguments 在严格模式下不得作
// BindingIdentifier 或赋值目标」的早错 (持续攻坚 round43 根因簇)。
//
// 规范依据 (ES2023):
//   - 13.3.1 / 14.3.1 VariableStatement / LexicalDeclaration:
//     It is a Syntax Error if the BoundNames of the declaration contains
//     "eval" or "arguments" and the code is strict mode code.
//   - 13.15.1 CatchParameter: 同上 (catch (eval) / catch (arguments))。
//   - 12.15.1 / 13.7.x AssignmentTargetType: IdentifierReference 在严格模式
//     下若 StringValue 为 eval / arguments 返回 strict, 赋值/++/-- 是早错。
//
// 只在 p.strict 为真时生效 —— 非严格代码里 `var eval` / `eval = 1` /
// `arguments++` 都是合法的 (Annex B 与 sloppy 语义), 绝不能误伤。
// context 仅用于错误消息的可读性 (binding / assignment / update)。
func (p *Parser) checkStrictEvalArgumentsIdent(id *ast.Identifier, context string) {
	if id == nil || !p.strict {
		return
	}
	if id.Value == "eval" || id.Value == "arguments" {
		p.addError(fmt.Sprintf(
			"SyntaxError: '%s' is not allowed as %s in strict mode", id.Value, context))
	}
}

// checkClassMethodsStrictParams 对类方法 (恒严格) 做形参名早错校验。
func (p *Parser) checkClassMethodsStrictParams(methods, statics []*ast.ClassMethod) {
	check := func(list []*ast.ClassMethod) {
		for _, m := range list {
			if m != nil {
				p.checkStrictFunctionParams(m.Parameters)
			}
		}
	}
	check(methods)
	check(statics)
}

// isSimpleParameterList 报告形参列表是否为「简单形参列表」
// (规范 14.1.2 IsSimpleParameterList): 每个形参都是不带默认值的 SingleNameBinding。
// 任一形参带默认值、是解构模式、或是 rest, 列表即为非简单。
func isSimpleParameterList(params []*ast.Parameter) bool {
	for _, param := range params {
		if param == nil {
			continue
		}
		if param.Rest || param.Default != nil || param.Pattern != nil {
			return false
		}
	}
	return true
}

// checkUniqueParamNames 报告形参列表里的重复绑定名早错 (**与 strict 无关**)。
// 用于箭头函数等以 UniqueFormalParameters 为形状的形参表 (规范 15.3.1 /
// 14.3 MethodDefinition): 重复绑定名恒为 SyntaxError, 不像普通函数的
// FormalParameters 那样在 sloppy 简单列表下放行。
func (p *Parser) checkUniqueParamNames(params []*ast.Parameter) {
	seen := map[string]bool{}
	for _, param := range params {
		if param == nil {
			continue
		}
		var names []string
		if param.Pattern != nil {
			collectPatternNames(param.Pattern, &names)
		} else if param.Name != "" {
			names = append(names, param.Name)
		}
		for _, name := range names {
			if seen[name] {
				p.addError(fmt.Sprintf(
					"SyntaxError: duplicate parameter name '%s' is not allowed", name))
				return
			}
			seen[name] = true
		}
	}
}

// checkNonSimpleDuplicateParams 报告非简单形参列表里的重复绑定名早错。
// 规范 (ES2023 §14.1.2 Static Semantics: Early Errors):
//
//	FormalParameters : FormalParameterList
//	  - It is a Syntax Error if IsSimpleParameterList is false and
//	    BoundNames contains any duplicate elements.
//
// 即 function f(x = 0, x) {} / function f([x], x) {} / function f(...x, ...y) {}
// 在**非严格**下也是 SyntaxError; 而简单列表的重复名在 sloppy 下合法
// (后位覆盖前位), 由 checkStrictFunctionParams 只在 strict 时拦。
func (p *Parser) checkNonSimpleDuplicateParams(params []*ast.Parameter) {
	if isSimpleParameterList(params) {
		return
	}
	seen := map[string]bool{}
	for _, param := range params {
		if param == nil {
			continue
		}
		var names []string
		if param.Pattern != nil {
			collectPatternNames(param.Pattern, &names)
		} else if param.Name != "" {
			names = append(names, param.Name)
		}
		for _, name := range names {
			if seen[name] {
				p.addError(fmt.Sprintf(
					"SyntaxError: duplicate parameter name '%s' is not allowed with a non-simple parameter list", name))
				return
			}
			seen[name] = true
		}
	}
}

// collectPatternNames 把解构模式里的所有绑定名收集到 out (数组/对象可嵌套)。
// 只收集 Identifier 目标; 空洞 (Target==nil) 与默认值表达式跳过。
func collectPatternNames(expr ast.Expression, out *[]string) {
	switch n := expr.(type) {
	case *ast.Identifier:
		*out = append(*out, n.Value)
	case *ast.ArrayPattern:
		for _, e := range n.Elements {
			if e == nil || e.Target == nil {
				continue
			}
			collectPatternNames(e.Target, out)
		}
	case *ast.ObjectPattern:
		for _, pr := range n.Properties {
			if pr == nil || pr.Value == nil {
				continue
			}
			collectPatternNames(pr.Value, out)
		}
	}
}
