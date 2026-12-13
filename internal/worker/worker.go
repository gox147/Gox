// Package worker 是 Gox Worker 并发能力（任务 rdx7WK）的口径设计与原型。
//
// 口径（2026-12-12 夜间批原型，待用户拍板后才进正式实现）：
//   - 形态：goroutine + 每个 Worker 一个独立 VM 实例 + channel 消息泵。
//     选这个形态的理由：Go 天然映射（goroutine≈线程、channel≈消息队列），
//     VM 实例间零共享内存，与浏览器 Worker「无共享、靠消息」的语义一致；
//     也最贴合 Gox「小而完整、单文件分发」的定位 —— 不需要 SharedArrayBuffer
//     / Atomics / 全量结构化克隆。
//   - 消息值域（结构化克隆子集 v0）：null / undefined / boolean / number /
//     string / Array / 普通对象（*Object，克隆后原型置 null）。函数、Error、
//     Map、Set、Symbol、Promise 等引用类型本版直接报 TypeError —— 明确拒绝
//     优于静默丢失语义。
//   - 错误传播：Worker 内未捕获错误（解析 / 编译 / 运行 / onmessage 抛出）
//     以 {name, message} 形态投递到主线程 onerror，随后 Worker 终止
//     （与浏览器「未捕获错误后不再响应消息」的默认行为一致）。
//   - 生命周期：Terminate() 关闭消息泵；泵退出即 goroutine 退出，可 Wait。
//
// 已知边界（正式实现的前置项，写在设计文档 §4）：
//   - vm 包的回调桥（runtimeState.currentVM，vm/callback.go）是包级全局。
//     多个 Worker 的 VM 并发执行时，stdlib→JS 回调（sort 比较器、数组方法
//     回调等）可能解析到错误的 VM。原型用包级 execMu 序列化 JS 执行段，
//     保证正确性；真正的并行执行需要把 runtimeState 实例化到 VM 上，
//     这是 vm 包的加法式改动，须与 T3-4 按 rFXXbq 冲突规则排队。
//   - 本包零改动 vm/compiler 热路径，不与 T3-4 抢同一批代码。
package worker

import (
	"fmt"
	"sync"

	"github.com/14752222/Gox/compiler"
	"github.com/14752222/Gox/lexer"
	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/parser"
	"github.com/14752222/Gox/runtime"
	"github.com/14752222/Gox/stdlib"
	"github.com/14752222/Gox/vm"
)

// execMu 序列化所有 Worker 的 JS 执行段。见包注释「已知边界」：
// 在回调桥实例化之前，这是保证多 Worker 并发正确的最低成本闸。
// 消息投递、克隆、channel 操作不持锁，只有进 VM 跑字节码才拿锁。
var execMu sync.Mutex

// Message 是跨 Worker 边界投递的消息（已完成结构化克隆）。
type Message struct {
	Data object.Value
}

// ErrorInfo 是 Worker 内未捕获错误的传播形态。
type ErrorInfo struct {
	Name    string
	Message string
}

// Worker 是一个独立 VM 实例 + 消息泵。零值不可用，经 New 构造。
type Worker struct {
	src string

	inbound    chan Message
	messages   chan Message
	outErrors  chan ErrorInfo
	terminated chan struct{}
	done       chan struct{}
	startOnce  sync.Once
	closeOnce  sync.Once

	// failed 标记 Worker 已因未捕获错误死亡；PostMessage 据此拒绝后续投递。
	// guarded by statusMu。
	statusMu sync.Mutex
	failed   bool

	OnMessage func(Message) // 主线程侧回调，经 Pump 派发
	OnError   func(ErrorInfo)
}

// New 创建一个 Worker（尚未启动，首次 PostMessage 或 Start 时拉起）。
func New(source string) *Worker {
	return &Worker{
		src:        source,
		inbound:    make(chan Message, 16),
		messages:   make(chan Message, 16),
		outErrors:  make(chan ErrorInfo, 1),
		terminated: make(chan struct{}),
		done:       make(chan struct{}),
	}
}

// Start 显式启动 Worker goroutine。幂等。
func (w *Worker) Start() {
	w.startOnce.Do(func() { go w.run() })
}

// PostMessage 向 Worker 投递一条消息（执行结构化克隆）。未启动则先启动；
// 已终止或已死亡返回错误。
func (w *Worker) PostMessage(v object.Value) error {
	w.Start()
	w.statusMu.Lock()
	failed := w.failed
	w.statusMu.Unlock()
	if failed {
		return fmt.Errorf("worker: postMessage 失败（Worker 因未捕获错误已终止）")
	}
	select {
	case w.inbound <- Message{Data: Clone(v)}:
		return nil
	default:
		return fmt.Errorf("worker: postMessage 失败（Worker 已终止）")
	}
}

