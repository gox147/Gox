#!/usr/bin/env bash
# ============================================================================
# gpu-track-audit.sh — gfx/gpu 三轨现状核销 (G-1)
#
# 逐轨验证「这台机器上每条构建轨实际走哪条路径」, 并做交叉编译矩阵抽查。
# 输出一张机器可读的核销表; 配合 scripts/bench-present-4k.sh 的对照数字,
# 即为 G-1 的验收材料 (表格模板见 docs/gpu-track-audit.md)。
#
# 口径纪律 (与本仓库 bench-present-4k.sh 同源):
#   - 无 GPU 硬件机器上 wgpu 轨 kind=software —— **兜底口径**: 不进闸门、
#     不对外; 有硬件机器上重跑本脚本覆盖对应行, 才是可信数字。
#   - nogpu / cgo(骨架) 轨恒不做呈现包装, 与硬件无关。
#
# 产物: 环境口径 + 核销结果同落盘 bench-results/gpu-track-audit-report.txt
#       (与 bench-present-4k.sh 的 env.txt 同源; 观测产物, 已 gitignore,
#        结论写进提交信息/文档 —— 数字离开环境上下文即失效, 溯源公理)。
#
# 用法: ./scripts/gpu-track-audit.sh            # 三轨逐项核销
#       ./scripts/gpu-track-audit.sh --xcompile # 追加交叉编译矩阵抽查
# ============================================================================
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

XCOMPILE=0
[[ "${1:-}" == "--xcompile" ]] && XCOMPILE=1

row() { # track platform kind backend available extra...
  printf '| %s | %s | %s | %s | %s | %s |\n' "$1" "$2" "$3" "$4" "$5" "${6:--}"
}

# 环境口径先落盘, 结果与数字随后同文件追加 (tail -f 即得一份可溯源快照)。
OUT="bench-results"
mkdir -p "$OUT"
REPORT="$OUT/gpu-track-audit-report.txt"
{
  echo "# gpu-track-audit 环境口径（三轨核销 + 交叉编译矩阵）"
  echo "date_utc: $(date -u +%FT%TZ)"
  echo "host: $(uname -srm)"
  echo "go: $(go version)"
  echo "git_commit: $(git rev-parse --short HEAD 2>/dev/null || echo '<unknown>')"
  echo "GPU_HARDWARE_RUNNER: ${GPU_HARDWARE_RUNNER:-<unset>}"
  echo "GOX_GPU: ${GOX_GPU:-<unset>}"
  if [[ "${GPU_HARDWARE_RUNNER:-}" == "true" ]]; then
    echo "口径: 硬件 runner 守卫已开启 —— 仍须补记 GPU 型号/驱动/OS 方可对外引用"
  else
    echo "口径: 无 GPU 硬件兜底 —— 三轨表中 kind=software 行不进闸门、不对外;"
    echo "      交叉编译 ok 仅编译期验证, ≠ 运行时 GPU 可用, 不构成三平台可用证据"
  fi
  echo ""
} > "$REPORT"

