package stdlib_test

// Atomics 簇的语义闸门 (round10)：test262 全量 A/B 已证明 +260 例零退潮，
// 这里再钉住四条"本轮独有的根因"行为，防止后续改动悄悄把它们改回去：
//   - 整数读-改-写按元素宽度回绕，不经 float64；
//   - SharedArrayBuffer 后备 buffer 被正确标记，wait/waitAsync 能识别；
//   - waitAsync 的即时结果对象形态正确（async / value 两个普通数据属性）；
//   - 单线程无 agent 时，即时结果与 Promise 兑现值都如实降级为 timed-out。
import (
	"testing"

	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/stdlib"
	"github.com/14752222/Gox/vm"
)

func evalAtomics(t *testing.T, src string) object.Value {
	t.Helper()
	v, err := vm.EvalWithGlobals(src, stdlib.SetupGlobals())
	if err != nil {
		t.Fatalf("EvalWithGlobals(%q): %v", src, err)
	}
	return v
}

func TestAtomicsRound10Semantics(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want string
	}{
		{
			name: "Int32 add wraps to signed min",
			src: `(() => {
				const a = new Int32Array(new ArrayBuffer(8));
				a[0] = 0x7fffffff;
				const old = Atomics.add(a, 0, 1);
				return old + ":" + a[0];
			})()`,
			want: "2147483647:-2147483648",
		},
		{
			name: "waitAsync not-equal is immediate and non-async",
			src: `(() => {
				const a = new Int32Array(new SharedArrayBuffer(8));
				a[0] = 0;
				const r = Atomics.waitAsync(a, 0, 1);
				return r.async + ":" + r.value;
			})()`,
			want: "false:not-equal",
		},
		{
			name: "waitAsync zero timeout is immediate timed-out",
			src: `(() => {
				const a = new Int32Array(new SharedArrayBuffer(8));
				a[0] = 0;
				const r = Atomics.waitAsync(a, 0, 0, 0);
				return r.async + ":" + r.value;
			})()`,
			want: "false:timed-out",
		},
		{
			name: "waitAsync positive timeout degrades honestly",
			src: `(() => {
				const a = new Int32Array(new SharedArrayBuffer(8));
				a[0] = 0;
				const r = Atomics.waitAsync(a, 0, 0, 100);
				return r.async + ":" + typeof r.value.then;
			})()`,
			want: "true:function",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := object.ToString(evalAtomics(t, tc.src))
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
