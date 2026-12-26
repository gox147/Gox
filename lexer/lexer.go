package lexer

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Lexer 将 JavaScript 源代码字符流转换为 Token 序列。
// 这是一个手写的词法分析器，逐字符扫描源码。
type Lexer struct {
	input        string // 源代码
	position     int    // 当前字符位置 (指向当前字符)
	readPosition int    // 下一个字符位置 (指向下一个待读字符)
	ch           rune   // 当前字符 (unicode 码点)
	line         int    // 当前行号
	column       int    // 当前列号

	// 模板字面量状态管理
	// 当处理模板字面量 `...${expr}...` 时，lexer 需要在字符串字面量和
	// JavaScript 表达式之间切换。templateDepth 记录嵌套的模板层数 (支持嵌套模板)。
	// templateBraceDepth 记录当前插值 ${...} 内的花括号嵌套深度。
	inTemplate         bool
	templateDepth      int
	templateBraceDepth int

	// 正则字面量上下文: 追踪前一个 token 类型以区分 / 是除法还是正则开始
	prevTokenType TokenType

	// lastTokStart 记录上一个 (正在扫描的) token 的起始字节偏移, 供
	// NextToken 填 Token.StartOffset ([[SourceText]] 源码切片用)。
	lastTokStart int

	// 花括号/括号种类栈 (见 brace_context.go): 用于判定 `}` 之后的 `/`
	// 是正则还是除法。
	braceStack           []braceKind
	parenStack           []parenKind
	lastRbraceIsBlock    bool // 最近一个 `}` 是否闭合语句块
	lastRparenWasControl bool // 最近一个 `)` 是否控制头括号
	pendingClassBody     bool // 刚见到 class, 下一个 `{` 是类体
	pendingClassIsDecl   bool // 该类体是否为声明形态 (class 在语句位置)

	// JSX 上下文栈 (见 jsx.go): 标签内 / 子文本 / 插值表达式三种帧。
	// 栈空表示当前处于普通代码。
	jsxStack []jsxFrame
}

// New 创建一个新的 Lexer 实例。
func New(input string) *Lexer {
	l := &Lexer{
		input:  input,
		line:   1,
		column: 0,
	}
	l.readChar() // 预读第一个字符
	return l
}

// readChar 读取下一个字符，更新 position 和 readPosition。
//
// 必须按 UTF-8 解码出完整 rune 并把 readPosition 推进对应的字节数:
// Go 的 string 以 UTF-8 存储，逐字节取值会把一个多字节字符拆成多个
// 非法码点 (如 "😀" 的 4 个字节会变成 4 个字符)，字符串字面量的内容
// 在词法阶段就被破坏，后续所有 UTF-16 语义都无从谈起。
func (l *Lexer) readChar() {
	if l.readPosition >= len(l.input) {
		l.ch = 0 // EOF 标记 (NUL 字符)
	} else {
		r, width := utf8.DecodeRuneInString(l.input[l.readPosition:])
		l.ch = r
		l.position = l.readPosition
		l.readPosition += width
		l.column++
		return
	}
	l.position = l.readPosition
	l.readPosition++
	l.column++
}

// peekChar 查看下一个字符但不移动位置 (前瞻)。
func (l *Lexer) peekChar() rune {
	if l.readPosition >= len(l.input) {
		return 0
	}
	r, _ := utf8.DecodeRuneInString(l.input[l.readPosition:])
	return r
}

// peekCharAt 查看 offset 偏移处的字符 (不移动位置)。
// offset 以字节计 (1 表示下一个待读字符)，与历史行为保持一致。
func (l *Lexer) peekCharAt(offset int) rune {
	pos := l.readPosition + offset - 1
	if pos >= len(l.input) {
		return 0
	}
	r, _ := utf8.DecodeRuneInString(l.input[pos:])
	return r
}

// NextToken 返回输入中的下一个 Token。
// 这是词法分析器的主循环，每次调用返回一个 Token。
// 包装层统一更新 prevTokenType，确保所有返回路径（包括提前返回的
// 数字/字符串/模板/正则路径）都正确追踪前一个 token，以便区分
// 除法 / 与正则字面量 / 的上下文。
func (l *Lexer) NextToken() Token {
	tok := l.nextToken()
	// 源码字节区间: StartOffset 是 nextToken 内 skipWhitespaceAndComments
	// 之后记录的起始位置。EndOffset 不能用 readPosition —— 各 token 分支
	// 返回前会预读下一字符, readPosition 已越过 token 终点; 而 position
	// 恰指向 token 结束后的第一个字节 (= token 终点)。
	tok.StartOffset = l.lastTokStart
	end := l.position
	if end > len(l.input) {
		end = len(l.input)
	}
	tok.EndOffset = end
	if tok.EndOffset < tok.StartOffset {
		tok.EndOffset = tok.StartOffset
	}
	// 花括号/括号种类栈必须在**所有**返回路径上更新 (含提前返回的正则/模板
	// 路径), 才能在后续 `}` 处正确判定 `/` 的语义。见 brace_context.go。
	switch tok.Type {
	case LBRACE:
		l.noteOpenBrace()
	case RBRACE:
		l.noteCloseBrace()
	case LPAREN:
		l.noteOpenParen()
	case RPAREN:
		l.noteCloseParen()
	case CLASS:
		l.noteClass()
	}
	l.prevTokenType = tok.Type
	return tok
}

