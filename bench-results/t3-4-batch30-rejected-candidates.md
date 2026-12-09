# [T3-4] 第三十批候选：三条全部被数字否掉（2026-12-09 夜批）

本轮按 §12.33.5 点名的方向试了三个候选，**全部被同机 A/B 否掉**，因此没有代码改动入库 ——
这份文件留下候选形态、判据与复现方式，避免下一个人重走。

口径：`scripts/bench/fib28.js`，同机交替 16 轮（布局对照 12 轮），
基线 = `1222149` 干净树构建，两侧同为 `-trimpath -ldflags="-buildid="`，
脚本 `scripts/bench/ab_alternate.py`。A/A 噪声底 **+0.73%（5/16）**。

| 候选 | 中位差 | 胜轮 | 判定 | 原始档 |
|---|---:|---:|---|---|
| 1 取指融合（一次切片定界取代两次解码调用） | +13.38% | 0/16 | 否 | `t3-4-batch30-ab-fetch-fusion.json` |
| 2 去掉主循环每指令 3 次 `dbg*` store | +3.96% | 1/16 | 否 | `t3-4-batch30-ab-drop-dbg-stores.json` |
| 3 循环头提升 `ins := frame.Instructions` | +2.61% | 1/16 | 否 | `t3-4-batch30-ab-hoist-insn.json` |
| 对照 只多一个**从未被调用**的函数文件 | +1.34% | 2/12 | 噪声标定 | `t3-4-batch30-ab-layout-control.json` |

## 候选 1：取指融合（最值得记的一个）

```go
// 旧：两条独立解码，各自判界
op := bytecode.ReadOpcode(frame.Instructions, frame.PC)
operand := bytecode.ReadOperand(frame.Instructions, frame.PC+1)

// 候选：一次切片定界，之后 w[0..2] 是常量下标
if uint(pc)+uint(bytecode.InstructionSize) <= uint(len(ins)) {
    w := ins[pc : pc+bytecode.InstructionSize : pc+bytecode.InstructionSize]
    return bytecode.Opcode(w[0]), uint16(w[1])<<8 | uint16(w[2])
}
```

形态验证都过了：`go build -gcflags='-m=1'` 报 `can inline fetchOp`；
`-gcflags='-d=ssa/check_bce/debug=1'` 只剩**一次** `Found IsSliceInBounds`。
也就是说"每条指令少 4 次判界"是真的 —— 实测却慢 13.38%，0/16 轮胜。

结论与 §12.26.4 一致：这个循环的耗时由工具链的寄存器分配与代码布局决定，
源码级"更少指令"不保证更快；`-gcflags='-m'` + BCE 报告只能证明"形态如你所想"，
不能证明"更快"。任何改动仍然只有同机 A/B 说话。

## 候选 2：去掉每指令 3 次诊断 store

`vm.dbgOp/dbgPC/dbgFrames` 只在 `GOX_PANIC_TRACE` 的 panic dump 里读，却是每条指令写一次。
改成 panic 时按当前帧现算（`frame.PC - InstructionSize`）后实测 **+3.96%**。
推测与"删除字段改变 VM 结构体偏移 + 代码布局"有关（对照实验显示仅多一个未被调用的
函数就值 1.34%），但**没有证据**能把两者分开，所以按"改动无收益"处理，字段保留。

## 候选 3：循环头提升指令切片

`ins := frame.Instructions` 提到循环头，两个 `len(frame.Instructions)` 复用同一份切片头：
+2.61%，1/16。多一个跨 switch 存活的局部变量，寄存器压力上升。

## 复现

```bash
git worktree add /tmp/gox-b0-wt 1222149
(cd /tmp/gox-b0-wt && go build -trimpath -ldflags="-buildid=" -o /tmp/gox-b0 ./cmd/gox)
cp /tmp/gox-b0 /tmp/gox-b0c
python3 scripts/bench/ab_alternate.py --rounds 16 --label aa /tmp/gox-b0 /tmp/gox-b0c   # 噪声底
# 候选二进制按本文 diff 自行构建后同样跑一遍
```

注：`/tmp/ab.py` 是本文写作时的临时脚本，入库版为 `scripts/bench/ab_alternate.py`。
