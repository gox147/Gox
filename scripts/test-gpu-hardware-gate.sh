#!/usr/bin/env bash
# ============================================================================
# test-gpu-hardware-gate.sh — 硬件可信口径「双闸门 + 逃生阀 + 环境头口径」回归测试
#
# 为什么需要这个脚本 (2026-12-12 第十四窗口):
#   第九~十三窗口给 bench-present-4k.sh / gpu-track-audit.sh 逐层加了硬件身份
#   采集、fail-fast、wgpu 后端 kind 双闸门、逃生阀、环境头诚实性、artifact 身份件。
#   但每一窗口都是「在 /tmp 抽取代码块手工验证、测完清理」——闸门本身从无入库
#   自动化测试。这与 G-4「跳过逻辑有测试钉住, 不是靠 if 猜」的精神相悖: 闸门
#   被改坏无人能拦, 且两脚本闸门代码是逐字复制的双份, 改一处忘一处即漂移。
#   本脚本把这些手工验证固化为 CI 每 push 可跑的黑盒回归。
#
# 测试方法 (黑盒, 不抽取代码片段、不改生产脚本):
#   1. 用 PATH shim 的假 go / 假 nvidia-smi 控制「后端 kind」与「硬件身份」
#      两个外部输入 —— 闸门判定只依赖这两个, 与真机硬件无关, 故兜底 runner 可测;
#   2. 把两个生产脚本各复制两份到临时目录, 用 python 精确插入探针桩:
#        -gate 模式: 环境头块前插 `echo GATE_PASSED; exit 0` —— 闸门放行才到达,
#                    拦截则提前 exit 1, 据此断言退出码;
#        -env  模式: 环境头块后插 `cat <report>; exit 0` —— 断言环境头口径文本;
#   3. 跑 41 场景 × 2 脚本, 断言 exit code + 关键输出串 (含/不含)。
#      S13 为第二十一窗口新增: 带后缀/CSV 占位身份拦截 + 合法型号防误杀。
#      S15 为第二十三窗口新增: <unknown>/undefined/notfound/invalid/PCI BDF/(empty)
#      占位身份拦截 + 合法型号防误杀 (S15d 正向哨兵)。
#      S16 为第二十五窗口新增: 驱动/探针「完整错误句」(Failed to initialize NVML /
#      No devices were found / Error: unable to open display / NVIDIA-SMI has failed)
#      语义关键词兜底拦截 + 合法型号防误杀 (S16c 正向哨兵)。
#      S17 为第二十六窗口新增: 句中 error: 错误句 (hip error: no ROCm devices /
#      driver query error: permission denied) —— S16 的 error:* 只匹配开头, 句中
#      error: 被误判为有效身份; 改为 contains *error:* 兜底 + 合法型号防误杀 (S17c)。
#      S18 为第二十七窗口新增: 句中负义占位词 (device not found / not supported /
#      invalid device / undefined symbol / not available / unknown) —— S10/S11/S13/S15
#      占位表把这些词当整值前缀, 句中形态漏判 → 伪身份放行; 改为 contains 全覆盖 +
#      合法型号正向哨兵防误杀 (S18d)。
#      S19 为第二十八窗口新增: 句中无设备/未分配信号 (GPU unavailable / not detected /
#      missing / absent / disabled / no GPU / unassigned) —— S10~S18 占位表均不含这些词,
#      句中形态漏判 → 伪身份放行; 改为 contains 全覆盖 + 合法型号正向哨兵防误杀 (S19d)。
#      S20 为第二十九窗口新增: 句中缺失/不支持信号 (GPU not present / unsupported GPU)
#      —— 与 S19 的 missing/absent/notdetected 语义等价但字面不同, S10~S19 词表均漏判;
#      改为 contains 全覆盖 + 合法型号正向哨兵防误杀 (S20c)。
#      S21 为第三十窗口新增: 空值/未初始化哨兵 (<nil> / (nil) / uninitialized /
#      not initialized) —— Go fmt 的 nil 哨兵与 DRM 驱动未绑定状态, S10~S20 词表
#      均漏判; 改为 contains 全覆盖 + 合法型号正向哨兵防误杀 (S21c)。
#      S22 为第三十一窗口新增: 不支持/不兼容 GPU 错误句 (No supported GPUs were
#      found / No supported GPU detected / no compatible GPU found) —— 去空格小写后
#      是 nosupportedgpu / nocompatiblegpu, 含 supported 但无 not/un 前缀, S18 的
#      *notsupported* 与 S19/S20 的 *unsupported*/*notpresent* 均漏判; 改为 contains
#      兜底 + 合法型号正向哨兵防误杀 (S22c)。
#      S23 为第三十二窗口新增: WebGPU/DXGI requestAdapter() 无硬件返回
#      (No adapter found / No suitable adapter / no compatible adapter /
#      No DXGI adapter) —— 去空格小写后是 noadapter* 家族, 无 not/un 前缀,
#      S10~S22 词表均漏判 → 伪身份放行; 改为 contains 兜底 + 合法型号正向哨兵
#      (S23c)。
#      S24 为第三十三窗口新增(基建健壮性, 非词表): S14 的变异自证原以硬编码
#      业务语句定位篡改点, 词表改动会使其注入落空而误判失败; 改为结构锚点通用
#      变异, 与业务文本解耦, 不再需要每窗人工同步第三处。
#   4. 两条静态守卫 (与黑盒场景正交, 不执行生产脚本): S12 钉 hardware job
#      跨命令退出码不吞码; S14 钉两脚本闸门函数代码不漂移 (第二十二窗口)。
#      S14 的理由: 两脚本的 identity_is_placeholder / gpu_identity /
#      gpu_backend_kind 是逐字复制的双份, 过去每堵一次 fail-open 都靠人工
#      同步两处 —— S1~S13 各自只测单脚本内部语义, 抓不到「改一处忘一处」
#      的跨脚本漂移 (一份拦住伪身份、另一份仍放行)。S14 从代码层钉死同源。
#
#   闸门逻辑与「机器有没有显卡」无关 (输入全由 shim 合成), 因此本测试在无 GPU
#   的 CI/沙箱上照样覆盖真实闸门代码。它不产出、不校验任何 GPU 性能数字 ——
#   只钉「口径闸门该拦就拦、该放行就放行、环境头说法与实际一致」。
#
# 用法: bash scripts/test-gpu-hardware-gate.sh
# 退出码: 0 全绿; 1 有场景失败 (CI 友好)。
# ============================================================================
set -uo pipefail

