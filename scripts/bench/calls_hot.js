// 调用密集口径 (T3-4 第三十一批, 2026-12-10): 普通函数调用 (CALL) +
// 方法调用 (GET_PROP + CALL_METHOD)。外层计 wall time —— 越小越好。
//
// 与 fib28 的区别: fib28 是递归调用 (帧深 28 层, 每层一次 CALL), 本脚本是
// **同层循环里反复调用同一批单态目标**, 更接近 GUI 事件回调的形态,
// 也让 LOAD_GLOBAL (函数名) 的调用点 IC 命中率暴露出来。
function add(a, b) { return a + b; }
const o = { bias: 3, m(a) { return a + this.bias; } };

let t = 0;
for (let i = 0; i < 2000000; i++) {
  t = add(t, i) & 1048575;
}
for (let i = 0; i < 500000; i++) {
  t = o.m(t) & 1048575;
}
console.log("calls=" + t);
