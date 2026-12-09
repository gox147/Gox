#!/usr/bin/env python3
"""同机交替 A/B: 每轮里每个二进制各跑一次, 取中位 + 逐轮胜负。

为什么不用 `time` 取平均: 解释器耗时的分布是右偏的 (偶发 GC / 抢占 / 页错误),
平均数被长尾拖走; 更要紧的是**同机漂移** —— 机器负载随时间变化, 先跑 A 再跑 B
会把漂移算成候选的收益。交替采样 + 逐轮比胜负, 是唯一不依赖"机器静止"的读法
(与 docs/performance.md §12.26 的口径一致)。

先跑一组 A/A (同一个二进制复制一份当"候选") 标定噪声底: 本机约 ±1%;
候选的中位差小于噪声底、或胜轮接近一半时, 结论是"分不出", 不是"略快"。

用法:
    python3 scripts/bench/ab_alternate.py --rounds 16 --label cand /tmp/gox-base /tmp/gox-cand
    python3 scripts/bench/ab_alternate.py --script scripts/bench/fib28.js BASE CAND

输出: stdout 一份 JSON + 写到 /tmp/ab-<label>.json 存档。
"""
import json
import statistics
import subprocess
import sys
import time

DEFAULT_SCRIPT = "scripts/bench/fib28.js"


def run_once(binary, script):
    t0 = time.perf_counter()
    p = subprocess.run([binary, script], capture_output=True)
    dt = (time.perf_counter() - t0) * 1000.0
    if p.returncode != 0:
        raise SystemExit(f"{binary} failed: {p.stderr[:400]!r}")
    return dt


def main():
    args = sys.argv[1:]
    rounds, script, label = 16, DEFAULT_SCRIPT, "ab"
    bins = []
    i = 0
    while i < len(args):
        a = args[i]
        if a == "--rounds":
            rounds = int(args[i + 1]); i += 2
        elif a == "--script":
            script = args[i + 1]; i += 2
        elif a == "--label":
            label = args[i + 1]; i += 2
        elif a in ("-h", "--help"):
            print(__doc__); return
        else:
            bins.append(a); i += 1
    if len(bins) < 2:
        raise SystemExit("need >= 2 binaries (first is the reference)")

    for b in bins:  # 预热: 页缓存 / 二进制都进内存, 别让第一轮吃冷启动
        run_once(b, script)

    samples = {b: [] for b in bins}
    for _ in range(rounds):
        for b in bins:
            samples[b].append(run_once(b, script))

    med = {b: statistics.median(v) for b, v in samples.items()}
    ref = bins[0]
    out = {"label": label, "script": script, "rounds": rounds, "bins": {}}
    for b in bins:
        entry = {
            "median_ms": round(med[b], 3),
            "min_ms": round(min(samples[b]), 3),
            "p25_ms": round(statistics.quantiles(samples[b], n=4)[0], 3),
            "samples_ms": [round(x, 3) for x in samples[b]],
        }
        if b != ref:
            entry["wins_vs_ref"] = f"{sum(1 for x, y in zip(samples[b], samples[ref]) if x < y)}/{rounds}"
            entry["delta_pct_vs_ref"] = round((med[b] - med[ref]) / med[ref] * 100, 2)
        out["bins"][b] = entry

    print(json.dumps(out, indent=2, ensure_ascii=False))
    with open(f"/tmp/ab-{label}.json", "w") as f:
        json.dump(out, f, indent=2, ensure_ascii=False)


if __name__ == "__main__":
    main()
