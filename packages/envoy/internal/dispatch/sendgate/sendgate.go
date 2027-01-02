// Package sendgate carries a check that a write runs right before each attempt to send it, so a
// write that waits, or tries again after a refusal that sent nothing, sends nothing once the check
// refuses.
package sendgate

import (
	"context"
	"fmt"
)

type checkKey struct{}

// With answers ctx carrying check, which Check runs. A check that answers an error refuses the send.
func With(ctx context.Context, check func(context.Context) error) context.Context {
	return context.WithValue(ctx, checkKey{}, check)
}

// Check runs the check that ctx carries, with ctx, right before an attempt to send. It answers a
// *Refused where the check refuses, and nil where it allows the send or ctx carries no check.
func Check(ctx context.Context) error {
	check, ok := ctx.Value(checkKey{}).(func(context.Context) error)
	if !ok || check == nil {
		return nil
	}
	if err := check(ctx); err != nil {
		return &Refused{Err: err}
	}
	return nil
}

// Gated answers whether ctx carries a check, so a transport can send the write on a connection that
// it never used before: on such a connection the transport does not send the write again by itself,
// without a new check.
func Gated(ctx context.Context) bool {
	check, ok := ctx.Value(checkKey{}).(func(context.Context) error)
	return ok && check != nil
}

// Refused is a send that its check refused before the attempt began, so that no byte of the attempt
// was sent.
type Refused struct {
	Err error
}

func (e *Refused) Error() string {
	return fmt.Sprintf("the send was refused before it began: %v", e.Err)
}

func (e *Refused) Unwrap() error { return e.Err }
