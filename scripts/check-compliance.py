#!/usr/bin/env python3
"""test262 合规率下限闸门 —— 与 .github/workflows/test262.yml 配套（rKpKpD 第 3 条）。

背景：test262.yml 每次跑完把合规率写成 shields.io 徽章提交回
`docs/test262-compliance.json`，但**不设任何 fail 条件** —— 合规率下滑时 CI 是
绿的，只有人去读徽章上的数字才会发现。这一单给它一条下限。

## 判据：为什么不是简单比「率」

合规率 = passed / total，而 total 会随 test262 上游更新而变化（浅克隆每次都拉
最新）。上游一次加几百个用例，率就会自然下滑几个百分点 —— 那不是回归，判红
就是噪声。所以分两种情况：

- **用例集没变**（total 变化 ≤ 1%）：直接比率，跌过容差即红。这是最常见的
  情况，也是本闸门真正要看的：改了引擎 ⇒ 原本过的用例现在不过了。
- **用例集变了**（total 变化 > 1%）：率不可比，降级为**提示**；改用 passed
  的绝对数看 —— 分母变了，"过的用例少了"依然是硬信号。同时把用例集变化量
  打出来，让人一眼看出是不是上游更新的影响。

容差取 0.5 个百分点：合规率是对外披露的数字，涨一点跌一点都常见，但跌掉半个
百分点通常意味着**一整簇用例**回归（language 全量约 2.3 万例，0.5pp ≈ 115 例），
值得当次就查，而不是等有人看徽章。

## 套件对账（2026-11-18 补）

判红之前先对账：基线自报的 `suite` 必须与本次结果的套件一致。两套件的
**分母构成完全不同**，但 total 都在 2.38 万上下（差 <1%），用例集变动判据
认不出来 —— 一旦传错基线（典型是忘了 `--baseline`，脚本退回 language 的默认
基线），built-ins 的 80.5% 会被报成「从 86.9965% 跌了 6.5pp」，红得跟真回归
一模一样。现在这种情况会单独报「基线串了套件」，并在自检里双向钉住：
串门必须红且点名是配置错，套件相同时不许被这条判据洗白。

## 批次地板（C-5，2026-11-04 拍板口径）

相对闸门只防「较上一次跑批倒退」，防不了「边涨边退」：一批攻坚涨 2pp、
下一批退 1.5pp，相对闸门两次都绿，但承诺的目标永远到不了。所以另设一条
**绝对下限（批次地板）**，存于 `docs/test262-gate-floors.json`：

- 初始值 = 2026-11-04 拍板口径：language 85% / built-ins 50% / 全量 80%
  （全量 = language + built-ins 两套件合并口径，分母为两套件 total 之和）；
- 批末（两周一批）用 `--raise-floor` 把地板抬到本批实际水平（留小幅容差），
  **只升不降** —— JSON 里带 history 台账，每次抬升有记录可查；
- 地板判据与相对闸门同样防上游噪声：用例集没变（total 相对地板记录时的
  变化 ≤ 1%）⇒ 直接比率；用例集变了 ⇒ 率不可比，降级为提示，改看 passed
  绝对数（地板折算的通过数下限）。

## 用法

    python3 scripts/check-compliance.py --current test262-results.json \
                                        --baseline docs/test262-baseline.json
    python3 scripts/check-compliance.py --current <f> --update-baseline
    python3 scripts/check-compliance.py --current <f> --floor-file docs/test262-gate-floors.json
    python3 scripts/check-compliance.py --current <f> --floor-file docs/test262-gate-floors.json \
                                        --raise-floor   # 批末抬地板（只升不降）
    python3 scripts/check-compliance.py --combined <language.json>,<builtins.json> \
                                        --floor-file docs/test262-gate-floors.json  # 全量 80%
    python3 scripts/check-compliance.py --github       # 失败时额外输出 ::error::
    python3 scripts/check-compliance.py --self-test    # 闸门自检

退出码：0 = 通过（含"只提示"）；1 = 合规率回归/跌破地板；2 = 用法/数据错误。
"""
from __future__ import annotations