func (l *Lexer) nextToken() Token {
	// 令牌起始字节偏移的保守记录 (JSX 提前返回路径拿到的是近似值; 常规路径
	// 在 skipWhitespaceAndComments 之后重设为精确值)。
	l.lastTokStart = l.position
	// JSX 标签/子文本上下文整体自管词法
	if n := len(l.jsxStack); n > 0 {
		switch l.jsxStack[n-1].kind {
		case jsxTag:
			return l.nextJSXTagToken()
		case jsxChild:
			return l.nextJSXChildToken()
		}
	}

	l.skipWhitespaceAndComments()
	l.lastTokStart = l.position

	// 插值表达式与普通代码共用词法, 但其顶层 { } 要先于普通分派处理。
	// 必须放在 skipWhitespaceAndComments 之后: 带空格的花括号
	// (如 attr={ {a:1} }) 也要计入深度配对, 否则提前弹栈导致词法错位。
	if n := len(l.jsxStack); n > 0 && l.jsxStack[n-1].kind == jsxExpr {
		if tok, ok := l.nextJSXExprBrace(); ok {
			return tok
		}
	}

	// 记录 Token 起始位置
	line := l.line
	col := l.column

	var tok Token

	// 根据当前字符分派
	switch l.ch {
	case '=':
		if l.peekChar() == '=' {
			l.readChar()
			if l.peekChar() == '=' {
				l.readChar()
				tok = Token{Type: STRICT_EQ, Literal: "===", Line: line, Column: col}
			} else {
				tok = Token{Type: EQ, Literal: "==", Line: line, Column: col}
			}
		} else if l.peekChar() == '>' {
			l.readChar()
			tok = Token{Type: ARROW, Literal: "=>", Line: line, Column: col}
		} else {
			tok = Token{Type: ASSIGN, Literal: "=", Line: line, Column: col}
		}
	case '!':
		if l.peekChar() == '=' {
			l.readChar()
			if l.peekChar() == '=' {
				l.readChar()
				tok = Token{Type: STRICT_NOT_EQ, Literal: "!==", Line: line, Column: col}
			} else {
				tok = Token{Type: NOT_EQ, Literal: "!=", Line: line, Column: col}
			}
		} else {
			tok = Token{Type: BANG, Literal: "!", Line: line, Column: col}
		}
	case '+':
		if l.peekChar() == '+' {
			l.readChar()
			tok = Token{Type: INC, Literal: "++", Line: line, Column: col}
		} else if l.peekChar() == '=' {
			l.readChar()
			tok = Token{Type: PLUS_EQ, Literal: "+=", Line: line, Column: col}
		} else {
			tok = Token{Type: PLUS, Literal: "+", Line: line, Column: col}
		}
	case '-':
		if l.peekChar() == '-' {
			l.readChar()
			tok = Token{Type: DEC, Literal: "--", Line: line, Column: col}
		} else if l.peekChar() == '=' {
			l.readChar()
			tok = Token{Type: MINUS_EQ, Literal: "-=", Line: line, Column: col}
		} else {
			tok = Token{Type: MINUS, Literal: "-", Line: line, Column: col}
		}
	case '*':
		if l.peekChar() == '*' {
			l.readChar()
			if l.peekChar() == '=' {
				l.readChar()
				tok = Token{Type: EXPONENT_EQ, Literal: "**=", Line: line, Column: col}
			} else {
				tok = Token{Type: EXPONENT, Literal: "**", Line: line, Column: col}
			}
		} else if l.peekChar() == '=' {
			l.readChar()
			tok = Token{Type: ASTERISK_EQ, Literal: "*=", Line: line, Column: col}
		} else {
			tok = Token{Type: ASTERISK, Literal: "*", Line: line, Column: col}
		}
	case '/':
		// 判断是除法还是正则字面量开始
		if l.isRegexContext() {
			return l.scanRegexLiteral(line, col)
		}
		if l.peekChar() == '=' {
			l.readChar()
			tok = Token{Type: SLASH_EQ, Literal: "/=", Line: line, Column: col}
		} else {
			tok = Token{Type: SLASH, Literal: "/", Line: line, Column: col}
		}
	case '%':
		if l.peekChar() == '=' {
			l.readChar()
			tok = Token{Type: PERCENT_EQ, Literal: "%=", Line: line, Column: col}
		} else {
			tok = Token{Type: PERCENT, Literal: "%", Line: line, Column: col}
		}
	case '<':
		if l.peekChar() == '=' {
			l.readChar()
			tok = Token{Type: LTE, Literal: "<=", Line: line, Column: col}
		} else if l.peekChar() == '<' {
			l.readChar()
			if l.peekChar() == '=' {
				l.readChar()
				tok = Token{Type: SHIFT_LEFT_EQ, Literal: "<<=", Line: line, Column: col}
			} else {
				tok = Token{Type: SHIFT_LEFT, Literal: "<<", Line: line, Column: col}
			}
		} else if l.jsxStartsHere() {
			return l.beginJSXElement(line, col)
		} else {
			tok = Token{Type: LT, Literal: "<", Line: line, Column: col}
		}
	case '>':
		if l.peekChar() == '=' {
			l.readChar()
			tok = Token{Type: GTE, Literal: ">=", Line: line, Column: col}
		} else if l.peekChar() == '>' {
			l.readChar()
			if l.peekChar() == '>' {
				l.readChar()
				if l.peekChar() == '=' {
					l.readChar()
					tok = Token{Type: UNSIGNED_SHR_EQ, Literal: ">>>=", Line: line, Column: col}
				} else {
					tok = Token{Type: UNSIGNED_SHR, Literal: ">>>", Line: line, Column: col}
				}
			} else if l.peekChar() == '=' {
				l.readChar()
				tok = Token{Type: SHIFT_RIGHT_EQ, Literal: ">>=", Line: line, Column: col}
			} else {
				tok = Token{Type: SHIFT_RIGHT, Literal: ">>", Line: line, Column: col}
			}
		} else {
			tok = Token{Type: GT, Literal: ">", Line: line, Column: col}
		}
	case '&':
		if l.peekChar() == '&' {
			l.readChar()
			if l.peekChar() == '=' {
				l.readChar()
				tok = Token{Type: AND_AND_EQ, Literal: "&&=", Line: line, Column: col}
			} else {
				tok = Token{Type: AND, Literal: "&&", Line: line, Column: col}
			}
		} else if l.peekChar() == '=' {
			l.readChar()
			tok = Token{Type: AND_EQ, Literal: "&=", Line: line, Column: col}
		} else {
			tok = Token{Type: BIT_AND, Literal: "&", Line: line, Column: col}
		}
	case '|':
		if l.peekChar() == '|' {
			l.readChar()
			if l.peekChar() == '=' {
				l.readChar()
				tok = Token{Type: OR_OR_EQ, Literal: "||=", Line: line, Column: col}
			} else {
				tok = Token{Type: OR, Literal: "||", Line: line, Column: col}
			}
		} else if l.peekChar() == '=' {
			l.readChar()
			tok = Token{Type: OR_EQ, Literal: "|=", Line: line, Column: col}
		} else {
			tok = Token{Type: BIT_OR, Literal: "|", Line: line, Column: col}
		}
	case '^':
		if l.peekChar() == '=' {
			l.readChar()
			tok = Token{Type: XOR_EQ, Literal: "^=", Line: line, Column: col}
		} else {
			tok = Token{Type: BIT_XOR, Literal: "^", Line: line, Column: col}
		}
	case '~':
		tok = Token{Type: BIT_NOT, Literal: "~", Line: line, Column: col}
	case '?':
		if l.peekChar() == '?' {
			l.readChar()
			if l.peekChar() == '=' {
				l.readChar()
				tok = Token{Type: NULLISH_ASSIGN, Literal: "??=", Line: line, Column: col}
			} else {
				tok = Token{Type: NULL_COALESCE, Literal: "??", Line: line, Column: col}
			}
		} else if l.peekChar() == '.' {
			// 可选链 ?. (注意排除 ?. 数字, 如 a ?.5: 那是条件表达式)
			nc := l.peekCharAt(1)
			if !isDigit(nc) {
				l.readChar()
				tok = Token{Type: OPTIONAL_CHAIN, Literal: "?.", Line: line, Column: col}
			} else {
				tok = Token{Type: QUESTION, Literal: "?", Line: line, Column: col}
			}
		} else {
			tok = Token{Type: QUESTION, Literal: "?", Line: line, Column: col}
		}
	case '.':
		// 检查是否是 ... (扩展/剩余运算符)
		if l.peekChar() == '.' && l.peekCharAt(1) == '.' {
			l.readChar()
			l.readChar()
			tok = Token{Type: SPREAD_REST, Literal: "...", Line: line, Column: col}
		} else if isDigit(l.peekChar()) {
			// 以 . 开头的浮点数: .5, .25
			return l.readNumber(true, line, col)
		} else {
			tok = Token{Type: DOT, Literal: ".", Line: line, Column: col}
		}
	case ',':
		tok = Token{Type: COMMA, Literal: ",", Line: line, Column: col}
	case ':':
		tok = Token{Type: COLON, Literal: ":", Line: line, Column: col}
	case ';':
		tok = Token{Type: SEMICOLON, Literal: ";", Line: line, Column: col}
	case '(':
		tok = Token{Type: LPAREN, Literal: "(", Line: line, Column: col}
	case ')':
		tok = Token{Type: RPAREN, Literal: ")", Line: line, Column: col}
	case '{':
		// 在模板字面量表达式上下文中，追踪花括号嵌套深度
		if l.inTemplate {
			l.templateBraceDepth++
		}
		tok = Token{Type: LBRACE, Literal: "{", Line: line, Column: col}
	case '}':
		// 在模板字面量中，如果花括号深度为 0，说明这个 } 闭合了 ${} 插值表达式
		if l.inTemplate && l.templateBraceDepth == 0 {
			// 消费 } 并读取模板字符串的下一部分
			l.readChar() // 消费 }
			return l.readTemplateString(line, col, false)
		} else if l.inTemplate {
			l.templateBraceDepth--
			tok = Token{Type: RBRACE, Literal: "}", Line: line, Column: col}
		} else {
			tok = Token{Type: RBRACE, Literal: "}", Line: line, Column: col}
		}
	case '[':
		tok = Token{Type: LBRACKET, Literal: "[", Line: line, Column: col}
	case ']':
		tok = Token{Type: RBRACKET, Literal: "]", Line: line, Column: col}
	case '@':
		tok = Token{Type: AT, Literal: "@", Line: line, Column: col}

	case '$':
		// 在模板字面量中，${ 开始插值表达式
		if l.inTemplate && l.peekChar() == '{' {
			l.readChar() // 消费 $
			l.readChar() // 消费 {
			l.templateBraceDepth = 0
			// 提前返回，避免 trailing readChar 消费下一个字符
			return Token{Type: DOLLAR_BRACE, Literal: "${", Line: line, Column: col}
		}
		// 否则 $ 是标识符的一部分 ($foo, $$bar 等)
		return l.lexIdentifierToken(line, col)

	case '"':
		tok = l.readString('"', line, col)
	case '\'':
		tok = l.readString('\'', line, col)
	case '`':
		// 开始或结束模板字面量
		// readTemplateLiteral 内部处理了字符消费，需要提前返回
		return l.readTemplateLiteral(line, col)

	case '#':
		// #name 私有名: # 后必须紧跟标识符起始字符 —— 或 \uXXXX / \u{XXXX} 转义
		// 形态 (规范 PrivateIdentifier :: # IdentifierName, 而 IdentifierName
		// 的任意字符都可写成转义)。test262 的 *-privatename-identifier* 用例簇
		// 正是拿 #\u006F / #\u2118 / #ZW_\u200D_J 这类形态点名这一条; 转义形态
		// 与字面形态必须切出**同一个** PRIVATE_NAME (字面量已解码), 否则
		// `#o` 声明、`this.#\u006F` 访问会判成两个不同的私有名。
		// 字面 # (无标识符跟随) 仍走 ILLEGAL —— Gox 无 shebang/私有名以外的 # 用法。
		// 注意: 标识符路径必须提前 return —— readIdentifier 停在下一个字符上,
		// 落到底部公共 readChar() 会多吞一个字符 (实测把 #m( 的 ( 吞掉)。
		l.readChar()
		if isIdentifierStart(l.ch) || (l.ch == '\\' && l.peekChar() == 'u') {
			ident := l.readIdentifier()
			if ident != "" {
				return Token{Type: PRIVATE_NAME, Literal: "#" + ident, Line: line, Column: col}
			}
		}
		tok = Token{Type: ILLEGAL, Literal: "#", Line: line, Column: col}

	case 0:
		tok = Token{Type: EOF, Literal: "", Line: line, Column: col}

	default:
		if isDigit(l.ch) {
			return l.readNumber(false, line, col)
		}
		if isIdentifierStart(l.ch) || (l.ch == '\\' && l.peekChar() == 'u') {
			return l.lexIdentifierToken(line, col)
		}
		// 无法识别的字符
		tok = Token{Type: ILLEGAL, Literal: string(l.ch), Line: line, Column: col}
	}

	l.readChar()
	return tok
}

