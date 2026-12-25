package stdlib

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/14752222/Gox/object"
)

// setupArrayProto 创建 Array.prototype 对象。
// 所有数组实例的原型，包含 push, pop, map 等方法。
// 方法签名: NewBuiltinMethod(name, func(this Value, args ...Value) Value)
func setupArrayProto() *object.Object {
	p := object.NewObject()

	// push(...items): 向数组末尾添加元素，返回新长度
	p.SetBuiltinProperty("push", object.NewBuiltinMethod("push", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("push", this)
		if errVal != nil {
			return errVal
		}
		if mv := l.checkMutable(); mv != nil {
			return mv
		}
		if l.n+int64(len(args)) > maxArrayLikeLen {
			// 规范 push/unshift: len + argCount > 2^53-1 抛 **TypeError**
			// (不是 RangeError)。
			return object.NewTypeError("Invalid array length")
		}
		n := l.n
		for _, a := range args {
			// 规范的每一步 Set(O, ToString(n), E, true): 写索引失败 (元素位
			// 只读 / 对象不可扩展) 必须立刻抛 TypeError。
			if serr := l.setOrThrow(n, a); serr != nil {
				return serr
			}
			n++
		}
		if lerr := l.setLenOrThrow(n); lerr != nil {
			return lerr
		}
		return object.NewNumber(float64(n))
	}))

	// pop(): 移除并返回数组最后一个元素
	p.SetBuiltinProperty("pop", object.NewBuiltinMethod("pop", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("pop", this)
		if errVal != nil {
			return errVal
		}
		if mv := l.checkMutable(); mv != nil {
			return mv
		}
		if l.n == 0 {
			if lerr := l.setLenOrThrow(0); lerr != nil {
				return lerr
			}
			return object.UndefinedSingleton
		}
		lastIdx := l.n - 1
		last := l.get(lastIdx)
		if lerr := l.setLenOrThrow(lastIdx); lerr != nil {
			return lerr
		}
		if l.err != nil {
			return l.err
		}
		if l.arr == nil {
			if o, ok := l.obj.(*object.Object); ok {
				o.DeleteProperty(arrayIndexKey(lastIdx))
			}
		}
		return last
	}))

	// shift(): 移除并返回数组第一个元素
	p.SetBuiltinProperty("shift", object.NewBuiltinMethod("shift", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("shift", this)
		if errVal != nil {
			return errVal
		}
		if mv := l.checkMutable(); mv != nil {
			return mv
		}
		if l.n == 0 {
			if lerr := l.setLenOrThrow(0); lerr != nil {
				return lerr
			}
			return object.UndefinedSingleton
		}
		first := l.get(0)
		if l.err != nil {
			return l.err
		}
		if l.arr != nil && l.lengthWritable() && !l.arr.NonExtensible && len(l.arr.PropDescs) == 0 && !arrayHasHoles(l.arr) {
			// 真实数组快速路径: shift 等价于"删掉索引 0 + length-1"。逐位
			// 搬移会把 O(n) 变成逐元素 Set; 这里直接用切片, 但 length 的
			// 写入仍必须经 setLenOrThrow 以暴露"不可写 ⇒ TypeError"。
			// length 不可写 / 冻结 / 有显式描述符时落到下方通用逐位循环,
			// 由 setOrThrow 暴露索引写入失败 (set-length-array-is-frozen 族:
			// 快速路径此前先裁掉 Elements 再报 TypeError, 使 length 变成 0)。
			els := l.arr.Elements
			if len(els) > 0 {
				l.arr.Elements = append(els[:0:0], els[1:]...)
			}
			if lerr := l.setLenOrThrow(l.n - 1); lerr != nil {
				return lerr
			}
			return first
		}
		for i := int64(1); i < l.n; i++ {
			if l.has(i) {
				if serr := l.setOrThrow(i-1, l.get(i)); serr != nil {
					return serr
				}
			} else {
				l.deleteOrThrow(i - 1)
			}
		}
		l.deleteOrThrow(l.n - 1)
		if lerr := l.setLenOrThrow(l.n - 1); lerr != nil {
			return lerr
		}
		return first
	}))

	// unshift(...items): 向数组开头添加元素，返回新长度
	p.SetBuiltinProperty("unshift", object.NewBuiltinMethod("unshift", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("unshift", this)
		if errVal != nil {
			return errVal
		}
		if mv := l.checkMutable(); mv != nil {
			return mv
		}
		if l.n+int64(len(args)) > maxArrayLikeLen {
			// 规范 push/unshift: len + argCount > 2^53-1 抛 **TypeError**
			// (不是 RangeError)。
			return object.NewTypeError("Invalid array length")
		}
		n := l.n
		cnt := int64(len(args))
		// 真实数组也要逐位走 Set: 元素位可能被 freeze 成只读, 或对象不可
		// 扩展 (set-length-array-is-frozen 族)。切片快速路径会绕过这些检查。
		// cnt == 0 (无参 unshift) 时没有元素要挪位, 直接返回 length ——
		// 此前对 {length: 2^53-1} 的类数组也要空转 2^53 次循环挂死
		// (clamps-to-integer-limit 族)。
		if cnt == 0 {
			// length 写入语义必须保留 (frozen / 不可写 length 的静默失败
			// 与严格模式抛错都在 setLenOrThrow 里), 只跳过空转的挪位循环。
			if lerr := l.setLenOrThrow(n); lerr != nil {
				return lerr
			}
			return object.NewNumber(float64(n))
		}
		for i := n - 1; i >= 0; i-- {
			if l.has(i) {
				if serr := l.setOrThrow(i+cnt, l.get(i)); serr != nil {
					return serr
				}
			} else {
				l.deleteOrThrow(i + cnt)
			}
		}
		for i, a := range args {
			if serr := l.setOrThrow(int64(i), a); serr != nil {
				return serr
			}
		}
		if lerr := l.setLenOrThrow(n + cnt); lerr != nil {
			return lerr
		}
		return object.NewNumber(float64(n + cnt))
	}))

	// join(separator): 用分隔符连接所有元素
	// undefined / null 元素输出为空串；separator 省略或为 null/undefined 时用 ","
	p.SetBuiltinProperty("join", object.NewBuiltinMethod("join", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("join", this)
		if errVal != nil {
			return errVal
		}
		// 规范 Array.prototype.join: separator === undefined 才用 ",";
		// 其余一律 ToString (null → "null"), 包括对象走 ToPrimitive(String)。
		sep := ","
		if len(args) > 0 && !isUndefinedValue(args[0]) {
			sep = toStr(args[0])
		}
		parts := make([]string, 0, l.n)
		for i := int64(0); i < l.n; i++ {
			e := l.get(i)
			if l.err != nil {
				return l.err
			}
			if e == nil || isUndefinedValue(e) || isNullValue(e) {
				parts = append(parts, "")
			} else {
				parts = append(parts, toStr(e))
			}
		}
		return object.NewString(strings.Join(parts, sep))
	}))

	// slice(start, end): 返回数组的一部分 (浅拷贝，不修改原数组)
	p.SetBuiltinProperty("slice", object.NewBuiltinMethod("slice", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("slice", this)
		if errVal != nil {
			return errVal
		}
		n := int(l.n)
		start := 0
		end := n
		if len(args) > 0 {
			var serr object.Value
			start, serr = specIndexClamp(args[0], n)
			if serr != nil {
				return serr
			}
		}
		if len(args) > 1 {
			var eerr object.Value
			end, eerr = specIndexClamp(args[1], n)
			if eerr != nil {
				return eerr
			}
		}
		if start >= end {
			start, end = 0, 0
		}
		a, spErr := arraySpeciesCreate(l, int64(end-start))
		if spErr != nil {
			return spErr
		}
		var out int64
		for i := start; i < end; i++ {
			if l.has(int64(i)) {
				if derr := setIndexValueOrErr(a, out, l.get(int64(i))); derr != nil {
					return derr
				}
			}
			if l.err != nil {
				return l.err
			}
			out++
		}
		return a
	}))

	// splice(start, deleteCount, ...items): 修改数组内容
	p.SetBuiltinProperty("splice", object.NewBuiltinMethod("splice", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("splice", this)
		if errVal != nil {
			return errVal
		}
		if l.arr == nil {
			if mv := l.checkMutable(); mv != nil {
				return mv
			}
		}
		if l.arr == nil {
			return genericSplice(l, args)
		}
		// 规范 splice 最后一步是 Set(O, "length", newLen, true): length 不可写
		// (Object.defineProperty(a,'length',{writable:false}) / Object.freeze)
		// 必须抛 TypeError (S15.4.4.12_A6.1_T2/T3)。
		if !l.lengthWritable() {
			return object.NewTypeError("Cannot assign to read only property 'length' of object")
		}
		arr := l.arr
		n := len(arr.Elements)
		start := 0
		if len(args) > 0 {
			var serr object.Value
			start, serr = specIndexClamp(args[0], n)
			if serr != nil {
				return serr
			}
		}
		// 未指定 deleteCount 时，删除从 start 到末尾的所有元素。
		// 这里必须基于 start 计算，否则 arr.Elements[start:start+deleteCount] 会越界。
		deleteCount := n - start
		if len(args) > 1 {
			d, derr := specIndex(args[1])
			if derr != nil {
				return derr
			}
			deleteCount = int(d)
			if deleteCount < 0 {
				deleteCount = 0
			}
			if deleteCount > n-start {
				deleteCount = n - start
			}
		}
		deletedArr, spErr := arraySpeciesCreate(l, int64(deleteCount))
		if spErr != nil {
			return spErr
		}
		deleted := make([]object.Value, deleteCount)
		copy(deleted, arr.Elements[start:start+deleteCount])
		for i := range deleted {
			if deleted[i] != nil {
				if derr := setIndexValueOrErr(deletedArr, int64(i), deleted[i]); derr != nil {
					return derr
				}
			}
		}
		items := []object.Value{}
		if len(args) > 2 {
			items = args[2:]
		}
		newElements := make([]object.Value, 0, n-deleteCount+len(items))
		newElements = append(newElements, arr.Elements[:start]...)
		newElements = append(newElements, items...)
		newElements = append(newElements, arr.Elements[start+deleteCount:]...)
		arr.Elements = newElements
		return deletedArr
	}))

	// concat(...arrays): 连接多个数组
	p.SetBuiltinProperty("concat", object.NewBuiltinMethod("concat", func(this object.Value, args ...object.Value) object.Value {
		// 规范第一步是 ToObject(this): null / undefined 必须抛 TypeError。
		// 此前非数组 this 被静默当成"空数组", 于是 `var c = Array.prototype
		// .concat; c()` 返回一个新数组而不是抛 (test262
		// Array/prototype/methods-called-as-functions.js)。这条以前被
		// "内建方法裸调用 → is not a function" 那个假象遮住了 (rYFTlt)。
		if isUndefinedValue(this) || isNullValue(this) {
			return thisTypeError("Array", "concat", this)
		}
		l := &arrayLike{obj: this}
		if arr, ok := this.(*object.Array); ok {
			l.arr = arr
			l.n = int64(len(arr.Elements))
		}
		a, spErr := arraySpeciesCreate(l, 0)
		if spErr != nil {
			return spErr
		}
		// 规范: this 与每个参数先经 IsConcatSpreadable 判定,
		// 可展开者按 length/索引逐项拷贝 (支持类数组与 @@isConcatSpreadable)。
		items := make([]object.Value, 0, len(args)+1)
		// 规范 sec-array.prototype.concat 第 1 步 ToObject(this): 原始值接收者
		// (concat.call(true)/concat.call(101)) 必须以对应包装对象进入 items,
		// 否则 [].concat.call(true)[0] 得到原始 true 而非 Boolean 实例
		// (call-with-boolean / 15.4.4.4-5-c-i-1 族)。
		items = append(items, toObjectValue(this))
		items = append(items, args...)
		var n int64
		for _, e := range items {
			spreadable, sErr := isConcatSpreadable(e)
			if sErr != nil {
				return sErr
			}
			if !spreadable {
				if n >= maxArrayLikeLen {
					return object.NewTypeError("concat result exceeds maximum length")
				}
				if derr := setIndexValueOrErr(a, n, e); derr != nil {
					return derr
				}
				n++
				continue
			}
			sl, lErr := asArrayLike("concat", e)
			if lErr != nil {
				return lErr
			}
			if n+sl.n > maxArrayLikeLen {
				return object.NewTypeError("concat result exceeds maximum length")
			}
			for i := int64(0); i < sl.n; i++ {
				if sl.has(i) {
					if derr := setIndexValueOrErr(a, n, sl.get(i)); derr != nil {
						return derr
					}
				}
				if sl.err != nil {
					return sl.err
				}
				n++
			}
		}
		// 规范 Array.prototype.concat 最后一步：Perform ? Set(A, "length", 𝔽(n), true)。
		// 循环里只在 sl.has(i) 为真时写 setIndexValueOrErr，因此"尾部带空洞"的可展开源
		// ({length:5} 稀疏对象、fn[@@isConcatSpreadable]=true 的函数、带假 length 的
		// TypedArray) 的空洞索引从未被写入，结果数组会停在更短的长度（[].concat(fn) 得到
		// [] 而不是 [undefined × length]）。显式把 length 补到 n，并让 setLenOrThrow
		// 以 nil 洞补齐（保留稀疏语义），与规范要求一致。
		res := &arrayLike{obj: a}
		if arr, ok := a.(*object.Array); ok {
			res.arr = arr
		}
		if lerr := res.setLenOrThrow(n); lerr != nil {
			return lerr
		}
		return a
	}))

	// indexOf(item, fromIndex): 查找元素的索引
	// 采用 SameValueZero 比较，因此 [NaN].indexOf(NaN) === 0
	p.SetBuiltinProperty("indexOf", object.NewBuiltinMethod("indexOf", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("indexOf", this)
		if errVal != nil {
			return errVal
		}
		// 缺省 searchElement 即 undefined (规范 IndexOf 的 searchElement 参数
		// 不传时为 undefined), 故 [undefined].indexOf() === 0。
		var target object.Value = object.UndefinedSingleton
		if len(args) > 0 {
			target = args[0]
		}
		n := int(l.n)
		// 规范 Array.prototype.indexOf: len = LengthOfArrayLike(O) 之后
		// 若 len = 0 直接返回 -1, **先于** fromIndex 的 ToIntegerOrInfinity
		// (length-zero-returns-minus-one: 逆序会让 fromIndex 的副作用/抛错
		// 先发生)。
		if n == 0 {
			return object.NewNumber(-1)
		}
		fromIdx := 0
		if len(args) > 1 {
			// fromIndex 先 ToIntegerOrInfinity: 对象经 ToPrimitive(number)
			// (先 valueOf 后 toString), 用户 valueOf/toString 抛错原样传播。
			f, ferr := toIntegerOrInfinity(args[1])
			if ferr != nil {
				return ferr
			}
			if f >= int64(n) {
				return object.NewNumber(-1)
			}
			fromIdx = clampIndex(f, n)
		}
		for i := fromIdx; i < n; i++ {
			if l.err != nil {
				return l.err
			}
			if l.has(int64(i)) && strictEqualValues(l.get(int64(i)), target) {
				return object.NewNumber(float64(i))
			}
		}
		return object.NewNumber(-1)
	}))

	// includes(item, fromIndex): 检查数组是否包含某元素
	// 同样采用 SameValueZero，因此 [NaN].includes(NaN) === true
	p.SetBuiltinProperty("includes", object.NewBuiltinMethod("includes", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("includes", this)
		if errVal != nil {
			return errVal
		}
		// 缺省 searchElement 即 undefined (规范 Includes 的 searchElement
		// 参数缺省为 undefined), 故 [undefined].includes() === true。
		var target object.Value = object.UndefinedSingleton
		if len(args) > 0 {
			target = args[0]
		}
		n := int(l.n)
		// 规范 Includes 步骤 3: If len = 0, return false —— 早于
		// ToIntegerOrInfinity(fromIndex), length-zero-returns-false 依赖此序。
		if n == 0 {
			return object.NewBoolean(false)
		}
		fromIdx := 0
		if len(args) > 1 {
			// 规范 Includes 步骤 4: n = ? ToIntegerOrInfinity(fromIndex) ——
			// 是带 abrupt 的转换 (Symbol 抛 TypeError、valueOf 抛错原样传播)。
			// 此前用 toInt 静默吞掉异常, return-abrupt-tointeger-fromindex 族
			// (含 Symbol 变体) 因此三条全失败。
			f, ferr := toIntegerOrInfinity(args[1])
			if ferr != nil {
				return ferr
			}
			fromIdx = clampIndex(f, n)
		}
		for i := fromIdx; i < n; i++ {
			// includes 不跳过洞: 洞按 undefined 参与 SameValueZero 比较
			if l.err != nil {
				return l.err
			}
			if sameValueZero(l.get(int64(i)), target) {
				return object.NewBoolean(true)
			}
		}
		return object.NewBoolean(false)
	}))

	// find(callback, thisArg): 返回第一个满足条件的元素
	p.SetBuiltinProperty("find", object.NewBuiltinMethod("find", func(this object.Value, args ...object.Value) object.Value {
		l, callback, thisArg, errVal := arrayCallbackArgs("find", this, args)
		if errVal != nil {
			return errVal
		}
		for i := int64(0); i < l.n; i++ {
			elem := l.get(i)
			if l.err != nil {
				return l.err
			}
			result := object.CallFunction(callback, thisArg,
				elem,
				object.NewInt(i),
				l.obj,
			)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
			if result != nil && result.IsTruthy() {
				return elem
			}
		}
		return object.UndefinedSingleton
	}))

	// findIndex(callback, thisArg): 返回第一个满足条件的元素的索引
	p.SetBuiltinProperty("findIndex", object.NewBuiltinMethod("findIndex", func(this object.Value, args ...object.Value) object.Value {
		l, callback, thisArg, errVal := arrayCallbackArgs("findIndex", this, args)
		if errVal != nil {
			return errVal
		}
		for i := int64(0); i < l.n; i++ {
			ev := l.get(i)
			if l.err != nil {
				return l.err
			}
			result := object.CallFunction(callback, thisArg,
				ev,
				object.NewInt(i),
				l.obj,
			)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
			if result != nil && result.IsTruthy() {
				return object.NewNumber(float64(i))
			}
		}
		return object.NewNumber(-1)
	}))

	// forEach(callback, thisArg): 遍历数组，对每个元素调用回调
	p.SetBuiltinProperty("forEach", object.NewBuiltinMethod("forEach", func(this object.Value, args ...object.Value) object.Value {
		l, callback, thisArg, errVal := arrayCallbackArgs("forEach", this, args)
		if errVal != nil {
			return errVal
		}
		for i := int64(0); i < l.n; i++ {
			if !l.has(i) {
				continue
			}
			if l.err != nil {
				return l.err
			}
			elem := l.get(i)
			if l.err != nil {
				return l.err
			}
			object.CallFunction(callback, thisArg,
				elem,
				object.NewInt(i),
				l.obj,
			)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
		}
		return object.UndefinedSingleton
	}))

	// map(callback, thisArg): 对每个元素调用回调，返回结果数组
	p.SetBuiltinProperty("map", object.NewBuiltinMethod("map", func(this object.Value, args ...object.Value) object.Value {
		l, callback, thisArg, errVal := arrayCallbackArgs("map", this, args)
		if errVal != nil {
			return errVal
		}
		a, spErr := arraySpeciesCreate(l, l.n)
		if spErr != nil {
			return spErr
		}
		for i := int64(0); i < l.n; i++ {
			if !l.has(i) {
				continue
			}
			if l.err != nil {
				return l.err
			}
			elem := l.get(i)
			if l.err != nil {
				return l.err
			}
			mapped := object.CallFunction(callback, thisArg,
				elem,
				object.NewInt(i),
				l.obj,
			)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
			if mapped == nil {
				mapped = object.UndefinedSingleton
			}
			if derr := setIndexValueOrErr(a, i, mapped); derr != nil {
				return derr
			}
		}
		return a
	}))

	// filter(callback, thisArg): 过滤数组，返回满足条件的元素
	p.SetBuiltinProperty("filter", object.NewBuiltinMethod("filter", func(this object.Value, args ...object.Value) object.Value {
		l, callback, thisArg, errVal := arrayCallbackArgs("filter", this, args)
		if errVal != nil {
			return errVal
		}
		a, spErr := arraySpeciesCreate(l, 0)
		if spErr != nil {
			return spErr
		}
		var out int64
		for i := int64(0); i < l.n; i++ {
			if !l.has(i) {
				continue
			}
			if l.err != nil {
				return l.err
			}
			elem := l.get(i)
			if l.err != nil {
				return l.err
			}
			keep := object.CallFunction(callback, thisArg,
				elem,
				object.NewInt(i),
				l.obj,
			)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
			if keep != nil && keep.IsTruthy() {
				if derr := setIndexValueOrErr(a, out, elem); derr != nil {
					return derr
				}
				out++
			}
		}
		return a
	}))

	// reduce(callback, initialValue): 归约数组为单个值
	// 规范: reduce 不接受 thisArg，回调的 this 是 undefined；
	// 空数组且未提供 initialValue 时抛 TypeError。
	p.SetBuiltinProperty("reduce", object.NewBuiltinMethod("reduce", func(this object.Value, args ...object.Value) object.Value {
		l, callback, _, errVal := arrayCallbackArgs("reduce", this, args)
		if errVal != nil {
			return errVal
		}
		var acc object.Value
		var startIdx int64
		if len(args) > 1 {
			acc = args[1]
		} else {
			// 找第一个存在的元素作为累加器初值；全空则抛 TypeError
			found := false
			for i := int64(0); i < l.n; i++ {
				if l.has(i) {
					acc = l.get(i)
					if l.err != nil {
						return l.err
					}
					startIdx = i + 1
					found = true
					break
				}
				if l.err != nil {
					return l.err
				}
			}
			if !found {
				return object.NewTypeError("Reduce of empty array with no initial value")
			}
		}
		for i := startIdx; i < l.n; i++ {
			if !l.has(i) {
				continue
			}
			if l.err != nil {
				return l.err
			}
			elem := l.get(i)
			if l.err != nil {
				return l.err
			}
			acc = object.CallFunction(callback, object.UndefinedSingleton,
				acc,
				elem,
				object.NewInt(i),
				l.obj,
			)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
		}
		return acc
	}))

	// reduceRight(callback, initialValue): 从右向左归约
	p.SetBuiltinProperty("reduceRight", object.NewBuiltinMethod("reduceRight", func(this object.Value, args ...object.Value) object.Value {
		l, callback, _, errVal := arrayCallbackArgs("reduceRight", this, args)
		if errVal != nil {
			return errVal
		}
		var acc object.Value
		endIdx := l.n - 1
		if len(args) > 1 {
			acc = args[1]
		} else {
			found := false
			for i := l.n - 1; i >= 0; i-- {
				if l.has(i) {
					acc = l.get(i)
					if l.err != nil {
						return l.err
					}
					endIdx = i - 1
					found = true
					break
				}
				if l.err != nil {
					return l.err
				}
			}
			if !found {
				return object.NewTypeError("Reduce of empty array with no initial value")
			}
		}
		for i := endIdx; i >= 0; i-- {
			if !l.has(i) {
				continue
			}
			if l.err != nil {
				return l.err
			}
			elem := l.get(i)
			if l.err != nil {
				return l.err
			}
			acc = object.CallFunction(callback, object.UndefinedSingleton,
				acc,
				elem,
				object.NewInt(i),
				l.obj,
			)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
		}
		return acc
	}))

	// some(callback, thisArg): 如果有元素满足条件则返回 true
	p.SetBuiltinProperty("some", object.NewBuiltinMethod("some", func(this object.Value, args ...object.Value) object.Value {
		l, callback, thisArg, errVal := arrayCallbackArgs("some", this, args)
		if errVal != nil {
			return errVal
		}
		for i := int64(0); i < l.n; i++ {
			if !l.has(i) {
				continue
			}
			if l.err != nil {
				return l.err
			}
			elem := l.get(i)
			if l.err != nil {
				return l.err
			}
			result := object.CallFunction(callback, thisArg,
				elem,
				object.NewInt(i),
				l.obj,
			)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
			if result != nil && result.IsTruthy() {
				return object.NewBoolean(true)
			}
		}
		return object.NewBoolean(false)
	}))

	// every(callback, thisArg): 如果所有元素都满足条件则返回 true
	p.SetBuiltinProperty("every", object.NewBuiltinMethod("every", func(this object.Value, args ...object.Value) object.Value {
		l, callback, thisArg, errVal := arrayCallbackArgs("every", this, args)
		if errVal != nil {
			return errVal
		}
		for i := int64(0); i < l.n; i++ {
			if !l.has(i) {
				continue
			}
			if l.err != nil {
				return l.err
			}
			elem := l.get(i)
			if l.err != nil {
				return l.err
			}
			result := object.CallFunction(callback, thisArg,
				elem,
				object.NewInt(i),
				l.obj,
			)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
			if result == nil || !result.IsTruthy() {
				return object.NewBoolean(false)
			}
		}
		return object.NewBoolean(true)
	}))

	// flatMap(mappingFn, thisArg): 规范 sec-array.prototype.flatmap。
	//   1. O = ToObject(this); 2. sourceLen = LengthOfArrayLike(O)
	//   3. IsCallable(mappingFn) 否则 TypeError
	//   4. A = ArraySpeciesCreate(O, 0)
	//   5. FlattenIntoArray(A, O, sourceLen, 0, 1, mappingFn, thisArg)
	// 此前直接 append 进新 Array: 绕过 @@species (create-species*-custom-ctor
	// 族)、把 Proxy/类数组包装当普通值、且不按 FlattenIntoArray 读嵌套数组
	// 的 length/索引 (proxy-access-count 族)。
	p.SetBuiltinProperty("flatMap", object.NewBuiltinMethod("flatMap", func(this object.Value, args ...object.Value) object.Value {
		l, callback, thisArg, errVal := arrayCallbackArgs("flatMap", this, args)
		if errVal != nil {
			return errVal
		}
		a, spErr := arraySpeciesCreate(l, 0)
		if spErr != nil {
			return spErr
		}
		if _, nerr := flattenIntoArrayGo(a, l, l.n, 0, 1, callback, thisArg); nerr != nil {
			return nerr
		}
		return a
	}))

	// ===== 迭代器方法 (ES6): 返回真正的迭代器对象 =====

	// newArrayLikeIterator 实现 CreateArrayIterator(O, kind) 对非 Array
	// 接收者的泛型路径（规范 sec-createarrayiterator / sec-%arrayiterator%.next）:
	// 每次 next 动态读 O.length 与 O[k] —— TypedArray（含 resizable buffer
	// 的 grow/shrink mid-iteration）、类数组对象、字符串包装对象由此覆盖。
	// 此前 keys/values/entries 只接受真 Array, 其余接收者一律 TypeError。
	newArrayLikeIterator := func(kind string, this object.Value) object.Value {
		if this == nil || isUndefinedValue(this) || isNullValue(this) {
			return thisTypeError("Array", kind, this)
		}
		obj := toObjectValue(this)
		i := int64(0)
		get := func(k int64) object.Value {
			if v, ok := obj.GetProperty(strconv.FormatInt(k, 10)); ok && v != nil {
				return v
			}
			return object.UndefinedSingleton
		}
		return &object.JSIterator{Name: "Array", NextFn: func() (object.Value, bool) {
			var n int64
			if lv, ok := obj.GetProperty("length"); ok && lv != nil {
				n = toLength(lv)
			}
			if i >= n {
				return object.UndefinedSingleton, true
			}
			k := i
			i++
			switch kind {
			case "keys":
				return object.NewInt(k), false
			case "entries":
				return object.NewArray([]object.Value{object.NewInt(k), get(k)}), false
			default:
				return get(k), false
			}
		}}
	}

	// keys(): 迭代索引
	p.SetBuiltinProperty("keys", object.NewBuiltinMethod("keys", func(this object.Value, args ...object.Value) object.Value {
		if arr, ok := this.(*object.Array); ok {
			return object.NewArrayIndexIterator(arr)
		}
		return newArrayLikeIterator("keys", this)
	}))

	// values(): 迭代元素
	p.SetBuiltinProperty("values", object.NewBuiltinMethod("values", func(this object.Value, args ...object.Value) object.Value {
		if arr, ok := this.(*object.Array); ok {
			return object.NewArrayIterator(arr)
		}
		return newArrayLikeIterator("values", this)
	}))

	// entries(): 迭代 [index, element] 对
	p.SetBuiltinProperty("entries", object.NewBuiltinMethod("entries", func(this object.Value, args ...object.Value) object.Value {
		if arr, ok := this.(*object.Array); ok {
			return object.NewArrayEntryIterator(arr)
		}
		return newArrayLikeIterator("entries", this)
	}))

	// ===== ES2023 findLast 系列 =====

	// findLast(callback, thisArg): 从后向前找第一个满足条件的元素
	p.SetBuiltinProperty("findLast", object.NewBuiltinMethod("findLast", func(this object.Value, args ...object.Value) object.Value {
		l, callback, thisArg, errVal := arrayCallbackArgs("findLast", this, args)
		if errVal != nil {
			return errVal
		}
		for i := l.n - 1; i >= 0; i-- {
			elem := l.get(i)
			if l.err != nil {
				return l.err
			}
			result := object.CallFunction(callback, thisArg,
				elem, object.NewInt(i), l.obj)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
			if result != nil && result.IsTruthy() {
				return elem
			}
		}
		return object.UndefinedSingleton
	}))

	// findLastIndex(callback, thisArg): 从后向前找第一个满足条件的索引
	p.SetBuiltinProperty("findLastIndex", object.NewBuiltinMethod("findLastIndex", func(this object.Value, args ...object.Value) object.Value {
		l, callback, thisArg, errVal := arrayCallbackArgs("findLastIndex", this, args)
		if errVal != nil {
			return errVal
		}
		for i := l.n - 1; i >= 0; i-- {
			ev := l.get(i)
			if l.err != nil {
				return l.err
			}
			result := object.CallFunction(callback, thisArg,
				ev, object.NewInt(i), l.obj)
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
			if result != nil && result.IsTruthy() {
				return object.NewInt(i)
			}
		}
		return object.NewInt(-1)
	}))

	// ===== ES2023 变更即拷贝 (change-by-copy) 方法 =====

	// toSorted(compareFn): sorted() 的新副本
	p.SetBuiltinProperty("toSorted", object.NewBuiltinMethod("toSorted", func(this object.Value, args ...object.Value) object.Value {
		// 规范 sec-array.prototype.tosorted 第 1 步: 先校验 compareFn 可调用性,
		// 再 ToObject(this) / LengthOfArrayLike。此前在 asArrayLike 里先读 length,
		// length getter 抛异常时会掩盖 comparefn-not-a-function 期望的 TypeError。
		if len(args) > 0 && !isUndefinedValue(args[0]) && !object.IsCallable(args[0]) {
			return object.NewTypeError("%s is not a function", toStr(args[0]))
		}
		l, errVal := asArrayLike("toSorted", this)
		if errVal != nil {
			return errVal
		}
		if errVal := arrayCreateLengthGuard(l.n); errVal != nil {
			return errVal
		}
		cp := make([]object.Value, l.n)
		for i := int64(0); i < l.n; i++ {
			if l.has(i) {
				cp[i] = l.get(i)
			} else {
				cp[i] = object.UndefinedSingleton
			}
		}
		return sortArrayValues(object.NewArray(cp), args)
	}))

	// toReversed(): reversed() 的新副本
	p.SetBuiltinProperty("toReversed", object.NewBuiltinMethod("toReversed", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("toReversed", this)
		if errVal != nil {
			return errVal
		}
		if errVal := arrayCreateLengthGuard(l.n); errVal != nil {
			return errVal
		}
		cp := make([]object.Value, l.n)
		for i := int64(0); i < l.n; i++ {
			cp[i] = l.get(l.n - 1 - i)
		}
		return object.NewArray(cp)
	}))

	// toSpliced(start, deleteCount, ...items): spliced() 的新副本
	p.SetBuiltinProperty("toSpliced", object.NewBuiltinMethod("toSpliced", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("toSpliced", this)
		if errVal != nil {
			return errVal
		}
		start, count := spliceArgs(int(l.n), args)
		// 规范 sec-array.prototype.tospliced: insertCount = max(len(args)-2, 0)。
		// 参数少于 2 个时插入项为空 —— 不能直接 args[2:]（slice 越界 panic）。
		var items []object.Value
		if len(args) >= 2 {
			items = args[2:]
		}
		// 步骤 12: newLen > 2^53-1 ⇒ TypeError。
		// 步骤 13: ArraySpeciesCreate(O, newLen) 内部 ArrayCreate ⇒
		// newLen > 2^32-1 (或超 Gox 密实上限) ⇒ RangeError。
		// 两处校验都必须在读任何索引属性之前, 否则 length-exceeding-*
		// 用例装在索引上的抛错 getter 会误报。
		newLen := l.n + int64(len(items)) - int64(count)
		if newLen > maxArrayLikeLen {
			return object.NewTypeError("Invalid array length")
		}
		if errVal := arrayCreateLengthGuard(newLen); errVal != nil {
			return errVal
		}
		cp := make([]object.Value, 0, int(l.n)+len(items))
		for i := 0; i < start; i++ {
			cp = append(cp, l.get(int64(i)))
		}
		cp = append(cp, items...)
		for i := start + count; i < int(l.n); i++ {
			cp = append(cp, l.get(int64(i)))
		}
		return object.NewArray(cp)
	}))

	// with(index, value): 替换单个元素的新副本
	p.SetBuiltinProperty("with", object.NewBuiltinMethod("with", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("with", this)
		if errVal != nil {
			return errVal
		}
		if errVal := arrayCreateLengthGuard(l.n); errVal != nil {
			return errVal
		}
		if len(args) == 0 {
			return object.NewRangeError("Array.prototype.with: index is required")
		}
		idx := int(toFloat(args[0]))
		if idx < 0 {
			idx += int(l.n)
		}
		if idx < 0 || idx >= int(l.n) {
			return object.NewRangeError("Array.prototype.with: invalid index %d", idx)
		}
		cp := make([]object.Value, l.n)
		for i := int64(0); i < l.n; i++ {
			cp[i] = l.get(i)
		}
		var val object.Value = object.UndefinedSingleton
		if len(args) > 1 {
			val = args[1]
		}
		cp[idx] = val
		return object.NewArray(cp)
	}))

	// reverse(): 反转数组 (原地修改并返回自身)
	p.SetBuiltinProperty("reverse", object.NewBuiltinMethod("reverse", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("reverse", this)
		if errVal != nil {
			return errVal
		}
		if mv := l.checkMutable(); mv != nil {
			return mv
		}
		n := l.n
		for i := int64(0); i < n/2; i++ {
			j := n - 1 - i
			loHas, hiHas := l.has(i), l.has(j)
			lo, hi := l.get(i), l.get(j)
			// getter 抛错 (StopReverse 等) 经回调桥记入 l.err, 必须立即中止,
			// 否则 2^53 长度的接收者会空转数十亿次触发执行超时
			// (length-exceeding-integer-limit-with-object/proxy 族)。
			if l.err != nil {
				return l.err
			}
			if hiHas {
				l.set(i, hi)
			} else if o, ok := l.obj.(*object.Object); ok && l.arr == nil {
				o.DeleteProperty(arrayIndexKey(i))
			}
			if loHas {
				l.set(j, lo)
			} else if o, ok := l.obj.(*object.Object); ok && l.arr == nil {
				o.DeleteProperty(arrayIndexKey(j))
			}
		}
		return l.obj
	}))

	// sort(compareFn): 排序数组 (原地修改并返回自身)
	p.SetBuiltinProperty("sort", object.NewBuiltinMethod("sort", func(this object.Value, args ...object.Value) object.Value {
		// 规范 sec-array.prototype.sort 第 2 步: IsCallable(comparefn)
		// 必须在 ToObject/读 length **之前** 观察 —— comparefn 非函数/非
		// undefined 时立即抛 TypeError, 不得触发 this.length 的 getter
		// (comparefn-nonfunction-call-throws 族)。
		var compareFn object.Value
		if len(args) > 0 && !isUndefinedValue(args[0]) {
			if !object.IsCallable(args[0]) {
				return object.NewTypeError("%s is not a function", toStr(args[0]))
			}
			compareFn = args[0]
		}
		l, errVal := asArrayLike("sort", this)
		if errVal != nil {
			return errVal
		}
		return specSort(l, compareFn)
	}))

	// toString(): 数组转字符串 (等价于无参 join)。
	// 注意: %TypedArray%.prototype.toString 与本方法是**同一函数对象**
	// (规范 22.2.3.28, B8 rm4Zcc 换用后) —— TA 接收者必须先委托
	// ValidateTypedArray 语义的 join, 分离/越界抛 TypeError
	// (TypedArray/prototype/toString/detached-buffer 族); 走下面
	// asArrayLike 的普通路径会把分离数组读成全 undefined 不抛。
	p.SetBuiltinProperty("toString", object.NewBuiltinMethod("toString", func(this object.Value, args ...object.Value) object.Value {
		if ta, ok := this.(*object.TypedArray); ok {
			if v, found := object.CallTypedArrayMethod(ta, "join", args); found {
				return v
			}
		}
		// 规范 Array.prototype.toString (23.1.3.30):
		//   1. array = ? ToObject(this)
		//   2. func = ? Get(array, "join")
		//   3. func 不可调用 → 退到 %Object.prototype.toString%.call(array)
		//   4. 否则 Return ? Call(func, array)
		// 此前不看 join、恒按数组遍历拼串: 对 true/Date/Proxy/Map 等非数组
		// 接收者返回的是 "" 而不是 "[object Tag]", 且 join 被覆盖/删除时
		// 行为也不对 (toString/call-with-boolean、non-callable-join-string-tag 族)。
		o, errVal := thisToObject(this)
		if errVal != nil {
			return errVal
		}
		fn, found, gerr := getPropWithReceiver(o, "join", o)
		if gerr != nil {
			return gerr
		}
		if !found || fn == nil || !object.IsCallable(fn) {
			s, e := objectPrototypeStringOf(o)
			if e != nil {
				return e
			}
			return object.NewString(s)
		}
		return object.CallFunction(fn, o, args...)
	}))

	// toLocaleString(): 规范 23.1.3.32 —— 逐元素
	// ToString(Invoke(element, "toLocaleString")), null/undefined 计空串,
	// 分隔符为宿主 locale 定义 (本运行时无 Intl, 取 ",")。
	// 此前该方法完全缺失, 属性查找穿透到 Object.prototype.toLocaleString,
	// 后者对数组调 toString() 得到 "[object Array]" —— 于是依赖
	// `["",""].toLocaleString()` 取分隔符的用例 (如 TypedArray 的
	// toLocaleString {BigInt,Float} 系列) 全部失败。
	p.SetBuiltinProperty("toLocaleString", object.NewBuiltinMethod("toLocaleString", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("toLocaleString", this)
		if errVal != nil {
			return errVal
		}
		parts := make([]string, 0, l.n)
		for i := int64(0); i < l.n; i++ {
			e := l.get(i)
			if l.err != nil {
				return l.err
			}
			if e == nil || isUndefinedValue(e) || isNullValue(e) {
				parts = append(parts, "")
				continue
			}
			m, found := e.GetProperty("toLocaleString")
			if !found || !object.IsCallable(m) {
				parts = append(parts, toStr(e))
				continue
			}
			r := object.CallFunction(m, e)
			if ev := object.TakeCallbackErrorValue(); ev != object.UndefinedSingleton {
				return ev
			}
			parts = append(parts, toStr(r))
		}
		return object.NewString(strings.Join(parts, ","))
	}))

	// at(index): 返回指定索引处的元素，支持负索引 (-1 表示最后一个)
	p.SetBuiltinProperty("at", object.NewBuiltinMethod("at", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("at", this)
		if errVal != nil {
			return errVal
		}
		idx := int64(0)
		if len(args) > 0 {
			// at(index) 的 index 走 ToIntegerOrInfinity: Symbol 抛 TypeError
			// (index-non-numeric-argument-tointeger-invalid)。
			var ierr object.Value
			idx, ierr = specIndex(args[0])
			if ierr != nil {
				return ierr
			}
		}
		if idx < 0 {
			idx = l.n + idx
		}
		if idx < 0 || idx >= l.n {
			return object.UndefinedSingleton
		}
		v := l.get(idx)
		if l.err != nil {
			return l.err
		}
		return v
	}))

	// fill(value, start, end): 用固定值填充数组的一部分
	p.SetBuiltinProperty("fill", object.NewBuiltinMethod("fill", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("fill", this)
		if errVal != nil {
			return errVal
		}
		if mv := l.checkMutable(); mv != nil {
			return mv
		}
		n := int(l.n)
		val := object.Value(object.UndefinedSingleton)
		if len(args) > 0 {
			val = args[0]
		}
		start := 0
		end := n
		if len(args) > 1 {
			var serr object.Value
			start, serr = specIndexClamp(args[1], n)
			if serr != nil {
				return serr
			}
		}
		if len(args) > 2 {
			var eerr object.Value
			end, eerr = specIndexClamp(args[2], n)
			if eerr != nil {
				return eerr
			}
		}
		for i := start; i < end; i++ {
			l.set(int64(i), val)
		}
		return l.obj
	}))

	// copyWithin(target, start, end): 数组内部复制
	p.SetBuiltinProperty("copyWithin", object.NewBuiltinMethod("copyWithin", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("copyWithin", this)
		if errVal != nil {
			return errVal
		}
		if mv := l.checkMutable(); mv != nil {
			return mv
		}
		n := int(l.n)
		// 注意: 不能因 n == 0 早退 —— 规范 sec-array.prototype.copywithin
		// 第 8-11 步对 target/start/end 的 ToInteger 无条件执行, 空数组上
		// 带毒 valueOf 的参数仍必须抛 abrupt (return-abrupt-from-* 族)。
		if len(args) < 1 {
			return l.obj
		}
		// 规范: every / target / start / end 依次 ToIntegerOrInfinity, 任一步
		// abrupt (Symbol / 带毒 valueOf) 都必须在任何写入前抛出。
		var terr object.Value
		target, terr := specIndexClamp(args[0], n)
		if terr != nil {
			return terr
		}
		start := 0
		end := n
		if len(args) > 1 {
			var serr object.Value
			start, serr = specIndexClamp(args[1], n)
			if serr != nil {
				return serr
			}
		}
		if len(args) > 2 && !isUndefinedValue(args[2]) {
			// 规范第 11 步: end 为 undefined 时 relativeEnd = len —— 与
			// "未传参"同义, 不得走 ToInteger(把区间清空, undefined-end.js)。
			var eerr object.Value
			end, eerr = specIndexClamp(args[2], n)
			if eerr != nil {
				return eerr
			}
		}
		if target >= n || start >= n || start >= end {
			return l.obj
		}
		count := end - start
		if target+count > n {
			count = n - target
		}
		// 与目标重叠时按方向拷贝，避免覆盖未读的源。
		// 规范 sec-array.prototype.copywithin 逐位走 HasProperty → Get →
		// Set(..., true) / DeletePropertyOrThrow —— has/get 的陷阱投掷记入
		// l.err, set/delete 的失败 (冻结/只读/代理陷阱) 直接返回错误值。
		// 此前批量读写且从不查错, abrupt completion 全部被吞
		// (return-abrupt-from-* 族)。
		copyBit := func(i int64) object.Value {
			from := int64(start) + i
			to := int64(target) + i
			if l.has(from) {
				if l.err != nil {
					return l.err
				}
				v := l.get(from)
				if l.err != nil {
					return l.err
				}
				return l.setOrThrow(to, v)
			}
			if l.err != nil {
				return l.err
			}
			return l.deleteOrThrow(to)
		}
		if start < target && target < start+count {
			for i := count - 1; i >= 0; i-- {
				if err := copyBit(int64(i)); err != nil {
					return err
				}
			}
		} else {
			for i := 0; i < count; i++ {
				if err := copyBit(int64(i)); err != nil {
					return err
				}
			}
		}
		return l.obj
	}))

	// lastIndexOf(item, fromIndex): 从后向前查找 (SameValueZero，支持 NaN)
	p.SetBuiltinProperty("lastIndexOf", object.NewBuiltinMethod("lastIndexOf", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("lastIndexOf", this)
		if errVal != nil {
			return errVal
		}
		// 缺省 searchElement 即 undefined (同 indexOf)。
		var target object.Value = object.UndefinedSingleton
		if len(args) > 0 {
			target = args[0]
		}
		n := int(l.n)
		// 同 indexOf: len = 0 先返回 -1, 早于 fromIndex 的 ToIntegerOrInfinity。
		if n == 0 {
			return object.NewNumber(-1)
		}
		fromIdx := n - 1
		if len(args) > 1 {
			// 同 indexOf: fromIndex 走 ToIntegerOrInfinity (对象先 ToPrimitive)。
			f, ferr := toIntegerOrInfinity(args[1])
			if ferr != nil {
				return ferr
			}
			if f < 0 {
				fromIdx = n + int(f)
			} else if f < int64(n) {
				fromIdx = int(f)
			}
			// f >= n 时保持默认 n-1
		}
		if fromIdx >= n {
			fromIdx = n - 1
		}
		if fromIdx < 0 {
			return object.NewNumber(-1)
		}
		for i := fromIdx; i >= 0; i-- {
			if l.err != nil {
				return l.err
			}
			if l.has(int64(i)) && strictEqualValues(l.get(int64(i)), target) {
				return object.NewNumber(float64(i))
			}
		}
		return object.NewNumber(-1)
	}))

	// flat([depth]): 规范 sec-array.prototype.flat。
	//   1. O = ToObject(this); 2. sourceLen = LengthOfArrayLike(O)
	//   3. depthNum = 1; depth 不为 undefined 时 ToIntegerOrInfinity(depth)
	//   5. depthNum < 0 → 0
	//   6. A = ArraySpeciesCreate(O, 0)
	//   7. FlattenIntoArray(A, O, sourceLen, 0, depthNum)
	// 此前忽略 species (non-object-ctor-throws 族)、depth 显式 undefined 当作
	// NaN→0 (non-numeric-depth-should-not-throw)、Symbol/空原型对象不抛错
	// (symbol-object-create-null-depth-throws)。CreateDataPropertyOrThrow 失败
	// 需 TypeError (target-array-non-extensible 族)。
	p.SetBuiltinProperty("flat", object.NewBuiltinMethod("flat", func(this object.Value, args ...object.Value) object.Value {
		l, errVal := asArrayLike("flat", this)
		if errVal != nil {
			return errVal
		}
		depth := int64(1)
		if len(args) > 0 && !isUndefinedValue(args[0]) {
			switch args[0].(type) {
			case *object.Symbol:
				return object.NewTypeError("Cannot convert a Symbol value to a number")
			case *object.BigInt:
				return object.NewTypeError("Cannot convert a BigInt value to a number")
			}
			d, derr := toIntegerOrInfinity(args[0])
			if derr != nil {
				return derr
			}
			if thrown := callbackThrown(); thrown != nil {
				return thrown
			}
			depth = d
			if depth < 0 {
				depth = 0
			}
		}
		a, spErr := arraySpeciesCreate(l, 0)
		if spErr != nil {
			return spErr
		}
		if _, nerr := flattenIntoArrayGo(a, l, l.n, 0, depth, nil, nil); nerr != nil {
			return nerr
		}
		return a
	}))

	// 按规范标注各方法的 length（形参个数）。propertyHelper 的 length.js
	// 用例会逐一校验该值。
	for name, ln := range map[string]int{
		"at": 1, "concat": 1, "copyWithin": 2, "every": 1, "fill": 1,
		"filter": 1, "find": 1, "findIndex": 1, "findLast": 1,
		"findLastIndex": 1, "flatMap": 1, "forEach": 1, "includes": 1,
		"indexOf": 1, "join": 1, "lastIndexOf": 1, "map": 1, "push": 1,
		"reduce": 1, "reduceRight": 1, "slice": 2, "some": 1, "sort": 1,
		"splice": 2, "toSpliced": 2, "toSorted": 1, "unshift": 1, "with": 2,
	} {
		if v, ok := p.GetProperty(name); ok {
			if bm, isBM := v.(*object.BuiltinMethod); isBM {
				bm.Length = ln
			}
		}
	}

	// 规范 22.1.3.32 Array.prototype [ @@unscopables ]:
	// 初始值是原型为 null 的对象，逐项 CreateDataProperty(list, name, true)
	// (writable/enumerable/configurable 全 true)。属性本身为
	// { writable: false, enumerable: false, configurable: true }。
	// 注意 "with" 不在列表内 (change-array-by-copy 用例显式校验)。
	unscopables := object.NewObjectWithProto(object.NullSingleton)
	for _, name := range []string{
		"at", "copyWithin", "entries", "fill", "find", "findIndex",
		"findLast", "findLastIndex", "flat", "flatMap", "includes",
		"keys", "toReversed", "toSorted", "toSpliced", "values",
	} {
		unscopables.Properties[name] = object.DataProperty(object.TrueSingleton)
	}
	p.SetBuiltinSymbolProperty(object.GetGlobalSymbol("Symbol.unscopables"), unscopables)

	return p
}

