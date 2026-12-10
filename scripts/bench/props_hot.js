// 属性访问密集口径 (T3-4 第三十一批, 2026-12-10): 单态 GET_PROP / SET_INDEX +
// 原型链方法调用。外层计 wall time —— 越小越好。
//
// 为什么补这条负载: fib28 上 GET_PROP 份额近乎为零 (§12.33.5), 而 GUI 应用的
// 热路径恰恰是"读一个对象字段、写另一个字段"。本脚本把 x/y 的读写与
// Vec.prototype.len2 的方法调用压成主负载, 让属性相关 opcode 的份额第一次
// 可测 (份额表见 docs/performance.md §12.35.1)。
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
console.log("props=" + s);
