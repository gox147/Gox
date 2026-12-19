#!/usr/bin/env python3
"""从 Unicode 17.0.0 UCD 生成 object/unicode17_props_data.go（\\p{...} 属性转义数据表）。

## 为什么需要它

Gox 的 \\p{...} 属性表此前直接取 Go 标准库 unicode 包（Unicode 15.0.0），
而 test262 快照按 Unicode 17.0.0 生成（v17 新增 Beria_Erfe / Gurung_Khema /
Garay / Ol_Onal / Sidetic / Tai_Yo / Todhri / Tolong_Siki / Tulu_Tigalari
等脚本与 codepoint）；Go 的 unicode 包也没有 Script_Extensions 数据。
结果 built-ins/RegExp/property-escapes 全族 398/613，198 个 generated 用例
因为“集合对不上”整族失败。

本脚本读 UCD 原始文件，产出两张表：
  1. 属性集合（区间表，base64 + uvarint 差分编码，按需解码）：
     General_Category（含聚合类别 L/LC/M/N/P/S/Z/C 与 Cn）、
     Script（含 Unknown 补集）、Script_Extensions（显式表覆盖 Script 默认）、
     规范列出的二元属性（Assigned = Cn 的补集，Any/ASCII 预计算）。
  2. 别名表（PropertyAliases / PropertyValueAliases），供规范要求的
     “属性名去 '_' 后大小写敏感、属性值大小写不敏感、值不忽略 '_'” 匹配。

## 用法

    # 下载 UCD 17.0.0（约 2MB）
    mkdir -p /tmp/ucd17/extracted /tmp/ucd17/emoji
    for f in Scripts.txt ScriptExtensions.txt PropertyAliases.txt \\
             PropertyValueAliases.txt PropList.txt DerivedCoreProperties.txt \\
             DerivedNormalizationProps.txt extracted/DerivedGeneralCategory.txt \\
             extracted/DerivedBinaryProperties.txt emoji/emoji-data.txt; do
      curl -sS -o /tmp/ucd17/$f https://www.unicode.org/Public/17.0.0/ucd/$f
    done

    python3 scripts/gen-unicode-props.py --ucd /tmp/ucd17 \\
        --out object/unicode17_props_data.go

输出文件是生成物，不要手改；UCD 升版时改脚本里的 UNICODE_VERSION 并重跑。
"""

import argparse
import base64
import os
import sys

UNICODE_VERSION = "17.0.0"

# ---------------------------------------------------------------------------
# 规范 (sec-runtime-semantics-unicodematchproperty-p) 列出的二元属性。
# 不在表里的 UCD 二元属性（Hyphen / Other_Alphabetic / Grapheme_Link /
# FC_NFKC_Closure ...）必须 SyntaxError —— test262 的 unsupported-binary-property
# 族逐条钉住这一点。Any / ASCII / Assigned 由运行时特判，不在 UCD 数据里。
# ---------------------------------------------------------------------------
SPEC_BINARY = [
    "ASCII_Hex_Digit",
    "Alphabetic",
    "Bidi_Control",
    "Bidi_Mirrored",
    "Case_Ignorable",
    "Cased",
    "Changes_When_Casefolded",
    "Changes_When_Casemapped",
    "Changes_When_Lowercased",
    "Changes_When_NFKC_Casefolded",
    "Changes_When_Titlecased",
    "Changes_When_Uppercased",
    "Dash",
    "Default_Ignorable_Code_Point",
    "Deprecated",
    "Diacritic",
    "Emoji",
    "Emoji_Component",
    "Emoji_Modifier",
    "Emoji_Modifier_Base",
    "Emoji_Presentation",
    "Extended_Pictographic",
    "Extender",
    "Grapheme_Base",
    "Grapheme_Extend",
    "Hex_Digit",
    "IDS_Binary_Operator",
    "IDS_Trinary_Operator",
    "ID_Continue",
    "ID_Start",
    "Ideographic",
    "Join_Control",
    "Logical_Order_Exception",
    "Lowercase",
    "Math",
    "Noncharacter_Code_Point",
    "Pattern_Syntax",
    "Pattern_White_Space",
    "Quotation_Mark",
    "Radical",
    "Regional_Indicator",
    "Sentence_Terminal",
    "Soft_Dotted",
    "Terminal_Punctuation",
    "Unified_Ideograph",
    "Uppercase",
    "Variation_Selector",
    "White_Space",
    "XID_Continue",
    "XID_Start",
]

MAXCP = 0x10FFFF


def parse_ranges_file(path, handler):
    with open(path, encoding="utf-8") as fh:
        for line in fh:
            line = line.split("#", 1)[0].strip()
            if not line:
                continue
            parts = [p.strip() for p in line.split(";")]
            rng = parts[0]
            if ".." in rng:
                a, b = rng.split("..")
                a, b = int(a, 16), int(b, 16)
            else:
                a = b = int(rng, 16)
            handler(a, b, parts[1:])


