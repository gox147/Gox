// 低延迟二进制串流被控端 (使用 WebSocket.sendBinary, 省 33% 带宽)。
// 与 agent_4k_demo.js 的区别: 视频帧走 BinaryMessage, 控制指令走文本帧。
//
// 运行:
//   go run ./cmd/agent-relay
//   DISPLAY=:0 gox testdata/agent_binary_demo.js
//   gox testdata/agent_binary_viewer.js
import { createVideoStream, screenSize, mouseMoveRel, keyDown, keyUp } from "gx/agent";

const ws = new WebSocket("ws://127.0.0.1:9000/agent");
const SCREEN = screenSize();

ws.onopen = () => {
  console.log("被控端已连接 " + JSON.stringify(SCREEN));
  const stream = createVideoStream({
    width: SCREEN.width, height: SCREEN.height, fps: 30, bitrate: "12M"
  });
  stream.onPacket((b64) => {
    if (ws.readyState === 1) {
      // 关键: sendBinary 在 Go 侧解码 base64 后发 BinaryMessage,
      // 线上省掉 base64 的 33% 膨胀。原有 send(text) 保持不变。
      ws.sendBinary(b64);
    }
  });
  stream.start();
  setInterval(() => {
    const s = stream.stats();
    console.log("fps=" + s.fps.toFixed(1) + " frames=" + s.frames +
                " codec=" + s.codec + " hw=" + s.hardware);
  }, 5000);
};

ws.onmessage = (ev) => {
  let msg;
  try { msg = JSON.parse(ev.data); } catch (e) { return; }
  if (msg.type !== "cmd") return;
  if (msg.cmd === "mouseMoveRel") mouseMoveRel(msg.dx, msg.dy);
  else if (msg.cmd === "keyDown") keyDown(msg.key);
  else if (msg.cmd === "keyUp") keyUp(msg.key);
};
void 0;
