#!/usr/bin/env bash
# ============================================================================
# bench-present-4k.sh — 4K 帧呈现路径 A/B: CPU blit (x11) vs GPU 合成
#
#   ./scripts/bench-present-4k.sh                # 默认 benchtime: 全帧 20x / 脏区 100x
#   ./scripts/bench-present-4k.sh --full 50      # 全帧每项 50 次
#   ./scripts/bench-present-4k.sh --dirty 200    # 全帧 20x + 追加 512x512 脏区每项 200 次
#
# 为什么单独一个脚本而不并进 bench-all.sh:
#   bench-all.sh 是 nightly 性能闸门 (看板 rKpKpD), 判 gox/node 比值,
#   跨机器可比; 本脚本回答的是 GPU 阶段的验收指标 (ShowRegions CPU 占用),
#   依赖 Xvfb + -tags gpu, 且**没有 GPU 硬件时 GPU 侧只有兜底口径**,
#   数字不宜进那条闸门。两者互为补充, 不是竞争关系。
#
# 产物落在 bench-results/present-4k-*.txt (与 bench-all.sh 的 json 并存)。
# 环境口径写入 bench-results/present-4k-env.txt —— 数字与环境必须同落盘,
# 否则数字一旦脱离上下文被引用, 就会变成「无硬件兜底口径冒充硬件结论」。
#
# 【口径铁律】无 GPU 硬件的沙箱里本脚本只产出兜底口径数字: 钉相对趋势与
# 接线正确性, 不进 nightly 闸门, 不对外。真机 CPU blit vs GPU 合成对照数字
# 只能由 GPU_HARDWARE_RUNNER=true 的硬件 runner 产出, 且必须注明硬件/驱动/OS。
#
# 依赖: Xvfb (apt install xvfb); Go 1.26.2 (go.mod go-version-file)。
# ============================================================================
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

FULL_X=20
DIRTY_X=100
RUN_DIRTY=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --full)  FULL_X="$2"; shift 2 ;;
    --dirty) DIRTY_X="$2"; RUN_DIRTY=1; shift 2 ;;
    *) echo "未知参数: $1" >&2; exit 2 ;;
  esac
done

W=3840 H=2160
OUT="bench-results"
mkdir -p "$OUT"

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
  # 型号: NVIDIA → AMD → /sys DRM → lspci → glxinfo, 逐级回退。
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
  # 驱动: NVIDIA 版本 → /proc → AMD 版本。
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
  # OS: /etc/os-release PRETTY_NAME + 内核。
  os=$( ( . /etc/os-release 2>/dev/null && printf '%s' "${PRETTY_NAME:-}" ) || true )
  identity_is_placeholder "$os" && os="UNKNOWN distro"
  os="${os} / $(uname -srm)"
  printf 'gpu_model: %s\ngpu_driver: %s\nos: %s\n' "$model" "$driver" "$os"
}

# 实测 wgpu 本次进程真正拿到的后端 kind —— 与 benchmark 用的是同一个探测源
# (gfx/gpu BackendKind(), 见 gfx/gpu/probe_gpu_test.go TestBackendTrackReport)。
# 为什么必须与 gpu_identity 分开采 (2026-12-12 第十三窗口):
#   gpu_identity 只回答「这台机器有没有显卡」(采型号/驱动/OS), 不回答
#   「这次 benchmark 实际跑在那块显卡上」。硬件 runner 上若驱动异常/Vulkan
#   loader 缺失/wgpu 选了 software 适配器, 数字其实是软件兜底, 却带着完整
#   显卡身份被当成可信硬件数字 —— 正是「无硬件兜底冒充硬件结论」的漏网缝。
#   溯源公理: 数字必须与产生它的后端绑定, 后端 kind 是数字的必要身份之一。
# 容错: 探针跑不起来 / 无 -tags gpu 工具链时返回空串, 由硬闸门拒绝 (不猜 hardware)。
gpu_backend_kind() {
  local out
  out=$(go test -tags gpu ./gfx/gpu -run '^TestBackendTrackReport$' -v 2>&1) || out=""
  sed -n 's/.*TRACK=wgpu kind=\([^ ]*\).*/\1/p' <<<"$out" | head -1
}