def merge(ranges):
    ranges = sorted(ranges)
    out = []
    for lo, hi in ranges:
        if out and lo <= out[-1][1] + 1:
            if hi > out[-1][1]:
                out[-1] = (out[-1][0], hi)
        else:
            out.append((lo, hi))
    return out


def complement(ranges, maxc=MAXCP):
    out = []
    prev = -1
    for lo, hi in ranges:
        if lo > prev + 1:
            out.append((prev + 1, lo - 1))
        if hi > prev:
            prev = hi
    if prev < maxc:
        out.append((prev + 1, maxc))
    return out


def subtract(ranges, cut):
    out = []
    for lo, hi in ranges:
        cur = lo
        for a, b in cut:
            if b < cur:
                continue
            if a > hi:
                break
            if a > cur:
                out.append((cur, min(hi, a - 1)))
            cur = max(cur, b + 1)
            if cur > hi:
                break
        if cur <= hi:
            out.append((cur, hi))
    return out


def load_gc(ucd):
    vals = {}

    def h(a, b, rest):
        vals.setdefault(rest[0].strip(), []).append((a, b))

    parse_ranges_file(os.path.join(ucd, "extracted/DerivedGeneralCategory.txt"), h)
    gc = {k: merge(v) for k, v in vals.items()}

    def agg(codes):
        return merge(sum((gc[c] for c in codes), []))

    gc["L"] = agg(["Lu", "Ll", "Lt", "Lm", "Lo"])
    gc["LC"] = agg(["Lu", "Ll", "Lt"])
    gc["M"] = agg(["Mn", "Mc", "Me"])
    gc["N"] = agg(["Nd", "Nl", "No"])
    gc["P"] = agg(["Pc", "Pd", "Pe", "Pf", "Pi", "Po", "Ps"])
    gc["S"] = agg(["Sc", "Sk", "Sm", "So"])
    gc["Z"] = agg(["Zl", "Zp", "Zs"])
    gc["C"] = agg(["Cc", "Cf", "Cs", "Co", "Cn"])
    return gc


def load_scripts(ucd):
    vals = {}

    def h(a, b, rest):
        vals.setdefault(rest[0].strip(), []).append((a, b))

    parse_ranges_file(os.path.join(ucd, "Scripts.txt"), h)
    sc = {k: merge(v) for k, v in vals.items()}
    sc["Unknown"] = complement(merge(sum(sc.values(), [])))
    return sc


def load_scx(ucd, short_to_long):
    vals = {}

    def h(a, b, rest):
        for code in rest[0].split():
            vals.setdefault(short_to_long.get(code, code), []).append((a, b))

    parse_ranges_file(os.path.join(ucd, "ScriptExtensions.txt"), h)
    return {k: merge(v) for k, v in vals.items()}


def load_binary(ucd):
    props = {}
    for rel in (
        "PropList.txt",
        "DerivedCoreProperties.txt",
        "DerivedNormalizationProps.txt",
        "extracted/DerivedBinaryProperties.txt",
        "emoji/emoji-data.txt",
    ):

        def h(a, b, rest, props=props):
            props.setdefault(rest[0].strip(), []).append((a, b))

        parse_ranges_file(os.path.join(ucd, rel), h)
    return {k: merge(v) for k, v in props.items()}


def load_property_aliases(ucd):
    """返回 {去 '_' 的别名(大小写原样) -> 规范属性名}。"""
    out = {}
    with open(os.path.join(ucd, "PropertyAliases.txt"), encoding="utf-8") as fh:
        for line in fh:
            line = line.split("#", 1)[0].strip()
            if not line:
                continue
            parts = [p.strip() for p in line.split(";")]
            canonical = parts[1]
            for p in parts:
                out[p.replace("_", "")] = canonical
    return out


def load_value_aliases(ucd):
    """返回 {prop: [[short, long, extra...], ...]}。"""
    out = {}
    with open(os.path.join(ucd, "PropertyValueAliases.txt"), encoding="utf-8") as fh:
        for line in fh:
            line = line.split("#", 1)[0].strip()
            if not line:
                continue
            parts = [p.strip() for p in line.split(";")]
            out.setdefault(parts[0], []).append(parts[1:])
    return out


def encode_ranges(ranges):
    """uvarint 差分编码: 第一段存 lo, 其后存 lo-prev_hi-1 与 (hi-lo)。"""
    buf = bytearray()

    def put(n):
        while True:
            b = n & 0x7F
            n >>= 7
            if n:
                buf.append(b | 0x80)
            else:
                buf.append(b)
                break

    prev = 0
    for lo, hi in ranges:
        put(lo - prev)
        put(hi - lo)
        prev = hi + 1
    return base64.b64encode(bytes(buf)).decode("ascii")


