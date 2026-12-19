package stdlib_test

// ShadowRealm 簇的语义闸门 (round11)：test262 同机全量 A/B 证明 built-ins +134 例
// （ShadowRealm 57/64 + $262.createRealm 解锁的跨 realm 用例 77 例）零退潮，
// 这里钉住本轮独有的根因行为，防止后续改动把边界语义改回去：
//   - evaluate 返回原始值原样跨界，函数包装为可调用 WrappedFunction；
//   - 每个实例持有独立 realm，内 realm 的全局状态不外泄到调用 realm；
//   - 非可调用对象不能跨边界（evaluate 返回值 / WrappedFunction 传参均 TypeError）；
//   - 品牌检查：非实例 receiver 调用原型方法抛 TypeError。
import (
	"testing"

	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/stdlib"
	"github.com/14752222/Gox/vm"
)

func evalShadowRealm(t *testing.T, src string) object.Value {
	t.Helper()
	v, err := vm.EvalWithGlobals(src, stdlib.SetupGlobals())
	if err != nil {
		t.Fatalf("EvalWithGlobals(%q): %v", src, err)
	}
	return v
}

func TestShadowRealmRound11Semantics(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "evaluate primitives cross boundary",
			src: `(() => {
				const r = new ShadowRealm();
				return r.evaluate('1+1') + ':' + r.evaluate('"hi"') + ':' + r.evaluate('typeof Symbol()');
			})()`,
			want: "2:hi:symbol",
		},
		{
			name: "evaluate callable wraps and is callable across boundary",
			src: `(() => {
				const r = new ShadowRealm();
				const f = r.evaluate('(a) => a + 1');
				return typeof f + ':' + f(41);
			})()`,
			want: "function:42",
		},
		{
			name: "each instance has an isolated realm",
			src: `(() => {
				const r1 = new ShadowRealm();
				const r2 = new ShadowRealm();
				r1.evaluate('globalThis.leak = 7');
				return typeof globalThis.leak + ':' + r2.evaluate('typeof leak');
			})()`,
			want: "undefined:undefined",
		},
		{
			name: "non-callable object cannot cross boundary on return",
			src: `(() => {
				const r = new ShadowRealm();
				try { r.evaluate('({})'); return 'no-throw'; }
				catch (e) { return e.name + ':' + (e.constructor === TypeError); }
			})()`,
			want: "TypeError:true",
		},
		{
			name: "non-callable object cannot cross boundary as argument",
			src: `(() => {
				const r = new ShadowRealm();
				const f = r.evaluate('(x) => typeof x');
				try { f({}); return 'no-throw'; }
				catch (e) { return e.name + ':' + (e.constructor === TypeError); }
			})()`,
			want: "TypeError:true",
		},
		{
			name: "brand check on incompatible receiver",
			src: `(() => {
				try { ShadowRealm.prototype.evaluate.call({}, '1'); return 'no-throw'; }
				catch (e) { return e.name + ':' + (e.constructor === TypeError); }
			})()`,
			want: "TypeError:true",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := object.ToString(evalShadowRealm(t, tc.src))
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
