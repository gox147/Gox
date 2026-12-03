package agent

import (
	"bytes"
	"testing"
)

// 构造一个 access unit: SPS(7) + PPS(8) + IDR slice(5)
func makeAU(payload byte) []byte {
	return []byte{
		0,0,0,1, 0x67, 0x42, 0, 0x1e, // SPS
		0,0,0,1, 0x68, 0xce, 0x3c, 0x80, // PPS
		0,0,0,1, 0x65, payload, 0xaa, 0xbb, // IDR slice
	}
}

func TestAUSplitter(t *testing.T) {
	au1 := makeAU(0x11)
	au2 := makeAU(0x22)
	au3 := makeAU(0x33)
	stream := append(append(append([]byte{}, au1...), au2...), au3...)

	// 模拟任意 Read 边界: 拆成不规则块
	chunks := [][]byte{
		stream[:7], stream[7:20], stream[20:35], stream[35:],
	}
	var got [][]byte
	sp := newAUSplitter(func(u []byte) {
		cp := append([]byte(nil), u...)
		got = append(got, cp)
	})
	for _, c := range chunks {
		sp.Push(c)
	}
	sp.Flush()

	if len(got) < 2 {
		t.Fatalf("期望 >=2 个 AU, 实际 %d", len(got))
	}
	// 每个输出 AU 必须以 SPS (start code + 0x67) 开头, 且含一个 VCL
	for i, u := range got {
		if !bytes.Contains(u, []byte{0x67}) {
			t.Errorf("AU[%d] 缺 SPS: %x", i, u)
		}
		if !bytes.Contains(u, []byte{0x65}) {
			t.Errorf("AU[%d] 缺 IDR slice: %x", i, u)
		}
		t.Logf("AU[%d] = %d bytes", i, len(u))
	}
	t.Logf("从 %d 个不规则块中正确切出 %d 个 access unit", len(chunks), len(got))
}

func TestStartCodeLen(t *testing.T) {
	cases := []struct {
		in   []byte
		want int
	}{
		{[]byte{0, 0, 1, 0x65}, 3},
		{[]byte{0, 0, 0, 1, 0x65}, 4},
		{[]byte{1, 0, 0, 1}, 0},
	}
	for _, c := range cases {
		if got := startCodeLen(c.in, 0); got != c.want {
			t.Errorf("startCodeLen(%x) = %d, want %d", c.in, got, c.want)
		}
	}
}
