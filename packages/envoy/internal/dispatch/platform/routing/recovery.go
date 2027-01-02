package routing

import (
	"context"
	"errors"
	"fmt"
	"reflect"
)

// Recovery answers the repeat of a write that was committed under the same Idempotency-Key, from the point
// that the write kept with its rows. Recover makes one.
type Recovery struct {
	Replays Replays
	Answer  func(ctx context.Context, request *Request, point []byte) (Recovered, error)

	output reflect.Type
}

// Recovered is what a Recovery answers: the Body of its operation's output and the Status, which is 0 where
// the output states none.
type Recovered struct {
	Status int
	Body   any
}

// Replays says which repeats a Recovery answers, and what becomes of the first answer where the server
// still keeps it.
type Replays int

const (
	// ReplaysLost is a repeat whose first answer was lost. A kept answer goes back as it was kept.
	ReplaysLost Replays = iota + 1
	// ReplaysEach is each repeat of a success, which is always answered by the Recovery.
	ReplaysEach
	// ReplaysMerged is each repeat, and the server adds two things to the Recovery's answer: the members
	// that only the kept answer has, such as its advice, and the recipients of the comment or the message
	// that the answer is.
	ReplaysMerged
)

func (recovery *Recovery) fits(binding Binding) error {
	body, has := binding.output.FieldByName("Body")
	switch {
	case binding.hooks.AuthorizeStoredSuccess != nil:
		return errors.New("its binding gives a Recovery and AuthorizeStoredSuccess, and only one of them can answer a repeat")
	case recovery.output != binding.output:
		return fmt.Errorf("its Recovery answers a %s, and the operation a %s", recovery.output, binding.output)
	case !has || body.Type.Kind() == reflect.Func:
		return fmt.Errorf("its Recovery answers the Body of a %s, which has no JSON there", binding.output)
	}
	return nil
}
