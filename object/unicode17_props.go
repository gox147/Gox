package object

// Unicode 17.0.0 的 \p{...} / \P{...} 属性转义解析（取代旧版直接读 Go
// unicode 包的实现）。
//
// 数据来自 scripts/gen-unicode-props.py 生成的 unicode17_props_data.go：
// 集合以「base64 + uvarint 区间差分」存成字符串，首次查询时解码并缓存。
//
// 匹配规则严格按规范：
//   - 属性名（UnicodeMatchProperty）去 '_' 后**大小写敏感**匹配别名；
//   - 属性值（UnicodeMatchPropertyValue）**大小写不敏感**，但**不**忽略 '_'；
//   - 双值形态只允许 General_Category / Script / Script_Extensions 三类
//     非二元属性，二元属性带值一律 SyntaxError；
//   - 无值形态按 GC 值 → 二元属性 → 脚本名的顺序判定；
//   - 规范白名单之外的 UCD 二元属性（Hyphen / Other_Alphabetic / ...）
//     不认，交回调用方报 SyntaxError。

import (
	"encoding/base64"
	"encoding/binary"
	"strings"
	"sync"
)

// u17Interval 是一个闭区间 [lo, hi]。
type u17Interval struct {
	lo, hi rune
}

var u17Cache sync.Map // key -> []u17Interval

// unicode17Lookup 解码并缓存某个属性集合。第二个返回值 false 表示键不存在。
func unicode17Lookup(key string) ([]u17Interval, bool) {
	if v, ok := u17Cache.Load(key); ok {
		return v.([]u17Interval), true
	}
	enc, ok := unicode17Data[key]
	if !ok {
		return nil, false
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return nil, false
	}
	out := make([]u17Interval, 0, 64)
	pos := 0
	for len(raw) > 0 {
		dlo, n := binary.Uvarint(raw)
		if n <= 0 {
			return nil, false
		}
		raw = raw[n:]
		dlen, n := binary.Uvarint(raw)
		if n <= 0 {
			return nil, false
		}
		raw = raw[n:]
		lo := rune(pos) + rune(dlo)
		hi := lo + rune(dlen)
		out = append(out, u17Interval{lo, hi})
		pos = int(hi) + 1
	}
	u17Cache.Store(key, out)
	return out, true
}

// unicode17Complement 返回 [0, 0x10FFFF] 上的补集。
func unicode17Complement(ranges []u17Interval) []u17Interval {
	out := make([]u17Interval, 0, len(ranges)+1)
	prev := rune(-1)
	for _, r := range ranges {
		if r.lo > prev+1 {
			out = append(out, u17Interval{prev + 1, r.lo - 1})
		}
		if r.hi > prev {
			prev = r.hi
		}
	}
	if prev < 0x10FFFF {
		out = append(out, u17Interval{prev + 1, 0x10FFFF})
	}
	return out
}

// unicode17Resolve 解析 \p{content} 的 content，返回未取反的属性集合。
// 第二个返回值 false 表示不认识（调用方按规范注入 SyntaxError）。
func unicode17Resolve(content string) ([]u17Interval, bool) {
	if content == "" {
		return nil, false
	}
	// 语法上不允许任何空白（loose-matching-01/02: \p{ General_Category=Lu }）。
	for i := 0; i < len(content); i++ {
		switch content[i] {
		case ' ', '\t', '\n', '\r':
			return nil, false
		}
	}
	name, value := content, ""
	hasValue := false
	// 仅 '=' 是 u 模式合法分隔符；':' 留给 v 模式的 class-set 语法。
	if idx := strings.IndexByte(content, '='); idx >= 0 {
		name, value = content[:idx], content[idx+1:]
		hasValue = true
	}
	if hasValue {
		if value == "" {
			return nil, false
		}
		// UnicodeMatchProperty: 属性名去 '_' 后大小写敏感。
		canon, ok := unicode17PropAlias[strings.ReplaceAll(name, "_", "")]
		if !ok {
			return nil, false
		}
		switch canon {
		case "General_Category":
			short, ok := unicode17GCValueAlias[strings.ToLower(value)]
			if !ok {
				return nil, false
			}
			return unicode17Lookup("gc:" + short)
		case "Script":
			long, ok := unicode17ScriptValueAlias[strings.ToLower(value)]
			if !ok {
				return nil, false
			}
			return unicode17Lookup("sc:" + long)
		case "Script_Extensions":
			long, ok := unicode17ScriptValueAlias[strings.ToLower(value)]
			if !ok {
				return nil, false
			}
			return unicode17Lookup("scx:" + long)
		}
		// 二元属性带值 / 未知属性带值: SyntaxError。
		return nil, false
	}

	// 无值形态 1: General_Category 值（大小写不敏感，不忽略 '_'）。
	lv := strings.ToLower(name)
	if short, ok := unicode17GCValueAlias[lv]; ok {
		return unicode17Lookup("gc:" + short)
	}
	// 无值形态 2: 二元属性（含 Any / ASCII / Assigned；属性名去 '_' 后大小写敏感）。
	if canon, ok := unicode17PropAlias[strings.ReplaceAll(name, "_", "")]; ok {
		switch canon {
		case "General_Category", "Script", "Script_Extensions":
			// 非二元属性不能省略值（non-binary-property-without-value-*）。
			return nil, false
		default:
			if ranges, ok := unicode17Lookup("bin:" + canon); ok {
				return ranges, true
			}
			return nil, false
		}
	}
	// 无值形态 3: 脚本名 / 4 字母脚本别名（大小写敏感）。
	if long, ok := unicode17LoneScriptName[name]; ok {
		return unicode17Lookup("sc:" + long)
	}
	return nil, false
}

// unicode17Format 把区间集合写成 RE2 字符类。inClass 为真时只写类内容
// （属性转义出现在 [...] 内部，如 [\p{Hex}\P{Hex}]），否则写完整 [...];
// negated 为真时先取补集。
func unicode17Format(ranges []u17Interval, negated, inClass bool) string {
	if negated {
		ranges = unicode17Complement(ranges)
	}
	var b strings.Builder
	if !inClass {
		b.WriteString("[")
	}
	if len(ranges) == 0 {
		if inClass {
			// 空集：正集不贡献任何字符；负集（补后为空说明原集是全集）也不需要贡献。
			// 但若调用方把 \p{...} 当类内唯一元素，空内容会产出非法类，故退化为无效码点。
			return `\x{110000}`
		}
		return "[^\\s\\S]"
	}
	for _, r := range ranges {
		if r.lo == r.hi {
			b.WriteString(`\x{`)
			b.WriteString(strings.ToUpper(hexRune(r.lo)))
			b.WriteString(`}`)
		} else {
			b.WriteString(`\x{`)
			b.WriteString(strings.ToUpper(hexRune(r.lo)))
			b.WriteString(`}-\x{`)
			b.WriteString(strings.ToUpper(hexRune(r.hi)))
			b.WriteString(`}`)
		}
	}
	if !inClass {
		b.WriteString("]")
	}
	return b.String()
}

// hexRune 把码点写成大写十六进制（无前缀）。
func hexRune(r rune) string {
	const digits = "0123456789ABCDEF"
	if r == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for r > 0 {
		i--
		buf[i] = digits[r&0xF]
		r >>= 4
	}
	return string(buf[i:])
}
