package vm

// ===== 闸门: 超指令「旋钮化栈搬运」不许改变可观察行为 (T3-4 第三十三批) =====
//
// ## 为什么先立这条闸门
//
// §12.35.1 / §12.36.8 的结论是: 属性/调用负载上最大的份额不是属性查找,
// 是**栈搬运** —— `LOAD_GLOBAL`+`DUP`+`POP`+`CONST` 在 props_hot 上占 47.6%、
// `LOAD`+`POP` 在 calls_hot 上占 27.5%。想在这条线上再往前走, 唯一有量的
// 方向是"把固定形态的几条指令合成一条"。
//
// 但合成会把几条指令**逐个**承担的错误与语义挪进一个执行体里: TDZ 的
// ReferenceError、const 赋值的 TypeError、未定义名字的 ReferenceError、
// `eval` 对帧槽位的直接改写、`debugger` 的暂停语义…… 漏掉一条, 单测大概率
// 看不出来 (它会安静地少抛一次异常), 而用数字是**发现不了**的。所以闸门的
// 形态是: 同一段脚本, 旋钮开/关两侧必须给出**完全相同**的 stdout 与结果,
// 且语料本身有输出 (否则"两侧一致"可能只是因为旋钮没接上)。
//
// ## 旋钮的形态
//
// 超指令默认**关闭** (见 vm/exec.go 的 superInsnOn): 未验证的优化不进默认
// 路径, 与本仓 `-tags opcost` 的尺子同一条纪律。闸门额外做一次"变异自检":
// 故意注入一条"少一次 TDZ 检查"的合成体, 闸门必须能把它判红 —— 否则这条
// 闸门等于没接线 (自检不过时整条闸门自检失败, 不是跳过)。

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/14752222/Gox/compiler"
	"github.com/14752222/Gox/lexer"
	"github.com/14752222/Gox/parser"
	"github.com/14752222/Gox/stdlib"
)

// superInsnSandbox 是闸门的一次"跑一遍": 完整管线 (stdlib 全局环境),
// console.log 输出被重定向到 buffer。旋钮状态由调用方给定。
type superInsnSandbox struct {
	out  strings.Builder
	err  error
	last string // 最后一个表达式的值 (Inspect 形式)
}

// run 编译并执行 src。编译/解析错误直接 fail (语料必须是合法脚本)。
func (s *superInsnSandbox) run(t *testing.T, src string, on bool) {
	t.Helper()
	prev := superInsnOn
	superInsnOn = on
	defer func() { superInsnOn = prev }()

	l := lexer.New(src)
	p := parser.New(l)
	prog := p.ParseProgram()
	if p.Errors().HasErrors() {
		t.Fatalf("parse errors: %s", p.Errors().String())
	}
	c := compiler.New()
	if err := c.Compile(prog); err != nil {
		t.Fatalf("compile: %v", err)
	}

	// console.log 直接写进程 stdout (stdlib/console.go), 所以闸门在进程层面
	// 把 fd 1 临时换到一个管道上抓回来 —— 这样抓到的是**副作用本身**,
	// 而不是某个可被"顺手改掉"的输出钩子。
	out := captureStdout(t, func() {
		v := NewWithGlobals(c.Bytes(), c.Constants(), c.NumLocals(), stdlib.SetupGlobals())
		if err := v.RunCompiled(c); err != nil {
			s.err = v.uncaughtError(err)
		}
		s.last = v.LastPopped().Inspect()
	})
	s.out.WriteString(out)
}

// captureStdout 在进程层面把 fd 1 换成临时文件, 跑完 fn 后读回内容。
// 说明: 本闸门只串行使用 (不 t.Parallel), 否则并发用例会互相截获输出 ——
// 这在测试里的收益远小于代价, 所以显式串行。
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	f, err := os.CreateTemp("", "gox-superinsn-*.out")
	if err != nil {
		t.Fatalf("CreateTemp: %v", err)
	}
	os.Stdout = f
	func() {
		defer func() { os.Stdout = old }()
		fn()
	}()
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	os.Remove(f.Name())
	return string(b)
}

