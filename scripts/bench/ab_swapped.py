#!/usr/bin/env python3
"""角色对调 A/B（T3-4 第三十二批，2026-12-10）—— 本机测量协议的修正版。

为什么需要它（踩过的坑，必须写在工具头部）：
    `ab_alternate.py` 的 A/A 对照在本机能测出 −5.3% / +6.4% 的**假差异**，
    且把两个二进制路径互换后符号翻转 —— 偏差来自"同一路径总是先跑/后跑"，
    不是来自二进制内容。`ab_alternate.py` 的 docstring 假定"交替采样即可
    消除机器漂移"，这条假定在本机的长跑负载（>1s）上不成立。

本工具的对策：
  1. 每一段样本后 fsync：把写盘成本算进本次，而不是压到下一次；
  2. 两侧各做一次顺序对调（A→B 与 B→A 两轮），取两轮中位差的均值；
  3. **调用方必须再跑一次"角色互换"**（把 base 与 cand 位置对调），
     两次 delta_mean 符号相反且幅度相近才算"候选真快/真慢"，否则是噪声。
     本批所有结论都按这条纪律出，样张见 bench-results/t3-4-batch32-*。

用法:
    python3 scripts/bench/ab_swapped.py <script.js> <binA> <binB> <label> [rounds]
    python3 scripts/bench/ab_swapped.py <script.js> <binB> <binA> <label>-swapped [rounds]

口径说明: 只测"进程墙钟"，脚本自己负责打印结果行；不含 pprof / 相位探针开销。
"""
import json, os, statistics, subprocess, sys, time

def run(b, s):
    t0 = time.perf_counter()
    p = subprocess.run([b, s], capture_output=True)
    dt = (time.perf_counter() - t0) * 1000.0
    os.sync()               # 写盘成本归本次
    if p.returncode != 0:
        raise SystemExit(f"{b} failed: {p.stderr[:300]!r}")
    return dt

def session(a, b, script, rounds, order):
    sn = {"a": [], "b": []}
    seq = ("a", "b") if order == "ab" else ("b", "a")
    bins = {"a": a, "b": b}
    for _ in range(rounds):
        for k in seq:
            sn[k].append(run(bins[k], script))
    return sn

def main():
    script, a, b, label = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4]
    rounds = int(sys.argv[5]) if len(sys.argv) > 5 else 6
    run(a, script); run(b, script)
    ab = session(a, b, script, rounds, "ab")
    ba = session(a, b, script, rounds, "ba")
    med = lambda s: statistics.median(s)
    dab = med(ab["b"]) / med(ab["a"]) - 1
    dba = med(ba["b"]) / med(ba["a"]) - 1
    wins = sum(1 for x, y in zip(ab["a"] + ba["a"], ab["b"] + ba["b"]) if y < x)
    total = 2 * rounds
    out = {"label": label, "script": script, "rounds_each_order": rounds,
           "a_median": round(med(ab["a"] + ba["a"]), 1), "b_median": round(med(ab["b"] + ba["b"]), 1),
           "delta_ab_pct": round(dab * 100, 2), "delta_ba_pct": round(dba * 100, 2),
           "delta_mean_pct": round((dab + dba) / 2 * 100, 2),
           "b_faster_rounds": f"{wins}/{total}"}
    print(json.dumps(out, ensure_ascii=False, indent=2))
    json.dump(out, open(f"/tmp/abpa-{label}.json", "w"), ensure_ascii=False, indent=2)

main()
