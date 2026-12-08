#!/usr/bin/env python3
"""首帧阶段配对 A/B（T3-5 第二十八批）—— 拿 GOX_STARTUP_PHASE 的采样点做交替测量。

为什么需要它：perf-ab.sh 只能量 `go test` 的微基准；而建窗（X11 往返）这类
**真实 I/O** 的成本只有在进程里、在真窗口上才量得到。GOX_STARTUP_PHASE=1
的探针（docs/performance.md §12.27.1）已经给出了 12 个采样点，缺的只是
"两侧交替取样 + 逐轮胜率"这一层 —— 单边连跑会撞上本沙箱的双峰抖动（§12.26.4）。

用法：
    python3 scripts/bench/coldstart_phase_ab.py --base /tmp/gox-base --cand /tmp/gox-opt
    python3 scripts/bench/coldstart_phase_ab.py --base A --cand B --runs 15 --out r.json

口径（引用数字时必须带上）：
  - 两侧二进制必须是**同一源码不同改动**的产物，都用
    `go build -trimpath -ldflags="-buildid="` 构建（与 perf-ab.sh 的可复现构建一致）；
  - 零点取 gfx 包初始化（见 gfx/startup_phase.go），不含进程 exec 与 Go runtime；
  - 只认采样点齐全的样本，缺一个就整轮报错（不猜、不插值）；
  - 逐轮胜率是判定的一部分：中位差 < 0.05ms 或胜率 ≤ 一半时，结论写"分不出"。
"""
from __future__ import annotations

import argparse
import json
import os
import re
import statistics
import subprocess
import sys
import time

PHASE_RE = re.compile(r"gox-phase\s+\+([\d.]+)ms\s+(\S+)")
NEED = ("mount.enter", "x11.window_sent", "x11.props_done", "mount.create_done", "frame.present_done")


def sample(binp: str, script: str, display: str) -> dict:
    env = dict(os.environ, DISPLAY=display, GOX_STARTUP_PHASE="1")
    p = subprocess.run([binp, script], env=env, capture_output=True, text=True)
    ph = {}
    for line in p.stderr.splitlines():
        m = PHASE_RE.search(line)
        if m:
            ph[m.group(2)] = float(m.group(1))
    missing = [k for k in NEED if k not in ph]
    if missing:
        raise SystemExit("样本缺少采样点 %s（stderr 末尾：%s）" % (missing, p.stderr[-400:]))
    # keymap: 键盘映射那一段（props_done → randr_done）。
    #   第二十八批时它是 GetKeyboardMapping 的往返（~0.23ms）；第二十九批惰性化后
    #   这段只剩两次 PhaseTrace 的时间戳开销（~0.13ms，恒定、不可优化）。
    #   它不是"零"，比较时只看**差值是否与改前一致**，别读成"还有优化空间"。
    # props: "两次 InternAtom 那一段"（window_sent → props_done）
    # create: 整段建窗（mount.enter → create_done）
    # total: 首帧（gfx init → frame.present_done）
    return {
        "keymap": ph["x11.randr_done"] - ph["x11.props_done"],
        "props": ph["x11.props_done"] - ph["x11.window_sent"],
        "create": ph["mount.create_done"] - ph["mount.enter"],
        "total": ph["frame.present_done"],
    }


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--base", required=True, help="对照二进制（改动前）")
    ap.add_argument("--cand", required=True, help="候选二进制（改动后）")
    ap.add_argument("--script", default="scripts/bench/coldstart_gui.js")
    ap.add_argument("--runs", type=int, default=9)
    ap.add_argument("--display", default=os.environ.get("DISPLAY", ""))
    ap.add_argument("--label", default="")
    ap.add_argument("--out", default="")
    a = ap.parse_args()
    if not a.display:
        raise SystemExit("需要 --display 或 DISPLAY（真实窗口口径；用 Xvfb 起一个）")

    s = {"base": [], "cand": []}
    for _ in range(a.runs):
        s["base"].append(sample(a.base, a.script, a.display))
        s["cand"].append(sample(a.cand, a.script, a.display))

    rows = {}
    print("-------------------------------------------------------------------")
    for k in ("keymap", "props", "create", "total"):
        x = statistics.median(v[k] for v in s["base"])
        y = statistics.median(v[k] for v in s["cand"])
        wins = sum(1 for p, q in zip(s["base"], s["cand"]) if q[k] < p[k])
        rows[k] = {"base_ms": x, "cand_ms": y, "delta_ms": y - x,
                   "delta_pct": (y / x - 1) * 100, "cand_faster_rounds": wins}
        verdict = "分不出" if abs(y - x) < 0.05 or wins <= a.runs // 2 else "候选胜"
        print("%-7s base=%7.3fms cand=%7.3fms  Δ=%+.3fms (%+.2f%%)  胜=%d/%d  %s"
              % (k, x, y, y - x, rows[k]["delta_pct"], wins, a.runs, verdict))
    print("-------------------------------------------------------------------")

    doc = {
        "tool": "coldstart_phase_ab.py",
        "generated_at": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "label": a.label,
        "base_bin": a.base,
        "cand_bin": a.cand,
        "runs": a.runs,
        "display": a.display,
        "phases": rows,
        "method": "GOX_STARTUP_PHASE=1 采样点外部解析，两侧交替取样，取中位并按轮比较胜负",
        "note": "零点为 gfx 包初始化，不含进程 exec 与 Go runtime；与 coldstart.sh 的进程级 wall 口径不可混用",
        "samples": s,
    }
    if a.out:
        with open(a.out, "w", encoding="utf-8") as f:
            json.dump(doc, f, ensure_ascii=False, indent=2)
            f.write("\n")
        print("结果: %s" % a.out)
    return 0


if __name__ == "__main__":
    sys.exit(main())