// isConcatSpreadable 实现规范的 IsConcatSpreadable(O):
// 非对象不可展开; @@isConcatSpreadable 优先, 缺省按 IsArray。
func isConcatSpreadable(v object.Value) (bool, object.Value) {
	if !isObjectLike(v) {
		return false, nil
	}
	// proxy 的 @@isConcatSpreadable 读取必须经 get trap (规范 Get(O, P)):
	// trap 可在读取中撤销代理 (惰性 revoke), 随后的缺省 IsArray 须对
	// revoked proxy 抛 TypeError —— 直接走静态描述符链查会绕过 trap,
	// 撤销永远不发生 (is-concat-spreadable-is-array-proxy-revoked.js,
	// T5 r8dXes)。
	if p, isProxy := v.(*object.Proxy); isProxy {
		sv, _, thrown := object.ProxyGetSymbolThroughTrap(p, object.GetGlobalSymbol("Symbol.isConcatSpreadable"))
		if thrown != nil {
			return false, thrown
		}
		if sv != nil && !isUndefinedValue(sv) {
			return sv.IsTruthy(), nil
		}
		// 缺省 IsArray: revoked proxy 在此抛 TypeError (trap 内撤销生效)。
		return isArrayValueOrThrow(v)
	}
	if desc, found := object.LookupSymbolPropertyDescriptorChain(v, object.GetGlobalSymbol("Symbol.isConcatSpreadable")); found {
		var sv object.Value
		if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
			if acc.Getter != nil && object.IsCallable(acc.Getter) {
				sv = object.CallFunction(acc.Getter, v)
				if t := callbackThrown(); t != nil {
					return false, t
				}
			}
		} else {
			sv = desc.Value
		}
		if sv != nil && !isUndefinedValue(sv) {
			return sv.IsTruthy(), nil
		}
	}
	// 缺省 IsArray: Proxy 透过 target 判定, revoked proxy 抛 TypeError
	// (Array/prototype/concat/create-revoked-proxy.js, T5 r8dXes)。
	return isArrayValueOrThrow(v)
}