def go_str(s):
    return '"' + s.replace("\\", "\\\\").replace('"', '\\"') + '"'


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--ucd", default="/tmp/ucd17")
    ap.add_argument("--out", default="object/unicode17_props_data.go")
    args = ap.parse_args()

    gc = load_gc(args.ucd)
    sc = load_scripts(args.ucd)
    palias = load_property_aliases(args.ucd)
    valias = load_value_aliases(args.ucd)

    sc_short_to_long = {}
    sc_alias = {}
    for parts in valias.get("sc", []):
        short, long = parts[0], parts[1]
        sc_short_to_long[short] = long
        for name in parts:
            sc_alias[name.lower()] = long
    scx_explicit = load_scx(args.ucd, sc_short_to_long)
    expl = merge([r for v in scx_explicit.values() for r in v])
    scx = {k: merge(subtract(v, expl) + scx_explicit.get(k, [])) for k, v in sc.items()}

    binp = load_binary(args.ucd)
    binp = {k: v for k, v in binp.items() if k in SPEC_BINARY}

    # 结构合法性自检: 规范表里列了的二元属性、每个脚本都必须有数据。
    for name in SPEC_BINARY:
        if name not in binp:
            sys.exit("UCD 缺少二元属性 %s" % name)
    for name in sc:
        if name not in scx:
            sys.exit("UCD 缺少脚本 %s 的 Script_Extensions 默认值" % name)

    data = {}
    for k, v in gc.items():
        data["gc:" + k] = encode_ranges(v)
    for k, v in sc.items():
        data["sc:" + k] = encode_ranges(v)
    for k, v in scx.items():
        data["scx:" + k] = encode_ranges(v)
    for k, v in binp.items():
        data["bin:" + k] = encode_ranges(v)
    data["bin:Any"] = encode_ranges([(0, MAXCP)])
    data["bin:ASCII"] = encode_ranges([(0, 0x7F)])
    data["bin:Assigned"] = encode_ranges(complement(gc["Cn"]))

    # 属性名别名: 仅保留规范支持的三类非二元属性与白名单二元属性。
    allowed_binary = set(SPEC_BINARY)
    prop_alias = {}
    # 规范里的三个纯合成属性（不是 UCD 属性，属性名精确大小写）。
    for synthetic in ("Any", "ASCII", "Assigned"):
        prop_alias[synthetic] = synthetic
    for alias_stripped, canonical in palias.items():
        if canonical in ("General_Category", "Script", "Script_Extensions"):
            prop_alias[alias_stripped] = canonical
        elif canonical in allowed_binary:
            prop_alias[alias_stripped] = canonical

    # GC 值别名: 小写 -> 短码 (值匹配大小写不敏感、不忽略 '_')
    gc_alias = {}
    for parts in valias.get("gc", []):
        short = parts[0]
        for name in parts:
            gc_alias[name.lower()] = short

    lines = []
    w = lines.append
    w("// Code generated by scripts/gen-unicode-props.py from Unicode %s UCD; DO NOT EDIT." % UNICODE_VERSION)
    w("")
    w("package object")
    w("")
    w("// unicode17Data: 每个键是一个已合并排序的码点区间集合（uvarint 差分 + base64）。")
    w("// 键前缀: gc: General_Category 值 / sc: Script / scx: Script_Extensions /")
    w("// bin: 二元属性（含预计算的 Any / ASCII / Assigned）。")
    w("var unicode17Data = map[string]string{")
    for k in sorted(data):
        w("\t%s: %s," % (go_str(k), go_str(data[k])))
    w("}")
    w("")
    w("// unicode17PropAlias: 去 '_' 的属性名（大小写敏感）-> 规范属性名。")
    w("var unicode17PropAlias = map[string]string{")
    for k in sorted(prop_alias):
        w("\t%s: %s," % (go_str(k), go_str(prop_alias[k])))
    w("}")
    w("")
    w("// unicode17GCValueAlias: 小写 GC 值别名 -> 短码（值匹配大小写不敏感、不忽略 '_'）。")
    w("var unicode17GCValueAlias = map[string]string{")
    for k in sorted(gc_alias):
        w("\t%s: %s," % (go_str(k), go_str(gc_alias[k])))
    w("}")
    w("")
    w("// unicode17ScriptValueAlias: 小写脚本值别名 -> 规范脚本名。")
    w("var unicode17ScriptValueAlias = map[string]string{")
    for k in sorted(sc_alias):
        w("\t%s: %s," % (go_str(k), go_str(sc_alias[k])))
    w("}")
    w("")
    w("// unicode17LoneScriptName: 无值脚本名（大小写敏感）-> 规范脚本名。")
    w("var unicode17LoneScriptName = map[string]string{")
    lone = {}
    for parts in valias.get("sc", []):
        long = parts[1]
        for name in parts:
            lone[name] = long
    for k in sorted(lone):
        w("\t%s: %s," % (go_str(k), go_str(lone[k])))
    w("}")
    w("")

    os.makedirs(os.path.dirname(args.out), exist_ok=True)
    with open(args.out, "w", encoding="utf-8") as fh:
        fh.write("\n".join(lines))
    print(
        "wrote %s: %d data keys, %d prop aliases, %d gc aliases, %d script aliases, %d lone script names"
        % (args.out, len(data), len(prop_alias), len(gc_alias), len(sc_alias), len(lone))
    )


if __name__ == "__main__":
    main()
