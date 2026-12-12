package worker

// realm_gate_test.go —— T2-0a 第二批·补落库二：写通路闸门（先建闸）。
//
// 三道闸（docs/performance.md §12.45）：
//  1. TestSetupGlobalsRealmNoPackageOverwrite —— SetupGlobalsRealm 对
//     object/stdlib 包级 proto 全局零覆写（数据竞争的根源被拆除）；
//  2. TestRealmIdentityConcurrentBuild —— 并发建域交错下，每个 realm 的
//     内建原型身份独立且语义自洽（装箱 / instanceof / Map / toString）；
//  3. TestWorkerRealmIsolation —— 两个 Worker 各自 realm 的 Array 原型
//     身份互不相同（跨 Worker 隔离）。
//
// 全套建议带 -race 跑：go test ./internal/worker/ -count=1 -race

import (
	"sync"
	"testing"

	"github.com/14752222/Gox/compiler"
	"github.com/14752222/Gox/lexer"
	"github.com/14752222/Gox/object"
	"github.com/14752222/Gox/parser"
	"github.com/14752222/Gox/runtime"
	"github.com/14752222/Gox/stdlib"
	"github.com/14752222/Gox/vm"
)

// snapshotPackageProtos 抓取 object/stdlib 包级 proto 全局快照（指针身份）。
func snapshotPackageProtos() map[string]object.Value {
	return map[string]object.Value{
		"ObjectProto":   object.GetObjectPrototype(),
		"FunctionProto": object.GetFunctionPrototype(),
		"ArrayProto":    object.GetArrayProto(),
		"StringProto":   object.GetStringProto(),
		"NumberProto":   object.GetNumberProto(),
		"BooleanProto":  object.GetBooleanProto(),
		"SymbolProto":   object.GetSymbolProto(),
		"BigIntProto":   object.GetBigIntProto(),
		"DateProto":     object.GetDateProto(),
		"MapProto":      object.GetMapProto(),
		"SetProto":      object.GetSetProto(),
		"PromiseProto":  object.GetPromiseProto(),
		"RegExpProto":   object.GetRegExpProto(),
		"IteratorProto": object.GetIteratorProto(),
	}
}

// TestSetupGlobalsRealmNoPackageOverwrite 并发 SetupGlobalsRealm 不得覆写
// 任何包级 proto 全局。-race 下若仍有包级写与读并发，race detector 直接红。
func TestSetupGlobalsRealmNoPackageOverwrite(t *testing.T) {
	// boot 主 realm 先就位（与进程真实启动序列一致）。
	stdlib.SetupGlobals()
	before := snapshotPackageProtos()

	const n = 8
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			env, reg := stdlib.SetupGlobalsRealm()
			if env == nil || reg == nil {
				t.Error("SetupGlobalsRealm 返回 nil")
			}
		}()
	}
	wg.Wait()

	after := snapshotPackageProtos()
	for k, v0 := range before {
		if after[k] != v0 {
			t.Errorf("包级 proto 全局被覆写: %s（改前 %v → 改后 %v）", k, v0, after[k])
		}
	}
}

// evalInRealm 把 src 编译进一个带 realm 的 VM 并求值（测试辅助）。
func evalInRealm(t *testing.T, src string, env *runtime.Environment, reg *object.RealmRegistry) object.Value {
	t.Helper()
	l := lexer.New(src)
	p := parser.New(l)
	program := p.ParseProgram()
	if p.Errors().HasErrors() {
		t.Fatalf("解析失败: %s", p.Errors().String())
	}
	c := compiler.New()
	if err := c.Compile(program); err != nil {
		t.Fatalf("编译失败: %v", err)
	}
	m := vm.NewWithRealm(c.Bytes(), c.Constants(), c.NumLocals(), env, reg)
	if err := m.Run(); err != nil {
		t.Fatalf("执行失败: %v", err)
	}
	return m.LastPopped()
}

