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

# 硬件身份自动采集 (仅 GPU_HARDWARE_RUNNER=true 时有意义)。
# 把「人工补记型号/驱动/OS」的口头要求变成自动落盘 + 缺失即标 UNKNOWN 的闭环:
# 采不到就诚实写 UNKNOWN, 绝不编造硬件身份 (溯源公理: 数字离开真实环境即失效)。
# 探测命令全部容错 (超时 + || true), 无工具/无硬件的兜底沙箱里也不会拖垮脚本。
# 身份占位值识别 (2026-12-13 第十八窗口): 驱动异常/设备未暴露时, nvidia-smi /
# rocm-smi / lspci 可能返回「非空但无意义」的占位串 —— N/A, n/a, 小写 unknown,
# (null), null, 0x0000, none 等。这些串不含大写 UNKNOWN, 旧闸门 A 只 grep
# 'UNKNOWN' 会放行, 产物便带着 gpu_model=N/A 的伪身份冒充可信硬件口径。
# 统一归一成 UNKNOWN, 让闸门判定与人工阅读看到同一结论 (溯源公理: 口径不可自相矛盾)。
# 只匹配「整段就是占位值」的形态, 不误伤合法型号 (NVIDIA A100 -> nvidiaa100 不命中);
# 用 bash 4+ 的 ${var,,} 小写展开, 本仓库 CI 跑 bash 5。
# 带后缀/CSV 形态 (2026-12-14 第二十一窗口): 第十八窗口的整段精确匹配认不出
#   "N/A, N/A"(smi 多卡 CSV) / "N/A (Graphics Device)" /
#   "[Not Supported] by the NVIDIA driver"(glxinfo 驱动异常真实输出) /
#   "null, null" —— 这些占位串后跟补充说明或以逗号并列时被误判为有效身份,
#   带伪身份的数字可披着「身份采集完整」的全绿闸门出库, 违背溯源公理。
#   改为对已知占位值做「前缀通配」(n/a* / \(null\)* / \[notsupported\]* / null* ...),
#   只匹配整段以占位值开头的形态 (含 S15 新增 <unknown>/undefined/notfound/invalid/
#   PCI 空域 BDF 0000:/(empty))。S18 起负义词 (unknown/notsupported/notavailable/
#   notfound/invalid/undefined) 额外改 contains 语义, 覆盖句中形态 (见下)。
#   S19 起无设备/未分配信号 (unavailable/not detected/missing/absent/disabled/
#   no GPU/unassigned) 同样纳入 contains (见下)。
#   S20 起补 not present/unsupported 形态 (见下)。
#   S21 起补 nil/<nil>/(nil)/uninitialized/not initialized 空值/未初始化哨兵 (见下)。
#   S22 起补 No supported GPUs / no compatible GPU 不支持/不兼容错误句 (见下)。
#   合法型号 (NVIDIA A100 / AMD Radeon / Intel UHD / llvmpipe / Mesa ...) 不含这些词,
#   不会被误杀 (见 S13/S15/S18/S19/S20/S21/S22 回归与变异自证)。
identity_is_placeholder() {
  local v
  v="$(printf '%s' "${1:-}" | tr -d '[:space:]')"
  [[ -z "$v" ]] && return 0
  case "${v,,}" in
    n/a*|na|null*|\(null\)*|0x0*|none|-|0000:*|\(empty\)*) return 0 ;;
    # S18 (历史窗口): 负义占位词改 contains 语义。S10/S11/S13/S15 的占位表把它们当
    #   「整值前缀」(notfound* / invalid* / undefined* / notavailable* / \[notsupported\]*),
    #   但真实驱动/容器错误句把它们放句中 (去空格后词在中间):
    #   "device not found on this host" / "OpenGL renderer not supported by driver" /
    #   "driver reported invalid device" / "probe symbol undefined at load" /
    #   "device not available in container" / "adapter unknown on this runner" ——
    #   旧前缀表漏判 → 伪身份披全绿闸门出库 (fail-open)。改为 contains 覆盖句中形态;
    #   合法型号 (NVIDIA A100 / AMD Radeon / Intel UHD / llvmpipe / Mesa) 不含这些词,
    #   不被误杀 (见 S18d 正向哨兵)。unknown 同理纳入 contains。
    *unknown*|*notsupported*|*notavailable*|*notfound*|*invalid*|*undefined*) return 0 ;;
    # S19 (上一窗口): 无设备/未分配信号 contains 兜底。容器/驱动无硬件时返回
    #   "GPU unavailable..." / "not detected" / "missing" / "absent" /
    #   "disabled" / "no GPU present" / "unassigned (BDF)", 均不含 S10~S18 任一
    #   占位词 → 旧表判有效身份 → 闸门 A 放行 → 伪身份披全绿出库 (fail-open)。
    #   合法型号 (NVIDIA A100 / AMD Radeon / Intel UHD / llvmpipe / Mesa) 不含这些词。
    *unavailable*|*notdetected*|*missing*|*absent*|*disabled*|*nogpu*|*unassigned*) return 0 ;;
    # S20 (本窗口): 缺失/不支持形态 contains 兜底。驱动/容器也会返回
    #   "GPU not present on this runner" / "VGA device not present" /
    #   "unsupported GPU in this container" / "driver reports unsupported device"。
    #   去空格小写后是 notpresent / unsupported, 与 S19 的 missing/absent/notdetected
    #   语义等价但字面不同; 旧表判有效身份 → 闸门 A 放行 → 伪身份披全绿出库 (fail-open)。
    #   合法型号 (NVIDIA A100 / AMD Radeon / Intel UHD / llvmpipe / Mesa) 不含这些词。
    *notpresent*|*unsupported*) return 0 ;;
    # S21 (本窗口): 空值/未初始化哨兵 contains 兜底。Go 探测链把 nil interface/
    #   pointer 经 fmt 格式化为 "<nil>" / "(nil)"; DRM 节点存在但驱动未绑定时
    #   返回 "uninitialized" / "GPU not initialized"。去空格小写后是 nil /
    #   uninitialized / notinitialized, 不含 S10~S20 任何词 → 旧表判有效身份 →
    #   闸门 A 放行 → 伪身份披全绿出库 (fail-open)。合法型号 (NVIDIA/AMD/Intel/
    #   llvmpipe/Mesa) 不含这些词, 不误杀 (S21c 正向哨兵)。
    *nil*|*uninitialized*|*notinitialized*) return 0 ;;
    # S22 (本窗口): 不支持/不兼容的 GPU 类错误句 contains 兜底。nvidia-smi / CUDA
    #   探测在无可用设备时还会返回 "No supported GPUs were found" /
    #   "No supported GPU detected" / "no compatible GPU found"。去空格小写后是
    #   nosupportedgpu* / nocompatiblegpu*, 含 supported / gpu 但注意现有 S18 只认
    #   notsupported（有 not 前缀）, S19/S20 认 unsupported / notpresent —— 这三类
    #   「no + supported/compatible」字面均不含 not/un, 实测旧表判 VALID(放行!) →
    #   伪身份披全绿闸门出库 (fail-open)。改为 contains 兜底; 合法型号 (NVIDIA/
    #   AMD/Intel/llvmpipe/Mesa/Apple) 不含这些词, 不误杀 (S22c 正向哨兵)。
    *nosupportedgpu*|*nocompatiblegpu*) return 0 ;;
    # S23 (夜窗 2026-12-18): WebGPU/DXGI/Metal requestAdapter() 无硬件时的
    #   "no ... adapter" 类错误句 contains 兜底。gogpu/wgpu 后端拿不到适配器时,
    #   上层包装可能产出 "No adapter found" / "No suitable adapter" /
    #   "no compatible adapter" / "No DXGI adapter" —— 去空格小写后是
    #   noadapterfound / nosuitableadapter / nocompatibleadapter / nodxgiadapter,
    #   均不含 S10~S22 任一否定词 (S19 的 nogpu 要求 gpu 紧跟 no, S18 的 notfound
    #   要求 not 前缀, S22 的 nocompatiblegpu 要求 gpu 跟在 compatible 后),
    #   实测旧表判 VALID → 闸门 A 放行 → 伪身份披全绿出库 (fail-open)。
    #   改为 contains 覆盖 no...adapter 家族; 合法型号 (NVIDIA/AMD/Intel/Apple/
    #   llvmpipe/Mesa) 不含这些形态, 不误杀 (S23c 正向哨兵)。
    *noadapter*|*nosuitableadapter*|*nocompatibleadapter*|*nodxgiadapter*) return 0 ;;
    # S16/S17 语义兜底: 驱动/探针异常会返回「完整错误句」而非短占位值 ——
    #   Failed to initialize NVML: Driver/library version mismatch / No devices were found /
    #   Error: unable to open display / NVIDIA-SMI has failed because it couldn't ...。
    #   这些串不以上方占位值开头, 旧表放行。改为 contains 语义词兜底: 真实错误句必含
    #   failed/unable/no device/error: 之一, 均为 contains (S17: 真实错误句常把 error:
    #   放句中如 "hip error: no ROCm devices", 前缀匹配 error:* 会漏判); 合法型号
    #   (NVIDIA A100 / AMD Radeon) 不含这些词, 不被误杀 (见 S16c/S17c 正向哨兵)。
    *failed*|*unable*|*nodevice*|*error:*) return 0 ;;
  esac
  return 1
}

