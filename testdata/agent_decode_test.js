// 验证 createImageDecoder 在真实 Gox VM 环境下的回调链路 (无 GUI, 便于自动化)。
// 用本地生成的 H.264 码流喂解码器, 验证 onFrame 收到 ImageData 且尺寸正确。
// 运行: ./gox testdata/agent_decode_test.js
import { createImageDecoder, encoderInfo, screenSize, createVideoStream } from "gx/agent";

const W = 640, H = 360;
console.log("[test] 开始解码回调链路验证 " + W + "x" + H);

const dec = createImageDecoder({ width: W, height: H });
let frames = 0;
let firstDataLen = 0;
let dims = "";

dec.onFrame((img) => {
  frames++;
  if (frames === 1) {
    firstDataLen = img.data.length;
    dims = img.width + "x" + img.height;
  }
});
dec.start();
console.log("[test] decoder.start() ok, stats=" + JSON.stringify(dec.stats()));

// 直接用 ffmpeg 生成一段 H.264 太重, 这里改为: 由被控端 createVideoStream
// 抓 Xvfb 屏幕产生真实码流, 喂给同一个进程内的 decoder。
const stream = createVideoStream({ width: W, height: H, fps: 15, bitrate: "500k" });
stream.onPacket((b64) => {
  dec.write(b64);                       // H.264 包 -> decoder
});
stream.start();
console.log("[test] video stream started");

let ticks = 0;
const timer = setInterval(() => {
  ticks++;
  const s = dec.stats();
  if (frames > 0 && ticks >= 6) {
    console.log("[test] ✓ 回调收到 " + frames + " 帧, 首帧 data.length=" + firstDataLen +
                " dims=" + dims + " decStats.frames=" + s.frames);
    clearInterval(timer);
    stream.stop();
    dec.stop();
    const ok = (firstDataLen === W * H * 4) && (dims === W + "x" + H) && frames >= 1;
    console.log("[test] " + (ok ? "PASS" : "FAIL"));
  } else if (ticks >= 40) {
    console.log("[test] FAIL 超时: frames=" + frames + " err=" + s.error);
    clearInterval(timer);
    stream.stop();
    dec.stop();
  }
}, 100);
void 0;
