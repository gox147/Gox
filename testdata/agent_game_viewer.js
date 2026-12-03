// 游戏远程控制 · 控制端完整演示 —— 真正显示画面 + 发送游戏输入。
//
// 链路: 被控端 createVideoStream() 推 H.264(base64) -> 中继 /view -> 本脚本
//       -> createImageDecoder() 解成 RGBA -> canvas.putImageData() 显示。
//       同时 20Hz 发送相对鼠标与按键 down/up (FPS 指针锁定手感)。
//
// 运行:
//   go run ./cmd/agent-relay                        # 终端 1: 中继
//   DISPLAY=:0 ./gox testdata/agent_4k_demo.js       # 终端 2: 被控端 (Xvfb/真实屏)
//   ./gox testdata/agent_game_viewer.js              # 终端 3: 本控制端
//
// 说明: 被控端默认按屏幕原生尺寸推流。若分辨率与本 viewer 的 VW/VH 不一致,
//       putImageData 会按左上角对齐裁切 —— 生产应做缩放, 这里以原生尺寸演示。
import { createSignal } from "gx/solid";
import { h, render } from "gx/gfx";
import { createImageDecoder } from "gx/agent";

const VW = 1280, VH = 720;              // 画布尺寸 (与被控端推流尺寸一致)
const URL = "ws://127.0.0.1:9000/view";

// frame 信号: 每收到一帧 RGBA 就更新, onDraw 读到依赖后自动重绘画布。
// stat 信号: 状态文本, 由 onDraw 用 drawText 画到画布左上角。
const [frame, setFrame] = createSignal(null);
const [stat, setStat] = createSignal("连接中...");
let decoded = 0, netFrames = 0, netBytes = 0;

const decoder = createImageDecoder({ width: VW, height: VH });
decoder.onFrame((img) => {
  // img = {width, height, data: Uint8ClampedArray}, 由 gx/agent 解码管线产出。
  decoded++;
  setFrame(img);                       // 触发 onDraw 重绘
  if (decoded <= 3) console.log("[viewer] 收到解码帧 #" + decoded + " dataLen=" + img.data.length);
  if (decoded % 60 === 0) {
    const s = decoder.stats();
    setStat("解码=" + decoded + " 网络=" + netFrames +
            " 均=" + Math.round(netBytes / Math.max(1, netFrames)) + "B" +
            " dec帧=" + s.frames);
  }
});
decoder.start();

// 画布: onDraw 里读 frame()/stat() 信号 -> 有新帧时 putImageData 刷新像素。
const screen = h("canvas", {
  width: VW, height: VH, background: "#000000",
  onDraw: (ctx) => {
    const img = frame();
    if (img) ctx.putImageData(img, 0, 0);
    // 状态叠字 (半透明底 + 文字)
    ctx.fillRect(0, 0, 380, 20, "#000000aa");
    ctx.drawText(stat(), 4, 4, 12, "#00ff66");
  },
});

render(
  h("column", { gap: 8, padding: 8 },
    h("text", { font: 16, color: "#111111" }, "游戏远程控制 · 控制端"),
    h("text", { font: 12, color: "#666666" }, "H.264 解码 -> putImageData 实时显示; 20Hz 相对鼠标 + 按键保持"),
    screen,
  ),
  { title: "游戏远程控制 · Viewer", width: VW + 20, height: VH + 90 },
);

// ---- WebSocket: 收视频 + 发游戏输入 ----
const ws = new WebSocket(URL);
let seq = 0;
ws.onopen = () => {
  setStat("已连接, 等待 H.264 视频帧...");
  // 20Hz 高频输入: 相对鼠标 (指针锁定有效) + 按键保持
  setInterval(() => {
    if (ws.readyState !== 1) return;
    seq++;
    ws.send(JSON.stringify({ type: "cmd", cmd: "mouseMoveRel", dx: 6, dy: -2 }));
    if (seq === 1) ws.send(JSON.stringify({ type: "cmd", cmd: "keyDown", key: "w" }));
    if (seq === 30) ws.send(JSON.stringify({ type: "cmd", cmd: "keyUp", key: "w" }));
  }, 50);
};
ws.onmessage = (ev) => {
  let msg;
  try { msg = JSON.parse(ev.data); } catch (e) { return; }
  if (msg.type === "h264" && msg.data) {
    netFrames++;
    netBytes += msg.data.length;
    if (netFrames <= 3) console.log("[viewer] 收到 H.264 包 #" + netFrames + " b64Len=" + msg.data.length);
    decoder.write(msg.data);           // base64 -> gx/agent -> ffmpeg -> RGBA
  }
};
ws.onerror = (ev) => setStat("WebSocket 错误: " + ev.message);
ws.onclose = (ev) => setStat("WebSocket 关闭 code=" + ev.code);
void 0;