gpu_identity() {
  local model="" driver="" os=""
  if command -v nvidia-smi >/dev/null 2>&1; then
    model=$(timeout 10 nvidia-smi --query-gpu=name --format=csv,noheader 2>/dev/null | head -1) || model=""
  fi
  if [[ -z "$model" ]] && command -v rocm-smi >/dev/null 2>&1; then
    model=$(timeout 10 rocm-smi --showproductname 2>/dev/null | grep -i 'card' | head -1) || model=""
  fi
  if [[ -z "$model" ]]; then
    model=$(cat /sys/class/drm/card*/device/vendor /sys/class/drm/card*/device/device 2>/dev/null | head -2 | tr '\n' ' ') || model=""
  fi
  if [[ -z "$model" ]] && command -v lspci >/dev/null 2>&1; then
    model=$(lspci 2>/dev/null | grep -iE 'vga|3d controller|display controller' | head -1) || model=""
  fi
  if [[ -z "$model" ]] && command -v glxinfo >/dev/null 2>&1; then
    model=$(timeout 10 glxinfo -B 2>/dev/null | grep -i 'OpenGL renderer string' | head -1) || model=""
  fi
  identity_is_placeholder "$model" && model="UNKNOWN (runner 未暴露有效 GPU 型号/DRM 节点)"
  if command -v nvidia-smi >/dev/null 2>&1; then
    driver=$(timeout 10 nvidia-smi --query-gpu=driver_version --format=csv,noheader 2>/dev/null | head -1) || driver=""
  fi
  if [[ -z "$driver" ]]; then
    driver=$(grep -i 'NVIDIA.*Release' /proc/driver/nvidia/version 2>/dev/null | head -1) || driver=""
  fi
  if [[ -z "$driver" ]] && command -v rocm-smi >/dev/null 2>&1; then
    driver=$(timeout 10 rocm-smi --showdriverversion 2>/dev/null | grep -i 'version' | head -1) || driver=""
  fi
  identity_is_placeholder "$driver" && driver="UNKNOWN (runner 未暴露有效驱动版本)"
  os=$( ( . /etc/os-release 2>/dev/null && printf '%s' "${PRETTY_NAME:-}" ) || true )
  identity_is_placeholder "$os" && os="UNKNOWN distro"
  os="${os} / $(uname -srm)"
  printf 'gpu_model: %s\ngpu_driver: %s\nos: %s\n' "$model" "$driver" "$os"
}

