package doctext

import (
	"context"
	"errors"
)

// Unanswered tells a text that was refused from a read or a write that did not happen. It gives back
// err where err says that the code that reads and writes Markdown gave no answer, and the error of ctx
// where ctx has ended. Otherwise it is nil: err is the refusal of a text, or nil.
func Unanswered(ctx context.Context, err error) error {
	if errors.Is(err, ErrNoAnswer) {
		return err
	}
	return ctx.Err()
}
