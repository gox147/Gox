package object

// ===== 闸门: 小整数装箱缓存（T3-4 第三十二批，2026-12-10） =====
//
// 背景（docs/performance.md §12.36）：`for (let i = 0; i < n; i++)` 的 INC
// 每迭代都要把 double 装箱成 *Number，而小整数缓存只覆盖 [-1, 256] ——
// 实测空循环 48B/迭代、含全局写的循环 56B/迭代，全部来自 256 之后每次
// `&Number{Value: v}` 的一次堆分配。
//
// 本文件守两件事：
//  1. 命中范围：[-1, 65535] 的整数都返回**同一个**缓存对象（零分配）；
//  2. 不污染：-0 与 NaN 必须绕过缓存（-0 一旦命中缓存会被归一化成 +0，
//     导致 Object.is(-0, 0) / defineProperty 的 ±0 SameValue 全线失效）。
//
// 内存代价：65537 个 Number（每个 8 字节值 + 8 字节类型头），约 1MB；
// 这些对象常驻，但在 [-1, 65535] 区间内的装箱分配从此归零。

import (
	"math"
	"testing"
)

func TestSmallIntCacheRange(t *testing.T) {
	tests := []struct {
		name  string
		v     float64
		cache bool
	}{
		{"负一命中", -1, true},
		{"零命中", 0, true},
		{"256 命中（旧上界）", 256, true},
		{"257 命中（新上界内）", 257, true},
		{"65535 命中（新上界）", 65535, true},
		{"65536 不命中", 65536, false},
		{"-0 不命中", math.Copysign(0, -1), false},
		{"NaN 不命中", math.NaN(), false},
		{"1.5 不命中", 1.5, false},
		{"负二不命中", -2, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := NewNumber(tc.v)
			b := NewNumber(tc.v)
			if gotCache := a == b; gotCache != tc.cache {
				t.Fatalf("NewNumber(%v) 两次调用同一对象=%v, 期望 %v", tc.v, gotCache, tc.cache)
			}
			// 值必须逐位一致：缓存命中不得改变数值本身。
			if a.Value != tc.v && !(math.IsNaN(tc.v) && math.IsNaN(a.Value)) {
				t.Fatalf("NewNumber(%v).Value = %v", tc.v, a.Value)
			}
		})
	}
}

func TestSmallIntCacheKeepsNegativeZero(t *testing.T) {
	n := NewNumber(math.Copysign(0, -1))
	if !math.Signbit(n.Value) {
		t.Fatalf("-0 被归一化成 +0：±0 语义会全线失效")
	}
}