// superInsnCases 是闸门的语料: 每一条都让某一类"合成后容易丢掉"的语义
// 落在热循环里跑几次 (而不仅是一次), 这样"少抛一次"会变成"没抛出"。
var superInsnCases = []struct {
	name string
	src  string
}{
	// ① 正常读-改-写: 顶层 let 在循环里被赋值
	{"top-let-rmw", `
let s = 0;
for (let i = 0; i < 500; i++) { s = s + i; }
console.log("s=" + s);
`},
	// ② 顶层 const 赋值必须抛 TypeError
	{"top-const-assign", `
const k = 1;
let caught = "";
try { for (let i = 0; i < 3; i++) { k = i; } } catch (e) { caught = e.constructor.name; }
console.log("caught=" + caught + " k=" + k);
`},
	// ③ TDZ: 函数体内对尚未初始化的顶层 let 赋值, sloppy 下必须 ReferenceError
	{"tdz-sloppy", `
function w() { try { x = 1; return "ok"; } catch (e) { return e.constructor.name; } }
console.log("w=" + w());
let x = 2;
console.log("x=" + x);
`},
	// ④ 未定义名字的赋值/读取: 每次都抛, 不是第一次之后才抛
	{"undefined-name-in-loop", `
let msg = "";
for (let i = 0; i < 4; i++) {
  try { msg += notDefinedVar + ";"; } catch (e) { msg += e.constructor.name + ";"; }
}
console.log(msg);
`},
	// ⑤ 局部 let 的读-改-写与闭包捕获
	{"local-let-closure", `
function f() {
  let acc = 0;
  const add = (v) => { acc += v; return acc; };
  for (let i = 0; i < 200; i++) { add(i & 3); }
  return acc;
}
console.log("acc=" + f());
`},
	// ⑥ 逐迭代闭包必须各自捕获本轮的值
	{"per-iteration-closure", `
const fns = [];
for (let i = 0; i < 5; i++) { fns.push(() => i); }
console.log(fns.map(f => f()).join(","));
`},
	// ⑦ 全局读取访问器必须走 getter
	{"global-accessor", `
Object.defineProperty(globalThis, "g", { get() { return 42; }, configurable: true });
let t = 0;
for (let i = 0; i < 100; i++) { t += g; }
console.log("t=" + t);
`},
	// ⑧ try/catch 与循环组合: 抛出的错误必须每次都被捕获, 异常后栈平衡
	{"throw-in-loop", `
let n = 0;
for (let i = 0; i < 300; i++) {
  try { if (i % 7 === 0) { throw new Error("boom" + i); } n++; } catch (e) { }
}
console.log("n=" + n);
`},
	// ⑨ 属性读-改-写与自增
	{"prop-rmw", `
function V(x) { this.x = x; }
const v = new V(1);
let s = 0;
for (let i = 0; i < 500; i++) { s += v.x; v.x = s & 7; s = (s ^ v.x) & 1023; }
console.log("s=" + s);
`},
	// ⑩ debugger 语句在旋钮开/关两侧都必须不改变可见行为
	{"debugger-noop", `
let z = 0;
for (let i = 0; i < 10; i++) { debugger; z++; }
console.log("z=" + z);
`},

	// ===== INC_LOCAL 五连配对语料 (第三十七批) =====
	//
	// `i++` 编译为 LOAD slot; DUP; INC; STORE_LEXICAL slot; POP —— 五条指令
	// 每次循环迭代执行一次, 是 POP/DUP 份额里最热的固定形态。旋钮开启后这
	// 五条会被合成, 下列语料把"合成容易丢掉"的语义逐类钉住。

	// ⑪ var 循环计数 (OP_STORE 路径, 与 let 的 STORE_LEXICAL 写回不同)
	{"var-loop-inc", `
var s = 0;
for (var i = 0; i < 100; i++) { s += i; }
console.log("s=" + s + " i=" + i);
`},
	// ⑫ 递减与每轮闭包捕获: i-- 的 STORE_LEXICAL 写回必须尊重 cellFloor
	// (更早轮次已定版闭包不许被回溯改写)
	{"let-dec-closure", `
const fns = [];
for (let i = 4; i > 0; i--) { fns.push(() => i); }
console.log(fns.map(f => f()).join(","));
`},
	// ⑬ BigInt 的 ++ (BigInt ± 1n 路径, 不许走 double)
	{"bigint-inc", `
let b = 9007199254740993n;
let s = 0n;
for (let i = 0; i < 50; i++) { b++; s += b; }
console.log("s=" + s);
`},
	// ⑭ TDZ: 函数体内 ++ 尚未初始化的顶层 let, 每次都必须 ReferenceError
	{"tdz-inc-in-fn", `
function w() { try { y++; return "ok"; } catch (e) { return e.constructor.name; } }
console.log("w=" + w());
let y = 2;
console.log("y=" + y);
`},
	// ⑮ 非数值操作数的 ++: ToNumeric 语义 (undefined → NaN), 不许崩
	{"nonnumeric-inc", `
let u;
let n = 0;
for (let i = 0; i < 3; i++) { u++; n += u; }
console.log("n=" + n);
`},
	// ⑯ ++ 的表达式结果被消费 (x = i++ / 链式): 五连形态不成立, 必须逐条执行
	{"postfix-consumed", `
let i = 0, x = 0, log = "";
for (let k = 0; k < 4; k++) { x = i++; log += x + ":" + i + ";"; }
console.log(log);
`},
	// ⑰ j = i++ 形态 (LOAD 与 STORE 槽位不同): 合成判据必须拒绝, 语义照旧
	{"cross-slot-postfix", `
let i = 0, j = 100;
for (let k = 0; k < 3; k++) { j = i++; }
console.log("j=" + j + " i=" + i);
`},
	// ⑱ 存储后紧跟另一条存储指令再接 POP: `o.p = (x += 1)` 的字节码是
	// DUP; STORE_GLOBAL(x); SET_INDEX; POP。配对判定必须落在"本条存储之后
	// 的 POP"上, 不能把下一条存储及其 POP 当成自己的配对被吞掉 (否则
	// SET_INDEX 整条被跳过, 赋值静默丢失且空基不抛 TypeError)。
	{"store-followed-by-store-pop", `
var o = { p: 0 }, a = [9, 9], x = 1, i = 1;
var msg = "";
try { o.p = x += 1; msg += JSON.stringify(o) + x; } catch (e) { msg += "E1:" + e.constructor.name; }
try { a[i] = x -= 1; msg += JSON.stringify(a) + x; } catch (e) { msg += "E2:" + e.constructor.name; }
var nullBase = null;
try { nullBase.p = x += 1; msg += "NO_THROW"; } catch (e) { msg += "E3:" + e.constructor.name; }
console.log(msg);
`},
}

