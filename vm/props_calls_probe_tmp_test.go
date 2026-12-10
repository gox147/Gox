package vm

// 临时探针（第三十三批测量用，不进生产语义）：把 props_hot / calls_hot 负载
// 原样搬进 vm 包基准，供 go test -cpuprofile 采「谁贵」的函数级剖面。
// 负载与 scripts/bench/props_hot.js、calls_hot.js 逐行一致，仅去掉 console.log
// （vm 包内无 stdlib console）。

import "testing"

const propsHotProbeSrc = `
function Vec(x, y) { this.x = x; this.y = y; }
Vec.prototype.len2 = function () { return this.x * this.x + this.y * this.y; };
const v = new Vec(1, 2);
let s = 0;
for (let i = 0; i < 6000000; i++) {
  s += v.x;
  v.y = s & 7;
  s = (s ^ v.y) & 1023;
}
for (let i = 0; i < 300000; i++) {
  s = (s + v.len2()) & 1048575;
}
s;
`

const callsHotProbeSrc = `
function add(a, b) { return a + b; }
const o = { bias: 3, m(a) { return a + this.bias; } };
let t = 0;
for (let i = 0; i < 2000000; i++) {
  t = add(t, i) & 1048575;
}
for (let i = 0; i < 500000; i++) {
  t = o.m(t) & 1048575;
}
t;
`

func BenchmarkPropsHotProbe(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := EvalVM(propsHotProbeSrc); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCallsHotProbe(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := EvalVM(callsHotProbeSrc); err != nil {
			b.Fatal(err)
		}
	}
}
