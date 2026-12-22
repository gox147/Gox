// 分组表迁移的**结构一致性**闸门 (T3-5 第二十七批, 2026-12-08)
//
// 为什么要这条：本批把 builtinLengths 从平表 map[string]int ("Math.abs": 1)
// 改成按根名分组 map[string][]builtinLengthEntry ("Math": {{"abs", 1}}) ——
// 557 条手工搬运，漏一条、错一位、把 "prototype.length" 误写成 "length"，
// 都不会被测试文件里的 19 条探针抓到（探针只覆盖代表性样本）。
//
// 语义闸门 (builtin_lengths_test.go) 证明"抽查的那些值对"，这条证明
// "**全表** 一条不多、一条不少、值一位不差"。两者缺一不可：
//   - 只有探针 → 迁移时漏掉 500 条也全绿；
//   - 只有本表 → 证明不了写入路径真的落到了内建函数上。
//
// 基准是迁移前平表的**逐条快照**（下面 legacyFlatLengths）。它是冻结的：
// 以后要改规范值，应当改 builtinLengths 并同步改这里，两边差异即红 ——
// 这正是"改值必须是一次显式决定"的意思。
package stdlib

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

// legacyFlatLengths 是分组化之前平表的冻结快照（2026-12-08 迁移前逐条拷贝）。
var legacyFlatLengths = map[string]int{
	"AggregateError":                                         2,
	"Array":                                                  1,
	"Array.from":                                             1,
	"Array.fromAsync":                                        1,
	"Array.isArray":                                          1,
	"Array.of":                                               0,
	"Array.prototype.at":                                     1,
	"Array.prototype.concat":                                 1,
	"Array.prototype.copyWithin":                             2,
	"Array.prototype.entries":                                0,
	"Array.prototype.every":                                  1,
	"Array.prototype.fill":                                   1,
	"Array.prototype.filter":                                 1,
	"Array.prototype.find":                                   1,
	"Array.prototype.findIndex":                              1,
	"Array.prototype.forEach":                                1,
	"Array.prototype.includes":                               1,
	"Array.prototype.indexOf":                                1,
	"Array.prototype.join":                                   1,
	"Array.prototype.keys":                                   0,
	"Array.prototype.lastIndexOf":                            1,
	"Array.prototype.map":                                    1,
	"Array.prototype.pop":                                    0,
	"Array.prototype.push":                                   1,
	"Array.prototype.reduce":                                 1,
	"Array.prototype.reduceRight":                            1,
	"Array.prototype.reverse":                                0,
	"Array.prototype.shift":                                  0,
	"Array.prototype.slice":                                  2,
	"Array.prototype.some":                                   1,
	"Array.prototype.sort":                                   1,
	"Array.prototype.splice":                                 2,
	"Array.prototype.toLocaleString":                         0,
	"Array.prototype.toReversed":                             0,
	"Array.prototype.toSorted":                               1,
	"Array.prototype.toSpliced":                              2,
	"Array.prototype.toString":                               0,
	"Array.prototype.unshift":                                1,
	"Array.prototype.values":                                 0,
	"Array.prototype.with":                                   2,
	"ArrayBuffer":                                            1,
	"ArrayBuffer.isView":                                     1,
	"ArrayBuffer.prototype.resize":                           1,
	"ArrayBuffer.prototype.slice":                            2,
	"ArrayBuffer.prototype.transfer":                         1,
	"ArrayBuffer.prototype.transferToFixedLength":            1,
	"ArrayIteratorProto.next":                                0,
	"AsyncDisposableStack":                                   0,
	"AsyncDisposableStack.prototype.adopt":                   2,
	"AsyncDisposableStack.prototype.defer":                   1,
	"AsyncDisposableStack.prototype.disposeAsync":            0,
	"AsyncDisposableStack.prototype.move":                    0,
	"AsyncDisposableStack.prototype.use":                     1,
	"AsyncFunction":                                          1,
	"AsyncGeneratorFunction":                                 1,
	"AsyncGeneratorPrototype.next":                           1,
	"AsyncGeneratorPrototype.return":                         1,
	"AsyncGeneratorPrototype.throw":                          1,
	"Atomics.add":                                            3,
	"Atomics.and":                                            3,
	"Atomics.compareExchange":                                4,
	"Atomics.exchange":                                       3,
	"Atomics.isLockFree":                                     1,
	"Atomics.load":                                           2,
	"Atomics.notify":                                         3,
	"Atomics.or":                                             3,
	"Atomics.pause":                                          0,
	"Atomics.store":                                          3,
	"Atomics.sub":                                            3,
	"Atomics.wait":                                           4,
	"Atomics.waitAsync":                                      4,
	"Atomics.xor":                                            3,
	"BigInt":                                                 1,
	"BigInt.asIntN":                                          2,
	"BigInt.asUintN":                                         2,
	"BigInt.prototype.toString":                              0,
	"BigInt.prototype.valueOf":                               0,
	"BigInt64Array":                                          3,
	"BigUint64Array":                                         3,
	"Boolean":                                                1,
	"Boolean.prototype.toString":                             0,
	"Boolean.prototype.valueOf":                              0,
	"DataView":                                               1,
	"DataView.prototype.getBigInt64":                         1,
	"DataView.prototype.getBigUint64":                        1,
	"DataView.prototype.getFloat16":                          1,
	"DataView.prototype.getFloat32":                          1,
	"DataView.prototype.getFloat64":                          1,
	"DataView.prototype.getInt32":                            1,
	"DataView.prototype.getInt8":                             1,
	"DataView.prototype.getUint16":                           1,
	"DataView.prototype.getUint32":                           1,
	"DataView.prototype.getUint8":                            1,
	"DataView.prototype.setBigInt64":                         2,
	"DataView.prototype.setFloat16":                          2,
	"DataView.prototype.setFloat32":                          2,
	"DataView.prototype.setFloat64":                          2,
	"DataView.prototype.setInt16":                            2,
	"DataView.prototype.setInt32":                            2,
	"DataView.prototype.setInt8":                             2,
	"DataView.prototype.setUint16":                           2,
	"DataView.prototype.setUint32":                           2,
	"DataView.prototype.setUint8":                            2,
	"Date":                                                   7,
	"Date.UTC":                                               7,
	"Date.parse":                                             1,
	"Date.prototype.getDate":                                 0,
	"Date.prototype.getDay":                                  0,
	"Date.prototype.getFullYear":                             0,
	"Date.prototype.getHours":                                0,
	"Date.prototype.getMilliseconds":                         0,
	"Date.prototype.getMinutes":                              0,
	"Date.prototype.getMonth":                                0,
	"Date.prototype.getSeconds":                              0,
	"Date.prototype.getTime":                                 0,
	"Date.prototype.getTimezoneOffset":                       0,
	"Date.prototype.getUTCDate":                              0,
	"Date.prototype.getUTCDay":                               0,
	"Date.prototype.getUTCFullYear":                          0,
	"Date.prototype.getUTCHours":                             0,
	"Date.prototype.getUTCMilliseconds":                      0,
	"Date.prototype.getUTCMinutes":                           0,
	"Date.prototype.getUTCMonth":                             0,
	"Date.prototype.getUTCSeconds":                           0,
	"Date.prototype.setDate":                                 1,
	"Date.prototype.setFullYear":                             3,
	"Date.prototype.setHours":                                4,
	"Date.prototype.setMilliseconds":                         1,
	"Date.prototype.setMinutes":                              3,
	"Date.prototype.setMonth":                                2,
	"Date.prototype.setSeconds":                              2,
	"Date.prototype.setTime":                                 1,
	"Date.prototype.setUTCDate":                              1,
	"Date.prototype.setUTCFullYear":                          3,
	"Date.prototype.setUTCHours":                             4,
	"Date.prototype.setUTCMilliseconds":                      1,
	"Date.prototype.setUTCMinutes":                           3,
	"Date.prototype.setUTCMonth":                             2,
	"Date.prototype.setUTCSeconds":                           2,
	"Date.prototype.setYear":                                 1,
	"Date.prototype.toDateString":                            0,
	"Date.prototype.toJSON":                                  1,
	"Date.prototype.toLocaleDateString":                      0,
	"Date.prototype.toLocaleString":                          0,
	"Date.prototype.toLocaleTimeString":                      0,
	"Date.prototype.toString":                                0,
	"Date.prototype.toTemporalInstant":                       0,
	"Date.prototype.toTimeString":                            0,
	"Date.prototype.toUTCString":                             0,
	"Date.prototype.valueOf":                                 0,
	"DisposableStack":                                        0,
	"DisposableStack.prototype.adopt":                        2,
	"DisposableStack.prototype.defer":                        1,
	"DisposableStack.prototype.dispose":                      0,
	"DisposableStack.prototype.move":                         0,
	"DisposableStack.prototype.use":                          1,
	"Error.isError":                                          1,
	"Error.prototype.toString":                               0,
	"EvalError":                                              1,
	"FinalizationRegistry":                                   1,
	"FinalizationRegistry.prototype.register":                2,
	"FinalizationRegistry.prototype.unregister":              1,
	"Float32Array":                                           3,
	"Float64Array":                                           3,
	"Function.prototype":                                     0,
	"Function.prototype.apply":                               2,
	"Function.prototype.bind":                                1,
	"GeneratorFunction":                                      1,
	"GeneratorPrototype.next":                                1,
	"GeneratorPrototype.return":                              1,
	"GeneratorPrototype.throw":                               1,
	"Int16Array":                                             3,
	"Int32Array":                                             3,
	"Int8Array":                                              3,
	"Iterator":                                               0,
	"Iterator.concat":                                        0,
	"Iterator.from":                                          1,
	"Iterator.prototype.chunks":                              1,
	"Iterator.prototype.drop":                                1,
	"Iterator.prototype.every":                               1,
	"Iterator.prototype.filter":                              1,
	"Iterator.prototype.find":                                1,
	"Iterator.prototype.flatMap":                             1,
	"Iterator.prototype.forEach":                             1,
	"Iterator.prototype.includes":                            1,
	"Iterator.prototype.join":                                1,
	"Iterator.prototype.map":                                 1,
	"Iterator.prototype.reduce":                              1,
	"Iterator.prototype.some":                                1,
	"Iterator.prototype.take":                                1,
	"Iterator.prototype.toArray":                             0,
	"Iterator.prototype.windows":                             1,
	"Iterator.zip":                                           1,
	"Iterator.zipKeyed":                                      1,
	"JSON.isRawJSON":                                         1,
	"JSON.parse":                                             2,
	"JSON.rawJSON":                                           1,
	"JSON.stringify":                                         3,
	"Map":                                                    0,
	"Map.groupBy":                                            2,
	"Map.prototype.clear":                                    0,
	"Map.prototype.delete":                                   1,
	"Map.prototype.entries":                                  0,
	"Map.prototype.forEach":                                  1,
	"Map.prototype.get":                                      1,
	"Map.prototype.getOrInsert":                              2,
	"Map.prototype.getOrInsertComputed":                      2,
	"Map.prototype.has":                                      1,
	"Map.prototype.keys":                                     0,
	"Map.prototype.set":                                      2,
	"Map.prototype.values":                                   0,
	"MapIteratorProto.next":                                  0,
	"Math.abs":                                               1,
	"Math.acos":                                              1,
	"Math.acosh":                                             1,
	"Math.asin":                                              1,
	"Math.asinh":                                             1,
	"Math.atan":                                              1,
	"Math.atan2":                                             2,
	"Math.atanh":                                             1,
	"Math.cbrt":                                              1,
	"Math.ceil":                                              1,
	"Math.clz32":                                             1,
	"Math.cos":                                               1,
	"Math.cosh":                                              1,
	"Math.exp":                                               1,
	"Math.expm1":                                             1,
	"Math.f16round":                                          1,
	"Math.floor":                                             1,
	"Math.fround":                                            1,
	"Math.hypot":                                             2,
	"Math.imul":                                              2,
	"Math.log":                                               1,
	"Math.log10":                                             1,
	"Math.log1p":                                             1,
	"Math.log2":                                              1,
	"Math.max":                                               2,
	"Math.min":                                               2,
	"Math.pow":                                               2,
	"Math.random":                                            0,
	"Math.round":                                             1,
	"Math.sign":                                              1,
	"Math.sin":                                               1,
	"Math.sinh":                                              1,
	"Math.sqrt":                                              1,
	"Math.sumPrecise":                                        1,
	"Math.tan":                                               1,
	"Math.tanh":                                              1,
	"Math.trunc":                                             1,
	"Number":                                                 1,
	"Number.isFinite":                                        1,
	"Number.isInteger":                                       1,
	"Number.isNaN":                                           1,
	"Number.isSafeInteger":                                   1,
	"Number.prototype.toExponential":                         1,
	"Number.prototype.toFixed":                               1,
	"Number.prototype.toLocaleString":                        0,
	"Number.prototype.toPrecision":                           1,
	"Number.prototype.toString":                              1,
	"Number.prototype.valueOf":                               0,
	"Object":                                                 1,
	"Object.assign":                                          2,
	"Object.create":                                          2,
	"Object.defineProperties":                                2,
	"Object.defineProperty":                                  3,
	"Object.entries":                                         1,
	"Object.freeze":                                          1,
	"Object.fromEntries":                                     1,
	"Object.getOwnPropertyDescriptor":                        2,
	"Object.getOwnPropertyDescriptors":                       1,
	"Object.getOwnPropertyNames":                             1,
	"Object.getOwnPropertySymbols":                           1,
	"Object.getPrototypeOf":                                  1,
	"Object.groupBy":                                         2,
	"Object.hasOwn":                                          2,
	"Object.is":                                              2,
	"Object.isExtensible":                                    1,
	"Object.isFrozen":                                        1,
	"Object.isSealed":                                        1,
	"Object.keys":                                            1,
	"Object.preventExtensions":                               1,
	"Object.prototype.__defineGetter__":                      2,
	"Object.prototype.__defineSetter__":                      2,
	"Object.prototype.__lookupGetter__":                      1,
	"Object.prototype.__lookupSetter__":                      1,
	"Object.prototype.hasOwnProperty":                        1,
	"Object.prototype.isPrototypeOf":                         1,
	"Object.prototype.toString":                              0,
	"Object.seal":                                            1,
	"Object.setPrototypeOf":                                  2,
	"Object.values":                                          1,
	"Promise":                                                1,
	"Promise.all":                                            1,
	"Promise.allKeyed":                                       1,
	"Promise.allSettled":                                     1,
	"Promise.allSettledKeyed":                                1,
	"Promise.any":                                            1,
	"Promise.prototype.catch":                                1,
	"Promise.prototype.finally":                              1,
	"Promise.prototype.then":                                 2,
	"Promise.race":                                           1,
	"Promise.reject":                                         1,
	"Promise.resolve":                                        1,
	"Promise.try":                                            1,
	"Proxy":                                                  2,
	"Proxy.revocable":                                        2,
	"RangeError":                                             1,
	"ReferenceError":                                         1,
	"Reflect.apply":                                          3,
	"Reflect.construct":                                      2,
	"Reflect.defineProperty":                                 3,
	"Reflect.deleteProperty":                                 2,
	"Reflect.get":                                            2,
	"Reflect.getOwnPropertyDescriptor":                       2,
	"Reflect.getPrototypeOf":                                 1,
	"Reflect.has":                                            2,
	"Reflect.isExtensible":                                   1,
	"Reflect.ownKeys":                                        1,
	"Reflect.preventExtensions":                              1,
	"Reflect.set":                                            3,
	"Reflect.setPrototypeOf":                                 2,
	"RegExp":                                                 2,
	"RegExp.escape":                                          1,
	"RegExp.prototype.exec":                                  1,
	"RegExp.prototype.test":                                  1,
	"RegExp.prototype.toString":                              0,
	"RegExpStringIteratorProto.next":                         0,
	"Set":                                                    0,
	"Set.prototype.add":                                      1,
	"Set.prototype.clear":                                    0,
	"Set.prototype.delete":                                   1,
	"Set.prototype.difference":                               1,
	"Set.prototype.entries":                                  0,
	"Set.prototype.forEach":                                  1,
	"Set.prototype.has":                                      1,
	"Set.prototype.intersection":                             1,
	"Set.prototype.isDisjointFrom":                           1,
	"Set.prototype.isSubsetOf":                               1,
	"Set.prototype.isSupersetOf":                             1,
	"Set.prototype.symmetricDifference":                      1,
	"Set.prototype.union":                                    1,
	"Set.prototype.values":                                   0,
	"SetIteratorProto.next":                                  0,
	"ShadowRealm":                                            0,
	"ShadowRealm.prototype.evaluate":                         1,
	"ShadowRealm.prototype.importValue":                      2,
	"SharedArrayBuffer":                                      1,
	"SharedArrayBuffer.prototype.grow":                       1,
	"SharedArrayBuffer.prototype.slice":                      2,
	"String":                                                 1,
	"String.fromCharCode":                                    1,
	"String.fromCodePoint":                                   1,
	"String.prototype.at":                                    1,
	"String.prototype.charAt":                                1,
	"String.prototype.charCodeAt":                            1,
	"String.prototype.codePointAt":                           1,
	"String.prototype.concat":                                1,
	"String.prototype.endsWith":                              1,
	"String.prototype.includes":                              1,
	"String.prototype.indexOf":                               1,
	"String.prototype.isWellFormed":                          0,
	"String.prototype.lastIndexOf":                           1,
	"String.prototype.localeCompare":                         1,
	"String.prototype.matchAll":                              1,
	"String.prototype.normalize":                             0,
	"String.prototype.padEnd":                                1,
	"String.prototype.padStart":                              1,
	"String.prototype.repeat":                                1,
	"String.prototype.replace":                               2,
	"String.prototype.replaceAll":                            2,
	"String.prototype.slice":                                 2,
	"String.prototype.startsWith":                            1,
	"String.prototype.substring":                             2,
	"String.prototype.toLocaleLowerCase":                     0,
	"String.prototype.toLocaleUpperCase":                     0,
	"String.prototype.toString":                              0,
	"String.prototype.toWellFormed":                          0,
	"String.prototype.trimEnd":                               0,
	"String.prototype.trimStart":                             0,
	"String.prototype.valueOf":                               0,
	"String.raw":                                             1,
	"StringIteratorProto.next":                               0,
	"SuppressedError":                                        3,
	"SyntaxError":                                            1,
	"Temporal.Duration":                                      0,
	"Temporal.Duration.compare":                              2,
	"Temporal.Duration.from":                                 1,
	"Temporal.Duration.prototype.abs":                        0,
	"Temporal.Duration.prototype.add":                        1,
	"Temporal.Duration.prototype.negated":                    0,
	"Temporal.Duration.prototype.round":                      1,
	"Temporal.Duration.prototype.subtract":                   1,
	"Temporal.Duration.prototype.toJSON":                     0,
	"Temporal.Duration.prototype.toLocaleString":             0,
	"Temporal.Duration.prototype.toString":                   0,
	"Temporal.Duration.prototype.total":                      1,
	"Temporal.Duration.prototype.valueOf":                    0,
	"Temporal.Duration.prototype.with":                       1,
	"Temporal.Instant":                                       1,
	"Temporal.Instant.compare":                               2,
	"Temporal.Instant.from":                                  1,
	"Temporal.Instant.fromEpochMilliseconds":                 1,
	"Temporal.Instant.fromEpochNanoseconds":                  1,
	"Temporal.Instant.prototype.add":                         1,
	"Temporal.Instant.prototype.equals":                      1,
	"Temporal.Instant.prototype.round":                       1,
	"Temporal.Instant.prototype.since":                       1,
	"Temporal.Instant.prototype.subtract":                    1,
	"Temporal.Instant.prototype.toJSON":                      0,
	"Temporal.Instant.prototype.toLocaleString":              0,
	"Temporal.Instant.prototype.toString":                    0,
	"Temporal.Instant.prototype.toZonedDateTimeISO":          1,
	"Temporal.Instant.prototype.until":                       1,
	"Temporal.Instant.prototype.valueOf":                     0,
	"Temporal.Now.instant":                                   0,
	"Temporal.Now.plainDateISO":                              0,
	"Temporal.Now.plainDateTimeISO":                          0,
	"Temporal.Now.plainTimeISO":                              0,
	"Temporal.Now.timeZoneId":                                0,
	"Temporal.Now.zonedDateTimeISO":                          0,
	"Temporal.PlainDate":                                     3,
	"Temporal.PlainDate.compare":                             2,
	"Temporal.PlainDate.from":                                1,
	"Temporal.PlainDate.prototype.add":                       1,
	"Temporal.PlainDate.prototype.equals":                    1,
	"Temporal.PlainDate.prototype.since":                     1,
	"Temporal.PlainDate.prototype.subtract":                  1,
	"Temporal.PlainDate.prototype.toJSON":                    0,
	"Temporal.PlainDate.prototype.toLocaleString":            0,
	"Temporal.PlainDate.prototype.toPlainDateTime":           0,
	"Temporal.PlainDate.prototype.toPlainMonthDay":           0,
	"Temporal.PlainDate.prototype.toPlainYearMonth":          0,
	"Temporal.PlainDate.prototype.toString":                  0,
	"Temporal.PlainDate.prototype.toZonedDateTime":           1,
	"Temporal.PlainDate.prototype.until":                     1,
	"Temporal.PlainDate.prototype.valueOf":                   0,
	"Temporal.PlainDate.prototype.with":                      1,
	"Temporal.PlainDate.prototype.withCalendar":              1,
	"Temporal.PlainDateTime":                                 3,
	"Temporal.PlainDateTime.compare":                         2,
	"Temporal.PlainDateTime.from":                            1,
	"Temporal.PlainDateTime.prototype.add":                   1,
	"Temporal.PlainDateTime.prototype.equals":                1,
	"Temporal.PlainDateTime.prototype.round":                 1,
	"Temporal.PlainDateTime.prototype.since":                 1,
	"Temporal.PlainDateTime.prototype.subtract":              1,
	"Temporal.PlainDateTime.prototype.toJSON":                0,
	"Temporal.PlainDateTime.prototype.toLocaleString":        0,
	"Temporal.PlainDateTime.prototype.toPlainDate":           0,
	"Temporal.PlainDateTime.prototype.toPlainTime":           0,
	"Temporal.PlainDateTime.prototype.toString":              0,
	"Temporal.PlainDateTime.prototype.toZonedDateTime":       1,
	"Temporal.PlainDateTime.prototype.until":                 1,
	"Temporal.PlainDateTime.prototype.valueOf":               0,
	"Temporal.PlainDateTime.prototype.with":                  1,
	"Temporal.PlainDateTime.prototype.withCalendar":          1,
	"Temporal.PlainDateTime.prototype.withPlainTime":         0,
	"Temporal.PlainMonthDay":                                 2,
	"Temporal.PlainMonthDay.from":                            1,
	"Temporal.PlainMonthDay.prototype.equals":                1,
	"Temporal.PlainMonthDay.prototype.toJSON":                0,
	"Temporal.PlainMonthDay.prototype.toLocaleString":        0,
	"Temporal.PlainMonthDay.prototype.toPlainDate":           1,
	"Temporal.PlainMonthDay.prototype.toString":              0,
	"Temporal.PlainMonthDay.prototype.valueOf":               0,
	"Temporal.PlainMonthDay.prototype.with":                  1,
	"Temporal.PlainTime":                                     0,
	"Temporal.PlainTime.compare":                             2,
	"Temporal.PlainTime.from":                                1,
	"Temporal.PlainTime.prototype.add":                       1,
	"Temporal.PlainTime.prototype.equals":                    1,
	"Temporal.PlainTime.prototype.round":                     1,
	"Temporal.PlainTime.prototype.since":                     1,
	"Temporal.PlainTime.prototype.subtract":                  1,
	"Temporal.PlainTime.prototype.toJSON":                    0,
	"Temporal.PlainTime.prototype.toLocaleString":            0,
	"Temporal.PlainTime.prototype.toString":                  0,
	"Temporal.PlainTime.prototype.until":                     1,
	"Temporal.PlainTime.prototype.valueOf":                   0,
	"Temporal.PlainTime.prototype.with":                      1,
	"Temporal.PlainYearMonth":                                2,
	"Temporal.PlainYearMonth.compare":                        2,
	"Temporal.PlainYearMonth.from":                           1,
	"Temporal.PlainYearMonth.prototype.add":                  1,
	"Temporal.PlainYearMonth.prototype.equals":               1,
	"Temporal.PlainYearMonth.prototype.since":                1,
	"Temporal.PlainYearMonth.prototype.subtract":             1,
	"Temporal.PlainYearMonth.prototype.toJSON":               0,
	"Temporal.PlainYearMonth.prototype.toLocaleString":       0,
	"Temporal.PlainYearMonth.prototype.toPlainDate":          1,
	"Temporal.PlainYearMonth.prototype.toString":             0,
	"Temporal.PlainYearMonth.prototype.until":                1,
	"Temporal.PlainYearMonth.prototype.valueOf":              0,
	"Temporal.PlainYearMonth.prototype.with":                 1,
	"Temporal.ZonedDateTime":                                 2,
	"Temporal.ZonedDateTime.compare":                         2,
	"Temporal.ZonedDateTime.from":                            1,
	"Temporal.ZonedDateTime.prototype.add":                   1,
	"Temporal.ZonedDateTime.prototype.equals":                1,
	"Temporal.ZonedDateTime.prototype.getTimeZoneTransition": 1,
	"Temporal.ZonedDateTime.prototype.round":                 1,
	"Temporal.ZonedDateTime.prototype.since":                 1,
	"Temporal.ZonedDateTime.prototype.startOfDay":            0,
	"Temporal.ZonedDateTime.prototype.subtract":              1,
	"Temporal.ZonedDateTime.prototype.toInstant":             0,
	"Temporal.ZonedDateTime.prototype.toJSON":                0,
	"Temporal.ZonedDateTime.prototype.toLocaleString":        0,
	"Temporal.ZonedDateTime.prototype.toPlainDate":           0,
	"Temporal.ZonedDateTime.prototype.toPlainDateTime":       0,
	"Temporal.ZonedDateTime.prototype.toPlainTime":           0,
	"Temporal.ZonedDateTime.prototype.toString":              0,
	"Temporal.ZonedDateTime.prototype.until":                 1,
	"Temporal.ZonedDateTime.prototype.valueOf":               0,
	"Temporal.ZonedDateTime.prototype.with":                  1,
	"Temporal.ZonedDateTime.prototype.withCalendar":          1,
	"Temporal.ZonedDateTime.prototype.withPlainTime":         0,
	"Temporal.ZonedDateTime.prototype.withTimeZone":          1,
	"ThrowTypeError":                                         0,
	"TypeError":                                              1,
	"TypedArray":                                             0,
	"TypedArray.from":                                        1,
	"TypedArray.of":                                          0,
	"TypedArray.prototype.at":                                1,
	"TypedArray.prototype.copyWithin":                        2,
	"TypedArray.prototype.entries":                           0,
	"TypedArray.prototype.every":                             1,
	"TypedArray.prototype.fill":                              1,
	"TypedArray.prototype.filter":                            1,
	"TypedArray.prototype.find":                              1,
	"TypedArray.prototype.findIndex":                         1,
	"TypedArray.prototype.forEach":                           1,
	"TypedArray.prototype.includes":                          1,
	"TypedArray.prototype.indexOf":                           1,
	"TypedArray.prototype.join":                              1,
	"TypedArray.prototype.keys":                              0,
	"TypedArray.prototype.lastIndexOf":                       1,
	"TypedArray.prototype.map":                               1,
	"TypedArray.prototype.reduce":                            1,
	"TypedArray.prototype.reduceRight":                       1,
	"TypedArray.prototype.reverse":                           0,
	"TypedArray.prototype.set":                               1,
	"TypedArray.prototype.slice":                             2,
	"TypedArray.prototype.some":                              1,
	"TypedArray.prototype.sort":                              1,
	"TypedArray.prototype.subarray":                          2,
	"TypedArray.prototype.toLocaleString":                    0,
	"TypedArray.prototype.toReversed":                        0,
	"TypedArray.prototype.toSorted":                          1,
	"TypedArray.prototype.values":                            0,
	"TypedArray.prototype.with":                              2,
	"URIError":                                               1,
	"Uint16Array":                                            3,
	"Uint32Array":                                            3,
	"Uint8Array":                                             3,
	"Uint8Array.fromBase64":                                  1,
	"Uint8Array.fromHex":                                     1,
	"Uint8Array.prototype.setFromBase64":                     1,
	"Uint8Array.prototype.setFromHex":                        1,
	"Uint8Array.prototype.toBase64":                          0,
	"Uint8Array.prototype.toHex":                             0,
	"Uint8ClampedArray":                                      3,
	"WeakMap":                                                0,
	"WeakMap.prototype.delete":                               1,
	"WeakMap.prototype.get":                                  1,
	"WeakMap.prototype.getOrInsert":                          2,
	"WeakMap.prototype.getOrInsertComputed":                  2,
	"WeakMap.prototype.has":                                  1,
	"WeakMap.prototype.set":                                  2,
	"WeakRef":                                                1,
	"WeakRef.prototype.deref":                                0,
	"WeakSet":                                                0,
	"WeakSet.prototype.add":                                  1,
	"WeakSet.prototype.delete":                               1,
	"WeakSet.prototype.has":                                  1,
	"decodeURI":                                              1,
	"decodeURIComponent":                                     1,
	"encodeURI":                                              1,
	"encodeURIComponent":                                     1,
	"isFinite":                                               1,
	"isNaN":                                                  1,
	"parseFloat":                                             1,
	"parseInt":                                               2,
	"sliceToImmutable":                                       2,
	"transferToImmutable":                                    0,
}

