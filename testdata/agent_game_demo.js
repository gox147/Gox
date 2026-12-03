// 游戏向被控端: 30fps 帧率上限 + 相对鼠标 + 低延迟输入。
//
// 与 agent_demo.js 的区别:
//   - 帧: q50 / 960px -> 实测 ~11ms 编码, 留足网络与显示预算
//   - 输入: 用 mouseMoveRel 而非绝对坐标 (FPS 指针锁定必需)
//   - 不调 flushInput: 输入 fire-and-forget, 热路径不花 round-trip
//
// 运行: DISPLAY=:0 gox testdata/agent_game_demo.js
import { capabilities, screenSize, captureScreen, mouseMoveRel, mouseClick, mouseDown, mouseUp, keyDown, keyUp } from "gx/agent";

const URL = "ws://127.0.0.1:9000/agent";
const FRAME_MS = 33; // ~30fps 上限
const held = new Set();

console.log("游戏被控端能力: " + JSON.stringify(capabilities()));
console.log("屏幕: " + JSON.stringify(screenSize()));

const ws = new WebSocket(URL);

ws.onopen = () => {
  console.log("游戏会话已连接");
  setInterval(async () => {
    if (ws.readyState !== 1) return;
    const jpeg = await captureScreen({ format: "jpeg", quality: 50, maxWidth: 960 });
    ws.send(JSON.stringify({ type: "screen", data: jpeg, mode: "game", ts: Date.now() }));
  }, FRAME_MS);
};

ws.onmessage = (ev) => {
  let msg;
  try { msg = JSON.parse(ev.data); } catch (e) { return; }
  if (msg.type !== "cmd") return;
  const c = msg.cmd;
  // 输入热路径: 立即执行, 不等待/不确认。所有调用走 fire-and-forget。
  if (c === "look") {
    mouseMoveRel(msg.dx || 0, msg.dy || 0);
  } else if (c === "click") {
    mouseClick(msg.button || "left");
  } else if (c === "down") {
    if (!held.has(msg.key)) { keyDown(msg.key); held.add(msg.key); }
  } else if (c === "up") {
    if (held.has(msg.key)) { keyUp(msg.key); held.delete(msg.key); }
  } else if (c === "tap") {
    keyDown(msg.key); keyUp(msg.key);
  }
  // 游戏指令不做 ack —— 省一个回包, 降低控制端等待。
};

ws.onclose = (ev) => console.log("会话关闭 code=" + ev.code);
ws.onerror = (ev) => console.log("会话错误 " + ev.message);
void 0;
