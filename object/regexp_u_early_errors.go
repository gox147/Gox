package object

import "fmt"

// u 模式下 Annex B 兼容扩展 (B.1.4) 禁用的语法早错。
//
// 规范 22.2.1: ParsePattern(pattern, u) 用 U 语法参数, B.1.4 的
// 「IdentityEscape[~U] :: SourceCharacter but not c」「LegacyOctalEscapeSequence」
// 「ClassAtomNoDashInRange 里的 ClassEscape」「独立括号」四条扩展一律不适用。
// Gox 把模式交给 RE2 / regexp2 编译, 两者都放宽了这些形态 (Go regexp 的 \Q...\E
// 引用、regexp2 的 \1 反向引用、裸 ] 字面、[\d-a] 区间), 于是
// built-ins/RegExp/unicode_restricted_* 族一直漏报 SyntaxError。
//
// 这里只在 r.Unicode (u 标志) 时做**纯语法**早错检查; v 模式有独立的类集合
// 解析器 (translateVModeClasses), 不套用本文件的规则。判定一律保守: 白名单
// 之外的形态放行给既有翻译链, 只拦规范明确禁止的四种。
func checkUnicodeAnnexBErrors(pattern string) error {
	// DecimalEscape 只在有对应捕获组时合法 (AtomEscape[U] :: DecimalEscape)。
	// 粗略统计未转义的非特殊左括号; 只用于让 \1..\9 在「明显无捕获组」时报错,
	// 宁可少拦也不误伤合法反向引用。
	captures := 0
	for i := 0; i < len(pattern); i++ {
		if pattern[i] != '(' || (i > 0 && pattern[i-1] == '\\') {
			continue
		}
		if i+1 >= len(pattern) || pattern[i+1] != '?' {
			captures++ // 普通捕获组
			continue
		}
		// (?<name>...) 也是捕获组; (?<= / (?<! 是 lookbehind 断言。
		if i+2 < len(pattern) && pattern[i+2] == '<' && i+3 < len(pattern) &&
			pattern[i+3] != '=' && pattern[i+3] != '!' {
			captures++
		}
	}

	inClass := false
	braceDepth := 0
	for i := 0; i < len(pattern); {
		c := pattern[i]
		if c == '\\' {
			if i+1 >= len(pattern) {
				return fmt.Errorf("trailing backslash")
			}
			n := pattern[i+1]
			// 类内把字符类转义 (\d 等) 用作区间端点是 B.1.4 扩展:
			// [\d-a] / [a-\d] / [\d-\d] 在 u 模式必须 SyntaxError。
			if inClass && isUClassEscapeLetter(n) {
				if uClassEscapeAsRangeEndpoint(pattern, i) {
					return fmt.Errorf("character class escape in class range")
				}
			}
			switch {
			case isASCIIAlpha(n):
				if !uEscapeLetterAllowed(inClass, n) {
					return fmt.Errorf("invalid identity escape \\%c", n)
				}
			case n == '0' && i+2 < len(pattern) && pattern[i+2] >= '0' && pattern[i+2] <= '9':
				// \0 后跟数字 = LegacyOctalEscapeSequence (B.1.4)。
				// \0 单独是合法的 NUL 转义 (CharacterEscape :: 0)。
				return fmt.Errorf("legacy octal escape")
			case n >= '1' && n <= '9':
				// LegacyOctalEscapeSequence / 无对应捕获组的 DecimalEscape。
				num := int(n - '0')
				j := i + 2
				for j < len(pattern) && pattern[j] >= '0' && pattern[j] <= '9' {
					num = num*10 + int(pattern[j]-'0')
					if num > 1<<20 {
						break
					}
					j++
				}
				if num > captures {
					return fmt.Errorf("invalid decimal escape \\%d", num)
				}
			case n < 0x80 && !isUSyntaxChar(n) && n != '0' && n != '/' && !(n == '-' && inClass):
				// SourceCharacter 但非 SyntaxCharacter / 非 '/' (斜杠由
				// RegExp 字面量语法单独允许, 字符串构造里也按规范放行)。
				return fmt.Errorf("invalid identity escape \\%c", n)
			}
			// 跳过整个转义序列, 避免把 \u{...} / \p{...} 内的花括号
			// 误当成独立括号或量词花括号。
			i = uEscapeEnd(pattern, i)
			continue
		}
		switch c {
		case '[':
			if !inClass {
				inClass = true
			}
		case ']':
			if inClass {
				inClass = false
			} else {
				return fmt.Errorf("unmatched ]")
			}
		case '{':
			if !inClass {
				braceDepth++
			}
		case '}':
			if !inClass {
				if braceDepth > 0 {
					braceDepth--
				} else {
					return fmt.Errorf("unmatched }")
				}
			}
		}
		i++
	}
	return nil
}

