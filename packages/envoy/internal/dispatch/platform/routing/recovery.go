package routing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync/atomic"
)

// Recovery answers the repeat of a write that was committed under the same Idempotency-Key, from the point
// that the write kept with its rows. Recover makes one.
//
// Resumes is for a write of several commits that can stop between two of them: its repeat runs the handler
// again, which reads from the point what stands. Refuse writes each refusal of the request's key and each
// error of Answer, and the server's own form of a refusal goes out where it is nil. Its point is nil where
// the server read none.
type Recovery struct {
	Replays Replays
	Answer  func(ctx context.Context, request *Request, point []byte) (Recovered, error)
	Resumes bool
	Refuse  func(w http.ResponseWriter, r *http.Request, refusal error, point json.RawMessage)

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
	// ReplaysEach is each repeat of a success, which is always answered by the Recovery. Only a success that
	// says that it keeps no point (KeepNoRecoveryPoint) gives its kept answer, as AuthorizeStoredSuccess
	// judges it, so a binding can give both.
	ReplaysEach
	// ReplaysMerged is each repeat, and the server adds two things to the Recovery's answer: the members
	// that only the kept answer has, such as its advice, and the recipients of the comment or the message
	// that the answer is.
	ReplaysMerged
)

// Recover is the Recovery of an operation that answers an O and whose write keeps a P. replay reads what the
// write made and answers it as the write did: the server sends the Body of the O at its Status, or at the
// status that the operation declares, and none of its headers. It writes nothing again, and its error refuses
// the repeat. Huma does not read the repeat: it is the request that the first one was, and request holds what
// the chain read of it.
//
// P is a type of core.RecoveryPoint, whose core.RecoveryHandle keeps the point. A write with a point of its
// own adds the type there, and to keptPoint in the test of the projects that a request key names.
func Recover[P, O any](replay func(ctx context.Context, request *Request, point P) (*O, error), replays Replays) *Recovery {
	return &Recovery{Replays: replays, output: reflect.TypeFor[O](), Answer: func(ctx context.Context, request *Request, kept []byte) (Recovered, error) {
		var point P
		if err := json.Unmarshal(kept, &point); err != nil {
			return Recovered{}, fmt.Errorf("read a recovery point: %w", err)
		}
		output, err := replay(ctx, request, point)
		if err != nil {
			return Recovered{}, err
		}
		if output == nil {
			return Recovered{}, errors.New("the replay of a write answered no output and no error")
		}
		answered := reflect.ValueOf(output).Elem()
		recovered := Recovered{Body: answered.FieldByName("Body").Interface()}
		if status := answered.FieldByName("Status"); status.IsValid() && status.Kind() == reflect.Int {
			recovered.Status = int(status.Int())
		}
		return recovered, nil
	}}
}

// NoRecoveryPointKey is the context key of the mark that KeepNoRecoveryPoint sets.
type NoRecoveryPointKey struct{}

// KeepNoRecoveryPoint says that the success of this request keeps no recovery point, on purpose: a repeat gets
// the kept answer, as the operation's AuthorizeStoredSuccess judges it. A point that the request keeps too
// counts more.
func KeepNoRecoveryPoint(ctx context.Context) {
	if noPoint, keyed := ctx.Value(NoRecoveryPointKey{}).(*atomic.Bool); keyed {
		noPoint.Store(true)
	}
}

func (recovery *Recovery) fits(binding Binding) error {
	body, has := binding.output.FieldByName("Body")
	switch {
	case binding.hooks.AuthorizeStoredSuccess != nil && recovery.Replays != ReplaysEach:
		return errors.New("its binding gives a Recovery and AuthorizeStoredSuccess, and both stand together under ReplaysEach alone")
	case recovery.output != binding.output:
		return fmt.Errorf("its Recovery answers a %s, and the operation a %s", recovery.output, binding.output)
	case !has || body.Type.Kind() == reflect.Func:
		return fmt.Errorf("its Recovery answers the Body of a %s, which has no JSON there", binding.output)
	}
	return nil
}
