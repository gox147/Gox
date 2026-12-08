package main

// ===== 工作树"真脏"判定：把跑批产物与源码改动分开 (T3-5 第二十八批) =====
//
// 问题:`gox version` 的 release 档与结果 JSON 的 vcs_modified 是**判据输入**
// (脏树产出的二进制不能当 A/B 基准)。但本仓有一类"看起来脏、其实是测量痕迹"
// 的东西:
//
//   - `make` 式用法下 bench-results/ 有入库的历史归档, 也有每次跑批新落的
//     时间戳 JSON。后者不进 git 树, 于是 `git status --porcelain` 里永远有
//     `?? bench-results/coldstart-process-<时间>.json` —— **跑一次基准本身**
//     就让下一次构建变成"脏树"。这不是代码改了。
//
// 处置(vcs.modified=true 时才会调用, 干净树不付任何代价):
//
//	workingTreeState()  →  (真脏?, 被豁免的产物条目)
//	  真脏  = 已跟踪文件有改动/删除, 或出现**未登记**的新文件;
//	  豁免  = 只认 untrackedArtifacts 里明确登记的位置(目前只有
//	          bench-results/*.json), 其余一律算真脏。
//
// 豁免必须**打出来**(不能静默), 否则下一次真脏也会被当成"产物噪音"忽略。
// 拿不到 git(不在仓库里 / 没有 git) 时返回"按脏处理" —— 宁可保守。

import (
	"os/exec"
	"path/filepath"
	"strings"
)

// untrackedArtifacts 是允许"存在但不影响 dirty 判定"的产物位置。
//
// 加一项的条件: 必须是跑批/构建产物, 且其质量由别的闸门保证
// (bench-results 由 check-bench / check-coldstart 判)。
var untrackedArtifacts = []struct {
	dir    string // 相对仓库根; 空 = 只按后缀匹配
	suffix string
	why    string
}{
	{"bench-results", ".json", "跑批产物: 每次基准新落一份时间戳 JSON, 只有精选项入库"},
}

// isIgnoredArtifact 判断一个 porcelain 条目是否属于"允许的未跟踪产物"。
// 只认 `?? ` 条目 —— ` M ` / ` D ` 等已跟踪文件的改动一律返回 false。
func isIgnoredArtifact(line string) bool {
	if !strings.HasPrefix(line, "?? ") {
		return false
	}
	p := strings.Trim(strings.TrimSpace(strings.TrimPrefix(line, "?? ")), "\"")
	slashed := filepath.ToSlash(p)
	for _, a := range untrackedArtifacts {
		if a.dir != "" && !strings.HasPrefix(slashed, strings.TrimSuffix(a.dir, "/")+"/") {
			continue
		}
		if a.suffix != "" && !strings.HasSuffix(slashed, a.suffix) {
			continue
		}
		return true
	}
	return false
}

// filterArtifactNoise 从 porcelain 输出里去掉允许的产物噪音。
// 返回 (剩余条目, 被豁免的条目); 后者由调用方打出来, 不许静默吞掉。
func filterArtifactNoise(porcelain string) (kept, excused []string) {
	for _, ln := range strings.Split(porcelain, "\n") {
		if strings.TrimSpace(ln) == "" {
			continue
		}
		if isIgnoredArtifact(ln) {
			excused = append(excused, strings.TrimSpace(ln))
			continue
		}
		kept = append(kept, ln)
	}
	return kept, excused
}

// workingTreeState 在 vcs.modified=true 的前提下, 判断"是否真的脏"。
//
// 返回:
//   - dirty: 真脏(已跟踪文件改动 / 未登记的新文件 / 查不到 git);
//   - artifacts: 被豁免的产物条目(可打印出来给人看)。
//
// 只在 dirty 标记已经为 true 时调用 —— 干净树不启动 git 子进程。
// git 不可用/拿不到输出时按脏处理: 保守方向与"脏树不可作基准"一致。
func workingTreeState() (dirty bool, artifacts []string) {
	cmd := exec.Command("git", "status", "--porcelain", "--untracked-files=all")
	out, err := cmd.Output()
	if err != nil {
		return true, nil
	}
	kept, excused := filterArtifactNoise(string(out))
	return len(kept) > 0 || len(excused) == 0, excused
}
