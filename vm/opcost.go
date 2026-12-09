package vm

import (
	"fmt"
	"os"
	"sort"
	"sync/atomic"

	"github.com/14752222/Gox/bytecode"
)

// opcode 成本尺子 (T3-4 第三批的前置)。
//
// 为什么需要它: pprof 只能给出函数级 flat 成本 (`runFrom` 33%~38%), 无法回答
// "到底是哪条 opcode 贵" —— 而 `runFrom` 是一个 2 千行的 switch, 盲改等于赌。
// 本文件提供一个**只在显式开启时**才计数的逐 opcode 计数器, 用来产出
// "份额 + 每指令平均成本" 两张表, 让下一批的改动有靶子、有验收口径。
//
// 计费口径 (必须诚实写在数字旁边):
//   - 计数本身是 atomic.AddUint64, 每条指令 2 次原子加, 会**压平**快慢差距:
//     真实昂贵指令的份额被系统性低估, 便宜的被执行得更贵。
//     所以本表只用于「排序与量级」, 不用于「精确份额」。
//   - 份额 = 该 opcode 执行的指令条数 / 总指令条数; 单次成本用**同一进程**的
//     墙钟时间除以总条数得到"平均每条指令"成本, 再用 Top opcode 的份额做投影。
//
// 关闭时开销: 一次 atomic.Bool.Load + 一次可预测分支, 默认关闭。

// opProfileOn 由 CLI 边界打开 (见 EnableOpcodeProfile)。
var opProfileOn atomic.Bool

// opCounts 以 opcode 原值索引 (Opcode 是 byte, 取值稀疏到 0xFA)。
var opCounts [256]uint64

// opCountTotal 是总指令条数, 用作份额分母 (含未在 opcodeNames 中登记的取值)。
var opCountTotal uint64

// OpcodeProfileBuilt 报告本二进制是否带 `-tags opcost` 构建。
// 不带时所有计数 API 可用但恒为零 —— CLI 侧据此给出提示而不是静默空表。
func OpcodeProfileBuilt() bool { return opcostBuilt }

// EnableOpcodeProfile 打开逐 opcode 计数。
func EnableOpcodeProfile() { opProfileOn.Store(true) }

// OpcodeProfileEnabled 报告计数是否打开。
func OpcodeProfileEnabled() bool { return opProfileOn.Load() }

// ResetOpcodeProfile 清零计数 (测试与多次跑批之间用)。
func ResetOpcodeProfile() {
	for i := range opCounts {
		atomic.StoreUint64(&opCounts[i], 0)
	}
	atomic.StoreUint64(&opCountTotal, 0)
}

// OpcodeSample 是单个 opcode 的采样结果。
type OpcodeSample struct {
	Name  string  `json:"name"`
	Op    byte    `json:"op"`
	Count uint64  `json:"count"`
	Share float64 `json:"share"` // 0~1
}

// OpcodeProfile 是整表快照。
type OpcodeProfile struct {
	Total   uint64         `json:"total"`
	Samples []OpcodeSample `json:"samples"` // 按 Count 降序
}

// SnapshotOpcodeProfile 返回当前计数快照 (只含 count > 0 的项)。
func SnapshotOpcodeProfile() OpcodeProfile {
	total := atomic.LoadUint64(&opCountTotal)
	samples := make([]OpcodeSample, 0, 32)
	for i := 0; i < 256; i++ {
		c := atomic.LoadUint64(&opCounts[i])
		if c == 0 {
			continue
		}
		name := bytecode.Opcode(i).Name()
		if name == "UNKNOWN" {
			// 未登记取值也要出现, 否则"总和与份额不符"会被当成 bug。
			name = fmt.Sprintf("UNKNOWN_0x%02X", i)
		}
		var share float64
		if total > 0 {
			share = float64(c) / float64(total)
		}
		samples = append(samples, OpcodeSample{Name: name, Op: byte(i), Count: c, Share: share})
	}
	sort.Slice(samples, func(a, b int) bool {
		if samples[a].Count != samples[b].Count {
			return samples[a].Count > samples[b].Count
		}
		return samples[a].Name < samples[b].Name
	})
	return OpcodeProfile{Total: total, Samples: samples}
}

// DumpOpcodeProfile 把快照打到 w (供 CLI 在脚本结束时输出)。
// topN <= 0 表示全部输出。
func DumpOpcodeProfile(w *os.File, topN int) error {
	p := SnapshotOpcodeProfile()
	if _, err := fmt.Fprintf(w, "gox-opcost total=%d ops=%d\n", p.Total, len(p.Samples)); err != nil {
		return err
	}
	for i, s := range p.Samples {
		if topN > 0 && i >= topN {
			break
		}
		if _, err := fmt.Fprintf(w, "gox-opcost %-22s %10d %7.2f%%\n", s.Name, s.Count, s.Share*100); err != nil {
			return err
		}
	}
	return nil
}

// opcodeTick 是解释循环里的计费点: 只在 profile 打开时被调用。
// 单独成函数是为了让 runFrom 的热路径只多一次 atomic.Bool 读 + 一次 call。
func opcodeTick(op bytecode.Opcode) {
	atomic.AddUint64(&opCounts[byte(op)], 1)
	atomic.AddUint64(&opCountTotal, 1)
}