// walkBuiltinLengthTable 以 "根.路径" 为键遍历解码后的表, 顺带做形状检查。
// dup 报告重复键, shape 收集形状问题 (空组 / 路径首尾有点 / length 越界 / 哨兵缺失)。
func walkBuiltinLengthTable(t *testing.T) (flat map[string]int, dup []string, shape []string) {
	t.Helper()
	flat = make(map[string]int, len(legacyFlatLengths))
	n := builtinLengthGroupCount()
	if n == 0 {
		t.Fatal("表为空")
	}
	for i := 0; i < n; i++ {
		g := builtinLengthGroupAt(i)
		root := g.root()
		if root == "" {
			shape = append(shape, fmt.Sprintf("第 %d 组根名为空", i))
			continue
		}
		before := len(flat)
		g.forEach(func(path string, length int) {
			if path != "" {
				if path[0] == '.' || path[len(path)-1] == '.' {
					shape = append(shape, fmt.Sprintf("%s: 路径 %q 首尾有点", root, path))
				}
				if strings.Contains(path, "..") {
					shape = append(shape, fmt.Sprintf("%s: 路径 %q 有连续点", root, path))
				}
			}
			if length < 0 || length > 16 {
				shape = append(shape, fmt.Sprintf("%s.%s: length %d 越界", root, path, length))
			}
			key := root
			if path != "" {
				key = root + "." + path
			}
			if prev, isDup := flat[key]; isDup {
				dup = append(dup, fmt.Sprintf("%s (%d/%d)", key, prev, length))
			}
			flat[key] = length
		})
		if len(flat) == before {
			shape = append(shape, fmt.Sprintf("根 %q 是空组", root))
		}
	}
	return flat, dup, shape
}