// isRegexContext 判断当前 / 是否为正则字面量的开始。
// 基于前一个 token 类型: 如果前一个 token 是标识符、数字、字符串、
// )、]、}、this、true、false、null、undefined 等，则 / 是除法。
// 否则 / 是正则字面量的开始。
//
// RBRACE 是唯一的例外: `}` 之后 `/` 是除法还是正则, 取决于该 `}` 闭合的是
// 表达式 (对象字面量 / 函数体 / 类体 → 除法) 还是语句块 (→ 正则开始)。
// 这一信息由 braceStack 追踪 (见 brace_context.go)。
func (l *Lexer) isRegexContext() bool {
	switch l.prevTokenType {
	case RBRACE:
		// 闭合语句块的 `}` 之后, `/` 起一个正则 (如 `if (x) {} /re/.test(s)`)。
		return l.lastRbraceIsBlock
	case RPAREN:
		// 控制头括号的 `)` 之后, `/` 起一个正则 —— 该 `)` 之后是控制结构的
		// 语句体, 可以是一条以正则开头的表达式语句 (如 `if (x) /re/.test(s)`
		// / `do {} while (x) /re/`; node 22 实测合法)。普通分组/调用括号的
		// `)` 之后则是除法 (`(a) / 2` / `foo() / 2`)。
		return l.lastRparenWasControl
	case IDENTIFIER, INT_LITERAL, FLOAT_LITERAL, STRING_LITERAL, REGEX_LITERAL,
		RBRACKET, BIGINT_LITERAL, PRIVATE_NAME,
		THIS, TRUE, FALSE, NULL, UNDEFINED,
		INC, DEC:
		// PRIVATE_NAME 是 MemberExpression 的尾部 (`this.#x / 2` /
		// `this.#x /= 1`), 其后 `/` 只能是除法或 /=, 不是正则起始。
		return false
	}
	return true
}

