package parser

import (
	"testing"

	"github.com/14752222/Gox/ast"
	"github.com/14752222/Gox/lexer"
)

// ===== ImportCall 第二实参 (Import Attributes) + 可选尾逗号（持续攻坚 round45）=====
//
// 规范 sec-import-call:
//
//	import( AssignmentExpression )
//	import( AssignmentExpression , AssignmentExpression ,opt )
//
// 第二实参后允许一个尾逗号。历史 bug: parseDynamicImport 解析完第二实参后用
// curTokenIs(COMMA) 判尾逗号, 但 parseExpression 把 cur 停在属性表达式末 token、
// 逗号留在 peek ⇒ 尾逗号没吃掉, 紧接的 expectPeek(RPAREN) 撞上逗号报错;
// 空段形态 `import(spec,)` 又在收口时错误越过 ')' ⇒ 链式 `.then` 丢失。
// test262 的 *-import-attributes-trailing-comma-second 族整片编译期失败。

// parseFirstImportExpr 解析一段源码并返回首条表达式语句里的 DynamicImportExpression。
func parseDynamicImportExpr(t *testing.T, src string) *ast.DynamicImportExpression {
	t.Helper()
	p := New(lexer.New(src))
	prog := p.ParseProgram()
	if p.Errors().HasErrors() {
		t.Fatalf("%q: 解析报错: %s", src, p.Errors().String())
	}
	if len(prog.Statements) == 0 {
		t.Fatalf("%q: 没有语句", src)
	}
	es, ok := prog.Statements[0].(*ast.ExpressionStatement)
	if !ok {
		t.Fatalf("%q: 首语句不是 ExpressionStatement, 是 %T", src, prog.Statements[0])
	}
	di, ok := es.Expression.(*ast.DynamicImportExpression)
	if !ok {
		t.Fatalf("%q: 表达式不是 DynamicImportExpression, 是 %T", src, es.Expression)
	}
	return di
}

func TestImportCallTrailingComma(t *testing.T) {
	cases := []struct {
		src           string
		wantAttrs     bool
		wantPhase     string
	}{
		{`import("m");`, false, ""},
		{`import("m",);`, false, ""},
		{`import("m", {});`, true, ""},
		{`import("m", {},);`, true, ""},
		{`import("m", { type: "json" });`, true, ""},
		{`import("m", { type: "json" },);`, true, ""},
		{`import.source("m");`, false, "source"},
		{`import.source("m", {},);`, true, "source"},
		{`import.defer("m", {},);`, true, "defer"},
	}
	for _, c := range cases {
		di := parseDynamicImportExpr(t, c.src)
		if di.HasAttributes != c.wantAttrs {
			t.Errorf("%q: HasAttributes=%v, want %v", c.src, di.HasAttributes, c.wantAttrs)
		}
		if di.Phase != c.wantPhase {
			t.Errorf("%q: Phase=%q, want %q", c.src, di.Phase, c.wantPhase)
		}
	}
}

// TestImportCallTrailingCommaThenChain 钉住收口 token 位置: 尾逗号形态之后
// 的 `.then` 必须仍被当作 ImportCall 结果的方法链 (cur 停在 ')' 而非越过)。
func TestImportCallTrailingCommaThenChain(t *testing.T) {
	p := New(lexer.New(`import("m", {},).then(f);`))
	prog := p.ParseProgram()
	if p.Errors().HasErrors() {
		t.Fatalf("链式解析报错: %s", p.Errors().String())
	}
	if len(prog.Statements) != 1 {
		t.Fatalf("期望 1 条语句, 得到 %d", len(prog.Statements))
	}
	es := prog.Statements[0].(*ast.ExpressionStatement)
	// 顶层应是 CallExpression: import(...).then(f)；其 Function 是 MemberExpression。
	call, ok := es.Expression.(*ast.CallExpression)
	if !ok {
		t.Fatalf("期望顶层 CallExpression (.then(f)), 得到 %T", es.Expression)
	}
	if _, ok := call.Function.(*ast.MemberExpression); !ok {
		t.Fatalf("期望 .then 方法是 MemberExpression, 得到 %T", call.Function)
	}
}