// isConstructorValue 判断值是否为构造器 (规范的 IsConstructor)。
// 内建构造器 (Array/Object/String/...) 在 Gox 里是 *BuiltinFunction,
// object.IsConstructor 已按 NotConstructable 标记区分; Proxy 一律视为
// 可构造 (target 决定, 这里放宽)。
func isConstructorValue(v object.Value) bool {
	return object.IsConstructor(v)
}

// isObjectLike 判断值是否为规范意义上的"对象" (Type(V) is Object)。
// 统一委托给 object.IsObjectValue —— 此前这里是手写类型白名单, 漏掉了
// *TypedArray / *RegExp / Temporal 实例等, 导致:
//   - isConcatSpreadable 把带 @@isConcatSpreadable=true 的 TypedArray/RegExp
//     误判为原始值, 整条 @@isConcatSpreadable 分支被跳过;
//   - ArraySpeciesCreate 把 TypedArray 构造器/species 结果误判为非对象。
//
// object.IsObjectValue 是与 instanceof 同源的完整对象判定 (含 Temporal exotic),
// 四个调用点 (isConcatSpreadable / ArraySpeciesCreate×2 / species 结果校验)
// 的规范语义都是 "Type is Object", 换成它既能补齐漏判又不改变既有命中集。
func isObjectLike(v object.Value) bool {
	return object.IsObjectValue(v)
}