// Terminate 停止消息泵并让 Worker goroutine 退出。幂等。
func (w *Worker) Terminate() { w.closeOnce.Do(func() { close(w.terminated) }) }

// Wait 等待 Worker goroutine 退出（关停路径用）。
func (w *Worker) Wait() { <-w.done }

// Pump 派发 Worker 产出的事件到主线程回调，直到 Worker 退出。
// 所有用户回调都在调用 Pump 的 goroutine 上执行，无跨 goroutine 回调。
func (w *Worker) Pump() {
	for {
		select {
		case m, ok := <-w.messages:
			if !ok {
				w.messages = nil
				if w.outErrors == nil {
					return
				}
				continue
			}
			if w.OnMessage != nil {
				w.OnMessage(m)
			}
		case e := <-w.outErrors:
			w.outErrors = nil
			if w.OnError != nil {
				w.OnError(e)
			}
			if w.messages == nil {
				return
			}
		case <-w.done:
			return
		}
	}
}

// run 是 Worker 主循环：编译 → 独立 VM → 注入 postMessage → 跑主脚本 →
// 逐条消息驱动 onmessage。执行段持 execMu（见包注释）。
func (w *Worker) run() {
	defer close(w.done)
	// messages 的唯一发送者是本 goroutine（postMessage 内建），退出前关闭，
	// 让 Pump / bench 侧的 range 正常收尾。
	defer close(w.messages)

	// T2-0a 补落库二：建域改走 SetupGlobalsRealm —— 建域期 proto 写全部
	// 落在本 Worker 自己的 RealmRegistry，不碰任何包级全局，因此不再与
	// 运行中 VM 竞争，也无需 execMu 序列化（多个 Worker 的建域彼此并发）。
	// 闸门：realm_gate_test.go（包级变量零覆写 / realm 身份 / 跨 Worker 隔离）。
	globals, realm := stdlib.SetupGlobalsRealm()
	env := runtime.NewEnclosedEnvironment(globals)

	// postMessage: Worker → 主线程。闭包捕获 w，随环境注入。
	post := func(args ...object.Value) object.Value {
		data := object.Value(object.UndefinedSingleton)
		if len(args) > 0 {
			data = args[0]
		}
		w.messages <- Message{Data: Clone(data)}
		return object.UndefinedSingleton
	}
	env.Declare("postMessage", object.NewBuiltin("postMessage", post), false)

	l := lexer.New(w.src)
	p := parser.New(l)
	program := p.ParseProgram()
	if p.Errors().HasErrors() {
		w.emitError("SyntaxError", p.Errors().String())
		return
	}
	c := compiler.New()
	if err := c.Compile(program); err != nil {
		w.emitError("SyntaxError", err.Error())
		return
	}
	machine := vm.NewWithRealm(c.Bytes(), c.Constants(), c.NumLocals(), env, realm)

	execMu.Lock()
	err := machine.Run()
	execMu.Unlock()
	if err != nil {
		w.emitError("Error", err.Error())
		return
	}

	for {
		select {
		case <-w.terminated:
			return
		case m, ok := <-w.inbound:
			if !ok {
				return
			}
			fn, okFn := env.Get("onmessage")
			if !okFn {
				continue
			}
			execMu.Lock()
			_, err := machine.Invoke(fn, object.UndefinedSingleton, []object.Value{m.Data})
			execMu.Unlock()
			if err != nil {
				w.emitError("Error", err.Error())
				return
			}
		}
	}
}

func (w *Worker) emitError(name, msg string) {
	w.statusMu.Lock()
	w.failed = true
	w.statusMu.Unlock()
	select {
	case w.outErrors <- ErrorInfo{Name: name, Message: msg}:
	default:
	}
}

// Clone 把值按「结构化克隆子集 v0」深拷贝到可跨 Worker 边界的形态。
// 不在值域内的类型报 TypeError（见包注释）。
func Clone(v object.Value) object.Value {
	switch t := v.(type) {
	case nil:
		return object.UndefinedSingleton
	case *object.Null, *object.Undefined, *object.Boolean, *object.Number, *object.String:
		return v // 原始类型不可变，直接共享
	case *object.Array:
		out := make([]object.Value, 0, len(t.Elements))
		for _, el := range t.Elements {
			out = append(out, Clone(el))
		}
		return object.NewArray(out)
	case *object.Object:
		out := object.NewObject()
		out.Proto = nil
		for _, k := range t.Keys() {
			pv, ok := t.GetProperty(k)
			if !ok || pv == nil {
				continue
			}
			out.SetProperty(k, Clone(pv))
		}
		return out
	default:
		return object.NewTypeError("worker: 类型 %s 不可结构化克隆（值域 v0 仅支持原始值/数组/普通对象）", string(v.Type()))
	}
}