func isASCIIAlpha(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

// isUSyntaxChar 规范 SyntaxCharacter :: ^ $ \ . * + ? ( ) [ ] { } |
func isUSyntaxChar(c byte) bool {
	switch c {
	case '^', '$', '\\', '.', '*', '+', '?', '(', ')', '[', ']', '{', '}', '|':
		return true
	}
	return false
}

// isUClassEscapeLetter CharacterClassEscape :: d D s S w W
func isUClassEscapeLetter(c byte) bool {
	switch c {
	case 'd', 'D', 's', 'S', 'w', 'W':
		return true
	}
	return false
}

// uEscapeLetterAllowed U 参数下 \+字母 的合法形态 (按 AtomEscape[U] /
// ClassEscape[U] 白名单; 不确定的一律 true 放行给既有翻译链)。
func uEscapeLetterAllowed(inClass bool, c byte) bool {
	switch c {
	case 'b', 'B': // Assertion \b / \B (类外), ClassEscape \b (类内)
		return true
	case 'f', 'n', 'r', 't', 'v': // ControlEscape
		return true
	case 'd', 'D', 's', 'S', 'w', 'W': // CharacterClassEscape
		return true
	case 'c': // \c ControlLetter
		return true
	case 'u', 'x': // \uHHHH / \u{...} / \xHH
		return true
	case 'p', 'P': // \p{...} / \P{...}
		return true
	case 'k': // \k<GroupName> (具名反向引用)
		return !inClass
	case 'A', 'z', 'Z': // ES2026 buffer boundary assertions (u 模式)
		return !inClass
	case 'q': // v 模式 \q{}; u 模式禁用, 但 v 不走本函数
		return false
	default:
		return false
	}
}

// uClassEscapeAsRangeEndpoint 判断位置 i 的 \X (X ∈ CharacterClassEscape)
// 是否紧邻一个未转义的 '-' 且后者构成区间端点。
func uClassEscapeAsRangeEndpoint(pattern string, i int) bool {
	// 前一个是裸 '-': [- \d] 形态里 '-' 在类首不算区间起点, 这里保守只查
	// 「\d-」(前缀端点) 与 「-\d」(后缀端点, 前一个 token 非 '-' 转义)。
	if i+2 < len(pattern) && pattern[i+2] == '-' {
		return true
	}
	if i >= 2 && pattern[i-1] == '-' && (i < 2 || pattern[i-2] != '\\') {
		return true
	}
	return false
}

// uEscapeEnd 返回转义序列之后的位置。
func uEscapeEnd(pattern string, i int) int {
	n := pattern[i+1]
	switch n {
	case 'u':
		if i+2 < len(pattern) && pattern[i+2] == '{' {
			if end := indexByteFrom(pattern, i+3, '}'); end >= 0 {
				return end + 1
			}
		}
		return min(len(pattern), i+6) // \uHHHH
	case 'x':
		return min(len(pattern), i+4) // \xHH
	case 'p', 'P':
		if i+2 < len(pattern) && pattern[i+2] == '{' {
			if end := indexByteFrom(pattern, i+3, '}'); end >= 0 {
				return end + 1
			}
		}
	case 'k':
		if i+2 < len(pattern) && pattern[i+2] == '<' {
			if end := indexByteFrom(pattern, i+3, '>'); end >= 0 {
				return end + 1
			}
		}
	case 'c':
		return min(len(pattern), i+3)
	}
	return min(len(pattern), i+2)
}

func indexByteFrom(s string, from int, b byte) int {
	for i := from; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}
