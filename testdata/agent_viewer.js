// 控制端演示: 连中继 /view, 统计收到的截屏帧并周期性下发鼠标指令。
// 运行: gox testdata/agent_viewer.js  (需先起 relay 与 agent_demo)
const ws = new WebSocket("ws://127.0.0.1:9000/view");
let frames = 0;
let totalBytes = 0;
let seq = 0;

ws.onopen = () => {
  console.log("[viewer] 已连接");
  setInterval(() => {
    seq++;
    const x = 100 + (seq * 17) % 400;
    const y = 80 + (seq * 11) % 300;
    ws.send(JSON.stringify({ type: "cmd", id: seq, cmd: "mouseMove", x: x, y: y }));
    if (seq % 5 === 0) ws.send(JSON.stringify({ type: "cmd", id: seq + 1000, cmd: "click", button: "left" }));
  }, 1000);
};

ws.onmessage = (ev) => {
  let msg;
  try { msg = JSON.parse(ev.data); } catch (e) { return; }
  if (msg.type === "screen") {
    frames++;
    totalBytes += msg.data.length;
    if (frames % 10 === 0) {
      console.log("[viewer] 收到 " + frames + " 帧, 平均 " + Math.round(totalBytes / frames) + " base64 字符/帧");
    }
  } else if (msg.type === "ack") {
    console.log("[viewer] ack " + msg.id + " ok=" + msg.ok);
  }
};

ws.onerror = (ev) => console.log("[viewer] 错误: " + ev.message);
ws.onclose = (ev) => console.log("[viewer] 关闭 code=" + ev.code);
void 0; // 避免 REPL 回显最后一个赋值表达式
