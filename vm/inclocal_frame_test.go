package vm

// ===== 闸门: INC_LOCAL 形态判定缓存不许跨帧复用投毒 (T3-4 第三十七批) =====
//
// incLocalVerdictAt 的缓存键是 PC, 而帧会被池化复用 (T2-4): 同一帧结构体
// 先后装进两个不同函数的字节码时, PC 相同、Instructions 不同 —— 旧函数的
// 判定对新函数是投毒。recycle 清零清单必须包含 incShape; 本闸门钉住这条。

import (
	"testing"

	"github.com/14752222/Gox/bytecode"
	"github.com/14752222/Gox/compiler"
	"github.com/14752222/Gox/lexer"
	"github.com/14752222/Gox/parser"
)

// compileFuncs 编译一段含两个函数的脚本, 返回常量池与两个函数的字节码。
func compileFuncs(t *testing.T, src string) (*bytecode.ConstantPool, bytecode.Instructions, bytecode.Instructions) {
	t.Helper()
	l := lexer.New(src)
	p := parser.New(l)
	prog := p.ParseProgram()
	if p.Errors().HasErrors() {
		t.Fatalf("parse errors: %s", p.Errors().String())
	}
	c := compiler.New()
	if err := c.Compile(prog); err != nil {
		t.Fatalf("compile: %v", err)
	}
	cs := c.Constants()
	var fn0, fn1 *bytecode.FunctionMetadata
	for i := 0; i < cs.Len(); i++ {
		if fn, ok := cs.Get(uint16(i)).(*bytecode.FunctionMetadata); ok {
			if fn0 == nil {
				fn0 = fn
			} else {
				fn1 = fn
			}
		}
	}
	if fn0 == nil || fn1 == nil {
		t.Fatalf("语料需要恰好两个函数, 实际 fn0=%v fn1=%v", fn0 != nil, fn1 != nil)
	}
	return cs, fn0.Instructions, fn1.Instructions
}

func TestFramePoolIncShapeCacheNotPoisonedAcrossReuse(t *testing.T) {
	// fn0: i-- 形态在某个 PC; fn1: i++ 形态落在相近的 PC。
	// 若缓存跨复用投毒, 第二个函数会把 INC 判成 DEC (或反之)。
	cs, ins0, ins1 := compileFuncs(t, `
function a() { let i = 5; while (i > 0) { i--; } return i; }
function b() { let j = 0; for (let k = 0; k < 3; k++) { j++; } return j; }
a(); b();
`)
	vm := NewWithGlobals(nil, cs, 0, nil)

	f := vm.acquireFrame(ins0, cs, 4)
	// 在 fn0 里找到一个五连位点并缓存其判定
	found := false
	for off := 0; off+5*bytecode.InstructionSize <= len(ins0); off += bytecode.InstructionSize {
		if bytecode.IsIncLocalShape(ins0, off) {
			v := f.incLocalVerdictAt(off)
			if !v.shaped {
				t.Fatalf("IsIncLocalShape 命中的位点, 缓存判定却 shaped=false (off=%d)", off)
			}
			if v.delta != -1 {
				t.Fatalf("fn0 是 i-- (delta 应为 -1), 缓存给出 %+v", v.delta)
			}
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("fn0 语料没有 i-- 五连位点, 闸门空转")
	}
	vm.frameFree = append(vm.frameFree, f) // 模拟 recycle 入池前的手动复用路径

	// 直接走 recycle → acquireFrame 的完整复用链
	f2 := vm.acquireFrame(ins1, cs, 4)
	for off := 0; off+5*bytecode.InstructionSize <= len(ins1); off += bytecode.InstructionSize {
		if bytecode.IsIncLocalShape(ins1, off) {
			v := f2.incLocalVerdictAt(off)
			if !v.shaped {
				t.Fatalf("fn1 命中位点的缓存判定 shaped=false (off=%d) —— 缓存被上一帧投毒", off)
			}
			if v.delta != 1 {
				t.Fatalf("fn1 是 i++ (delta 应为 +1), 缓存给出 %+v —— 跨帧复用投毒 (recycle 忘清 incShape)", v.delta)
			}
			// 找到了位点即可返回; 没找到说明 fn1 语料没命中 (不该发生)
			vm.frameFree = append(vm.frameFree, f2)
			return
		}
	}
	t.Fatalf("fn1 语料没有 i++ 五连位点, 闸门空转")
}