// scanRegexLiteral 扫描正则字面量 /pattern/flags。
func (l *Lexer) scanRegexLiteral(line, col int) Token {
	var sb strings.Builder

	// 消费开头的 /
	l.readChar()

	// 扫描正则模式 (在字符类 [...] 内不处理转义)
	//
	// 规范 12.2.5.1 / 12.9.5: RegularExpressionLiteral 的 RegularExpressionBody
	// 及 RegularExpressionBackslashSequence 均不得含 LineTerminator
	// (LF/CR/LS/PS)，转义反斜杠后同样不行。此前只拦裸 `\n`，于是
	// `/\<LF>/`、`/<LS>/`、`/a\<PS>/` 被扫成合法正则字面量并漏到运行期，
	// 令 test262 negative:phase:parse 用例先执行 $DONOTEVALUATE() 而失败。
	inCharClass := false
	for l.ch != 0 {
		if isLineTerminator(l.ch) {
			return Token{Type: ILLEGAL, Literal: "/" + sb.String(), Line: line, Column: col}
		}
		if l.ch == '\\' {
			sb.WriteRune(l.ch)
			l.readChar()
			if l.ch != 0 {
				if isLineTerminator(l.ch) {
					return Token{Type: ILLEGAL, Literal: "/" + sb.String(), Line: line, Column: col}
				}
				sb.WriteRune(l.ch)
				l.readChar()
			}
			continue
		}
		if l.ch == '[' && !inCharClass {
			inCharClass = true
			sb.WriteRune(l.ch)
			l.readChar()
			continue
		}
		if l.ch == ']' && inCharClass {
			inCharClass = false
			sb.WriteRune(l.ch)
			l.readChar()
			continue
		}
		if l.ch == '/' && !inCharClass {
			break
		}
		sb.WriteRune(l.ch)
		l.readChar()
	}

	// 消费结尾的 /
	if l.ch == '/' {
		l.readChar()
	} else {
		// 没有闭合的 /，返回 ILLEGAL
		return Token{Type: ILLEGAL, Literal: "/" + sb.String(), Line: line, Column: col}
	}

	pattern := sb.String()

	// 扫描标志位 (g, i, m, s, u, y)
	var flags strings.Builder
	for l.ch != 0 && isRegexFlag(l.ch) {
		flags.WriteRune(l.ch)
		l.readChar()
	}

	// 完整的正则字面量: pattern + flags
	// Literal 中存储格式: pattern\x00flags。分隔符必须是 pattern 里**不可能出现**
	// 的字符 —— `|` 本身就是合法的正则字符 (或运算/字符类/转义)，用它分隔会让
	// `/a|b/` 被解码成 pattern="a"、flags="b|"。NUL (`\x00`) 不可能出现在源码的
	// 正则体里 (源码是文本，字面上的 `\0` 是两个字符 backslash+0)，故用 NUL。
	literal := pattern + "\x00" + flags.String()
	return Token{Type: REGEX_LITERAL, Literal: literal, Line: line, Column: col}
}

// isRegexFlag 判断字符是否为有效的正则标志。
func isRegexFlag(ch rune) bool {
	switch ch {
	// v (unicodeSets, ES2024) 已收录: object/regexp_vmode.go 实现了 v 模式
	// 类集合语法 (嵌套类/集合运算/\q 字符串/保留标点) → RE2 物化翻译器,
	// 解析期非法形态会经 regexp.Compile 报 SyntaxError, 不再有"负测试推迟
	// 到运行期"的问题。
	case 'd', 'g', 'i', 'm', 's', 'u', 'v', 'y':
		return true
	}
	return false
}

// 标识符以字母、下划线或 $ 开头，后续可包含字母、数字、下划线或 $。
func (l *Lexer) readIdentifier() string {
	name, _, _ := l.readIdentifierWithEscapes()
	return name
}

// readIdentifierWithEscapes 读取一个标识符, 支持内嵌 unicode 转义序列
// (`\uXXXX` / `\u{XXXX}`)。返回解码后的名字与「是否含过转义」标志。
//
// 规范 (11.6.2 / 11.6.1): IdentifierName 的任意字符都可写成 \uXXXX 转义;
// 但**关键字不得含转义** —— 一个拼作保留字的转义标识符不是关键字, 只能作
// PropertyName (IdentifierName), 不能作 Identifier 引用/绑定。
// 调用方据 escaped 决定: 置 IDENTIFIER 类型 (绝不 LookupIdentifier 成关键字),
// 并在作绑定/引用时校验是否恰好拼成保留字。
func (l *Lexer) readIdentifierWithEscapes() (name string, escaped bool, bad bool) {
	var sb strings.Builder
	first := true
	for {
		if l.ch == '\\' && l.peekChar() == 'u' {
			r, ok := l.readUnicodeEscapeSequence()
			if !ok {
				return sb.String(), escaped, true
			}
			if first {
				// 起始位只允许 ID_Start (isIdentifierStart 已排除 ZWNJ/ZWJ,
				// 它们在规范里只是 IdentifierPart): `var \u200C;`、
				// `class C { #\u200D_ZWJ; }` 都是早错。此处**不能**像以前那样
				// 放宽成 "Start 或 Part 任一成立" —— 那样零宽字符开头的名字
				// 会被放过, 上面两簇 negative 用例全灭。
				if !isIdentifierStart(r) {
					return sb.String(), escaped, true
				}
			} else if !isIdentifierPart(r) {
				return sb.String(), escaped, true
			}
			escaped = true
			sb.WriteRune(r)
			first = false
			continue
		}
		if first {
			if !isIdentifierStart(l.ch) {
				break
			}
		} else if !isIdentifierPart(l.ch) {
			break
		}
		sb.WriteRune(l.ch)
		l.readChar()
		first = false
	}
	return sb.String(), escaped, false
}

// readUnicodeEscapeSequence 在 l.ch == '\\' 且 peek == 'u' 时消费一个
// `\uXXXX` 或 `\u{XXXX}` 序列并返回解码出的码点。成功时 l.ch 停在序列
// 之后的第一个字符上。失败返回 ok=false 且不推进位置。
func (l *Lexer) readUnicodeEscapeSequence() (rune, bool) {
	// l.ch='\\', peek='u'
	l.readChar() // 消费 \
	l.readChar() // 消费 u
	if l.ch == '{' {
		l.readChar() // 消费 {
		start := l.position
		for isHexDigit(l.ch) {
			l.readChar()
		}
		if l.ch != '}' || l.position == start {
			return 0, false
		}
		r, err := hexToRune(l.input[start:l.position])
		if err != nil || r > 0x10FFFF {
			return 0, false
		}
		l.readChar() // 消费 }
		return r, true
	}
	// \uXXXX: 恰好 4 位十六进制
	if !isHexDigit(l.ch) {
		return 0, false
	}
	start := l.position
	for i := 0; i < 4; i++ {
		if !isHexDigit(l.ch) {
			return 0, false
		}
		l.readChar()
	}
	r, err := hexToRune(l.input[start : start+4])
	if err != nil {
		return 0, false
	}
	return r, true
}