REPO="$(cd "$(dirname "$0")/.." && pwd)"
SHIM="$(mktemp -d)"
WORK="$(mktemp -d)"
trap 'rm -rf "$SHIM" "$WORK"' EXIT
REAL_GO="$(command -v go)"

# ---- 假 go: 只接管闸门探针 TestBackendTrackReport 与 go version, 其余交真 go ----
cat > "$SHIM/go" <<EOF
#!/usr/bin/env bash
if [[ "\$*" == *version* ]]; then echo "go version go1.26.2 linux/amd64"; exit 0; fi
for a in "\$@"; do
  if [[ "\$a" == *TestBackendTrackReport* ]]; then
    # FAKE_KIND 为空 => 探针「跑不起来/无输出」=> 闸门 B 应拒绝 (不猜 hardware)
    if [[ -n "\${FAKE_KIND:-software}" ]]; then
      echo "TRACK=wgpu kind=\${FAKE_KIND} backend=wgpu-synthetic available=true"
    fi
    exit 0
  fi
done
exec "${REAL_GO}" "\$@"
EOF

# ---- 假 nvidia-smi: FAKE_GPU_MODEL/DRIVER 控制身份字段 (含 UNKNOWN 模拟「采不到」) ----
cat > "$SHIM/nvidia-smi" <<'EOF'
#!/usr/bin/env bash
case "$*" in
  *name*)           printf '%s\n' "${FAKE_GPU_MODEL:-UNKNOWN (synthetic)}" ;;
  *driver_version*) printf '%s\n' "${FAKE_GPU_DRIVER:-UNKNOWN (synthetic)}" ;;
  *)                printf '%s\n' "UNKNOWN (synthetic)" ;;
esac
exit 0
EOF
chmod +x "$SHIM/go" "$SHIM/nvidia-smi"

# make_variant <脚本名> <目标路径> <gate|env> —— 用唯一锚点精确插桩, 锚点不唯一即失败
make_variant() {
  local script="$1" dst="$2" mode="$3"
  python3 - "$REPO/scripts/$script" "$dst" "$mode" "$script" <<'PY'
import sys
src, dst, mode, name = sys.argv[1:5]
t = open(src, encoding='utf-8').read()
if mode == 'gate':
    if 'audit' in name:
        anchor = '{\n  echo "# gpu-track-audit 环境口径（三轨核销 + 交叉编译矩阵）"'
    else:
        anchor = '{\n  echo "# bench-present-4k 环境口径"'
    assert t.count(anchor) == 1, f'gate 锚点不唯一: count={t.count(anchor)}'
    t = t.replace(anchor, f'echo "GATE_PASSED:{name}"; exit 0\n' + anchor, 1)
else:
    if 'audit' in name:
        anchor = '} > "$REPORT"'
        affix = anchor + '\ncat "$REPORT"; echo "ENV_DONE:' + name + '"; exit 0'
    else:
        anchor = '} | tee "$OUT/present-4k-env.txt"'
        affix = anchor + '\ncat "$OUT/present-4k-env.txt"; echo "ENV_DONE:' + name + '"; exit 0'
    assert t.count(anchor) == 1, f'env 锚点不唯一: count={t.count(anchor)}'
    t = t.replace(anchor, affix, 1)
open(dst, 'w', encoding='utf-8').write(t)
PY
}

