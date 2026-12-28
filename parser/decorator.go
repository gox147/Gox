package parser

import (
	"github.com/14752222/Gox/ast"
	"github.com/14752222/Gox/lexer"
)

// parseDecoratorList 解析并消费开头的装饰器列表 (`@ Decorator ...`)。
// 入口 curToken 为首个 AT, 返回时 curToken 停在装饰器列表之后的 token
// (即 class / 类成员名 / 语句关键字等)。
//
// 语法 (ES2025 Decorators):
//
//	Decorator :
//	  @ DecoratorMemberExpression
//	  @ DecoratorParenthesizedExpression
//	  @ DecoratorCallExpression
//	DecoratorMemberExpression :
//	  IdentifierReference
//	  DecoratorMemberExpression . IdentifierName
//	  DecoratorMemberExpression . PrivateIdentifier
//	DecoratorCallExpression :
//	  DecoratorMemberExpression Arguments
//
// 当前阶段只做**语法解析与校验**, 装饰器求值/应用留给后续语义实现;
// test262 的 decorator/syntax/valid 族只断言语法合法 (不断言装饰效果)。
// 严格校验装饰器表达式的形态可避免把非法 `@` 用法静默放行。
func (p *Parser) parseDecoratorList() {
	for p.curTokenIs(lexer.AT) {
		before := p.pos
		p.nextToken() // 移到装饰器表达式首 token
		p.parseDecorator()
		// 错误恢复兜底: 保证循环必然前进, 避免畸形输入死循环
		if p.pos <= before {
			p.nextToken()
		}
	}
}

// isDecoratorIdentStart 报告 token 能否作为 DecoratorMemberExpression 的
// IdentifierReference 起点。await / yield 在非对应语境下是合法标识符引用,
// 对应 test262 的 decorator-member-expr-identifier-reference-{await,yield}.js。
func isDecoratorIdentStart(t lexer.TokenType) bool {
	return t == lexer.IDENTIFIER || t == lexer.AWAIT || t == lexer.YIELD ||
		t == lexer.ASYNC || t == lexer.OF || isKeywordProperty(t)
}

func (p *Parser) parseDecorator() {
	switch {
	case p.curTokenIs(lexer.LPAREN):
		// @(Expression): 括号表达式本身即完整装饰器, 不再接实参列表。
		p.nextToken()
		if p.parseExpression(LOWEST) == nil {
			return
		}
		if !p.expectPeek(lexer.RPAREN) {
			p.addError("SyntaxError: expected ')' after decorator parenthesized expression")
			return
		}
		p.nextToken() // 越过收尾 ')'，停在装饰器之后的 token
	case isDecoratorIdentStart(p.curToken().Type):
		if p.parseDecoratorMember() != nil {
			// DecoratorCallExpression: 仅在成员链末尾允许一次 Arguments。
			// parseArguments 返回时 curToken 停在 ')' 上, 需再前进一步。
			if p.curTokenIs(lexer.LPAREN) {
				p.parseArguments()
				p.nextToken()
			}
		}
	default:
		p.addError("SyntaxError: unexpected token after '@' decorator")
		// 防死循环: 跳过无法识别的 token
		p.nextToken()
	}
}

// parseDecoratorMember 解析 DecoratorMemberExpression, 返回时 curToken 停在
// 成员链之后的下一个 token (如 '(' / class / 类成员名 / 分号)。
func (p *Parser) parseDecoratorMember() ast.Expression {
	var expr ast.Expression = &ast.Identifier{
		Token: p.curToken(),
		Value: p.curToken().Literal,
	}
	p.nextToken()
	for p.curTokenIs(lexer.DOT) {
		p.nextToken() // 移到属性名
		switch {
		case p.curTokenIs(lexer.PRIVATE_NAME):
			// @C.#m: 装饰器成员表达式允许点号私有名。
			// 注意不走 notePrivateRef: DecoratorMemberExpression 的
			// PrivateIdentifier 不受类体私有名引用早错约束。
			expr = &ast.MemberExpression{Token: p.curToken(), Object: expr, Private: p.curToken().Literal}
			p.nextToken()
		case p.curTokenIs(lexer.IDENTIFIER) || isKeywordProperty(p.curToken().Type):
			expr = &ast.MemberExpression{
				Token:    p.curToken(),
				Object:   expr,
				Property: &ast.Identifier{Token: p.curToken(), Value: p.curToken().Literal},
			}
			p.nextToken()
		default:
			p.addError("SyntaxError: expected property name after '.' in decorator")
			return nil
		}
	}
	return expr
}

// isFunctionNameAhead 报告 peekToken 能否作为 function 声明/表达式的绑定名。
// sloppy 脚本里 await / yield 是合法标识符 (`function await() {}`、
// `function yield() {}`), 但严格模式、模块、类静态块及生成器体内禁止。
// test262 的装饰器 valid 语法用例即用 `function await() {}` / `function yield() {}`
// 作装饰器引用目标, 旧实现只认 IDENTIFIER 导致整族误报 SyntaxError。
func (p *Parser) isFunctionNameAhead() bool {
	t := p.peekToken().Type
	if t == lexer.IDENTIFIER {
		return true
	}
	if p.strict || p.module || p.staticBlockDepth > 0 {
		return false
	}
	switch t {
	case lexer.AWAIT:
		return !p.allowAwait
	case lexer.YIELD:
		return !p.allowYield
	}
	return false
}

// isGeneratorFunctionNameAhead 报告生成器函数的名字 token 能否作绑定名。
// 生成器的 BindingIdentifier 处于 [+Yield] 语境, yield 不能作名字;
// async 生成器额外处于 +Await 语境, await 同样禁止
// (test262 expressions/generators/yield-as-generator-expression-binding-identifier.js、
// expressions/async-generator/early-errors-expression-{await,yield}-as-function-binding-identifier.js)。
func (p *Parser) isGeneratorFunctionNameAhead(isAsync bool) bool {
	t := p.peekToken().Type
	if isAsync && t == lexer.AWAIT {
		return false
	}
	return t == lexer.IDENTIFIER
}

// parseDecoratedClassExpression 是 lexer.AT 的 prefix 解析入口:
// `@dec ... class ...` 在表达式位置 (如 `var C = @dec class {}`)。
func (p *Parser) parseDecoratedClassExpression() ast.Expression {
	p.parseDecoratorList()
	if !p.curTokenIs(lexer.CLASS) {
		p.addError("SyntaxError: decorators are only valid on class declarations or expressions")
		return nil
	}
	return p.parseClassExpression()
}