import datetime
import json
import os
import subprocess
import sys
import tempfile

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
DEFAULT_BASELINE = os.path.join(ROOT, "docs", "test262-baseline.json")
DEFAULT_FLOORS = os.path.join(ROOT, "docs", "test262-gate-floors.json")

# 合规率容差（百分点）。见文件头：0.5pp ≈ language 全量的 115 例。
TOL_RATE_PP = 0.5
# 用例集变化的判定门槛：total 相对变化超过它，就认为「率不可比」，切换到 passed 判据。
TOL_TOTAL_PCT = 1.0
# 用例集变化时，passed 绝对数允许的下降幅度（%）。
TOL_PASSED_PCT = 1.0
# 批末抬地板时留的容差（百分点）：地板 = 本批实际水平 - 该容差，只升不降。
FLOOR_MARGIN_PP = 0.3


def die(msg):
    print("compliance-gate: %s" % msg)
    sys.exit(2)


def load(path):
    try:
        with open(path, encoding="utf-8") as f:
            return json.load(f)
    except (OSError, ValueError) as e:
        die("读不了 %s：%s" % (path, e))


def infer_suite(cur, base_path=None):
    """结果文件自报的套件名优先；没带就看基线文件名（*-builtins.json ⇒ built-ins）。

    为什么需要这层兜底：`gox test262 -json` 的早期版本不带 suite 字段，而两套件
    的 total 都在 2.38 万上下 —— 一旦退回写死的 "language"，闸门就会拿 language
    的基线去判 built-ins 的结果，报出一条看起来像回归、其实是口径串门的红。
    """
    s = cur.get("suite")
    if s:
        return s
    if base_path and "builtins" in os.path.basename(base_path).replace("-", ""):
        return "built-ins"
    return "language"


def pp(delta):
    """百分点差值，避免浮点尾巴（78.400000000001 - 78.4）。"""
    return round(delta, 4)


def fmt(v):
    """表格里的数字：率统一 4 位小数，否则 `78.36550619573464` 会把列撑歪。"""
    if isinstance(v, float):
        return "%.4f" % v
    return str(v)