# 实测 wgpu 本次进程真正拿到的后端 kind —— 与三轨表中的 wgpu 行同源
# (gfx/gpu BackendKind(), 见 gfx/gpu/probe_gpu_test.go TestBackendTrackReport)。
# 为什么必须与 gpu_identity 分开采 (2026-12-12 第十三窗口):
#   gpu_identity 只回答「这台机器有没有显卡」, 不回答「wgpu 实际跑在显卡上没」。
#   硬件 runner 上若 wgpu 落到 software 适配器, 三轨表虽写 hardware, 数字却是
#   软件兜底 —— 溯源公理: 数字必须与产生它的后端绑定, 后端 kind 是必要身份。
# 容错: 探针跑不起来返回空串, 由硬闸门拒绝 (不猜 hardware)。
gpu_backend_kind() {
  local out
  out=$(go test -tags gpu ./gfx/gpu -run '^TestBackendTrackReport$' -v 2>&1) || out=""
  sed -n 's/.*TRACK=wgpu kind=\([^ ]*\).*/\1/p' <<<"$out" | head -1
}

# 环境口径先落盘, 结果与数字随后同文件追加 (tail -f 即得一份可溯源快照)。
OUT="bench-results"
mkdir -p "$OUT"
REPORT="$OUT/gpu-track-audit-report.txt"

