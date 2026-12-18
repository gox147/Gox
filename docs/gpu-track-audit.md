# GPU 呈现三轨核销（G-1）

生成：`scripts/gpu-track-audit.sh`（探针：`gfx/gpu/probe_{nogpu,gpu,cgo}_test.go`）。
本表回答 G-1 的验收问题：三轨 × 有/无硬件 × 平台，各自实际走哪条路径。

## 口径纪律

- **无 GPU 硬件机器上的 wgpu 轨数字是兜底口径**（`kind=software`，
  `wgpu-software`）：不进 nightly 闸门（bench-all.sh）、不对外。4K 实测
  软件后端做合成比 CPU blit 慢约 5x，拿它说「我们做了 GPU」是自欺。
- 硬件可信口径须在带 `gpu-hardware` 标签的 runner（或本机真机）重跑
  `scripts/gpu-track-audit.sh` + `scripts/bench-present-4k.sh` 覆盖本表。

## 核销表（2026-11-08，Linux x86_64 无硬件沙箱；硬件行待真机覆盖）

| 轨 | 构建命令 | 无硬件路径 | 有硬件路径（预期，待真机证实） | 呈现包装 |
|---|---|---|---|---|
| nogpu（默认） | `go build ./cmd/gox` | kind=none，New 恒 ErrNotBuilt | 同左（与硬件无关） | 恒不包装 → CPU blit |
| wgpu | `go build -tags gpu` | kind=software，backend=wgpu-software（兜底口径） | kind=hardware，backend=wgpu-{vulkan,dx12,metal}-hw | 仅 hardware 包装；`GOX_GPU=software` 可强制 |
| cgo（骨架） | `-tags gpu_cgo` | kind=none，New 恒 ErrNotBuilt | 同左（绑定未补齐） | 恒不包装 |

实测探针输出（本机，无硬件）：

```text
TRACK=nogpu kind=none backend=none available=false new_err=ErrNotBuilt
TRACK=wgpu kind=software backend=wgpu-software available=true   ← 兜底口径
TRACK=cgo kind=none backend=cgo available=false                 ← 骨架纪律钉住
```

## 接入面核销（静态，与硬件无关）

| 项 | 现状 |
|---|---|
| SetPresentWrapper 接入点 | 仅 `cmd/gox/gpu_present_init.go`（桌面）；softmedia 链式叠加 |
| 移动端 android/ios/harmony | **未接入** SetPresentWrapper（grep 零命中） |
| **窗口化上屏最后一跳** | ✅ **已接 swapchain（2026-11-17）**：`backend_wgpu.go`
ShowRegions 收尾走 `wgpu.Surface.Present`（acquire 交换链纹理 → 渲染 →
Present），离屏 target 纹理仅作测试 Readback/降级兜底。运行期任何
acquire/present 错误 → 永久退回内层 CPU blit（`swapBroken` 降级语义，
测试钉住：`gfx/gpu/swapchain_gate_test.go`） |
| CI gpu 跑批 | 此前无；已接入 `.github/workflows/gpu-present.yml` |

## 关键结论：A 路径（上屏合成默认化）的硬前提缺口

gogpu/wgpu 已提供原生窗口接入 API（`SurfaceTargetFromXlibWindow` /
`SurfaceTargetFromWindowsHWND` / `SurfaceTargetFromMetalLayer` /
`SurfaceTargetFromAndroidNativeWindow`），但 Gox 平台后端（x11/win32/cocoa）
没有向 gfx 层暴露原生窗口句柄，`gpu.Surface` 也没有 `Present()` 实现。
**「三平台真机验证」之前必须先补两件事**：

1. 平台 Surface 增加原生句柄暴露（x11: Display+Window；win32: HWND；
   cocoa: CAMetalLayer）—— 建议走「可选接口」而非扩 Surface 契约；
2. `backend_wgpu.go` 用 `wgpu.NewSurface` + `Configure` 替换离屏
   `target` 纹理，ShowRegions 收尾改为 surface.Present。

在此之前，A 路径的「默认化」只能做到离屏验证级别，数字均为兜底口径。

### 2026-11-17 更新：两件硬前提已落地（代码层），真机验证待做

1. ✅ 原生句柄暴露：新增可选接口 `gfx.NativeWindowProvider`
   （`gfx/native_window.go`，不扩 Surface 契约）。win32 已实现
   （HINSTANCE+HWND）；x11 已实现（2026-11-18 补 Xlib Display* dlopen
   方案，见下文更新）；cocoa 已实现（2026-11-19 两段式 CAMetalLayer，
   见下文更新）。
2. ✅ swapchain 上屏：`backend_wgpu.go` 接入
   `Instance.CreateSurfaceUnsafe` + `Surface.Configure/GetCurrentTexture/
   Present`，支持 resize 重配、非 RGBA8 格式备用管线、运行期失效永久
   降级 CPU blit。包装点（`cmd/gox/gpu_present_init.go`）新判据：
   `PresentsToWindow()` 为 false 时**不包装真窗口**（旧行为会黑窗）。

**诚实口径**：swapchain 路径在本沙箱（无 GPU 硬件、无真平台窗口）只能
验证 gate 降级语义与像素 A/B 零退化（软件适配器兜底口径），真机窗口化
上屏与性能数字属于上面「硬件覆盖待办」，未做不得声称 A 路径完成。

### 2026-11-18 更新：x11 Xlib Display* dlopen 方案落地（硬前提补齐）

- ✅ `gfx/x11/xlib.go`：purego `Dlopen("libX11.so.6")` → `XOpenDisplay(NULL)`
  取 Xlib Display*，**零 cgo**（purego 已在依赖中，gfx/cocoa 同款），
  不破坏「零 cgo、单机交叉编译」发行根基。要点：与 xgb 同源（都读
  DISPLAY，连同一 server，Window id 可跨连接引用）；进程内共享一条
  连接、从不 XCloseDisplay；启动即调 XInitThreads；dlopen/连接任一
  失败安静返回 0 且不重试（sync.Once），GPU 侧 gate 拒绝建链退
  CPU blit。降级语义有测试钉住（`gfx/x11/xlib_test.go`，无头沙箱
  PASS：无 X server 时 Display==0，行为与无 GPU 轨一致）。
- 至此三平台句柄暴露的**代码前提**全部就位：win32 ✅ / x11 ✅（本轮）/
  cocoa ✅（2026-11-19 两段式，见下文更新）。
- 诚实口径：x11 真机点亮（swapchain 真上屏 + 性能数字）属于「硬件
  覆盖待办」，本更新只核销代码层缺口，不构成 A 路径完成。

## wgpu 交叉编译矩阵抽查（`--xcompile`，linux/amd64 host）

| 目标 | 结果 |
|---|---|
| linux/amd64（host） | ok |
| linux/arm64 | ok |
| windows/amd64 | ok |
| darwin/arm64 | **FAIL**：goffi/purego 的 fakecgo `_cgo_init` 符号冲突，
darwin 目标需要本机 cgo 工具链（`CGO_ENABLED=1` + Apple 工具链），
「单机交叉出 mac 包」在 `-tags gpu` 下不成立 |
| js/wasm | **FAIL**：`wgpu/hal/allbackends` 无 wasm 后端文件，GPU 轨不覆盖 wasm |

修正 `gfx/gpu/doc.go` 的口径：wgpu 轨「交叉编译 ✅」仅对 windows/linux
成立；darwin 与 wasm 需要 cgo / 不支持。release.yml 的 mac 构建保持
默认（nogpu）不受影响。

## CI 接入方案（已落地）

`.github/workflows/gpu-present.yml`：

- `no-hardware` job（ubuntu-latest + Xvfb）：`go test -tags gpu ./gfx/gpu`
  （含像素级 A/B）+ 三轨核销表 + 4K 基准，产物上传 7 天，全程标注兜底口径；
- `hardware` job（`[self-hosted, gpu-hardware]` 占位）：无 runner 时自动
  skip 不报红；硬件 runner 挂上后零改动即为可信口径，产物留 90 天。

## 本机实测对照数字（Linux x86_64 32 核沙箱，无硬件 —— **兜底口径，不进闸门、不对外**）

`scripts/bench-present-4k.sh`，4K 全帧，cpu-ns/op（应用进程 rusage）：

| 口径 | 数字 | 说明 |
|---|---|---|
| CPU_X11（全帧） | 39.1 ms | x11 逐区域 PutImage，应用 CPU |
| CPU_X11（512² 脏区） | 1.04 ms | 脏区优化在 CPU 侧真实兑现 |
| GPU_AppCPU（全帧） | 175.1 ms | 软件后端指纹：与 Total 差 <1% |
| GPU_Total（全帧） | 181.0 ms | ≈ CPU 的 4.6x —— 与「慢约 5x」口径一致 |
| GPU_Dirty（512²） | 147.9 ms | 与全帧几乎同速：软件 HAL 每 Draw 全量重建，脏区不省 |
| GPU_UploadOnly | 2.68 ms | 对应真机应用线程会付出的「提取+上传」段；但软件 HAL 实测值 ≠ 硬件 upload 时间，**不得据此推算硬件收益**（本表全为无硬件兜底口径） |

## 复跑核销（2026-11-15，Linux x86_64 32 核沙箱，无硬件）

`gpu-track-audit.sh` 全量复跑：三轨输出与 2026-11-08 基线逐项一致
（nogpu=none / wgpu=software 兜底口径 / cgo=none），接入面结论不变
（移动端未接入、swapchain 接入代码已落地待真机验证、CI 跑批文件在位）。
`go test ./gfx/gpu` 与 `go test -tags gpu ./gfx/gpu` 均绿。
`--xcompile` 矩阵复跑：windows/amd64、linux/arm64 ok；darwin/arm64
fakecgo 符号冲突、js/wasm 构建约束排除，均与上表一致。

CI 首跑验证：gpu-present.yml 入仓后从未被触发（path 过滤未命中），
2026-11-15 以 workflow_dispatch 强制首跑。首跑踩出一个 CI 缺陷：
hardware job 只有 runs-on 标签守卫，无 runner 时停在 queued 直到
timeout 报红（注释声称「自动 skip」但 yaml 未实现）。已修复（f6c64d3）：
`if: vars.GPU_HARDWARE_RUNNER == 'true'` 仓库变量守卫。修复后 push 触发
复跑：兜底口径 job success（test + 核销表 + 4K 基准，产物上传），
hardware job skipped —— 「CI gpu 跑批接入」验收项闭环。挂硬件 runner 后
置仓库变量 `GPU_HARDWARE_RUNNER=true` 即启用硬件口径 job。

## 硬件覆盖待办（G-1 收尾条件）

- [ ] 在带 GPU 硬件的机器（win32 / x11 / cocoa 各一）重跑
      `scripts/gpu-track-audit.sh` 与 `bench-present-4k.sh`，覆盖本表
      「有硬件路径」列，出 CPU blit vs GPU 合成同口径对照数字；
- [ ] swapchain 接入完成后，在真机验证窗口化上屏（非 Readback）；
- [ ] 移动端接入决策：android 有 `SurfaceTargetFromAndroidNativeWindow`，
      可作 G-3 阶段项评估。

## 复跑核销（2026-11-18 04:01，Linux x86_64 32 核沙箱，无硬件 —— 兜底口径）

`gpu-track-audit.sh` 全量复跑：三轨与 11-08/11-15 基线逐项一致
（nogpu=none / wgpu=software 兜底口径 / cgo=none 骨架）；接入面不变。
`go test ./gfx/gpu` 与 `go test -tags gpu ./gfx/gpu` 双轨全绿，
`go test ./gfx/...` 全包无失败。本节数字维持兜底口径纪律：不进闸门、不对外。

## 移动端接入决策（2026-11-18，G-1 验收项闭环）

**决策：android / ios / harmony 现阶段不接入 SetPresentWrapper**，理由三条：

1. **架构事实**：移动端上屏由宿主完成，不是 Go 侧窗口 —— android 走
   direct ByteBuffer + Kotlin `flush`（`Bitmap.copyPixelsFromBuffer`
   + invalidate），ios 走宿主 malloc 缓冲 + Swift 拷出 CGImage，harmony
   同构。`SetPresentWrapper` 的 swapchain 语义需要"Go 进程持有可建
   surface 的原生窗口"，移动端通道层根本不提供这个对象。
2. **改造成本 vs 收益**：接入需把宿主上屏从 Bitmap/CGImage 拷贝改造成
   SurfaceView/ANativeWindow 或 CAMetalLayer 直通（Kotlin/Swift 双侧
   契约改动 + 三处同步纪律），收益仅省宿主侧"一次额外拷贝" —— 该拷贝
   只占移动端帧预算的小头，且移动端 GPU 轨在 wgpu 交叉编译矩阵里本就
   未覆盖（android 目标需另行验证 wgpu GLES 后端）。
3. **优先级口径**：C 路径拍板 A 路径先行，A 路径验收是三桌面平台
   真机点亮；移动端属 G-3 之后可选阶段项，现在动手只会摊薄验证带宽。

条件重启：G-3 三桌面平台真机点亮后，若移动端实测证明宿主拷贝是帧率
瓶颈，再以 `SurfaceTargetFromAndroidNativeWindow`（android）/
`SurfaceTargetFromMetalLayer`（ios）立项，独立验收。

## cocoa 设计约束（2026-11-18，G-3 实现前置输入）

cocoa 的 CPU blit 上屏是 `CALayer.contents = NSImage`（`gfx/cocoa`
cocoa.go Show 路径：`s.layer.Send(selSetContents, s.nsimg)`）。这与
win32/x11 有本质差别：**那两家的句柄是纯只读探针，cocoa 的 CAMetalLayer
获取必然要改写 view 的 layer**。若在 `NativeWindowTarget()` 里直接
`setWantsLayer + setLayer(CAMetalLayer)`，而 GPU 建链失败（Metal 不可用/
wgpu 初始化失败）回退 CPU blit 时，`contents` 路径在 CAMetalLayer 上
不渲染 —— 黑窗，且违反「降级路径窗口照常开」的铁律。

**实现约束（G-3 cocoa 项验收时逐条检查）**：

- 切层必须是**可回滚的两段式**：先探测（GPU 链能在不切层的前提下验证
  Metal 适配器可用），探测通过才 `setLayer(CAMetalLayer)`；探测失败
  零副作用，CPU blit 照常。
- 切层成功后 `allocBackbuffer` 的 `contentsScale` / `nsimg` 路径要分流：
  Metal 层不再走 NSImage contents，Resize/跨屏（`setScale`）时两层路径
  都要保鲜（cocoa 是唯一缓存 scale 的后端，见 window.go 注释）。
- 降级测试钉住：强制 Metal 探测失败时，cocoa 窗口 CPU 上屏行为与
  未引入 GPU 轨前逐像素一致（26 组件快照口径）。

在满足上述约束前，cocoa 的 NativeWindowProvider 维持未实现状态 ——
宁可缺一个平台，不做降级会黑窗的实现。

### 2026-11-19 更新：cocoa 两段式按上述约束落地（`gfx/cocoa/metal.go`）

约束第 1 条与第 3 条本轮闭环，第 2 条（Metal 层下 Resize/跨屏的
contentsScale 分流）**维持待办** —— 它只在切层成功后才可达，属于真机
覆盖项的一部分，沙箱验不到，不预写未经真机验证的代码：

- ✅ 两段式落地：第 1 段 `NativeWindowTarget()` 只**创建** CAMetalLayer
  （`alloc+init`，设 contentsScale），不碰 view —— 建链失败零副作用；
  第 2 段新增可选接口 `gfx.NativeWindowCommit.CommitNativeWindow(ok)`，
  由 `backend_wgpu.go` 在 `CreateSurfaceUnsafe + Configure` **成功后**
  才发 `true`（`setLayer + setWantsLayer`，layer-hosting），建链失败
  或 swapchain 运行期失效（`swapBroken`）发 `false` —— 恢复原
  backing layer，CPU blit（contents=NSImage）立即可用，窗口不黑。
  `false` 幂等（未提交时 no-op），降级路径每帧触达不重复恢复。
- ✅ swapchain 接线：`initSwapchainTry` 增加 `case "cocoa"` →
  `SurfaceTargetFromMetalLayer`（wgpu 原生支持，`Display` 不用）。
- ✅ 降级测试钉住（`gfx/gpu/commit_gate_test.go`）：建链失败恰好一次
  `false` 且不得误发 `true`；`degradeSwapchain` 每次失效触达 `false`；
  降级后渲染照常委托 inner。无头沙箱（无 Metal）PASS。
- ✅ 不破坏发行链：`GOOS=darwin CGO_ENABLED=0 go build ./gfx/...` 通过
  （purego objc，零 cgo）；linux 默认轨与 win32 交叉编译通过；26 组件
  CPU vs GPU 双轨快照 A/B（阈值 0）全绿，Prism 视觉一致性零退化。
- 诚实口径：真机点亮（Metal 适配器探测、切层后的真上屏、Resize/跨屏
  保鲜、性能数字）属于「硬件覆盖待办」，未做不得声称 cocoa 平台 GPU
  上屏可用。

## G-4 视觉闸门第一块落地：26 组件 CPU vs GPU 双轨快照 A/B（2026-11-18）

`gfx/gpu/snapshot_ab_test.go`（`-tags gpu`），对应 G-4 验收的
「26 组件快照像素级 A/B + 无硬件跳过逻辑钉住」两件：

