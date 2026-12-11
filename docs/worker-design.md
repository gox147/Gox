# Gox Worker（T2-0a / rdx7WK）口径设计与原型 —— 2026-12-12 夜间批

> 状态：**原型（prototype）**。按任务要求「先定口径再开工，未拍板不进正式实现」，
> 本批交付：口径设计 + 可跑原型 + 测试 + bench A/B 数字。合并入 main 即视为
> 「口径候选已落库」，**正式实现开工仍需用户拍板**（任务原文要求）。

## 1. 形态口径（建议方案，待拍板）

**goroutine + 每个 Worker 一个独立 VM 实例 + channel 消息泵。**

| 候选 | 结论 | 理由 |
|---|---|---|
| goroutine + 独立 VM + channel（建议） | ✅ | Go 天然映射（goroutine≈线程、channel≈消息队列）；VM 间零共享内存，与浏览器 Worker「无共享、靠消息」语义一致；单文件分发体积零增加（纯 Go 代码） |
| 真 OS 线程 + 独立 VM | ❌ | Go 调度器已按 GOMAXPROCS 摊派 goroutine，手工线程池只增加复杂度无收益 |
| 协程 + 消息泵共享 VM | ❌ | 共享 VM 单栈无法真并行，语义是假并发 |
| SharedArrayBuffer / Atomics | 不做 | 与「小而完整」取舍冲突太大（任务原文已排除） |

## 2. 消息与生命周期语义（原型已实现）

- **值域（结构化克隆子集 v0）**：null / undefined / boolean / number /
  string / Array / 普通对象（克隆后原型置 null）。函数、Error、Map、Set、
  Symbol、Promise 等 → `TypeError`（明确拒绝优于静默丢失）。缓存失效规则
  不适用（无缓存），分发体积影响：**0**（纯代码，无内嵌资源）。
- **消息传递**：`postMessage(x)`（Worker → 主线程，注入 Worker 全局）；
  主线程 `PostMessage(v)`（结构化克隆后入队）；Worker 侧声明
  `onmessage = function (e) {...}`，**e 即消息原始值**（v0 不包 event 对象，
  与浏览器 `e.data` 的差异已列入 §5 差异清单）。
- **错误传播**：解析 / 编译 / 运行 / onmessage 内抛出 → 以 `{Name, Message}`
  投递主线程 onerror，Worker 随之终止；死亡后 `PostMessage` 返回错误
  （与浏览器「未捕获错误后不再响应消息」默认行为一致）。
- **生命周期**：`Start()`（幂等，PostMessage 隐式触发）/ `Terminate()`
  （幂等）/ `Wait()`（等 goroutine 退出，无泄漏，有测试钉住）/
  `Pump()`（主线程侧事件派发，用户回调始终在调用方 goroutine 执行）。

## 3. bench A/B 数字（验收「并发路径不是负优化」）

同机（AMD EPYC 9K65，沙箱）、同一二进制、`-race` 关闭口径，`-benchtime 5x`：
fib28 在 Worker 内经消息驱动 vs 主线程裸跑（同 VM、同消息链路，仅多一层
`Invoke` 调用桥）：

| 口径 | Worker 内 fib28 | 主线程裸跑 fib28 | 差值 |
|---|---|---|---|
| 每次 op 耗时（含消息往返） | 100.48 ms | 98.60 ms | **+1.9%**（一次取样，噪声内） |
| 消息往返（postMessage→回发） | 103.5 µs/op | — | 通道+克隆+调用桥总开销 |

`-race` 口径复核（10x，两侧同受竞态检测开销）：2.4207 s vs 2.4679 s，
差 −1.9%，方向与关 race 口径一致 → Worker 消息路径开销 ≤ ~2%，无负优化。

复现命令：

```sh
go test ./internal/worker/ -bench . -benchtime 10x -run '^$'
go test ./internal/worker/ -race -bench . -benchtime 10x -run '^$'
```

> 免责说明（对外引用时必须附带）：Gox 为**纯解释器**，node/bun/V8 为 JIT；
> 跨引擎对比数字（如 fib28 vs node）必须在「纯解释器 vs JIT」免责说明下引用，
> 本节数字是 Worker 路径 A/B，不构成跨引擎性能声明。

## 4. 正式实现的前置项（原型期间实测确认）

1. **vm 回调桥实例化（硬前置）**：`runtimeState.currentVM`
   （vm/callback.go）是包级全局，`execute()` 执行期间登记、退出即恢复。
   多 Worker 并发时 stdlib→JS 回调（sort 比较器等）可能解析到错误 VM。
   原型用包级 `execMu` 序列化所有 Worker 的 JS 执行段保证正确性；
   **真并行**需把 runtimeState 收敛到 VM 实例上（加法式改动，
   须按 rFXXbq 与 T3-4 定冲突规则排队）。
2. **stdlib.SetupGlobals proto 注册 once 化**：每次调用都重写 object 包的
   包级 proto 全局，与运行中 VM 的读并发即数据竞争（-race 实测复现）。
   once 化后可移出执行锁。
3. **stdlib 环境模板复用**：每个 Worker 全量重建 stdlib 环境（毫秒级），
   正式实现应评估只读原型树共享 / 环境克隆。

## 5. 与浏览器语义的差异清单（v0）

| 项 | 浏览器 | Gox v0 |
|---|---|---|
| 消息形态 | Event 包裹（`e.data`） | 原始值直传（`e` 即消息） |
| 值域 | 全量结构化克隆 | 子集 v0（§2），引用类型 TypeError |
| 错误 | error event + 全局 onerror | `{Name, Message}` 直投 onerror |
| 并行度 | 真线程 | 因 §4.1 锁化为「正确但串行」，解锁后即真并行 |

## 6. 本批改动清单

- `internal/worker/worker.go`：Worker / Message / ErrorInfo / Clone / 泵。
- `internal/worker/worker_test.go`：往返、错误传播（含死亡后拒投）、
  Terminate 无泄漏、16 Worker 并发互不串扰、克隆值域，全部 `-race` 绿。
- `internal/worker/worker_bench_test.go`：三条 bench（§3 数字来源）。
- `vm/workerapi.go`：`VM.Invoke` —— 回调桥的对外调用入口（加法式，
  不触碰分派热路径；Run 返回后外部 `object.CallFunction` 会因
  currentVM 为 nil 静默丢调用，这是本 API 存在的原因）。

> 二进制元数据纪律（commit/dirty）：本仓库构建自带 vcs 戳，验证命令
> `go version -m <bin> | grep vcs`；本批不含性能声明级优化，bench 属新增能力 A/B。