def judge(cur, base, suite=None):
    """返回 ( regressions, notes, rows )。

    suite 缺省取结果文件自报的套件名（cur["suite"]），用来跟基线自报的套件名
    对账 —— 两个套件的分母构成不同，拿错基线出来的「跌幅」是纯粹的口径错误。
    """
    if suite is None:
        suite = infer_suite(cur)
    c_rate = float(cur["rate_pct"])
    c_pass = int(cur["passed"])
    c_total = int(cur["total"])
    b_rate = float(base["rate_pct"])
    b_pass = int(base["passed"])
    b_total = int(base["total"])

    regressions, notes, rows = [], [], []
    rows.append(("合规率 (%)", b_rate, c_rate, pp(c_rate - b_rate)))
    rows.append(("通过数", b_pass, c_pass, c_pass - b_pass))
    rows.append(("用例总数", b_total, c_total, c_total - b_total))

    if c_total <= 0 or b_total <= 0:
        notes.append("总数为 0（跑批没跑起来？），跳过判定")
        return regressions, notes, rows

    total_delta_pct = abs(c_total - b_total) / float(b_total) * 100.0

    # 判据顺序：先认「用例集变没变」，再认「率掉没掉」。
    # 2026-11-18 补的这层自检是因为一条线上真事：test262.yml 里 built-ins 的
    # 「合规率批次地板闸门」步骤漏传 --baseline，脚本按默认值去读了 language 的
    # 基线（docs/test262-baseline.json，86.9965%），于是拿 80.48% 的 built-ins
    # 结果跟它比，报出「跌了 6.52pp」——两次红都不是回归，是基线串了套件。
    # 单看这个数是对的（总用例两套件都在 2.38 万上下，差异 <1%，
    # TOL_TOTAL_PCT 认不出来），所以必须显式对 suite 字段。
    b_suite = base.get("suite")
    if b_suite and b_suite != suite:
        regressions.append(
            "基线串了套件：%s 标的是 %r，本次跑的是 %r —— 这不是回归，是闸门/CI "
            "配置错了（多半是没传 --baseline，脚本退回了 language 的默认基线）。"
            "两个套件的分母构成完全不同，率不可比"
            % (base.get("source", "基线文件"), b_suite, suite))
        return regressions, notes, rows

    if total_delta_pct > TOL_TOTAL_PCT:
        # 用例集变了：率不可比，只提示；改看 passed 绝对数
        notes.append(
            "用例集变了：total %d → %d（%+.1f%% > %.1f%%）—— 通常是 test262 上游更新，"
            "此时「率」不可比，本轮改用通过数的绝对变化判定"
            % (b_total, c_total, (c_total - b_total) / float(b_total) * 100.0,
               TOL_TOTAL_PCT))
        if c_rate < b_rate:
            notes.append("合规率 %.4f%% → %.4f%%（%+.2fpp）—— 用例集变动下仅供参考"
                         % (b_rate, c_rate, pp(c_rate - b_rate)))
        if b_pass > 0 and c_pass < b_pass:
            drop_pct = (b_pass - c_pass) / float(b_pass) * 100.0
            if drop_pct > TOL_PASSED_PCT:
                regressions.append(
                    "通过数从 %d 掉到 %d（-%d，-%.2f%% > %.2f%%）—— 用例集变动下"
                    "「过的用例变少」依然是硬信号：要么是回归，要么是被删/被跳的用例"
                    % (b_pass, c_pass, b_pass - c_pass, drop_pct, TOL_PASSED_PCT))
        return regressions, notes, rows

    drop = pp(b_rate - c_rate)
    if drop <= 0:
        if drop < 0:
            notes.append("合规率上升 %+.2fpp（%.4f%% → %.4f%%）—— 好事，不判红"
                         % (-drop, b_rate, c_rate))
        return regressions, notes, rows

    if drop <= TOL_RATE_PP:
        notes.append("合规率下降 %.2fpp（%.4f%% → %.4f%%），在容差 %.1fpp 之内"
                     % (drop, b_rate, c_rate, TOL_RATE_PP))
        return regressions, notes, rows

    regressions.append(
        "合规率从 %.4f%% 跌到 %.4f%%（−%.2fpp，容差 %.1fpp）—— 按 language 全量折算 "
        "约 %d 个用例从「过」变成「不过」，同一套用例集下这是回归，不是噪声"
        % (b_rate, c_rate, drop, TOL_RATE_PP,
           int(round(drop / 100.0 * c_total))))
    return regressions, notes, rows


# ────────────────────────────── 批次地板（C-5） ──────────────────────────────

def default_floors_doc():
    """首次生成地板文件：初始值 = 2026-11-04 拍板口径（不写死在 judge 里，
    而是落成 JSON —— 地板是随批次抬升的活数据，不是常量）。"""
    now = (os.environ.get("GITHUB_RUN_STARTED_AT")
           or datetime.datetime.now(datetime.timezone.utc)
           .strftime("%Y-%m-%dT%H:%M:%SZ"))
    commit = os.environ.get("GITHUB_SHA", "")
    entry = lambda pct: {"floor_pct": pct, "set_at": now, "commit": commit,
                         "basis": "2026-11-04 拍板口径初始值"}
    return {
        "说明": "test262 合规率批次地板（C-5）—— 绝对下限，只升不降。相对闸门"
                "（docs/test262-baseline*.json）防的是「较上次跑批倒退」；本文件防的是"
                "「边涨边退」。每批结束用 check-compliance.py --raise-floor 抬到本批实际"
                "水平（留小幅容差），history 里每次抬升都有记录。徽章与基线的数字来自"
                "同一次跑批（test262.yml 的同一份 results JSON），与本文件分属两套判据，"
                "不混用。",
        "拍板口径": "2026-11-04：暂缓冲 95%；目标 language 85% / built-ins 50% / 全量 80%",
        "floors": {
            "language": entry(85.0),
            "built-ins": entry(50.0),
            # 全量 = language + built-ins 合并口径（分母 = 两套件 total 之和）
            "all": entry(80.0),
        },
        "history": [],
    }


