package worker

import (
	"sync"
	"testing"
	"time"

	"github.com/14752222/Gox/object"
)

// mustEval 编译 JS 源码并执行（原型测试用简化路径，直接 vm.Eval）。

// startMessageWorker 起一个把收到的消息回发回去的 Worker，返回收集通道。
func startMessageWorker(t *testing.T, src string, onErr func(ErrorInfo)) (*Worker, chan object.Value) {
	t.Helper()
	w := New(src)
	collected := make(chan object.Value, 32)
	w.OnMessage = func(m Message) { collected <- m.Data }
	if onErr != nil {
		w.OnError = onErr
	} else {
		w.OnError = func(e ErrorInfo) { t.Errorf("意外错误: %s: %s", e.Name, e.Message) }
	}
	w.Start()
	t.Cleanup(w.Terminate)
	go w.Pump()
	return w, collected
}

func TestWorkerRoundtrip(t *testing.T) {
	// 主脚本仅声明 onmessage；消息驱动回发。
	w, got := startMessageWorker(t, `
		onmessage = function (e) {
			postMessage({echo: e, doubled: e.x * 2});
		};
	`, nil)
	if err := w.PostMessage(mustObject(t, "")); err != nil {
		t.Fatalf("postMessage: %v", err)
	}
	select {
	case v := <-got:
		r, ok := v.(*object.Object)
		if !ok {
			t.Fatalf("期望对象，得到 %s", v.Type())
		}
		d, _ := r.GetProperty("doubled")
		if n, ok := d.(*object.Number); !ok || n.Value != 42 {
			t.Fatalf("doubled 期望 42，得到 %v", d.Inspect())
		}
		echo, _ := r.GetProperty("echo")
		eo, ok := echo.(*object.Object)
		if !ok {
			t.Fatalf("echo 期望对象，得到 %s", echo.Type())
		}
		x, _ := eo.GetProperty("x")
		if n, ok := x.(*object.Number); !ok || n.Value != 21 {
			t.Fatalf("echo.x 期望 21，得到 %v", x.Inspect())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("超时：未收到 onmessage 回发")
	}
}

func TestWorkerErrorPropagation(t *testing.T) {
	errs := make(chan ErrorInfo, 4)
	w, _ := startMessageWorker(t, `
		onmessage = function (e) {
			throw new TypeError("boom:" + e);
		};
	`, func(e ErrorInfo) { errs <- e })
	if err := w.PostMessage(object.NewString("kaboom")); err != nil {
		t.Fatalf("postMessage: %v", err)
	}
	select {
	case e := <-errs:
		if e.Name != "Error" || len(e.Message) == 0 {
			t.Fatalf("错误形态不符: %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("超时：错误未传播")
	}
	// 未捕获错误后 Worker 终止（与浏览器默认一致），后续投递应失败。
	time.Sleep(50 * time.Millisecond)
	if err := w.PostMessage(object.NewString("again")); err == nil {
		t.Fatal("死亡后 postMessage 应失败")
	}
}

func TestWorkerTerminate(t *testing.T) {
	w, got := startMessageWorker(t, `
		onmessage = function (e) { postMessage(e); };
	`, nil)
	w.Terminate()
	select {
	case <-time.After(100 * time.Millisecond):
	case v := <-got:
		t.Fatalf("Terminate 后不应收到消息: %v", v)
	}
	done := make(chan struct{})
	go func() { w.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("goroutine 未退出（泄漏）")
	}
}

func TestConcurrentWorkers(t *testing.T) {
	// 16 个 Worker 并发跑，各自回发自身序号；验证互不串扰（execMu 序列化执行段）。
	const n = 16
	seen := make(map[int]bool)
	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			w := New("onmessage = function (e) { postMessage(e); };")
			defer w.Terminate()
			var once sync.Once
			got := make(chan object.Value, 1)
			w.OnMessage = func(m Message) { once.Do(func() { got <- m.Data }) }
			go w.Pump()
			w.Start()
			_ = w.PostMessage(object.NewNumber(float64(i)))
			select {
			case v := <-got:
				num, ok := v.(*object.Number)
				if !ok || int(num.Value) != i {
					mu.Lock()
					seen[-1] = true
					mu.Unlock()
					t.Errorf("worker %d 收到 %v", i, v.Inspect())
				} else {
					mu.Lock()
					seen[i] = true
					mu.Unlock()
				}
			case <-time.After(5 * time.Second):
				t.Errorf("worker %d 超时", i)
			}
		}(i)
	}
	wg.Wait()
	if len(seen) != n {
		t.Fatalf("完成数 %d != %d", len(seen), n)
	}
}

func TestCloneValueDomain(t *testing.T) {
	tests := []struct {
		name string
		in   object.Value
		ok   bool
	}{
		{"number", object.NewNumber(3.5), true},
		{"string", object.NewString("hi"), true},
		{"boolean", object.NewBoolean(true), true},
		{"null", object.NullSingleton, true},
		{"undefined", object.UndefinedSingleton, true},
		{"function", object.NewBuiltin("f", func(...object.Value) object.Value { return nil }), false},
		{"error", object.NewError("x"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := Clone(tt.in)
			if tt.ok {
				if out.Type() != tt.in.Type() {
					t.Fatalf("克隆类型不符: %s -> %s", tt.in.Type(), out.Type())
				}
			} else {
				if e, isErr := out.(*object.Error); !isErr || e.Name != "TypeError" {
					t.Fatalf("期望 TypeError，得到 %s: %s", out.Type(), out.Inspect())
				}
			}
		})
	}
}

func mustObject(t *testing.T, src string) object.Value {
	t.Helper()
	o := object.NewObject()
	o.SetProperty("x", object.NewNumber(21))
	return o
}
