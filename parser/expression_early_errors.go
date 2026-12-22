package parser

import (
	"github.com/14752222/Gox/ast"
	"github.com/14752222/Gox/lexer"
)

// 本文件集中处理「表达式静态语义早期错误」(sec-*-static-semantics-early-errors)。
// 这些错误必须在解析期报 SyntaxError —— 若漏到运行期，test262 的
// `negative: phase: parse` 用例会因为先执行了 $DONOTEVALUATE() 而被判失败。
//
// 括号对早错的隔离是本文件的关键难点：Gox 的 AST 不为分组表达式建独立节点
// (`(a && b)` 直接返回内部的 *ast.LogicalExpression)，因此单看 AST 节点类型
// 无法区分 `0 && 0 ?? true`（非法）与 `(0 && 0) ?? true`（合法）。
// groupedExprs 记录 parseGroupedOrArrow 返回的节点指针，供下面的判定查询。

// markGrouped 记号一个表达式节点来自括号表达式。
func (p *Parser) markGrouped(e ast.Expression) {
	if e == nil {
		return
	}
	if p.groupedExprs == nil {
		p.groupedExprs = make(map[ast.Expression]bool)
	}
	p.groupedExprs[e] = true
}

// isGrouped 报告表达式节点是否直接来自括号表达式。
func (p *Parser) isGrouped(e ast.Expression) bool {
	return p.groupedExprs[e]
}

// checkExponentiationUnaryBase 实现 sec-exp-operator-static-semantics-early-errors:
// `ExponentiationExpression : UpdateExpression ** ExponentiationExpression` 的
// 左操作数只能是 UpdateExpression；前缀一元运算符 (delete/void/typeof/+/-/~/!)
// 直接作 `**` 左操作数属于 SyntaxError，必须用括号消歧。
// 注意 `++x ** 2` / `--x ** 2` 是合法的 (UpdateExpression)，不在此列。
func (p *Parser) checkExponentiationUnaryBase(left ast.Expression) {
	u, ok := left.(*ast.UnaryExpression)
	if !ok || !u.Prefix || p.isGrouped(left) {
		return
	}
	switch u.Operator {
	case "delete", "void", "typeof", "+", "-", "~", "!":
		p.addError("SyntaxError: Unary operator used immediately before exponentiation expression. Parenthesis must be used to disambiguate operator precedence")
	}
}

// coalesceMixIllegal 报告两个逻辑运算符是否构成「?? 与 &&/|| 无括号混用」。
func coalesceMixIllegal(opA, opB string) bool {
	if opA == "??" {
		return opB == "&&" || opB == "||"
	}
	if opB == "??" {
		return opA == "&&" || opA == "||"
	}
	return false
}

// checkCoalesceMix 实现 sec-coalesceexpression-static-semantics-early-errors:
// `??` 不得与 `&&` / `||` 在同一无括号的表达式中直接混用。
// 分别检查左/右操作数：
//   - `0 && 0 ?? true`：左结合先生成 && 节点，再作为 ?? 的 left 进入这里；
//   - `0 ?? 0 && true`：?? 的右操作数被解析成 && 节点（优先级 AND > NULLISH）。
// 括号隔离的情况由 isGrouped 排除。
func (p *Parser) checkCoalesceMix(op string, operand ast.Expression) {
	log, ok := operand.(*ast.LogicalExpression)
	if !ok || p.isGrouped(operand) {
		return
	}
	if coalesceMixIllegal(op, log.Operator) {
		p.addError("SyntaxError: Cannot mix '??' with '&&' or '||' without parentheses")
	}
}

// isOptionalChainExpr 报告节点是否为未加括号的可选链表达式。
func (p *Parser) isOptionalChainExpr(e ast.Expression) bool {
	if p.isGrouped(e) {
		return false
	}
	switch e.(type) {
	case *ast.OptionalMemberExpression, *ast.OptionalCallExpression:
		return true
	}
	return false
}

// checkOptionalChainTaggedTemplate 实现 sec-optchain-static-semantics-early-errors:
// OptionalChain 不得直接作为模板字面量的 tag（`a?.b`hello`` / `a?.b()`hello`` 皆
// SyntaxError），但括号可以隔离 (`(a?.b)`hello`` 合法)。
func (p *Parser) checkOptionalChainTaggedTemplate(tag ast.Expression) {
	if p.isOptionalChainExpr(tag) {
		p.addError("SyntaxError: Invalid tagged template on optional chain")
	}
}