// lexIdentifierToken 读取一个 (可含 unicode 转义) 标识符并产 token。
// 含转义的标识符恒为 IDENTIFIER —— 绝不 LookupIdentifier 成关键字
// (关键字不得含转义); Token.IdentHasEscape 置位供 parser 判定
// 「转义拼出的保留字」是否非法 (作绑定/引用名时非法, 作 PropertyName 合法)。
func (l *Lexer) lexIdentifierToken(line, col int) Token {
	name, escaped, bad := l.readIdentifierWithEscapes()
	if bad {
		return Token{Type: ILLEGAL, Literal: name, Line: line, Column: col}
	}
	if escaped {
		return Token{Type: IDENTIFIER, Literal: name, Line: line, Column: col, IdentHasEscape: true}
	}
	return Token{Type: LookupIdentifier(name), Literal: name, Line: line, Column: col}
}

// readNumber 读取一个数字字面量。
// 支持: 整数(42), 浮点数(3.14), 科学计数法(1e5), 二进制(0b1010), 八进制(0o755), 十六进制(0xFF)
// leadingDot: 如果为 true，表示数字以 . 开头 (如 .5)
func (l *Lexer) readNumber(leadingDot bool, line, col int) Token {
	var sb strings.Builder
	isFloat := leadingDot
	// rawStart: 数字字面量在源码里的起始偏移 —— 收尾时用它取出**带分隔符**
	// 的原始文本做 NumericLiteralSeparator 位置校验 (有效数字被 sb 剥掉了
	// '_', 只看 sb 无法判断 1__0 / 0x_1 / 10._1 这类非法形态)。
	rawStart := l.position

	if leadingDot {
		sb.WriteByte('.')
		l.readChar() // 消费 '.'
	}

	// 检查十六进制/二进制/八进制前缀
	if l.ch == '0' && (l.peekChar() == 'x' || l.peekChar() == 'X') {
		// 十六进制: 0xFF
		sb.WriteRune(l.ch)
		l.readChar()
		sb.WriteRune(l.ch)
		l.readChar()
		for isHexDigit(l.ch) || l.ch == '_' {
			if l.ch == '_' {
				l.readChar()
				continue
			}
			sb.WriteRune(l.ch)
			l.readChar()
		}
		return l.finishNumber(sb.String(), false, l.input[rawStart:l.position], line, col)
	} else if l.ch == '0' && (l.peekChar() == 'b' || l.peekChar() == 'B') {
		// 二进制: 0b1010
		sb.WriteRune(l.ch)
		l.readChar()
		sb.WriteRune(l.ch)
		l.readChar()
		for l.ch == '0' || l.ch == '1' || l.ch == '_' {
			if l.ch == '_' {
				l.readChar()
				continue
			}
			sb.WriteRune(l.ch)
			l.readChar()
		}
		return l.finishNumber(sb.String(), false, l.input[rawStart:l.position], line, col)
	} else if l.ch == '0' && (l.peekChar() == 'o' || l.peekChar() == 'O') {
		// 八进制: 0o755
		sb.WriteRune(l.ch)
		l.readChar()
		sb.WriteRune(l.ch)
		l.readChar()
		for (l.ch >= '0' && l.ch <= '7') || l.ch == '_' {
			if l.ch == '_' {
				l.readChar()
				continue
			}
			sb.WriteRune(l.ch)
			l.readChar()
		}
		return l.finishNumber(sb.String(), false, l.input[rawStart:l.position], line, col)
	}

	// 十进制整数部分 (支持下划线分隔符 1_000)
	if !leadingDot && l.ch == '0' && (isDigit(l.peekChar()) || l.peekChar() == '_') {
		// LegacyOctalLikeDecimalIntegerLiteral (`00` / `01` / `0123`) 与
		// 单个 `0` 都**不允许**数字分隔符: `0_0` / `01_0` / `00_0` 里的 `_`
		// 属于后面的标识符 (`_0` 是合法标识符名), 而数字字面量后紧跟
		// IdentifierStart 是早错 ⇒ 停在数字上, 由 finishNumber 判非法。
		// 此前这里把 `_` 当分隔符一并吃掉, 于是 `00_0` 被读成合法的 000
		// (test262 language/literals/numeric 与 bigint 两簇共 10+ 条)。
		sb.WriteRune(l.ch)
		l.readChar()
		for isDigit(l.ch) {
			sb.WriteRune(l.ch)
			l.readChar()
		}
	} else {
		for isDigit(l.ch) || l.ch == '_' {
			if l.ch == '_' {
				l.readChar()
				continue
			}
			sb.WriteRune(l.ch)
			l.readChar()
		}
	}

	// 小数部分
	if l.ch == '.' && !leadingDot {
		isFloat = true
		sb.WriteRune(l.ch)
		l.readChar()
		for isDigit(l.ch) || l.ch == '_' {
			if l.ch == '_' {
				l.readChar()
				continue
			}
			sb.WriteRune(l.ch)
			l.readChar()
		}
	}

	// 科学计数法
	if l.ch == 'e' || l.ch == 'E' {
		isFloat = true
		sb.WriteRune(l.ch)
		l.readChar()
		if l.ch == '+' || l.ch == '-' {
			sb.WriteRune(l.ch)
			l.readChar()
		}
		for isDigit(l.ch) || l.ch == '_' {
			if l.ch == '_' {
				l.readChar()
				continue
			}
			sb.WriteRune(l.ch)
			l.readChar()
		}
	}

	return l.finishNumber(sb.String(), isFloat, l.input[rawStart:l.position], line, col)
}

// finishNumber 收尾数字字面量，处理 BigInt 的 "n" 后缀。
//
// BigInt 字面量的语法约束在此拒绝:
//   - 不允许小数点与指数部分 (1.5n / 1e3n 均为 SyntaxError)
//   - "n" 之后不允许紧跟标识符字符 (1nx 不是 "1n" 后跟 x，而是非法词素)
func (l *Lexer) finishNumber(literal string, isFloat bool, raw string, line, col int) Token {
	if l.ch != 'n' {
		// 数字字面量后紧跟 IdentifierStart 是早错: `3in []` (规范 11.8.3
		// NumericLiteral 不得紧跟 IdentifierStart)。此前不检查, `3in` 被切成
		// 3 与 in ⇒ 解析成 `3 in []` 这个**合法**表达式, 用例反而跑起来
		// (test262 numeric-followed-by-ident.js)。
		if isIdentifierStart(l.ch) {
			return Token{Type: ILLEGAL, Literal: "identifier starts immediately after numeric literal", Line: line, Column: col}
		}
		if reason := invalidNumericSeparator(raw); reason != "" {
			return Token{Type: ILLEGAL, Literal: reason, Line: line, Column: col}
		}
		tokType := INT_LITERAL
		if isFloat {
			tokType = FLOAT_LITERAL
		}
		return Token{Type: tokType, Literal: literal, Line: line, Column: col}
	}
	if isFloat {
		return Token{Type: ILLEGAL, Literal: "BigInt literal cannot contain a decimal point or exponent", Line: line, Column: col}
	}
	// BigIntLiteral 不允许 LegacyOctalIntegerLiteral / NonOctalDecimal 形态:
	// `00n` / `01n` / `08n` / `012348n` 全部是早错 (规范 11.8.3.1:
	// BigIntLiteral :: 0 | DecimalDigits ... , 不含前导 0 后跟数字)。
	if len(raw) > 1 && raw[0] == '0' && raw[1] >= '0' && raw[1] <= '9' {
		return Token{Type: ILLEGAL, Literal: "invalid BigInt literal (leading zero)", Line: line, Column: col}
	}
	l.readChar() // 消费 'n'
	if isIdentifierStart(l.ch) || isDigit(l.ch) {
		return Token{Type: ILLEGAL, Literal: "invalid BigInt literal", Line: line, Column: col}
	}
	if reason := invalidNumericSeparator(raw); reason != "" {
		return Token{Type: ILLEGAL, Literal: reason, Line: line, Column: col}
	}
	return Token{Type: BIGINT_LITERAL, Literal: literal, Line: line, Column: col}
}

