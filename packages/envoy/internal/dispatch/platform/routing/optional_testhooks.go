//go:build testhooks

package routing

import (
	"reflect"

	"github.com/danielgtaylor/huma/v2"
)

// Optional is a query key or a header that the request can leave out. Set says that the request gave
// it, with an empty value too where the field's tag allows one (allowEmptyValue:"true"). An input takes
// it where a row's query has a pointer, which Huma refuses as a parameter.
type Optional[T any] struct {
	Value T
	Set   bool
}

func (optional *Optional[T]) Receiver() reflect.Value {
	return reflect.ValueOf(&optional.Value).Elem()
}

func (optional *Optional[T]) OnParamSet(set bool, _ any) { optional.Set = set }

func (Optional[T]) Schema(registry huma.Registry) *huma.Schema {
	return registry.Schema(reflect.TypeFor[T](), true, "")
}

func (optional *Optional[T]) optionalParts() (set *bool, value reflect.Value) {
	return &optional.Set, optional.Receiver()
}