PASS=0
FAIL=0
# run_case <脚本> <mode> <场景名> <期望rc> <RUNNER> <REQUIRE> <FAKE_KIND> <MODEL> <DRIVER> <必须含(;分隔)> <不得含(;分隔)>
run_case() {
  local script="$1" mode="$2" label="$3" expect_rc="$4" runner="$5" require="$6" \
        kind="$7" model="$8" driver="$9" contains="${10}" notcontains="${11:-}"
  local variant="$WORK/${script%.sh}_${mode}_${label}.sh"
  make_variant "$script" "$variant" "$mode" || { echo "  ERROR $script/$label 插桩失败"; FAIL=$((FAIL+1)); return; }

  local out rc
  out="$(PATH="$SHIM:$PATH" \
         GPU_HARDWARE_RUNNER="$runner" GPU_REQUIRE_HW_IDENTITY="$require" \
         FAKE_KIND="$kind" FAKE_GPU_MODEL="$model" FAKE_GPU_DRIVER="$driver" \
         bash "$variant" 2>&1)"
  rc=$?

  local err=""
  [[ "$rc" -eq "$expect_rc" ]] || err="rc=$rc (期望 $expect_rc)"
  local tok
  if [[ -n "$contains" ]]; then
    IFS=';' read -ra toks <<<"$contains"
    for tok in "${toks[@]}"; do grep -qF "$tok" <<<"$out" || err="$err; 缺少[$tok]"; done
  fi
  if [[ -n "$notcontains" ]]; then
    IFS=';' read -ra toks <<<"$notcontains"
    for tok in "${toks[@]}"; do grep -qF "$tok" <<<"$out" && err="$err; 不该出现[$tok]"; done
  fi

  if [[ -z "$err" ]]; then
    echo "  PASS  $script / $label"
    PASS=$((PASS+1))
  else
    echo "  FAIL  $script / $label : $err"
    sed 's/^/          | /' <<<"$out"
    FAIL=$((FAIL+1))
  fi
}

ID_OK="NVIDIA A100-SXM4-40GB"
DRV_OK="535.104.05"
ID_BAD="UNKNOWN (synthetic)"
DRV_BAD="UNKNOWN (synthetic)"

echo "硬件可信口径双闸门回归 (黑盒 shim, 无 GPU 硬件) — $(date '+%F %T')"
echo "环境: $(uname -srm) / $(go version)"