// invalidNumericSeparator 校验数字字面量**原始文本**里 `_` 的位置。
// 返回 "" 表示合法, 否则返回给 parser 的错误原因。
//
// 规范 (11.8.3 NumericLiteralSeparator): `_` 不得出现在 ——
//   - 开头 / 结尾 (1_ / _1)
//   - 连续两个 (1__0)
//   - 进制前缀之后 (0x_1 / 0b_1 / 0o_1)
//   - 小数点前后 (10._1 / .0_1)
//   - 指数符 e/E 前后 (10.0_e1 / 1e_1)
//
// 只看"剥掉分隔符的数字"无法判断这些形态 —— 所以必须看原始文本。
func invalidNumericSeparator(raw string) string {
	if !strings.ContainsRune(raw, '_') {
		return ""
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '_' {
			continue
		}
		if i == 0 || i == len(raw)-1 {
			return "numeric separator not allowed at start or end of numeric literal"
		}
		prev, next := raw[i-1], raw[i+1]
		if prev == '_' || next == '_' {
			return "numeric separator not allowed adjacent to another separator"
		}
		// 进制前缀 0x/0b/0o 之后紧跟分隔符 (i == 2 即 `0x_`)
		if i == 2 && (raw[1] == 'x' || raw[1] == 'X' || raw[1] == 'b' || raw[1] == 'B' || raw[1] == 'o' || raw[1] == 'O') {
			return "numeric separator not allowed after radix prefix"
		}
		if prev == '.' || next == '.' {
			return "numeric separator not allowed adjacent to decimal point"
		}
		// 指数符 e/E 前后。仅十进制: 十六进制字面量里的 E/D/F 本身就是
		// 数字 (`0xE_E` 合法), 套这条规则会把它误杀。
		if !hasRadixPrefix(raw) && (prev == 'e' || prev == 'E' || next == 'e' || next == 'E') {
			return "numeric separator not allowed adjacent to exponent"
		}
	}
	return ""
}

// hasRadixPrefix 报告 raw 是否为 0x/0b/0o (含大写) 进制字面量。
func hasRadixPrefix(raw string) bool {
	return len(raw) > 1 && raw[0] == '0' &&
		(raw[1] == 'x' || raw[1] == 'X' || raw[1] == 'b' || raw[1] == 'B' || raw[1] == 'o' || raw[1] == 'O')
}

// readString 读取一个用引号包围的字符串字面量。
// 支持转义: \n, \t, \r, \\, \", \', \`, \${, \0, \uXXXX
// scanEscapeSequence 解析反斜杠之后的转义序列。
// 进入时 l.ch == '\\'；返回时 l.ch 停在本次转义消费的最后一个字符上，
// 调用方随后统一 readChar 前进到下一个字符。
// sb 写入解码结果（LineContinuation 不写任何字符）。
// 返回 legacyOctal（出现 LegacyOctalEscapeSequence / NonOctalDecimalEscapeSequence）
// 与 invalid（非空为非法转义序列的错误信息，如 \xHH / \uXXXX / \u{...} 格式错误）。
func (l *Lexer) scanEscapeSequence(sb *strings.Builder) (legacyOctal bool, invalid string) {
	l.readChar() // 进入转义体
	switch l.ch {
	case 'n':
		sb.WriteRune('\n')
	case 't':
		sb.WriteRune('\t')
	case 'r':
		sb.WriteRune('\r')
	case 'b':
		sb.WriteRune('\b')
	case 'f':
		sb.WriteRune('\f')
	case 'v':
		sb.WriteRune('\v')
	case '\\':
		sb.WriteRune('\\')
	case '"':
		sb.WriteRune('"')
	case '\'':
		sb.WriteRune('\'')
	case '`':
		sb.WriteRune('`')
	case '$':
		sb.WriteRune('$')
	case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		// DecimalDigit 开头的转义:
		//   - \0 且后随非十进制数字 → U+0000 (严格模式亦合法)
		//   - \8 / \9 / \08 / \09 → NonOctalDecimalEscapeSequence: 字面数字字符
		//   - 其余 0-7 开头 → LegacyOctalEscapeSequence (最多 3 位; 首位 4-7 时最多 2 位)
		first := l.ch
		if first == '8' || first == '9' {
			sb.WriteRune(first)
			legacyOctal = true
			break
		}
		next := l.peekChar()
		if first == '0' && !(next >= '0' && next <= '9') {
			sb.WriteRune(0)
			break
		}
		legacyOctal = true
		maxDigits := 2
		if first <= '3' {
			maxDigits = 3
		}
		val := int(first - '0')
		digits := 1
		for digits < maxDigits {
			ch := l.peekChar()
			if ch < '0' || ch > '7' {
				break
			}
			val = val*8 + int(ch-'0')
			l.readChar()
			digits++
		}
		sb.WriteRune(rune(val))
	case 'x':
		// HexEscapeSequence: \xHH (恰好两位十六进制)
		h1 := l.peekChar()
		h2 := l.peekCharAt(2)
		if !isHexDigit(h1) || !isHexDigit(h2) {
			invalid = "SyntaxError: invalid hexadecimal escape sequence"
			break
		}
		l.readChar()
		l.readChar()
		if r, err := hexToRune(string([]rune{h1, h2})); err == nil {
			sb.WriteRune(r)
		}
	case 'u':
		// UnicodeEscapeSequence: \uXXXX 或 \u{CodePoint}
		if l.peekChar() == '{' {
			l.readChar() // 消费 '{'
			val := 0
			n := 0
			bad := false
			for {
				ch := l.peekChar()
				if ch == '}' {
					l.readChar() // 消费 '}'
					break
				}
				if ch == 0 || !isHexDigit(ch) {
					bad = true
					break
				}
				l.readChar()
				val = val*16 + hexVal(l.ch)
				n++
				if val > 0x10FFFF {
					bad = true
				}
			}
			if bad || n == 0 {
				invalid = "SyntaxError: invalid Unicode escape sequence"
				break
			}
			sb.WriteRune(rune(val))
			break
		}
		var digits [4]rune
		ok := true
		for i := 0; i < 4; i++ {
			ch := l.peekCharAt(i + 1)
			if !isHexDigit(ch) {
				ok = false
				break
			}
			digits[i] = ch
		}
		if !ok {
			invalid = "SyntaxError: invalid Unicode escape sequence"
			break
		}
		for i := 0; i < 4; i++ {
			l.readChar()
		}
		r, _ := hexToRune(string(digits[:]))
		// 代理对合并: 规范里字符串是 UTF-16 码元序列, 字面量
		// `\uD800\uDC00` 表示一对代理项 (对应同一补充平面码点)。Go 字符串按
		// 码点存储, 分开 WriteRune 两个孤立代理项会各退化为 U+FFFD; 因此
		// 高位代理项紧跟低位代理项转义时, 合并成单个 rune 写入。
		if r >= 0xD800 && r <= 0xDBFF && l.peekCharAt(1) == '\\' && l.peekCharAt(2) == 'u' {
			var lo [4]rune
			okLo := true
			for i := 0; i < 4; i++ {
				ch := l.peekCharAt(i + 3)
				if !isHexDigit(ch) {
					okLo = false
					break
				}
				lo[i] = ch
			}
			if okLo {
				lr, _ := hexToRune(string(lo[:]))
				if lr >= 0xDC00 && lr <= 0xDFFF {
					for i := 0; i < 6; i++ {
						l.readChar()
					}
					r = 0x10000 + ((r - 0xD800) << 10) + (lr - 0xDC00)
				}
			}
		}
		sb.WriteRune(r)
	case '\n', '\r':
		// LineContinuation: 反斜杠 + 行终止符 —— 不产生任何字符。
		// \r\n 视为单个行终止符, 故吃掉紧随的 \n。
		if l.ch == '\r' && l.peekChar() == '\n' {
			l.readChar()
		}
	case '\u2028', '\u2029':
		// LineContinuation 亦包含 LINE/PARAGRAPH SEPARATOR (ES2019 JSON superset)
	default:
		if l.ch == 0 {
			invalid = "SyntaxError: unterminated escape sequence"
			break
		}
		// NonEscapeCharacter: 反斜杠被丢弃, 值就是该字符本身
		sb.WriteRune(l.ch)
	}
	return legacyOctal, invalid
}