# 环境声明与数字同落盘 (溯源公理: 数字离开上下文即失效)。
# 硬闸门 (2026-12-12 第九窗口): 环境头走 `| tee` 管道, 块内 exit 只退子 shell,
# 拦不住后面的 benchmark —— 身份校验必须在管道之前的主 shell 完成。
# 旧版只在环境头写「UNKNOWN 不得对外引用」却仍 exit 0, CI 硬件 job 假绿;
# 现在 GPU_HARDWARE_RUNNER=true 且身份任一字段 UNKNOWN => 产出数字前 exit 1。
# 逃生阀 GPU_REQUIRE_HW_IDENTITY=false 仅供诊断, 会打 ::warning:: 且数字仍不得对外。
HW_IDENTITY=""
HW_KIND=""
if [[ "${GPU_HARDWARE_RUNNER:-}" == "true" ]]; then
  HW_IDENTITY=$(gpu_identity)
  HW_KIND=$(gpu_backend_kind)
  # 两道硬闸门, 任一不过都在产出数字前 exit 1 (溯源公理: 数字必须与产生它的环境完全绑定):
  #   闸门 A 身份: 采不到型号/驱动/OS —— 无法证明「机器有显卡」;
  #   闸门 B 后端: 采到身份但 wgpu 实际 kind != hardware —— 无法证明「数字跑在那块显卡上」。
  # 只过 A 不过 B 的场景最危险: 硬件 runner 上 wgpu 落到软件适配器, 软件兜底数字
  # 披着完整显卡身份被当成可信硬件结论, 正是被明令拒绝的口径 (第十三窗口补)。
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
  echo "# bench-present-4k 环境口径"
  echo "date_utc: $(date -u +%FT%TZ)"
  echo "host: $(uname -srm)"
  echo "go: $(go version)"
  echo "git_commit: $(git rev-parse --short HEAD 2>/dev/null || echo '<unknown>')"
  echo "GPU_HARDWARE_RUNNER: ${GPU_HARDWARE_RUNNER:-<unset>}"
  echo "GPU_REQUIRE_HW_IDENTITY: ${GPU_REQUIRE_HW_IDENTITY:-<unset>}"
  echo "GOX_GPU: ${GOX_GPU:-<unset>}"
  echo "DISPLAY: ${DISPLAY:-<unset>} (CPU 侧走 xvfb-run 自建 :NN)"
  echo "resolution: ${W}x${H}x24"
  # 只声称实际执行的口径: 未给 --dirty 时不写 dirty 字段, 避免环境头虚报
  # 一个从未跑过的口径 (与「数字离开上下文即失效」同源的诚实性要求)。
  if [[ "$RUN_DIRTY" -eq 1 ]]; then
    echo "benchtime: full=${FULL_X}x dirty=${DIRTY_X}x (dirty=512x512 脏区, 三项独立 benchmark)"
  else
    echo "benchtime: full=${FULL_X}x (dirty 未执行; 需 --dirty N 启用)"
  fi
  if [[ "${GPU_HARDWARE_RUNNER:-}" == "true" ]]; then
    # 后端 kind 与身份同落盘: 数字、显卡身份、实际后端三者同源, 缺一即失效。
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
    echo "口径: 无硬件兜底 (Xvfb + wgpu-software 时) —— 不进闸门、不对外"
  fi
} | tee "$OUT/present-4k-env.txt"

# benchmark 名必须 ^...$ 全锚定: 裸前缀 'BenchmarkPresent4K_CPU' 会连带
# 匹配 _Dirty 变体, 让脏区数字混进全帧产物、且 --dirty 时重复跑一遍。
echo "== 1/2  CPU 路径 (x11 后端, 逐区域 PutImage) =="
# Xvfb 屏幕必须 >= 4K, 否则建窗失败, 基准会 skip (输出里能看到原因)。
xvfb-run -a -s "-screen 0 ${W}x${H}x24" \
  go test ./gfx -run '^$' \
    -bench '^BenchmarkPresent4K_CPU_X11$' \
    -benchtime "${FULL_X}x" \
    -benchmem 2>&1 | tee "$OUT/present-4k-cpu.txt"

echo
echo "== 2/2  GPU 路径 (gfx/gpu, 需 -tags gpu) =="
# AppCPU 口径全帧用 FULL_X; Total 口径含 Poll 等待, 次数减半防超时。
go test -tags gpu ./gfx/gpu -run '^$' \
  -bench '^BenchmarkPresent4K_GPU_(AppCPU|Total|UploadOnly)$' \
  -benchtime "${FULL_X}x" \
  -benchmem 2>&1 | tee "$OUT/present-4k-gpu.txt"