// setIndexValue 实现 CreateDataPropertyOrThrow(A, Pk, V) (规范 sec-createdataproperty)。
//
// 与 setIndexValueOrErr 的区别: 该方法吞掉失败 (返回 nil), 仅供"失败也无所谓"
// 的宽松调用点使用。规范里 concat/map/filter/slice/flatMap 等创建结果对象
// 一律用 OrThrow 版本 —— 结果对象不可扩展 (species 构造器 preventExtensions)
// 或索引位是不可配置访问器时必须抛 TypeError (target-array-non-extensible /
// target-array-with-non-configurable-property 族)。
func setIndexValue(a object.Value, i int64, v object.Value) {
	setIndexValueOrErr(a, i, v)
}

// setIndexValueOrErr 实现 CreateDataPropertyOrThrow 并返回失败时的 TypeError。
//
// CreateDataProperty 的定义 (7.3.4):
//  1. Let newDesc be the PropertyDescriptor { [[Value]]: V, [[Writable]]: true,
//     [[Enumerable]]: true, [[Configurable]]: true }.
//  2. Return ? O.[[DefineOwnProperty]](P, newDesc).
//
// 因此它是 **DefineOwnProperty** 语义: 绕过 setter, 且已存在且不可配置的
// 属性无法被重新定义 ⇒ 失败 ⇒ OrThrow 抛 TypeError。新索引还要过
// [[Extensible]]。这里按 *Array / *Object / 其它 三类分别落地。
func setIndexValueOrErr(a object.Value, i int64, v object.Value) object.Value {
	// Proxy: CreateDataProperty 走 [[DefineOwnProperty]] → defineProperty trap
	// (trap 返回 falsy 视为定义失败 → OrThrow 抛 TypeError)。
	if p, ok := a.(*object.Proxy); ok {
		res, handled, errv := proxyTrapDispatch(p, "defineProperty", object.NewString(arrayIndexKey(i)), fromAsyncDataDesc(v))
		if errv != nil {
			return errv
		}
		if handled {
			if !object.IsTruthyValue(res) {
				return object.NewTypeError("Cannot define property %s", arrayIndexKey(i))
			}
			return nil
		}
		a = innermostTargetOf(p)
	}
	switch target := a.(type) {
	case *object.Array:
		key := arrayIndexKey(i)
		if !target.IsExtensible() && int64(len(target.Elements)) <= i {
			return object.NewTypeError("Cannot define property %s, object is not extensible", key)
		}
		// 已显式定义过的索引: 不可配置 ⇒ DefineOwnProperty 失败。
		if d, ok := target.OwnDescriptor(key); ok && !d.Configurable {
			return object.NewTypeError("Cannot redefine property: %s", key)
		}
		// 已有显式描述符 (defineProperty 定义的 writable:false / enumerable:false
		// / 访问器): CreateDataProperty 必须用全新 {w:true,e:true,c:true} 覆盖,
		// 否则 Elements 改写而 PropDescs 仍读旧属性 —— target-array-with-
		// non-writable-property 族 (map/filter/slice/splice) 即此。
		if d, ok := target.PropDescs[key]; ok && !d.Deleted {
			if !d.Configurable {
				return object.NewTypeError("Cannot redefine property: %s", key)
			}
			target.DefineOwn(key, object.DataProperty(v))
			return nil
		}
		for int64(len(target.Elements)) <= i {
			target.Elements = append(target.Elements, nil)
		}
		target.Elements[i] = v
		return nil
	case *object.Object:
		key := arrayIndexKey(i)
		// CreateDataProperty 的新描述符是 {w:true,e:true,c:true}: 既有属性
		// 若 configurable=false, 无法把 [[Configurable]] 改成 true ⇒
		// ValidateAndApplyPropertyDescriptor 直接拒绝 (即使值相同、可写),
		// CreateDataPropertyOrThrow 抛 TypeError。
		if d, ok := target.Properties[key]; ok {
			if !d.Configurable {
				return object.NewTypeError("Cannot redefine property: %s", key)
			}
		} else if !target.IsExtensible() {
			return object.NewTypeError("Cannot add property %s, object is not extensible", key)
		}
		target.DefineOwnProperty(key, object.DataProperty(v))
		return nil
	}
	// 其它宿主对象 / Proxy: 走普通 Set 通道, 无法精确判定失败, 保持既有行为。
	a.SetProperty(arrayIndexKey(i), v)
	return nil
}

// arraySpeciesCreate 实现规范的 ArraySpeciesCreate(O, length)。
// O 非数组时直接默认建数组; 否则读 O.constructor 与 @@species 决定构造器:
//   - constructor 为 undefined / @@species 为 null 或 undefined → 默认数组
//   - constructor 不是对象 / @@species 不可构造 → TypeError
//   - constructor / @@species 的 getter 抛错 → 原样传播
//
// 返回 (结果对象, 错误值); 错误非 nil 时调用方应直接返回它。
func arraySpeciesCreate(l *arrayLike, length int64) (object.Value, object.Value) {
	// 规范 ArrayCreate (9.4.2.2): length > 2^32-1 → RangeError
	// (create-non-array-invalid-len 族)。另外 Gox 数组是 Elements 密实表示,
	// 超过 MaxDenseArrayElements 的结果数组无法物化 (没有稀疏数组),
	// 同样如实报 RangeError 快失败, 而不是 make 亿级切片吃爆内存挂死。
	if length > 4294967295 || length > object.MaxDenseArrayElements {
		return nil, object.NewRangeError("Invalid array length")
	}
	mk := func() object.Value {
		return object.NewArray(make([]object.Value, length))
	}
	// 规范的 IsArray(O): Proxy 透过 target 判定 —— 仅凭 l.arr != nil
	// 会把 "Proxy 包数组" 的接收者误判为非数组, 跳过 species 查找
	// (create-proxy / is-concat-spreadable-proxy 族)。
	// revoked proxy 必须在此抛 TypeError (create-revoked-proxy 族:
	// splice/slice/filter/map/concat 的 ArraySpeciesCreate 步骤, T5 r8dXes);
	// 此前 isArrayValue 把 revoked 静默当非数组吞掉。
	if isArray, iaErr := isArrayValueOrThrow(l.obj); iaErr != nil {
		return nil, iaErr
	} else if !isArray {
		return mk(), nil
	}
	c, _ := l.obj.GetProperty("constructor")
	if t := callbackThrown(); t != nil {
		return nil, t
	}
	// 规范 ArraySpeciesCreate 第 6 步: IsConstructor(C) 为真时算
	// GetFunctionRealm(C); 若与当前 realm 不同且 SameValue(C, 该 realm 的
	// %Array%) 为真, 则 C 归为 undefined (回落到当前 realm 的 ArrayCreate)。
	if isConstructorValue(c) {
		if bf, ok := c.(*object.BuiltinFunction); ok && bf.Name == "Array" &&
			bf.Realm != object.CurrentRealm() {
			return mk(), nil
		}
	}
	// 规范 ArraySpeciesCreate 6~9 步:
	//   6. If IsConstructor(C) is true: (跨 realm 的 %Array% 视为 undefined)
	//   7. If Type(C) is Object: C = Get(C, @@species); null → undefined
	//   8. If C is undefined, return ArrayCreate(length)
	//   9. If IsConstructor(C) is false, throw TypeError
	// 注意 7 的判据是 "是对象" (create-species 族用 {}[@@species]=Ctor),
	// 而 9 才要求构造器 —— 故 constructor 为原始值 (1/'s'/true) 时必然
	// 在 9 抛 TypeError (create-ctor-non-object 族)。
	if !isUndefinedValue(c) && !isNullValue(c) && !isObjectLike(c) {
		return nil, object.NewTypeError("%s is not a constructor", toStr(c))
	}
	if isObjectLike(c) {
		sVal := object.Value(object.UndefinedSingleton)
		if desc, found := object.LookupSymbolPropertyDescriptorChain(c, object.GetGlobalSymbol("Symbol.species")); found {
			if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
				if acc.Getter != nil && object.IsCallable(acc.Getter) {
					sVal = object.CallFunction(acc.Getter, c)
					if t := callbackThrown(); t != nil {
						return nil, t
					}
				}
			} else if desc.Value != nil {
				sVal = desc.Value
			}
		}
		// 规范 7.b: Type(C) 是对象且 @@species 取到 null 时, C 归一为
		// undefined → 第 8 步直接 ArrayCreate (create-species-null 族)。
		// 注意这与 "constructor 本身就是 null" 不同 —— 后者不走 7, 而是
		// 落到第 9 步的 IsConstructor(null)=false 抛 TypeError
		// (create-ctor-non-object 的 null 用例)。
		if sVal == nil || isNullValue(sVal) {
			return mk(), nil
		}
		c = sVal
	}
	// 步骤 8/9: C 为 undefined → 默认数组; 否则 (含 constructor===null) 必须
	// 是构造器, 否则抛 TypeError。
	if c == nil || isUndefinedValue(c) {
		return mk(), nil
	}
	if !isConstructorValue(c) {
		return nil, object.NewTypeError("%s is not a constructor", toStr(c))
	}
	sVal := c
	r := object.ConstructFunction(sVal, object.NewInt(length))
	if t := callbackThrown(); t != nil {
		return nil, t
	}
	if r == nil || !isObjectLike(r) {
		return nil, object.NewTypeError("species constructor did not return an object")
	}
	return r, nil
}

// specSort 是 Array.prototype.sort 的规范路径, 对真实数组与类数组对象
// 一视同仁: 全程经 Get/Set/Delete 访问属性 (支持访问器), 且按规范处理
// 洞与 undefined。
//
// 规范语义 (sec-array.prototype.sort / SortCompare):
//   - 先把 undefined 元素与"洞"一同排到最后, 再做稳定排序;
//   - 排序用 SortCompare: 有 comparefn 时直接调用 (返回 <0 视为前);
//     无 comparefn 时把两侧转字符串按码元序比较, undefined 恒排后。
//
// 之前对真实数组直接 sort.SliceStable(Elements, ...): 绕过访问器、把 nil
// 洞当成 undefined、且自定义比较器下不把 undefined 挪到末尾 ——
// precise-* / S15.4.4.11_* 族即因此失败。
// specSetForSort 实现规范 sec-array.prototype.sort 回写所需的 [[Set]](O, Pk, V, true)。
//
// precise-* 族的根源：回写必须走完整 [[Set]] 语义 —— 自有访问器与原型链上的
// 访问器 setter 都要被调用，且原型链只有 setter 时不得在自身新建属性。
// *object.Array.SetProperty 只查自有 PropDescs 不查原型链，故这里显式分担；
// 普通 *object.Object.SetProperty 已是完整 [[Set]]，直接委托即可。
//
// 返回回调抛出的 JS 错误值（nil 表示成功，或非严格模式下的静默失败）。
func specSetForSort(obj object.Value, key string, val object.Value) object.Value {
	if arr, ok := obj.(*object.Array); ok {
		if d, exists := arr.OwnDescriptor(key); exists {
			if acc, isAcc := d.Value.(*object.Accessor); isAcc {
				if acc.Setter != nil && object.IsCallable(acc.Setter) {
					object.CallFunction(acc.Setter, arr, val)
					return callbackThrown()
				}
				return object.NewTypeError("Cannot set property %s of object which has only a getter", key)
			}
			if !d.Writable {
				return object.NewTypeError("Cannot assign to read only property %s of object", key)
			}
			arr.SetProperty(key, val)
			return callbackThrown()
		}
		// 自有属性缺失: 查原型链上的访问器 setter / 不可写数据属性。
		if d, found := object.LookupProtoDescriptor(obj, key); found {
			if acc, isAcc := d.Value.(*object.Accessor); isAcc {
				if acc.Setter != nil && object.IsCallable(acc.Setter) {
					object.CallFunction(acc.Setter, obj, val)
					return callbackThrown()
				}
				return object.NewTypeError("Cannot set property %s of object which has only a getter", key)
			}
			if !d.Writable {
				return object.NewTypeError("Cannot assign to read only property %s of object", key)
			}
		}
		arr.SetProperty(key, val)
		return callbackThrown()
	}
	obj.SetProperty(key, val)
	return callbackThrown()
}

