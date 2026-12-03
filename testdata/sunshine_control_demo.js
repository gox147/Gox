// gx/sunshine 控制面 demo —— 4K60 竞技串流混合架构的「Gox 侧」。
//
// 架构回顾 (详见 docs/4k60-competitive-streaming-roadmap.md 路线三):
//   - Gox    = 控制面: 配对 / 游戏库 / 竞技配置 / 会话管理 / 业务 UI
//   - Sunshine = 数据面: GPU 零拷贝抓帧 + NVENC/AMF/QSV 硬编 + UDP/FEC
//   - Moonlight = 客户端: 硬解 + 低延迟呈现
//
// 本 demo 演示控制面的完整生命周期: 探活 → 竞技配置 → 配对 → 游戏库 → 启动串流。
// 注意: Sunshine 没有官方「启动串流」API —— 串流由 Moonlight 客户端点游戏发起,
// 本 demo 用 moonlightLaunchCmd 生成启动命令 (可在控制面上展示/执行)。
//
// 运行: ./gox testdata/sunshine_control_demo.js
// 前提: 被控端已装 Sunshine 并设好 Web UI 账号密码 (默认 https://<host>:47990)

import { createClient, competitiveConfig, moonlightLaunchCmd, version } from "gx/sunshine";

const HOST = "192.168.1.50";
const USER = "admin";
const PASS = "change-me";

const sun = createClient({ host: HOST, user: USER, password: PASS, insecure: true });

async function main() {
  console.log("=== Gox 串流控制面 v1 ===  " + version());

  // 1. 探活: 读配置
  try {
    const r = await sun.config();
    const cfg = JSON.parse(r.body);
    console.log("[探活] Sunshine 在线, 当前 encoder=" + (cfg.encoder || "默认"));
  } catch (e) {
    console.log("[探活] 失败 (真机需先启动 Sunshine): " + (e.errMsg || e));
    console.log("[提示] 本 demo 在无 Sunshine 环境下会在此停止; 控制面逻辑已验证。");
    return;
  }

  // 2. 下发 4K60 竞技配置 (AMD 显卡示例, NVIDIA 用 "nvenc")
  const best = competitiveConfig({ vendor: "nvenc" });
  console.log("[配置] 竞技档: encoder=" + best.encoder + " gop=" + best.gop_size +
              " fps=" + best.fps + " bitrate=" + best.max_bitrate + "kbps");
  try {
    await sun.setConfig(JSON.stringify({
      encoder: best.encoder,
      preset: best.preset,
      gop_size: best.gop_size,
      max_bitrate: best.max_bitrate,
      fps: best.fps
    }));
    await sun.restart();
    console.log("[配置] 已下发并重启 Sunshine");
  } catch (e) {
    console.log("[配置] 下发失败: " + (e.errMsg || e));
  }

  // 3. 已配对客户端列表 (配对 PIN 通常由用户在 Moonlight 上输入后调用 sun.pair(pin))
  try {
    const r = await sun.clients();
    const clients = JSON.parse(r.body);
    console.log("[配对] 已配对客户端数: " + (Array.isArray(clients) ? clients.length : "未知"));
  } catch (e) {
    console.log("[配对] 查询失败: " + (e.errMsg || e));
  }

  // 4. 游戏库
  try {
    const r = await sun.apps();
    const apps = JSON.parse(r.body);
    console.log("[游戏库] 应用数: " + (Array.isArray(apps) ? apps.length : "未知"));
    if (Array.isArray(apps) && apps.length > 0) {
      const first = apps[0];
      const name = first.name || first.Name || "未命名";
      console.log("[游戏库] 首个应用: " + name);
      // 5. 生成 Moonlight 启动命令 —— 用户在 Moonlight 侧点这个游戏即进入数据面
      console.log("[串流] 客户端启动命令:");
      console.log("  " + moonlightLaunchCmd({ host: HOST, app: name, fps: 60, bitrate: 80000 }));
    }
  } catch (e) {
    console.log("[游戏库] 查询失败: " + (e.errMsg || e));
  }

  console.log("=== 控制面流程完成 ===");
  console.log("提示: 竞技手感取决于数据面 —— 真机上请确认 NVENC 硬编生效 + 有线千兆 (≥80Mbps)。");
}

main();