// checkDuplicateProtoProperty 实现 sec-__proto__-property-names-in-object-initializers:
// PropertyNameList 中不得出现两个及以上来自 `PropertyName : AssignmentExpression`
// 形式的 `__proto__` 定义。方法、访问器与 shorthand 不属于该产生式。
// 返回 true 表示检测到重复 —— 调用方须登记到 pendingDuplicateProto，待语句
// 收尾确认未被解构赋值目标消费后再报早错 (cover grammar)。
func (p *Parser) checkDuplicateProtoProperty(props []*ast.Property) bool {
	count := 0
	for _, pr := range props {
		if pr == nil || pr.Computed || pr.Shorthand || pr.CoverInitialized || pr.Kind != ast.PROP_INIT {
			continue
		}
		if _, isFn := pr.Value.(*ast.FunctionExpression); isFn {
			continue
		}
		id, ok := pr.Key.(*ast.Identifier)
		if !ok || id.Value != "__proto__" {
			continue
		}
		if id.Token.Type != lexer.IDENTIFIER && id.Token.Type != lexer.STRING_LITERAL {
			continue
		}
		count++
		if count >= 2 {
			return true
		}
	}
	return false
}

// checkAccessorParameters 实现 sec-method-definitions 对 get/set 访问器的形参早错:
// getter 必须零形参, setter 必须恰好一个非 rest 形参, 且均不得有重复名。
func (p *Parser) checkAccessorParameters(kind ast.PropertyKind, params []*ast.Parameter) {
	if kind == ast.PROP_GETTER && len(params) != 0 {
		p.addError("SyntaxError: getter must have no formal parameters")
	} else if kind == ast.PROP_SETTER {
		if len(params) != 1 {
			p.addError("SyntaxError: setter must have exactly one formal parameter")
		} else if params[0] != nil && params[0].Rest {
			p.addError("SyntaxError: setter parameter may not be a rest parameter")
		}
	}
	p.checkUniqueParamNames(params)
}

// checkShorthandPropertyKey 实现对象字面量 shorthand 的 IdentifierReference 早错:
//   - 计算属性名 `[x]` 与非标识符字面量键 `0` / `'a'` 不能作 shorthand;
//   - 严格模式下 FutureReservedWord (implements/interface/let/package/private/
//     protected/public/static/yield) 与 eval/arguments 不能作 IdentifierReference;
//   - 生成器/async 修饰符后的裸名字 `* foo` / `async foo` 缺少形参列表。
func (p *Parser) checkShorthandPropertyKey(computed, prefixed bool, id *ast.Identifier) {
	if prefixed {
		p.addError("SyntaxError: generator/async method must have a parameter list")
		return
	}
	if computed {
		p.addError("SyntaxError: computed property name cannot be used as shorthand")
		return
	}
	switch id.Token.Type {
	case lexer.INT_LITERAL, lexer.FLOAT_LITERAL, lexer.BIGINT_LITERAL,
		lexer.STRING_LITERAL, lexer.TRUE, lexer.FALSE, lexer.NULL:
		p.addError("SyntaxError: shorthand property must be an identifier reference")
		return
	}
	if shorthandKeyIsReserved(id.Token) ||
		(p.strict && (isStrictReservedWordName(id.Value) || id.Value == "eval" || id.Value == "arguments")) {
		p.addError("SyntaxError: invalid shorthand property name")
	}
}

// checkStrictReservedAssignment 报告严格模式下 FutureReservedWord 作简单赋值
// 目标的早错 (ES2023 §13.15.1 AssignmentTargetType: IdentifierReference 在
// strict 下若 StringValue 是 implements/interface/let/package/private/
// protected/public/static/yield 返回 strict)。
// 与 checkStrictEvalArgumentsIdent 并列, 仅作用在赋值/更新目标 —— 属性名与
// 非 strict 代码不受影响。
func (p *Parser) checkStrictReservedAssignment(id *ast.Identifier, context string) {
	if id == nil || !p.strict {
		return
	}
	if isStrictReservedWordName(id.Value) {
		p.addError("SyntaxError: '" + id.Value + "' is not allowed as " + context + " in strict mode")
	}
}