for script in gpu-track-audit.sh bench-present-4k.sh; do
  echo "--- $script ---"
  # S1 兜底模式: 未声称硬件 runner => 不触发闸门 => 到达 GATE_PASSED 桩
  run_case "$script" gate "S1_兜底放行" 0 "" "" "software" "" "" \
           "GATE_PASSED:$script" "闸门 A;闸门 B"
  # S2 身份闸门 A: 硬件 runner + 硬闸门, 身份采成 UNKNOWN, 后端 hardware => 仍须拦截
  run_case "$script" gate "S2_身份闸门A拦截" 1 "true" "true" "hardware" "$ID_BAD" "$DRV_BAD" \
           "闸门 A" "GATE_PASSED"
  # S3 后端闸门 B (第十三窗口核心漏洞): 身份完整但 wgpu 落 software => 拦截, 数字不得冒充硬件
  run_case "$script" gate "S3_后端闸门B拦截" 1 "true" "true" "software" "$ID_OK" "$DRV_OK" \
           "闸门 B;software" "GATE_PASSED"
  # S4 探测失败不猜 hardware: 探针无输出 => HW_KIND 空 => 闸门 B 拦截
  run_case "$script" gate "S4_探测失败不猜hardware" 1 "true" "true" "" "$ID_OK" "$DRV_OK" \
           "闸门 B;未探测到" "GATE_PASSED"
  # S5 逃生阀: 显式豁免双硬闸门 => warning + 放行 (仅诊断, 数字不得对外)
  run_case "$script" gate "S5_逃生阀放行带warning" 0 "true" "false" "software" "$ID_BAD" "$DRV_BAD" \
           "GATE_PASSED:$script;::warning::" ""
  # S6 环境头诚实性(豁免态): 不得仍自称 hard fail, 必须写「已豁免…不得对外」
  run_case "$script" env "S6_豁免态环境头口径" 0 "true" "false" "software" "$ID_BAD" "$DRV_BAD" \
           "ENV_DONE:$script;已豁免;不得对外" "任一不过即 hard fail"
  # S7 环境头诚实性(硬闸门态): 全绿时应写「身份采集 + wgpu 后端实测双闸门」与 backend kind
  run_case "$script" env "S7_硬闸门态环境头口径" 0 "true" "true" "hardware" "$ID_OK" "$DRV_OK" \
           "ENV_DONE:$script;wgpu_backend_kind: hardware;双闸门" "已豁免"
  # S8 硬闸门正向放行 (第十五窗口遗漏的成功路径): 身份完整 + 后端 kind=hardware +
  #    双闸门全开 => 闸门应静默放行到达 GATE_PASSED, 且不得带逃生阀 warning。
  #    意义: S1 是「runner 未声称硬件」的兜底放行, S5 是「显式豁免」的放行——
  #    均非「真硬件全绿」路径。缺此场景时, 若闸门 B 判断被从 != hardware 改坏为
  #    == hardware, S3(software 应拦)会失败但「hardware 应放行」无人钉住, 变异
  #    测试只能单向证伪。补 S8 后正向/负向双向都钉死: 全绿真放行 + 无 warning。
  run_case "$script" gate "S8_硬闸门全绿静默放行" 0 "true" "true" "hardware" "$ID_OK" "$DRV_OK" \
           "GATE_PASSED:$script" "::warning::;闸门 A;闸门 B"
  # S9 双闸门同时失败收集全因 (第十七窗口): 身份采集不完整(闸门 A) + wgpu 落 software(闸门 B)
  #    两者同时触发。生产脚本用 gate_fail=0 + 两个独立 if + 末尾统一 exit 1 的设计意图是
  #    「一次收集全部失败原因」。S2(仅 A 失败)/S3(仅 B 失败)只钉住单闸门, 若有人把第二个
  #    if 改成 elif/提前 return, 单闸门场景仍过, 双失败时却只报一条 —— 全因语义静默退化无人拦。
  #    S9 钉死: 双失败必须同时报出「闸门 A」与「闸门 B」, 且不得放行到 GATE_PASSED。
  run_case "$script" gate "S9_双闸门同时失败收集全因" 1 "true" "true" "software" "$ID_BAD" "$DRV_BAD" \
           "闸门 A;闸门 B" "GATE_PASSED"
  # S10 非空占位身份 fail-open 缺口 (第十八窗口): 驱动异常/设备未暴露时,
  #    nvidia-smi / rocm-smi / lspci 可能返回非空但无意义的占位串 (N/A / n/a /
  #    小写 unknown / (null) / 0x0000 / none)。旧闸门 A 只 grep 大写 'UNKNOWN',
  #    这些占位串会被当成「身份完整」蒙混过关 —— 产物带着 gpu_model=N/A 的伪
  #    身份披着全绿闸门出库, 违背「数字必须注明真实硬件/环境」与用户明令拒绝的
  #    「无硬件兜底冒充硬件结论」。S10 钉死: 占位身份必须与 UNKNOWN 同等拦截。
  #    后端特意给 hardware: 单钉闸门 A, 排除闸门 B 混淆 (若 B=software 则双闸门
  #    都会报, 无法证明是身份识别修好的)。
  run_case "$script" gate "S10_占位身份N-A拦截" 1 "true" "true" "hardware" "N/A" "unknown" \
           "闸门 A" "GATE_PASSED"
  # S11 另一类占位串: (null) / 0x0000 / none —— 与 S10 同因不同形态, 防止修复时
  #     只特判 N/A 一种而漏掉其余真实驱动返回形态。
  run_case "$script" gate "S11_占位身份null拦截" 1 "true" "true" "hardware" "(null)" "0x0000" \
           "闸门 A" "GATE_PASSED"
  # S13 带后缀/CSV 占位身份 fail-open (第二十一窗口): 第十八窗口 identity_is_placeholder
  #     用整段精确匹配, 只认裸 "N/A"/"(null)" 等; 真实驱动异常/多卡 CSV 会返回
  #     "N/A, N/A"(smi 多卡) / "[Not Supported] by the NVIDIA driver"(glxinfo) /
  #     "N/A (Graphics Device)" —— 去空格后整段不再是裸占位串, 旧实现误判为有效身份,
  #     闸门 A 放行, 伪身份数字披全绿出库。S13 钉死: 占位值「带后缀/并列」仍须拦截。
  #     后端给 hardware 单钉闸门 A; 同时用合法型号走一次正向放行(见 S13b)防误杀。
  run_case "$script" gate "S13a_占位带CSV拦截" 1 "true" "true" "hardware" "N/A, N/A" "N/A (Graphics Device)" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S13b_占位带后缀拦截" 1 "true" "true" "hardware" "[Not Supported] by the NVIDIA driver" "null, null" \
           "闸门 A" "GATE_PASSED"
  # S13c 防误杀反向哨兵: 合法型号含逗号/括号 (NVIDIA A100, 80GB / Intel(R) UHD Graphics)
  #     不得被前缀通配误判为占位而拒绝真硬件 —— 否则硬件 runner 全被挡, 闸门形同虚设。
  run_case "$script" gate "S13c_合法型号不误杀" 0 "true" "true" "hardware" "NVIDIA A100, 80GB HBM2e" "Intel(R) UHD Graphics 770 (ADL)" \
           "GATE_PASSED:$script" "闸门 A;闸门 B;::warning::"
  # S15 更多真实占位形态 fail-open (第二十三窗口): S10/S11 堵裸占位串、S13 堵带后缀/
  #     CSV 形态, 但 identity_is_placeholder 的前缀表仍漏掉若干驱动/容器异常的
  #     真实返回形态 —— <unknown>(PowerShell/XML 化包裹) / undefined(探针未定义值)
  #     / not found(去空格 notfound) / invalid(无效值) / 0000:00:00.0(lspci -D
  #     空域 PCI BDF) / (empty)(空值)。这些串以当前通配表不覆盖的字符开头, 旧实现
  #     误判为有效身份, 闸门 A 放行 —— 伪身份数字披全绿闸门出库, 违背溯源公理。
  #     后端给 hardware 单钉闸门 A; S15d 合法型号正向哨兵防误杀真硬件。
  run_case "$script" gate "S15a_尖括号与undefined占位拦截" 1 "true" "true" "hardware" "<unknown>" "undefined" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S15b_notfound与invalid占位拦截" 1 "true" "true" "hardware" "not found" "invalid" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S15c_PCIBDF与empty占位拦截" 1 "true" "true" "hardware" "0000:00:00.0" "(empty)" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S15d_合法型号不误杀" 0 "true" "true" "hardware" "NVIDIA A100-SXM4-40GB" "AMD Radeon RX 7900 XTX" \
           "GATE_PASSED:$script" "闸门 A;闸门 B;::warning::"
  # S16 驱动/探针错误句 fail-open (本窗口): S10/S11/S13/S15 堵的都是「短占位值」
  #     (N/A / undefined / PCI BDF ...), 但 nvidia-smi / glxinfo 在驱动异常或容器
  #     无设备时会返回「完整错误句」—— "Failed to initialize NVML: Driver/library
  #     version mismatch" / "No devices were found" / "Error: unable to open display"
  #     / "NVIDIA-SMI has failed because it couldn't communicate ..."。这些串去空格
  #     后以下划线外的词开头, 旧前缀表不覆盖, 被误判为有效身份 —— 伪身份数字披
  #     全绿闸门出库, 违背溯源公理。修复改成语义关键词 contains 兜底 (见生产脚本)。
  #     后端给 hardware 单钉闸门 A; S16c 合法型号正向哨兵防 contains 误杀真硬件。
  run_case "$script" gate "S16a_驱动初始化失败句拦截" 1 "true" "true" "hardware" "Failed to initialize NVML: Driver/library version mismatch" "No devices were found" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S16b_探针错误句拦截" 1 "true" "true" "hardware" "Error: unable to open display" "NVIDIA-SMI has failed because it couldn't communicate" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S16c_合法型号不误杀" 0 "true" "true" "hardware" "NVIDIA A100-SXM4-40GB" "AMD Radeon RX 7900 XTX" \
           "GATE_PASSED:$script" "闸门 A;闸门 B;::warning::"
  # S17 句中 error: 错误句 fail-open (本窗口): S16 追加的语义兜底中 failed/unable/
  #     nodevice 都是 contains, 唯独 error: 写成前缀匹配 error:* —— 真实驱动/容器
  #     异常句常把 error: 放在句中 ("hip error: no ROCm devices" / "driver query
  #     error: permission denied"), 去空格后不以 error: 开头, 又不含 failed/unable/
  #     nodevice, 旧表判「有效身份」放行 —— 伪身份数字披全绿闸门出库。修复改成
  #     contains *error:* (见生产脚本两处逐字同步)。后端给 hardware 单钉闸门 A;
  #     S17c 合法型号正向哨兵防 contains 误杀真硬件。
  run_case "$script" gate "S17a_ROCm句中error拦截" 1 "true" "true" "hardware" "hip error: no ROCm devices" "AMD Radeon RX 7900 XTX" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S17b_驱动句中error拦截" 1 "true" "true" "hardware" "NVIDIA A100-SXM4-40GB" "Warning: driver query error: permission denied" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S17c_合法型号不误杀" 0 "true" "true" "hardware" "NVIDIA A100-SXM4-40GB" "AMD Radeon RX 7900 XTX" \
           "GATE_PASSED:$script" "闸门 A;闸门 B;::warning::"
  # S18 句中负义占位词 fail-open (本窗口): S10/S11/S13/S15 的占位表把 notfound/invalid/
  #     undefined/notavailable/[notsupported] 当「整值前缀」(* 仅尾部), 但真实驱动/容器
  #     错误句把它们放句中 (去空格后词在中间): "device not found on this host" /
  #     "OpenGL renderer not supported by driver" / "driver reported invalid device" /
  #     "probe symbol undefined at load" / "device not available in container" /
  #     "adapter unknown on this runner"。旧表判「有效身份」→ 闸门 A 放行 → 伪身份
  #     披全绿闸门出库, 违背溯源公理。改为 contains 全覆盖句中形态; S18d 合法型号哨兵防误杀。
  run_case "$script" gate "S18a_句中notfound与notsupported拦截" 1 "true" "true" "hardware" "device not found on this host" "OpenGL renderer not supported by driver" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S18b_句中invalid与undefined拦截" 1 "true" "true" "hardware" "driver reported invalid device" "probe symbol undefined at load" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S18c_句中notavailable与unknown拦截" 1 "true" "true" "hardware" "device not available in container" "adapter unknown on this runner" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S18d_合法型号不误杀" 0 "true" "true" "hardware" "NVIDIA A100-SXM4-40GB" "AMD Radeon RX 7900 XTX" \
           "GATE_PASSED:$script" "闸门 A;闸门 B;::warning::"
  # S19 句中无设备/未分配信号 fail-open (本窗口): S10~S18 占位表 (前缀 + contains 负义词
  #     + 错误句) 均不含 unavailable/not detected/missing/absent/disabled/no GPU/unassigned,
  #     真实容器/驱动无硬件错误句把它们放句中 (去空格小写后词在中间):
  #     "GPU unavailable in this container" / "NVIDIA driver not detected on host" /
  #     "device missing after reboot" / "graphics adapter absent" /
  #     "GPU disabled by policy" / "no GPU present on system" /
  #     "VGA compatible controller: unassigned" —— 旧表判「有效身份」→ 闸门 A 放行 →
  #     伪身份披全绿闸门出库, 违背溯源公理。改为 contains 全覆盖句中形态; S19d 合法型号哨兵防误杀。
  run_case "$script" gate "S19a_句中unavailable与notdetected拦截" 1 "true" "true" "hardware" "GPU unavailable in this container" "NVIDIA driver not detected on host" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S19b_句中missing与absent拦截" 1 "true" "true" "hardware" "device missing after reboot" "graphics adapter absent" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S19c_句中disabled与nogpu与unassigned拦截" 1 "true" "true" "hardware" "GPU disabled by policy" "VGA compatible controller: unassigned (no GPU present)" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S19d_合法型号不误杀" 0 "true" "true" "hardware" "NVIDIA RTX A6000" "Mesa Intel(R) Xe Graphics" \
           "GATE_PASSED:$script" "闸门 A;闸门 B;::warning::"
  # S20 句中缺失/不支持信号 fail-open (本窗口): S10~S19 占位表覆盖 missing/absent/
  #     unavailable/not detected/no GPU/unassigned, 但驱动/容器还会返回
  #     "GPU not present on this runner" / "VGA device not present" /
  #     "unsupported GPU in this container" / "driver reports unsupported device"。
  #     去空格小写后是 notpresent / unsupported, 与 S19 语义等价但字面不同;
  #     旧表判「有效身份」→ 闸门 A 放行 → 伪身份披全绿出库, 违背溯源公理。
  #     后端给 hardware 单钉闸门 A; S20c 合法型号正向哨兵防 contains 误杀真硬件。
  run_case "$script" gate "S20a_句中notpresent拦截" 1 "true" "true" "hardware" "GPU not present on this runner" "VGA device not present" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S20b_句中unsupported拦截" 1 "true" "true" "hardware" "unsupported GPU in this container" "driver reports unsupported device" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S20c_合法型号不误杀" 0 "true" "true" "hardware" "NVIDIA A100-SXM4-40GB" "AMD Radeon RX 7900 XTX" \
           "GATE_PASSED:$script" "闸门 A;闸门 B;::warning::"
  # S21 空值/未初始化哨兵 fail-open (本窗口): S10~S20 占位表覆盖 N/A/null/none/
  #     (empty)/unknown/notfound/.../missing/unsupported 等, 但 Go 探测链把 nil
  #     interface/pointer 经 fmt 输出 "<nil>" / "(nil)", DRM 节点存在但驱动未绑定时
  #     返回 "uninitialized" / "GPU not initialized"。去空格小写后是 nil /
  #     uninitialized / notinitialized, 不含 S10~S20 任何词 → 旧表判「有效身份」→
  #     闸门 A 放行 → 伪身份披全绿出库, 违背溯源公理。后端给 hardware 单钉闸门 A;
  #     S21c 合法型号正向哨兵防 contains 误杀真硬件。
  run_case "$script" gate "S21a_nil空值哨兵拦截" 1 "true" "true" "hardware" "<nil>" "(nil)" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S21b_uninitialized拦截" 1 "true" "true" "hardware" "uninitialized" "GPU not initialized" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S21c_合法型号不误杀" 0 "true" "true" "hardware" "NVIDIA RTX A6000" "Mesa Intel(R) Xe Graphics" \
           "GATE_PASSED:$script" "闸门 A;闸门 B;::warning::"
  # S22 不支持/不兼容 GPU 错误句 fail-open (本窗口): S10~S21 占位表认 notsupported/
  #     unsupported/notpresent, 但 "No supported GPUs were found" /
  #     "No supported GPU detected" / "no compatible GPU found" 去空格小写后是
  #     nosupportedgpu / nocompatiblegpu —— 有 supported 但无 not/un 前缀, 旧表判
  #     「有效身份」→ 闸门 A 放行 → 伪身份披全绿出库, 违背溯源公理。后端给 hardware
  #     单钉闸门 A; S22c 合法型号正向哨兵防 contains 误杀真硬件。
  run_case "$script" gate "S22a_NoSupportedGPU拦截" 1 "true" "true" "hardware" "No supported GPUs were found" "No supported GPU detected" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S22b_NoCompatibleGPU拦截" 1 "true" "true" "hardware" "no compatible GPU found" "535.104.05" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S22c_合法型号不误杀" 0 "true" "true" "hardware" "NVIDIA RTX A6000" "AMD Radeon RX 7900 XTX" \
           "GATE_PASSED:$script" "闸门 A;闸门 B;::warning::"
  # S23 no...adapter 错误句 fail-open (本窗口): S10~S22 占位表认 nogpu/notfound/
  #     nocompatiblegpu, 但 "No adapter found" / "No suitable adapter" /
  #     "no compatible adapter" / "No DXGI adapter" 去空格小写后是 noadapterfound /
  #     nosuitableadapter / nocompatibleadapter / nodxgiadapter —— 无 not/un 前缀,
  #     旧表判「有效身份」→ 闸门 A 放行 → 伪身份披全绿出库, 违背溯源公理。后端给
  #     hardware 单钉闸门 A; S23c 合法型号正向哨兵防 contains 误杀真硬件。
  run_case "$script" gate "S23a_NoAdapter拦截" 1 "true" "true" "hardware" "No adapter found" "No suitable adapter" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S23b_NoDXGIAdapter拦截" 1 "true" "true" "hardware" "no compatible adapter" "No DXGI adapter" \
           "闸门 A" "GATE_PASSED"
  run_case "$script" gate "S23c_合法型号不误杀" 0 "true" "true" "hardware" "NVIDIA RTX A6000" "AMD Radeon RX 7900 XTX" \
           "GATE_PASSED:$script" "闸门 A;闸门 B;::warning::"