// TestSuperInsnSemanticsParity 是本批的验收闸门: 逐条语料, 开/关旋钮的
// stdout 与错误文本必须逐字节相同, 且必须真的有输出。
func TestSuperInsnSemanticsParity(t *testing.T) {
	for _, tc := range superInsnCases {
		t.Run(tc.name, func(t *testing.T) {
			var off, on superInsnSandbox
			off.run(t, tc.src, false)
			on.run(t, tc.src, true)
			if off.out.String() != on.out.String() {
				t.Fatalf("stdout 不一致:\n  关: %q\n  开: %q", off.out.String(), on.out.String())
			}
			if e1, e2 := errText(off.err), errText(on.err); e1 != e2 {
				t.Fatalf("错误文本不一致:\n  关: %q\n  开: %q", e1, e2)
			}
			if off.out.Len() == 0 && off.err == nil {
				t.Fatalf("语料没有任何输出 —— 闸门空转比没有闸门更糟")
			}
		})
	}
}

// errText 把 error 归一成可比较的文本 (nil → "")。
func errText(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprint(err)
}

// TestSuperInsnSelfCheck 是闸门的自检: 注入一条**故意**少做一次 TDZ 检查的
// 合成体 (直接写槽位), 上面的对比口径必须能把它判红。
func TestSuperInsnSelfCheck(t *testing.T) {
	src := `
function w() { try { x = 1; return "ok"; } catch (e) { return e.constructor.name; } }
console.log("w=" + w());
let x = 2;
`
	var base superInsnSandbox
	base.run(t, src, false)
	if !strings.Contains(base.out.String(), "w=ReferenceError") {
		t.Fatalf("基线口径变了 (要改成 sloppy 语义?): %q", base.out.String())
	}

	// 变异体: 跳过 TDZ 的存量检查 (§12.35.3 里被这样否掉过的形态)
	func() {
		prev := suppressTDZForTest
		suppressTDZForTest = true
		defer func() { suppressTDZForTest = prev }()
		var mut superInsnSandbox
		mut.run(t, src, false)
		if !strings.Contains(mut.out.String(), "w=ok") {
			t.Fatalf("自检失败: 变异体应当给出 w=ok (少一次 TDZ 检查), 实际 %q —— "+
				"这里没红就说明 parity 闸门测不到\"少抛一次异常\"这类退化", mut.out.String())
		}
	}()
}

// TestSuperInsnIncMutantSelfCheck 是 INC_LOCAL 方向的变异自检 (第三十七批):
// 注入一条**故意把 INC 做成减一**的合成体 (incMutantForTest), 上面的 parity
// 口径必须能把它判红 —— 否则五连合成落地后, "数值步骤算错一档"这类退化
// parity 测不到。
//
// 这个钩子挂在 OP_INC 的存量路径上 (与旋钮无关), 所以在合成落地**之前**
// 就能自检 —— 闸门先于优化, 是本仓的纪律。
func TestSuperInsnIncMutantSelfCheck(t *testing.T) {
	src := `
let s = 0;
for (let i = 0; i < 10; i += 1) { s++; }
console.log("s=" + s);
`
	var base superInsnSandbox
	base.run(t, src, false)
	if !strings.Contains(base.out.String(), "s=10") {
		t.Fatalf("基线口径变了: %q", base.out.String())
	}

	prev := incMutantForTest
	incMutantForTest = true
	defer func() { incMutantForTest = prev }()
	var mut superInsnSandbox
	mut.run(t, src, false)
	if strings.Contains(mut.out.String(), "s=10") {
		t.Fatalf("自检失败: INC 减一变异体应当给出 s=-10 一类错误值, 实际 %q —— "+
			"这里没红就说明 parity 闸门测不到\"数值步骤算错\"这类退化", mut.out.String())
	}
}
