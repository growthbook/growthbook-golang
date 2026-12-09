package value

import (
	"encoding/json"
	"math"
	"reflect"
	"strings"
)

// Value represents Grothbok's internal set of allowed values.
// Both in rules/conditions and attributes.
// They follow JS behaviour for casting, as our calculations should result
// into exact same values as main JS Growthbook SDKs.
type Value interface {
	//Type results to ValueType enum
	Type() ValueType
	// Cast to other types, similarly to JS
	Cast(ValueType) Value
	// String convert to string representation
	String() string
}

type ValueType int

const (
	NullType ValueType = iota
	BoolType
	NumType
	StrType
	ArrType
	ObjType
)

func New(a any) Value {
	if a == nil {
		return Null()
	}
	switch v := a.(type) {
	case Value:
		return v
	default:
		return fromAny(a)
	}
}

// ToAny converts a Value back to plain Go types: nil, bool, float64,
// string, []any and map[string]any. Inverse of New.
func ToAny(v Value) any {
	switch t := v.(type) {
	case BoolValue:
		return bool(t)
	case NumValue:
		return float64(t)
	case StrValue:
		return string(t)
	case ArrValue:
		arr := make([]any, len(t))
		for i, e := range t {
			arr[i] = ToAny(e)
		}
		return arr
	case ObjValue:
		obj := make(map[string]any, len(t))
		for k, e := range t {
			obj[k] = ToAny(e)
		}
		return obj
	default:
		return nil
	}
}

func Equal(v1, v2 Value) bool {
	if v1.Type() != v2.Type() {
		return false
	}
	switch v1.Type() {
	case ArrType:
		a1, a2 := v1.(ArrValue), v2.(ArrValue)
		if len(a1) != len(a2) {
			return false
		}
		for i, v := range a1 {
			if !Equal(v, a2[i]) {
				return false
			}
		}
		return true
	case ObjType:
		o1, o2 := v1.(ObjValue), v2.(ObjValue)
		if len(o1) != len(o2) {
			return false
		}
		for k, v := range o1 {
			other, ok := o2[k]
			if !ok || !Equal(v, other) {
				return false
			}
		}
		return true
	default:
		return v1 == v2
	}
}

// maxSafeInt is JS Number.MAX_SAFE_INTEGER (2^53 - 1), the largest integer
// float64 holds exactly.
const maxSafeInt = 1<<53 - 1

func fromAny(a any) Value {
	if n, ok := a.(json.Number); ok {
		f, err := n.Float64()
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			// Invalid, out of float64 range (e.g. 1e400) or spelled as
			// NaN/Inf, which Float64 accepts: keep the text, as NaN and ±Inf
			// would make attributes unmarshalable to JSON.
			return Str(string(n))
		}
		// Integers float64 can't hold exactly (e.g. 19-digit snowflake IDs)
		// stay strings, so they hash and export unrounded.
		if math.Abs(f) > maxSafeInt && !strings.ContainsAny(string(n), ".eE") {
			return Str(string(n))
		}
		return Num(f)
	}
	ref := reflect.ValueOf(a)
	switch {
	case ref.CanFloat():
		return Num(ref.Float())
	case ref.CanInt():
		return Num(ref.Int())
	case ref.CanUint():
		return Num(ref.Uint())
	}
	switch ref.Kind() {
	case reflect.Bool:
		return Bool(ref.Bool())
	case reflect.String:
		return Str(ref.String())
	case reflect.Array, reflect.Slice:
		var a []Value
		for i := 0; i < ref.Len(); i++ {
			a = append(a, fromAny(ref.Index(i).Interface()))
		}
		return ArrValue(a)
	case reflect.Map:
		obj := ObjValue{}

		iter := ref.MapRange()
		for iter.Next() {
			k := iter.Key()
			if k.Kind() != reflect.String {
				continue
			}
			v := iter.Value()
			obj[k.String()] = fromAny(v.Interface())
		}
		return obj
	default:
		return Null()
	}
}
