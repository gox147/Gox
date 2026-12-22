package object

import "testing"

// ===== RegExp 静态语义早错判据 (持续攻坚 round63) =====
//
// 钉住 flags 判重、重复捕获组名 (含互斥分支例外)、修饰符组缺冒号三项判据,
// 防止 parse 期校验与运行时 RegExp 构造器出现分歧。

func TestRegExpStaticEarlyErrors(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		flags   string
		wantErr bool
	}{
		{"普通", "abc", "gi", false},
		{"合法标志齐备", "a", "dgimsy", false},
		{"合法标志含 v", "a", "dgimsyv", false},
		{"u 与 v 互斥", "a", "uv", true},
		{"重复 g", "a", "gg", true},
		{"重复 i", "a", "gig", true},
		{"非法字符重复沿用兼容行为", "a", "error", false},
		{"重复组名", "(?<a>a)(?<a>a)", "", true},
		{"非相邻重复组名", "(?<a>a)(?<b>b)(?<a>a)", "u", true},
		{"嵌套重复组名", "(?<a>(?<a>b))", "", true},
		{"互斥分支重复组名合法", "(?<a>x)|(?<a>y)", "", false},
		{"lookbehind 不误判组名", "(?<=a)(?<=b)", "", false},
		{"字符类内括号不误判", "[()]", "", false},
		{"修饰符缺冒号", "(?ms-i)", "", true},
		{"修饰符缺冒号 2", "(?-s)", "", true},
		{"合法修饰符组", "(?ms-i:a)", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewRegExp(tc.pattern, tc.flags)
			if (err != nil) != tc.wantErr {
				t.Errorf("NewRegExp(%q,%q): wantErr=%v, got err=%v", tc.pattern, tc.flags, tc.wantErr, err)
			}
		})
	}
}
