# gx/agent —— 被控端能力扩展

`gx/agent` 为 Gox 补上远程控制的**被控端**能力：系统级截屏 + 输入注入。
传输层直接复用运行时已有的全局 `WebSocket`（浏览器风格 API），本模块只负责
「把机器变成可被控制的端」，不负责信令、鉴权与画面显示。

## 定位与边界

| 端 | 用什么做 |
|---|---|
| 被控端 | **`gx/agent`**（本模块）：截屏、注入键鼠 |
| 传输 | 全局 `WebSocket`（已内置，无需额外模块） |
| 控制端 UI | `gx/gfx` 的 `image` / `canvas` + 事件回调 |

设计取向与 `gx/native.go` 一致：**零 cgo、平台差异压进后端接口、缺能力明说缺**。
`canIUse()` 返回 false 时调用会明确失败，不返回假数据。

## 平台能力矩阵

| 平台 | 截屏 | 输入注入 | 实现 |
|---|---|---|---|
| Linux x64/arm64 | ✅ | ✅ | `xgb` 纯 X11 协议 + XTEST 扩展 |
| Windows x64 | ✅ | ✅ | `syscall` 直调 user32/gdi32（BitBlt / SendInput） |
| macOS | ❌ | ❌ | 待补 CoreGraphics（purego）；当前诚实降级 |
| Android / iOS / 鸿蒙 | ❌ | ❌ | 移动端被控端场景有限，当前为桩 |

XTEST 缺失时：截屏仍可用，`canIUse("input.mouse")` 为 false，输入调用报
`platform-error`。

## JS API

```js
import {
  capabilities, canIUse, screenSize,
  captureScreen, captureScreenSync,
  mouseMove, mouseClick, mouseDown, mouseUp, wheel,
  keyPress, keyDown, keyUp, typeText,
} from "gx/agent";
```

| API | 说明 | 返回 |
|---|---|---|
| `capabilities()` | 当前平台能力 ID 列表 | `string[]` |
| `canIUse(name?)` | 不传参 = 是否有任意能力；传参支持能力 ID / 前缀 | `boolean` |
| `screenSize()` | 屏幕尺寸 | `{width, height}` |
| `captureScreen(opts?)` | 异步截屏（推荐；编码在 goroutine） | `Promise<base64 string>` |
| `captureScreenSync(opts?)` | 同步截屏（阻塞 GUI 线程，谨慎使用） | `base64 string` |
| `mouseMove(x, y)` | 绝对移动（坐标越界会失败） | `true` / 抛出错误对象 |
| `mouseClick(button?)` | 按下+抬起，默认 `"left"` | `true` |
| `mouseDown(button?)` / `mouseUp(button?)` | 单步按键 | `true` |
| `wheel(delta)` | 正数向上、负数向下 | `true` |
| `keyPress(key)` | 按下+抬起，支持组合键 `"ctrl+shift+a"` | `true` |
| `keyDown(key)` / `keyUp(key)` | 单步按键 | `true` |
| `typeText(text)` | 逐字符输入（空格映射为 `space`） | `true` |

`captureScreen` 选项：

| 字段 | 默认 | 说明 |
|---|---|---|
| `format` | `"jpeg"` | `"jpeg"` / `"png"` |
| `quality` | `75` | JPEG 质量 1–100 |
| `maxWidth` / `maxHeight` | `0`（原尺寸） | 等比缩放，均给时取更小结果 |

鼠标键名：`left` / `middle` / `right` / `wheelup` / `wheeldown`。
键名：单字符（`a`–`z`、`0`–`9`、标点）、`enter` / `esc` / `tab` / `space` /
`ctrl` / `shift` / `alt` / `up` / `down` / `left` / `right` / `f1`–`f12` 等。
大写字母请显式组合 `shift+a`。

失败返回的对象形状与原生能力层一致：`{errCode, errMsg, name, message}`；
Promise 版本走 reject。

## 端到端演示

```bash
# 1) 起中继（仅本地演示，无鉴权）
go run ./cmd/agent-relay

# 2) 被控端（Linux 需 X server；无显示器可用 Xvfb）
Xvfb :99 -screen 0 1280x800x24 &
DISPLAY=:99 go run ./cmd/gox testdata/agent_demo.js

# 3) 控制端（另一终端）
go run ./cmd/gox testdata/agent_viewer.js
```

被控端每 250ms 上报一帧 base64 JPEG；控制端每 1 秒下发一次鼠标移动、每 5 次
附带一次点击。协议是纯 JSON 文本帧：

```jsonc
{"type":"screen","data":"<base64 jpeg>","ts":1234567890}   // 被控端 → 控制端
{"type":"cmd","id":7,"cmd":"mouseMove","x":320,"y":240}     // 控制端 → 被控端
{"type":"cmd","id":8,"cmd":"click","button":"left"}
{"type":"cmd","id":9,"cmd":"key","key":"ctrl+shift+a"}
{"type":"ack","id":7,"ok":true}                             // 被控端 → 控制端
```

