package vm

import (
	"math"

	"github.com/14752222/Gox/object"
)

// toPrimitiveE 按规范 ToPrimitive(v, hint) 转原语, 钩子抛错以 *ThrowError
// 传播 (可被 try/catch 接住)。原语直通。
func (vm *VM) toPrimitiveE(v object.Value, hint string) (object.Value, error) {
	if object.IsPrimitiveValue(v) {
		return v, nil
	}
	p, thrown := object.ToPrimitive(v, hint)
	if thrown != nil {
		if e, ok := thrown.(*object.Error); ok && e.Original != nil {
			thrown = e.Original
		}
		return nil, &ThrowError{Value: thrown}
	}
	return p, nil
}

// toNumberChecked 实现规范 ToNumber (对象先 ToPrimitive(number) 再转数字):
// Symbol / BigInt 抛 TypeError, 用户 valueOf/toString/@@toPrimitive 抛错
// 原样传播。
func (vm *VM) toNumberChecked(v object.Value) (float64, error) {
	switch t := v.(type) {
	case *object.Number:
		return t.Value, nil
	case *object.String:
		return object.ParseJSNumber(t.Value), nil
	case *object.Boolean:
		if t.Value {
			return 1, nil
		}
		return 0, nil
	case *object.Null:
		return 0, nil
	case *object.Undefined:
		return math.NaN(), nil
	case *object.Symbol:
		return 0, &ThrowError{Value: object.NewTypeError("Cannot convert a Symbol value to a number")}
	case *object.BigInt:
		return 0, &ThrowError{Value: object.NewTypeError("Cannot convert a BigInt value to a number")}
	}
	p, err := vm.toPrimitiveE(v, "number")
	if err != nil {
		return 0, err
	}
	if !object.IsPrimitiveValue(p) {
		return 0, &ThrowError{Value: object.NewTypeError("Cannot convert object to primitive value")}
	}
	return vm.toNumberChecked(p)
}

// recordBridgeThrown 把 ToPrimitive 的抛出值写入回调错误槽, 交后续
// checkCallbackErr 消费 (getIndex / setIndex 等无 error 返回通道的约定)。
func (vm *VM) recordBridgeThrown(thrown object.Value) {
	if e, ok := thrown.(*object.Error); ok && e.Original != nil {
		thrown = e.Original
	}
	object.SetCallbackError(&ThrowError{Value: thrown})
	object.SetCallbackErrorValue(thrown)
}

// toPropertyKeyChecked 实现规范 ToPropertyKey: 原语直通 (保留数字/符号键
// 给索引快路径与符号通道); 对象走 ToPrimitive(string) 后 Symbol 原样保留、
// 其余 ToString。返回 (键, 抛出值)。
func (vm *VM) toPropertyKeyChecked(v object.Value) (object.Value, object.Value) {
	if v == nil {
		return object.NewString("undefined"), nil
	}
	if object.IsPrimitiveValue(v) {
		return v, nil
	}
	p, thrown := object.ToPrimitive(v, "string")
	if thrown != nil {
		return nil, thrown
	}
	if _, ok := p.(*object.Symbol); ok {
		return p, nil
	}
	return object.NewString(object.ToString(p)), nil
}