func specSort(l *arrayLike, compareFn object.Value) object.Value {
	n := int(l.n)
	// 规范 sec-array.prototype.sort 第 4 步: length ≤ 1 直接返回 obj,
	// 不得读/写任何索引 (precise-length-1-no-access)。
	if n <= 1 {
		return l.obj
	}
	// 写索引的检查延后到确认 length > 1: 空/单元素接收者 (含 String 包装)
	// 不写任何索引, 不该被 checkMutable 误伤 (call-with-primitive)。
	if mv := l.checkMutable(); mv != nil {
		return mv
	}

	// 步骤 1 (SortIndexedProperties): 只收集"存在"的属性值 (洞跳过),
	// undefined 作为真实值保留。getter 引发的副作用 (增删元素/改 length)
	// 在此阶段自然发生; l.n 是进入时的 length 快照, 后续回写仍按它遍历。
	//
	// 存在性判定必须避免 getter 副作用: 规范 HasProperty(O,Pk) 不调用 getter,
	// 而 l.has 对数组走 arr.Has → 原型链用 GetProperty 会触发 getter, 导致
	// precise-prototype-accessors / comparefn-throws 的 getter 被读两次。
	// 用自有描述符 + 原型链描述符 (均只读描述符) 判定存在性。
	presentAt := func(i int64) bool {
		key := arrayIndexKey(i)
		if _, ok := l.ownDescriptor(key); ok {
			return true
		}
		if _, found := object.LookupProtoDescriptor(l.obj, key); found {
			return true
		}
		return false
	}
	items := make([]object.Value, 0, n)
	for k := 0; k < n; k++ {
		if presentAt(int64(k)) {
			v := l.get(int64(k))
			if l.err != nil {
				return l.err
			}
			items = append(items, v)
		}
	}

	var sortThrown object.Value
	less := func(a, b object.Value) bool {
		if sortThrown != nil {
			return false
		}
		// SortCompare: undefined 恒排末尾且不交给 comparefn (与原实现
		// "剔除 undefined 后排序" 的行为一致, 保证 comparefn 只见真实值)。
		au := isUndefinedValue(a)
		bu := isUndefinedValue(b)
		if au || bu {
			return !au && bu
		}
		var r float64
		if compareFn != nil {
			rv := object.CallFunction(compareFn, object.UndefinedSingleton, a, b)
			if thrown := callbackThrown(); thrown != nil {
				sortThrown = thrown
				return false
			}
			r = toFloat(rv)
			if math.IsNaN(r) {
				r = 0
			}
		} else {
			as := sortKeyString(a)
			bs := sortKeyString(b)
			switch {
			case as < bs:
				r = -1
			case as > bs:
				r = 1
			}
		}
		return r < 0
	}
	sort.SliceStable(items, func(i, j int) bool { return less(items[i], items[j]) })
	if sortThrown != nil {
		return sortThrown
	}

	// 步骤 2 (压缩回写): k < itemCount 走 [[Set]] 写回排序值 (触发访问器);
	// 其余索引走 DeletePropertyOrThrow —— 真正删除多余槽位成为洞。
	itemCount := len(items)
	for k := 0; k < n; k++ {
		key := arrayIndexKey(int64(k))
		if k < itemCount {
			if thrown := specSetForSort(l.obj, key, items[k]); thrown != nil {
				return thrown
			}
		} else if thrown := l.deleteOrThrow(int64(k)); thrown != nil {
			return thrown
		}
	}
	return l.obj
}

// genericSort 是 sort 作用于非数组类对象时的规范路径:
// 读出 → 排序 → 经 Set 写回（洞集中到末尾并按规范删除多余索引）。
func genericSort(l *arrayLike, args []object.Value) object.Value {
	var compareFn object.Value
	if len(args) > 0 && !isUndefinedValue(args[0]) {
		if !object.IsCallable(args[0]) {
			return object.NewTypeError("%s is not a function", toStr(args[0]))
		}
		compareFn = args[0]
	}
	// 收集存在元素的值（洞不参与排序，规范把洞移到末尾并删除）
	vals := make([]object.Value, 0, l.n)
	for i := int64(0); i < l.n; i++ {
		if l.has(i) {
			vals = append(vals, l.get(i))
		}
		if l.err != nil {
			return l.err
		}
	}
	var sortThrown object.Value
	less := func(a, b object.Value) bool {
		if sortThrown != nil {
			return false
		}
		if compareFn != nil {
			if isUndefinedValue(a) || isUndefinedValue(b) {
				return !isUndefinedValue(a) && isUndefinedValue(b)
			}
			r := object.CallFunction(compareFn, object.UndefinedSingleton, a, b)
			if thrown := callbackThrown(); thrown != nil {
				sortThrown = thrown
				return false
			}
			return toFloat(r) < 0
		}
		return defaultSortLess(a, b)
	}
	sort.SliceStable(vals, func(i, j int) bool { return less(vals[i], vals[j]) })
	if sortThrown != nil {
		return sortThrown
	}
	// undefined 排到存在元素之后
	idx := int64(0)
	for _, v := range vals {
		if isUndefinedValue(v) {
			continue
		}
		l.set(idx, v)
		idx++
	}
	undefCount := int64(0)
	for _, v := range vals {
		if isUndefinedValue(v) {
			undefCount++
		}
	}
	for i := int64(0); i < undefCount; i++ {
		l.set(idx+i, object.UndefinedSingleton)
	}
	idx += undefCount
	if o, ok := l.obj.(*object.Object); ok {
		for i := idx; i < l.n; i++ {
			o.DeleteProperty(arrayIndexKey(i))
		}
	}
	return l.obj
}

// genericSplice 是 splice 作用于非数组类对象时的规范路径:
// 全部经 Get/Set/Delete 属性操作，支持 {length:n, 0:..., 1:...} 类数组。
func genericSplice(l *arrayLike, args []object.Value) object.Value {
	length := l.n
	if len(args) == 0 {
		if lerr := l.setLenOrThrow(length); lerr != nil {
			return lerr
		}
		return object.NewArray([]object.Value{})
	}
	start := clampIndex(toInt(args[0]), int(length))
	var deleteCount int
	var items []object.Value
	if len(args) == 1 {
		deleteCount = int(length) - start
	} else {
		deleteCount = int(toInt(args[1]))
		if deleteCount < 0 {
			deleteCount = 0
		}
		if deleteCount > int(length)-start {
			deleteCount = int(length) - start
		}
		items = args[2:]
	}
	deletedArr, spErr := arraySpeciesCreate(l, int64(deleteCount))
	if spErr != nil {
		return spErr
	}
	for i := 0; i < deleteCount; i++ {
		if l.has(int64(start + i)) {
			if derr := setIndexValueOrErr(deletedArr, int64(i), l.get(int64(start+i))); derr != nil {
				return derr
			}
		}
		if l.err != nil {
			return l.err
		}
	}
	del := func(i int64) {
		if o, ok := l.obj.(*object.Object); ok {
			o.DeleteProperty(arrayIndexKey(i))
		}
	}
	insertCount := len(items)
	if length-int64(deleteCount)+int64(insertCount) > maxArrayLikeLen {
		// 规范 splice 步骤 13: newLen > 2^53-1 → TypeError。
		return object.NewTypeError("Invalid array length")
	}
	if insertCount < deleteCount {
		for k := start; k < int(length)-deleteCount; k++ {
			from, to := int64(k+deleteCount), int64(k+insertCount)
			if l.has(from) {
				l.set(to, l.get(from))
			} else {
				del(to)
			}
		}
		for k := int64(length); k > int64(length)-int64(deleteCount-insertCount); k-- {
			del(k - 1)
		}
	} else if insertCount > deleteCount {
		for k := int64(length) - int64(deleteCount); k > int64(start); k-- {
			from, to := k+int64(deleteCount)-1, k+int64(insertCount)-1
			if l.has(from) {
				l.set(to, l.get(from))
			} else {
				del(to)
			}
		}
	}
	for i, it := range items {
		l.set(int64(start+i), it)
	}
	if lerr := l.setLenOrThrow(length - int64(deleteCount) + int64(insertCount)); lerr != nil {
		return lerr
	}
	return deletedArr
}

// flatInfiniteDepth 是 flat() 的深度哨兵值，表示 Infinity (完全展开)。
const flatInfiniteDepth = -1

// flatArray 递归扁平化数组。
// depth 为 0 时不再展开；为 flatInfiniteDepth 时无限展开。
func flatArray(elements []object.Value, depth int) []object.Value {
	var result []object.Value
	for _, e := range elements {
		if arr, ok := e.(*object.Array); ok && depth != 0 {
			result = append(result, flatArray(arr.Elements, nextFlatDepth(depth))...)
		} else {
			result = append(result, e)
		}
	}
	return result
}

// nextFlatDepth 递减 flat 的剩余深度。Infinity 深度保持不变。
func nextFlatDepth(depth int) int {
	if depth < 0 {
		return depth
	}
	return depth - 1
}

// flattenIntoArrayGo 实现规范 FlattenIntoArray(target, source, sourceLen,
// start, depth[, mapperFunction, thisArg]) (sec-flattenintoarray):
//   - 逐索引 HasProperty → Get (Proxy / 访问器 / 类数组都按规范可见)；
//   - mapperFunction 存在时对每个存在元素调用 (仅本层, 递归不带 mapper)；
//   - depth > 0 且元素是数组 (IsArray, 穿透 Proxy) 时读其 length 递归展开；
//   - 否则 CreateDataPropertyOrThrow(target, ToString(targetIndex), element),
//     失败 (不可扩展 / 不可配置 / 不可写) 必须抛 TypeError。
//
// 返回 (新的 targetIndex, 错误值)。
func flattenIntoArrayGo(target object.Value, source *arrayLike, sourceLen, start, depth int64, mapper, thisArg object.Value) (int64, object.Value) {
	targetIndex := start
	for si := int64(0); si < sourceLen; si++ {
		if source.err != nil {
			return 0, source.err
		}
		if !source.has(si) {
			if source.err != nil {
				return 0, source.err
			}
			continue
		}
		elem := source.get(si)
		if source.err != nil {
			return 0, source.err
		}
		if mapper != nil {
			mapped := object.CallFunction(mapper, thisArg, elem, object.NewInt(si), source.obj)
			if thrown := callbackThrown(); thrown != nil {
				return 0, thrown
			}
			if mapped == nil {
				mapped = object.UndefinedSingleton
			}
			elem = mapped
		}
		shouldFlatten := false
		if depth > 0 {
			isArr, aerr := isArrayValueOrThrow(elem)
			if aerr != nil {
				return 0, aerr
			}
			shouldFlatten = isArr
		}
		if shouldFlatten {
			sub, serr := asArrayLike("flat", elem)
			if serr != nil {
				return 0, serr
			}
			next, nerr := flattenIntoArrayGo(target, sub, sub.n, targetIndex, depth-1, nil, nil)
			if nerr != nil {
				return 0, nerr
			}
			targetIndex = next
			continue
		}
		if targetIndex >= 9007199254740991 {
			return 0, object.NewTypeError("FlattenIntoArray: target index exceeds 2^53 - 1")
		}
		if derr := setIndexValueOrErr(target, targetIndex, elem); derr != nil {
			return 0, derr
		}
		targetIndex++
	}
	return targetIndex, nil
}

// defaultSortLess 实现 Array.prototype.sort 的默认比较 (规范 SortCompare):
// undefined 排在最后且不参与比较，其余元素先转字符串再按 UTF-16 码元比较。
func defaultSortLess(a, b object.Value) bool {
	aUndef := isUndefinedValue(a)
	bUndef := isUndefinedValue(b)
	if aUndef || bUndef {
		// undefined 永远排在最后；两个 undefined 之间由稳定排序保持原序
		return !aUndef && bUndef
	}
	return sortKeyString(a) < sortKeyString(b)
}

// sortKeyString 返回元素在默认排序中的比较键。
func sortKeyString(v object.Value) string {
	if v == nil {
		return "undefined"
	}
	return toStr(v)
}

// isObjectValue 判断值是否为对象（需要走 ToPrimitive 才能转数的那类）。
func isObjectValue(v object.Value) bool {
	switch v.(type) {
	case *object.Object, *object.Array, *object.Date:
		return true
	}
	return false
}

// specIndex implements the spec's ToIntegerOrInfinity at array algorithm
// positions (start / end / target / count). Unlike the loose toInt helper it
// is abrupt on Symbol and on objects whose valueOf/toString throws —
// `[].copyWithin(0, Symbol())` must throw a TypeError rather than silently
// treating the Symbol as 0 (test262 *-as-symbol / tointeger-invalid 族)。
// Returns (0, non-nil thrown) when the caller should return that value.
func specIndex(v object.Value) (int64, object.Value) {
	if v == nil {
		return 0, object.NewTypeError("Cannot convert undefined to a number")
	}
	if _, isSym := v.(*object.Symbol); isSym {
		return 0, object.NewTypeError("Cannot convert a Symbol value to a number")
	}
	return toIntegerOrInfinity(v)
}

// specIndexClamp 对 specIndex 的结果做 clampIndex, 顺带把异常短路掉。
// 调用方拿到 errVal 非 nil 时应直接返回它。
func specIndexClamp(v object.Value, n int) (int, object.Value) {
	i, errVal := specIndex(v)
	if errVal != nil {
		return 0, errVal
	}
	return clampIndex(i, n), nil
}

// toNumberViaPrimitive 对对象做规范的 ToPrimitive(number hint) → ToNumber:
// 先 valueOf 后 toString，取第一个返回原语的结果；用户代码抛错则原样传播。
func toNumberViaPrimitive(v object.Value) (float64, object.Value) {
	prim, errv := object.ToPrimitive(v, "number")
	if errv != nil {
		return 0, errv
	}
	switch prim.(type) {
	case *object.Symbol:
		return 0, object.NewTypeError("Cannot convert a Symbol value to a number")
	case *object.BigInt:
		return 0, object.NewTypeError("Cannot convert a BigInt value to a number")
	}
	return toFloat(prim), nil
}

// toLength 实现 ECMAScript 的 ToLength: 转数后钳位到 [0, 2^53-1]。
func toLength(v object.Value) int64 {
	n := toFloat(v)
	if math.IsNaN(n) || n <= 0 {
		return 0
	}
	if n >= 9007199254740991 {
		return 9007199254740991
	}
	return int64(n)
}

// arrayCreateLengthGuard 落实 ArrayCreate (sec-array-create) 的长度校验:
//   - 规范: length > 2^32-1 ⇒ RangeError (length-exceeding-array-length-limit 族)
//   - 实现: Gox 数组用 Elements 密实表示, 无稀疏数组, 超过
//     MaxDenseArrayElements 无法物化, 同样如实报 RangeError 快失败,
//     避免 make 亿级切片吃爆内存挂死 (与 arraySpeciesCreate 同口径)。
//
// 返回非 nil 时调用方必须立即返回该错误值, 且不得读取任何索引属性 ——
// test262 的 length-exceeding-array-length-limit 用例在索引 0 / 2^32-1 /
// 2^32 上装了会抛 Test262Error 的 getter, 提前读任一个都会误报。
func arrayCreateLengthGuard(n int64) object.Value {
	if n > 4294967295 || n > object.MaxDenseArrayElements {
		return object.NewRangeError("Invalid array length")
	}
	return nil
}

// lengthOfArrayLike 实现 LengthOfArrayLike (7.3.21): Get(O, "length") 后
// 转 ToLength; Get 的 getter/trap 异常与 ToNumber 的突发原样返回。
func lengthOfArrayLike(v object.Value) (int64, object.Value) {
	lv, errv := errorGetProperty(v, "length")
	if errv != nil {
		return 0, errv
	}
	if lv == nil || isUndefinedValue(lv) {
		return 0, nil
	}
	if _, isSym := lv.(*object.Symbol); isSym {
		return 0, object.NewTypeError("Cannot convert a Symbol value to a number")
	}
	if isObjectLike(lv) {
		f, nerr := toNumberViaPrimitive(lv)
		if nerr != nil {
			return 0, nerr
		}
		if thrown := callbackThrown(); thrown != nil {
			return 0, thrown
		}
		return toLength(object.NewNumber(f)), nil
	}
	return toLength(lv), nil
}

// arrayLike 是 Array.prototype 泛型算法的接收者视图。
// 规范里这些方法先 ToObject(this)，再按 length/索引做属性读写，
// 因此对 {length:2, 0:'a', 1:'b'} 这类类数组对象同样适用。
// arr 为非 nil 时走 Elements 快速路径（保持对真实数组的原有行为与性能）。
type arrayLike struct {
	obj object.Value
	arr *object.Array
	n   int64
	// err 记录属性读取过程中 getter 抛出的第一个异常（经回调桥捕获）。
	// 规范要求迭代立即中止并把该异常抛给调用方。
	err object.Value
}

// asArrayLike 做规范的 ToObject(this) + LengthOfArrayLike。
// this 为 null/undefined 时返回 TypeError（泛型算法的第 1 步）。
func asArrayLike(method string, this object.Value) (*arrayLike, object.Value) {
	if this == nil || isUndefinedValue(this) || isNullValue(this) {
		return nil, thisTypeError("Array", method, this)
	}
	// revoked proxy: LengthOfArrayLike 的 [[Get]] 中止 → TypeError。
	// 此前静默解析为 length=0, create-revoked-proxy 族
	// (splice/slice/filter/map) 不抛 (T5 r8dXes)。
	if p, ok := this.(*object.Proxy); ok && p.IsRevoked {
		return nil, object.NewTypeError("Cannot perform 'get' on a proxy that has been revoked")
	}
	if arr, ok := this.(*object.Array); ok {
		return &arrayLike{obj: arr, arr: arr, n: int64(len(arr.Elements))}, nil
	}
	// 规范的 ToObject(this): 原始值 (boolean/number/string/symbol) 要包成
	// 对应包装对象再读写属性。漏掉这一步会让回调的第三个参数 obj 拿到原始
	// 值 (规范要求 obj === ToObject(this)), 且原型上的 length/索引读不到 ——
	// test262 的 15.4.4.*/S15.4.4.* "applied to primitive" 族即因此整族失败。
	this = toObjectValue(this)
	// LengthOfArrayLike 的第一步 Get(O, "length") 可能触发 getter 抛异常;
	// getter 经回调桥执行, 异常存于 callback error。此前未取回该异常,
	// 导致 every/reduce/reduceRight/find/findLast/forEach/filter/map/some
	// 的 return-abrupt-from-this-length 族把 Test262Error 吞掉 (或误转成
	// TypeError)。规范要求 ReturnIfAbrupt 原样传播。
	lv, ok := this.GetProperty("length")
	if thrown := callbackThrown(); thrown != nil {
		return nil, thrown
	}
	var n int64
	if ok && lv != nil {
		// ToLength(Symbol) 按规范抛 TypeError (LengthOfArrayLike 的 abrupt)
		if _, isSym := lv.(*object.Symbol); isSym {
			return nil, object.NewTypeError("Cannot convert a Symbol value to a number")
		}
		if isObjectValue(lv) {
			f, nerr := toNumberViaPrimitive(lv)
			if nerr != nil {
				return nil, nerr
			}
			// ToPrimitive 调用 valueOf/toString 也可能经回调桥抛异常。
			if thrown := callbackThrown(); thrown != nil {
				return nil, thrown
			}
			n = toLength(object.NewNumber(f))
		} else {
			n = toLength(lv)
		}
	}
	return &arrayLike{obj: this, n: n}, nil
}

