// 低延迟二进制串流控制端: 收 BinaryMessage 视频帧, 发文本控制指令。
// 运行: gox testdata/agent_binary_viewer.js
const ws = new WebSocket("ws://127.0.0.1:9000/view");
let frames = 0, bytes = 0, seq = 0;

ws.onopen = () => {
  console.log("[viewer] 已连接 (二进制模式)");
  setInterval(() => {
    seq++;
    ws.send(JSON.stringify({ type: "cmd", id: seq, cmd: "mouseMoveRel", dx: 8, dy: -3 }));
  }, 50); // 20Hz 输入
};

ws.onmessage = (ev) => {
  if (ev.binary) {
    // ev.data 是解码后的视频字节 (H.264 Annex-B)。
    // 当前 demo 只统计; 真正显示需要宿主层 H.264 解码显示能力。
    frames++;
    bytes += ev.data.length;
    if (frames % 30 === 0) {
      console.log("[viewer] 帧=" + frames + " 平均=" + Math.round(bytes / frames) + " B/帧" +
                  " 带宽=" + (bytes * 10 / 1024).toFixed(1) + " KB/s (二进制, 无 base64 膨胀)");
    }
  }
};
ws.onerror = (ev) => console.log("[viewer] 错误: " + ev.message);
ws.onclose = (ev) => console.log("[viewer] 关闭 code=" + ev.code);
void 0;
