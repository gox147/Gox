package vm

// GET_PROP 单态直读缓存（T3-4 第三十五批，2026-12-11）
//
// 背景（docs/performance.md §12.39.5 靶子 1）：props/calls 探针负载的 pprof 里
// getPropProtoAware 合计 ~6.2%（GetProperty 5.44% + protoChainHasProxy 0.78%），
// 主体是属性 map 的字符串哈希查找。本 IC 对 *object.Object 接收者缓存
// (接收者 → 解析结果)，命中路径只做 ≤3 跳的指针比对 + 纪元累加，免掉
// map 哈希与完整原型链扫描。
//
// 失效模型（object.Object.propEpoch，见其注释）：
//   - 任何影响字符串键属性解析的变更（值覆写 / 新增 / 删除 / defineProperty /
//     访问器定义）自增所在对象的纪元；
//   - 命中校验沿原型链累加纪元并与缓存快照比对，同时要求链走查恰好终止于
//     缓存记录的 owner。链上任何一处遮蔽（新对象定义同名属性）或链缩短/
//     换向，要么走查到不了 owner，要么累加值漂移 —— 两类失真都归结为 miss；
//   - Proto 重挂本身不自增纪元（见 propEpoch 注释的论证）。
//
// 保守边界（超出即走通用路径，不缓存）：
//   - 接收者不是 *object.Object（*Array / *Map / 字符串包装等另行分发）；
//   - 原型链上出现 Proxy（trap 语义必须完整走通用路径）或非 *Object 的
//     原型节点（走查无法继续）；
//   - 解析结果为访问器属性（getter 可有副作用，且 this 依赖接收者）；
//   - 解析结果 not-found（undefined 可能随后被补定义；闸门 TestGetPropIC
//     NotFoundThenDefined 钉死该语义）；
//   - owner 距接收者超过 3 跳（深链场景走通用路径，校验成本不划算）。
//
// 退出机制：每个调用点条目带 missStreak，连续 miss ≥ getPropICMaxMiss 自动
// 停用该站点（live=false）—— 多态/高频变更站点不反复白付校验与重填成本，
// 退化为与基线几乎等价的通用路径（只多一次 live 判断）。

import (
	"github.com/14752222/Gox/object"
)

const (
	// getPropICMaxHops 是缓存允许的接收者→owner 最大链跳数。
	getPropICMaxHops = 3
	// getPropICMaxMiss 是单站点连续 miss 的自动停用阈值。
	getPropICMaxMiss = 16
)

// getPropICEntry 是单个 GET_PROP 调用点（按常量池 operand 索引）的缓存条目。
type getPropICEntry struct {
	recv  *object.Object // 缓存时的接收者（指针身份校验；地址复用时纪元快照仍能区分新旧实例）
	owner *object.Object // 属性解析所在对象（own 数据属性的持有者）
	sum   uint64         // 缓存时沿 接收者→owner 链各对象纪元的累加快照
	val   object.Value   // 缓存的属性值
	live  bool           // 站点是否仍启用（多态/getter/not-found 场景停用）
	miss  int            // 连续 miss 计数（达 getPropICMaxMiss 停用）
}

// getPropEntry 返回 operand 对应调用点的 IC 条目 (惰性扩容到常量池大小)。
func (vm *VM) getPropEntry(operand uint16) *getPropICEntry {
	idx := int(uint32(operand))
	if idx >= len(vm.propIC) {
		n := vm.constants.Len()
		if n <= idx {
			n = idx + 1
		}
		vm.propIC = append(vm.propIC, make([]getPropICEntry, n-len(vm.propIC))...)
	}
	return &vm.propIC[idx]
}

// getPropICWalk 沿原型链从 recv 走查（不含 Proxy / 非 *Object 节点，最多
// maxHops 跳），返回 (到 owner 的纪元累加值, 是否到达 owner)。
// owner 为 nil 时表示找链尽头（用于 not-found 校验，本 IC 不缓存该形态，
// 此分支仅为对称保留）。
func getPropICWalk(recv *object.Object, owner *object.Object, maxHops int) (uint64, bool) {
	cur := recv
	sum := cur.PropEpoch()
	for hops := 0; hops <= maxHops; hops++ {
		if cur == owner {
			return sum, true
		}
		p := cur.Proto
		if p == nil {
			return 0, false
		}
		next, ok := p.(*object.Object)
		if !ok {
			return 0, false
		}
		cur = next
		sum += cur.PropEpoch()
	}
	return 0, false
}

// getPropICResolve 在 walk 可达的前提下解析属性（只认 own 数据属性，
// 访问器返回 ok=false 让调用方退通用路径）。返回 (值, owner, found, 可缓存)。
func getPropICResolve(recv *object.Object, name string) (object.Value, *object.Object, bool, bool) {
	cur := recv
	for hops := 0; hops <= getPropICMaxHops; hops++ {
		if d, found := cur.OwnDescriptor(name); found && !d.Deleted {
			if _, isAcc := d.Value.(*object.Accessor); isAcc {
				return nil, nil, true, false
			}
			if d.Value == nil {
				return object.UndefinedSingleton, cur, true, true
			}
			return d.Value, cur, true, true
		}
		p := cur.Proto
		if p == nil {
			return nil, nil, false, false
		}
		next, ok := p.(*object.Object)
		if !ok {
			return nil, nil, false, false
		}
		cur = next
	}
	return nil, nil, false, false
}

// lookup 校验并返回缓存值。命中条件：接收者指针身份一致，且从接收者出发的
// 链走查恰好终止于缓存 owner、纪元累加与快照一致（自有属性形态免走查）。
func (e *getPropICEntry) lookup(recv *object.Object) (object.Value, bool) {
	if e.recv != recv {
		return nil, false
	}
	hit := false
	if e.owner == recv {
		hit = recv.PropEpoch() == e.sum
	} else if sum, ok := getPropICWalk(recv, e.owner, getPropICMaxHops); ok && sum == e.sum {
		hit = true
	}
	if hit {
		e.miss = 0 // 真命中才清零: 高频变更站点靠连续 miss 累计停用
		return e.val, true
	}
	return nil, false
}

// noteMiss 处理一次 miss：重填缓存并判断本次能否立即出值；连续 miss 达
// getPropICMaxMiss 则停用站点。返回 (值, 本次重填后是否可出值)。
func (e *getPropICEntry) noteMiss(recv *object.Object, name string) (object.Value, bool) {
	e.miss++
	if e.miss >= getPropICMaxMiss {
		e.live = false
		return nil, false
	}
	val, owner, _, cacheable := getPropICResolve(recv, name)
	if !cacheable {
		// 访问器 / not-found / 链形态不支持: 永久停用, 语义由通用路径保证。
		e.live = false
		return nil, false
	}
	e.recv = recv
	e.owner = owner
	sum, ok := getPropICWalk(recv, owner, getPropICMaxHops)
	if !ok {
		e.live = false
		return nil, false
	}
	e.sum = sum
	e.val = val
	// miss 计数不清零 (由 lookup 在真命中时清零), 否则每轮"写打穿→重填"
	// 的站点永远达不到停用阈值。
	return val, true
}