// toIntegerOrInfinity 实现规范的 ToIntegerOrInfinity:
// 对象先 ToPrimitive(number hint) (先 valueOf 后 toString), 再 ToNumber,
// 最后 NaN→0、±∞ 保留、其余向零取整。返回 (值, 错误值)。
//
// indexOf/lastIndexOf 等以 fromIndex 为参数的算法必须走这条路径:
// fromIndex 是对象时其 valueOf/toString 必须被调用, 且抛错原样传播。
func toIntegerOrInfinity(v object.Value) (int64, object.Value) {
	f := 0.0
	if isObjectValue(v) {
		var nerr object.Value
		f, nerr = toNumberViaPrimitive(v)
		if nerr != nil {
			return 0, nerr
		}
	} else {
		ff, ferr := toFloatE(v)
		if ferr != nil {
			return 0, ferr
		}
		f = ff
	}
	switch {
	case math.IsNaN(f), f == 0:
		return 0, nil
	case math.IsInf(f, 1):
		return math.MaxInt64, nil
	case math.IsInf(f, -1):
		return math.MinInt64, nil
	}
	truncated := math.Trunc(f)
	const int64Limit = 9223372036854775808.0
	if truncated >= int64Limit {
		return math.MaxInt64, nil
	}
	if truncated <= -int64Limit {
		return math.MinInt64, nil
	}
	return int64(truncated), nil
}

// toObjectValue 实现规范的 ToObject (sec-object-type):
// undefined/null 抛 TypeError (调用方自行保证其已排除), 其余原始值包成对应
// 的包装对象, 已是对象则原样返回。Array.prototype 的泛型算法第 1 步即此。
func toObjectValue(v object.Value) object.Value {
	switch p := v.(type) {
	case *object.Boolean:
		return object.NewPrimitiveObject(p, object.GetBooleanProto())
	case *object.Number:
		return object.NewPrimitiveObject(p, object.GetNumberProto())
	case *object.String:
		return object.NewPrimitiveObject(p, object.GetStringProto())
	case *object.Symbol:
		return object.NewPrimitiveObject(p, object.GetSymbolProto())
	case *object.BigInt:
		// Object(123n) 依规范 ToObject 必须产生 BigInt 包装对象 (typeof
		// "object", 原型 BigInt.prototype); 此前漏分支导致返回原始 bigint,
		// 包装对象上的原型属性 (如测试给 BigInt.prototype 挂的 @@iterator)
		// 读不到, Iterator.concat 也会按非 Object 拒绝。
		return object.NewPrimitiveObject(p, object.GetBigIntProto())
	}
	return v
}

// has 实现 HasProperty(O, Pk)（含原型链）；数组的 nil 元素是洞。
// 必须走真正的 [[HasProperty]] 而不是 GetProperty: 原型链上的 Proxy
// 只应触发 has trap (Calls-only-has-on-prototype 族), getter 也不应被调用。
// trap/getter 抛出的异常经回调桥记入 l.err。
func (l *arrayLike) has(i int64) bool {
	key := arrayIndexKey(i)
	if l.arr != nil {
		found := l.arr.Has(key)
		if t := callbackThrown(); t != nil && l.err == nil {
			l.err = t
		}
		return found
	}
	found := object.HasPropertyOf(l.obj, key)
	if t := callbackThrown(); t != nil && l.err == nil {
		l.err = t
	}
	return found
}

// get 实现 Get(O, Pk)，缺失时返回 undefined。
// getter 抛出的异常记入 l.err（首个），调用方须在每次 get 后检查并中止。
func (l *arrayLike) get(i int64) object.Value {
	v, ok := l.obj.GetProperty(arrayIndexKey(i))
	if t := callbackThrown(); t != nil && l.err == nil {
		l.err = t
	}
	if ok && v != nil {
		return v
	}
	return object.UndefinedSingleton
}

// set 实现 Set(O, Pk, V)。
func (l *arrayLike) set(i int64, v object.Value) {
	if l.arr != nil {
		key := arrayIndexKey(i)
		// 自有索引缺失 (洞/越界) 且原型链上有同名属性: 按 OrdinarySet 语义
		// 落到原型上 (setter 被调用且不创建自有属性 / 不可写数据属性拒绝)。
		if i >= int64(len(l.arr.Elements)) || l.arr.Elements[i] == nil {
			if desc, found := object.LookupProtoDescriptor(l.arr, key); found {
				if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
					if acc.Setter != nil && object.IsCallable(acc.Setter) {
						object.CallFunction(acc.Setter, l.arr, v)
					}
					return
				}
				if !desc.Writable {
					return
				}
			}
		}
		for int64(len(l.arr.Elements)) <= i {
			l.arr.Elements = append(l.arr.Elements, nil)
		}
		l.arr.Elements[i] = v
		return
	}
	l.obj.SetProperty(arrayIndexKey(i), v)
}

// setLen 设置 length 属性（pop/shift 等需要把新长度写回对象）。
func (l *arrayLike) setLen(n int64) {
	l.setLenOrThrow(n)
}

// lengthWritable 实现规范对 length 可写性的检查:
//   - 真实数组: length 的自有描述符恒为可写 (但 Object.freeze 会把索引/
//     length 一并锁死 —— 冻结后的数组 [[Set]] length 必须失败);
//   - 其它对象: 读 length 自有描述符的 Writable。
//
// 用于 pop/shift/push/unshift 的第二步 "Set(O, "length", ..., true)"。
func (l *arrayLike) lengthWritable() bool {
	if d, ok := l.ownDescriptor("length"); ok {
		return d.Writable
	}
	return true
}

// ownDescriptor 查自有属性描述符 (区分 *Array 与其它对象的存储)。
func (l *arrayLike) ownDescriptor(name string) (object.PropertyDescriptor, bool) {
	if store, ok := l.obj.(object.OwnPropertyStore); ok {
		return store.OwnDescriptor(name)
	}
	return object.PropertyDescriptor{}, false
}

// setLenOrThrow 实现规范的 Set(O, "length", newLen, true)。
// 失败时返回 TypeError: 数组 length 不可写 (freeze / defineProperty) 时
// push/pop/shift/unshift 必须抛出 (set-length-* 族)。
//
// 必须先**真的发起写入**再判定 —— 不能只看 lengthWritable() 短路: 接收者
// 可能是带 length setter 的普通对象, 那种情况下 Set 会调用 setter 并成功
// (splice/set_length_no_args 要求 setCallCount === 1)。
func (l *arrayLike) setLenOrThrow(n int64) object.Value {
	if l.arr != nil {
		// 真实数组: length 的自有描述符决定成败, 无需触发任何访问器。
		if !l.lengthWritable() {
			return object.NewTypeError("Cannot assign to read only property 'length' of object")
		}
		if n < int64(len(l.arr.Elements)) {
			l.arr.Elements = l.arr.Elements[:n]
		} else {
			for int64(len(l.arr.Elements)) < n {
				l.arr.Elements = append(l.arr.Elements, nil)
			}
		}
		l.n = n
		return nil
	}
	if st, ok := l.obj.(interface {
		SetPropertyResult(string, object.Value) bool
	}); ok {
		// 需要 Throw=true 语义的 [[Set]] 结果: length 只读 (仅 getter 的
		// 访问器 / 不可写数据属性) 必须抛 TypeError (splice 的
		// S15.4.4.12_A6.1_T3: { get length(){return 0} })。
		if !st.SetPropertyResult("length", object.NewInt(n)) {
			if t := callbackThrown(); t != nil {
				return t
			}
			return object.NewTypeError("Cannot assign to read only property 'length' of object")
		}
	} else {
		l.obj.SetProperty("length", object.NewInt(n))
	}
	if t := callbackThrown(); t != nil {
		return t
	}
	l.n = n
	return nil
}

// setOrThrow 实现规范的 Set(O, Pk, V, true)。
//
// 与宽松的 set 不同, 它按 Throw=true 语义检查失败: 已有且不可写的数据属性、
// 已有且不可配置的访问器 (无 setter)、以及不可扩展对象上的新属性都要抛
// TypeError。pop/shift/push/unshift 这些必须把索引写入的失败暴露出来
// (例如 getter 把 length 改成只读后, 后续 Set 必须抛)。
//
// 注意实际失败判据来自 SetProperty 之后的状态检查: Gox 的 SetProperty 是
// 静默失败式 (非严格模式语义), 这里用"写入后是否真的落到目标"来判定。
func (l *arrayLike) setOrThrow(i int64, v object.Value) object.Value {
	key := arrayIndexKey(i)
	// 已有显式描述符: 不可写数据属性 / 无 setter 的访问器 ⇒ Set 失败。
	if d, ok := l.ownDescriptor(key); ok {
		if acc, isAcc := d.Value.(*object.Accessor); isAcc {
			if acc.Setter == nil || !object.IsCallable(acc.Setter) {
				return object.NewTypeError("Cannot set property %s of object which has only a getter", key)
			}
		} else if !d.Writable {
			return object.NewTypeError("Cannot assign to read only property %s of object", key)
		}
	} else {
		// 自有属性缺失: OrdinarySet 沿原型链找同名属性 —— 访问器调用 setter
		// (不创建自有属性), 不可写数据属性拒绝; 都没有才在接收者上新建。
		if desc, found := object.LookupProtoDescriptor(l.obj, key); found {
			if acc, isAcc := desc.Value.(*object.Accessor); isAcc {
				if acc.Setter == nil || !object.IsCallable(acc.Setter) {
					return object.NewTypeError("Cannot set property %s of object which has only a getter", key)
				}
				object.CallFunction(acc.Setter, l.obj, v)
				if t := callbackThrown(); t != nil {
					return t
				}
				return nil
			}
			if !desc.Writable {
				return object.NewTypeError("Cannot assign to read only property %s of object", key)
			}
		}
		if !object.IsExtensible(l.obj) {
			// 数组的"新索引"受 [[Extensible]] 约束; 洞 (Elements[i]==nil) 同样
			// 是"新建自有属性" —— 此前只判 i >= len(Elements), 冻结数组上的洞
			// 仍可写入。
			if l.arr == nil || i >= int64(len(l.arr.Elements)) || l.arr.Elements[i] == nil {
				return object.NewTypeError("Cannot add property %s, object is not extensible", key)
			}
		}
	}
	l.set(i, v)
	if t := callbackThrown(); t != nil {
		return t
	}
	return nil
}

// deleteOrThrow 实现规范的 DeletePropertyOrThrow(O, Pk): 删除失败 (自有
// 不可配置属性) 时抛 TypeError, 否则忽略结果。shift/unshift 在搬移元素后
// 要删掉多余索引, 不可配置时必须报错。
func (l *arrayLike) deleteOrThrow(i int64) object.Value {
	key := arrayIndexKey(i)
	if d, ok := l.ownDescriptor(key); ok && !d.Configurable {
		return object.NewTypeError("Cannot delete property %s of object", key)
	}
	if deleter, ok := l.obj.(object.PropDeleter); ok {
		deleter.DeleteOwn(key)
	} else if o, ok := l.obj.(*object.Object); ok {
		o.DeleteProperty(key)
	}
	return nil
}

// maxArrayLikeLen 是 ToLength 的上界 2^53-1。
const maxArrayLikeLen = 9007199254740991

// checkMutable 拦截会写索引/length 的方法作用于 String 接收者的情形:
// 字符串 (以及 String 包装对象) 的索引与 length 均不可写, 规范的
// Set(..., Throw=true) 必抛 TypeError。
//
// 只拦"String 本质"的接收者 —— 不能用 "length 描述符不可写" 作为判据:
// 那样 copyWithin/fill 在 {length:{valueOf(){throw}}} 这类对象上会先抛
// 自己的 TypeError 而不是让 length 的 abrupt 先冒出来
// (return-abrupt-from-this-length 族), reverse/shift 在冻结数组上也会被
// 误伤 (Object.freeze 后 length 不可写, 但 reverse 是合法的)。
func (l *arrayLike) checkMutable() object.Value {
	switch l.obj.(type) {
	case *object.String, *object.PrimitiveObject:
		if _, isStr := object.UnwrapPrimitive(l.obj).(*object.String); isStr {
			return object.NewTypeError("Cannot assign to read only property of object")
		}
	}
	return nil
}

// arrayIndexKey 把索引转成属性名。
func arrayIndexKey(i int64) string {
	return strconv.FormatInt(i, 10)
}

// arrayHasHoles 报告数组 Elements 中是否存在洞。
// shift 等方法的切片快速路径只在全密实数组上与逐位 [[Has]]/[[Get]] 等价
// (洞会沿原型链读到 Array.prototype 上的同名属性, Array.prototype[1]=1
// 的 shift/unshift A4 族), 有洞时退回通用逐位循环。
func arrayHasHoles(a *object.Array) bool {
	for _, e := range a.Elements {
		if e == nil {
			return true
		}
	}
	return false
}

// arrayCallbackArgs 解析数组高阶方法的公共参数 (callback, thisArg)。
//
// 返回值的第 4 项是错误对象: 非 nil 时调用方应直接返回它，由 VM 转为异常。
// this 按规范做 ToObject（null/undefined 抛 TypeError），类数组对象也可使用。
func arrayCallbackArgs(method string, this object.Value, args []object.Value) (*arrayLike, object.Value, object.Value, object.Value) {
	l, errVal := asArrayLike(method, this)
	if errVal != nil {
		return nil, nil, nil, errVal
	}
	if len(args) < 1 || !object.IsCallable(args[0]) {
		return nil, nil, nil, object.NewTypeError("%s is not a function", argInspect(args, 0))
	}
	var thisArg object.Value
	if len(args) > 1 {
		thisArg = args[1]
	}
	return l, args[0], thisArg, nil
}

// callbackThrown 把回调桥 (object.CallFunction) 报告的异常恢复为可抛出的
// JS 值。必须在每次 CallFunction 之后立即调用:
//   - 回调正常返回 → nil (继续循环)；
//   - 回调抛出 Error → 原始错误对象 (保留错误类型，返回给 VM 抛出)；
//   - 回调抛出非 Error 值 → 包装为通用 Error。
//
// 不检查的话，回调抛出的异常会被下一次 CallFunction 的进入清空动作
// 静默吞掉，且循环错误地继续执行后续元素 (规范要求立即中止)。
func callbackThrown() object.Value {
	cbErr := object.TakeCallbackError()
	if cbErr == nil {
		return nil
	}
	if v := object.TakeCallbackErrorValue(); v != nil {
		if _, isErr := v.(*object.Error); isErr {
			return v
		}
		// 用户抛出的非 Error 值 (Test262Error 实例、throw 42 等):
		// 包一层 Error 让 VM 识别"这是异常", 原始值经 Original 字段透传。
		if !isUndefinedValue(v) {
			w := object.NewErrorWithName("Error", cbErr.Error())
			w.Original = v
			return w
		}
	}
	return object.NewErrorWithName("Error", cbErr.Error())
}

// argInspect 取第 idx 个参数的可读表示，越界时返回 "undefined"。
func argInspect(args []object.Value, idx int) string {
	if idx >= len(args) {
		return "undefined"
	}
	return toStr(args[idx])
}

