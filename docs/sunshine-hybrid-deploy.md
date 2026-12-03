# 路线三落地：Gox + Sunshine/Moonlight 混合架构部署指南

> 目标：4K 60fps 竞技 FPS 串流。Gox 做控制面，Sunshine 做数据面，Moonlight 做客户端。
> 背景与取舍见 [4k60-competitive-streaming-roadmap.md](4k60-competitive-streaming-roadmap.md) 路线三。
> 本指南的集成代码已实现于 `gx/sunshine` 模块（`sunshine/`），控制面逻辑用 mock TLS 服务验证；
> **真机 4K60 串流需在有 GPU 的主机上按本指南验证**（当前沙箱 Xvfb 无 GPU，无法跑数据面）。

## 1. 架构分工

```
┌─────────────────────────────────────────────┐
│  Gox 控制面（gx/sunshine）                    │
│  · 配对 PIN / 客户端管理                       │
│  · 游戏库增删                                 │
│  · 竞技配置下发 + 重启                        │
│  · 生成 Moonlight 启动命令                    │
│  · （业务层）房间/认证/游戏菜单/叠加 HUD       │
└──────────────┬──────────────────────────────┘
               │ HTTPS REST (Basic Auth, 自签 -k)
┌──────────────▼──────────────────────────────┐
│  Sunshine 数据面（被控端主机）                 │
│  · GPU 零拷贝抓帧 (NvFBC/KMS/D3D11)          │
│  · NVENC/AMF/QSV/VAAPI 硬编 (1-5ms)         │
│  · UDP + FEC + 自适应码率                     │
└──────────────▲──────────────────────────────┘
               │ RTSP/Moonlight 协议 (UDP)
┌──────────────┴──────────────────────────────┐
│  Moonlight 客户端                            │
│  · 硬解 (NVDEC/VideoToolbox) + GPU 上屏       │
│  · 原生输入注入 (evdev/Raw Input, ~2ms)       │
└──────────────────────────────────────────────┘
```

**关键认知**：Sunshine 没有官方「启动串流」REST 端点。串流由用户在 Moonlight 上点击游戏发起（RTSP 握手）。Gox 控制面负责把主机准备好（配对、配置、游戏库），数据面热路径完全交给 Sunshine/Moonlight——**Gox 不介入视频与输入热路径**，这是低延迟的前提。

## 2. 环境要求

| 组件 | 要求 |
|---|---|
| 被控端 GPU | NVIDIA GTX 10 系+ / AMD RX 500 系+ / Intel QSV；驱动暴露硬编（`vainfo` / `nvidia-smi` 确认） |
| 网络 | 主机与客户端**有线千兆**（4K60 建议 ≥80Mbps，实际给 50–80Mbps）；WiFi 6E 仍有 8–25ms，不满足竞技上限 |
| 系统 | Sunshine 支持 Win10 21H2+ / Linux 内核 5.15+ / macOS 12+；Moonlight 全平台 |
| Gox | 本项目 `go build -o gox ./cmd/gox`（已内置 `gx/sunshine`） |

## 3. 部署步骤

### 3.1 被控端安装 Sunshine

- Linux：`sudo apt install sunshine` 或用官方 AppImage；确认 `vainfo`（AMD/Intel）或 `nvidia-smi`（NVIDIA）能看到硬编器。
- Windows：装 Sunshine MSI，Web UI 在 `https://<主机IP>:47990`。
- 首次访问 Web UI 设管理员账号密码（控制面 Basic Auth 用同一对）。

### 3.2 下发竞技配置

两种方式任选：

**方式 A — 用 Gox 控制面（推荐）**：编辑 `testdata/sunshine_control_demo.js` 顶部的 `HOST/USER/PASS`，然后：

```bash
./gox testdata/sunshine_control_demo.js
```

脚本会读配置、下发竞技档、重启 Sunshine、列游戏库并生成 Moonlight 启动命令。

**方式 B — 手工合并配置模板**：

```bash
# 把 docs/sunshine-competitive.conf 的键值合并进 sunshine.conf
cat docs/sunshine-competitive.conf >> ~/.config/sunshine/sunshine.conf
sudo systemctl --user restart sunshine
```

模板关键键：`preset=p1`（NVENC 最低延迟）、`gop_size=1`（全 I 帧免参考等待）、`max_bitrate=80000`、`fps=60`、`encoder_force_hw=true`（失败不回退软编）。详见配置模板内注释。

### 3.3 客户端配对

- 在 Moonlight 上添加主机（输入被控端 IP），APP 会显示一个 PIN。
- 在 Gox 控制面提交 PIN（等价于 Web UI 的配对页）：