## 游戏远程控制：2K/4K 与能力边界

普通远程桌面和游戏串流是两个物种。当分辨率从 1280×800 抬到 2K/4K，
逐帧 JPEG 管线会**直接崩掉** —— 这是像素数 4-8 倍带来的硬性成本，
不是调参能救的。

### 实测：JPEG 管线在 4K 下彻底失效

在 4K Xvfb (3840×2160) 上分离测量三段开销：

| 环节 | 1280×800 | 3840×2160 (4K) | 倍数 |
|---|---|---|---|
| XGetImage 抓原始像素 | ~2-4ms | **~17-29ms** | ~8x |
| 逐像素 RGBA 转换 | ~3ms | **~31-43ms** | ~12x |
| JPEG 编码 (q50) | ~14-18ms | **~85ms** | ~5x |
| **合计** | ~20-25ms | **~150ms** | **6-7x** |
| **理论帧率** | 40-50fps | **6.5fps** | ❌ 不可用 |

4K 单帧 JPEG 约 130KB，30fps 就是 31Mbps —— 这对局域网也是负担。
**结论：逐帧 JPEG 只适合 ≤1080p，2K/4K 游戏必须换视频编码。**

### H.264 视频流：正确解法

`gx/agent` 新增 `createVideoStream()`，把屏幕帧直接交给 ffmpeg 编码为
H.264/H.265 码流。关键优化是**零转换**：X11 的 BGRX 原生字节布局与
ffmpeg 的 `bgr0` 逐字节一致，跳过 Go 层 RGBA 转换（省下 4K 下 31ms）。

| 环节 | 4K + 软编 | 4K + 硬编 (NVENC/QSV) |
|---|---|---|
| XGetImage 抓帧 | ~17-29ms | ~17-29ms（可再用 XShm 优化） |
| BGRX→H.264 编码 | ~30-47ms | **~3-8ms** |
| 码流大小 | ~8KB/帧 (12Mbps) | 同左 |
| **理论帧率** | **~20-30fps** | **~50-60fps** |
| CPU/GPU 占用 | CPU 高 | GPU 硬编, CPU 几乎为零 |

**实测数据**（Xvfb 4K + OpenH264 软编，空屏场景）：
- 3 帧管线测试：74ms/帧（含抓帧+编码）
- 异步流 3 秒：86 帧 / 28.6fps（抓帧与编码并行后）

> ⚠️ 空屏是软编最理想的输入；**真实游戏画面纹理复杂，软编帧率会明显下降**。
> 想要 4K 60fps，必须用 NVENC / QSV / VAAPI 硬编。

### 编码器选择与降级

`encoderInfo()` 返回当前 ffmpeg 可用的编码器。选择顺序：

1. **H.264 硬编**：`h264_nvenc` → `h264_qsv` → `h264_vaapi` → `h264_amf`（延迟最低、兼容性最好）
2. **H.265 硬编**：`hevc_*`（码率更省，部分老设备解码兼容性差）
3. **软编兜底**：`libopenh264`（无 GPU 环境仍可用，4K 空屏 ~28fps）

无 GPU 的沙箱/云服务器会回退软编 —— 这不是 bug，是能力探测后的诚实降级。
`stream.stats().hardware` 会告诉你当前是否硬编。

### 使用方式

```js
import { encoderInfo, createVideoStream } from "gx/agent";

console.log(encoderInfo());  // 先看有哪些编码器

const stream = createVideoStream({
  width: 3840, height: 2160,   // 4K 原生; 软编机器可降到 2560×1440
  fps: 30,
  bitrate: "12M",               // 留空则按分辨率自动估算
  // codec: "h264_nvenc"        // 强制指定; 留空自动选最优
});
stream.onPacket((b64) => {
  // b64 是 H.264 Annex-B 码流包的 base64, 交给 WebSocket 发送
  ws.send(JSON.stringify({ type: "h264", data: b64 }));
});
stream.start();
// ...
const s = stream.stats();  // frames / fps / codec / hardware / error
stream.stop();
```

### 控制端解码显示：createImageDecoder（已打通）

Gox 的 `image` 元素只认 PNG/JPEG，不认 H.264 裸流。为此新增 `gx/agent`
的 `createImageDecoder()` —— 在控制端用 ffmpeg 把 H.264 解成 RGBA，
直接喂给 canvas 的 `putImageData()`，**不依赖 `<video>` 或宿主扩展**：

```js
import { createImageDecoder } from "gx/agent";

const dec = createImageDecoder({ width: 1280, height: 720 });
dec.onFrame((img) => {
  // img = {width, height, data: Uint8ClampedArray} (RGBA, 非预乘)
  ctx.putImageData(img, 0, 0);       // 直接显示
});
dec.start();
// ws.onmessage 收到 {type:"h264", data:b64} 后:
dec.write(b64);                       // base64 Annex-B -> ffmpeg -> RGBA 帧
// dec.stats(): {frames, running, width, height, error}
```