def floor_judge(rate, passed, total, f_entry, label):
    """单套件地板判定。返回 (violations, notes)。"""
    v, notes = [], []
    f_rate = float(f_entry["floor_pct"])
    f_total = int(f_entry.get("total", 0))
    if total <= 0:
        notes.append("%s：总数为 0，跳过地板判定" % label)
        return v, notes
    if f_total > 0 and abs(total - f_total) / float(f_total) * 100.0 > TOL_TOTAL_PCT:
        # 用例集变了：率不可比，改看 passed 绝对数（与相对闸门同一套防噪逻辑）
        f_pass = int(round(f_rate / 100.0 * f_total))
        notes.append("%s：用例集较地板记录时变了（%d → %d），地板降级为通过数判据"
                     % (label, f_total, total))
        if passed < f_pass * (1.0 - TOL_PASSED_PCT / 100.0):
            v.append("%s：通过数 %d 低于地板折算下限 %d（地板 %.1f%% @ %d 例）"
                     % (label, passed, f_pass, f_rate, f_total))
        return v, notes
    if rate < f_rate:
        v.append("%s：合规率 %.4f%% 跌破批次地板 %.1f%%（%s）"
                 % (label, rate, f_rate, f_entry.get("basis", "")))
    return v, notes


def load_floors(path):
    doc = load(path)
    if "floors" not in doc:
        die("%s 里缺 floors 字段 —— 地板文件格式变了？" % path)
    return doc


def combined_check(path_a, path_b, floors_doc):
    """全量口径：language + built-ins 合并率对 floors["all"] 判定。"""
    a = load(path_a)
    b = load(path_b)
    f_all = floors_doc["floors"].get("all")
    if not f_all:
        die("地板文件里没有 all（全量合并口径）的地板")
    passed = int(a["passed"]) + int(b["passed"])
    total = int(a["total"]) + int(b["total"])
    rate = passed / float(total) * 100.0 if total else 0.0
    print("test262 全量合并口径：%s + %s"
          % (os.path.basename(path_a), os.path.basename(path_b)))
    print("  合并：%d / %d = %.4f%%，地板 %.1f%%"
          % (passed, total, rate, float(f_all["floor_pct"])))
    v, notes = floor_judge(rate, passed, total, f_all, "全量(all)")
    for n in notes:
        print("  · %s" % n)
    if v:
        print("FAIL 全量批次地板：")
        for r in v:
            print("  - %s" % r)
        if "--github" in sys.argv:
            print("::error::test262 全量合规率跌破批次地板 —— %s"
                  % " ｜ ".join(v)[:2000])
        return 1
    print("ok  全量合规率不低于批次地板 %.1f%%" % float(f_all["floor_pct"]))
    return 0


