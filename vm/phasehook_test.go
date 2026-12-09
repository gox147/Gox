package vm

import (
	"os"
	"path/filepath"
	"testing"
)

// 阶段钩子是启动期探针 (T3-5 第三十批), 因此它的闸门只管三件事:
//  1. 边界点的**名字与顺序**不能悄悄变 —— 对外文档 (docs/performance.md §12.34)
//     引用的就是这几个名字, 改名不加说明等于把台账变成废纸。
//  2. 卸载钩子 (nil) 后不得 panic、不得留下副作用。
//  3. 编译失败时 exec_done 不能出现 —— 否则台账上"执行"段会把编译错误算进去。

func TestPhaseHookOrderOnEntryEval(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "entry.js")
	if err := os.WriteFile(path, []byte("let a = 1; a + 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var got []string
	SetPhaseHook(func(name string) { got = append(got, name) })
	t.Cleanup(func() { SetPhaseHook(nil) })

	if _, err := EvalFileVM(path); err != nil {
		t.Fatalf("EvalFileVM: %v", err)
	}

	want := []string{"script.read_done", "script.compile_done", "stdlib.globals_done", "vm.ready", "script.exec_done"}
	if len(got) != len(want) {
		t.Fatalf("marks = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("mark[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}
}

func TestPhaseHookSilentWhenUnset(t *testing.T) {
	SetPhaseHook(nil)
	// 没有钩子时 phaseMark 退化成一次 nil 判断 —— 这里只证明它不 panic 且
	// 求值路径照常走完。
	if _, err := EvalVM("1 + 1;"); err != nil {
		t.Fatalf("EvalVM: %v", err)
	}
}

func TestPhaseHookSkipsExecOnCompileError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.js")
	if err := os.WriteFile(path, []byte("let = ;\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var got []string
	SetPhaseHook(func(name string) { got = append(got, name) })
	t.Cleanup(func() { SetPhaseHook(nil) })

	if _, err := EvalFileVM(path); err == nil {
		t.Fatal("expected compile error")
	}
	for _, name := range got {
		if name == "script.exec_done" || name == "vm.ready" {
			t.Fatalf("compile error must not reach %q (got %v)", name, got)
		}
	}
	if len(got) != 1 || got[0] != "script.read_done" {
		t.Fatalf("marks = %v, want [script.read_done]", got)
	}
}
