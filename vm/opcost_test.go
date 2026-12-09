package vm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/14752222/Gox/bytecode"
)

func TestOpcodeProfileSnapshot(t *testing.T) {
	tests := []struct {
		name    string
		tick    []bytecode.Opcode
		wantTop string
		wantTot uint64
	}{
		{
			name:    "空样本",
			tick:    nil,
			wantTop: "",
			wantTot: 0,
		},
		{
			name:    "单条指令",
			tick:    []bytecode.Opcode{bytecode.OP_ADD},
			wantTop: "ADD",
			wantTot: 1,
		},
		{
			name:    "多指令按次数降序",
			tick:    []bytecode.Opcode{bytecode.OP_LOAD, bytecode.OP_ADD, bytecode.OP_LOAD, bytecode.OP_LOAD},
			wantTop: "LOAD",
			wantTot: 4,
		},
		{
			name:    "未知 opcode 也要出现在表里",
			tick:    []bytecode.Opcode{bytecode.OP_ADD, bytecode.Opcode(0xFE)},
			wantTop: "ADD",
			wantTot: 2,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ResetOpcodeProfile()
			for _, op := range tc.tick {
				opcodeTick(op)
			}
			p := SnapshotOpcodeProfile()
			if p.Total != tc.wantTot {
				t.Fatalf("total = %d, want %d", p.Total, tc.wantTot)
			}
			if tc.wantTop == "" {
				if len(p.Samples) != 0 {
					t.Fatalf("expected empty samples, got %d", len(p.Samples))
				}
				return
			}
			if len(p.Samples) == 0 || p.Samples[0].Name != tc.wantTop {
				t.Fatalf("top = %+v, want %s", p.Samples, tc.wantTop)
			}
			var sum uint64
			for _, s := range p.Samples {
				sum += s.Count
			}
			if sum != p.Total {
				t.Fatalf("份额分母不符: sum=%d total=%d", sum, p.Total)
			}
		})
	}
}

func TestDumpOpcodeProfile(t *testing.T) {
	ResetOpcodeProfile()
	opcodeTick(bytecode.OP_CALL)
	opcodeTick(bytecode.OP_CALL)

	path := filepath.Join(t.TempDir(), "ops.txt")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := DumpOpcodeProfile(f, 5); err != nil {
		t.Fatalf("dump: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	got := string(body)
	if !strings.Contains(got, "gox-opcost total=2") {
		t.Fatalf("缺表头总数: %q", got)
	}
	if !strings.Contains(got, "CALL") {
		t.Fatalf("缺 CALL 行: %q", got)
	}
}

func TestOpcodeProfileSwitch(t *testing.T) {
	if OpcodeProfileEnabled() {
		t.Fatal("默认必须是关闭的 —— 热路径只该付一次 atomic 读")
	}
	EnableOpcodeProfile()
	if !OpcodeProfileEnabled() {
		t.Fatal("EnableOpcodeProfile 之后应打开")
	}
	// 复位, 免得污染同包其它用例
	opProfileOn.Store(false)
	ResetOpcodeProfile()
}
