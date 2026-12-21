package parser

import (
	"testing"

	"github.com/14752222/Gox/ast"
	"github.com/14752222/Gox/lexer"
)

// 持续攻坚 round47: `import defer * as ns from "m"` 的 defer 必须是**相位关键字**,
// 只有 namespace 形态才置位; 默认绑定名叫 defer 的普通 import 不能被误伤。
func TestImportDeferPhaseParsing(t *testing.T) {
	cases := []struct {
		src         string
		want        bool
		ns          string
		defaultName string
	}{
		{`import defer * as ns from "./m.js";`, true, "ns", ""},
		{`import defer from "./m.js";`, false, "", "defer"},
		{`import * as defer from "./m.js";`, false, "defer", ""},
		{`import defer, { x } from "./m.js";`, false, "", "defer"},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			p := New(lexer.New(tc.src))
			program := p.ParseProgram()
			if p.Errors().HasErrors() {
				t.Fatalf("解析失败: %s", p.Errors().String())
			}
			var imp *ast.ImportDeclaration
			for _, s := range program.Statements {
				if i, ok := s.(*ast.ImportDeclaration); ok {
					imp = i
					break
				}
			}
			if imp == nil {
				t.Fatal("没有解析出 ImportDeclaration")
			}
			if imp.IsDefer != tc.want {
				t.Errorf("IsDefer = %v, 想要 %v", imp.IsDefer, tc.want)
			}
			if imp.Namespace != tc.ns {
				t.Errorf("Namespace = %q, 想要 %q", imp.Namespace, tc.ns)
			}
			if imp.DefaultName != tc.defaultName {
				t.Errorf("DefaultName = %q, 想要 %q", imp.DefaultName, tc.defaultName)
			}
		})
	}
}