// strictEqualValues 比较两个值是否严格相等。
func strictEqualValues(a, b object.Value) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Type() != b.Type() {
		return false
	}
	switch av := a.(type) {
	case *object.Number:
		if bv, ok := b.(*object.Number); ok {
			return av.Value == bv.Value
		}
	case *object.String:
		if bv, ok := b.(*object.String); ok {
			return av.Value == bv.Value
		}
	case *object.Boolean:
		if bv, ok := b.(*object.Boolean); ok {
			return av.Value == bv.Value
		}
	case *object.Null:
		_, ok := b.(*object.Null)
		return ok
	case *object.Undefined:
		_, ok := b.(*object.Undefined)
		return ok
	case *object.BigInt:
		// BigInt 按数学值比较 (=== / SameValue / SameValueZero 三者对 BigInt
		// 都等价于值相等)。此前落到按引用同一性比较: 非缓存的大 bigint 每次
		// 读元素 (TypedArray 的 [[Get]]、BigInt 运算) 都是新对象, 于是
		// Array.prototype.indexOf/includes/lastIndexOf 在 BigInt64Array 上
		// 对任何 >2^53 的值都返回 -1 (resizable-buffer 族整片失败), 且
		// Object.is(1e20n, 1e20n) 也是 false。
		if bv, ok := b.(*object.BigInt); ok {
			return av.Value.Cmp(bv.Value) == 0
		}
		return false
	}
	// 其余类型 (Object/Array/Symbol/函数等) 按引用同一性比较
	return a == b
}

// sameValueZero 实现 ECMAScript 的 SameValueZero 比较。
// 与 === 的唯一区别是 NaN 等于自身。
// indexOf / lastIndexOf / includes 使用此语义。
func sameValueZero(a, b object.Value) bool {
	if strictEqualValues(a, b) {
		return true
	}
	an, aok := a.(*object.Number)
	bn, bok := b.(*object.Number)
	if aok && bok {
		return math.IsNaN(an.Value) && math.IsNaN(bn.Value)
	}
	return false
}

// setupArrayGlobal 创建 Array 构造器。
//
// 这里返回 *object.BuiltinFunction 而非常规对象: Array 的 typeof 必须是
// "function"，且 Array(3) / new Array(1, 2) 必须可调用。静态方法
// (isArray/from/of) 作为构造器自身的属性挂载，语义不变。
func setupArrayGlobal() *object.BuiltinFunction {
	arr := object.NewBuiltin("Array", func(args ...object.Value) object.Value {
		// Array(len): 单参数且为整数时，返回指定长度的稀疏数组。
		// Elements 的 nil 即洞 (规范语义: (0 in Array(3)) === false)。
		if len(args) == 1 {
			if n, ok := args[0].(*object.Number); ok {
				l := n.Value
				// 密实表示无法物化超过 MaxDenseArrayElements 的长度 (无稀疏数组)。
				// 此前只挡了 > 2^32-1，Array(2^32-1) 仍会 make 约 4G 个指针 → OOM，
				// 崩溃分片触发 1648 用例孤儿重派，污染整个跑批的确定性。按实现限制
				// 快失败抛 RangeError (与 Array.prototype.length setter 同一策略)。
				if math.IsNaN(l) || l != math.Trunc(l) || l < 0 ||
					l > 4294967295 || l > object.MaxDenseArrayElements {
					return object.NewRangeError("Invalid array length")
				}
				return object.NewArray(make([]object.Value, int(l)))
			}
		}
		// Array(...items): 直接以参数为元素
		items := append([]object.Value(nil), args...)
		return object.NewArray(items)
	})
	arr.SetProperty("name", object.NewString("Array"))
	arr.SetProperty("isArray", object.NewBuiltin("isArray", func(args ...object.Value) object.Value {
		if len(args) == 0 {
			return object.NewBoolean(false)
		}
		// 规范 IsArray: Proxy 递归看 target, revoked proxy 抛 TypeError。
		ok, errVal := isArrayValueOrThrow(args[0])
		if errVal != nil {
			return errVal
		}
		return object.NewBoolean(ok)
	}))
	// Array.from(arrayLike, mapFn, thisArg)
	//
	// 规范 23.1.2.1 (sec-array.from):
	//   1. C = this; 校验 mapfn 可调用 (失败先于任何 Get)
	//   2. usingIterator = GetMethod(items, @@iterator)
	//   3. 迭代路径: IsConstructor(C) ? Construct(C) : ArrayCreate(0);
	//      IteratorStepValue 循环; mapfn 异常→IteratorClose; 每个元素
	//      CreateDataPropertyOrThrow(A, k, v) (异常→IteratorClose);
	//      结束 Set(A, "length", k, true)
	//   4. 类数组路径: ToObject(items) → LengthOfArrayLike →
	//      IsConstructor(C) ? Construct(C, «len») : ArrayCreate(len);
	//      Get 每项 → 可选 mapfn → CreateDataPropertyOrThrow;
	//      最后 Set(A, "length", len, true)
	//
	// 旧实现先快照 Array/String/Set/Map 元素再 map, 既绕过 @@iterator
	// (看不到迭代中修改/删除, 也吞掉 iterator 抛错), 又从未 Construct(C)
	// 或对结果做 CreateDataPropertyOrThrow / Set length。
	arr.SetProperty("from", object.NewBuiltinMethod("from", func(this object.Value, args ...object.Value) object.Value {
		C := this
		var items object.Value = object.UndefinedSingleton
		if len(args) > 0 && args[0] != nil {
			items = args[0]
		}
		var mapfn object.Value = object.UndefinedSingleton
		var thisArg object.Value = object.UndefinedSingleton
		mapping := false
		if len(args) > 1 && !isUndefinedValue(args[1]) {
			if !object.IsCallable(args[1]) {
				return object.NewTypeError("%s is not a function", toStr(args[1]))
			}
			mapfn = args[1]
			mapping = true
		}
		if len(args) > 2 {
			thisArg = args[2]
		}
		if isUndefinedValue(items) || isNullValue(items) {
			return object.NewTypeError("Cannot convert undefined or null to object")
		}
		// 4. GetMethod(items, @@iterator): GetV 对原始值先 ToObject 再查
		// (规范 7.3.2) —— 例如 Number.prototype[Symbol.iterator] 可被
		// Array.from(5) 观察到; 之后 Call 仍以原始 items 为 this。
		itemLookup := items
		if !isObjectLike(itemLookup) {
			itemLookup = toObjectValue(itemLookup)
		}
		usingIterator, ierr := zipGetSymbolMethod(itemLookup, object.GetGlobalSymbol("Symbol.iterator"))
		if ierr != nil {
			return ierr
		}
		if usingIterator != nil {
			// 迭代路径。
			var A object.Value
			if isConstructorValue(C) {
				A = object.ConstructFunction(C)
				if thr := callbackThrown(); thr != nil {
					return thr
				}
				if A == nil || !isObjectLike(A) {
					return object.NewTypeError("Array.from: constructor did not return an object")
				}
			} else {
				A = object.NewArray(nil)
			}
			// GetIteratorFromMethod(items, usingIterator)。
			it := object.CallFunction(usingIterator, items)
			if thr := callbackThrown(); thr != nil {
				return thr
			}
			if it == nil || !object.IsObjectLike(it) {
				return object.NewTypeError("Iterator: @@iterator must return an object")
			}
			rec, rerr := zipDirectRec(it)
			if rerr != nil {
				return rerr
			}
			k := int64(0)
			for {
				if k >= 9007199254740991 {
					return closeIterWithErr(rec, object.NewTypeError("Array.from: too many elements"))
				}
				v, done, serr := zipStep(rec, true)
				if serr != nil {
					return serr
				}
				if done {
					if lerr := assignSetValue(A, object.NewString("length"), object.NewNumber(float64(k))); lerr != nil {
						return lerr
					}
					return A
				}
				mapped := v
				if mapping {
					mapped = object.CallFunction(mapfn, thisArg, v, object.NewNumber(float64(k)))
					if thr := callbackThrown(); thr != nil {
						return closeIterWithErr(rec, thr)
					}
					if mapped == nil {
						mapped = object.UndefinedSingleton
					}
				}
				if derr := setIndexValueOrErr(A, k, mapped); derr != nil {
					return closeIterWithErr(rec, derr)
				}
				k++
			}
		}
		// 类数组路径。
		arrayLike, terr := assignToObject(items)
		if terr != nil {
			return terr
		}
		n, lerr := lengthOfArrayLike(arrayLike)
		if lerr != nil {
			return lerr
		}
		var A object.Value
		if isConstructorValue(C) {
			A = object.ConstructFunction(C, object.NewNumber(float64(n)))
			if thr := callbackThrown(); thr != nil {
				return thr
			}
			if A == nil || !isObjectLike(A) {
				return object.NewTypeError("Array.from: constructor did not return an object")
			}
		} else {
			if g := arrayCreateLengthGuard(n); g != nil {
				return g
			}
			A = object.NewArray(make([]object.Value, int(n)))
		}
		for k := int64(0); k < n; k++ {
			kv, kerr := errorGetProperty(arrayLike, strconv.FormatInt(k, 10))
			if kerr != nil {
				return kerr
			}
			mapped := kv
			if mapping {
				mapped = object.CallFunction(mapfn, thisArg, kv, object.NewNumber(float64(k)))
				if thr := callbackThrown(); thr != nil {
					return thr
				}
				if mapped == nil {
					mapped = object.UndefinedSingleton
				}
			}
			if derr := setIndexValueOrErr(A, k, mapped); derr != nil {
				return derr
			}
		}
		if lerr := assignSetValue(A, object.NewString("length"), object.NewNumber(float64(n))); lerr != nil {
			return lerr
		}
		return A
	}))

	// Array.of(...items)
	//
	// 规范 23.1.2.3 (sec-array.of): C = this;
	//   IsConstructor(C) ? Construct(C, «len») : ArrayCreate(len);
	//   每个元素 CreateDataPropertyOrThrow(A, ToString(k), item);
	//   最后 Set(A, "length", len, true)。
	arr.SetProperty("of", object.NewBuiltinMethod("of", func(this object.Value, args ...object.Value) object.Value {
		C := this
		n := len(args)
		var A object.Value
		if isConstructorValue(C) {
			A = object.ConstructFunction(C, object.NewNumber(float64(n)))
			if thr := callbackThrown(); thr != nil {
				return thr
			}
			if A == nil || !isObjectLike(A) {
				return object.NewTypeError("Array.of: constructor did not return an object")
			}
		} else {
			if g := arrayCreateLengthGuard(int64(n)); g != nil {
				return g
			}
			A = object.NewArray(make([]object.Value, n))
		}
		for k := 0; k < n; k++ {
			if derr := setIndexValueOrErr(A, int64(k), args[k]); derr != nil {
				return derr
			}
		}
		if lerr := assignSetValue(A, object.NewString("length"), object.NewNumber(float64(n))); lerr != nil {
			return lerr
		}
		return A
	}))

	// Array.fromAsync(asyncItems, mapFn, thisArg) (ES2023, sec-array.fromasync):
	// 规范三路分发 —— @@asyncIterator → @@iterator(AsyncFromSyncIterator 语义,
	// 每一步结果都经 Await) → array-like(ToObject/LengthOfArrayLike);
	// 每个 next() 结果、value 与 mapFn 结果串行 Await; 写入 A 走
	// Set(A,"length",k+1,true) + CreateDataPropertyOrThrow; 迭代中途中止
	// (next/value/mapFn/defineProperty 抛错) 时按 AsyncIteratorClose 调用
	// 并等待 return() 后再以原始错误 reject。
	arr.SetProperty("fromAsync", object.NewBuiltinMethod("fromAsync", func(this object.Value, args ...object.Value) object.Value {
		s := &fromAsyncState{promise: object.NewPromise(), C: this}
		s.mapFn = object.UndefinedSingleton
		s.thisArg = object.UndefinedSingleton
		if len(args) > 1 {
			s.mapFn = args[1]
			if !isUndefinedValue(s.mapFn) && !object.IsCallable(s.mapFn) {
				s.reject(object.NewTypeError("Array.fromAsync: mapFn must be a function"))
				return s.promise
			}
		}
		if len(args) > 2 {
			s.thisArg = args[2]
		}
		asyncItems := argAt(args, 0)

		// 3. GetMethod(asyncItems, @@asyncIterator) → 失败则 @@iterator。
		symAsync := object.GetGlobalSymbol("Symbol.asyncIterator")
		method, errv := fromAsyncGetSymbolMethod(asyncItems, symAsync)
		if errv != nil {
			s.reject(errv)
			return s.promise
		}
		usedAsync := method != nil
		symIter := object.GetGlobalSymbol("Symbol.iterator")
		if method == nil {
			method, errv = fromAsyncGetSymbolMethod(asyncItems, symIter)
			if errv != nil {
				s.reject(errv)
				return s.promise
			}
		}

		if method != nil {
			// 迭代器路径: 调 @@iterator 取 iterator 对象, 再取 next。
			s.usingIter = true
			s.usingSync = !usedAsync
			iter := object.CallFunction(method, asyncItems)
			if thrown := callbackThrown(); thrown != nil {
				s.reject(thrown)
				return s.promise
			}
			if !object.IsObjectValue(iter) {
				s.reject(object.NewTypeError("Iterator result is not an object"))
				return s.promise
			}
			s.iterator = iter
			nextFn, nerr := fromAsyncGetMethod(iter, "next")
			if nerr != nil {
				s.reject(nerr)
				return s.promise
			}
			if nextFn == nil {
				s.reject(object.NewTypeError("iterator.next is not a function"))
				return s.promise
			}
			s.nextFn = nextFn
			if object.IsConstructor(s.C) {
				s.A = object.ConstructFunction(s.C)
			} else {
				s.A = object.NewArray(nil)
			}
			if thrown := callbackThrown(); thrown != nil {
				s.reject(thrown)
				return s.promise
			}
			s.stepIter()
			return s.promise
		}

		// array-like 路径: null/undefined 无法 ToObject → TypeError。
		if asyncItems == nil || isUndefinedValue(asyncItems) || isNullValue(asyncItems) {
			s.reject(object.NewTypeError("Array.fromAsync: argument is not iterable"))
			return s.promise
		}
		s.arrayLike = asyncItems
		var n int64
		lv, hasLen := asyncItems.GetProperty("length")
		if thrown := callbackThrown(); thrown != nil {
			s.reject(thrown)
			return s.promise
		}
		if hasLen && lv != nil {
			if _, isSym := lv.(*object.Symbol); isSym {
				s.reject(object.NewTypeError("Cannot convert a Symbol value to a number"))
				return s.promise
			}
			if _, isBig := lv.(*object.BigInt); isBig {
				s.reject(object.NewTypeError("Cannot convert a BigInt value to a number"))
				return s.promise
			}
			if isObjectValue(lv) {
				f, nerr := toNumberViaPrimitive(lv)
				if nerr != nil {
					s.reject(nerr)
					return s.promise
				}
				if math.IsNaN(f) || f <= 0 {
					n = 0
				} else if f >= 9007199254740991 {
					n = 9007199254740991
				} else {
					n = int64(f)
				}
			} else {
				n = toLength(lv)
			}
		}
		s.len = n
		if object.IsConstructor(s.C) {
			s.A = object.ConstructFunction(s.C, object.NewInt(n))
		} else {
			if errv := arrayCreateLengthGuard(n); errv != nil {
				s.reject(errv)
				return s.promise
			}
			s.A = object.NewArray(nil)
		}
		if thrown := callbackThrown(); thrown != nil {
			s.reject(thrown)
			return s.promise
		}
		s.stepArrayLike()
		return s.promise
	}))
	return arr
}

// fromAsyncState 是一次 Array.fromAsync 调用的异步状态机。
// 每次 Await 都经 Promise 微任务续跑 (resume 收到 (值, 是否 reject)),
// 因此整条链条不会同步阻塞, 也不会与 VM 的微任务队列顺序冲突。
type fromAsyncState struct {
	promise *object.Promise
	C       object.Value
	mapFn   object.Value
	thisArg object.Value
	A       object.Value

	usingIter bool
	usingSync bool
	iterator  object.Value
	nextFn    object.Value
	arrayLike object.Value
	len       int64
	k         int64
}

func (s *fromAsyncState) reject(reason object.Value) {
	if reason == nil {
		reason = object.NewErrorWithName("Error", "Array.fromAsync failed")
	}
	// callbackThrown 对非 *Error 抛值 (Test262Error 实例等) 会包一层
	// "Error" 并挂在 Original 上; Promise rejection 必须保留原始抛值,
	// 否则 assert.throwsAsync 看到的构造器类型会从 Test262Error 变成 Error。
	if e, ok := reason.(*object.Error); ok && e.Original != nil {
		reason = e.Original
	}
	s.promise.Reject(reason)
}

