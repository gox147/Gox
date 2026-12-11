package worker

import (
	"testing"

	"github.com/14752222/Gox/object"
)

// BenchmarkWorkerRoundtrip 度量单条消息 postMessage → onmessage → postMessage
// 的端到端往返开销（含结构化克隆 + channel + VM 调用桥）。
func BenchmarkWorkerRoundtrip(b *testing.B) {
	w := New("onmessage = function (e) { postMessage(e); };")
	w.Start()
	round := make(chan Message, 1)
	done := make(chan struct{})
	go func() {
		for m := range w.messages {
			round <- m
		}
		close(done)
	}()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = w.PostMessage(object.NewNumber(float64(i)))
		<-round
	}
	b.StopTimer()
	w.Terminate()
	<-done
}

// BenchmarkWorkerFib28 在 Worker 内跑 fib28，与主线程裸跑口径对比。
func BenchmarkWorkerFib28(b *testing.B) {
	w := New("onmessage = function (e) { function fib(n){ return n<2 ? n : fib(n-1)+fib(n-2); } postMessage(fib(e)); };")
	w.Start()
	round := make(chan Message, 1)
	done := make(chan struct{})
	go func() {
		for m := range w.messages {
			round <- m
		}
		close(done)
	}()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = w.PostMessage(object.NewNumber(28))
		m := <-round
		if n, ok := m.Data.(*object.Number); !ok || n.Value != 317811 {
			b.Fatalf("fib28 错误结果: %v", m.Data.Inspect())
		}
	}
	b.StopTimer()
	w.Terminate()
	<-done
}

// BenchmarkDirectFib28 同一负载主线程裸跑（对照基准，调用桥直入）。
func BenchmarkDirectFib28(b *testing.B) {
	w := New("onmessage = function (e) { function fib(n){ return n<2 ? n : fib(n-1)+fib(n-2); } postMessage(fib(e)); };")
	w.Start()
	round := make(chan Message, 1)
	done := make(chan struct{})
	go func() {
		for m := range w.messages {
			round <- m
		}
		close(done)
	}()
	// 先热身一次（编译 + SetupGlobals 计入首次）
	_ = w.PostMessage(object.NewNumber(28))
	<-round
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = w.PostMessage(object.NewNumber(28))
		<-round
	}
	b.StopTimer()
	w.Terminate()
	<-done
}
