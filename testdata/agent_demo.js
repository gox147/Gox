// 被控端演示: 连本地中继, 每 250ms 上报一帧 JPEG, 收到指令后驱动本机鼠标键盘。
//
// 运行:
//   go run ./cmd/agent-relay          # 终端 1: 起中继
//   DISPLAY=:0 gox testdata/agent_demo.js   # 终端 2: 被控端 (Linux 需 X server)
//
// 生产部署必须加认证 + wss + 用户授权, 演示代码不做任何鉴权。
import { capabilities, canIUse, screenSize, captureScreen, mouseMove, mouseClick, keyPress } from "gx/agent";

const URL = "ws://127.0.0.1:9000/agent";
const FPS_INTERVAL = 250;

console.log("被控端能力: " + JSON.stringify(capabilities()));
console.log("屏幕: " + JSON.stringify(screenSize()));
if (!canIUse("screen.capture")) {
  console.log("当前平台不支持截屏, 退出");
}

const ws = new WebSocket(URL);

ws.onopen = () => {
  console.log("已连接中继 " + URL);
  setInterval(async () => {
    if (ws.readyState !== 1) return; // OPEN
    try {
      const jpeg = await captureScreen({ format: "jpeg", quality: 60, maxWidth: 1280 });
      ws.send(JSON.stringify({ type: "screen", data: jpeg, ts: Date.now() }));
    } catch (e) {
      console.log("截屏失败: " + e.message);
    }
  }, FPS_INTERVAL);
};

ws.onmessage = (ev) => {
  let msg;
  try {
    msg = JSON.parse(ev.data);
  } catch (e) {
    return;
  }
  if (msg.type !== "cmd") return;
  const c = msg.cmd;
  try {
    if (c === "mouseMove") mouseMove(msg.x, msg.y);
    else if (c === "click") mouseClick(msg.button || "left");
    else if (c === "key") keyPress(msg.key);
    else return;
    ws.send(JSON.stringify({ type: "ack", id: msg.id, ok: true }));
  } catch (e) {
    ws.send(JSON.stringify({ type: "ack", id: msg.id, ok: false, error: e.message }));
  }
};

ws.onclose = (ev) => console.log("连接关闭: " + JSON.stringify({ code: ev.code, reason: ev.reason }));
ws.onerror = (ev) => console.log("连接错误: " + ev.message);
void 0; // 避免 REPL 回显最后一个赋值表达式