// fromAsyncResolveAwait 实现 Await 的 PromiseResolve(%Promise%, v) 部分:
// Promise 原样返回; 带可调用 then 的对象 (thenable) 构造 Promise 并异步
// 调用一次 then (规范 NewPromiseResolveThenableJob, Get(then) 只读一次);
// 其余值返回 nil (调用方按微任务续跑)。
func fromAsyncResolveAwait(v object.Value) *object.Promise {
	if p, ok := v.(*object.Promise); ok {
		return p
	}
	if !object.IsObjectValue(v) {
		return nil
	}
	thenVal, found := v.GetProperty("then")
	if thrown := callbackThrown(); thrown != nil {
		p := object.NewPromise()
		p.Reject(fromAsyncUnwrap(thrown))
		return p
	}
	if !found || thenVal == nil || !object.IsCallable(thenVal) {
		return nil
	}
	p := object.NewPromise()
	resolver := object.NewBuiltin("", func(args ...object.Value) object.Value {
		p.Resolve(argAt(args, 0))
		return object.UndefinedSingleton
	})
	rejecter := object.NewBuiltin("", func(args ...object.Value) object.Value {
		p.Reject(argAt(args, 0))
		return object.UndefinedSingleton
	})
	object.EnqueuePromiseJob(func() {
		object.CallFunction(thenVal, v, resolver, rejecter)
		if thrown := callbackThrown(); thrown != nil {
			p.Reject(fromAsyncUnwrap(thrown))
		}
	})
	return p
}

func fromAsyncUnwrap(v object.Value) object.Value {
	if e, ok := v.(*object.Error); ok && e != nil && e.Original != nil {
		return e.Original
	}
	return v
}

// await 实现规范的 Await: Promise / thenable 经 ThenCatch 续跑; 其余值入
// 微任务队列续跑 (保证 Await 至少跨一个微任务, 与 PromiseResolve 语义一致)。
func (s *fromAsyncState) await(v object.Value, resume func(object.Value, bool)) {
	if v == nil {
		v = object.UndefinedSingleton
	}
	if p := fromAsyncResolveAwait(v); p != nil {
		p.ThenCatch(
			object.NewBuiltin("", func(args ...object.Value) object.Value {
				resume(argAt(args, 0), false)
				return object.UndefinedSingleton
			}),
			object.NewBuiltin("", func(args ...object.Value) object.Value {
				resume(fromAsyncUnwrap(argAt(args, 0)), true)
				return object.UndefinedSingleton
			}),
		)
		return
	}
	object.EnqueuePromiseJob(func() { resume(v, false) })
}

// fromAsyncMapThisArg 模拟 OrdinaryCallBindThis 的 sloppy 模式行为:
// mapfn 是非严格普通函数 (含 async function) 且 thisArg 是原始值时, 调用前
// 做 ToObject 装箱 (undefined/null 由 VM 绑定为 globalThis); 严格函数 /
// 箭头函数 (词法 this) 保持原样。
func fromAsyncMapThisArg(fn, thisArg object.Value) object.Value {
	if isUndefinedValue(thisArg) || isNullValue(thisArg) {
		return thisArg
	}
	cl, ok := fn.(*object.Closure)
	if !ok || cl.Fn == nil || cl.Fn.IsStrict || cl.IsArrow {
		return thisArg
	}
	return toObjectValue(thisArg)
}

// fromAsyncGetMethod 实现字符串键的 GetMethod(O, name): 值为 undefined/null
// 返回 (nil, nil) 表示"未定义", 非 undefined/null 但不可调用 → TypeError。
func fromAsyncGetMethod(v object.Value, name string) (object.Value, object.Value) {
	if v == nil || isUndefinedValue(v) || isNullValue(v) {
		return nil, nil
	}
	m, _ := v.GetProperty(name)
	if thrown := callbackThrown(); thrown != nil {
		return nil, thrown
	}
	if m == nil || isUndefinedValue(m) || isNullValue(m) {
		return nil, nil
	}
	if !object.IsCallable(m) {
		return nil, object.NewTypeError("%s is not a function", name)
	}
	return m, nil
}

// fromAsyncGetSymbolMethod 在 getMethodViaSymbol 的基础上补齐非 *Object 对象
// (JSIterator / Generator / TypedArray) 与原始值的 @@asyncIterator / @@iterator
// 读取: 它们把符号键暴露为 "Symbol(Symbol.xxx)" 字符串键 (见 jsiterator.go)，
// 原始值则沿其内建原型查找。找不到返回 (nil, nil)。
func fromAsyncGetSymbolMethod(v object.Value, sym *object.Symbol) (object.Value, object.Value) {
	if sym == nil || v == nil || isUndefinedValue(v) || isNullValue(v) {
		return nil, nil
	}
	m, errv := getMethodViaSymbol(v, sym)
	if errv != nil || m != nil {
		return m, errv
	}
	switch v.(type) {
	case *object.Object, *object.RegExp, *object.Proxy:
		// Proxy 已在 getMethodViaSymbol 里按规范走 get trap(Symbol 原值),
		// 找不到就是没有 —— 不能再走字符串键兜底, 否则 get trap 被二次触发
		// 且键变成 "Symbol(Symbol.x)" (Array/fromAsync 属性观测用例)。
		return nil, nil
	}
	if gs, ok := v.(interface {
		GetSymbolProperty(*object.Symbol) (object.Value, bool)
	}); ok {
		if raw, found := gs.GetSymbolProperty(sym); found && raw != nil {
			if !isUndefinedValue(raw) && !isNullValue(raw) {
				if !object.IsCallable(raw) {
					return nil, object.NewTypeError("%s is not a function", sym.Inspect())
				}
				return raw, nil
			}
		}
	}
	if raw, found := v.GetProperty(sym.Inspect()); found && raw != nil {
		if thrown := callbackThrown(); thrown != nil {
			return nil, thrown
		}
		if !isUndefinedValue(raw) && !isNullValue(raw) {
			if !object.IsCallable(raw) {
				return nil, object.NewTypeError("%s is not a function", sym.Inspect())
			}
			return raw, nil
		}
	}
	if thrown := callbackThrown(); thrown != nil {
		return nil, thrown
	}
	var proto object.Value
	switch v.(type) {
	case *object.String:
		proto = object.GetStringProto()
	case *object.Number:
		proto = object.GetNumberProto()
	case *object.Boolean:
		proto = object.GetBooleanProto()
	case *object.BigInt:
		proto = object.GetBigIntProto()
	case *object.Symbol:
		proto = object.GetSymbolProto()
	}
	if proto != nil {
		return getMethodViaSymbol(proto, sym)
	}
	return nil, nil
}

// fromAsyncSetLength 执行 Set(A, "length", n, true); 返回非 nil 错误值时
// 调用方按规范立即 reject (或 close 后 reject)。Proxy 走 set trap。
func (s *fromAsyncState) fromAsyncSetLength(n int64) object.Value {
	if s.A == nil {
		return object.NewTypeError("Array.fromAsync: result is not an object")
	}
	val := object.NewInt(n)
	if _, isProxy := s.A.(*object.Proxy); isProxy {
		res, handled, errv := proxyTrapDispatch(s.A, "set", object.NewString("length"), val, s.A)
		if errv != nil {
			return errv
		}
		if handled {
			if !object.IsTruthyValue(res) {
				return object.NewTypeError("Cannot set property 'length' of proxy")
			}
			return nil
		}
	}
	ok := false
	switch a := s.A.(type) {
	case *object.Array:
		ok = a.SetPropertyResult("length", val)
	case *object.Object:
		ok = a.SetPropertyResult("length", val)
	default:
		s.A.SetProperty("length", val)
		ok = true
	}
	if thrown := callbackThrown(); thrown != nil {
		return thrown
	}
	if !ok {
		return object.NewTypeError("Cannot set property 'length' of array")
	}
	return nil
}

// fromAsyncDataDesc 构造 CreateDataProperty 的 JS 描述符对象 (value/writable/
// enumerable/configurable 全 true), 供 Proxy defineProperty trap 观测。
func fromAsyncDataDesc(val object.Value) *object.Object {
	desc := object.NewObject()
	desc.SetProperty("value", val)
	desc.SetProperty("writable", object.NewBoolean(true))
	desc.SetProperty("enumerable", object.NewBoolean(true))
	desc.SetProperty("configurable", object.NewBoolean(true))
	return desc
}

// fromAsyncCreateData 执行 CreateDataPropertyOrThrow(A, key, value):
// 新属性要求可扩展; 已有属性按 ValidateAndApplyPropertyDescriptor 判定
// (不可配置 / 不可枚举 / 不可写的既有属性无法被数据描述符覆盖 → TypeError);
// Proxy 走 defineProperty trap。
func (s *fromAsyncState) fromAsyncCreateData(key string, val object.Value) object.Value {
	if s.A == nil {
		return object.NewTypeError("Array.fromAsync: result is not an object")
	}
	descObj := fromAsyncDataDesc(val)
	target := s.A
	if _, isProxy := target.(*object.Proxy); isProxy {
		if _, handled, errv := proxyTrapDispatch(target, "defineProperty", object.NewString(key), descObj); errv != nil {
			return errv
		} else if handled {
			// 不变量校验省略: 本题面 trap 一律 Reflect.defineProperty 转发。
			return nil
		}
		target = innermostTargetOf(target)
	}
	switch t := target.(type) {
	case *object.Array:
		if d, exists := t.OwnDescriptor(key); exists {
			if _, isAcc := d.Value.(*object.Accessor); isAcc {
				if !d.Configurable {
					return object.NewTypeError("Cannot redefine property: %s", key)
				}
			} else if !d.Configurable || !d.Enumerable {
				return object.NewTypeError("Cannot redefine property: %s", key)
			}
		} else if !t.IsExtensible() {
			return object.NewTypeError("Cannot create property '%s' on array", key)
		}
		t.DefineOwn(key, object.PropertyDescriptor{Value: val, Writable: true, Enumerable: true, Configurable: true})
		return nil
	case *object.Object:
		if d, exists := t.OwnDescriptor(key); exists {
			if _, isAcc := d.Value.(*object.Accessor); isAcc {
				if !d.Configurable {
					return object.NewTypeError("Cannot redefine property: %s", key)
				}
			} else if !d.Configurable || !d.Enumerable {
				return object.NewTypeError("Cannot redefine property: %s", key)
			}
		} else if !t.IsExtensible() {
			return object.NewTypeError("Cannot create property '%s' on object", key)
		}
		t.DefineOwnProperty(key, object.PropertyDescriptor{Value: val, Writable: true, Enumerable: true, Configurable: true})
		return nil
	}
	return object.NewTypeError("Cannot create property '%s' on array", key)
}

// failWithClose 执行 AsyncIteratorClose(iteratorRecord, throw reason):
// 有 return 方法则调用并 Await 其结果 (不掩盖原始错误), 最后以原始
// reason reject。同步迭代器路径同样适用 (return 返回普通值时 Await 跨微任务)。
func (s *fromAsyncState) failWithClose(reason object.Value) {
	if !s.usingIter || s.iterator == nil {
		s.reject(reason)
		return
	}
	retFn, errv := fromAsyncGetMethod(s.iterator, "return")
	if errv != nil || retFn == nil {
		s.reject(reason)
		return
	}
	inner := object.CallFunction(retFn, s.iterator)
	if thrown := callbackThrown(); thrown != nil {
		// innerResult 异常: 规范里 completion 为 throw 时仍返回原 reason。
		s.reject(reason)
		return
	}
	s.await(inner, func(_ object.Value, _ bool) {
		// 无论 return() 的 Promise 如何结算, 原错误都不被掩盖。
		s.reject(reason)
	})
}

// stepIter 推进迭代器路径的一步: next() → Await → done 判断 → value →
// (mapFn + Await) → 写 A → 下一步。
func (s *fromAsyncState) stepIter() {
	nres := object.CallFunction(s.nextFn, s.iterator)
	if thrown := callbackThrown(); thrown != nil {
		s.failWithClose(thrown)
		return
	}
	s.await(nres, func(res object.Value, isErr bool) {
		if isErr {
			s.failWithClose(res)
			return
		}
		if !object.IsObjectValue(res) {
			s.failWithClose(object.NewTypeError("Iterator result is not an object"))
			return
		}
		doneVal, _ := res.GetProperty("done")
		if thrown := callbackThrown(); thrown != nil {
			s.failWithClose(thrown)
			return
		}
		if !isUndefinedValue(doneVal) && doneVal.IsTruthy() {
			if errv := s.fromAsyncSetLength(s.k); errv != nil {
				s.failWithClose(errv)
				return
			}
			s.promise.Resolve(s.A)
			return
		}
		val, _ := res.GetProperty("value")
		if thrown := callbackThrown(); thrown != nil {
			s.failWithClose(thrown)
			return
		}
		// 同步迭代器经 AsyncFromSyncIterator 包装: 其 value 会被 Await
		// (AsyncFromSyncIteratorContinuation); 异步迭代器的 value 不额外
		// Await (规范 3.j.ii: IteratorValue 后直接进 mapFn/写入)。
		if s.usingSync {
			s.await(val, func(av object.Value, isErr bool) {
				if isErr {
					s.failWithClose(av)
					return
				}
				s.mapAndCommit(av, true)
			})
			return
		}
		s.mapAndCommit(val, true)
	})
}

// mapAndCommit 应用可选的 mapFn (结果 Await) 并写入 A 的第 k 个位置。
// closing=true 表示处于迭代器路径, 失败时先关闭迭代器; array-like 路径
// 直接 reject。
func (s *fromAsyncState) mapAndCommit(val object.Value, closing bool) {
	if !isUndefinedValue(s.mapFn) {
		mapped := object.CallFunction(s.mapFn, fromAsyncMapThisArg(s.mapFn, s.thisArg), val, object.NewInt(s.k))
		if thrown := callbackThrown(); thrown != nil {
			if closing {
				s.failWithClose(thrown)
			} else {
				s.reject(thrown)
			}
			return
		}
		s.await(mapped, func(mv object.Value, isErr bool) {
			if isErr {
				if closing {
					s.failWithClose(mv)
				} else {
					s.reject(mv)
				}
				return
			}
			s.commitValue(mv, closing)
		})
		return
	}
	s.commitValue(val, closing)
}

func (s *fromAsyncState) commitValue(mv object.Value, closing bool) {
	if errv := s.fromAsyncCreateData(strconv.FormatInt(s.k, 10), mv); errv != nil {
		if closing {
			s.failWithClose(errv)
		} else {
			s.reject(errv)
		}
		return
	}
	s.k++
	if closing {
		s.stepIter()
	} else {
		s.stepArrayLike()
	}
}

// stepArrayLike 推进 array-like 路径: Get(arrayLike, k) → Await → mapFn →
// Await → CreateDataPropertyOrThrow; 全部完成后 Set(A,"length",len,true)。
func (s *fromAsyncState) stepArrayLike() {
	if s.k >= s.len {
		if errv := s.fromAsyncSetLength(s.len); errv != nil {
			s.reject(errv)
			return
		}
		s.promise.Resolve(s.A)
		return
	}
	key := strconv.FormatInt(s.k, 10)
	v, _ := s.arrayLike.GetProperty(key)
	if thrown := callbackThrown(); thrown != nil {
		s.reject(thrown)
		return
	}
	s.await(v, func(av object.Value, isErr bool) {
		if isErr {
			s.reject(av)
			return
		}
		s.mapAndCommit(av, false)
	})
}

// sortArrayValues 对给定数组就地排序并返回之。
// 支持 compareFn 参数；默认排序与 Array.prototype.sort 一致 (字符串序)。
// 供 sort / toSorted 共用。
func sortArrayValues(arr *object.Array, args []object.Value) object.Value {
	if len(args) > 0 && !isUndefinedValue(args[0]) {
		compareFn := args[0]
		if !object.IsCallable(compareFn) {
			return object.NewTypeError("%s is not a function", toStr(compareFn))
		}
		var sortThrown object.Value
		sort.SliceStable(arr.Elements, func(i, j int) bool {
			if sortThrown != nil {
				return false
			}
			result := object.CallFunction(compareFn, object.UndefinedSingleton,
				arr.Elements[i], arr.Elements[j])
			if thrown := callbackThrown(); thrown != nil {
				sortThrown = thrown
				return false
			}
			return toFloat(result) < 0
		})
		if sortThrown != nil {
			return sortThrown
		}
		return arr
	}
	sort.SliceStable(arr.Elements, func(i, j int) bool {
		return defaultSortLess(arr.Elements[i], arr.Elements[j])
	})
	return arr
}

// spliceArgs 计算 splice/toSpliced 的 (start, deleteCount)。
// args: [start, deleteCount, ...items]。
func spliceArgs(n int, args []object.Value) (int, int) {
	start := 0
	if len(args) > 0 {
		start = clampIndex(toInt(args[0]), n)
	}
	count := n - start
	if len(args) > 1 {
		count = int(toInt(args[1]))
		if count < 0 {
			count = 0
		}
		if count > n-start {
			count = n - start
		}
	}
	return start, count
}