done

# ---- S12 workflow 静态守卫 (2026-12-14 第二十窗口): 把「可信数字 job」的
#      跨命令退出码传播钉进回归, 防止 set -e 被误删回退成吞码 fail-open。 ----
# 为什么单列一节而不复用 run_case: 上面 S1~S11 黑盒测的是两个脚本内部的闸门
# 语义, 但 hardware job 的 run 块是「两个脚本串行」的调用方, 调用方若只有
# `set -o pipefail` 没有 `-e`, 首脚本闸门 exit 1 会被尾脚本 exit 0 吞掉 ——
# 闸门再严也只是被调用, step 照样假绿、artifact 照样以 hardware 名义上传。
# 这一层与脚本内部逻辑正交, 必须单独钉。解析 YAML (不 eval、不执行) 取
# hardware job「三轨核销 + 4K 基准」step 的 run/env, 断言:
#   (1) run 块含 set -e 语义 (-e 或 -eo/-euo pipefail 均可);
#   (2) 两个脚本都在 set -e 行之后才被调用 (顺序保护);
#   (3) env 注入 GPU_HARDWARE_RUNNER=true 与 GPU_REQUIRE_HW_IDENTITY=true。
python3 - "$REPO/.github/workflows/gpu-present.yml" <<'PY'
import sys
try:
    import yaml
