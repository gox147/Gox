package parser

import "testing"

// ===== 正则字面量静态语义早错 (持续攻坚 round63) =====
//
// 规范 12.2.5.1 要求正则字面量的 Pattern/Flags 早错在解析期报 SyntaxError;
// 漏到运行期会让 test262 negative:phase:parse 用例先执行 $DONOTEVALUATE()
// 而被判失败。重点钉住两类反例: 互斥 alternation 分支的重复组名 (ES2025 合法)
// 与含 '\' 的合法正则转义不应误报。

func TestRegexpLiteralEarlyErrors(t *testing.T) {
	cases := []struct {
		name    string
		src     string
		wantErr bool
	}{
		{"普通正则", `/abc/gi;`, false},
		{"字符类内连字符", `/[a-z]+/u;`, false},
		{"转义反斜杠", `/a\\/;`, false},
		{"重复标志 gig", `/./gig;`, true},
		{"重复标志 ii", `/a/ii;`, true},
		{"重复捕获组名", `/(?<a>a)(?<a>a)/;`, true},
		{"跨分支重复捕获组名", `/(?<a>a)(?<b>b)(?<a>a)/u;`, true},
		{"嵌套重复捕获组名", `/(?<a>(?<a>b))/;`, true},
		{"互斥分支重复组名合法", `/(?<a>x)|(?<a>y)/;`, false},
		{"修饰符组缺冒号", `/(?ms-i)/;`, true},
		{"修饰符组缺冒号 2", `/(?-s)/;`, true},
		{"合法内联修饰符", `/(?ms-i:a)/;`, false},
		{"pattern 内裸 LF", "/a\nb/;", true},
		{"pattern 内裸 CR", "/a\rb/;", true},
		{"反斜杠后 LF", "/a\\\nb/;", true},
		{"pattern 内 LS", "/a\u2028b/;", true},
		{"pattern 内 PS", "/a\u2029b/;", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := parseSrc(t, tc.src)
			if ok == tc.wantErr {
				t.Errorf("wantErr=%v 但 ok=%v\nsrc: %q", tc.wantErr, ok, tc.src)
			}
		})
	}
}