func hexVal(ch rune) int {
	switch {
	case ch >= '0' && ch <= '9':
		return int(ch - '0')
	case ch >= 'a' && ch <= 'f':
		return int(ch-'a') + 10
	case ch >= 'A' && ch <= 'F':
		return int(ch-'A') + 10
	}
	return -1
}

func (l *Lexer) readString(quote rune, line, col int) Token {
	l.readChar() // 消费开始引号

	var sb strings.Builder
	hadEscape := false
	legacyOctal := false
	invalidEscape := ""
	for l.ch != quote {
		if l.ch == 0 {
			// 未终止的字符串
			return Token{Type: ILLEGAL, Literal: "unterminated string", Line: line, Column: col}
		}
		if l.ch == '\\' {
			// 转义序列
			hadEscape = true
			lg, inv := l.scanEscapeSequence(&sb)
			if lg {
				legacyOctal = true
			}
			if inv != "" && invalidEscape == "" {
				invalidEscape = inv
			}
		} else if l.ch == '\n' || l.ch == '\r' {
			// 普通字符串中不允许裸换行 (模板字面量除外)
			return Token{Type: ILLEGAL, Literal: "unterminated string", Line: line, Column: col}
		} else {
			sb.WriteRune(l.ch)
		}
		l.readChar()
	}

	return Token{
		Type:              STRING_LITERAL,
		Literal:           sb.String(),
		Line:              line,
		Column:            col,
		HadEscape:         hadEscape,
		LegacyOctalEscape: legacyOctal,
		InvalidEscape:     invalidEscape,
	}
}

// readTemplateLiteral 开始读取模板字面量。
// 遇到 ` 时调用，返回模板字符串内容或 ${ 插值标记。
// 支持嵌套模板: 在 `${}` 内再次遇到 ` 会进入内层模板, 深度+1。
func (l *Lexer) readTemplateLiteral(line, col int) Token {
	l.readChar() // 消费开始反引号 `

	// 设置模板字面量上下文 (支持嵌套, 深度+1)
	l.inTemplate = true
	l.templateDepth++
	l.templateBraceDepth = 0

	// 模板的首个 token 使用 BACKTICK 类型,
	// 与普通字符串 STRING_LITERAL 区分 (用于 tagged template: tag`...`)
	return l.readTemplateString(line, col, true)
}

// readTemplateString 读取模板字面量中的字符串部分。
// 遇到 ${ 时返回 DOLLAR_BRACE 令牌，遇到结束 ` 时返回 STRING_LITERAL 令牌。
// isFirst 为 true 时 (模板第一个 token) 返回 BACKTICK 类型,
// 以与普通字符串区分 (tagged template 需要)。
func (l *Lexer) readTemplateString(line, col int, isFirst bool) Token {
	var sb strings.Builder
	var raw strings.Builder
	legacyOctal := false
	invalidEscape := ""

	for {
		if l.ch == 0 {
			return Token{Type: ILLEGAL, Literal: "unterminated template literal", Line: line, Column: col}
		}

		if l.ch == '`' {
			// 模板字面量结束 (当前层)
			l.readChar() // 消费结束反引号
			l.templateDepth--
			if l.templateDepth == 0 {
				l.inTemplate = false
			}
			tokType := STRING_LITERAL
			if isFirst {
				tokType = BACKTICK
			}
			return Token{
				Type:              tokType,
				Literal:           sb.String(),
				Line:              line,
				Column:            col,
				HadEscape:         true,
				LegacyOctalEscape: legacyOctal,
				InvalidEscape:     invalidEscape,
				Raw:               raw.String(),
			}
		}

		if l.ch == '$' && l.peekChar() == '{' {
			// 模板插值开始 ${...}
			// 不消费 ${，只返回字符串部分 (可能为空)
			// 下次 NextToken 调用时由 case '$' 处理 DOLLAR_BRACE
			tokType := STRING_LITERAL
			if isFirst {
				tokType = BACKTICK
			}
			return Token{
				Type:              tokType,
				Literal:           sb.String(),
				Line:              line,
				Column:            col,
				LegacyOctalEscape: legacyOctal,
				InvalidEscape:     invalidEscape,
				Raw:               raw.String(),
			}
		}

		rawStart := l.position
		switch {
		case l.ch == '\\':
			// 转义序列 (与普通字符串同一套解码规则)
			lg, inv := l.scanEscapeSequence(&sb)
			if lg {
				legacyOctal = true
			}
			if inv != "" && invalidEscape == "" {
				invalidEscape = inv
			}
			raw.WriteString(normalizeRawNewlines(l.sliceFrom(rawStart)))
		case l.ch == '\r':
			// 模板中的 <CR><LF> / <CR> 按规范归一为单个 <LF> (TV 与 TRV 同)
			if l.peekChar() == '\n' {
				l.readChar()
			}
			sb.WriteRune('\n')
			raw.WriteString("\n")
		case l.ch == '\n':
			sb.WriteRune('\n')
			raw.WriteRune('\n')
		default:
			sb.WriteRune(l.ch)
			raw.WriteRune(l.ch)
		}

		l.readChar()
	}
}