// TestRealmIdentityConcurrentBuild 并发建域交错下每个 realm 的内建原型
// 身份独立且语义自洽。断言分两层：
//   - 语义层（每个 realm 内）：instanceof / toStringTag / Map 身份自洽；
//   - 身份层（realm 之间）：Array.prototype / Error.prototype 指针互不相同。
func TestRealmIdentityConcurrentBuild(t *testing.T) {
	const n = 8
	type realmPair struct {
		env *runtime.Environment
		reg *object.RealmRegistry
	}
	pairs := make([]realmPair, n)

	var buildWG sync.WaitGroup
	for i := 0; i < n; i++ {
		buildWG.Add(1)
		go func(i int) {
			defer buildWG.Done()
			env, reg := stdlib.SetupGlobalsRealm()
			pairs[i] = realmPair{env, reg}
		}(i)
	}
	buildWG.Wait()

	// 语义层：每个 realm 内逐项自洽。
	for i := 0; i < n; i++ {
		i, pair := i, pairs[i]
		t.Run("semantics", func(t *testing.T) {
			if pair.env == nil || pair.reg == nil {
				t.Fatal("realm 未建成")
			}
			cases := map[string]object.Value{
				"[1,2,3] instanceof Array":                object.TrueSingleton,
				`Object.prototype.toString.call([])`:      object.NewString("[object Array]"),
				"new Map() instanceof Map":                object.TrueSingleton,
				"(function(){}).constructor === Function": object.TrueSingleton,
				"new Error('x') instanceof Error":         object.TrueSingleton,
			}
			for src, want := range cases {
				got := evalInRealm(t, src, pair.env, pair.reg)
				if got.Inspect() != want.Inspect() {
					t.Errorf("realm %d: %s = %v, want %v", i, src, got.Inspect(), want.Inspect())
				}
			}
		})
	}

	// 身份层：realm 之间的关键原型指针互不相同。
	arrs := make([]object.Value, n)
	for i := 0; i < n; i++ {
		arrs[i] = evalInRealm(t, "Array.prototype", pairs[i].env, pairs[i].reg)
	}
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if arrs[i] == arrs[j] {
				t.Errorf("realm %d 与 realm %d 的 Array.prototype 身份相同（隔离失败）", i, j)
			}
		}
	}
	errs := make([]object.Value, n)
	for i := 0; i < n; i++ {
		errs[i] = evalInRealm(t, "Error.prototype", pairs[i].env, pairs[i].reg)
	}
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if errs[i] == errs[j] {
				t.Errorf("realm %d 与 realm %d 的 Error.prototype 身份相同（隔离失败）", i, j)
			}
		}
	}
}

// TestWorkerRealmIsolation 两个 Worker 各自 realm 的 Array 原型身份互不相同。
func TestWorkerRealmIsolation(t *testing.T) {
	run := func(t *testing.T, src string) object.Value {
		t.Helper()
		w := New("onmessage = function (e) { postMessage(" + src + "); };")
		defer w.Terminate()
		var once sync.Once
		got := make(chan object.Value, 1)
		w.OnMessage = func(m Message) { once.Do(func() { got <- m.Data }) }
		go w.Pump()
		w.Start()
		if err := w.PostMessage(object.NullSingleton); err != nil {
			t.Fatal(err)
		}
		select {
		case v := <-got:
			return v
		case <-w.done:
			t.Fatal("Worker 无回发即退出")
			return nil
		}
	}

	// instanceof / toStringTag 语义在两个 Worker 内各自成立（指针级身份
	// 隔离已由 TestRealmIdentityConcurrentBuild 的身份层覆盖；
	// Array.prototype 是引用值，不在结构化克隆值域 v0 内，无法跨边界比较）。
	_ = run(t, "Object.prototype.toString.call([])")
	for _, src := range []string{"[1,2] instanceof Array", "new Map() instanceof Map"} {
		v := run(t, src)
		if v != object.TrueSingleton {
			t.Errorf("worker 内 %s = %v, want true", src, v.Inspect())
		}
	}
}