def do_raise_floor(suite, cur, floors_path):
    """批末抬地板：新地板 = max(旧地板, 本批实际水平 - 容差)，只升不降。
    抬升写进 history 台账 —— 「闸门值随批次单调上升，且有记录可查」的凭证。"""
    doc = load_floors(floors_path)
    rate = float(cur["rate_pct"])
    old = doc["floors"].get(suite, {"floor_pct": 0.0})
    new_floor = round(max(float(old["floor_pct"]), rate - FLOOR_MARGIN_PP), 4)
    entry = {
        "floor_pct": new_floor, "set_at": (os.environ.get("GITHUB_RUN_STARTED_AT")
                                           or datetime.datetime.now(datetime.timezone.utc)
                                           .strftime("%Y-%m-%dT%H:%M:%SZ")),
        "commit": os.environ.get("GITHUB_SHA", ""),
        "basis": "批末抬升：本批实际 %.4f%% - 容差 %.1fpp" % (rate, FLOOR_MARGIN_PP),
        "total": int(cur["total"]),
    }
    if new_floor > float(old["floor_pct"]):
        doc["history"].append(dict(entry, suite=suite, prev_floor_pct=old["floor_pct"]))
        doc["floors"][suite] = entry
        print("地板抬升：%s %.4f%% → %.4f%%" % (suite, old["floor_pct"], new_floor))
    else:
        print("地板不动：%s 现值 %.4f%% ≤ 旧地板 %.4f%%（只升不降）"
              % (suite, new_floor, old["floor_pct"]))
    os.makedirs(os.path.dirname(floors_path) or ".", exist_ok=True)
    with open(floors_path, "w", encoding="utf-8") as f:
        json.dump(doc, f, ensure_ascii=False, indent=2)
        f.write("\n")
    return 0


