package agent

import (
	"testing"

	"github.com/14752222/Gox/object"
)

func TestKeysymFor(t *testing.T) {
	cases := map[string]uint32{
		"a": 0x61, "A": 0x61, "0": 0x30, "space": 0x20,
		"ctrl": 0xffe3, "control": 0xffe3, "enter": 0xff0d,
		"esc": 0xff1b, "f1": 0xffbe, "f12": 0xffc9,
		"left": 0xff51, "up": 0xff52,
	}
	for key, want := range cases {
		got, err := keysymFor(key)
		if err != nil {
			t.Errorf("keysymFor(%q) 报错: %v", key, err)
			continue
		}
		if got != want {
			t.Errorf("keysymFor(%q) = 0x%x, 期望 0x%x", key, got, want)
		}
	}
	if _, err := keysymFor("no-such-key"); err == nil {
		t.Error("keysymFor(未知键) 应当报错")
	}
}

func TestSplitKeyCombo(t *testing.T) {
	got := splitKeyCombo("Ctrl+Shift+A")
	want := []string{"ctrl", "shift", "a"}
	if len(got) != len(want) {
		t.Fatalf("splitKeyCombo 长度 = %d, 期望 %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("splitKeyCombo[%d] = %q, 期望 %q", i, got[i], want[i])
		}
	}
	if got := splitKeyCombo(""); got != nil {
		t.Errorf("splitKeyCombo(空) = %v, 期望 nil", got)
	}
}

func TestParseCaptureOptions(t *testing.T) {
	o := object.NewObject()
	o.SetProperty("format", object.NewString("PNG"))
	o.SetProperty("quality", object.NewNumber(60))
	o.SetProperty("maxWidth", object.NewNumber(640))
	o.SetProperty("maxHeight", object.NewNumber(0)) // 0 应被忽略
	opts := parseCaptureOptions([]object.Value{o})
	if opts.Format != "png" {
		t.Errorf("format = %q, 期望 png", opts.Format)
	}
	if opts.Quality != 60 {
		t.Errorf("quality = %d, 期望 60", opts.Quality)
	}
	if opts.MaxWidth != 640 {
		t.Errorf("maxWidth = %d, 期望 640", opts.MaxWidth)
	}
	if opts.MaxHeight != 0 {
		t.Errorf("maxHeight = %d, 期望 0", opts.MaxHeight)
	}

	// 缺省值
	def := parseCaptureOptions(nil)
	if def.Format != "jpeg" || def.Quality != 75 || def.MaxWidth != 0 {
		t.Errorf("缺省选项错误: %+v", def)
	}
}

func TestModuleRegistered(t *testing.T) {
	exports, ok := object.LookupBuiltinModule("gx/agent")
	if !ok {
		t.Fatal("gx/agent 未注册")
	}
	for _, name := range []string{
		"capabilities", "canIUse", "screenSize", "captureScreen",
		"captureScreenSync", "mouseMove", "mouseMoveRel", "flushInput",
		"mouseClick", "keyPress", "typeText",
	} {
		if _, found := exports[name]; !found {
			t.Errorf("gx/agent 缺少导出 %q", name)
		}
	}
}
