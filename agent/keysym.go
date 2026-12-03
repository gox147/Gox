package agent

import (
	"fmt"
	"strconv"
	"strings"
)

// keysymFor 把 JS 侧的键名映射到 X11 keysym。
//
// X11 的 keysym 对 ASCII 字符直接等于字符码 (a=0x61, C=0x43),
// 特殊键用 0xff00 段。这里刻意不引入 Xlib 的 XStringToKeysym ——
// 保持纯 Go / 零 cgo, 且映射表本身就是一份可审计的契约。
func keysymFor(key string) (uint32, error) {
	k := strings.ToLower(strings.TrimSpace(key))
	if sym, ok := namedKeysyms[k]; ok {
		return sym, nil
	}
	// F1-F12
	if strings.HasPrefix(k, "f") {
		if n, err := strconv.Atoi(strings.TrimPrefix(k, "f")); err == nil && n >= 1 && n <= 12 {
			return 0xffbe + uint32(n-1), nil
		}
	}
	// 单字符 ASCII (含标点)
	if len(k) == 1 {
		b := k[0]
		if b >= 0x20 && b <= 0x7e {
			return uint32(b), nil
		}
	}
	return 0, fmt.Errorf("未知键名 %q", key)
}

var namedKeysyms = map[string]uint32{
	"space":      0x0020,
	"backspace":  0xff08,
	"tab":        0xff09,
	"enter":      0xff0d,
	"return":     0xff0d,
	"shift":      0xffe1,
	"ctrl":       0xffe3,
	"control":    0xffe3,
	"alt":        0xffe9,
	"super":      0xffeb,
	"meta":       0xffeb,
	"esc":        0xff1b,
	"escape":     0xff1b,
	"insert":     0xff63,
	"delete":     0xffff,
	"home":       0xff50,
	"end":        0xff57,
	"pageup":     0xff55,
	"pagedown":   0xff56,
	"up":         0xff52,
	"down":       0xff54,
	"left":       0xff51,
	"right":      0xff53,
	"capslock":   0xffe5,
	"numlock":    0xff7f,
	"scrolllock": 0xff14,
}