except ImportError:
    print("  SKIP  S12_workflow退出码守卫 (PyYAML 不可用)")
    sys.exit(0)
wf = sys.argv[1]
d = yaml.safe_load(open(wf, encoding='utf-8'))
hw = d.get('jobs', {}).get('hardware')
errs = []
if not isinstance(hw, dict):
    errs.append('缺 jobs.hardware')
else:
    target = None
    for s in hw.get('steps', []):
        if isinstance(s, dict) and 'run' in s and 'gpu-track-audit.sh' in s['run']:
            target = s
            break
    if target is None:
        errs.append('未找到调用 gpu-track-audit.sh 的 hardware step')
    else:
        run = target['run']
        lines = [l.strip() for l in run.splitlines() if l.strip() and not l.strip().startswith('#')]
        # (1) set -e 语义: -e 单独或组合 (-eo / -euo 等), 不含 -e 即失败
        sete_idx = next((i for i, l in enumerate(lines)
                         if l.startswith('set ') and ('-e' in l.split()[1])), None)
        if sete_idx is None:
            errs.append('run 块缺 set -e (单 -o pipefail 会吞首脚本失败)')
        # (2) 两脚本调用须在 set -e 之后
        for script in ('gpu-track-audit.sh', 'bench-present-4k.sh'):
            call_idx = next((i for i, l in enumerate(lines) if script in l), None)
            if call_idx is None:
                errs.append(f'run 块未调用 {script}')
            elif sete_idx is not None and call_idx < sete_idx:
                errs.append(f'{script} 调用在 set -e 之前')
        # (3) env 注入齐全
        env = target.get('env', {}) or {}
        if env.get('GPU_HARDWARE_RUNNER') != 'true':
            errs.append('env 缺 GPU_HARDWARE_RUNNER=true')
        if env.get('GPU_REQUIRE_HW_IDENTITY') != 'true':
            errs.append('env 缺 GPU_REQUIRE_HW_IDENTITY=true')
