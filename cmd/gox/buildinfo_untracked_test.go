package main

// 未跟踪产物豁免的负向闸门 (T3-5 第二十八批)。
//
// 这条豁免只有一个正当理由: "跑一次基准"会在 bench-results/ 落下新 JSON,
// 那是测量痕迹而不是源码改动。所以它必须窄 —— 已跟踪文件的任何改动、以及
// 任何不在登记位置里的新文件, 都必须照旧算脏。两边都钉住, 否则下次有人把
// 目录放宽成 "." 也没东西会红。

import (
	"testing"
)

func TestFilterArtifactNoise(t *testing.T) {
	cases := []struct {
		name     string
		in       string
		wantKept int
		wantExc  int
	}{
		{
			name:     "跑批 JSON 被豁免",
			in:       "?? bench-results/coldstart-process-20261209-001122.json\n",
			wantKept: 0, wantExc: 1,
		},
		{
			name:     "已跟踪文件的修改绝不豁免",
			in:       " M gfx/x11/x11.go\n M bench-results/baseline.json\n",
			wantKept: 2, wantExc: 0,
		},
		{
			name:     "同目录非 JSON（原始档）不计入",
			in:       "?? bench-results/raw.bin\n",
			wantKept: 1, wantExc: 0,
		},
		{
			name:     "登记目录之外的新文件不算产物",
			in:       "?? gfx/x11/zz_debug.go\n?? docs/new.md\n",
			wantKept: 2, wantExc: 0,
		},
		{
			name:     "混合: 只豁免产物, 其余照旧",
			in:       " M gfx/x11/x11.go\n?? bench-results/a.json\n?? tools/scratch.go\n",
			wantKept: 2, wantExc: 1,
		},
		{
			name:     "空输出",
			in:       "\n",
			wantKept: 0, wantExc: 0,
		},
		{
			// core.quotepath 会把非 ASCII 路径写成 "..."
			name:     "带引号的中文路径也要识别",
			in:       "?? \"bench-results/coldstart-phase-ab-20261209-28批.json\"\n",
			wantKept: 0, wantExc: 1,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			kept, exc := filterArtifactNoise(c.in)
			if len(kept) != c.wantKept || len(exc) != c.wantExc {
				t.Fatalf("kept=%v exc=%v, want kept=%d exc=%d", kept, exc, c.wantKept, c.wantExc)
			}
			// 反向断言: 被豁免的条目一条都不许出现在 kept 里 (真脏照旧留在 kept)。
			for _, ln := range exc {
				for _, k := range kept {
					if k == ln {
						t.Fatalf("条目同时出现在 kept 与 exc: %q", ln)
					}
				}
			}
		})
	}
}