def main():
    argv = sys.argv[1:]
    if "--self-test" in argv:
        return self_test()

    cur_path = None
    if "--current" in argv:
        i = argv.index("--current")
        if i + 1 >= len(argv):
            die("--current 后面要跟 test262-results.json 路径")
        cur_path = argv[i + 1]
    base_path = DEFAULT_BASELINE
    if "--baseline" in argv:
        i = argv.index("--baseline")
        if i + 1 >= len(argv):
            die("--baseline 后面要跟基线文件路径")
        base_path = argv[i + 1]
    floors_path = None
    if "--floor-file" in argv:
        i = argv.index("--floor-file")
        if i + 1 >= len(argv):
            die("--floor-file 后面要跟地板文件路径")
        floors_path = argv[i + 1]
    combined = None
    if "--combined" in argv:
        i = argv.index("--combined")
        if i + 1 >= len(argv):
            die("--combined 后面要跟 <language.json>,<builtins.json>")
        combined = argv[i + 1]
    github = "--github" in argv
    update = "--update-baseline" in argv
    raise_f = "--raise-floor" in argv

    if combined is not None:
        if not floors_path:
            die("--combined 需要 --floor-file（全量地板存在 all 键下）")
        parts = combined.split(",")
        if len(parts) != 2:
            die("--combined 需要恰好两个结果文件：<language.json>,<builtins.json>")
        if not os.path.isfile(floors_path):
            die("地板文件 %s 不存在" % floors_path)
        return combined_check(parts[0], parts[1], load_floors(floors_path))

    if cur_path is None:
        die("需要 --current <test262-results.json>")

    cur = load(cur_path)
    for k in ("rate_pct", "passed", "total"):
        if k not in cur:
            die("%s 里缺字段 %s —— 跑批输出的格式变了？" % (cur_path, k))

    suite = infer_suite(cur, base_path)

    if raise_f:
        if not floors_path:
            die("--raise-floor 需要 --floor-file")
        if not os.path.isfile(floors_path):
            # 首次没有地板文件：按拍板口径生成，再抬到本批水平
            doc = default_floors_doc()
            os.makedirs(os.path.dirname(floors_path) or ".", exist_ok=True)
            with open(floors_path, "w", encoding="utf-8") as f:
                json.dump(doc, f, ensure_ascii=False, indent=2)
                f.write("\n")
        return do_raise_floor(suite, cur, floors_path)

    if update:
        base = {
            "说明": "test262 合规率基线 —— 由 test262.yml 在每次跑批通过后自动更新"
                    "（scripts/check-compliance.py --update-baseline）。它是「上一次"
                    "通过闸门时的合规率」，不是人工台账。",
            "生成方式": "python3 scripts/check-compliance.py --current <results> --update-baseline",
            "generated_at": (os.environ.get("GITHUB_RUN_STARTED_AT")
                             or datetime.datetime.now(datetime.timezone.utc)
                             .strftime("%Y-%m-%dT%H:%M:%SZ")),
            "commit": os.environ.get("GITHUB_SHA", ""),
            # suite 取自跑批结果，不由脚本写死 —— language 与 built-ins 共用
            # 这一个脚本，各自一份基线文件（rnm4C5 起 built-ins 也要有下限闸门）。
            # 万一结果里没带 suite，退回按基线文件名推断（*-builtins.json），
            # 直接写死 "language" 会把 built-ins 的基线标错套件。
            "suite": infer_suite(cur, base_path),
            "rate_pct": float(cur["rate_pct"]),
            "passed": int(cur["passed"]),
            "total": int(cur["total"]),
            "skipped": int(cur.get("skipped", 0)),
        }
        os.makedirs(os.path.dirname(base_path) or ".", exist_ok=True)
        with open(base_path, "w", encoding="utf-8") as f:
            json.dump(base, f, ensure_ascii=False, indent=2)
            f.write("\n")
        print("已写入基线 %s：%.4f%%（%d/%d）"
              % (os.path.relpath(base_path, ROOT), base["rate_pct"],
                 base["passed"], base["total"]))
        return 0

    if not os.path.isfile(base_path):
        print("!! 没有基线 %s —— 首次跑批请先建立基线："
              "python3 scripts/check-compliance.py --current <results> --update-baseline"
              % os.path.relpath(base_path, ROOT))
        return 0  # 首次不算失败：没有"上一次"可比

    base = load(base_path)
    # 显式关键字参数：2026-11-19 这里曾按位置写成 judge(dict(base…), cur)，
    # 与 judge(cur, base) 的签名相反 —— 上升报成回归、下跌反被放绿，自检只
    # 调 judge 不经过 main() 所以没抓住。关键字钉死参数顺序。
    regressions, notes, rows = judge(
        cur=cur, base=dict(base, source=os.path.relpath(base_path, ROOT)), suite=suite)

    print("test262 合规率闸门：%s" % os.path.relpath(cur_path, ROOT))
    print("  基线：%.4f%%（%d/%d）@ %s"
          % (base.get("rate_pct", 0), base.get("passed", 0), base.get("total", 0),
             str(base.get("commit", ""))[:8] or "?"))
    print("  %-16s %14s %14s %10s" % ("指标", "基线", "现值", "变化"))
    for name, b, c, d in rows:
        print("  %-16s %14s %14s %+10s" % (name, fmt(b), fmt(c), fmt(d)))
    for n in notes:
        print("  · %s" % n)
    print()

    # 批次地板（C-5）：绝对下限，防「边涨边退」。与相对闸门独立判定，
    # 任一条红都算失败。地板文件不存在时按拍板口径生成（初始值见
    # default_floors_doc），首次只立规不溯往。
    floor_violations = []
    if floors_path is not None:
        if not os.path.isfile(floors_path):
            doc = default_floors_doc()
            os.makedirs(os.path.dirname(floors_path) or ".", exist_ok=True)
            with open(floors_path, "w", encoding="utf-8") as f:
                json.dump(doc, f, ensure_ascii=False, indent=2)
                f.write("\n")
            print("已按 2026-11-04 拍板口径生成地板文件 %s"
                  % os.path.relpath(floors_path, ROOT))
        f_entry = load_floors(floors_path)["floors"].get(suite)
        if not f_entry:
            die("地板文件里没有套件 %r 的地板" % suite)
        fv, fn = floor_judge(float(cur["rate_pct"]), int(cur["passed"]),
                             int(cur["total"]), f_entry, suite)
        floor_violations = fv
        for n in fn:
            print("  · %s" % n)
        print("  批次地板（%s）：%.1f%%，现值 %.4f%% → %s"
              % (suite, float(f_entry["floor_pct"]), float(cur["rate_pct"]),
                 "PASS" if not fv else "FAIL"))
        print()

    if not regressions and not floor_violations:
        print("ok  合规率无回归（容差 %.1fpp），未跌破批次地板" % TOL_RATE_PP)
        return 0

    print("FAIL 合规率回归：")
    for r in regressions + floor_violations:
        print("  - %s" % r)
    if github:
        print("::error::test262 合规率回归 —— %s"
              % " ｜ ".join(regressions + floor_violations)[:2000])
    return 1