// sliceFrom 返回源码从字节偏移 start 到当前字符 (l.ch) 末尾的切片。
func (l *Lexer) sliceFrom(start int) string {
	if l.ch == 0 {
		if start <= len(l.input) {
			return l.input[start:]
		}
		return ""
	}
	end := l.position + utf8.RuneLen(l.ch)
	if end > len(l.input) {
		end = len(l.input)
	}
	if start < 0 {
		start = 0
	}
	if start >= end {
		return ""
	}
	return l.input[start:end]
}

// normalizeRawNewlines 把原始模板文本中的 <CR><LF> / <CR> 归一为 <LF>。
func normalizeRawNewlines(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}

// isLineTerminator 报告 r 是否为 JS 的 LineTerminator 码点。
//
// 规范 12.3: LineTerminator :: <LF> | <CR> | <LS> | <PS>, 即
// U+000A, U+000D, U+2028, U+2029。多行注释里出现任一码点, 整个注释就
// 被当作一个 LineTerminator (供 ASI 判定)。此前只认 \n, 于是
// `”/*<LS>*/”` / `”/*<CR>*/”` 这类被误判为「同一行缺分号」。
func isLineTerminator(r rune) bool {
	return r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029'
}

// isWhiteSpace 报告 r 是否为 ECMAScript 规范 12.2 的 WhiteSpace 码点。
// 不含 LineTerminator（LF/CR/LS/PS）——那四个在 skipWhitespaceAndComments
// 里单独按行计数处理，混进来会让行号错乱。
//
// WhiteSpace :: TAB | VT | FF | SP | NBSP | ZWNBSP | USP
//   - U+0009 TAB / U+000B VT / U+000C FF / U+0020 SP
//   - U+00A0 NBSP（不换行空格）
//   - U+FEFF ZWNBSP（BOM，规范允许出现在源文本任意位置）
//   - USP = Unicode Space_Separator（Zs）类别：U+1680、U+2000..U+200A、
//     U+202F、U+205F、U+3000
//
// 不用 unicode.IsSpace：它多算了 U+0085（NEL，ES 里不是空白），会把本该
// 报语法错的源码静默放过；也少算了 ES 允许的 U+FEFF。
func isWhiteSpace(r rune) bool {
	switch r {
	case '\t', '\v', '\f', ' ', '\u00A0', '\uFEFF', '\u1680', '\u202F', '\u205F', '\u3000':
		return true
	}
	return r >= '\u2000' && r <= '\u200A'
}

// skipWhitespaceAndComments 跳过空白字符和注释。
// 支持: ES WhiteSpace 全集（含 NBSP/BOM/Zs）、换行 (CR/LF/LS/PS)、
// 单行注释 (//)、多行注释 (/* */)。
func (l *Lexer) skipWhitespaceAndComments() {
	for {
		switch {
		case isWhiteSpace(l.ch):
			l.readChar()
		case l.ch == '\r':
			// CR 与 CRLF 都只算一个行终止符 (\r\n 不重复计数)。
			l.line++
			l.column = 0
			l.readChar()
			if l.ch == '\n' {
				l.readChar()
			}
		case l.ch == '\n' || l.ch == '\u2028' || l.ch == '\u2029':
			l.line++
			l.column = 0
			l.readChar()
		case l.ch == '/' && l.peekChar() == '/':
			// 单行注释
			for !isLineTerminator(l.ch) && l.ch != 0 {
				l.readChar()
			}
		case l.ch == '/' && l.peekChar() == '*':
			// 多行注释
			l.readChar() // 消费 /
			l.readChar() // 消费 *
			for {
				if l.ch == 0 {
					return // 未终止的注释，直接返回
				}
				if l.ch == '*' && l.peekChar() == '/' {
					l.readChar() // 消费 *
					l.readChar() // 消费 /
					break
				}
				if isLineTerminator(l.ch) {
					l.line++
					l.column = 0
					if l.ch == '\r' && l.peekChar() == '\n' {
						l.readChar() // CRLF 只算一个行终止符
					}
				}
				l.readChar()
			}
		default:
			return
		}
	}
}

// === 辅助函数 ===

func isDigit(ch rune) bool {
	return ch >= '0' && ch <= '9'
}

func isHexDigit(ch rune) bool {
	return (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')
}

// isIdentifierStart / isIdentifierPart 判定 ID_Start / ID_Continue。
//
// 规范 (11.6.2) 的 ID_Start / ID_Continue 取自 Unicode 属性的最新版本；
// test262 覆盖了 Unicode 15.1 / 16.0 / 17.0 新增的标识符码点，而 Go 1.26
// 的 unicode 表仍停在 15.0.0。这里改用 UCD 17.0.0 DerivedCoreProperties
// 生成的 ID_Start / ID_Continue 范围表（已含 Other_ID_Start / Other_ID_Continue，
// 且已按 Pattern_Syntax 排除 U+2E2F 等）。旧实现在此基础上直接拼接
// Mn/Mc/Pc 的 RangeTable 切片，拼出来的表无序导致 unicode.Is 二分查找漏判，
// 是 language/identifiers/part-unicode-* 整簇翻红的根因。
func isIdentifierStart(ch rune) bool {
	// ASCII 快速路径：JS 源码里绝大多数标识符字符。
	if ch < 0x80 {
		return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' || ch == '$'
	}
	if ch == 0x200C || ch == 0x200D {
		return false // ZWNJ/ZWJ 只允许作 IdentifierPart
	}
	return inUnicodeIDStart(ch)
}

// isIdentifierPart 判定 ID_Continue —— 它是 ID_Start 的超集 (规范 11.6.2:
// IdentifierPart :: UnicodeIDContinue | $ | ZWNJ | ZWJ)。
func isIdentifierPart(ch rune) bool {
	if ch < 0x80 {
		return (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '_' || ch == '$'
	}
	if ch == 0x200C || ch == 0x200D {
		return true
	}
	return inUnicodeIDContinue(ch)
}

func hexToRune(hex string) (rune, error) {
	var r rune
	for _, c := range hex {
		r <<= 4
		switch {
		case c >= '0' && c <= '9':
			r += c - '0'
		case c >= 'a' && c <= 'f':
			r += c - 'a' + 10
		case c >= 'A' && c <= 'F':
			r += c - 'A' + 10
		default:
			return 0, fmt.Errorf("invalid hex digit: %c", c)
		}
	}
	return r, nil
}

// Tokenize 一次性将整个输入转换为 Token 切片。
// 这是一个便利方法，用于测试和 CLI 工具。
func Tokenize(input string) []Token {
	l := New(input)
	var tokens []Token

	for {
		tok := l.NextToken()
		tokens = append(tokens, tok)
		if tok.Type == EOF {
			break
		}
	}

	return tokens
}

// Source 返回词法器的原始输入源码 ([[SourceText]] 切片的事实来源)。
func (l *Lexer) Source() string { return l.input }