if errs:
    print('  FAIL  S12_workflow退出码守卫 : ' + '; '.join(errs))
    sys.exit(1)
print('  PASS  S12_workflow退出码守卫 (hardware step: set -e + 双脚本顺序 + env 注入)')
PY
if [[ $? -eq 0 ]]; then PASS=$((PASS+1)); else FAIL=$((FAIL+1)); fi

# ---- S14 闸门函数跨脚本防漂移静态守卫 (2026-12-14 第二十二窗口):
#      两个生产脚本的 identity_is_placeholder / gpu_identity / gpu_backend_kind
#      是逐字复制的双份; S1~S13 只测单脚本内部语义, 抓不到「改一处忘一处」的漂移
#      (一份拦住伪身份、另一份仍放行)。这里直接对两脚本原文做同源比对 (去注释/
#      空行后逐行相等), 并做变异自证: 若比对器对人为篡改不敏感, 守卫自身判失败。
#      只读原文、不执行生产脚本、不碰硬件, 与 S1~S13 黑盒场景正交。 ----
python3 - "$REPO/scripts/gpu-track-audit.sh" "$REPO/scripts/bench-present-4k.sh" <<'PY'
import sys

def extract(text):
    lines = text.splitlines()
    # 三函数在两脚本中连续出现; 以函数定义行为锚点, 以 gpu_backend_kind 函数体
    # 的行首 '}' 为终点。锚点缺失/重复即抛错, 绝不静默放过 (跳过即失效)。
    starts = [i for i, l in enumerate(lines) if l.startswith('identity_is_placeholder()')]
    if len(starts) != 1:
        raise AssertionError(f'identity_is_placeholder 锚点不唯一: {len(starts)}')
    g = [i for i, l in enumerate(lines) if l.startswith('gpu_backend_kind()')]
    if len(g) != 1:
        raise AssertionError(f'gpu_backend_kind 锚点不唯一: {len(g)}')
    end = next((i for i in range(g[0], len(lines)) if lines[i] == '}'), None)
    if end is None:
        raise AssertionError('gpu_backend_kind 函数体未闭合')
    kept = []
    for l in lines[starts[0]:end + 1]:
        s = l.strip()
        if s and not s.startswith('#'):
            kept.append(s)
    return kept

