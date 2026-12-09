# T3-4 第三十三批 / T3-5 第三十一批 —— 2026-12-10 夜批（执行窗口 04:00）

结论与判据见 `docs/performance.md` §12.37（超指令）与 §12.38（RandR 结论随连接）。

## 一句话结论

| 线 | 改动 | 数字 | 判定 |
|---|---|---|---|
| 引擎热点（r23et6 相邻的 T3-4 线） | 超指令「存储自消配对 POP」，**默认关**（`GOX_SUPERINSN=1`） | props_hot −1.6%（16/20）、calls_hot −0.2%（8/20） | **分不出**；calls_hot 的 A/A 自噪声 +2.85% |
| 冷启动（r23et6） | RandR 可用性结论从包级 map 挪到 surface（随连接消亡） | 建窗段 +5.15%（7/15） | **分不出**；往返条数仍是 2 |

两条都不作为"性能提升"对外引用。超指令的价值是**闸门**（先立后改）；RandR 的价值是
**正确性 + 泄漏面**（负向复核：旧实现下 `TestWindowCreateRandRPendingDrop` 红）。

## 文件

- `aa-*.json` —— A/A 噪声底（同一二进制两份）
- `ab-*.json` / `ba-*-swapped.json` —— 角色对调 A/B（候选 vs 基线）
- `self-aa-*.json` —— 开关关着时的 A/A
- `toggle-aa-*.json` —— 开关开到两侧的 A/A（calls_hot 噪声底 2.85% 的来源）
- `toggle-*.json` —— 同一二进制 关 vs 开
- `bench-default-20261210.json` —— 默认口径的 gox/node/goja 对比（**引用必须附「纯解释器 vs JIT」免责说明**）

## 复现

```bash
go test ./vm/ -run 'TestSuperInsn' -count=1 -v
Xvfb :98 -screen 0 1024x768x24 &
DISPLAY=:98 go test ./gfx/x11/ -run 'TestRandr|TestWindowCreate|TestKeymap' -count=1 -v
go build -trimpath -ldflags="-buildid=" -o /tmp/gox-x ./cmd/gox
GOX_SUPERINSN=1 python3 scripts/bench/ab_swapped.py scripts/bench/props_hot.js /tmp/gox-x /tmp/gox-x aa 10
GOX_SUPERINSN=1 python3 scripts/bench/ab_swapped.py scripts/bench/props_hot.js /tmp/ab/head /tmp/gox-x ab 10
python3 scripts/bench/coldstart_phase_ab.py --base /tmp/ab/head --cand /tmp/gox-x --runs 15 --display :98
```
