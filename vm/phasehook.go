package vm

// ===== 入口求值的阶段计时钩子 (T3-5 第三十批, 2026-12-09 夜批) =====
//
// 背景: 首帧探针 (gfx.PhaseTrace) 的第一个采样点是 `mount.enter`, 也就是脚本里
// 第一次调用 render() 的时刻。但 §12.32 的台账显示 "首帧总量" 在 19~21ms 而
// 建窗+布局+绘制+上屏只占 ~3.5ms —— 剩下 13~16ms **全在 mount.enter 之前**,
// 而那一段此前只有一个总数: 读文件 / 编译 / 装全局 / 执行入口 四件事混在一起,
// 无法判断该动哪一件。
//
// 本钩子让 vm 包在入口求值的关键边界上报时刻, 由 CLI 边界接到 gfx.PhaseTrace
// 上 —— 不在 vm 里 import gfx (那会形成 vm→gfx 与 gfx 测试→vm 的环, 也会把
// "计时" 这种宿主关注点塞进引擎)。
//
// 纪律:
//  1. 默认 nil: 没设置时 phaseMark 是一次 nil 判断, 内联后只剩一条比较指令。
//  2. 只在**入口求值**路径打点 (scripts/模块的首次装载), 不在热路径上打点。
//  3. 打点的名字沿用 gfx 的 "域.动作" 形式, 便于与 x11./frame. 前缀并排看。

// phaseHook 是阶段计时钩子。只在启动期由单线程设置一次; 之后只读。
var phaseHook func(string)

// SetPhaseHook 安装阶段计时钩子 (传 nil 卸载)。
//
// 只应在进程启动、跑用户代码之前调用一次 —— 本包不为并发修改加锁, 因为
// 计时钩子的语义就是 "启动期一次性装配", 支持运行期热插拔只会让热路径多一次
// atomic 读, 收益为零。
func SetPhaseHook(f func(string)) { phaseHook = f }

// phaseMark 在钩子已安装时上报一个阶段点。
func phaseMark(name string) {
	if phaseHook != nil {
		phaseHook(name)
	}
}
