//go:build testhooks

package routing

import "reflect"

// Generated marks op as an operation whose handler code is generated; only it sets the mark.
func Generated[I, O any](op Operation[I, O]) Operation[I, O] {
	op.generated = true
	return op
}

// Input is op's input as the server's decoder read it into request, for a handler that takes the
// request itself.
func (op Operation[I, O]) Input(request *Request) *I {
	input := new(I)
	_ = op.input().fill(reflect.ValueOf(input).Elem(), request)
	return input
}
