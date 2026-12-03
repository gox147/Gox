// 4K 视频流控制端演示: 连中继 /view, 统计 H.264 包并发送相对鼠标 + 按键指令。
// 运行: gox testdata/agent_4k_viewer.js
const ws = new WebSocket("ws://127.0.0.1:9000/view");
let packets = 0, bytes = 0, seq = 0;

ws.onopen = () => {
  console.log("[viewer] 已连接");
  setInterval(() => {
    seq++;
    // FPS 游戏风格: 相对位移 + 按住 W 键
    ws.send(JSON.stringify({ type: "cmd", id: seq, cmd: "mouseMoveRel", dx: 8, dy: -3 }));
    if (seq === 1) ws.send(JSON.stringify({ type: "cmd", id: seq + 1000, cmd: "keyDown", key: "w" }));
    if (seq === 20) ws.send(JSON.stringify({ type: "cmd", id: seq + 1000, cmd: "keyUp", key: "w" }));
  }, 100);
};

ws.onmessage = (ev) => {
  let msg;
  try { msg = JSON.parse(ev.data); } catch (e) { return; }
  if (msg.type === "h264") {
    packets++;
    bytes += msg.data.length;
    if (packets % 30 === 0) {
      console.log("[viewer] H.264 包=" + packets + " 平均=" + Math.round(bytes / packets) + " B/包" +
                  " 估算=" + (bytes * 10 / packets / 1024).toFixed(1) + " KB/s");
    }
  }
};
ws.onerror = (ev) => console.log("[viewer] 错误: " + ev.message);
ws.onclose = (ev) => console.log("[viewer] 关闭 code=" + ev.code);
void 0;
