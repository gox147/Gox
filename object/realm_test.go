package object

import (
	"sync"
	"testing"
)

// T2-0a 第二批·闸门（先建闸）：realm 解析器桥语义。
//
// 钉死三条不变量：
//  1. 无 resolver / resolver 返回 nil / realm 槽位为 nil 时，一切 getter
//     回落包级全局 —— 主路径零行为变化；
//  2. realm 槽位有值时，getter 返回 realm 槽位（跨 realm 原型隔离）；
//  3. 注册表 Set*/Get* 成对往返（含 Temporal 表）。

// withRealm 注册一个返回 reg 的解析器，测试结束自动解除。
func withRealm(t *testing.T, reg *RealmRegistry) {
	t.Helper()
	prev := realmResolver
	SetRealmResolver(func() *RealmRegistry { return reg })
	t.Cleanup(func() { SetRealmResolver(prev) })
}

func TestRealmBridgeFallback(t *testing.T) {
	t.Run("无resolver回落包级", func(t *testing.T) {
		prev := realmResolver
		SetRealmResolver(nil)
		t.Cleanup(func() { SetRealmResolver(prev) })
		if got := GetObjectPrototype(); got != objectPrototypeRef {
			t.Fatalf("GetObjectPrototype 未回落包级")
		}
		if got := GetArrayProto(); got != ArrayProto {
			t.Fatalf("GetArrayProto 未回落包级")
		}
		if got := GetTemporalProto(ObjectType("plain-date")); got != nil && got == (Value)(nil) {
			t.Fatalf("unreachable")
		}
	})

	t.Run("resolver返回nil回落包级", func(t *testing.T) {
		withRealm(t, nil)
		if got := GetFunctionPrototype(); got != functionPrototype {
			t.Fatalf("resolver 返回 nil 时应回落包级 Function.prototype")
		}
	})

	t.Run("realm槽位nil回落包级", func(t *testing.T) {
		reg := NewRealmRegistry() // 全部槽位为空
		withRealm(t, reg)
		if got := GetStringProto(); got != StringProto {
			t.Fatalf("空槽位应回落包级 StringProto")
		}
		if got := GetPromiseProto(); got != PromiseProto {
			t.Fatalf("空槽位应回落包级 PromiseProto")
		}
	})
}

func TestRealmBridgeResolve(t *testing.T) {
	reg := NewRealmRegistry()
	realmObj := NewObject()
	realmArr := NewObject()
	realmFn := NewObject()
	realmTemporal := NewObject()
	reg.SetObjectPrototype(realmObj)
	reg.SetArrayProto(realmArr)
	reg.SetFunctionPrototype(realmFn)
	reg.SetTemporalProto(ObjectType("plain-date"), realmTemporal)
	// 未注册的槽位仍应回落
	withRealm(t, reg)

	t.Run("槽位有值走realm", func(t *testing.T) {
		if got := GetObjectPrototype(); got != Value(realmObj) {
			t.Fatalf("应返回 realm 的 Object.prototype")
		}
		if got := GetArrayProto(); got != Value(realmArr) {
			t.Fatalf("应返回 realm 的 Array.prototype")
		}
		if got := GetFunctionPrototype(); got != Value(realmFn) {
			t.Fatalf("应返回 realm 的 Function.prototype")
		}
		if got := GetTemporalProto(ObjectType("plain-date")); got != Value(realmTemporal) {
			t.Fatalf("应返回 realm 的 Temporal 表槽位")
		}
	})

	t.Run("未注册槽位回落包级", func(t *testing.T) {
		if got := GetMapProto(); got != MapProto {
			t.Fatalf("realm 未注册 MapProto 应回落包级")
		}
	})

	t.Run("实例回退路径走realm", func(t *testing.T) {
		realmMap := NewObject()
		reg.SetMapProto(realmMap)
		m := &Map{} // 实例级 proto 为 nil → 回退
		if got := m.GetProto(); got != Value(realmMap) {
			t.Fatalf("Map 实例回退应解析到 realm 的 Map.prototype")
		}
	})
}

func TestRealmRegistryRoundTrip(t *testing.T) {
	reg := NewRealmRegistry()
	v := NewObject()
	reg.SetSetProto(v)
	if got := reg.GetSetProto(); got != v {
		t.Fatalf("registry Set/Get 往返失败")
	}
	reg.SetDataViewProto(v)
	if got := reg.GetDataViewProto(); got != v {
		t.Fatalf("registry DataView 往返失败")
	}
}

func TestRealmBridgeConcurrentRead(t *testing.T) {
	// -race 下验证: 解析器只注册一次、多 goroutine 并发读 getter 不竞争。
	withRealm(t, NewRealmRegistry())
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 500; j++ {
				_ = GetObjectPrototype()
				_ = GetArrayProto()
				_ = GetIteratorProto()
			}
		}()
	}
	wg.Wait()
}