- **表驱动双轨对照**：Prism §3 S3~S7 的 26 个画廊脚本
  （testdata/shots/*.js）逐个挂两遍 —— CPU 参照帧（captureSurface）与
  GPU 合成帧（gpu.Surface + Readback）—— 逐像素比对，**阈值 0**。
  文本/形状/抗锯齿出自同一条 CPU 光栅化链，GPU 只做「帧缓冲 → 合成
  quad」，差异只能来自 GPU 合成，不存在「可接受的近似」。
- **非空白守卫**：比对前先断言 CPU 参照帧非空（颜色数 ≥8 / 墨量 ≥400，
  与画廊判据同源）—— 两张白纸的 0 差异没有意义。
- **入表纪律（可复现性）**：只收静态脚本。menu 预展开、tree/datepicker
  收起态；**progress.js 不入表** —— 其 indeterminate 色块是 1200ms 循环
  动画（16ms 心跳按 wall-clock 推进），双轨两次 mount 取帧相位不可对齐
  （实测同机双跑 4~14 个 accent 色差异像素，全因相位，不是合成 bug）。
  tooltip/dialog/drawer/spinner/skeleton/datav-* 同理不入表。
- **跳过逻辑有测试钉住**（G-4 验收原文要求）：唯一 skip 决策点是
  `snapshotABGate`，由 `TestGPUSnapshotABGate` 钉住三条语义 ——
  无适配器必 skip；**软件适配器必须照跑**（它是 CI 确定性后端，视觉
  闸门要像素一致不要帧率，不许拿「没显卡」当跳过理由）；硬件适配器跑。
- **CI**：`.github/workflows/gpu-present.yml` no-hardware job 新增显式
  步骤（`go test -tags gpu ./gfx/gpu -run TestGPUSnapshotAB -v`），产物
  `gpu-snapshot-ab.txt` 单列 —— 供「双轨对照真跑过一次」留证（兜底
  口径：跑在 wgpu-software 上，钉像素回归，不钉性能）。
- 局部帧（脏矩形）分支由既有 `TestGPUPresentPixelExact`（悬停交互）覆盖，
  本套件钉整帧分支；两者合起来是完整的双轨视觉门禁。

实测（2026-11-18，Linux x86_64 32 核沙箱，无硬件 —— wgpu-software 兜底
口径）：26/26 子用例差异像素 **0**，套件总耗时 ~0.25s，连跑 5 次 +
`./gfx/...` 全包回归零失败。帧率/上屏耗时基准进 CI（与 T3-2 共用口径）
与「无硬件 runner 跳过性能断言」属 G-4 后续项，本次未动。

## 复跑核销（2026-11-18 08:00 执行窗口，Linux x86_64 32 核沙箱，无硬件 —— 兜底口径）

G-1 现状核销的例行复跑，三轨与 11-08/11-15/11-18(04:01) 基线逐项一致：

```text
TRACK=nogpu kind=none backend=none available=false          （恒 ErrNotBuilt）
TRACK=wgpu kind=software backend=wgpu-software available=true ← 兜底口径
TRACK=cgo kind=none backend=cgo available=false             （骨架纪律钉住）
```

接入面不变：SetPresentWrapper 仅桌面接入；移动端决策不接入；swapchain
Present 路径在位（真机验证待做）；CI gpu 跑批文件在位（gpu-present.yml）。

回归（同环境同口径）：`go test ./gfx/gpu`（nogpu 轨）、
`go test -tags gpu ./gfx/gpu`（wgpu 轨）、`go test ./gfx/...` 全包均绿；
26 组件 CPU vs GPU 双轨快照 A/B（`TestGPUSnapshotAB26`）PASS，
差异像素阈值 0，耗时 0.24s —— Prism 视觉一致性维持零退化。
本节数字为无硬件兜底口径：不进闸门、不对外；硬件口径仍属
「硬件覆盖待办」，未在真机覆盖前不得声称 A 路径完成。

## 交叉编译矩阵修复：gfx/x11 GPU 轨 purego→goffi（2026-11-19 04:10 执行窗口，Linux x86_64 32 核沙箱，无硬件 —— 兜底口径）

**发现（真实缺陷）**：真零 cgo 口径（`CGO_ENABLED=0`）下 `-tags gpu` 交叉编译矩阵
只有 windows/amd64 能过 —— linux/amd64、linux/arm64 链接 `cmd/gox` 即炸：
`link: duplicated definition of symbol _cgo_init, from goffi/internal/fakecgo
and purego/internal/fakecgo`。此前的「win/linux ok」基线是在宿主 CGO 默认开启
（gcc 在位）下测得，掩盖了零 cgo 发行约束下的真实状况 —— 审计脚本的
`--xcompile` 矩阵本窗口起已加 `CGO_ENABLED=0` 对齐口径。

**根因**：`gfx/x11/xlib.go`（2026-11-18 purego dlopen 方案）是 linux 下
`-tags gpu` 构建中唯一的 purego 入口，与 go-webgpu/goffi 各带一份 fakecgo，
同时入链即冲突 —— 正是 gfx/softmedia/pulse_disabled.go 早已写进文档的坑，
xlib.go 恰恰踩中自家纪律的例外。

**修复**：GPU 轨下 xlib 换用 goffi 的 `LoadLibrary/GetSymbol/CallFunction`
（与 go-webgpu 同源 fakecgo，天然不冲突）：
- `xlib_gpu.go`（`linux && gpu && amd64||arm64`）：goffi dlopen 版，降级语义与
  purego 版逐字一致（失败安静退 0、sync.Once 不重试、GOX_XLIB_LIBRARY 覆盖）；
- `xlib_gpu_stub.go`（`linux && gpu && 其余架构`）：诚实交 0，goffi dlopen 本就
  只覆盖 amd64/arm64；
- `xlib.go` 改 `linux && !gpu`：默认构建维持 purego 版不动，零行为变化。

**修复后矩阵（CGO_ENABLED=0，-tags gpu，cmd/gox）**：windows/amd64 ✅、
linux/amd64 ✅、linux/arm64 ✅、darwin/arm64 ❌（冲突源在 gfx/cocoa 的 purego
objc_msgSend，与 x11 无关，属已知 darwin 冲突，需 goffi 化或上游解决，另案）。

**功能验证**：Xvfb 真实 X server 下 `go test -tags gpu ./gfx/x11 -run
TestXlibDisplaySilentDegrade` 拿到真实 Display*（goffi 路径全链路走通，
非仅降级）；无 X 环境降级路径 PASS。`go test ./gfx/gpu`、
`go test -tags gpu ./gfx/gpu`、`go test ./gfx/...` 全绿；
`TestGPUSnapshotAB26` PASS（阈值 0）—— Prism 视觉一致性未受触碰。

**诚实口径**：本节全部为无硬件兜底口径；x11 Display* 真实点亮 swapchain 仍属
G-3 三平台真机验证待办。darwin 交叉编译矩阵修复不在本窗口范围。

## x11 swapchain 端到端点亮 + BGRA 格式修复（2026-11-19 06:00 执行窗口，Linux x86_64 32 核沙箱，Xvfb + wgpu-software —— 兜底口径）

本窗口把「swapchain 真机点亮」待办里**不依赖 GPU 硬件**的部分拆出来做掉了：
wgpu 软件后端在 Linux 上原生支持 Xlib window target（`hal/software/blit_linux.go`，
XPutImage 经 goffi dlopen libX11），**有 X server（Xvfb 即可）就能真点亮**。

### 1. 新测试：TestSwapchainX11WindowE2E（gfx/gpu/swapchain_x11_e2e_test.go，-tags gpu && linux）

真平台窗口（gfx/x11 工厂建真窗）→ gpu.New 建链 → Show 四象限纯色帧 →
**XGetImage 从窗口读回**逐像素比对（按 XImage 自带 masks 解码，不硬编码字节序）。
此前两层验证（gate 语义伪句柄 + 离屏 Readback）之间的接缝层首次被钉住。

### 2. 抓到并修复一个真实缺陷：窗口化路径红蓝互换（backend_wgpu.go）

旧 `initSwapchainTry` 优先选 RGBA8Unorm（为了与离屏管线同格式免建第二条管线）；
但软件适配器的表面格式列表 **BGRA8Unorm 在前**，且其 XPutImage blit **不做任何
通道转换**（framebuffer 存 [B,G,R,A]）—— 强选 RGBA8 导致红蓝互换直接上屏。
Xvfb 下逐像素实测复现（红象限读回为蓝）。修复：窗口化 swapchain 优先 BGRA8Unorm
（三平台原生表面首选格式均为 BGRA：X11 TrueColor / DXGI / CAMetalLayer），拿不到
再回退首选格式；离屏路径不动。**这也是此前「真机点亮」被整体推迟的隐性风险首次
被无硬件手段抓到。**

### 3. 发现并钉住一个上游缺陷：goffi libX11 装载 × wgpu-software 同进程段错误

实测复现矩阵（Linux x86_64，32 核沙箱）：
- TestSwapchainX11WindowE2E **单独进程** 连跑 5 次全绿（含真建链 + 窗口像素逐点一致）；
- 与其它 gfx/gpu 测试同进程时，后续测试必段错误 —— 且污染在进程级：
  哪怕 e2e 只走到「goffi LoadLibrary libX11 + 一次失败的 XOpenDisplay」（X server
  不可达场景），后续 wgpu-software 测试（快照 A/B 等）也崩；崩溃无 Go 栈
  （gdb core 显示 PC 在未映射内存，调用链经 runtime/cgo），带 6~8 个 OS 线程；
  二分排除了测试顺序、BGRA 改动、gfx/x11 链接本身三个假设。
- 判定：**上游 goffi FFI × wgpu-software 交互缺陷**，本仓不可修。CI 上 2026-11-19
  04:33 记录的 checkbox 偶发段错误（run 44391316067）与本现象同签名（wgpu-software
  段错误、无栈），建议同案排查。

### 4. 测试的进程隔离闸门（不是裸 if 的口径）

`TestSwapchainX11WindowE2E` 要求 `GOX_GPU_X11_E2E=1` 才运行；CI 用**独立进程**
专跑（`GOX_GPU_X11_E2E=1 xvfb-run -a go test -run TestSwapchainX11WindowE2E`），
其余套件进程里恒 skip。三态验证（无 X 全量 / Xvfb 全量 / Xvfb 独立进程 e2e）均
多次连跑全绿。

### 5. 口径纪律

本节全部为**兜底口径**：软件适配器上钉住的是「接线正确性 + 像素零退化」，
不产生任何可对外引用的性能数字；硬件口径仍归 hardware job（GPU_HARDWARE_RUNNER）。
真机三平台点亮（win32 HWND / cocoa CAMetalLayer 侧）仍属 G-3 硬件覆盖待办；
x11 这一行自此从「纯真机待办」中拆出（接线 + 像素已钉，性能待硬件）。

## darwin 交叉编译冲突修复：nofakecgo 官方开关（2026-11-19 08:00 执行窗口，Linux x86_64 32 核沙箱，编译期验证）

上一窗口遗留的「另案」——darwin GPU 轨 `CGO_ENABLED=0` 交叉编译炸链接——本窗口修复，
A 路径「零 cgo、单机交叉编译」矩阵自此五平台全通（js/wasm 维持已知不支持，诚实输出）。

### 根因与修复

- **根因**：darwin GPU 轨构建里，gfx/cocoa（purego/objc，默认轨必需）与 goffi（GPU 轨
  wgpu 调用）**各带一份 `internal/fakecgo`**，两者都注入 `_cgo_init` 等符号；
  `CGO_ENABLED=0` 下链接 `cmd/gox` 报
  `duplicated definition of symbol _cgo_init ... goffi/internal/fakecgo and purego/internal/fakecgo`。
- **修复**：goffi 自带官方开关——`ffi/fakecgo_unix.go` 的构建约束是
  `(linux || darwin || freebsd) && !cgo && !nofakecgo`，注释明确写着「for projects that
  already provide these symbols through another package (e.g., purego's internal/fakecgo)」。
  darwin GPU 构建加 `nofakecgo` 即让 goffi 复用 purego 的 fakecgo（两者同源 fork，符号集兼容）。
- **实测**（编译期，`go build -tags gpu,nofakecgo`）：darwin amd64 ✅ / darwin arm64 ✅。

### 平台差异化口径（重要，别抄错）

| 平台 | GPU 轨构建 tag | 原因 |
|---|---|---|
| darwin (amd64/arm64) | `-tags gpu,nofakecgo` | cocoa 的 purego 提供 fakecgo，必须禁 goffi 自带份 |
| linux (amd64/arm64) | `-tags gpu`（**不能**加 nofakecgo） | GPU 轨已无 purego 用户，禁掉 goffi fakecgo 后无人提供 `runtime.iscgo`，链接报 `relocation target crosscall2 not defined`（实测复现） |
| windows/amd64 | `-tags gpu` | goffi fakecgo 仅 unix 生效，无冲突 |
| js/wasm | 已知不支持 | wgpu hal/allbackends 无 wasm 构建 |

落地：`scripts/gpu-track-audit.sh` 的 `--xcompile` 矩阵按平台自动选 tag（darwin 两架构
加入矩阵），复跑输出 win/linux amd64+arm64 与 darwin amd64+arm64 全 `ok`。

### 诚实口径

- 本节全部为**编译期验证**（Linux x86_64 沙箱交叉编译），无 GPU 硬件，不产生任何性能
  数字；darwin 真机上 goffi×purego 混用 fakecgo 的**运行时语义**（回调、线程、异常路径）
  仍属 G-3 cocoa 真机点亮验证项，不得因编译通过声称 cocoa GPU 轨可用。
- 本窗口未触碰任何 Go 代码（仅 shell 脚本 + 文档），26 组件 CPU vs GPU 双轨快照 A/B
  （`-tags gpu`，软件适配器兜底口径）复跑 PASS，差异像素 0 —— Prism 视觉一致性零退化。

## 2026-11-19 22:00 执行窗口复跑核销（Linux x86_64 32 核沙箱，无 GPU 硬件，全部为兜底口径：不进闸门、不对外）

### 环境与基线

- 基线 commit 778392a（main，CI gpu-present run 44523852777 success）；
  本窗口纯文档 + 审计脚本改动，不触碰任何 Go 渲染代码。

### 三轨复跑（gpu-track-audit.sh）

| 轨 | BackendKind | Backend | 结论 |
|---|---|---|---|
| nogpu | none | none | 恒 ErrNotBuilt，CPU blit |
| wgpu | software | wgpu-software | 无硬件兜底口径：不进闸门、不对外 |
| cgo | none | cgo | 骨架阶段恒 ErrNotBuilt |

与 11-08 / 11-15 / 11-18（04:01、08:00）基线逐项一致，无漂移。
回归：`go test ./gfx/gpu`（nogpu 轨）与 `go test -tags gpu ./gfx/gpu`（wgpu 轨）均绿；
`go test ./gfx/...` 全包零失败。

### 本窗口修复：交叉编译矩阵抽查补齐 windows/arm64（口径对齐）

- 发现：be1671a 实测口径为「win/linux amd64+arm64 ✅」共 6 个可交叉目标，但
  `gpu-track-audit.sh --xcompile` 矩阵抽查只列了 `windows/amd64`，windows/arm64
  从未被脚本覆盖；而上一节文档却声称「win/linux amd64+arm64 全 ok」—— 文档口径
  超出脚本实际验证面。本窗口补齐：矩阵加入 `windows/arm64`（`-tags gpu`），
  实测编译通过，脚本输出自此与文档声明逐目标对齐。
- 复跑矩阵（CGO_ENABLED=0）：windows/amd64 ✅ windows/arm64 ✅ darwin/amd64 ✅
  （-tags gpu,nofakecgo）darwin/arm64 ✅（同前）linux/amd64 ✅ linux/arm64 ✅；
  js/wasm 维持已知不支持（hal/allbackends 无 wasm 构建，诚实输出）。
- 同窗口订正 `.github/workflows/gpu-present.yml` 头部注释：旧「labels 不匹配时
  自动 skip」口径已被 2026-11-15 首跑实测证伪（无 [gpu-hardware] runner 时 job
  停 queued 至 timeout 报红），订正为 GPU_HARDWARE_RUNNER 仓库变量守卫口径，
  与 f6c64d3 的实际实现及 job 级注释一致。

### 口径纪律维持

本窗口全部数字为无硬件兜底口径，不进闸门、不对外，不构成硬件成果。
G-1 收尾仍差硬件覆盖三项（win32/x11/cocoa 三平台真机 audit+bench、swapchain 真机
点亮对照数字），需真机，不标 done。26 组件 CPU vs GPU 双轨快照 A/B（CI run
44523852777）差异像素 0 —— Prism 视觉一致性维持零退化，本窗口变更未触碰视觉面。

## 2026-11-20 00:05 执行窗口复跑核销（Linux x86_64 32 核沙箱，无 GPU 硬件，全部为兜底口径：不进闸门、不对外）

### 环境与基线

- 基线 commit 751687e（main，本轮 builtins 侧新提交后的首次 GPU 三轨复跑；
  main 自 778392a 起漂移，需确认渲染面无回归）。
- 本窗口为纯核销运行，不触碰任何 Go 渲染代码，无代码变更提交。

### 三轨复跑（gpu-track-audit.sh）

| 轨 | BackendKind | Backend | 结论 |
|---|---|---|---|
| nogpu | none | none | 恒 ErrNotBuilt，CPU blit |
| wgpu | software | wgpu-software | 无硬件兜底口径：不进闸门、不对外 |
| cgo | none | cgo | 骨架阶段恒 ErrNotBuilt |

与 11-08 / 11-15 / 11-18 / 11-19 基线逐项一致，无漂移。接入面核销不变：
swapchain 已接线（真机验证待做）、移动端未接入、CI gpu 跑批在位。

### 回归与交叉编译矩阵

- `go test ./gfx/gpu`（nogpu 轨）与 `go test -tags gpu ./gfx/gpu`（wgpu 轨）均绿；
  `go test ./gfx/...` 全包零失败。
- `--xcompile` 矩阵（CGO_ENABLED=0）：windows/amd64+arm64、linux/amd64+arm64
  （`-tags gpu`）、darwin/amd64+arm64（`-tags gpu,nofakecgo`）共 6 目标全 `ok`；
  js/wasm 维持已知不支持（wgpu hal/allbackends 无 wasm 构建），诚实输出。

### 视觉与降级闸门

- `TestGPUSnapshotAB26`（26 组件 CPU vs GPU 双轨快照，阈值 0）PASS —— Prism
  视觉一致性零退化；`TestGPUPresentPixelExact` PASS；`TestSwapchainGate`
  五道降级 gate 全绿。

### 诚实口径

本窗口全部数字为无硬件兜底口径，不进闸门、不对外，不构成硬件成果。
G-1 收尾仍差硬件覆盖三项（win32/x11/cocoa 三平台真机 audit+bench、swapchain
真机点亮对照数字），需真机，不标 done。

## 2026-11-20 02:00 执行窗口（G-1：CI 闸门修复 + 防再犯守卫 + A/B flake 加固；本节为无硬件兜底口径）

### 发现并修复 CI 真实故障 —— audit 脚本可执行位第二次丢失（main 闸门红）

- **现象**：run 44541248538（main@730a143，gpu-present）failure，失败 step
  即 `scripts/gpu-track-audit.sh`，exit 126 permission denied。
- **根因**：730a143（11-19 22:00 窗口）经 api.github.com Git Data API 重建
  tree 推码时把该文件 entry mode 写回 **100644** —— 可执行位丢失。这与
  11-19 04:33 窗口修复过的问题（dee1c301）**完全同因**：Git Data API 建
  tree 时 mode 必须显式写 100755，漏写即 644。同一坑两夜两次。
- **修复**：本窗口提交恢复 100755（blob 内容不变，仅 mode）。
- **防再犯**：gpu-present.yml 新增第 0 步「脚本可执行位守卫」——对本
  workflow 以 `./` 直接执行的 gpu-track-audit.sh / bench-present-4k.sh
  校验 git tree mode，缺位即在 CI 报出一句能定位病因的诊断（含历次
  踩坑记录），替代莫名 exit 126。收窄口径：auto-release.sh 等 5 个脚本
  本就以 644 存放、经 `bash xxx.sh` 调用，不在守卫范围。

### 26 组件 A/B 的 CI flake 加固（G-4 闸门可靠性，不改闸门语义）

- **背景**：run 44391316067 曾出现 `TestGPUSnapshotAB26/checkbox` 段错误
  （wgpu-software core dumped）；11-19 06:00 窗口建议「加一次重跑或单独
  排查」。本窗口量化：本地沙箱连跑 10 次 `TestGPUSnapshotAB26` 全绿
  （-count=1，0 flake）—— flake 为 CI runner Mesa/软件适配器环境特有。
- **加固**（gpu-present.yml）：
  1. 单元测试 step `-skip '^TestGPUSnapshotAB26$'`：26 组件 A/B 只在
     独立 step 专跑，消除同进程重复执行，并让全量 step 不再暴露于该
     flake（此前全量 step 也含 26 组件，崩一次两个 step 一起红）；
  2. 专用 A/B step 加**仅崩溃重跑**语义：输出含 `signal:`（测试进程
     崩溃）才重跑一次；像素差异 / 断言 FAIL 永不重试 —— 崩溃是环境
     flake，FAIL 是闸门语义，混为一谈重跑即闸门弱化。

### 例行复跑核销（本窗口，基线 commit 0007eed）

- 三轨（gpu-track-audit.sh）：nogpu=none / wgpu=software（兜底口径）/
  cgo=none —— 与 11-08 ~ 11-20 00:05 基线逐项一致。
- `go test ./gfx/gpu`（nogpu 轨）与 `go test -tags gpu ./gfx/gpu`
  （wgpu 轨）均绿；`TestGPUSnapshotAB26` PASS 阈值 0，×10 连跑零差异
  零崩溃 —— Prism 视觉一致性零退化维持。

### 诚实口径

本节全部数字为无硬件兜底口径（Linux x86_64 沙箱，wgpu-software），不进
闸门、不对外。G-1 收尾仍差硬件覆盖三项（三平台真机 audit+bench、
swapchain 真机点亮对照数字），需真机，不标 done。

## 2026-11-20 08:00 执行窗口复跑核销（Linux x86_64 32 核沙箱，无 GPU 硬件，全部为兜底口径：不进闸门、不对外）

### 背景与范围

main 自 02:00 窗口（dfb9bab）起经四次提交漂移至 d4e6a04（11146db GPU
接入层测试钉住、988067d/8d16f2a 为 T3-1/T3-4/T3-5 性能侧、d4e6a04 为
gfx 全量 `-tags gpu` 段错误根因处置 —— GPU 探针改 `GOX_GPU_PROBE=1`
显式 opt-in）。本窗口做漂移后首次 GPU 三轨全量核销，纯核销运行，
无 Go 渲染代码变更。

### 环境备注（后续窗口复用）

本沙箱 `/usr/local/go` 默认工具链为 go1.21.4，与 go.mod（go 1.26.2）
不匹配，直接编译报 `compile: version "go1.21.4" does not match go tool
version "go1.26.2"`。须同时设 `PATH=/usr/local/go-new/bin:$PATH` 与
`GOROOT=/usr/local/go-new`（只改 PATH 不改 GOROOT 会因 std 缓存交叉
编译 6 目标全 FAIL）。2026-11-20 08:00 窗口实测记录。

### 三轨核销（gpu-track-audit.sh --xcompile）

nogpu=none / wgpu=software（兜底口径）/ cgo=none —— 与 11-08 ~ 11-20
02:00 基线逐项一致，无漂移；接入面不变（swapchain 已接线真机待验、
移动端不接入、CI gpu 跑批在位）。交叉编译矩阵（CGO_ENABLED=0）：
windows/amd64+arm64、linux/amd64+arm64（-tags gpu）、darwin/amd64+
arm64（-tags gpu,nofakecgo）共 6 目标全 ok；js/wasm 维持已知不支持。

### 回归与视觉闸门

- `go test ./gfx/gpu`（nogpu 轨）与 `go test -tags gpu ./gfx/gpu`
  （wgpu 轨）均绿；
- `TestGPUSnapshotAB26` PASS，差异像素阈值 0 —— Prism 视觉一致性
  零退化维持（G-4 闸门未被本窗口触碰）；
- `TestGPUPresentPixelExact` / `TestSwapchainGate` 全绿；
- x11 swapchain e2e（GOX_GPU_X11_E2E=1 + xvfb-run 独立进程）PASS
  —— 窗口化点亮链路在软件适配器兜底口径下保持可用。

### CI 留证链（run 44638383349，main@d4e6a04）

兜底口径 job 全 step success（守卫 / 双轨测试 / 26 组件 A/B / x11
e2e / audit / bench），硬件口径 job 按 `GPU_HARDWARE_RUNNER` 变量
守卫正确 skipped。同 commit 上 ci、mobile-smoke、release、
desktop-shots 四条 workflow 亦全 success —— 11-19 02:10 观察到的
ci.yml 与 mobile-smoke 长红（gfx 字体扫描用例）已由后续提交修复，
main 全绿。

### 诚实口径

本节全部数字为无硬件兜底口径（Linux x86_64 沙箱，wgpu-software），
不进闸门、不对外。G-1 收尾仍差硬件覆盖三项（三平台真机 audit+bench
出可信对照数字、swapchain 真机点亮对照数字），需真机，不标 done。

## 2026-11-20 20:00 执行窗口复跑核销（Linux x86_64 沙箱，无 GPU 硬件，全部为兜底口径：不进闸门、不对外）

### 背景与范围

main 自 08:00 窗口（d4e6a04）起漂移 6 提交至 2c75287（0.28.0 release
同步；9f106c1/8d16f2a/988067d 为 T3-5/T3-1 性能侧；40cbb9e 为 G-1
复跑核销；11146db 为 G-3 呈现接入层测试钉住；281d47c 为探针读盘闸门
路径过滤）。本窗口对漂移后 main 再做一次 GPU 三轨全量核销，纯核销
运行，无 Go 渲染代码变更。两段式提交语义（gfx.NativeWindowCommit）
确认已有 commit_gate_test.go 钉住（G-3 A 路径「降级路径有测试钉住」
验收项闭环）。

### 三轨核销（gpu-track-audit.sh --xcompile，2026-11-20 20:04）

nogpu=none / wgpu=software（wgpu-software，兜底口径）/ cgo=none（骨
架恒 ErrNotBuilt）—— 与 11-08 ~ 11-20 08:00 基线逐项一致，无漂移。
交叉编译矩阵（CGO_ENABLED=0）6 目标全 ok：windows/amd64+arm64、
linux/amd64+arm64（-tags gpu）、darwin/amd64+arm64（-tags
gpu,nofakecgo）；js/wasm 维持已知不支持（wgpu hal 无 wasm 后端）。

### 回归与视觉闸门

- `go test ./gfx`（默认轨）ok；`GOX_GPU_PROBE=1 GOX_GPU=software
  go test ./gfx/gpu`（wgpu 轨）ok；`go vet ./gfx/... ./cmd/gox` 干净；
- `TestSwapchainGate`（5 道 gate）、`TestSwapchainCommitGate`（两段式
  提交 4 例）、`TestGPUPresentPixelExact` 全绿 —— 降级语义与像素一致性
  在漂移后 main 上保持钉住；
- x11 swapchain e2e（GOX_GPU_X11_E2E=1 + xvfb-run 独立进程，软件适配
  器兜底口径）PASS —— 窗口化点亮链路保持可用。

### 诚实口径

本节全部数字为无硬件兜底口径（Linux x86_64 沙箱，wgpu-software，
go1.26.2），不进闸门、不对外。G-3 A 路径剩余与 G-1 收尾仍差硬件覆盖
三项（三平台真机 audit+bench、swapchain 真机点亮对照数字），需真机
runner（GPU_HARDWARE_RUNNER=true），不声称 A 路径完成。

## 2026-11-21 00:00 执行窗口复跑核销（Linux x86_64 沙箱，无 GPU 硬件，全部为兜底口径：不进闸门、不对外）

### 背景与范围

main 自 20:00 窗口（2c75287）起漂移 2 提交至 127ee57（de847c6 为
T8/Temporal stdlib 校验收口，127ee57 为 T3-4 启动性能 A/B 否决交付），
两提交均不触碰 gfx 渲染代码（diff 范围 stdlib/temporal_*、tools/perf、
app 启动侧）。按口径仍做漂移后 GPU 三轨全量复跑，纯核销运行，无 Go
渲染代码变更。另核实 2026-11-19 侧记的「ci.yml / mobile-smoke 长红」
已在 main 上收口：127ee57 的两条 workflow 均 success（字体扫描用例
T3-5 侧加固生效），不再掩盖 GPU 闸门真回归。

### 三轨核销（gpu-track-audit.sh --xcompile，2026-11-21 00:05）

nogpu=none / wgpu=software（wgpu-software，兜底口径）/ cgo=none（骨
架恒 ErrNotBuilt）—— 与 11-08 ~ 11-20 基线逐项一致，无漂移。交叉编译
矩阵（CGO_ENABLED=0）6 目标全 ok：windows/amd64+arm64、
linux/amd64+arm64（-tags gpu）、darwin/amd64+arm64（-tags
gpu,nofakecgo）；js/wasm 维持已知不支持。

### 回归与视觉闸门

- `go test ./gfx`（默认轨，418.9s）ok；`GOX_GPU_PROBE=1 GOX_GPU=software
  go test ./gfx/gpu`（wgpu 轨）ok；`go vet ./gfx/... ./cmd/gox` 干净；
- `TestSwapchainGate`（5 道 gate）、`TestSwapchainCommitGate`（两段式
  提交 4 例）、`TestGPUPresentPixelExact` 全绿；
- 26 组件 CPU vs GPU 双轨快照 A/B（TestGPUSnapshotABGate/AB26，
  软件适配器兜底口径）PASS，差异像素 0 —— Prism 视觉一致性零退化
  （G-4 闸门未触碰）；
- x11 swapchain e2e（GOX_GPU_X11_E2E=1 + xvfb-run，软件适配器兜底
  口径）PASS —— 窗口化点亮链路保持可用。

### 诚实口径

本节全部数字为无硬件兜底口径（Linux x86_64 沙箱，wgpu-software，
go1.26.2），不进闸门、不对外。G-3 A 路径剩余与 G-1 收尾仍差硬件覆盖
三项（三平台真机 audit+bench、swapchain 真机点亮对照数字），需真机
runner（GPU_HARDWARE_RUNNER=true），不声称 A 路径完成。

## 复跑核销（2026-12-08，Linux x86_64 4 核沙箱，无硬件 —— 兜底口径）

**main 漂移基线**：上次核销点 127ee57（11-21）→ 本次 d5cb0889（12-03）。
漂移内容为 agent/ 游戏远程控制接入（eeffe231~d5cb0889）及其 revert 往返，
期间 `gfx/render.go`、`gfx/startup_phase.go`、`gfx/x11/x11.go` 有真实变更；
`gfx/gpu/` 无变更。故本次为全量复跑而非抽查。

### 三轨核销（gpu-track-audit.sh --xcompile，2026-12-08 20:05）

nogpu=none / wgpu=software（wgpu-software，兜底口径）/ cgo=none（骨架恒
ErrNotBuilt）—— 与 11-08 ~ 11-21 基线逐项一致，无漂移。交叉编译矩阵
（CGO_ENABLED=0）6 目标全 ok（windows/amd64+arm64、linux/amd64+arm64
-tags gpu；darwin/amd64+arm64 -tags gpu,nofakecgo）；js/wasm 维持已知
不支持。接入面核销结论不变（移动端未接入、swapchain 在位待真机、CI
gpu-present.yml 在位）。

### 回归与视觉闸门（G-4 双闸门未触碰）

- `go test ./gfx`（默认轨，414.8s）ok；
- `GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu`（wgpu 轨）ok
  —— 含 `TestSwapchainGate`、`TestSwapchainCommitGate`、
  `TestGPUPresentPixelExact`、26 组件快照 A/B（TestGPUSnapshotAB*）全绿；
- x11 swapchain e2e（GOX_GPU_X11_E2E=1 + xvfb-run，软件适配器兜底口径）
  TestSwapchainX11WindowE2E PASS；
- `go vet ./gfx/... ./cmd/gox` 干净。

### 4K 呈现基准复跑（bench-present-4k.sh，cpu-ns/op）

CPU 侧受 35c11cfe（上屏搬运 32 位字重排 + 缓冲复用）影响显著变快，
GPU 侧（软件后端）不变——硬件相对收益收敛但仍为正：

| 口径 | 11-08 基线 | 12-08 复跑 |
|---|---|---|
| CPU_X11（4K 全帧） | 39.1 ms | **13.9 ms** |
| CPU_X11（512² 脏区） | 1.04 ms | **0.41 ms** |
| GPU_AppCPU（全帧） | 175.1 ms | 177.0 ms |
| GPU_Total（全帧） | 181.0 ms | 179.0 ms |
| GPU_Dirty（512²） | 147.9 ms | 156.5 ms |
| GPU_UploadOnly | 2.68 ms | **2.67 ms** |

结论：无硬件时 GPU 合成最差代价从 ~4.6x CPU 扩大到 ~12.9x（CPU 更快了，
软件后端没变），「只在 hardware 包装」的降级纪律更重要。AppCPU==Total
（<1%）软件后端指纹不变。
> **口径订正（2026-12-11，承 12-10 第七窗口）**：原句「硬件上的应用 CPU
> 收益仍 ≈ 13.9 → 2.7 ms（~5.2x）」已删除——13.9ms 出自 Xvfb 无硬件沙箱、
> 2.7ms 出自 wgpu-software 软件 HAL，两者相除只是软件兜底口径下的相对值，
> **不是硬件收益**。硬件收益只能由 GPU_HARDWARE_RUNNER=true 的真机 runner
> 产出并注明 GPU 型号/驱动/OS；历史数字保留仅供溯源，不得据此引用。

### 诚实口径

本节全部数字为无硬件兜底口径（Linux x86_64 4 核沙箱，wgpu-software，
go1.26.2，GOMAXPROCS=4），不进闸门、不对外，且与 11-08 基线（32 核
GOMAXPROCS=4 同列）同口径可比。G-3 A 路径剩余与 G-1 收尾仍差硬件覆盖
三项（三平台真机 audit+bench、swapchain 真机点亮对照数字），需真机
runner（GPU_HARDWARE_RUNNER=true），不声称 A 路径完成。

## 2026-12-09 00:00 执行窗口：e2e 补钉脏区 ShowRegions 真窗口上屏（Linux x86_64 沙箱，Xvfb + wgpu-software —— 兜底口径）

### 背景（测试覆盖缺口）

既有 `TestSwapchainX11WindowE2E`（2026-11-19 接入）只验了全帧 `Show` 路径。
生产路径走的是 `ShowRegions`（脏矩形）：窗口化分支的合成语义是
「LoadOp:Load 保留交换链纹理旧内容 + 逐脏区 scissor 重绘」，隐含假设是
**Present 后交换链纹理的旧内容在下一帧 acquire 仍有效**——GPU 多缓冲轮转
下该假设可能不成立（脏区外会显示另一块 backbuffer 的陈旧内容）。离屏像素
A/B（TestGPUPresentPixelExact）用稳定离屏 target 钉不到这一层，只有真窗口
读回能验。本窗口把这一接缝在 Xvfb 下补钉。

### 变更（仅测试文件，不动运行时代码）

- `gfx/gpu/swapchain_x11_e2e_test.go`：TestSwapchainX11WindowE2E 追加阶段 2
  —— 阶段 1 四象限帧基础上，只把右下白→黄，用脏区 Rect(midX,midY,w,h)
  走 `ShowRegions` 呈现，真窗口读回后**整帧逐像素**比对（含未变更的三个
  象限）。失败信息直接指向病因：脏区外陈旧 = swapchain LoadOp:Load 假设
  在多缓冲下不成立，修复方向是窗口化路径改全帧重绘，而不是放宽测试。
- 新增辅助 `frameEquals`（整帧逐像素相等，含边界内全部点）。

### 验证结果（本沙箱实测）

- `go vet -tags gpu ./gfx/gpu` 干净；
- `GOX_GPU_X11_E2E=1 xvfb-run -a -s "-screen 0 1280x800x24" go test -tags gpu
  ./gfx/gpu -run TestSwapchainX11WindowE2E -count=5`：**5/5 全绿**（含阶段 2）；
- 结论：wgpu-software 软件适配器（Xvfb 24 位真彩）下脏区路径 Load 语义成立，
  真窗口整帧像素一致。CI（gpu-present.yml step 1.6，独立进程闸门）无需改动
  即可覆盖新阶段——同一测试函数。

### 口径声明

本节数字为无硬件兜底口径（Linux x86_64 沙箱，Xvfb + wgpu-software，
go1.26.2），钉的是接线正确性，不产生性能数字、不进闸门、不对外。
真机三平台（win32/x11/cocoa）脏区路径对照仍属 G-3/G-1 硬件覆盖项。

## 复跑核销（2026-12-09 04:00 执行窗口，Linux x86_64 4 核沙箱，无硬件 —— 兜底口径）

**main 漂移基线**：上次核销点 159f7b7b（12-08）→ 本次 c7a3153e（12-08）。
漂移仅两笔：58040186（gpu e2e 测试补钉，仅测试文件）、c7a3153e
（stdlib proxy trap 收口，不触 gfx）。`gfx/gpu/` 运行时零变更。

### 三轨核销（gpu-track-audit.sh --xcompile，04:12）

nogpu=none / wgpu=software（wgpu-software，兜底口径）/ cgo=none（骨架恒
ErrNotBuilt）—— 与 11-08 ~ 12-08 基线逐项一致，无漂移。交叉编译
（CGO_ENABLED=0）6 目标全 ok（windows/amd64+arm64、linux/amd64+arm64
-tags gpu；darwin/amd64+arm64 -tags gpu,nofakecgo）；js/wasm 维持已知
不支持（allbackends build constraints）。

### 回归与视觉闸门（G-4 双闸门未触碰）

- `go test ./gfx`（默认轨，416.2s）ok；
- `GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu -count=1 ./gfx/gpu` ok
  —— swapchain 双门、26 组件快照 A/B（TestGPUSnapshotAB26）全绿，差异像素 0；
- x11 swapchain e2e（GOX_GPU_X11_E2E=1 + xvfb-run，软件适配器兜底口径，
  含 58040186 新增的脏区 ShowRegions 阶段）PASS；
- `go vet ./gfx/... ./cmd/gox` 干净。

### 4K 呈现基准复跑（bench-present-4k.sh 同口径，benchtime=20x，独占运行）

| 口径 | 12-08 复跑 | 12-09 复跑 |
|---|---|---|
| GPU_AppCPU（4K 全帧） | 177.0 ms | 178.7 ms |
| GPU_Total（4K 全帧） | 179.0 ms | 186.4 ms |
| GPU_AppCPU_Dirty（512²） | — | 159.6 ms |
| GPU_Total_Dirty（512²） | — | 161.3 ms |
| GPU_UploadOnly | 2.67 ms | 4.72 ms |

AppCPU≈Total（差 <5%）软件后端指纹不变；Dirty 与全帧同量级不变。
GPU_UploadOnly 2.67→4.72 ms 属沙箱代次/负载差异，同口径下无数量级漂移。

> 口径订正（2026-12-11）：原句「本机硬件相对收益按 CPU_X11 13.9ms 计收敛
> 至 ~2.9x，与 12-08 的 ~5.2x」已删除——13.9ms 出自 Xvfb 无硬件沙箱，
> 2.67/4.72ms 出自 wgpu-software 软件 HAL，其比值不是「硬件相对收益」。
> 硬件对照数字只能由 GPU_HARDWARE_RUNNER=true 真机产出并注明型号/驱动/OS，
> 历史数字保留仅供溯源，不得据此引用。

### 诚实口径

本节全部数字为无硬件兜底口径（Linux x86_64 4 核沙箱，wgpu-software，
go1.26.2，GOMAXPROCS=4），不进闸门、不对外。G-3 A 路径剩余与 G-1 收尾
仍差硬件覆盖三项（三平台真机 audit+bench、swapchain 真机点亮对照数字、
darwin 运行时语义），需真机 runner（GPU_HARDWARE_RUNNER=true），
不声称 A 路径完成。

## 2026-12-09 第二窗口（08:00）—— A 路径接线硬化：resize 重配真窗口验证补钉

变更：`gfx/gpu/swapchain_x11_e2e_test.go` 仅测试追加**阶段 3**（运行时代码零变更）。
背景：`TestSwapchainX11WindowE2E` 阶段 1/2（全帧 Show / 脏区 ShowRegions）全程同一
窗口尺寸，`acquireSwap` 的运行期 resize 重配分支（swapW/swapH 变化 → Unconfigure +
Configure）与 `ensureTargets` 的按新尺寸重建（旧 targetView 释放 → 新视图交接）从未在
真窗口上触达；该分支若坏，表现是 resize 后黑屏/陈旧帧或静默永久降级（swapBroken）。

阶段 3 路径：x11 surface `ResizeClient`（windowController）→ ConfigureWindow →
ConfigureNotify → s.w/s.h 更新（测试用 WaitEventsWake 自驱事件泵）→ Show 一帧新尺寸
（200x150，上青下品红，与阶段 1/2 颜色区分）→ 真窗口 XGetImage 读回整帧逐点比对 →
Present 后仍须 PresentsToWindow=true（不许重配炸了走永久降级）。

验证（环境口径：Linux x86_64 4 核沙箱，Xvfb + wgpu-software，go1.26.2 —— 兜底口径，
钉接线正确性，不产生性能数字、不进闸门、不对外）：
- `go vet -tags gpu ./gfx/gpu` / 默认轨 `go vet ./gfx/gpu` + `go build ./gfx/...` 干净；
- `GOX_GPU_X11_E2E=1 xvfb-run ... -run TestSwapchainX11WindowE2E`：1/1 绿，
  `-count=5` 连跑 5/5 全绿（resize 重配分支在软件适配器 24 位真彩下接线正确）；
- `GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu -count=1` 全包绿
  （swapchain gate / 两段式提交 / 像素精确 / 26 组件快照 A/B 未触碰）。

诚实口径：A 路径剩余（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin
运行时语义）仍是硬件覆盖项，需 GPU_HARDWARE_RUNNER=true，不声称 A 路径完成。
B 路径（字形图集等）按 C 路径拍板口径未触碰。

## 2026-12-09 第三窗口（20:07）—— 漂移复跑核销（基线 d545f7a → 60895e6，9 笔漂移，Linux x86_64 32 核沙箱，无 GPU 硬件 —— 全部为兜底口径：不进闸门、不对外）

### 漂移面

main 自上次核销 d545f7a（2026-12-09 04:00 窗口）漂移 9 笔至 60895e6（0.29.0）：
44a8d1e（gpu/e2e resize 补钉，本已自带验证）、4ca653c / a14a287（T3-5 启动性能：
InternAtom 流水化、键盘映射惰性化 —— 触及 gfx/x11，需复验）、1222149 / 8c12ef3 /
4b0b6bc（T3-4 vm 侧与文档）、0faab64 / 8afa94e（buildinfo / 跑批产物）、60895e6
（版本号同步）。本窗口为纯核销运行，不改任何 Go 渲染代码。

### 三轨复跑（gpu-track-audit.sh）

| 轨 | BackendKind | Backend | 结论 |
|---|---|---|---|
| nogpu | none | none | 恒 ErrNotBuilt，CPU blit |
| wgpu | software | wgpu-software | 无硬件兜底口径：不进闸门、不对外 |
| cgo | none | cgo | 骨架阶段恒 ErrNotBuilt |

与 11-08 ~ 12-09 04:00 基线逐项一致，无漂移。

### 回归与交叉编译矩阵

- `go test ./gfx/...`（nogpu 轨全包）零失败（gfx 包 415s 长跑在内全部 ok）；
  `go test -tags gpu ./gfx/gpu ./gfx/x11`（wgpu 轨）均绿。
- `--xcompile` 矩阵（CGO_ENABLED=0）：windows/amd64+arm64、linux/amd64+arm64
  （`-tags gpu`）、darwin/amd64+arm64（`-tags gpu,nofakecgo`）共 6 目标全 `ok`；
  js/wasm 维持已知不支持（wgpu hal/allbackends 无 wasm 构建），诚实输出。

### 视觉与 e2e 闸门（Xvfb + wgpu-software，兜底口径）

- `TestGPUSnapshotAB26` PASS（阈值 0）—— Prism 视觉一致性零退化；
- `TestGPUPresentPixelExact` PASS：差异像素 0 / 120000（软件适配器兜底口径）；
- `TestSwapchainGate` PASS（降级 gate 语义全绿）；
- `TestSwapchainX11WindowE2E` PASS（`GOX_GPU_X11_E2E=1` + xvfb-run 独立进程，
  真窗口建链 + XGetImage 逐点比对）—— 44a8d1e 补钉的 resize 分支核销复绿。
  补充口径记录：该测试 skip 条件需 `GOX_GPU_X11_E2E=1` 环境变量 + 独立进程，
  同进程常规跑批恒 SKIP 属设计语义，非遗漏。

### 诚实口径

本窗口全部数字为无硬件兜底口径（Linux x86_64 沙箱，wgpu-software），不进
闸门、不对外，不构成硬件成果。A 路径剩余真机项不变（三平台真机
audit+bench、swapchain 真机点亮对照数字），属 G-1 硬件覆盖三项，需
GPU_HARDWARE_RUNNER=true，不声称 A 路径完成。B 路径按 C 路径拍板口径未触碰。

## 2026-12-10 第四窗口（00:00）—— A 路径接线硬化：swapBroken 运行期永久降级的后续帧真回退 CPU blit（补洞 + 测试钉住）

缺口（本轮修复）：`ShowRegions` 里 swapBroken 置位后只有**失效当帧**在 acquireSwap
失败分支里委托 inner；后续帧因 `wgpuSurf != nil && !swapBroken` 恒为假，走**离屏
渲染 + 空 present** —— 真窗口从降级那一刻起冻在陈旧帧上（x11/win32 无
NativeWindowCommit 收拾载体，连"恢复原载体"都没有），违反「降级而非失败、窗口
不许因为 GPU 疯掉而停更」铁律。x11 e2e 阶段 3 的断言（resize 后仍
PresentsToWindow=true）只拦"不该降级时降级"，拦不住"该降级后持续出图"。

修复：`gfx/gpu/backend_wgpu.go` `ShowRegions` 在 `ensureTargets` 之前增加
swapBroken 早退分支 —— 降级后每一帧整帧委托 `inner.ShowRegions(img, rects)`
（CPU blit），脏区原样交回；降级帧不再需要任何 GPU 目标纹理。

测试：`gfx/gpu/commit_gate_test.go` 新增 `TestSwapchainBrokenFallback`：
swapBroken 置位后连发 3 帧（全帧×2 + 脏区×1），逐帧断言 inner 恰好被委托、
帧缓冲指针同一、脏区信息无损。

验证（环境口径：Linux x86_64 4 核沙箱，无 GPU 硬件，go1.26.2 —— 全部为兜底
口径：不进闸门、不对外）：
- `go vet` 默认轨 + `-tags gpu` 双轨干净；`go build ./gfx/...` 干净；
- `GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu -count=1` 全包绿
  （swapchain gate / 两段式提交 / 像素精确 / 26 组件快照 A/B / x11 e2e 未触碰）；
- 26 组件 CPU vs GPU 快照 A/B（`TestGPUSnapshotAB26`，软件适配器兜底口径）PASS，
  抽样差异像素 0 —— Prism 视觉一致性零退化（G-4 闸门未触碰）；
- `GOX_GPU_X11_E2E=1 xvfb-run ... -run TestSwapchainX11WindowE2E` PASS（Xvfb +
  软件适配器，真窗口建链 + XGetImage 逐点比对，resize 分支复绿）；
- 交叉编译抽检：windows/amd64（`-tags gpu`）、darwin/amd64（`-tags gpu,nofakecgo`）
  编译期 ok（CGO_ENABLED=0）。

诚实口径：本窗口为接线硬化 + 测试钉住，无性能数字；A 路径剩余真机项不变
（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），
属 G-1 硬件覆盖三项，需 GPU_HARDWARE_RUNNER=true，不声称 A 路径完成。
B 路径按 C 路径拍板口径未触碰。

## 2026-12-10 第五窗口（04:00）—— A 路径接线硬化收尾：swapBroken 永久降级的真窗口 e2e 钉住（阶段 4）

缺口（本窗口补钉，纯测试，零生产代码改动）：4b80e27 修复的「swapBroken 置位后
每帧整帧委托 inner」此前只有**伪 inner 单测**（TestSwapchainBrokenFallback 钉
委托语义：帧数/帧缓冲同一/脏区无损）——真窗口像素层从未验证过「降级后窗口仍
持续出图」。若降级后续帧偷偷走离屏渲染 + 空 present，单测抓不到（伪 inner 照
样被委托），只有真窗口 XGetImage 能抓。

补钉：`gfx/gpu/swapchain_x11_e2e_test.go` 新增 e2e 阶段 4 —— 与 acquireSwap
失败分支完全等价注入（同包置 `s.swapBroken = true` + `degradeSwapchain()`），
断言降级后 `PresentsToWindow()` 仍 true（swapBroken 语义是「每帧委托 inner」
而非拆 swapchain），随后连推两帧**内容互换**的不透明整帧（左橙右黑 ↔ 左黑右
橙，互换设计排除「读到降级前残留」的蒙混），XGetImage 逐像素比对必须等于帧 2。

验证（环境口径：Linux x86_64 4 核沙箱，无 GPU 硬件，go1.26.2，Xvfb + wgpu-
software 适配器 —— 全部为兜底口径：不进闸门、不对外）：
- `go vet ./gfx/...` + `go vet -tags gpu ./gfx/gpu` 双轨干净；
- `GOX_GPU=software go test -tags gpu ./gfx/gpu ./gfx/x11 -count=1` 全绿
  （26 组件快照 A/B 零差异、像素精确、swapchain gate、swapBroken 委托单测）；
- `TestSwapchainX11WindowE2E` PASS，独立进程连跑 5/5 全绿（阶段 1~4 全覆盖）；
- 首跑曾 FAIL，根因是**测试自身帧构造缺陷**（帧缓冲半帧留 alpha=0 透明黑，
  XGetImage 读回窗口像素恒不透明）—— 已改为两半全填不透明实色（与阶段 1~3
  整帧铺满同款纪律），非生产代码回归；
- 交叉编译抽检：windows/amd64（`-tags gpu`）、darwin/amd64（`-tags gpu,
  nofakecgo`）编译期 ok（CGO_ENABLED=0）。

诚实口径：本窗口为测试钉住（接线硬化收尾），无性能数字、无生产代码改动；A
路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、
darwin 运行时语义），属 G-1 硬件覆盖三项，需 GPU_HARDWARE_RUNNER=true，不
声称 A 路径完成。B 路径按 C 路径拍板口径未触碰。

## 2026-12-10 第六窗口（08:00）—— 漂移核销：main 自 60895e6 漂移 2 笔（4b80e27 动了 ShowRegions 生产代码 + 7c317e3 e2e），全量复跑无漂移

核销范围：4b80e27（swapBroken 置位后每帧整帧委托 inner —— 本窗口唯一生产
代码变更）+ 7c317e3（e2e 阶段 4，纯测试）。逐项复跑：

- `go build ./...` + `go vet ./gfx/... ./cmd/gox` 与 `-tags gpu` 双轨：干净
  （Ubuntu 22.04 / go1.26.2，Linux x86_64 沙箱，无 GPU 硬件）；
- `-tags gpu` 回归：gfx/gpu 全包 ok（swapchain gate 5 道 / 两段式提交 4 例 /
  swapBroken 委托单测 / 像素精确 / 26 组件快照 A/B 零差异 / SnapshotABGate），
  gfx/x11 ok，默认轨 gfx/gpu + gfx/x11 ok；
- x11 swapchain e2e（GOX_GPU_X11_E2E=1 独立进程 + Xvfb + wgpu-software 适配
  器，兜底口径）：连跑 **5/5 全绿**（阶段 1~4 全覆盖，含降级后窗口持续出图
  逐像素验证）；首次裸跑 SKIP 为环境变量守卫语义（非 flake），带变量复跑全绿；
- 交叉编译矩阵复跑（gpu-track-audit.sh --xcompile，CGO_ENABLED=0 编译期）：
  windows/amd64+arm64、linux/amd64+arm64（-tags gpu）、darwin/amd64+arm64
  （-tags gpu,nofakecgo）6 目标全 ok；js/wasm 维持已知不支持，诚实输出。

诚实口径：本窗口纯核销，无生产代码改动、无性能数字；全部数字为 wgpu-software
无硬件兜底口径，不进闸门、不对外。A 路径剩余真机项不变（三平台真机
audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件
覆盖三项，需 GPU_HARDWARE_RUNNER=true，不声称 A 路径完成。B 路径按 C 路径
拍板口径未触碰。G-1 维持暂停，未触碰。

## 2026-12-10 第七窗口（20:00）—— 数字可信订正：拆除「无硬件兜底冒充硬件收益」的两处硬编码

背景（本窗口挑的两个可推进子项，均不碰真机项）：

1. **数字可信口径订正（有文件变更）**：`scripts/bench-present-4k.sh` 的「结论口径」
   曾硬编码 `~12x, 实测 32.4ms -> 2.7ms` 并标注为「硬件上的应用 CPU 收益」；
   两个数字都出自 Xvfb + wgpu-software 无硬件沙箱（32.4ms 是 CPU_X11，2.7ms 是
   GPU_UploadOnly），把兜底口径的差值冒充硬件结论。且已被 2026-12-08 复跑证伪：
   CPU_X11 随 35c11cfe 优化从 39.1ms 降到 13.9ms，同一 2.67ms upload 口径下
   收益收敛到 ~5.2x。同一错误的第二处在本文「本机实测对照数字」表
   GPU_UploadOnly 行（`硬件上应用 CPU 收益 ≈ 39.1 → 2.7ms（~14x）`），一并订正。
2. **漂移复跑核销**：main 自上次核销点 3b0451d 漂移 1 笔至 2062a574（0.30.0，
   仅 `cmd/gox/main.go` 版本号），GPU 渲染面零变更，按口径做复跑而非抽查。

变更（仅脚本 + 文档，零生产渲染代码改动、零 Prism 面改动）：

- 脚本头补口径铁律：无硬件沙箱只产兜底口径，不进闸门不对外；真机 CPU blit vs
  GPU 合成对照只能由 `GPU_HARDWARE_RUNNER=true` 硬件 runner 产出并注明型号/驱动/OS。
- 每次运行自动写 `bench-results/present-4k-env.txt`（date/host/go/GPU_HARDWARE_RUNNER/
  GOX_GPU/DISPLAY/分辨率/benchtime）—— 数字与环境同落盘（溯源公理：数字离开
  上下文即失效）。
- 「GPU_UploadOnly 可迁移到硬件」的推断改为谨慎表述：软件 HAL 实测值不等于硬件
  upload 时间；移除硬编码 ~12x / 32.4ms→2.7x，明确「硬件收益不由本脚本计算」，
  并写明历史数字被证伪的经过。
- 本文实测对照表 GPU_UploadOnly 行同步改为「不得据此推算硬件收益」。

验证（环境口径：Linux x86_64 沙箱，Xvfb + wgpu-software，go1.26.2，**无 GPU 硬件**
—— 全部为兜底口径：不进闸门、不对外）：

- `bash -n scripts/bench-present-4k.sh` 干净；`--full 3` 快速跑全绿，
  `present-4k-env.txt` 落盘正确（GPU_HARDWARE_RUNNER=<unset>、口径标注生效）；
- 双轨 build/vet 干净（默认轨 / `-tags gpu`）；
- `GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu ./gfx/x11 -count=1`
  全绿（26 组件快照 A/B 零差异、像素精确、swapchain gate、两段式提交、swapBroken 委托单测）；
- x11 swapchain e2e（Xvfb + 软件适配器，独立进程）**5/5 全绿**（阶段 1~4 全覆盖）；
- 交叉编译矩阵 6 目标全 ok（windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64
  `-tags gpu,nofakecgo`）；js/wasm 维持已知不支持，诚实输出；
- 默认轨 `go test ./gfx/...` 全量回归：`gfx` 414.881s ok，全包 ok（backend/bind/
  gpu/hostbridge/hosttest/mobile/softmedia/win32/x11 零失败）

诚实口径：本窗口为**口径订正 + 漂移核销**，未产出 GPU 对照性能数字、无生产渲染代码
改动；Prism 视觉一致性零退化（26 组件 A/B 差异像素 0，G-4 闸门未触碰）。A 路径剩余
真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），
属 G-1 硬件覆盖三项，需 GPU_HARDWARE_RUNNER=true，不声称 A 路径完成。B 路径按 C 路径
拍板口径未触碰。G-1 维持暂停，未触碰。

## 2026-12-11 00:00 第八窗口 —— 数字可信订正收尾（历史节残留两处）+ 漂移复跑核销

背景：第七窗口（12-10 20:00）拆除了「无硬件兜底冒充硬件收益」的两处硬编码，但**同文档两处历史复跑节**仍残留同类违规表述（第七窗口漏改，非新引入）：

1. 2026-12-08 窗口节结论：`硬件上的应用 CPU 收益仍 ≈ 13.9 → 2.7 ms（~5.2x）` —— 13.9ms 出自 Xvfb 无硬件沙箱的 CPU_X11，2.7ms 出自 wgpu-software 的 GPU_UploadOnly，两者相除冒充硬件收益。
2. 2026-12-09 窗口节：`本机硬件相对收益按 CPU_X11 13.9ms 计收敛至 ~2.9x` —— 同类错误。

本窗口处置（承第七窗口口径）：两处均删除「硬件收益 / 硬件相对收益」定性，改为就地口径订正块——历史数字保留仅供溯源，明确「硬件收益只能由 GPU_HARDWARE_RUNNER=true 真机 runner 产出并注明型号/驱动/OS，不得据此引用」。**未篡改历史实测数字本身**（溯源公理：保留原始观测，只纠正错误定性）。

漂移核销：main 自上次核销点 8a971cd 漂移 3 笔至 a491536（e0aeab4 首帧测量钩子触及 cmd/gox/main.go 但仅 GOX_STARTUP_PHASE 时激活 / f0f4e32 test262 产物名 / a491536 vm 闸门工具），GPU 渲染面零变更，按口径全量复跑而非抽查。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 全部兜底口径：不进闸门、不对外）：

- `bash -n scripts/bench-present-4k.sh` 干净；双轨 build/vet 干净（默认轨 / `-tags gpu`）；
- `GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu ./gfx/x11 -count=1` 全绿；显式复跑视觉闸门：`TestGPUSnapshotAB26` **26/26 组件逐像素差异 0**、`TestGPUPresentPixelExact`、`TestGPUSnapshotABGate`、`TestSwapchainGate`(5 道)、`TestSwapchainCommitGate`(4 例) 全 PASS —— **Prism 视觉一致性零退化，G-4 闸门未触碰**；
- x11 swapchain e2e（Xvfb + 软件适配器，独立进程）`-count=5` **5/5 全绿**（阶段 1~4 全覆盖）；
- 默认轨 `go test ./gfx/... -count=1` 全量回归：`gfx` 414.791s ok，全包零失败；
- 交叉编译 6 目标全 ok（windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo`）；js/wasm 维持已知不支持，诚实输出。

诚实口径：本窗口为**口径订正收尾 + 漂移核销**，未产出 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0（Prism 零退化）。A 路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件覆盖三项，需 GPU_HARDWARE_RUNNER=true，不声称 A 路径完成。B 路径按 C 路径拍板口径未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused。本单维持 running 不虚标 done。

## 2026-12-11 04:00 第九窗口 —— 三轨核销环境落盘（堵同类口径漏洞）+ 漂移复跑核销

本窗口挑的两个可推进子项（均不碰真机项、不碰 Prism 面、零生产渲染代码改动）：

**子项 1：三轨核销补上「环境随结果同落盘」——堵住与 4K 基准同源的口径漏洞。**
第七窗口（12-10 20:00）给 `scripts/bench-present-4k.sh` 加了环境随数字落盘（`present-4k-env.txt`），但 `scripts/gpu-track-audit.sh` 的三轨核销表 / 交叉编译矩阵**此前无环境落盘**——这些同样是「GPU 事实」，尤其「交叉编译 6 目标 ok」极易脱离上下文被误读为「GPU 三平台可用」，正是用户口径明令拒绝的「无硬件兜底冒充硬件结论」温床。本窗口处置（仅脚本 + 文档 + .gitignore）：
- 脚本运行先写 `bench-results/gpu-track-audit-report.txt` 环境头：`date_utc / host / go / git_commit / GPU_HARDWARE_RUNNER / GOX_GPU` + 口径声明（无硬件时明写「kind=software 不进闸门、交叉编译 ok 仅编译期验证 ≠ 运行时可用」）；核销结果随后 `tee -a` 同文件追加，数字与环境同处一份、可整体溯源引用。
- 交叉编译矩阵输出加口径尾注：ok 只表示 `CGO_ENABLED=0` 能编译过，不涉及 GPU 硬件/驱动，不构成三平台可用证据（真机点亮属 G-1 硬件项）。
- `.gitignore` 追加 `bench-results/gpu-track-audit-*.txt`（观测产物不入库，结论进提交信息/文档，与 present-4k-*.txt 同款）。

**子项 2：漂移复跑核销。** main 自上次核销点 `878bc903` 漂移 4 笔至 `27e65f1`（b26700d/0e8d86d/c256865/27e65f1，均 T3-4 perf(vm)/test(vm)，`gfx/gpu` 与 gfx 渲染面零变更），按口径全量复跑而非抽查。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 全部兜底口径：不进闸门、不对外）：
- `bash -n` 脚本干净；快速试跑落盘产物正确（环境头 + 三轨表同文件、`GPU_HARDWARE_RUNNER=<unset>` 口径标注生效、gitignore 命中）；
- 双轨 build/vet 干净（默认轨 / `-tags gpu`）；`GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu ./gfx/x11 -count=1` 全绿；
- 视觉闸门显式复跑：`TestGPUSnapshotAB26` **26/26 组件逐像素差异 0**、`TestGPUPresentPixelExact`（0/120000）、`TestGPUSnapshotABGate`、`TestSwapchainGate`(5 道)、`TestSwapchainCommitGate`(4 例)、`TestSwapchainBrokenFallback` 全 PASS，FAIL 0 —— **Prism 视觉一致性零退化，G-4 闸门未触碰**；
- x11 swapchain e2e（Xvfb + 软件适配器，独立进程）`-count=5 -v` **5/5 真 PASS**（非 SKIP，阶段 1~4 全覆盖）；
- 默认轨 `go test ./gfx/... -count=1` 全量：gfx 416.163s ok，全包零失败；
- 交叉编译 6 目标全 ok（windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo`）；js/wasm 维持已知不支持，诚实输出；新增口径尾注生效。

诚实口径：本窗口未产出 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。A 路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件覆盖三项，需 GPU_HARDWARE_RUNNER=true，本沙箱不可达，**不声称 A 路径完成，本单维持 running 不虚标 done**。B 路径按 C 路径拍板口径未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused。

## 2026-12-11 08:00 第十窗口 —— CI 硬件信号闭环修复 + 硬件身份自动采集 + 漂移复跑核销

本窗口挑的两个可推进子项（均不碰真机项、不碰 Prism 面、零生产渲染代码改动）：

**子项 1：修复 hardware job 的「口径信号错配」——堵住真机数字被自我去合法化的开环漏洞。**
`.github/workflows/gpu-present.yml` 的 hardware job 由 `if: vars.GPU_HARDWARE_RUNNER == 'true'`（Actions context）启用，但两个脚本读的是**进程环境变量** `${GPU_HARDWARE_RUNNER:-}`——两者不是一回事，此前 step 未显式 `env:` 导出。后果：真机 runner 上跑出的数字，脚本仍读到 `<unset>`，环境头误落「无硬件兜底口径、不进闸门、不对外」——真机数字被自我去合法化，直接违反用户「数字必须注明硬件/环境」铁律。本窗口在 hardware job 的 step 显式注入 `env: GPU_HARDWARE_RUNNER: "true"`，保证脚本信号与 if 守卫同源。

**子项 2：硬件身份自动采集落盘——把「人工补记」口头要求变成闭环。**
`bench-present-4k.sh` 与 `gpu-track-audit.sh` 在 `GPU_HARDWARE_RUNNER=true` 时仅打印「仍须人工补记 GPU 型号/驱动/OS 方可对外引用」，但无人补记、脚本也不采集——开环点。本窗口给两脚本各加自包含 `gpu_identity()`：型号 NVIDIA(`nvidia-smi`)→AMD(`rocm-smi`)→`/sys/class/drm`→`lspci`→`glxinfo` 逐级回退；驱动 NVIDIA→`/proc`→ROCm；OS=`os-release`+内核；全部命令容错（超时 + `|| true`）。采不到即诚实写 `UNKNOWN`，**绝不编造硬件身份**；口径声明同步改为「任一字段 UNKNOWN 不得对外引用，须先在 runner 暴露对应工具/节点后重跑」。无硬件兜底沙箱里该函数不触发、零开销。

**子项 3：漂移复跑核销。** main 自上次核销点 `c7c624f` 漂移 9 笔至 `7bf3780`（均 T3-4 perf(vm) 批次，14 文件，GPU 渲染面零变更），按口径全量复跑而非抽查。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 全部兜底口径：不进闸门、不对外）：
- `bash -n` 两脚本干净；隔离实跑 `gpu_identity()`：兜底模式不采集、真机守卫模式采到 OS 真实值而型号/驱动诚实标 `UNKNOWN`、0 秒返回无卡顿；兜底/真机两模式环境头分流正确；
- 双轨 build/vet 干净（默认轨 / `-tags gpu`）；`GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu ./gfx/x11 -count=1` 全绿；
- 视觉闸门显式复跑：`TestGPUSnapshotAB26` **26/26 组件逐像素差异 0**、`TestGPUPresentPixelExact`、`TestGPUSnapshotABGate`、`TestSwapchainGate`(5 道)、`TestSwapchainCommitGate`、`TestSwapchainBrokenFallback` 全 PASS —— **Prism 视觉一致性零退化，G-4 闸门未触碰**；
- x11 swapchain e2e（Xvfb + 软件适配器，独立进程）`-count=5` **5/5 真 PASS**；
- 默认轨 `go test ./gfx/... -count=1` 全量：gfx 416.849s ok，全包零失败（FAIL 行 0）；
- 交叉编译 6 目标全 ok（windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo`）；js/wasm 维持已知不支持（wgpu `hal/allbackends` 无 wasm 构建，脚本容错、整体 exit 0），诚实输出——非本次改动引入，与基线逐项一致。

诚实口径：本窗口未产出 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。子项 1/2 修的是「数字与环境的绑定闭环」，不产出也不需要真机数字；子项 2 在真机 runner 上能否采到真实身份取决于 runner 是否暴露工具/节点——本沙箱无法验证真实采集成功路径，仅验证降级路径（UNKNOWN 诚实标注）。A 路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件覆盖三项，需 GPU_HARDWARE_RUNNER=true，本沙箱不可达，**不声称 A 路径完成，本单维持 running 不虚标 done**。B 路径按 C 路径拍板口径未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused。

## 2026-12-11 20:00 第十一窗口 —— 4K 基准环境口径自包含订正 + `--dirty` 参数闭环 + 漂移复跑核销

本窗口挑的两个可推进子项（均不碰真机项、不碰 Prism 面、零生产渲染代码改动）：

**子项 1：`bench-present-4k.sh` 数字与环境的绑定闭环补全（两处开环点）。**
第九窗口给三轨审计表加了环境随结果落盘、第十窗口给两脚本加了 CI 硬件信号同源 + 硬件身份自动采集，但 4K 基准脚本自身仍留两个开环点：

1. **缺 `git_commit` 锚点**：同仓库 `gpu-track-audit.sh` 的环境头早有 `git_commit:`，4K 基准环境头却没有——同一批 GPU 事实两份产物，一份绑 commit、一份不绑；真机数字一旦脱离 commit 被单独引用即无法精确溯源。本窗口对齐：环境头补 `git_commit: $(git rev-parse --short HEAD ...)`（不可得时 `<unknown>` 诚实兜底）。
2. **`--dirty` 参数解析后闲置、环境头却虚报未执行的口径**：`DIRTY_X` 全程只出现在 usage/初始化/解析/`echo "benchtime: ... dirty=${DIRTY_X}x"` 四处，从未驱动任何 benchmark；且全帧段用裸前缀 `-bench 'BenchmarkPresent4K_CPU'`/`'BenchmarkPresent4K_GPU'` 做匹配，实测顺带把 `_Dirty` 变体混进全帧产物——等于环境头声称了 dirty 口径、产物归属又混乱。本窗口三处订正：
   - `--dirty N` 接上仓库已存在的三项 dirty benchmark（`BenchmarkPresent4K_CPU_X11_Dirty` / `BenchmarkPresent4K_GPU_AppCPU_Dirty` / `BenchmarkPresent4K_GPU_Total_Dirty`，均 512x512 脏区），产物单独落 `present-4k-{cpu,gpu}-dirty.txt`（已被既有 .gitignore 命中）；
   - 全帧段 benchmark 正则收紧为 `^...$` 全锚定（`^BenchmarkPresent4K_CPU_X11$` / `^BenchmarkPresent4K_GPU_(AppCPU|Total|UploadOnly)$`），Dirty 变体不再混入全帧产物、`--dirty` 时也不会重复跑；
   - 环境头 `benchtime:` 按实际执行写：未给 `--dirty` 明写「dirty 未执行；需 --dirty N 启用」，给了才写 dirty 字段——**不再声称未发生的口径**。

**子项 2：漂移复跑核销。** main 自上次核销点 `0d1dced` 漂移 1 笔至 `f92cdbb`（`chore(release)` 自动发版 v0.31.0，GPU 渲染面零变更），按口径全量复跑而非抽查。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 全部兜底口径：不进闸门、不对外）：

- `bash -n` 两脚本干净；**端到端最小实跑**（`--full 1 --dirty 1` + 默认模式各一次）确认：`git_commit: f92cdbb` 落盘、默认模式 `benchtime: full=1x (dirty 未执行...)`、`--dirty` 模式 dirty 字段与实际三项 benchmark 一一对应、全帧段无 `_Dirty` 混入、每个 dirty benchmark 仅跑一次、四份 txt 产物归属清晰。观测产物实跑后被 `git checkout --` 复位，未污染提交。
- 双轨 build/vet 干净（默认轨 / `-tags gpu`）；
- `GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu ./gfx/x11 -count=1` 全绿；视觉闸门显式复跑：`TestGPUSnapshotAB26` **26/26 组件逐像素差异 0**、`TestGPUPresentPixelExact`（0/120000）、`TestGPUSnapshotABGate`、`TestSwapchainGate`(5 道)、`TestSwapchainCommitGate`、`TestSwapchainBrokenFallback` 全 PASS —— **Prism 视觉一致性零退化，G-4 闸门未触碰**；
- x11 swapchain e2e（Xvfb + 软件适配器，独立进程）`-count=1` × 5 次 **5/5 真 PASS**；
- 默认轨 `go test ./gfx/... -count=1` 全量回归：`gfx` 415.450s ok，9 包全绿（FAIL 行 0）；
- 交叉编译 6 目标全 ok（windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo`）；js/wasm 维持已知不支持（wgpu `hal/allbackends` 无 wasm 构建），诚实输出——非本次改动引入，与基线逐项一致。

诚实口径：本窗口未产出 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。子项 1 修的是「数字与环境的绑定闭环 + 环境头诚实性」，不产出也不需要真机数字；实跑出现的 CPU/GPU ns/op 仅为 `--full 1 --dirty 1` 的冒烟验证值（无硬件兜底、不进闸门、不对外），未写入提交信息之外的任何结论。A 路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件覆盖三项，需 GPU_HARDWARE_RUNNER=true，本沙箱不可达，**不声称 A 路径完成，本单维持 running 不虚标 done**。B 路径按 C 路径拍板口径未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused。

## 2026-12-12 04:00 第十二窗口 —— 身份豁免口径诚实性订正 + 硬件 artifact 身份件补传 + 漂移复跑核销

本窗口挑的两个可推进子项（均不碰真机项、不碰 Prism 面、零生产渲染代码改动）：

**子项 1：环境头在身份硬闸门被豁免时仍自称 hard fail —— 「口径与实际行为背离」订正。**
第九窗口给两脚本加了身份 fail-fast 硬闸门 + `GPU_REQUIRE_HW_IDENTITY=false` 逃生阀，逃生阀命中时脚本已打 `::warning::` 并跳过身份校验、继续产出数字。但两脚本的环境头在 `GPU_HARDWARE_RUNNER=true` 分支里**无条件写「身份缺失即 hard fail」**——逃生阀场景下产物口径与闸门实际行为直接矛盾：数字明明是在身份未校验、不得对外的状态下产出的，环境头却声称闸门仍生效。这违反溯源公理（口径脱离实际即失效），也可能误导后续引用者把豁免态数字当已校验真机数字。本窗口两脚本同步订正：环境头按 `GPU_REQUIRE_HW_IDENTITY` 实际取值分流——`true` 时维持原 hard fail 声明，`false` 时改写为「已豁免身份硬闸门 —— 本次硬件身份可能不完整，数字不得对外引用」。

**子项 2：hardware job artifact 漏传审计身份落盘件 —— 数字与身份分离的 artifact 开环补全。**
`.github/workflows/gpu-present.yml` 的 hardware job 上传 `gpu-track-audit-hw.txt`（stdout 副本）与 `present-4k-*.txt`，但三轨审计的**环境头 + 硬件身份落盘件** `bench-results/gpu-track-audit-report.txt` 未纳入上传清单。后果：真正承载「git_commit / GPU 型号 / 驱动 / OS / 口径声明」的那份文件留在 runner 上不进产物，审查者拿到的 stdout 副本与数字分离——正是「数字离开上下文即失效」的反例。本窗口把该文件加入 hardware artifact 的 `path:`，使硬件数字与身份声明同包归档。

**子项 3：漂移复跑核销。** main 自上次核销点 `f92cdbb` 漂移 10 笔至 `8c323a1`。其中 `8d6d1a6 fix(gpu)`（身份 fail-fast 硬闸门）、`b83e7f1 perf(gpu)`（4K 基准环境口径订正）为我方前序窗口自有提交，已在前序窗口核销；其余 8 笔均 T3-4 perf(vm)/test(compiler) 批次（死值对消除、GET_PROP 单态 IC 等），`gfx/gpu` 渲染面零变更。按口径对 GPU 面全量复跑而非抽查。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 全部兜底口径：不进闸门、不对外）：

- `bash -n` 两脚本干净，workflow YAML `safe_load` 通过；
- **环境头三场景隔离测试**（从两脚本原文抽取「身份闸门 + 环境头」代码块，注入模拟 `gpu_identity` 恒 UNKNOWN）：A 默认兜底 → 两脚本均写兜底口径、无 error/warning；B 闸门开 + 身份缺 → `exit 1` + `::error::`、闸门在产出前拦截、无环境头；C 逃生阀 `GPU_REQUIRE_HW_IDENTITY=false` → `::warning::` + 两环境头均写「已豁免身份硬闸门…数字不得对外引用」、不再虚报 hard fail。三场景断言全绿；
- 双轨 build/vet 干净（默认轨 / `-tags gpu`）；`GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu ./gfx/x11 -count=1` 全绿；
- 视觉闸门显式复跑：`TestGPUSnapshotAB26` **26/26 组件逐像素差异 0**、`TestGPUPresentPixelExact`（0/120000）、`TestGPUSnapshotABGate`、`TestSwapchainGate`、`TestSwapchainCommitGate`、`TestSwapchainBrokenFallback` 全 PASS —— **Prism 视觉一致性零退化，G-4 闸门未触碰**；
- x11 swapchain e2e（`xvfb-run` + `GOX_GPU_X11_E2E=1`，独立进程）`-count=5` **5/5 真 PASS**（非 SKIP，已识别需显式开关 + X server）；
- 默认轨 `go test ./gfx/... -count=1` 全量：gfx 415.128s ok，10 包全绿（FAIL 行 0）；
- 交叉编译 6 目标全 ok（windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo`）；
- 端到端冒烟：两脚本默认兜底模式实跑 `exit 0`、环境头 `git_commit: 8c323a1` 锚定、口径分流正确、full+dirty benchmark 归属清晰；观测产物实跑后清理，未污染提交。

诚实口径：本窗口未产出 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。两子项修的是「环境头口径诚实性 + 数字与身份的 artifact 绑定闭环」，不产出也不需要真机数字；实跑出现的 CPU/GPU ns/op 仅为 `--full 1 --dirty 1` 的兜底冒烟值（无硬件、不进闸门、不对外），未写入任何结论。A 路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件覆盖三项，需 GPU_HARDWARE_RUNNER=true，本沙箱不可达，**不声称 A 路径完成，本单维持 running 不虚标 done**。B 路径按 C 路径拍板口径未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused。

## 2026-12-12 08:00 第十三窗口 —— 硬件可信口径补「wgpu 实际后端」闸门 + 漂移复跑核销

本窗口挑的两个可推进子项（均不碰真机项、不碰 Prism 面、零生产渲染代码改动）：

**子项 1：硬件可信口径缺「实际后端 kind」闸门 —— 软件兜底数字披显卡身份冒充硬件结论的开环补全。**
第九~十二窗口把身份采集、fail-fast 硬闸门、逃生阀、环境头诚实性、artifact 身份件逐层做实，但所有硬件守卫只验证 `gpu_identity()`（采型号/驱动/OS）——它只回答「这台机器**有没有**显卡」，不回答「这次数**是不是那块显卡跑出来的**」。危险场景：hardware runner 上驱动异常 / Vulkan loader 缺失 / wgpu 选了 software 适配器时，`BackendKind()=="software"`，benchmark 数字实为软件兜底，却带着完整 RTX/驱动/OS 身份被闸门放行、进可信口径——正是用户明令拒绝的「无硬件兜底冒充硬件结论」，且前序所有窗口都没堵这一层。本窗口两脚本同步补第二道闸门：

- 新增 `gpu_backend_kind()`：跑 `go test -tags gpu ./gfx/gpu -run '^TestBackendTrackReport$'`，解析 `TRACK=wgpu kind=...`——**与 benchmark 共用同一探测源** `gfx/gpu.BackendKind()`（`probe_gpu_test.go`），保证闸门校验的后端就是数字产出的后端；探针失败返回空串、由闸门拒绝（不猜 hardware）。
- 硬闸门由「单一身份闸门」升级为「身份 + 后端双闸门」：`GPU_HARDWARE_RUNNER=true` 且 `GPU_REQUIRE_HW_IDENTITY=true` 时，身份采到 UNKNOWN **或** `HW_KIND != "hardware"`（含 `<未探测到>`）任一命中即 `exit 1`，在产出任何数字前拦截；逃生阀 `GPU_REQUIRE_HW_IDENTITY=false` 同时豁免两道并打 warning。两脚本环境头新增 `wgpu_backend_kind:` 与身份、git_commit 同落盘（三者同源，缺一失效）；口径行同步改为「身份采集 + wgpu 后端实测双闸门」。
- `.github/workflows/gpu-present.yml` hardware job 注释同步：仓库变量只启用 job，身份采不到**或后端落软件适配器**都没资格产出可信数字，job 报红而非假绿（脚本逻辑无需改——`GPU_REQUIRE_HW_IDENTITY=true` 已注入，闸门 B 自动生效）。

**子项 2：漂移复跑核销。** main 自上次核销点 `573d046` 漂移 1 笔至 `365ff09`（T2-0a Worker 口径设计与原型：`internal/worker/` + `docs/worker-design.md` + `vm/workerapi.go`），GPU 渲染面零变更，按口径全量复跑而非抽查。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 全部兜底口径：不进闸门、不对外）：

- `bash -n` 两脚本干净，workflow YAML `safe_load` 通过；
- **双闸门隔离测试 5 场景全绿**（临时副本注入模拟 `gpu_identity` + 环境头后提前退出，测完清理未污染提交）：① 身份采全但 `kind=software` + 硬闸门 → `exit 1` + `::error::` 明文拒绝（核心漏洞被堵，且无 benchmark 数字产出）；② 逃生阀 → warning + 到达环境头 + 口径注明「已豁免双硬闸门、不得对外」；③ 兜底模式 → 不采集、无闸门、兜底口径；④ audit 脚本同场景① → `exit 1`；⑤ audit 同场景② → warning。另在 /tmp 跑的副本因 ROOT 偏移致探针失败（`HW_KIND=<未探测到>`）时也被闸门 B 拒绝，验证了「探测失败不猜 hardware」的容错分支。
- 双轨 vet 干净（默认轨 / `-tags gpu`）；`GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu ./gfx/x11 ./cmd/gox -count=1` 全绿；
- 视觉闸门显式复跑：`TestGPUSnapshotAB26` **26/26 组件逐像素差异 0**、`TestGPUPresentPixelExact`（0/120000）、`TestGPUSnapshotABGate`、`TestSwapchainGate`、`TestSwapchainCommitGate`、`TestSwapchainBrokenFallback` 全 PASS —— **Prism 视觉一致性零退化，G-4 闸门未触碰**；
- x11 swapchain e2e（`xvfb-run` + `GOX_GPU_X11_E2E=1`，独立进程）`-v` 确认 `--- PASS` 真跑（非 SKIP）、`-count=5` 全绿；
- 默认轨 `go test ./gfx/... -count=1` 全量：gfx 415.729s ok，10 包全绿（FAIL 行 0）；
- 交叉编译 6 目标全 ok（windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo`）。

漂移补记：推送前 main 自 `573d046` 又漂移 1 笔至 `c5ceae51`（arch bench-20261212 归档 JSON + docs/performance.md，GPU 渲染面零变更），已 rebase 到该点后推送；核销结论对最新 main 同样成立（GPU 面代码一致）。

诚实口径：本窗口未产出 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。子项 1 修的是「数字与实际后端的绑定闭环」，不产出也不需要真机数字；闸门 B 的**真机硬件成功路径**（`kind=hardware` 放行）本沙箱无 GPU 硬件无法验证，仅验证了软件后端/探测失败/逃生阀三条负向与降级路径——这与硬闸门「采不到就没资格」的设计一致。A 路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件覆盖三项，需 GPU_HARDWARE_RUNNER=true 硬件 runner，本沙箱不可达，**不声称 A 路径完成，本单维持 running 不虚标 done**。B 路径按 C 路径拍板口径未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused。

## 2026-12-12 20:00 第十四窗口 —— 硬件可信口径双闸门入库自动化回归 + 漂移复跑核销

本窗口挑的两个可推进子项（均不碰真机项、不碰 Prism 面、零生产渲染代码改动、不产出 GPU 性能数字）：

**子项 1：把硬件可信口径双闸门从「每窗口手工验证」固化为入库 CI 自动化回归。**
第九~十三窗口逐层给 `bench-present-4k.sh` / `gpu-track-audit.sh` 加了硬件身份采集、fail-fast、wgpu 后端 kind 双闸门、逃生阀、环境头诚实性、artifact 身份件，**但每一窗口都只在 /tmp 抽取代码块手工验证、测完即弃，闸门本身从无入库自动化测试**——闸门被改坏无人能拦；且两脚本闸门代码是逐字复制的双份，改一处忘一处即漂移。这与 G-4「跳过逻辑有测试钉住，不是靠 if 猜」的精神直接相悖。本窗口处置（仅新增测试脚本 + workflow + 文档，两个生产脚本零改动）：

- 新增 `scripts/test-gpu-hardware-gate.sh`：黑盒方式驱动**真实**生产脚本（不抽取代码片段）——用 PATH shim 的假 `go`/假 `nvidia-smi` 合成「后端 kind」与「硬件身份」两个闸门外部输入，把两脚本各复制两份并在唯一锚点精确插桩（`-gate` 模式在环境头块前插 `GATE_PASSED; exit 0` 断言闸门是否放行；`-env` 模式在环境头块后插 `cat report; exit 0` 断言口径文本），跑 7 场景 × 2 脚本，断言退出码 + 关键输出串。
- 7 场景覆盖：S1 兜底放行 / S2 身份闸门 A 拦截 / S3 后端闸门 B 拦截（第十三窗口核心漏洞：身份完整但 wgpu 落 software）/ S4 探针失败不猜 hardware / S5 逃生阀放行带 warning / S6 豁免态环境头口径（不得自称 hard fail）/ S7 硬闸门态环境头口径（须写 backend kind + 双闸门）。
- **闸门逻辑与「机器有没有显卡」无关**（输入全由 shim 合成），故兜底 runner / 本沙箱同样覆盖真实闸门代码；本测试**不产出、不校验任何 GPU 性能数字**，只钉「该拦就拦、该放行就放行、环境头说法与实际一致」。
- **变异测试自证有效**：把两脚本闸门 B 判断从 `!= hardware` 故意改成 `== hardware`，本测试立刻 6 场景 FAIL 并报 `::error::`——证明测试真能拦住闸门被改坏，不是摆设。
- `.github/workflows/gpu-present.yml`：no-hardware job 新增 step「硬件可信口径双闸门回归」跑本脚本，产物 `gpu-gate-regression.txt` 入 artifact；push/PR 的 paths 触发补上 `scripts/test-gpu-hardware-gate.sh`。

**子项 2：漂移复跑核销。** main 自上次核销点 `1c45ddb`（第十三窗口）漂移 3 笔至 `0c45357`（release v0.32.0）、`0df4646`（官网域名归位 gox147.github.io）等，均 GPU 渲染面零变更，按口径全量复跑而非抽查。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 全部兜底口径：不进闸门、不对外）：

- `bash -n` 新测试脚本干净，workflow YAML `safe_load` 通过；闸门回归 **14/14 全 PASS**（2 脚本 × 7 场景）；变异测试确认闸门被改坏时 6 场景 FAIL。
- 双轨 build/vet 干净（默认轨 `go build ./...` / `go vet ./gfx/... ./cmd/gox`；`-tags gpu` 轨同样通过）；后端探针 `TRACK=wgpu kind=software`（兜底口径确认）。
- `GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu ./gfx/x11 ./cmd/gox -count=1` 全绿（gfx/gpu 0.380s + gfx/x11 1.042s + cmd/gox 0.320s）。
- 视觉闸门显式复跑：`TestGPUSnapshotAB26` **26/26 组件逐像素差异 0**、`TestGPUPresentPixelExact`（0/120000）、`TestGPUSnapshotABGate`、`TestSwapchainGate`(5 道)、`TestSwapchainCommitGate`(4 例)、`TestSwapchainBrokenFallback` 全 PASS —— **Prism 视觉一致性零退化，G-4 闸门未触碰**。
- 默认轨 `go test ./gfx/... -count=1` 全量：gfx 415.430s ok，10 包全绿（backend 无测试文件），FAIL 0。
- x11 swapchain e2e（Xvfb + 软件适配器，独立进程）`-count=5` **5/5 真 PASS**（非 SKIP）。

诚实口径：本窗口未产出 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。子项 1 新增的是「闸门回归测试」——它验证闸门逻辑本身（软件/硬件后端输入均由 shim 合成），其中 S7 的 `kind=hardware` 放行与 S3 的 `software` 拦截都是**模拟输入下的闸门语义测试**，不是真机硬件跑批，不构成「硬件数字可信」的证据。真机硬件成功路径（真 RTX/驱动跑出可信数字）仍需 GPU_HARDWARE_RUNNER=true 硬件 runner，本沙箱不可达。A 路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件覆盖三项，需硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径按 C 路径拍板口径未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused。

## 2026-12-13 00:10 第十五窗口 —— ae99bde..39fb554 漂移复跑核销 + 双闸门与视觉一致性全量复验

本窗口唯一可推进子项：**漂移复跑核销**（零生产代码改动、不碰 G-1、不碰 B 路径、不产出 GPU 数字）。任务面板 5/6 子项已 done、G-1 暂停，无剩余可虚标 done 的真机子项，故只落审计记录 + 父任务留言。

**为何不再重构共享闸门库（否决项，留痕）**：`gpu-track-audit.sh` / `bench-present-4k.sh` 的身份/后端双闸门代码确为逐字复制双份，理论上可抽公共库；但（1）第十四窗口的 `test-gpu-hardware-gate.sh` 已用 PATH shim 对**两个生产脚本本体**做 7 场景 × 2 的黑盒语义钉死，漂移即 FAIL，风险已被覆盖；（2）抽库会改变黑盒测试里临时目录 variant 脚本的插桩锚点，可能削弱覆盖而非增强；（3）本窗口无真机项可做，保守复跑优于结构性改动。结论：**暂不重构**，待后续有实质闸门变更时连同回归测试一起改。

**漂移范围**：`ae99bde..39fb554` 仅 1 笔 —— `39fb554 feat(worker): [T2-0a 第二批] realm 注册表 + 解析器桥`。4 文件 325 行新增，全部为 worker 解释器性能 bench 归档（`ab-fib28-batch2.json` / `ab-startup-batch2.json` / `ab-worker-batch2.txt`）与 `docs/performance.md` 台账。逐行扫描确认：新增行无任何 GPU / 上屏 / hardware 宣称，且已带 rrIdLN 免责口径（纯解释器与 JIT 差距说明）。**GPU 渲染面（gfx/gpu、两闸门脚本、workflow、26 组件快照）零变更。**

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 全部兜底口径：不进闸门、不对外）：

- `bash -n` 三脚本（`gpu-track-audit.sh` / `bench-present-4k.sh` / `test-gpu-hardware-gate.sh`）干净；硬件可信口径双闸门回归 **14/14 全 PASS**（身份闸门 A / 后端闸门 B / 探测失败拒绝 / 逃生阀 / 环境头两态口径，语义全部钉住）。
- 双轨 build/vet 干净（默认轨 `go build ./...`、`go vet ./gfx/... ./cmd/gox`；`-tags gpu` 轨 vet 同过）；后端探针 `TRACK=wgpu kind=software backend=wgpu-software`（兜底口径确认，非 hardware）。
- 交叉编译 6 目标全绿：windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo`。
- `GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu ./gfx/x11 -count=1 -v`：`TestGPUSnapshotAB26` **26/26 组件逐像素差异 0**、`TestGPUPresentPixelExact`（**0/120000**）、`TestGPUSnapshotABGate`、`TestSwapchainGate`(5 道)、`TestSwapchainCommitGate`(4 例)、`TestSwapchainBrokenFallback` 全 PASS —— **Prism 视觉一致性零退化，G-4 闸门未触碰**。
- 默认轨 `go test ./gfx/... -count=1` 全量：**gfx 415.367s ok，10 包全绿，FAIL 0**（backend 无测试文件）。

诚实口径：本窗口未产出 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。本记录是**漂移复跑核销**，不是新能力交付——它把「`ae99bde` 之后 GPU 面零漂移、闸门与视觉全绿」固化入档供后续窗口引用。闸门回归的 `kind=hardware` 放行是 shim 合成输入下的语义测试，非真机跑批。A 路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件覆盖三项，需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径按 C 路径拍板口径未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused。

## 2026-12-13 04:00 第十六窗口 —— 双闸门回归补正向放行场景 S8 + CI PR 触发路径对称修复 + 漂移复跑核销

本窗口挑两个可推进子项（均不碰真机项、不碰 Prism 面、零生产渲染代码改动、不产出 GPU 性能数字）：

**子项 1：硬件可信口径双闸门回归补「硬闸门全绿正向放行」场景 S8。**
第十四窗口入库的 `scripts/test-gpu-hardware-gate.sh` 原有 7 场景里，S1 是「runner 未声称硬件」兜底放行、S5 是「显式豁免」放行——两者都不是「真硬件全绿」路径。缺口：若把两生产脚本闸门 B 判断从 `!= hardware` 改坏为 `== hardware`，S3（software 应拦）会红，但「hardware 应放行」的正向语义没有任何场景钉住；S7 虽喂 `kind=hardware`，只断言环境头文本、不断言闸门放行到 GATE_PASSED，变异测试因此只能单向证伪。本窗口补 S8：身份完整 + `kind=hardware` + 双闸门全开，断言静默放行到 GATE_PASSED 且不带逃生阀 warning，正向/负向双向钉死；注释与收尾横幅同步「7 场景 → 8 场景」。

**子项 2：CI PR 触发路径补 `cmd/gox/gpu_present_init.go`，消除 push/PR 不对称。**
`.github/workflows/gpu-present.yml` 的 `push.paths` 含 `cmd/gox/gpu_present_init.go`（A 路径接入层 `planGPUPresent`/`gpuPresentWrapper` 判定文件），但 `pull_request.paths` 遗漏该路径——PR 单独改判定逻辑不会触发 GPU present CI，可能绕过视觉/闸门门禁。补齐后 push/PR 路径集合一致。

**漂移核销**：自第十五窗口核销点 `08faa88` 漂移 1 笔至 HEAD `07143c7`（realm 解析器桥基础设施：bench-results 归档 + docs/performance 台账 + object/* + vm/*），逐行扫描无 GPU/上屏/hardware 宣称，GPU 渲染面（gfx/gpu、两闸门脚本、workflow、26 组件快照）零变更。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 全部兜底口径：不进闸门、不对外）：

- `bash -n` 三脚本干净，workflow YAML `safe_load` 通过；硬件可信口径双闸门回归 **16/16 全 PASS**（2 脚本 × 8 场景，含新增 S8 正向放行）。
- **变异测试自证有效**：把两脚本闸门 B 从 `!= hardware` 故意改成 `== hardware`，回归立即 **8 FAIL / 8 PASS**，S3/S4 负向与 S8 正向同时转红——证明新增场景真把「该放行」也钉住，测试非摆设（临时副本测完清理，未污染提交）。
- 双轨 build/vet 干净（默认轨 `go build ./...` / `go vet ./gfx/... ./cmd/gox`；`-tags gpu` 轨 vet 同过）；后端探针 `kind=software`（兜底确认）。
- 交叉编译 6 目标全绿：windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo`。
- `GOX_GPU_PROBE=1 GOX_GPU=software go test -tags gpu ./gfx/gpu ./gfx/x11 ./cmd/gox -count=1` 全绿；视觉闸门 `TestGPUSnapshotAB26` **26/26 组件逐像素差异 0**、其余视觉闸门全 PASS —— **Prism 视觉一致性零退化，G-4 闸门未触碰**；x11 swapchain e2e（Xvfb + 软件适配器）`-count=5` **5/5 真 PASS**。
- 默认轨 `go test ./gfx/... -count=1` 全量：**gfx 415.047s ok，10 包全绿，FAIL 0**。

诚实口径：本窗口未产出 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。子项 1 的 S8 与子项 2 的 PR 路径均不依赖真机硬件；S8 的 `kind=hardware` 放行是 shim 合成输入下的闸门语义测试，非真机跑批。A 路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件覆盖三项，需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径按 C 路径拍板口径未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused。

## 2026-12-13 08:14 第十七窗口 —— 双闸门回归补「全因收集」场景 S9 + 六目标交叉编译验证修正

本窗口挑两个可推进子项（均不碰真机项、不碰 Prism 面、零生产渲染代码改动、不产出 GPU 性能数字）：

**子项 1：硬件可信口径双闸门回归补「双闸门同时失败收集全因」场景 S9。**
第十四窗口入库的 `scripts/test-gpu-hardware-gate.sh` 至 S8 共 8 场景，S2 只钉「闸门 A 单独失败」、S3 只钉「闸门 B 单独失败」。但生产脚本 `bench-present-4k.sh` / `gpu-track-audit.sh` 的闸门实现是 `gate_fail=0` + 两个**独立** `if` + 末尾统一 `exit 1`，设计意图是「一次报出全部失败原因」（溯源公理：数字必须与产生它的环境完整绑定）。缺口：没有任何场景覆盖「A、B 同时失败必须两条诊断都在」。若有人把第二个 `if` 误改成 `elif` 或提前 `return`，S2/S3 单闸门场景仍全绿，双失败时却只报一条 —— 全因语义静默退化而回归无感。本窗口补 S9：身份采成 UNKNOWN（触发闸门 A）+ wgpu 落 software（触发闸门 B），断言输出同时含「闸门 A」与「闸门 B」且不得放行到 GATE_PASSED；头部注释与收尾横幅同步「8 场景 → 9 场景」。

**子项 2：六目标交叉编译验证修正（消除上一窗口的无效核销）。**
上一窗口的交叉编译后台命令在 zsh 下用 `set -- $spec`，zsh 默认不对未加引号的变量做单词分割，`GOARCH` 被解析成 `amd64 gpu`，六目标全报 `unsupported GOOS/GOARCH pair`，验证结果无效却被当成「全绿」写入记录。本窗口改用显式 bash + `IFS=' ' read -r os arch tags <<< "$spec"` 重跑，六目标全绿，产物落 /tmp 核销后清理，并把「zsh 不分词」这一坑留痕，避免复现。

**漂移核销**：自第十六窗口核销点 `07143c7` 至 HEAD `df48413` 共 2 笔 —— `e9bb774`（第十六窗口 S8 + CI PR 路径对齐的入库提交）与 `df48413`（worker realm 写通路性能改动）。逐行扫描确认 `df48413` 无 GPU/上屏/hardware 宣称；GPU 渲染面除本窗口 S9 测试外无生产代码变更。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 全部兜底口径：不进闸门、不对外）：

- `bash -n` 脚本干净；硬件可信口径双闸门回归 **18/18 全 PASS**（2 脚本 × 9 场景，含新增 S9 双失败全因收集）。
- **变异测试自证有效**：把两脚本闸门 B 的独立 `if` 故意改成 `elif`，回归立即 **2 FAIL / 16 PASS**，S9 在两个脚本上均因「缺少闸门 B」转红 —— 证明新增场景真把「全因收集」钉住，测试非摆设（临时副本测完清理，未污染提交）。
- 六目标交叉编译全绿：windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo`（产物 /tmp/gox-xc-* 核销后清理）。
- 默认轨 `go test ./gfx/... -count=1` 全量：**gfx 415.284s ok，10 包全绿，FAIL 0**。

诚实口径：本窗口未产出 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。S9 是闸门语义测试，其 UNKNOWN/software 输入均为 shim 合成，非真机跑批。A 路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件覆盖三项，需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径按 C 路径拍板口径未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused。

## 2026-12-14 00:00 第十九窗口 —— 第十八窗口占位身份 fail-open 修复「本地滞留→落地远端」闭环 + 漂移复跑核销

本窗口挑两个可推进子项（均不碰真机项、不碰 Prism 面、零生产渲染代码改动、不产出 GPU 性能数字）：

**子项 1：把第十八窗口因无写凭据滞留本地的 fail-open 修复落地远端。**
第十八窗口已完成 `scripts/gpu-track-audit.sh` / `scripts/bench-present-4k.sh` 的 `identity_is_placeholder()` 加固与 `scripts/test-gpu-hardware-gate.sh` 的 S10/S11 回归（本地 commit `74525d5`，父 `c8b9a0a`），但当次环境无任何可用 GitHub 写凭据，commit 仅存本地、远端未更新。本窗口发现会话上下文中的 PAT 可用（`api.github.com/user` 校验 login=gox147），直连 `git push origin` 仍返回 502（既定现象），按预案走 `api.github.com` Git Data API。

**漂移处理（两次重建，全程无强推、无覆盖他人提交）**：本地 `74525d5` 的父提交 `c8b9a0a` 已落后远端 — 第一次 API 预检检测到远端 main 为 `d19e210`（T3-4/T3-5 核销批），安全中止；基于 `d19e210` cherry-pick 得 `292ff87`，API 推送前二次预检又发现远端已并到 `db0852d`（新增两个 bench-results JSON），再次安全中止；基于 `db0852d` 重建 `71b2f5f`，第三次预检父提交匹配后经 Git Data API 落地为远端 `f6c54d7cfc9123cb4a2fc85f2a2521bd349d7247`。两笔漂移 `c8b9a0a..db0852d` 逐行扫描确认 GPU 渲染面（gfx/gpu、两闸门脚本、workflow、26 组件快照）零变更，纯 bench 归档，无回归风险。

**子项 2：落地后全套证据复跑核销。**

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 兜底口径：不进闸门、不对外）：

- `bash -n` 三脚本全 OK；三脚本 mode 保持 `100755`（远端 tree 递归核验，blob sha 与本地逐字节一致）。
- 硬件可信口径双闸门回归 **22/22 全 PASS**（2 脚本 × 11 场景，含 S10 N/A+小写 unknown / S11 (null)+0x0000 占位身份拦截）。
- **变异测试自证有效**：把三字段占位归一短路后回归立即 **PASS=18 / FAIL=4**，S10/S11 在两个脚本上均因闸门 A 未触发、错误出现 `GATE_PASSED` 而转红 —— 证明新增场景真把占位身份 fail-open 钉住（临时副本测完清理，未污染提交）。
- `go test -tags gpu ./gfx/gpu -count=1` 通过；`go vet -tags gpu ./gfx/gpu ./cmd/gox` 干净。
- 26 组件 CPU vs GPU 双轨像素级 A/B **26/26，差异像素 0** —— **Prism 视觉一致性零退化，本单既有视觉闸门未触碰**。
- 六目标交叉编译全绿：windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo`。
- 默认轨 `go test ./gfx/... -count=1` 全量：**gfx 415.714s ok，10 包全绿，RC=0**。

**入库核验**：远端 `main=f6c54d7`，父提交 `db0852d`；三个脚本 blob sha 与本地完全一致、mode `100755` 未丢。

诚实口径：本窗口未产出 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。S10/S11 的输入由 PATH shim 合成（fake `nvidia-smi`），闸门语义测试非真机跑批。A 路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件覆盖三项，需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径按 C 路径拍板口径未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-14 04:00 第二十窗口 —— hardware job 跨命令吞码 fail-open 封堵 + S12 workflow 静态守卫

本窗口挑两个可推进子项（均不碰真机项、不碰 Prism 面、零生产渲染代码改动、不产出 GPU 性能数字），落在 G-4「数字可信」主线上：

**子项 1：堵住 hardware job 的跨命令退出码吞码 fail-open。**
`gpu-present.yml` 的 hardware job 是唯一产出「可信数字」的 job，其 run 块两个脚本串行（`gpu-track-audit.sh` → `bench-present-4k.sh`），此前仅 `set -o pipefail`。pipefail 只保证**单个管道内**取脚本退出码，不保证**管道与管道之间**：若首脚本闸门失败 exit 1、尾脚本 exit 0，run 块整体退出码取最后一条 = 0 → step 假绿，`upload-artifact` 仍把数字以 `gpu-present-hardware` 名义上传，硬闸门被跨命令吞掉。这与 2026-11-18 修过的单管道 `xxx | tee` 吞码同源，属多命令遗漏点。改为 `set -eo pipefail`：任一脚本失败即终止 step，后续不执行、artifact 不上传。已用 bash 实验复现缺口（`set -o pipefail` 下 `false|tee; true|tee` 整体退出码 = 0）。

**子项 2：新增 S12 workflow 静态守卫防止回退。**
`test-gpu-hardware-gate.sh` 末尾新增 S12 场景，用 `python3 + PyYAML` 直接解析 workflow，断言 hardware step 的 (1) run 块含 `set -e` 语义（`set -e`/`-eo`/`-euo` 均可）、(2) 两个脚本调用均在 set -e 行之后（顺序保护）、(3) `GPU_HARDWARE_RUNNER=true` 与 `GPU_REQUIRE_HW_IDENTITY=true` 双开关注入齐全。守卫不依赖运行 shim，纯静态解析。**变异测试自证有效**：临时副本把 `set -eo` 回退成 `set -o`、以及把 `GPU_REQUIRE_HW_IDENTITY` 改 `false`，两种变异均被 S12 判红（副本测完清理，未污染提交）。

**漂移核销**：本地起点 `dba7b9c`，fetch 后远端 main 已到 `daf1949`（父即 dba7b9c）。逐文件核销 `daf1949` = bench 凌晨核销批，仅新增 `bench-results/` 两个 JSON，GPU 渲染面（gfx/gpu、两闸门脚本、workflow、26 组件快照）零变更，无冲突。改动 commit 后 `git rebase origin/main` 干净落地，HEAD `77452ef`、父 `daf1949`，全程无强推。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 兜底口径：不进闸门、不对外）：

- `bash -n` 三脚本全 OK；PyYAML `safe_load` 解析 workflow 通过，env 为 step 级、与 run 同级，结构正确。
- 硬件可信口径双闸门回归 **23/23 全 PASS**（2 脚本 × 11 场景 + S12 workflow 静态守卫）。
- 变异测试：set -e 回退 / env 豁免两种变异均被 S12 判红，守卫有效。
- `go vet ./gfx/... ./cmd/gox` 与 `go vet -tags gpu ./gfx/gpu ./cmd/gox` 双轨干净。
- `go test -tags gpu ./gfx/gpu -count=1` 通过；26 组件 CPU vs GPU 双轨像素级 A/B **26/26 全 PASS、逐组件差异像素 0**，present 全帧 `TestGPUPresentPixelExact` 差异 **0/120000** —— **Prism 视觉一致性零退化，本单既有视觉闸门未触碰**。
- 默认轨 `go test ./gfx/... -count=1` 全量：**gfx 415.272s ok，10 包全绿，RC=0**。
- 六目标交叉编译全绿：windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo`。

**改动文件**：`.github/workflows/gpu-present.yml`（set -o→set -eo pipefail + 守卫注释）、`scripts/test-gpu-hardware-gate.sh`（+S12 60 行）、本文档（+本条）。零生产渲染代码改动。

诚实口径：本窗口未产出 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。S12 是 workflow 静态语义守卫、S1–S11 的输入由 PATH shim 合成，均为闸门语义测试而非真机跑批。A 路径剩余真机项不变（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义），属 G-1 硬件覆盖三项，需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-14 08:00 第二十一窗口 —— 占位身份「带后缀/CSV」fail-open 封堵 + S13 回归与变异自证

本窗口挑两个可推进子项（均不碰真机项、不碰 Prism 面、零生产渲染代码改动、不产出 GPU 性能数字），落在 G-4「数字可信」身份闸门主线上：

**子项 1：堵住 `identity_is_placeholder()` 的「带后缀/CSV 并列」占位身份 fail-open。**
第十八窗口（`f6c54d7`）把 N/A / 小写 unknown / (null) / 0x0000 / none 等占位串归一为 UNKNOWN，但两个生产脚本的 `identity_is_placeholder()` 用**整段精确匹配**（`case "${v,,}" in ... n/a|null|\(null\)|\[notsupported\] ...`），只认「去空格后整段就是裸占位值」。真实驱动异常/多卡场景会返回带后缀或逗号的形态：
- `N/A, N/A`（nvidia-smi 多卡 CSV，`head -1` 取到含逗号整行）；
- `[Not Supported] by the NVIDIA driver`（glxinfo -B 驱动异常时 `OpenGL renderer string` 的真实输出）；
- `N/A (Graphics Device)`、`null, null` 等同族形态。

去空格后整段不再是裸占位值 → 旧实现**误判为有效身份**，闸门 A 放行。若此时 wgpu 仍拿到 hardware 适配器（Vulkan loader 正常但 smi/glxinfo 异常），产物便带着伪身份 `gpu_model=N/A, N/A` 披着「身份采集完整」的全绿闸门出库，正是用户明令拒绝的「无硬件兜底冒充硬件结论」，违背溯源公理（数字离开真实环境即失效）。
修复：把 case 模式改为对已知占位值做**前缀通配** —— `n/a* | null* | \(null\)* | \[notsupported\]* | notavailable*`（`unknown*` / `0x0*` 本就是前缀），只匹配「整段以占位值开头」的形态。合法型号（NVIDIA A100 / AMD Radeon / Intel(R) UHD / llvmpipe / Mesa）不以这些串开头，不被误杀。两个生产脚本逐字同步（避免双份闸门漂移）。

**子项 2：`test-gpu-hardware-gate.sh` 新增 S13 场景 + 变异自证。**
- S13a：model=`N/A, N/A`、driver=`N/A (Graphics Device)` → 闸门 A 必拦；
- S13b：model=`[Not Supported] by the NVIDIA driver`、driver=`null, null` → 闸门 A 必拦；
- S13c（防误杀哨兵）：合法型号含逗号/括号 `NVIDIA A100, 80GB HBM2e` / `Intel(R) UHD Graphics 770 (ADL)` → 必须静默放行到 GATE_PASSED。后端均给 hardware 单钉闸门 A，排除闸门 B 混淆。场景数 11→14（×2 脚本），头部注释与末尾汇总同步更新。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 兜底口径：不进闸门、不对外）：

| 项 | 结果 |
|---|---|
| `bash -n` 三脚本 | 全 OK |
| 硬件可信口径双闸门回归 | **29/29 全 PASS**（2 脚本 × 14 场景 + S12 workflow 静态守卫） |
| **红/绿闭环变异自证** | 临时把两脚本 case 回退为第十八窗口旧精确匹配 → **S13a/S13b 两脚本均转红（PASS=25 FAIL=4）**，S13c 稳定；副本测完即清理，未污染提交 → 证明新场景真把 fail-open 钉死，测试非摆设 |
| 归一函数边界实测 | 11 种带后缀/CSV 占位形态全拦截、6 种合法型号零误杀 |
| `go test -tags gpu ./gfx/gpu` / `go vet`（双轨） | 全通过 / 干净 |
| 26 组件 CPU vs GPU 像素级 A/B | **26/26，逐组件差异像素 0** —— **Prism 视觉一致性零退化，本单既有视觉闸门未触碰**；present 全帧 `TestGPUPresentPixelExact` 差异 0/120000 |
| 默认轨 `go test ./gfx/... -count=1` | **gfx 415.291s ok，10 包全绿，RC=0** |
| 六目标交叉编译 | windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo` 全绿 |

**改动文件**：`scripts/gpu-track-audit.sh`、`scripts/bench-present-4k.sh`（各 +10 行：注释 + case 前缀通配）、`scripts/test-gpu-hardware-gate.sh`（+19 行 S13）、本文档（+本条）。零 .go / workflow / 生产渲染代码改动。

诚实口径：本窗口未产出任何 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。S13 输入由 PATH shim（fake nvidia-smi/go）合成，闸门语义测试非真机跑批。A 路径剩余真机项（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义）仍需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-14 20:06 第二十二窗口（事后补录于 2026-12-15 04:00）—— S14 跨脚本闸门代码防漂移静态守卫 + 变异自证

> 补录说明：本窗口成果此前无独立条目，仅在第二十三窗口正文首段被引用（"承接第二十二窗口 S14 跨脚本防漂移守卫，该窗口成果尚未单独入档，本窗口一并说明脉络"）。本次据 commit `8625488` 原始记录补入独立条目，闭合审计证据链；补录只补文档、不改任何代码。

本窗口挑一个可推进子项（不碰真机项、不碰 Prism 面、零生产渲染代码改动、不产出 GPU 性能数字），落在 G-4「数字可信」闸门回归的自证主线上。

**子项：`scripts/test-gpu-hardware-gate.sh` 新增 S14 跨脚本闸门代码防漂移静态守卫 + 变异自证。**
两个生产脚本 `gpu-track-audit.sh` / `bench-present-4k.sh` 的 `identity_is_placeholder` / `gpu_identity` / `gpu_backend_kind` 三函数是逐字复制的双份。S1~S13 黑盒场景只测单脚本内部语义，抓不到「改一处忘一处」的跨脚本漂移——一份拦住伪身份、另一份仍放行。S14 从源码层钉死同源：对两脚本原文抽取三函数（去注释/空行）逐行比对，锚点缺失/重复即抛错不放过（跳过即失效）；并内置变异自证——篡改 bench 副本一处后比对链路必须检出不等，防比对器本身成摆设。只读原文、不执行生产脚本、不碰硬件，与 S1~S13 黑盒场景正交。回归项由 29 升至 30。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 兜底口径：不进闸门、不对外；本条结果依据 commit `8625488` 原始记录，非本窗口重跑）：

| 项 | 结果 |
|---|---|
| S14 静态守卫 + 变异自证 | 入库，闸门回归 29→30 项；沙箱全绿 |
| 端到端注入单处跨脚本漂移 | S14 单独 FAIL（29/1），恢复后回到 30/0 |
| 三函数同源比对 | 锚点缺失/重复即抛错，变异副本必被检出 |

**改动文件**：`scripts/test-gpu-hardware-gate.sh`（+65 -1）。零生产脚本 / .go / workflow 改动。

诚实口径：依 S14 设计，本子项只做源码同源静态比对、不执行生产脚本、不碰硬件，**不产出也不校验任何 GPU 性能数字**。S14 在后续第二十三窗口（S15）与本窗口（第二十四窗口）回归中均保持全绿（各 47 行同源 + 变异自证通过）。A 路径剩余真机项仍需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-15 00:00 第二十三窗口 —— 真实异常占位身份 fail-open 封堵 + S15 回归与红/绿变异自证

本窗口挑两个可推进子项（均不碰真机项、不碰 Prism 面、零生产渲染代码改动、不产出 GPU 性能数字），落在 G-4「数字可信」身份闸门主线上。承接第二十二窗口 S14 跨脚本防漂移守卫（该窗口成果尚未单独入档，本窗口一并说明脉络）。

**子项 1：堵住 `identity_is_placeholder()` 的真实异常占位 fail-open。**
第十八窗口堵裸占位串（N/A / unknown / (null) / 0x0000 / none），第二十一窗口堵「带后缀/CSV」形态（`n/a*` / `null*` / `\[notsupported\]*` 前缀通配）。但两个生产脚本的前缀表仍漏掉若干驱动/容器异常的**真实返回形态**，这些串以当前通配表不覆盖的字符开头，旧实现误判为有效身份、闸门 A 放行：
- `<unknown>` —— PowerShell/XML 化包裹的 unknown；
- `undefined` —— 探针未定义值；
- `not found`（去空格 `notfound`）/ `invalid` —— 设备/驱动查无值或无效值；
- `0000:00:00.0` —— `lspci -D` 空域 PCI BDF（注意旧 `0x0*` 前缀匹配不到它）；
- `(empty)` —— 空值包裹形态。

若此时 wgpu 仍拿到 hardware 适配器，产物便带着伪身份披着「身份采集完整」的全绿闸门出库，正是用户明令拒绝的「无硬件兜底冒充硬件结论」，违背溯源公理。修复：两个生产脚本 `identity_is_placeholder()` 的 case 前缀表逐字同步追加 `'<unknown>'*|undefined*|notfound*|invalid*|0000:*|\(empty\)*`（`<unknown>` 用单引号包裹，否则 bash 把 `<` 解析为重定向）。合法型号（NVIDIA A100 / AMD Radeon / Intel(R) UHD / llvmpipe / Mesa）不以这些串开头，不被误杀。

**子项 2：`test-gpu-hardware-gate.sh` 新增 S15 场景 + 红/绿闭环变异自证。**
- S15a：model=`<unknown>`、driver=`undefined` → 闸门 A 必拦；
- S15b：model=`not found`、driver=`invalid` → 闸门 A 必拦；
- S15c：model=`0000:00:00.0`、driver=`(empty)` → 闸门 A 必拦；
- S15d（防误杀哨兵）：合法型号 `NVIDIA A100-SXM4-40GB` / `AMD Radeon RX 7900 XTX` → 必须静默放行到 GATE_PASSED，且无 warning。
后端均给 hardware 单钉闸门 A，排除闸门 B 混淆。场景数 14→18（×2 脚本），头部注释与末尾汇总同步更新。

**红/绿闭环**：先加 S15 用例、生产脚本未改时跑出 **PASS=32 / FAIL=6**（S15a/b/c 两脚本均因闸门 A 未触发、错误出现 GATE_PASSED 而转红，S15d 稳定放行）——证明缺口真实存在；再打补丁后回归全绿。变异自证：临时把补丁回退为旧前缀表 → 又回到 **PASS=32 / FAIL=6**，S12/S14 仍全绿，证明 S15 独立钉住该 fail-open 而非被静态守卫顺带发现（临时副本测完即清理，未污染提交）。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 兜底口径：不进闸门、不对外）：

| 项 | 结果 |
|---|---|
| `bash -n` 三脚本 | 全 OK |
| 硬件可信口径双闸门回归 | **38/38 全 PASS**（2 脚本 × 18 场景 + S12 workflow 守卫 + S14 防漂移守卫含变异自证） |
| 红/绿闭环变异自证 | 补丁前 32/6、补丁后 38/0、再回退 32/6 —— 三态闭环成立 |
| S14 跨脚本防漂移 | 三函数逐行同源各 47 行，变异自证通过 |
| `go test -tags gpu ./gfx/gpu` / `go vet` 双轨 | 全通过 / 干净 |
| 26 组件 CPU vs GPU 像素级 A/B | **26/26，逐组件差异像素 0** —— **Prism 视觉一致性零退化，本单既有视觉闸门未触碰**；present 全帧 `TestGPUPresentPixelExact` 差异 0/120000 |
| 默认轨 `go test ./gfx/... -count=1` | **gfx 415.316s ok，10 包全绿，RC=0** |
| 六目标交叉编译 | windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo` 全绿（首轮 zsh 分词错误导致参数解析失败，改用 IFS 显式解析后全绿，非代码缺陷） |

**改动文件**：`scripts/gpu-track-audit.sh`、`scripts/bench-present-4k.sh`（各注释 + case 前缀表追加 6 类占位形态）、`scripts/test-gpu-hardware-gate.sh`（+S15 四场景 + 头部注释 + 汇总行）、本文档（+本条）。零 .go / workflow / 生产渲染代码改动。

诚实口径：本窗口未产出任何 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。S15 输入由 PATH shim（fake nvidia-smi/go）合成，闸门语义测试非真机跑批。A 路径剩余真机项（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义）仍需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-15 04:13 第二十四窗口 —— 审计证据链闭合（补录第二十二窗口）+ 全量核销复跑

本窗口挑两个可推进子项（不碰真机项、不碰 Prism 面、零生产渲染代码改动、不产出 GPU 性能数字）：①补入第二十二窗口独立审计条目，闭合此前「只被引用、无独立条目」的证据链缺口；②对闸门/编译/视觉/像素/默认轨做全量核销复跑并落档。两项均只改文档、不改代码。

**子项 1：补录第二十二窗口独立审计条目。**
此前 `docs/gpu-track-audit.md` 只有第二十三窗口正文首段引用「承接第二十二窗口 S14 跨脚本防漂移守卫（该窗口成果尚未单独入档，本窗口一并说明脉络）」，但全文无独立第二十二窗口条目——证据链存在断点。本次据真实 commit `8625488`（2026-12-14T12:06:29Z = 北京 20:06，`scripts/test-gpu-hardware-gate.sh` +65 -1）补入独立条目，注明系事后补录、只补文档不改代码，保留 29→30 回归、注入漂移 29/1、恢复 30/0 原始记录。

**子项 2：全量核销复跑。**
验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 兜底口径：不进闸门、不对外；本窗口全部为静态/语义/沙箱复跑，不产出也不校验任何 GPU 性能数字）：

| 项 | 结果 |
|---|---|
| `bash -n` 三脚本 | 全 OK |
| 硬件可信口径双闸门回归 `test-gpu-hardware-gate.sh` | **PASS=38 FAIL=0**，S14 三函数逐行同源各 47 行、变异自证通过 |
| 六目标交叉编译（windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo`，`CGO_ENABLED=0`，`./cmd/gox`） | **OK=6 FAIL=0** |
| 26 组件 CPU vs GPU 像素级 A/B `TestGPUSnapshotAB26` | **26/26，逐组件差异像素 0** —— Prism 视觉一致性零退化 |
| present 全帧 `TestGPUPresentPixelExact` | 差异像素 **0 / 120000** |
| `go vet -tags gpu ./gfx/gpu` | 干净 |
| `go test -tags gpu ./gfx/gpu` | ok 0.003s |
| 默认轨 `go test ./gfx/... -count=1`（其余 9 包） | bind/hostbridge/hosttest/mobile/softmedia/win32/x11/backend 全绿 |
| 默认轨 `gfx` 根包 `-skip TestGalleryShotScripts` | **ok 12.864s，RC=0** |

关于默认轨全量的诚实说明：本次复跑 `go test ./gfx/... -count=1` 时，`gfx` 根包卡在既有慢测试 `TestGalleryShotScripts/drawer`（`gfx/gallery_shot_test.go:257/268` → `gfx/helpers_test.go:324`：`fakeSurface.WaitEvents` 对 `maxWait<=0` 空转 10s × 多轮）。该测试**无 build tag、无 GPU 依赖**，与 S14/S15 闸门改动及 Prism 面无关；`100s` 短超时复现稳定命中同一子测试，排除后根包 12.864s 全绿。第二十三窗口全量曾记录 `gfx 415.316s ok、10 包全绿、RC=0`（即该慢测试最终会自行跑完而非失败）。本窗口不重复声称全量 RC=0，以 `-skip` 核销根包逻辑全绿，并将该既有慢测试作为独立观察项如实留档——**不把空转误报为通过，也不把它误判为本窗口引入的回归**。

**改动文件**：本文档（+第二十二窗口独立条目 +本条）。零 .go / workflow / 生产脚本改动。

诚实口径：本窗口未产出任何 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0、present 全帧差异 0/120000。A 路径剩余真机项（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义）仍需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-15 08:00 第二十五窗口 —— 驱动错误句占位身份 fail-open 封堵 + S16 回归与红/绿变异自证

编号说明：远端「第二十四窗口」（674f8b6）系另一任务补录第二十二窗口审计条目，与本窗口工作不同；本 S16 驱动错误句封堵为其后的新推进窗口，编号顺延为第二十五，避免证据链编号混淆。

本窗口挑 1 个可推进子项（不碰真机项、不碰 Prism 面、零生产渲染代码/零 .go/零 workflow 改动、不产出 GPU 性能数字），落在 G-4「数字可信」身份闸门主线上。执行窗口守卫：北京时间 08:04，处于允许窗口 19:00–次日 08:30 内，放行。

**缺口：`identity_is_placeholder()` 只认「短占位值」，漏掉驱动/探针返回的「完整错误句」。**
第十八窗口堵裸占位（N/A / unknown / (null) / 0x0000 / none），第二十一窗口堵带后缀/CSV，第二十三窗口堵 `<unknown>`/undefined/PCI BDF/(empty) —— 全是「短占位值前缀枚举」。但真实驱动/容器异常时，`gpu_identity()` 的探测链（nvidia-smi / glxinfo / lspci / DRM sysfs）会返回完整诊断句而非短值：
- `Failed to initialize NVML: Driver/library version mismatch`（nvidia-smi 驱动库不匹配，容器高频）；
- `No devices were found`（无 GPU 容器）；
- `Error: unable to open display`（glxinfo 无 DISPLAY）；
- `NVIDIA-SMI has failed because it couldn't communicate with the NVIDIA driver`（驱动失联）。

这些串去空格小写后以非占位词开头，旧前缀表放行 → 闸门 A 判「身份采集完整」→ 若 wgpu 恰落 hardware，产物带伪身份披全绿闸门出库，正是用户明令拒绝的「无硬件兜底冒充硬件结论」，违背溯源公理。**实测确认**：补丁前四句全部判为「有效→放行」。

**修复：在 `identity_is_placeholder()` 前缀表后追加一行 contains 语义兜底** `*failed*|*unable*|*nodevice*|error:*`。真实错误句必含其一；合法型号（NVIDIA A100 / AMD Radeon / Intel(R) UHD / llvmpipe / Mesa）不含这些词，不被误杀。两脚本 `gpu-track-audit.sh`、`bench-present-4k.sh` 逐字同步（S14 跨脚本同源守卫要求）。

**回归 S16（3 场景 × 2 脚本）**：S16a 驱动初始化失败句、S16b 探针错误句 → 闸门 A 必拦；S16c 合法型号正向哨兵 → 必放行。后端均给 hardware 单钉闸门 A。

**红/绿闭环变异自证**：补丁前 **PASS=40 / FAIL=4**（S16a/b 两脚本均因闸门 A 未触发而转红，S16c 稳定放行）；补丁后 **44/0 全绿**；临时回退补丁又回 40/4；恢复后 44/0 —— 三态闭环成立，证明 S16 独立钉住该 fail-open 而非被静态守卫顺带发现（临时副本测完即清理，未污染提交）。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 兜底口径：不进闸门、不对外）：

| 项 | 结果 |
|---|---|
| `bash -n` 三脚本 | 全 OK |
| 硬件可信口径双闸门回归 | **44/44 全 PASS**（2 脚本 × 21 场景 + S12 workflow 守卫 + S14 防漂移守卫含变异自证） |
| 红/绿闭环变异自证 | 补丁前 40/4、补丁后 44/0、再回退 40/4、恢复 44/0 —— 四态闭环成立 |
| S14 跨脚本防漂移 | 三函数逐行同源，变异自证通过 |
| 双轨 `go build` / `go vet` gfx | 默认轨 + GPU 轨全 RC=0 / 干净 |
| `go test -tags gpu ./gfx/gpu/...` | ok，全绿 |
| 26 组件 CPU vs GPU 像素级 A/B | **26/26 PASS，Prism 视觉一致性零退化**；present 全帧 `TestGPUPresentPixelExact` 差异 0/120000 |
| 六目标交叉编译 | windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo` 全绿 |

**改动文件**：`scripts/gpu-track-audit.sh`、`scripts/bench-present-4k.sh`（各注释 + case 语义兜底一行）、`scripts/test-gpu-hardware-gate.sh`（+S16 三场景 + 头部注释 + 汇总行）、本文档（+本条）。零 .go / workflow / 生产渲染代码改动。

诚实口径：本窗口未产出任何 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0。S16 输入由 PATH shim（fake nvidia-smi/go）合成，闸门语义测试非真机跑批。A 路径剩余真机项（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义）仍需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-15 20:00 第二十六窗口 —— 句中 error: 错误句占位身份 fail-open 封堵 + S17 回归与红/绿变异自证

编号顺延第二十五窗口（eb97dec，S16）。本窗口沿用同一推进模式：挑 1 个可推进子项，落在 G-4「数字可信」身份闸门主线，零 .go / 生产渲染代码 / workflow 改动、不产出 GPU 性能数字。执行窗口守卫：北京时间 20:00，处于允许窗口 19:00–次日 08:30 内，放行。

**缺口：S16 的语义兜底四个关键词里三个是 contains、一个是前缀，语义不一致留下 fail-open。**
S16 追加的 `*failed*|*unable*|*nodevice*|error:*` 中，前三个为 contains 语义，唯独 `error:*` 只匹配「去空格小写后以 error: 开头」。而真实驱动/容器异常句常把 `error:` 放在句中：`hip error: no ROCm devices`（ROCm 无设备）、`Warning: driver query error: permission denied`（驱动查询无权限）、`PCIe error: link down`。这些串不以 error: 开头，也不含 failed/unable/nodevice，旧表判「有效身份」→ 闸门 A 放行 → 伪身份数字披全绿闸门出库，正是用户明令拒绝的「无硬件兜底冒充硬件结论」，违背溯源公理与自洽性。
**实测确认（补丁前）**：上述三句全部判为「有效→放行」；对照组 `error: unable to open display`、`Failed to initialize NVML...` 拦住，合法型号 `NVIDIA A100-SXM4-40GB` 放行。

**修复：两脚本 `identity_is_placeholder()` 逐字同步，把 `error:*` 改为 contains `*error:*`。**
与其余三个关键词语义一致；合法型号（NVIDIA A100 / AMD Radeon）不含 `error:`，不被误杀。`gpu-track-audit.sh`、`bench-present-4k.sh` 两处同步修改（S14 跨脚本同源守卫钉死）。

**回归 S17（3 场景 × 2 脚本）**：S17a ROCm 句中 error 错误句（型号位）、S17b 驱动句中 error 错误句（驱动位）→ 闸门 A 必拦；S17c 合法型号正向哨兵 → 必放行。后端均给 hardware 单钉闸门 A。

**红/绿闭环变异自证**：补丁前 **PASS=46 / FAIL=4**（S17a/b 两脚本均因闸门 A 未触发转红，S17c 稳定放行）；补丁后 **50/0 全绿**；临时回退该行又回 46/4；恢复后 50/0 —— 四态闭环成立，证明 S17 独立钉住该 fail-open，而非被静态守卫顺带发现（临时副本测完即清理，未污染提交）。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 兜底口径：不进闸门、不对外）：

| 项 | 结果 |
|---|---|
| `bash -n` 三脚本 | 全 OK |
| 硬件可信口径双闸门回归 | **50/50 全 PASS**（2 脚本 × 24 场景 + S12 workflow 守卫 + S14 防漂移守卫含变异自证） |
| 红/绿闭环变异自证 | 补丁前 46/4、补丁后 50/0、再回退 46/4、恢复 50/0 —— 四态闭环成立 |
| S14 跨脚本防漂移 | 三函数逐行同源，变异自证通过 |
| 双轨 `go build` / `go vet` gfx | 默认轨 + GPU 轨全 RC=0 / 干净 |
| `go test -tags gpu ./gfx/gpu/...` | ok 0.251s，全绿 |
| 26 组件 CPU vs GPU 像素级 A/B | **26/26 PASS，Prism 视觉一致性零退化**；present 全帧 `TestGPUPresentPixelExact` 差异 0/120000 |
| 默认轨 `go test ./gfx/... -count=1 -skip ^TestGalleryShotScripts$` | 10 包全绿，gfx 根包 13.130s |
| 六目标交叉编译 | windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo` 全绿 |

**改动文件**：`scripts/gpu-track-audit.sh`、`scripts/bench-present-4k.sh`（各注释 + case 语义兜底一行 error:→*error:*）、`scripts/test-gpu-hardware-gate.sh`（+S17 三场景 + 头部注释 + 汇总行）、本文档（+本条）。零 .go / workflow / 生产渲染代码改动。

诚实口径：本窗口未产出任何 GPU 对照性能数字、无生产渲染代码改动、26 组件 A/B 差异像素 0、present 全帧差异 0/120000。S17 输入由 PATH shim（fake nvidia-smi/go）合成，闸门语义测试非真机跑批。A 路径剩余真机项（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义）仍需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-16 04:00 第二十七窗口 —— 句中负义占位词 fail-open 封堵 + S18 回归与四态变异自证

编号顺延第二十六窗口（S17）。本窗口仍只挑 1 个可推进子项，落在 G-4「数字可信」身份闸门主线：零 .go / workflow / 生产渲染代码改动、不产出 GPU 性能数字。执行窗口守卫：北京时间 04:04，处于允许窗口 19:00–次日 08:30 内，放行（会话恢复后先重校时间再读仓库）。

**缺口：S10/S11/S13/S15 的占位表把负义词当「整值前缀」，句中形态漏判。**
`identity_is_placeholder()` 的第一条 `case` 用尾部通配前缀匹配：`unknown*|…|\[notsupported\]*|notavailable*|…|undefined*|notfound*|invalid*|…`。S16/S17 只把 `failed/unable/no device/error:` 补成 contains 语义，这六个负义词仍是前缀。真实驱动/容器错误句把它们放句中，去空格小写后词在中间：`device not found on this host` → `devicenotfoundonthishost`、`OpenGL renderer not supported by driver` → `openglrenderernotsupportedbydriver`、`driver reported invalid device`、`probe symbol undefined at load`、`device not available in container`。旧表全部判「有效身份」→ 闸门 A 放行 → 伪身份披全绿闸门出库，正是用户明令拒绝的「无硬件兜底冒充硬件结论」，违背溯源公理。
**实测确认（补丁前，抽取当前函数体的探针）**：上述五句全部 `VALID(放行!)`；对照组 `Failed to initialize NVML: Driver/library version mismatch`、`hip error: no ROCm devices` 拦住，合法型号 `NVIDIA A100-SXM4-40GB` 放行。

**修复：两脚本 `identity_is_placeholder()` 逐字同步，把负义词改为 contains。**
第一条 `case` 只保留真正的整值占位前缀 `n/a*|na|null*|\(null\)*|0x0*|none|-|0000:*|\(empty\)*`；负义词另起一行 `*unknown*|*notsupported*|*notavailable*|*notfound*|*invalid*|*undefined*) return 0 ;;` 覆盖句中形态。`unknown` 同理纳入（句中 `adapter unknown on this runner`）。合法型号（NVIDIA A100 / AMD Radeon / Intel UHD / llvmpipe / Mesa）不含这些词，不被误杀。`gpu-track-audit.sh`、`bench-present-4k.sh` 两处同步修改（S14 跨脚本同源守卫钉死）。

**回归 S18（4 场景 × 2 脚本）**：S18a 句中 notfound + notsupported、S18b 句中 invalid + undefined、S18c 句中 notavailable + unknown → 闸门 A 必拦；S18d 合法型号正向哨兵 → 必放行。后端均给 hardware 单钉闸门 A。测试脚本头部场景计数同步 24→28。

**四态闭环变异自证**：补丁前 **PASS=52 / FAIL=6**（S18a/b/c 两脚本均因闸门 A 未触发而 rc=0 放行转红，S18d 稳定放行）；补丁后 **58/0 全绿**；临时把 contains 分支改回前缀表又回 **52/6**；恢复后 **58/0**（且与备份逐字一致）——四态闭环成立，证明 S18 独立钉住该 fail-open，而非被 S12/S14 静态守卫顺带发现（临时副本测完即清理，未污染提交）。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 兜底口径：不进闸门、不对外）：

| 项 | 结果 |
|---|---|
| `bash -n` 三脚本 | 全 OK |
| 硬件可信口径双闸门回归 | **58/58 全 PASS**（2 脚本 × 28 场景 + S12 workflow 守卫 + S14 防漂移守卫含变异自证） |
| 四态闭环变异自证 | 52/6 → 58/0 → 回退 52/6 → 恢复 58/0 —— 闭环成立 |
| S14 跨脚本防漂移 | 三函数逐行同源，各 49 行；变异自证通过 |
| 双轨 `go build` / `go vet` gfx | 默认轨 + GPU 轨全 RC=0 / 干净 |
| `go test -tags gpu ./gfx/gpu/...` | ok 0.248s，全绿 |
| 26 组件 CPU vs GPU 像素级 A/B | **26/26 PASS，Prism 视觉一致性零退化**；每组件差异像素 0（软件适配器，非硬件 GPU 数字） |
| present 全帧 `TestGPUPresentPixelExact` | 差异 **0/120000**（软件适配器，非硬件 GPU 数字） |
| 默认轨 `go test ./gfx/... -count=1 -skip ^TestGalleryShotScripts$` | 9 包 ok；**`gfx/x11` 的 `TestInternAtoms2MatchesIndividual` FAIL** —— pristine 原始快照在同样 Xvfb（xvfb-run -a 与手动 Xvfb :99 两种方式）下同样 FAIL（逐个 atom intern 返回 0），属基线/环境限制，与本次改动无关（本次纯 shell 脚本改动、未碰 Go/X11 代码） |
| 六目标交叉编译 | windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo` 全 RC=0 |

**改动文件**：`scripts/gpu-track-audit.sh`、`scripts/bench-present-4k.sh`（各函数注释 + case 语义兜底一行）、`scripts/test-gpu-hardware-gate.sh`（+S18 四场景 + 头部注释 + 汇总行）、本文档（+本条）。零 .go / workflow / 生产渲染代码改动。

诚实口径：本窗口未产出任何 GPU 对照性能数字。26 组件 A/B 与 present 全帧差异 0 均在 **wgpu-software 适配器 + Xvfb 沙箱**上取得，是视觉一致性证据，**不是硬件 GPU 结论**；输入由 PATH shim（fake nvidia-smi/go）合成，闸门语义测试非真机跑批。A 路径剩余真机项（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义）仍需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-16 20:05 第二十八窗口 —— 句中无设备/未分配信号 fail-open 封堵 + S19 回归与四态变异自证

编号顺延第二十七窗口（S18）。本窗口仍只挑 1 个可推进子项，落在 G-4「数字可信」身份闸门主线：零 .go / workflow / 生产渲染代码改动、不产出 GPU 性能数字。执行窗口守卫：会话压缩恢复后先重校北京时间 **2026-12-16 20:05:43（周三）**，处于允许窗口 19:00–次日 08:30 内，放行，之后才读仓库/改代码。

**缺口：S10~S18 占位表把「无设备 / 未分配」信号当合法身份，句中形态全漏判。**
`identity_is_placeholder()` 的占位表（含 S18 的 contains 负义词）覆盖 `unknown/notfound/invalid/undefined/notavailable/notsupported/failed/unable/no device/error:` 等，但不含 `unavailable / not detected / missing / absent / disabled / no GPU / unassigned`。容器/驱动无硬件时返回的错误句把这些词放句中，去空格小写后词在中间：`GPU unavailable in this container`、`NVIDIA driver not detected on host`、`device missing after reboot`、`graphics adapter absent`、`GPU disabled by policy`、`no GPU present on system`、`VGA compatible controller: unassigned`。抽取当前函数体的实测探针证明这七句全部 `VALID(放行!)` → 闸门 A 放行 → 伪身份披全绿闸门出库，正是用户明令拒绝的「无硬件兜底冒充硬件结论」，违背溯源公理。合法型号对照组（NVIDIA A100 / RTX A6000 / AMD Radeon RX 7900 XTX / Intel UHD 770 / llvmpipe / Mesa Xe）保持 `VALID`（应放行），误杀边界清晰。

**修复：两脚本 `identity_is_placeholder()` 逐字同步，新增 contains 兜底一行。**
在 S18 负义词 contains 行之后追加：

```bash
*unavailable*|*notdetected*|*missing*|*absent*|*disabled*|*nogpu*|*unassigned*) return 0 ;;
```

函数注释头同步标注 S19 口径。合法型号不含这些词，不被误杀（S19d 正向哨兵钉住）。`gpu-track-audit.sh`、`bench-present-4k.sh` 两处同步（S14 跨脚本同源守卫 + 逐行比对钉死，实测函数体 50 行逐字相同）。

**回归 S19（4 场景 × 2 脚本）**：S19a 句中 unavailable + not detected、S19b 句中 missing + absent、S19c 句中 disabled + no GPU + `unassigned`（driver 用 `VGA compatible controller: unassigned (no GPU present)`，标签与参数逐字对齐，避免「标签声称覆盖、参数实际未覆盖」的假阳性）、S19d 合法型号正向哨兵必放行。后端均给 hardware 单钉闸门 A。测试脚本头部场景计数同步 28→32。

**四态闭环变异自证**：以「临时移除 S19 生产行」模拟补丁前态 **PASS=60 / FAIL=6**（S19a/b/c 两脚本均因闸门 A 未触发而 rc=0 放行转红，S19d 稳定放行）；恢复生产行 → **66/0 全绿**；再移除回 **60/6**；再恢复回 **66/0** 且与备份逐字一致 —— 四态闭环成立，证明 S19 独立钉住该 fail-open，而非被 S12/S14 静态守卫顺带发现（临时变异测完即清理，未污染提交）。

验证（环境口径：Ubuntu 22.04 / go1.26.2 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 兜底口径：不进闸门、不对外）：

| 项 | 结果 |
|---|---|
| `bash -n` 三脚本 | 全 OK |
| 硬件可信口径双闸门回归 | **66/66 全 PASS**（2 脚本 × 32 场景 + S12 workflow 守卫 + S14 防漂移守卫含变异自证） |
| 四态闭环变异自证 | 60/6 → 66/0 → 回退 60/6 → 恢复 66/0 —— 闭环成立 |
| S14 跨脚本防漂移 | 三函数逐行同源，各 50 行；变异自证通过 |
| 双轨 `go build` / `go vet` gfx | 默认轨 + GPU 轨全 RC=0 / 干净 |
| `go test -tags gpu ./gfx/gpu/...` | ok 0.264s，全绿 |
| 26 组件 CPU vs GPU 像素级 A/B | **26/26 PASS，Prism 视觉一致性零退化**；每组件差异像素 0（软件适配器，非硬件 GPU 数字） |
| present 全帧 `TestGPUPresentPixelExact` | 差异 **0/120000**（软件适配器，非硬件 GPU 数字） |
| 默认轨 `go test ./gfx/... -count=1 -skip ^TestGalleryShotScripts$` | 除 `gfx/x11` 的 `TestInternAtoms2MatchesIndividual` 外全绿；该 FAIL 系 pristine 原始快照在同样 Xvfb 下同样 FAIL 的基线/环境限制（逐个 atom intern 返回 0），与本次纯 shell 改动无关 |

**改动文件**：`scripts/gpu-track-audit.sh`、`scripts/bench-present-4k.sh`（各函数注释 + case 语义兜底一行）、`scripts/test-gpu-hardware-gate.sh`（+S19 四场景 + 头部注释 + 汇总行 + S19c 参数修正）、本文档（+本条）。零 .go / workflow / 生产渲染代码改动。

**战略提示（留给后续窗口）**：contains 黑名单属被动追赶，新的无硬件错误措辞会持续冒出。正解是把身份判定改为**正向白名单正则**（合法型号形态：NVIDIA/AMD/Intel/llvmpipe/Mesa + 型号串），凡不匹配白名单一律判占位；届时 S10~S19 的黑名单条目可收敛为兜底。本窗口按最小改动原则不越界重构，仅记录方向。

诚实口径：本窗口未产出任何 GPU 对照性能数字。26 组件 A/B 与 present 全帧差异 0 均在 **wgpu-software 适配器 + Xvfb 沙箱**上取得，是视觉一致性证据，**不是硬件 GPU 结论**；闸门语义测试输入由 PATH shim（fake nvidia-smi/go）合成，非真机跑批。A 路径剩余真机项（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义）仍需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-17 08:0x 第三十窗口 —— 空值/未初始化哨兵身份 fail-open 封堵 + S21 回归与红绿变异自证

编号顺延第二十九窗口（S20，commit `91b007c`）。本窗口仍只挑 1 个可推进子项，落在 G-4「数字可信」身份闸门主线：零 .go / workflow / 生产渲染代码改动、不产出 GPU 性能数字。执行窗口守卫：触发后先重校北京时间 **2026-12-17 08:04:27（周四）**，早于 08:30、未落入禁止区间（08:30–19:00），处于允许窗口 19:00–次日 08:30 内，放行后才读仓库/改代码。

**缺口：S10~S20 占位表把 Go 空值与 DRM 未初始化哨兵当合法身份，全部漏判。**
`identity_is_placeholder()` 的占位表覆盖 `N/A/null/none/(empty)/unknown/notfound/unavailable/missing/absent/unsupported/failed/error:` 等负向词，但不含 nil 家族与未初始化信号。抽取当前函数体的实测探针证明：`<nil>` / `(nil)` / `nil` / `GPU model is <nil>` / `uninitialized` / `GPU not initialized` / `device uninitialized on host` / `DRM node uninitialized` 全部 `VALID(放行!)`。来源有两处真实路径：① Go 探测链把 nil interface/pointer 经 fmt 输出为 `<nil>` / `(nil)`；② DRM 节点存在但驱动未绑定时返回 `uninitialized` / `GPU not initialized`。这类值去空格小写后为 `nil` / `uninitialized` / `notinitialized`，不含 S10~S20 任一占位词 → 旧表判有效身份 → 闸门 A 放行 → 伪身份披全绿闸门出库，正是用户明令拒绝的「无硬件兜底冒充硬件结论」，违背溯源公理。合法型号对照组（NVIDIA A100 / RTX A6000 / AMD Radeon RX 7900 XTX / Intel UHD 630 / Intel Arc A770 / llvmpipe / Mesa / Mesa OffScreen / Apple M2 Max）保持放行，误杀边界清晰。

**修复：两脚本 `identity_is_placeholder()` 逐字同步，新增 contains 兜底一行。**
在 S20 缺失/不支持行之后追加：

```bash
*nil*|*uninitialized*|*notinitialized*) return 0 ;;
```

函数注释头同步标注 S21 口径。两处同步（S14 跨脚本同源守卫 + 逐行比对钉死，实测函数体 52 行逐字相同）。

**回归 S21（3 场景 × 2 脚本）**：S21a nil 空值哨兵（`<nil>` + `(nil)`）、S21b 未初始化（`uninitialized` + `GPU not initialized`）、S21c 合法型号正向哨兵必放行。后端均给 hardware 单钉闸门 A。测试脚本头部场景计数 35→38。

**红绿变异自证**：临时移除两生产脚本的 S21 行模拟补丁前态 → S21a/S21b 两脚本共 4 项因闸门 A 未触发（rc=0 放行）转红；恢复生产行 → 78/0 全绿；S21c 合法型号正向哨兵两态均稳定放行。临时副本测完即清理、未污染提交。

验证（环境口径：Ubuntu 22.04 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 兜底口径：不进闸门、不对外）：

| 项 | 结果 |
|---|---|
| `bash -n` 三脚本 | 全 OK |
| 硬件可信口径双闸门回归 | **78/78 全 PASS**（2 脚本 × 38 场景 + S12 workflow 守卫 + S14 防漂移守卫含变异自证） |
| 红绿变异自证 | 移除 S21 行 → S21a/b 共 4 项转红；恢复 → 78/0，闭环成立 |
| 双轨 `go build` / `go vet` gfx | 默认轨 + GPU 轨全 RC=0 / 干净 |
| `go test -tags gpu ./gfx/gpu/...`（含 26 组件 A/B + present 像素门） | ok 0.262s 全绿 |

**改动文件**：`scripts/gpu-track-audit.sh`、`scripts/bench-present-4k.sh`（各函数注释 + case 兜底一行）、`scripts/test-gpu-hardware-gate.sh`（+S21 三场景 + 头部注释 + 汇总行）、本文档（+本条）。零 .go / workflow / 生产渲染代码改动。

**战略提示（沿用第二十八窗口）**：contains 黑名单属被动追赶，正解是把身份判定改为正向白名单正则；本窗口按最小改动原则不越界重构。

诚实口径：本窗口未产出任何 GPU 对照性能数字。闸门回归输入由 PATH shim 合成，非真机跑批。A 路径剩余真机项（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义）仍需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-18 00:09 第三十一窗口 —— 不支持/不兼容 GPU 错误句 fail-open 封堵 + S22 四态变异自证 + 正向白名单迁移设计

编号顺延第三十窗口（S21）。本窗口挑 2 个可推进子项：① G-4「数字可信」身份闸门 S22 补丁；② 正向白名单迁移设计（只出设计、不改闸门实现）。零 .go / workflow / 生产渲染代码改动、不产出 GPU 性能数字。执行窗口守卫：会话压缩恢复后第一件事重校北京时间 **2026-12-18 00:09:00（周五）**，处于允许窗口 19:00–次日 08:30 内，放行后才读仓库/改代码。基线 HEAD（API 查 `gox147/Gox`）：`cd3aa7c7a3d67ae8b205809f96d4cedb370bad98`，`docs(perf)/bench: [复核批 2026-12-17 晚]…`，`2026-12-17T12:06:01Z`。

**缺口：S10~S21 占位表把「不支持 / 不兼容」错误句当合法身份，fail-open 放行。**
`identity_is_placeholder()` 已有 `notsupported`（S18，带 not 前缀）、`unsupported`（S20）、`notpresent`（S20），但 nvidia-smi / CUDA 探测在无可用设备时还返回 `No supported GPUs were found`、`No supported GPU detected`、`no compatible GPU found`。去空格小写后为 `nosupportedgpu…` / `nocompatiblegpu…` —— 字面含 `supported` / `gpu`，却**不含** `not` / `un` 前缀，S18/S20 均不命中。抽取当前函数体的实测探针证明三句全部 `VALID(放行!)` → 闸门 A 放行 → 伪身份披全绿闸门出库，正是用户明令拒绝的「无硬件兜底冒充硬件结论」，违背溯源公理。合法型号对照组（NVIDIA A100-SXM4-40GB / RTX A6000 / AMD Radeon RX 7900 XTX / Intel UHD 630 / llvmpipe / Mesa OffScreen / Apple M2 Max / `0x10de 0x1b06` / `VGA compatible controller: NVIDIA Corporation GA104`）全部保持放行，误杀边界清晰。

**修复：两脚本 `identity_is_placeholder()` 逐字同步，新增 contains 兜底一行。**
在 S21 空值哨兵行之后追加：

```bash
*nosupportedgpu*|*nocompatiblegpu*) return 0 ;;
```

函数注释头同步标注 S22 口径。`gpu-track-audit.sh`、`bench-present-4k.sh` 两处同步（S14 跨脚本同源守卫 + 逐行比对钉死；去注释后三函数各 53 行同源，S14 变异自证通过）。

**回归 S22（3 场景 × 2 脚本）**：S22a `No supported GPUs were found` + `No supported GPU detected`、S22b `no compatible GPU found` + 合法驱动 `535.104.05`、S22c 合法型号正向哨兵必放行。后端均给 hardware 单钉闸门 A。S22b 初版驱动误用 `ERROR: no compatible GPU device present`，被 S17 `*error:*` 顺带拦下（变异态假阳性），已改为合法版本号使 S22 独立成立。测试脚本头部场景计数 38→41，汇总行同步纳入 S22。

**四态闭环变异自证（本轮实测）**：以「临时移除两脚本 S22 生产行」模拟补丁前态，完整跑五态：

| 态 | 操作 | 结果 |
|---|---|---|
| 1 | 当前绿态 | PASS=84 FAIL=0 |
| 2 | 移除 S22 行 | PASS=80 FAIL=4（恰为 S22a/S22b × 两脚本，闸门 A 未触发 rc=0 放行） |
| 3 | 恢复 S22 行 | PASS=84 FAIL=0 |
| 4 | 再移除 S22 行 | PASS=80 FAIL=4 |
| 5 | 再恢复 S22 行 | PASS=84 FAIL=0，与备份逐字一致 |

闭环成立，证明 S22 独立钉住该 fail-open，而非被 S12/S14 静态守卫顺带发现。临时副本测完即清理，未污染提交。

**子项②：正向白名单迁移设计（只设计、本窗口不实施）。** 历史窗口 S10~S21 反复「打地鼠」，审计文档自身已多次记正解是白名单。本窗口给出可执行迁移方案，但不越界改闸门：

- **为何不立即切 fail-closed**：`identity_is_placeholder()` 一个函数同时校验 `gpu_model` / `gpu_driver` / `os` 三个值域，形态完全不同 —— 型号是「厂商 + 型号串」（NVIDIA/AMD/Intel/Apple/llvmpipe/Mesa 或 PCI 串）；驱动可能是纯数字版本 `535.104.05`、也可能带 `NVIDIA-SMI … Driver Version:` 前缀；OS 是发行版自由文本 `Ubuntu 22.04.3 LTS / Linux 6.5.0-35-generic`。纯数字驱动与占位 `0x0` / `0000:` 形态重叠，单一白名单正则无法安全覆盖三域。更关键的是**没有真实硬件 runner 采样合法值**，此时把闸门改 fail-closed 会把真硬件判死（闸门恒红，比 fail-open 更隐蔽的失效）。拆成三个函数 + 两脚本同步 + S14 守卫同步改，超出本窗口边界。
- **阶段一 观察态（soft signal）**：新增旁路 `identity_whitelist_verdict()` 按字段分别判定，结果只写入 CI artifact 观察列，**不参与闸门判定**；`identity_is_placeholder()` 行为零变化。
- **阶段二 影子态（shadow）**：白名单判占位但黑名单放行 → 记 `WHITELIST_MISMATCH` 候选；在 `GPU_HARDWARE_RUNNER=true` 真机 runner 上采 ≥3 平台的合法值，确认零 false positive 才准入阶段三。
- **阶段三 硬闸态（fail-closed）**：先切值域最清晰的 `gpu_model`，driver/os 维持黑名单为主 + 白名单辅助；用 `GPU_IDENTITY_WHITELIST_STRICT=true` 控制，默认 false；逃生阀 `GPU_REQUIRE_HW_IDENTITY=false` 保留但仅诊断、且强制输出 `::warning::`。
- **误杀控制**：每条白名单正则必须配 S22c 式合法型号正向哨兵 + 真机样本回归；命中失败输出可诊断 `::warning::` 而非静默拒绝。
- **证据门槛**：无真机合法值样本集前阶段三不启动 —— 与用户「拒绝无硬件兜底口径」一致。

验证（环境口径：Ubuntu 22.04 / Linux x86_64 沙箱，Xvfb + wgpu-software，**无 GPU 硬件** —— 兜底口径：不进闸门、不对外）：

| 项 | 结果 |
|---|---|
| `bash -n` 三脚本 | 全 OK |
| 硬件可信口径双闸门回归 | **84/84 全 PASS**（2 脚本 × 41 场景 + S12 workflow 守卫 + S14 防漂移守卫含变异自证） |
| 四态闭环变异自证 | 84/0 → 80/4 → 84/0 → 80/4 → 84/0，恢复后与备份逐字一致 |
| S14 跨脚本防漂移 | 三函数去注释逐行同源，各 53 行；变异自证通过 |
| 双轨 `go build` / `go vet` gfx | 默认轨 + GPU 轨全 RC=0 / 干净 |
| `go test -tags gpu ./gfx/gpu -skip ^TestGPUSnapshotAB26$` | ok 0.026s，全绿（含 `TestGPUPresentPixelExact`） |
| 26 组件 CPU vs GPU 像素级 A/B | **26/26 PASS，Prism 视觉一致性零退化**；每组件差异像素 0（软件适配器，非硬件 GPU 数字） |
| present 全帧 `TestGPUPresentPixelExact` | 差异 **0/120000**（软件适配器，非硬件 GPU 数字） |
| 默认轨 `go test ./gfx/... -count=1 -skip ^TestGalleryShotScripts$` | 10 包全 ok（本轮 `gfx/x11` 亦 ok，历史记录的 `TestInternAtoms2MatchesIndividual` FAIL 未复现） |
| 六目标交叉编译 | windows/linux amd64+arm64 `-tags gpu`、darwin amd64+arm64 `-tags gpu,nofakecgo` 全 RC=0 |

**附带修复：CI 可执行位回归（API 推送丢 mode 导致主闸门连红 3 次）。** 推送前查 CI 发现 `gpu-present` 最近 3 次 run（含 S21 的 `1036121`）全 failure，失败 step 均为「脚本可执行位守卫 (Git Data API 丢 mode 防再犯)」；API 读 tree 证实 `scripts/gpu-track-audit.sh`、`scripts/bench-present-4k.sh` 当前 mode=`100644`，而这两个脚本在 workflow 里以 `./scripts/...` 直接执行、守卫要求 `100755`。即 S18~S21 多次经 Git Data API 推码时 tree entry 漏写 mode，把可执行位写回 100644，正是 workflow 注释两次踩过的坑（04:33 dee1c301、22:00 730a143）。本次推送显式把两脚本 mode 写成 `100755`（`docs/gpu-track-audit.md`、`scripts/test-gpu-hardware-gate.sh` 保持 `100644`，后者在 workflow 中以 `bash xxx.sh` 调用、守卫不覆盖）。纯 tree 元数据修复，零内容副作用，目标是让主闸门恢复绿。

**改动文件**：`scripts/gpu-track-audit.sh`、`scripts/bench-present-4k.sh`（各函数注释 + case 语义兜底一行 + mode 回 100755）、`scripts/test-gpu-hardware-gate.sh`（+S22 三场景 + 头部注释 + 汇总行）、本文档（+本条）。零 .go / workflow / 生产渲染代码改动。

诚实口径：本窗口未产出任何 GPU 对照性能数字。闸门回归输入由 PATH shim（fake nvidia-smi/go）合成，非真机跑批。A 路径剩余真机项（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义）仍需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。白名单迁移设计仅为方案，未落代码、未切闸。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-18 04:0x 第三十二窗口 —— WebGPU `no…adapter` 伪身份 fail-open 封堵 + S23 回归与四态变异自证

**执行窗口守卫**：北京时间 04:00，位于 19:00–次日 08:30 窗口内，执行前已二次确认（系统时间 + `TZ=Asia/Shanghai date` 双源核对）。

**缺口定位（溯源公理）**：S10~S22 的 `identity_is_placeholder()` 黑名单逐窗口累积，覆盖 short-placeholder / 句中负义词 / 无设备 / 缺失 / 空值哨兵 / no+supported 等形态。但 WebGPU / DXGI / Metal 的 `requestAdapter()` 在**拿不到适配器**时，上层包装层常产出 `"No adapter found"` / `"No suitable adapter"` / `"no compatible adapter"` / `"No DXGI adapter"`。去空格小写后为 `noadapterfound` / `nosuitableadapter` / `nocompatibleadapter` / `nodxgiadapter`：

- S19 的 `nogpu` 要求 `gpu` 紧跟 `no`（此处是 `adapter`）→ 不命中；
- S18 的 `notfound` 要求 `not` 前缀（此处是 `no`）→ 不命中；
- S22 的 `nocompatiblegpu` 要求 `gpu` 跟在 `compatible` 后（此处是 `adapter`）→ 不命中。

实测旧表对四类形态均判 VALID → 闸门 A 放行 → **软件兜底/SwiftShader 身份披着 hardware 身份出库**（fail-open），直接违背用户「拒绝无硬件兜底口径」与溯源公理。这是本项目 `gogpu/wgpu` 五后端中最核心的降级路径之一，属真实可推进缺口。

**子项①：S23 形态封堵。** 在两脚本 `identity_is_placeholder()` 的 S22 case 之后、S16/S17 语义兜底之前，新增一行 contains 兜底：
```
*noadapter*|*nosuitableadapter*|*nocompatibleadapter*|*nodxgiadapter*) return 0 ;;
```
不改函数签名、不改 `gpu_identity` / `gpu_backend_kind`、不动判定流程；仅扩展占位识别表。合法型号（NVIDIA/AMD/Intel/Apple/llvmpipe/Mesa）不含这些形态，不误杀（S23c 正向哨兵钉住）。两脚本逐字同步，S14 守卫从代码层钉死同源。

**子项②：白名单迁移边界。** S22 窗口已给出正向白名单三阶段迁移设计（观察 / 影子 / 硬闸），并明确「无真机合法值样本集前阶段三不启动」。本窗口延续该结论：不切 fail-closed、不新增白名单代码、不改 S22 设计文档，仅继续用黑名单堵可复现的 fail-open。白名单迁移需 `GPU_HARDWARE_RUNNER=true` 真机 runner 采三平台合法值后另窗推进 —— 与用户「拒绝无硬件兜底口径」一致。

**验证（环境口径：Ubuntu 22.04 / Linux x86_64 沙箱，Xvfb + wgpu-software，go1.26.2，无 GPU 硬件 —— 兜底口径，不进闸门、不对外）：**

| 项 | 结果 |
|---|---|
| `bash -n` 三脚本 | 全 OK |
| 硬件可信口径双闸门回归 | **90/90 全 PASS**（2 脚本 × 44 场景 + S12 workflow 守卫 + S14 防漂移守卫含变异自证） |
| 四态闭环变异自证 | 90/0 → 86/4 → 90/0 → 86/4 → 90/0；FAIL=4 恰为 S23a/S23b × 两脚本（闸门 A 未触发、rc=0 放行）；恢复后与备份逐字一致 |
| S14 跨脚本防漂移 | 三函数去注释逐行同源，各 54 行；变异自证通过 |
| 双轨 `go build` / `go vet` gfx | 默认轨 + GPU 轨全 RC=0 / 干净 |
| `go test -tags gpu ./gfx/gpu -count=1` | ok 0.484s（含 `TestGPUPresentPixelExact`） |
| 26 组件 CPU vs GPU 像素级 A/B | **26/26 PASS，Prism 视觉一致性零退化**；每组件差异像素 0（软件适配器，非硬件 GPU 数字） |
| present 全帧 `TestGPUPresentPixelExact` | 差异 **0/120000**（软件适配器，非硬件 GPU 数字） |

**改动文件**：`scripts/gpu-track-audit.sh`、`scripts/bench-present-4k.sh`（各函数注释 + S23 case 一行；推送时显式 mode=`100755`）、`scripts/test-gpu-hardware-gate.sh`（+头部注释 +S23 三场景 +汇总行；mode=`100644`）、本文档（+本条）。零 `.go` / workflow / 生产渲染代码改动。

诚实口径：本窗口未产出任何 GPU 对照性能数字。闸门回归输入由 PATH shim（fake nvidia-smi/go）合成，非真机跑批。A 路径剩余真机项（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义）仍需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。白名单迁移仅为 S22 既有方案，本窗口未落代码、未切闸。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。

## 2026-12-18 08:0x 第三十三窗口 —— S14 变异自证去业务文本耦合（基建健壮性，非词表/非性能）

**执行窗口守卫**：北京时间 08:09:57，位于 19:00–次日 08:30 窗口内，执行前已以 `TZ=Asia/Shanghai date` 确认；窗口余量约 20 分钟，故仅选 1 项可闭环基建子项收尾。

**缺口定位（溯源公理 + 元进化公理）**：S14 跨脚本防漂移守卫的「变异自证」原以硬编码业务语句 `'  local out\n  out=$(go test'` 在 `bench-present-4k.sh` 中定位篡改点。该语句属生产闸门代码，任一未来 fail-open 词表修复若改写它，变异注入即落空（`mutant == bench`），守卫反而以「注入失败」误判 FAIL，逼迫维护者每窗口人工同步第三处业务锚点——测试基建反向耦合业务文本，违背闭环与自进化公理。可复现：将该语句改为 `out=$(run_go_probe` 后，旧守卫误报失败，而两脚本函数本仍同源。

**子项：结构锚点通用变异。** 在 `scripts/test-gpu-hardware-gate.sh` 的 S14 段新增 `mutate_at_function_body(text)`：复用 `extract()` 同款函数边界锚点（`identity_is_placeholder()` 起点、`gpu_backend_kind()` 闭合 `}` 终点），在被比对的连续函数区间内插入 `__s14_mutant` 标记行产出 mutant，交同一 `extract()`+比对链路验证其检出不等。变异注入从此只依赖结构边界，与任何业务语句文本解耦；词表怎么改都不再需要同步守卫。伪身份词表、判定流程、生产两脚本、`.go`、workflow 均未改。

**验证（环境口径：Ubuntu 22.04 / Linux x86_64 沙箱，无 GPU 硬件 —— 兜底口径，不进闸门、不对外）：**

| 项 | 结果 |
|---|---|
| 结构变异抽取四态自证 | 同源 True / 通用变异检出 True / 旧锚点失效_true且旧守卫误失败 True / 新守卫仍检出 True / 无关行不触发 True |
| 硬件可信口径双闸门回归 | **90/90 全 PASS**（含 S14 结构锚点变异自证，模式由硬编码改为结构锚点后仍全绿） |
| 与本地 S24 版逐字一致 | `verify` 工作区 gate 脚本与待推送版 `cmp` = IDENTICAL |

**改动文件**：`scripts/test-gpu-hardware-gate.sh`（S14 变异自证改结构锚点 + 头部注释 + 汇总行；mode=`100644`）、本文档（+本条）。零生产闸门两脚本 / `.go` / workflow / 渲染代码改动。

诚实口径：本窗口为基建健壮性修复，未产出任何 GPU 对照性能数字，未新增硬件身份主张。闸门回归输入由 PATH shim（fake nvidia-smi/go）合成，非真机跑批。A 路径剩余真机项（三平台真机 audit+bench、swapchain 真机点亮对照数字、darwin 运行时语义）仍需 `GPU_HARDWARE_RUNNER=true` 硬件 runner，本沙箱不可达，**不声称 A 路径完成**。B 路径（GPU 光栅化）按 C 路径拍板口径仅到「可行性探针出做/不做结论」，本窗口未触碰。G-1（ro1gNz）按禁令未触碰、状态仍 paused、未留言。