# 硬件身份「软声明 → 硬闸门」(2026-12-12 第九窗口)。
# 旧版只在环境头写「UNKNOWN 不得对外引用」, 但采集失败仍 exit 0: CI 硬件 job
# 显示绿灯、产物却无硬件身份 —— 等于闸门形同虚设。这里改为 fail-fast:
# GPU_HARDWARE_RUNNER=true 且身份任一字段 UNKNOWN 时, 在产出任何数字前退出。
# 逃生阀 GPU_REQUIRE_HW_IDENTITY=false 仅供诊断, 会打 ::warning:: 且数字仍不得对外。
HW_IDENTITY=""
HW_KIND=""
if [[ "${GPU_HARDWARE_RUNNER:-}" == "true" ]]; then
  HW_IDENTITY=$(gpu_identity)
  HW_KIND=$(gpu_backend_kind)
  # 两道硬闸门, 任一不过在产出数字前 exit 1 (溯源公理: 数字必须与环境完全绑定):
  #   A 身份: 采不到型号/驱动/OS; B 后端: wgpu 实际 kind != hardware。
  # 只过 A 不过 B 最危险: 硬件 runner 上 wgpu 落软件适配器, 软件兜底数字披着
  # 完整显卡身份冒充可信硬件结论 —— 第十三窗口补上闸门 B。
  if [[ "${GPU_REQUIRE_HW_IDENTITY:-true}" == "true" ]]; then
    gate_fail=0
    if grep -q 'UNKNOWN' <<<"$HW_IDENTITY"; then
      gate_fail=1
      echo "::error::GPU_HARDWARE_RUNNER=true 但硬件身份采集不完整 —— 拒绝把 wgpu 数字当硬件可信口径（闸门 A）" >&2
      echo "$HW_IDENTITY" >&2
      echo "请在 runner 暴露 nvidia-smi/rocm-smi/lspci 或 /sys/class/drm 节点与驱动版本后重跑。" >&2
    fi
    if [[ "$HW_KIND" != "hardware" ]]; then
      gate_fail=1
      echo "::error::GPU_HARDWARE_RUNNER=true 但 wgpu 实际后端 kind='${HW_KIND:-<未探测到>}' (非 hardware) —— 数字是软件兜底, 拒绝冒充硬件可信口径（闸门 B）" >&2
      echo "请在 hardware runner 上确认 wgpu 拿到硬件适配器 (驱动/Vulkan loader 就绪), 实测 BackendKind()==hardware 后重跑。" >&2
    fi
    if [[ "$gate_fail" -eq 1 ]]; then
      echo "仅诊断用途可临时设 GPU_REQUIRE_HW_IDENTITY=false 绕过（结果仍不得对外）。" >&2
      exit 1
    fi
  fi
  if [[ "${GPU_REQUIRE_HW_IDENTITY:-true}" != "true" ]]; then
    echo "::warning::GPU_REQUIRE_HW_IDENTITY=false —— 硬件身份/后端硬闸门被显式豁免，本次数字不得对外" >&2
  fi
fi

{
  echo "# gpu-track-audit 环境口径（三轨核销 + 交叉编译矩阵）"
  echo "date_utc: $(date -u +%FT%TZ)"
  echo "host: $(uname -srm)"
  echo "go: $(go version)"
  echo "git_commit: $(git rev-parse --short HEAD 2>/dev/null || echo '<unknown>')"
  echo "GPU_HARDWARE_RUNNER: ${GPU_HARDWARE_RUNNER:-<unset>}"
  echo "GPU_REQUIRE_HW_IDENTITY: ${GPU_REQUIRE_HW_IDENTITY:-<unset>}"
  echo "GOX_GPU: ${GOX_GPU:-<unset>}"
  if [[ "${GPU_HARDWARE_RUNNER:-}" == "true" ]]; then
    # 后端 kind 与身份同落盘: 数字、显卡身份、实际后端三者同源。
    echo "wgpu_backend_kind: ${HW_KIND:-<未探测到>} (必须 hardware 才可信; software/空均为兜底口径)"
    # 环境头必须与硬闸门实际行为一致 (溯源公理: 口径脱离实际即失效)。
    # GPU_REQUIRE_HW_IDENTITY=false 时上方已豁免校验, 不能仍自称 hard fail。
    if [[ "${GPU_REQUIRE_HW_IDENTITY:-true}" == "true" ]]; then
      echo "口径: 硬件 runner 守卫已开启 —— 身份采集 + wgpu 后端实测双闸门; 任一不过即 hard fail (见上方)"
    else
      echo "口径: 硬件 runner 守卫已开启, 但 GPU_REQUIRE_HW_IDENTITY=false 已豁免双硬闸门 —— 本次身份/后端可能不合要求, 数字不得对外引用"
    fi
    echo "$HW_IDENTITY"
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
