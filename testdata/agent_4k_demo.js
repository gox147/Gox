// 4K/2K 游戏串流被控端演示 —— H.264 视频流, 替代逐帧 JPEG。
//
// 运行 (需要 ffmpeg; 真实 GPU 会自动选用 NVENC/QSV/VAAPI 硬编):
//   go run ./cmd/agent-relay                    # 终端 1
//   DISPLAY=:0 gox testdata/agent_4k_demo.js    # 终端 2: 被控端
//   gox testdata/agent_4k_viewer.js             # 终端 3: 控制端
//
// 无 GPU 环境会回退 OpenH264 软编: 空屏 4K 可达 ~28fps, 复杂游戏画面
// 会显著下降。硬编 (NVENC 等) 4K 可稳定 60fps —— 详见 docs/agent-guide.md。
//
// 生产部署必须加认证 + wss + 用户授权。
import { encoderInfo, createVideoStream, screenSize, mouseMove, mouseMoveRel, keyDown, keyUp } from "gx/agent";

const URL = "ws://127.0.0.1:9000/agent";
const SCREEN = screenSize();

console.log("屏幕: " + JSON.stringify(SCREEN));
const info = encoderInfo();
console.log("ffmpeg=" + info.ffmpeg + " 编码器数=" + info.codecs.length);
console.log("硬编可用: " + info.codecs.filter(c => c.hardware).map(c => c.name).join(", "));

const ws = new WebSocket(URL);

ws.onopen = () => {
  console.log("已连接 " + URL);
  // 4K 原生输出; 软编机器可把 width/height 降到 2560x1440 或 1920x1080
  const stream = createVideoStream({
    width: SCREEN.width,
    height: SCREEN.height,
    fps: 30,
    // codec 省略 => 自动选: H.264 硬编优先, 无硬编回退 OpenH264
    bitrate: "12M"
  });
  stream.onPacket((b64) => {
    if (ws.readyState === 1) {
      ws.send(JSON.stringify({ type: "h264", data: b64, ts: Date.now() }));
    }
  });
  const started = stream.start();
  console.log("视频流启动: " + started);

  setInterval(() => {
    const s = stream.stats();
    console.log("stats: fps=" + s.fps.toFixed(1) + " frames=" + s.frames +
                " codec=" + s.codec + " hw=" + s.hardware + " err=" + s.error);
  }, 5000);
};

ws.onmessage = (ev) => {
  let msg;
  try { msg = JSON.parse(ev.data); } catch (e) { return; }
  if (msg.type !== "cmd") return;
  const c = msg.cmd;
  // 游戏输入: 相对鼠标 (指针锁定下唯一有效) + 按键 down/up 保持语义
  if (c === "mouseMoveRel") mouseMoveRel(msg.dx, msg.dy);
  else if (c === "keyDown") keyDown(msg.key);
  else if (c === "keyUp") keyUp(msg.key);
  else if (c === "mouseMove") mouseMove(msg.x, msg.y);
};
void 0;