report() {
echo "GPU 三轨核销 ($(date '+%F %T'), host: $(uname -sm), gpu probe below)"
echo "| 轨 | 平台 | BackendKind | Backend | Available | 备注 |"
echo "|---|---|---|---|---|---|"

# ---- 逐轨探针: gfx/gpu/probe_*_test.go 的 TestBackendTrackReport ----
probe() { # extra_tags
  go test "./gfx/gpu" -run '^TestBackendTrackReport$' -v $1 2>&1 \
    | grep -E 'TRACK=|FAIL|build constraints|cgo: C compiler' | head -4
}

# 1. 默认轨 (nogpu 空壳)
out=$(probe "")
if grep -q 'TRACK=nogpu' <<<"$out"; then
  echo "$out" | grep 'TRACK=nogpu' | while read -r line; do
    row nogpu "${GOOS:-$(go env GOHOSTOS)}" none none false "恒不包装, CPU blit"
  done
else
  row nogpu "$(go env GOHOSTOS)" ERROR probe-failed false "探针未输出: ${out:0:80}"
fi

# 2. wgpu 轨 (-tags gpu)
out=$(probe "-tags gpu")
if grep -q 'TRACK=wgpu' <<<"$out"; then
  line=$(grep 'TRACK=wgpu' <<<"$out" | head -1)
  kind=$(sed -n 's/.*kind=\([^ ]*\).*/\1/p' <<<"$line")
  backend=$(sed -n 's/.*backend=\([^ ]*\).*/\1/p' <<<"$line")
  av=$(sed -n 's/.*available=\([^ ]*\).*/\1/p' <<<"$line")
  note="生产只在 kind=hardware 包装; software=兜底口径不进闸门"
  grep -q 'note=fallback' <<<"$out" && note="无硬件兜底口径: 不进闸门、不对外"
  row wgpu "$(go env GOHOSTOS)" "$kind" "$backend" "$av" "$note"
else
  row wgpu "$(go env GOHOSTOS)" ERROR probe-failed false "${out:0:80}"
fi

# 3. cgo 轨 (-tags gpu_cgo; 骨架阶段恒不可用)
out=$(probe "-tags gpu_cgo")
if grep -q 'TRACK=cgo' <<<"$out"; then
  line=$(grep 'TRACK=cgo' <<<"$out" | head -1)
  kind=$(sed -n 's/.*kind=\([^ ]*\).*/\1/p' <<<"$line")
  row cgo "$(go env GOHOSTOS)" "$kind" cgo false "骨架阶段恒 ErrNotBuilt"
else
  row cgo "$(go env GOHOSTOS)" ERROR probe-failed false "构建失败 (需 C 工具链): ${out:0:60}"
fi

# ---- 接入面核销 (静态): SetPresentWrapper 接入点 / 移动端 ----
wrapper_files=$(grep -rln 'SetPresentWrapper' cmd gfx --include='*.go' | grep -v _test | tr '\n' ' ')
echo ""
echo "接入面核销:"
echo "  - SetPresentWrapper 接入点: ${wrapper_files:-无}"
echo "  - 移动端 (android/ios/harmony) gpu 接入: $(grep -rln 'gfx/gpu' gfx/android gfx/ios gfx/harmony --include='*.go' 2>/dev/null | head -1 || true)未接入"
swapchain=$(grep -c 'PresentsToWindow' gfx/gpu/backend_wgpu.go)
if [ "$swapchain" -gt 0 ]; then
  echo "  - 窗口化上屏最后一跳: swapchain 已接线 (Present 路径在位, 真机验证待做, 见 docs/gpu-track-audit.md 2026-11-17 节)"
else
  echo "  - 窗口化上屏最后一跳: $(grep -c '在此代替 readback' gfx/gpu/backend_wgpu.go) 处 TODO (swapchain 未接, 仅离屏/回读验证)"
fi

# ---- CI 核销 ----
gpu_ci=$(grep -rln -- '-tags gpu' .github/workflows/ 2>/dev/null | tr '\n' ' ')
echo "  - CI gpu 跑批: ${gpu_ci:-无 (见 .github/workflows/gpu-present.yml 接入方案)}"

# ---- 交叉编译矩阵抽查 (可选) ----
if [[ "$XCOMPILE" == 1 ]]; then
  echo ""
  echo "交叉编译矩阵抽查 (CGO_ENABLED=0, 编译期验证 wgpu 纯 Go 可交叉):"
  echo "  口径: 下列 ok 只表示 CGO_ENABLED=0 能编译过, 不涉及 GPU 硬件/驱动,"
  echo "        不等于该平台 GPU 运行时可用; 真机点亮属 G-1 硬件项, 不进闸门"
  # darwin 必须加 nofakecgo: cocoa (purego) 与 goffi 各带一份 fakecgo,
  # CGO_ENABLED=0 下 _cgo_init 重复定义 (2026-11-19 08:00 窗口修复,
  # 见 docs/gpu-track-audit.md「darwin 交叉编译冲突」节)。
  # linux GPU 轨不能加 nofakecgo: 无 purego 用户时禁掉 goffi fakecgo
  # 会导致 relocation target crosscall2 not defined。
  for tgt in "windows/amd64" "windows/arm64" "darwin/amd64" "darwin/arm64" "linux/amd64" "linux/arm64" "js/wasm"; do
    _goos="${tgt%%/*}"; _goarch="${tgt##*/}"
    if [[ "$_goos" == "darwin" ]]; then _tags="gpu,nofakecgo"; else _tags="gpu"; fi
    GOOS="$_goos" GOARCH="$_goarch" CGO_ENABLED=0 go build -tags "$_tags" -o /dev/null ./cmd/gox \
      && echo "  ok   $tgt (-tags $_tags)" || echo "  FAIL $tgt"
  done
fi
}

# 结果同屏输出 + 追加到环境头之后 (数字与环境同处一份, 可整体引用或溯源)。
report | tee -a "$REPORT"
