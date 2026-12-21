package parser

import "testing"

// ===== 持续攻坚 round50: for-of / for-await-of 赋值解构目标根因簇 =====
//
// 规范 (sec-for-in-and-for-of-statements):
//
//	ForOfHead : for ( LeftHandSideExpression of AssignmentExpression )
//
// 无声明关键字的 for-of 头部左侧是**赋值目标**，解构形态属于
// AssignmentPattern —— 每个目标位置是 DestructuringAssignmentTarget
// (LeftHandSideExpression)，可以是任意成员表达式（含对象字面量基座、
// 计算属性、rest 目标成员等），而不是声明绑定文法里只认标识符/简单成员的
// BindingPattern。
//
// 旧实现让 parseForOfLHS 的解构分支直接走 parseDestructuringPattern（声明
// 绑定文法），于是 for ([{}[fn()]] of xs) / for ({...src.y} of xs) /
// for ({x: {get y(){}}.y} of xs) 这类合法目标全部在解析期报错（test262
// for-of dstr / for-await-of 生成用例整簇 30 条）。现改为按表达式 cover
// 文法解析后经 literalToPattern 转模式（与 `({a} = x)` 同一条路径）。
func TestForOfDestructuringAssignmentTarget(t *testing.T) {
	valid := []string{
		// 简单数组/对象解构赋值目标
		`for ([a, b] of xs) {}`,
		`for ({a, b: c} of xs) {}`,
		// 成员目标（标识符基座）
		`for ([a.b, a[k]] of xs) {}`,
		// 对象字面量基座的成员目标（旧实现卡在 parseObjectPatternTarget）
		`for ([ {}[f()] , ] of xs) {}`,
		`for ({ x: { get y() { return 1; } }.y } of xs) {}`,
		// rest 目标是成员表达式（旧实现报 object rest must be the last property）
		`for ({...src.y} of xs) {}`,
		`for ([x, ...{}[yield]] of xs) {}`,
		// 默认值里的 in 表达式仍按 AssignmentExpression 解析
		`for ([x = 0 in {}] of xs) {}`,
		// for-await-of 共用同一条 LHS 路径
		`async function f() { for await ([ {}[g()] ] of xs) {} }`,
		`async function f() { for await ({...src.y} of xs) {} }`,
	}
	for _, src := range valid {
		t.Run("valid/"+src, func(t *testing.T) {
			if _, ok := parseSrc(t, src); !ok {
				t.Errorf("期望合法但报错: %s", src)
			}
		})
	}

	invalid := []string{
		// 调用表达式不是合法赋值目标
		`for ([f()] of xs) {}`,
		`for ({a: f()} of xs) {}`,
		`for ({...f()} of xs) {}`,
		// rest 必须最后
		`for ([...a, b] of xs) {}`,
		`for ({...a, b} of xs) {}`,
	}
	for _, src := range invalid {
		t.Run("invalid/"+src, func(t *testing.T) {
			if _, ok := parseSrc(t, src); ok {
				t.Errorf("期望早错但解析通过: %s", src)
			}
		})
	}
}