# 脏区口径: 仅 --dirty 给定时执行。此前 --dirty 只解析不用、环境头却写
# dirty=${DIRTY_X}x, 等于声称了一个从未发生的口径 —— 现接上仓库里已存在的
# 三项 dirty benchmark (CPU_X11_Dirty / GPU_AppCPU_Dirty / GPU_Total_Dirty),
# 使参数与环境头都与实际执行闭环。仍为兜底口径: 不进闸门、不对外。
if [[ "$RUN_DIRTY" -eq 1 ]]; then
  echo
  echo "== 3/4  CPU 脏区路径 (x11 后端, 512x512 脏矩形) =="
  xvfb-run -a -s "-screen 0 ${W}x${H}x24" \
    go test ./gfx -run '^$' \
      -bench '^BenchmarkPresent4K_CPU_X11_Dirty$' \
      -benchtime "${DIRTY_X}x" \
      -benchmem 2>&1 | tee "$OUT/present-4k-cpu-dirty.txt"

  echo
  echo "== 4/4  GPU 脏区路径 (gfx/gpu, 需 -tags gpu) =="
  go test -tags gpu ./gfx/gpu -run '^$' \
    -bench '^BenchmarkPresent4K_GPU_(AppCPU|Total)_Dirty$' \
    -benchtime "${DIRTY_X}x" \
    -benchmem 2>&1 | tee "$OUT/present-4k-gpu-dirty.txt"
fi

cat <<EOF

四个数怎么读 (cpu-ns/op 列, 4K 全帧除注明外; --dirty 时另有 512x512 脏区三项):
  CPU_X11          —— x11 PutImage 的应用 CPU (33MB 逐像素换序 + Sync)
  GPU_UploadOnly   —— 只做「子纹理提取 + WriteTexture」的应用 CPU。它对应
                      真机上应用线程会付出的那一段工作, 但**软件 HAL 的实测值
                      不等于硬件 upload 时间**: 无硬件时不得据此推算硬件收益。
  GPU_AppCPU       —— 完整 ShowRegions, 不 Poll
  GPU_Total        —— 完整 ShowRegions, 每帧 PollWait

两个实测事实 (解释了为什么 AppCPU 与 Total 几乎相同):
  1. 纯 Go 软件 HAL 把光栅化**同步塞进 Draw 调用** (wgpu 软件后端语义),
     所以 Poll 不推进任何东西, AppCPU == Total (差 <1%)。这个相等本身
     就是「当前跑在软件后端上」的指纹。
  2. 软件 HAL 每 Draw 全量 load 目标纹理 + 重建深度缓冲/管线 (~100MB/帧),
     与 scissor 脏区大小无关 —— 所以 GPU_Dirty 与 GPU 全帧几乎一样慢。
     脏矩形优化只在真实硬件上兑现 (只上传 1MB + scissor 重绘)。

结论口径 (本脚本不产出硬件性能结论):
  - 上面所有数字来自本次运行的环境 (见 bench-results/present-4k-env.txt)。
    无 GPU 硬件时 = Xvfb + wgpu-software 纯 Go 软 HAL 的兜底口径: 只用于钉
    相对趋势与接线正确性, **不进 nightly 闸门、不对外**。
  - 「硬件收益」不由本脚本计算。曾在此硬编码 "~12x, 32.4ms -> 2.7ms" 并
    标注为硬件收益 —— 那是用无硬件兜底数字的差值冒充硬件结论, 且已被
    2026-12-08 复跑证伪 (CPU_X11 随 35c11cfe 优化从 39.1ms 降到 13.9ms,
    同一 2.67ms upload 口径下收益收敛到 ~5.2x)。该数字已移除, 勿再引用。
  - 可信的 CPU blit vs GPU 合成对照数字只能由 GPU_HARDWARE_RUNNER=true 的
    真机 runner 跑同一 benchmark 产出, 并在产物中注明: GPU 型号 / 驱动版本 /
    OS / 分辨率 / benchtime。缺任一项不得进闸门或对外。
  - 生产路径只在 BackendKind()=="hardware" 时包装 (代码纪律, 与数字无关),
    见 cmd/gox/gpu_present_init.go 文件头 —— 无硬件时最差代价是 GPU_Total
    比 CPU_X11 慢, 这正是该纪律存在的原因, 不需要也不允许用兜底数字量化。
X 服务器 (Xvfb) 是独立进程, 它的 CPU 不进任何一侧的 rusage。
EOF