```js
import { createClient } from "gx/sunshine";
const sun = createClient({ host: "192.168.1.50", user: "admin", password: "xxx" });
await sun.pair(JSON.stringify({ pin: "123456" }));  // PIN 由 Moonlight 显示
const clients = await sun.clients();                 // 确认已配对
```

### 3.4 启动串流

用户在 Moonlight 上点击游戏（数据面建立）。若要控制面主动拉起客户端，用生成的命令：

```js
import { moonlightLaunchCmd } from "gx/sunshine";
const cmd = moonlightLaunchCmd({ host: "192.168.1.50", app: "Apex", fps: 60, bitrate: 80000 });
// -> moonlight stream 192.168.1.50 -a "Apex" --resolution 3840x2160 --fps 60 --bitrate 80000 --codec h265
```

## 4. gx/sunshine API 速查

| 方法 | 对应 Sunshine API | 说明 |
|---|---|---|
| `config()` | GET /api/config | 读配置（探活） |
| `setConfig(jsonStr)` | POST /api/config | 下发配置 |
| `competitiveConfig({vendor})` | （本地） | 生成竞技配置对象（nvenc/amf/qsv/vaapi） |
| `pair(jsonStr)` | POST /api/pin | 提交配对 PIN |
| `clients()` | GET /api/clients/list | 已配对客户端 |
| `unpair(uuid)` | POST /api/clients/unpair | 解除配对 |
| `unpairAll()` | POST /api/clients/unpair-all | 全部解除 |
| `apps()` | GET /api/apps | 游戏库 |
| `addApp(jsonStr)` | POST /api/apps | 新增/更新游戏（index=-1 新增） |
| `deleteApp(index)` | DELETE /api/apps/{index} | 删除游戏 |
| `closeApp()` | POST /api/apps/close | 关闭当前游戏 |
| `logs()` | GET /api/logs | 读日志（排查硬编是否生效） |
| `restart()` | POST /api/restart | 重启 Sunshine |
| `moonlightLaunchCmd({...})` | （本地） | 生成 Moonlight 启动命令 |

所有网络方法返回 `Promise<{status, body}>`，`body` 是 JSON 字符串，JS 侧用 `JSON.parse(r.body)` 解析。失败时 reject 带 `errCode`（`network-error` / `http-error`）与 `errMsg`。

> 模块用专用 HTTP 客户端处理 Sunshine 的自签 HTTPS（`insecure:true`，等价 `curl -k`）+ Basic Auth。Gox 的全局 `fetch` 不支持跳过证书校验，故未复用。

## 5. 真机验证清单（端到端延迟口径）

延迟必须是**含抓帧与显示的全链路**测量，不能用单项或网络延迟替代：

| 指标 | 目标 | 测法 |
|---|---|---|
| 端到端延迟 P95 | ≤22ms | 高速摄像机拍「物理按键 → 屏幕像素变化」，或客户端统计 overlay |
| 稳定帧率 | ≥57fps @60fps | Moonlight 统计 overlay / Sunshine 日志 |
| 硬编生效 | 无软编回退 | `logs()` 里出现 NVENC/AMF/QSV，无 "software encoder" |
| 网络 RTT | <1ms（有线） | `ping` 被控端，确认无丢包 |
| 码率 | 50–80Mbps | Moonlight 统计 / 路由器流量 |
| 主机 CPU | 明显低于软编 | 对比软编基线（本项目实测软编 4K 约 28fps 且 CPU 吃满） |

## 6. 常见问题

- **串流黑屏有声音**：HDR 不兼容，客户端不支持 HDR 时关掉服务端 HDR。
- **游戏手柄不识别**：Moonlight 设置里输入模式选「自动」或「Xbox 手柄」。
- **4K 掉帧**：先确认硬编生效（软编 4K 只有约 28fps），再查是否走了 WiFi、码率是否够。
- **API 401**：Web UI 账号密码与控制面 `user/password` 不一致。
- **自签证书告警**：`insecure:true` 已跳过；若要严格校验，把 Sunshine 证书 CA 导入系统信任链并设 `insecure:false`。

## 7. 与现有 gx/agent 的关系

`gx/agent`（被控端截屏/输入注入/H.264 软编）保留，用于**非竞技场景**（远程协助、低带宽、无 GPU 环境）。竞技档走 `gx/sunshine` + Sunshine/Moonlight。两者按场景选择，不互相替代：

| 场景 | 方案 |
|---|---|
| 竞技 FPS、有 GPU、有线局域网 | gx/sunshine + Sunshine/Moonlight（路线三） |
| 无 GPU / 弱网 / 远程协助 / 嵌在业务 UI 里 | gx/agent（现有 H.264 软编管线） |