// TestBuiltinLengthGroupedTableParity 把解码后的表展平回 "根.路径" 形式，与冻结
// 快照逐条比对：缺失、多余、值不等三类差异都要报出来（不是只报第一个）。
//
// 这是"搬运 557 条不出错"的唯一机械保证: 语义探针只抽查 19 条, 抓不到漏条。
func TestBuiltinLengthGroupedTableParity(t *testing.T) {
	flat, dup, shape := walkBuiltinLengthTable(t)
	if len(dup) > 0 {
		t.Fatalf("表里有重复条目: %v", dup)
	}
	if len(shape) > 0 {
		t.Errorf("表形状问题 %d 处: %v", len(shape), shape)
	}

	var missing, extra, changed []string
	for k, want := range legacyFlatLengths {
		got, ok := flat[k]
		if !ok {
			missing = append(missing, k)
			continue
		}
		if got != want {
			changed = append(changed, fmt.Sprintf("%s: %d→%d", k, want, got))
		}
	}
	for k := range flat {
		if _, ok := legacyFlatLengths[k]; !ok {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	sort.Strings(changed)

	if len(missing) > 0 {
		t.Errorf("迁移丢失 %d 条: %v", len(missing), missing)
	}
	if len(extra) > 0 {
		t.Errorf("迁移多出 %d 条: %v", len(extra), extra)
	}
	if len(changed) > 0 {
		t.Errorf("%d 条值被改动: %v", len(changed), changed)
	}
	if got, want := len(flat), len(legacyFlatLengths); got != want {
		t.Fatalf("展平条目数 %d, 快照 %d", got, want)
	}
}

// TestBuiltinLengthBlobWellFormed 校验字节流本身能被完整、无越界地解码。
//
// 为什么单列: 表体是纯字节字面量, 最典型的错误是"少写一行字节" —— 解码会
// 在 buffer 末尾被长度下界截断而**静默丢条**, 语义探针 (只抽查 19 条) 抓不到。
// 这条要求每组: 根名合法、以哨兵收尾、哨兵之后无残留字节、至少有 1 条。
func TestBuiltinLengthBlobWellFormed(t *testing.T) {
	if len(builtinLengthOffsets) < 2 {
		t.Fatal("偏移表为空")
	}
	if last := int(builtinLengthOffsets[len(builtinLengthOffsets)-1]); last != len(builtinLengthBlob) {
		t.Fatalf("偏移表末项 %d 不等于 blob 长度 %d", last, len(builtinLengthBlob))
	}
	for i := 0; i < len(builtinLengthOffsets)-1; i++ {
		start, end := builtinLengthOffsets[i], builtinLengthOffsets[i+1]
		if start >= end {
			t.Fatalf("第 %d 组偏移非单调: %d..%d", i, start, end)
		}
		buf := builtinLengthBlob[start:end]
		rootLen := readInt(buf)
		if rootLen <= 0 || 4+rootLen > len(buf) {
			t.Fatalf("第 %d 组根名长度非法: %d (组长 %d)", i, rootLen, len(buf))
		}
		root := string(buf[4 : 4+rootLen])
		off := 4 + rootLen
		entries := 0
		terminated := false
		for off+4 <= len(buf) {
			plen := readInt(buf[off:])
			off += 4
			if plen == lengthSentinel {
				terminated = true
				break
			}
			if plen < 0 || off+plen+4 > len(buf) {
				t.Fatalf("第 %d 组 %s: 第 %d 条路径长度越界 (%d)", i, root, entries, plen)
			}
			off += plen + 4
			entries++
		}
		if !terminated {
			t.Errorf("第 %d 组 %s: 没有哨兵收尾", i, root)
		}
		if entries == 0 {
			t.Errorf("第 %d 组 %s: 零条目", i, root)
		}
		if off != len(buf) {
			t.Errorf("第 %d 组 %s: 哨兵之后还有 %d 字节残留", i, root, len(buf)-off)
		}
	}
}

// TestBuiltinLengthGroupCountStable 钉住组数: 71 组对应 71 个根绑定名。
// 分组的意义就是"根只解析一次", 组数若异常 (例如误把平表又拆成一条一组),
// 这条会第一时间红, 而不是等到 bench 上发现没收益。
func TestBuiltinLengthGroupCountStable(t *testing.T) {
	const wantGroups = 71
	if got := builtinLengthGroupCount(); got != wantGroups {
		t.Fatalf("组数 %d, 期望 %d (根名个数)", got, wantGroups)
	}
}

// TestBuiltinLengthSentinelNotColliding 断言哨兵值不与任何真实 length 冲突。
// 规范 length 恒 >= 0, 所以用负数当哨兵是安全的; 这条把它钉住, 防止有人
// 改成 0 或正数而让某条 length 恰好等于哨兵时静默截断。
func TestBuiltinLengthSentinelNotColliding(t *testing.T) {
	if lengthSentinel >= 0 {
		t.Fatalf("哨兵必须为负数, 实为 %d", lengthSentinel)
	}
	for k, v := range legacyFlatLengths {
		if v == lengthSentinel {
			t.Fatalf("%s 的 length 与哨兵冲突: %d", k, v)
		}
	}
}