**注意**：解码器的 `width/height` 必须与推流端一致，否则帧会被丢弃
（`emit` 按 `w*h*4` 校验）。生产应做分辨率协商或缩放。

完整可运行 demo：`testdata/agent_game_viewer.js`（控制端，含 putImageData
显示 + 20Hz 相对鼠标 + 按键保持），配 `testdata/agent_4k_demo.js`（被控端）
和 `go run ./cmd/agent-relay`。端到端实测：被控端 97 包 → 控制端解出 90 帧
RGBA（640×360），尺寸/数据校验通过；`putImageData` 已在 Xvfb 下截屏确认。

**解码 pipe 的关键坑（已修复）**：ffmpeg 对 pipe 输入默认 `probesize=5MB`
/ `analyzeduration=1s`，实时推流下 stdin 永不 EOF，它会一直等探测数据而
**零输出**（这是"frames 一直为 0"的根因）。`decoderArgs` 已加
`-probesize 32 -analyzeduration 0` 让探测立即结束。实测逐 AU 推流 30 帧
解出 23 帧；不要叠加 `-avioflags direct`/`-fflags nobuffer`，组合后反而
退化到 1 帧。

### 游戏输入：相对鼠标 + 按键保持

- **相对鼠标**：`mouseMoveRel(dx, dy)` —— FPS 指针锁定下唯一有效的输入方式。
  XTEST 相对位移在 Xvfb 上实测精度到像素（测试钉死，`detail=1 + 根窗口`）。
- **按键保持**：`keyDown(key)` / `keyUp(key)` 分离调用，支持按住 W 前进。
- **低延迟**：输入 API 默认 fire-and-forget，删掉了原先每次 ~0.2ms 的 X round-trip。
  需要确认送达时才调 `flushInput()` —— 游戏热路径不要调。

### 4K demo

`testdata/agent_4k_demo.js`（被控端）+ `testdata/agent_game_viewer.js`（控制端，真正显示画面）
或 `agent_4k_viewer.js`（控制端，仅统计码流）。配合 `go run ./cmd/agent-relay` 使用。
低配机器把 `width/height` 改成 `2560×1440` 或 `1920×1080`，帧率会显著改善。

**编码器自动回退（已修复）**：`ffmpeg -encoders` 只列出编译进来的编码器，
不代表当前机器能用 —— NVENC/QSV/VAAPI/AMF 需要 GPU 驱动，无 GPU 时初始化直接
失败（broken pipe），若被选中整条流零输出且不回退。`probeCodecs()` 现在对每个
硬编做一次真实试编码（16×16 一帧）确认可用，不可用时自动回退软编。实测 Xvfb
下从误选 `h264_nvenc` 修正为 `libopenh264`，15fps 稳定推流。

### 竞技 FPS 的诚实结论

即便有硬编，Gox 这套链路也**不是 Moonlight/Sunshine 的对手**：

- 抓帧走 XGetImage（用户态协议），不是 GPU 零拷贝桌面复制；
- WebSocket over TCP 有队头阻塞，没有 UDP + FEC 的抗丢包能力；
- 控制端解码走 ffmpeg 软件转 RGBA + putImageData，非 GPU 零拷贝显示通路
  （`createImageDecoder` 已打通显示，但不是硬解直出，仍有拷贝开销）。

**竞技 FPS（要求端到端 <30ms）请用专用串流方案**，Gox 适合做控制端 UI、
协议编排、以及回合制/策略/休闲游戏。这条边界不会随版本升级消失。

## 安全须知（重要）

远程控制是高危能力，演示代码**没有**任何防护：

- 生产必须启用 **wss + 身份认证**，并把中继放在网关/ACL 之后；
- 被控端应有**用户授权与会话确认**，不允许开机静默接入；
- 截屏与键鼠指令要限定来源，避免任意第三方连接注入；
- 不要将演示中继绑定到 `0.0.0.0` 或公网端口。

## 已知限制

- 截屏抓的是 **X11 根窗口**（全部屏幕拼成的大画面），非单个应用窗口；
- JPEG 帧未做差分编码，带宽占用取决于画面变化率；降 `quality` / `maxWidth` 可缓解；
- 输入注入走系统级事件，作用于当前焦点窗口；组合键在不同键盘布局下键位可能不同；
- macOS 后端仍为桩，欢迎按 `agent_linux.go` / `agent_windows.go` 的范式补齐。

## 测试

```bash
Xvfb :99 -screen 0 1280x800x24 &
DISPLAY=:99 go test ./agent/... -v
```

覆盖：keysym 映射、选项解析、模块注册、Xvfb 下真实截屏（JPEG/PNG 解码 +
缩放）、键盘映射反查、鼠标移动位置断言。无 `DISPLAY` 时 X11 用例自动跳过。