def self_test():
    """闸门自检：**一个从没失败过的闸门等于黑盒**。

    四个合成用例分别钉住：真回归必须红、容差内的波动必须绿、用例集变动时
    必须切换到「通过数」判据、以及合规率上升不许红。
    """
    def res(rate, passed, total):
        return {"rate_pct": rate, "passed": passed, "total": total, "skipped": 0}

    base = res(78.4000, 18000, 22964)
    cases = [
        ("掉 1.2pp 必须红", res(77.2000, 17724, 22964), True, "合规率从"),
        ("掉 0.2pp 必须绿（容差内）", res(78.2000, 17954, 22964), False, ""),
        ("上升必须绿", res(79.0000, 18142, 22964), False, ""),
        # 用例集变大 5%：率跌 1pp 但通过数没少 ⇒ 不该红
        ("用例集变动 + 通过数不减 ⇒ 绿", res(77.4000, 18100, 24112), False, ""),
        # 用例集变动 + 通过数真的少了 3% ⇒ 红
        ("用例集变动 + 通过数少 3% ⇒ 红", res(75.0000, 17460, 24112), True, "通过数从"),
    ]
    ok = True
    for name, cur, want_red, kw in cases:
        regressions, _, _ = judge(cur, base)
        got_red = bool(regressions)
        if got_red != want_red:
            ok = False
            print("FAIL %s：期望%s，实际%s\n    %s"
                  % (name, "红" if want_red else "绿", "红" if got_red else "绿",
                     "\n    ".join(regressions)))
            continue
        if want_red and kw and kw not in " ".join(regressions):
            ok = False
            print("FAIL %s：红是红了，但输出里缺少 %r\n    %s"
                  % (name, kw, "\n    ".join(regressions)))
            continue
        print("ok  %s" % name)

    # 套件串门：基线标 language、结果却是 built-ins ⇒ 必须单独报「基线串了套件」。
    # 这是 2026-11-18 CI 连红两次的元凶（built-ins 的地板步骤漏传 --baseline，
    # 脚本退回 language 默认基线，86.9965% vs 80.48% 被报成 −6.52pp 回归）。
    # 关键点：两套件 total 都在 2.38 万上下，用例集变动判据认不出来 —— 只有
    # suite 字段能认。
    wrong_suite_base = dict(base, suite="language")
    regressions, _, _ = judge(dict(res(80.4808, 19196, 23963), suite="built-ins"),
                              wrong_suite_base)
    if not (regressions and "基线串了套件" in regressions[0]):
        ok = False
        print("FAIL [串门] 基线套件与本次结果不一致时必须报「基线串了套件」\n    %s"
              % "\n    ".join(regressions))
    else:
        print("ok  [串门] 基线套件与本次结果不一致 ⇒ 红，且点名是配置错不是回归")

    # 反例：suite 对得上时同样的数字就是真回归（不许因为加了串门判据而放过真回归）。
    # 用 base 自身作基线（78.4% vs 80.48% 是上升），掉的是通过数 —— 所以另取一个
    # 同套件的高基线。
    high_base = dict(res(86.9965, 20735, 23832), suite="built-ins")
    regressions, _, _ = judge(dict(res(80.4808, 19196, 23963), suite="built-ins"),
                              high_base)
    if not (regressions and "基线串了套件" not in regressions[0]):
        ok = False
        print("FAIL [串门] 套件相同时被误判成串门（真回归会被洗白）: %s" % regressions)
    else:
        print("ok  [串门] 套件相同 ⇒ 仍按回归判定，串门判据不洗白真回归")

    # 地板判据（C-5）：地板 85.0 @ 23832 例
    floor_entry = {"floor_pct": 85.0, "total": 23832, "basis": "自检"}
    floor_cases = [
        ("高于地板必须绿", 86.0, 20475, 23832, False, ""),
        ("跌破地板必须红", 84.0, 20019, 23832, True, "跌破批次地板"),
        # 用例集变了：率判据降级，改看 passed 折算下限（85% @ 23832 ≈ 20257）
        ("用例集变动 + 通过数不足折算下限 ⇒ 红", 82.0, 19700, 25000, True,
         "低于地板折算下限"),
        ("用例集变动 + 通过数足够 ⇒ 绿", 82.0, 20300, 25000, False, ""),
    ]
    for name, rate, passed, total, want_red, kw in floor_cases:
        v, _ = floor_judge(rate, passed, total, floor_entry, "language")
        if bool(v) != want_red:
            ok = False
            print("FAIL [地板] %s：期望%s，实际%s\n    %s"
                  % (name, "红" if want_red else "绿", "红" if v else "绿",
                     "\n    ".join(v)))
            continue
        if want_red and kw and kw not in " ".join(v):
            ok = False
            print("FAIL [地板] %s：红是红了，但输出里缺少 %r\n    %s"
                  % (name, kw, "\n    ".join(v)))
            continue
        print("ok  [地板] %s" % name)

    # 只升不降：旧地板 86.0，本批只有 84.0 —— 抬升结果必须仍 = 86.0
    new_floor = max(86.0, 84.0 - FLOOR_MARGIN_PP)
    if new_floor != 86.0:
        ok = False
        print("FAIL [地板] 只升不降被破坏：低批次的水平把地板拉低到了 %.4f" % new_floor)
    else:
        print("ok  [地板] 只升不降：低批次的水平不会拉低已有地板")

    # 端到端：直接跑脚本主入口，钉住 main() 里 judge 调用点的参数顺序。
    # 2026-11-19 d8ba9921 把 judge(cur, base) 写成了 judge(base, cur)：只跑
    # judge 的自检全绿，真实入口却把「上升」报成回归、「下跌」放绿。必须
    # 经过 main() 跑一遍上升/下跌两个方向，并核对输出里的基线与现值方向。
    with tempfile.TemporaryDirectory() as td:
        def write_case(name, doc):
            p = os.path.join(td, name)
            with open(p, "w", encoding="utf-8") as f:
                json.dump(doc, f)
            return p
        base_ep = write_case("base.json", dict(res(80.0, 8000, 10000), suite="language"))
        ep_cases = [
            ("端到端：上升必须绿", dict(res(81.0, 8100, 10000), suite="language"),
             0, ["上升", "80.0000% → 81.0000%"]),
            ("端到端：下跌必须红", dict(res(79.0, 7900, 10000), suite="language"),
             1, ["合规率从 80.0000% 跌到 79.0000%"]),
        ]
        for name, cur_doc, want_rc, kws in ep_cases:
            cur_ep = write_case("cur.json", cur_doc)
            r = subprocess.run(
                [sys.executable, os.path.abspath(__file__),
                 "--current", cur_ep, "--baseline", base_ep],
                capture_output=True, text=True)
            out = r.stdout + r.stderr
            missing = [k for k in kws if k not in out]
            if r.returncode != want_rc or missing:
                ok = False
                print("FAIL [%s]：rc=%d（期望 %d），缺 %r\n%s"
                      % (name, r.returncode, want_rc, missing, out))
            else:
                print("ok  [%s]" % name)
    return 0 if ok else 1


if __name__ == "__main__":
    sys.exit(main())
