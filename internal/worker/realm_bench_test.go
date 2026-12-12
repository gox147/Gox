package worker

// realm_bench_test.go —— T2-0a 补落库二：16-Worker 并发建域基准。
//
// 口径（docs/performance.md §12.43.2 恢复复测）：N 个 Worker 同时 PostMessage
// 启动，墙钟从投递到全部完成首次 postMessage 往返。建域段（SetupGlobalsRealm）
// 已移出 execMu，多个 Worker 的建域彼此并发重叠。
//
// 运行：
//	go test ./internal/worker/ -run xxx -bench BenchmarkWorkerConcurrentSetup -benchtime 12x

import (
	"sync"
	"testing"
	"time"

	"github.com/14752222/Gox/object"
)

// BenchmarkWorkerConcurrentSetup 16-Worker 并发建域 + 各一次消息往返的墙钟。
func BenchmarkWorkerConcurrentSetup(b *testing.B) {
	const nWorkers = 16
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		workers := make([]*Worker, nWorkers)
		rounds := make([]chan Message, nWorkers)
		var wg sync.WaitGroup
		for k := 0; k < nWorkers; k++ {
			w := New("onmessage = function (e) { postMessage(e); };")
			workers[k] = w
			rounds[k] = make(chan Message, 1)
		}
		b.StartTimer()
		start := time.Now()
		for k := 0; k < nWorkers; k++ {
			wg.Add(1)
			go func(k int) {
				defer wg.Done()
				workers[k].Start()
				if err := workers[k].PostMessage(object.NewNumber(float64(k))); err != nil {
					b.Error(err)
				}
			}(k)
		}
		// 每个 Worker 一个泵 goroutine：把 worker 产出投到对应 round 通道。
		var pumpWG sync.WaitGroup
		for k := 0; k < nWorkers; k++ {
			pumpWG.Add(1)
			go func(k int) {
				defer pumpWG.Done()
				for range workers[k].messages {
					rounds[k] <- Message{}
				}
			}(k)
		}
		for k := 0; k < nWorkers; k++ {
			<-rounds[k]
		}
		elapsed := time.Since(start)
		b.StopTimer()
		_ = elapsed // 详细耗时记录在跑批产物（scripts/bench 侧落 JSON）
		for k := 0; k < nWorkers; k++ {
			workers[k].Terminate()
		}
		wg.Wait()
	}
}
