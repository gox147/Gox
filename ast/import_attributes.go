package ast

import (
	"encoding/json"
	"sort"
	"strings"
)

// ImportAttribute 是 WithClause 的一条 `Key: "Value"` 属性 (ES2025 Import Attributes)。
// Key 为已解转义的 IdentifierName 或 StringLiteral; Value 为已解转义的字符串字面量。
type ImportAttribute struct {
	Key   string
	Value string
}

// ModuleSpecAttrSep 把 import attributes 编进"模块说明符"键的分隔符。
// 普通 JS 源码中的模块路径不含 NUL; 这样编译器/运行期只需传递一个字符串
// 就能让静态依赖表、OP_IMPORT/OP_EXPORT_* 与模块缓存同时感知属性差异 ——
// 同一文件以不同 type (如 text vs JavaScript) 导入时必须是不同模块记录。
const ModuleSpecAttrSep = "\x00"

// EncodeModuleSpecifier 返回带属性的模块键。无属性时原样返回 spec,
// 保证既有 (不含属性的) 模块加载路径零开销、零行为变化。
func EncodeModuleSpecifier(spec string, attrs []ImportAttribute) string {
	if len(attrs) == 0 {
		return spec
	}
	sorted := append([]ImportAttribute(nil), attrs...)
	sort.Slice(sorted, func(i, j int) bool {
		if sorted[i].Key != sorted[j].Key {
			return sorted[i].Key < sorted[j].Key
		}
		return sorted[i].Value < sorted[j].Value
	})
	b, err := json.Marshal(sorted)
	if err != nil {
		return spec
	}
	return spec + ModuleSpecAttrSep + string(b)
}

// DecodeModuleSpecifier 拆分 EncodeModuleSpecifier 编码的模块键。
func DecodeModuleSpecifier(s string) (string, []ImportAttribute) {
	i := strings.IndexByte(s, ModuleSpecAttrSep[0])
	if i < 0 {
		return s, nil
	}
	var attrs []ImportAttribute
	if err := json.Unmarshal([]byte(s[i+1:]), &attrs); err != nil {
		return s[:i], nil
	}
	return s[:i], attrs
}
