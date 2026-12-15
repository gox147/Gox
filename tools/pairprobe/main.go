// pairprobe 是性能诊断工具 (T3-4 第三十七批): 编译一个 JS 文件, 扫描主程序
// 与常量池里全部函数体, 统计三件事:
//
//   - pairs(CONST+DUP): IsPairedConstLoad 命中的静态位点数
//     (第三十七批普查结论: 本仓编译器不产出该形态, 恒为 0, 保留作防漂哨兵)
//   - pairs(STORE+POP): IsPairedStorePop 命中的静态位点数 (第三十三批旋钮)
//   - pairs(INC_LOCAL): IsIncLocalShape 命中的静态位点数 (第三十七批旋钮)
//   - totalDUP: DUP 指令的静态位点数 (注意是位点数, 不是执行数 —— 热循环
//     里一次位点多轮执行, 执行数用 -tags opcost 构建统计)
//
// 用法: go run ./tools/pairprobe <file.js>
//
// 动手前先算收益上限的纪律 (§12.40.2): opcode 份额表给的是执行数, 本工具
// 给的是可合成的**位点数**; 两者结合才能把"理论上限"换算出来再立项。
package main

import (
	"fmt"
	"os"

	"github.com/14752222/Gox/bytecode"
	"github.com/14752222/Gox/compiler"
	"github.com/14752222/Gox/lexer"
	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/parser"
)

func scan(ins bytecode.Instructions, pairConst, totalDup, pairStore, pairInc *int) {
	for off := 0; off+bytecode.InstructionSize <= len(ins); off += bytecode.InstructionSize {
		if bytecode.Opcode(ins[off]) == bytecode.OP_DUP {
			*totalDup++
		}
	}
	for off := 0; off+2*bytecode.InstructionSize <= len(ins); off += bytecode.InstructionSize {
		if bytecode.IsPairedConstLoad(ins, off) {
			*pairConst++
		}
		if bytecode.IsPairedStorePop(ins, off) {
			*pairStore++
		}
		if bytecode.IsIncLocalShape(ins, off) {
			*pairInc++
		}
	}
}

func main() {
	src, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	l := lexer.New(string(src))
	p := parser.New(l)
	prog := p.ParseProgram()
	if p.Errors().HasErrors() {
		fmt.Fprintln(os.Stderr, "parse errors:", p.Errors().String())
		os.Exit(1)
	}
	c := compiler.New()
	if err := c.Compile(prog); err != nil {
		fmt.Println("compile err:", err)
		os.Exit(1)
	}
	var pairConst, totalDup, pairStore, pairInc int
	scan(c.Bytes(), &pairConst, &totalDup, &pairStore, &pairInc)
	cs := c.Constants()
	for i := 0; i < cs.Len(); i++ {
		if fn, ok := cs.Get(uint16(i)).(*object.CompiledFunction); ok {
			scan(fn.Instructions, &pairConst, &totalDup, &pairStore, &pairInc)
		}
	}
	fmt.Printf("pairs(CONST+DUP)=%d totalDUP=%d pairs(STORE+POP)=%d pairs(INC_LOCAL)=%d\n",
		pairConst, totalDup, pairStore, pairInc)
}