audit = open(sys.argv[1], encoding='utf-8').read()
bench = open(sys.argv[2], encoding='utf-8').read()
a, b = extract(audit), extract(bench)

# 变异自证 (第三十三窗口 S24): 旧版以硬编码字符串
#   '  local out\n  out=$(go test' 定位篡改点 —— 任一 fail-open 词表修复改写该语句,
#   注入即落空 (mutant==bench), 守卫反而误判失败, 迫使每窗人工同步第三处锚点。
#   改为只依赖 extract() 同款结构锚点, 在被比对的连续函数区间内插入标记行,
#   与任何业务语句文本解耦: 词表怎么改都不需要同步这里。
def mutate_at_function_body(text):
    lines = text.splitlines()
    s = [i for i, l in enumerate(lines) if l.startswith('identity_is_placeholder()')]
    if len(s) != 1:
        raise AssertionError(f'变异起点锚点不唯一: {len(s)}')
    g = [i for i, l in enumerate(lines) if l.startswith('gpu_backend_kind()')]
    if len(g) != 1:
        raise AssertionError(f'变异终点锚点不唯一: {len(g)}')
    e = next((i for i in range(g[0], len(lines)) if lines[i] == '}'), None)
    if e is None:
        raise AssertionError('变异区间未闭合')
    lines.insert(s[0] + 1, '  local __s14_mutant=1')
    return '\n'.join(lines)

try:
    mutant = mutate_at_function_body(bench)
    m = extract(mutant)
except AssertionError as e:
    print(f'  FAIL  S14_闸门函数防漂移守卫 : 变异自证注入失败 {e}')
    sys.exit(1)
if m == a or m == b:
    print('  FAIL  S14_闸门函数防漂移守卫 : 变异自证失败(比对器对篡改不敏感)')
    sys.exit(1)

if a != b:
    import difflib
    print(f'  FAIL  S14_闸门函数防漂移守卫 : 两脚本闸门代码已漂移 (audit={len(a)}行 bench={len(b)}行)')
    for line in list(difflib.unified_diff(a, b, 'gpu-track-audit.sh', 'bench-present-4k.sh', lineterm=''))[:40]:
        print('        ' + line)
    sys.exit(1)
print(f'  PASS  S14_闸门函数防漂移守卫 (三函数逐行同源, 各 {len(a)} 行; 变异自证通过)')
PY
if [[ $? -eq 0 ]]; then PASS=$((PASS+1)); else FAIL=$((FAIL+1)); fi

echo "============================================================"
echo "结果: PASS=$PASS FAIL=$FAIL"
if [[ "$FAIL" -gt 0 ]]; then
  echo "::error::硬件可信口径闸门回归 $FAIL 场景失败 —— 闸门语义可能被改坏, 修好再合"
  exit 1
fi
echo "全部闸门语义钉住: 身份闸门 A / 后端闸门 B / 探测失败拒绝 / 逃生阀 / 环境头两态口径 / 硬闸门全绿正向放行 / 双闸门同时失败收集全因 / 非空占位身份识别 (N/A / 小写 unknown / null / 0x0000) / 带后缀与 CSV 占位身份识别 (S13, 含合法型号防误杀) / 真实异常占位形态识别 (S15: <unknown>/undefined/notfound/invalid/PCI BDF/(empty), 含合法型号防误杀) / 驱动错误句语义兜底识别 (S16: Failed to initialize NVML / No devices were found / Error: unable to open display / NVIDIA-SMI has failed, 含合法型号防误杀) / 句中 error: 错误句识别 (S17: hip error / driver query error, contains 语义, 含合法型号防误杀) / 句中负义占位词识别 (S18: not found / not supported / invalid / undefined / not available / unknown, contains 语义, 含合法型号防误杀) / 句中无设备与未分配信号识别 (S19: unavailable / not detected / missing / absent / disabled / no GPU / unassigned, contains 语义, 含合法型号防误杀) / 句中缺失与不支持信号识别 (S20: not present / unsupported, contains 语义, 含合法型号防误杀) / 空值与未初始化哨兵识别 (S21: <nil> / (nil) / uninitialized / not initialized, contains 语义, 含合法型号防误杀) / 不支持与不兼容错误句识别 (S22: No supported GPUs were found / no compatible GPU found, contains 语义, 含合法型号防误杀) / no...adapter 错误句识别 (S23: No adapter found / No suitable adapter / no compatible adapter / No DXGI adapter, contains 语义, 含合法型号防误杀) / hardware job 退出码不吞码 (S12) / 两脚本闸门函数跨脚本同源防漂移 (S14, 含变异自证)。"
exit 0
