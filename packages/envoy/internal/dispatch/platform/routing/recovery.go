package routing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
)

// Recovery answers the repeat of a write that was committed under the same Idempotency-Key, from the point
// that the write kept with its rows. Recover makes one.
//
// Refuse writes each refusal of the request's key and each error of Answer, and the server's own form of a
// refusal goes out where it is nil. Its point is nil where the server read none. The point can be of another
// request of this caller under the key, since the refusal of a request still in flight goes out before its body
// is compared: the answer shows of it only what this caller may see.
//
// Where the operation's policy Resumes, which stands with ReplaysEach alone, a repeat with no kept answer runs the
// handler again in place of Answer, unless the point says that the write is finished (core.PointFinished).
type Recovery struct {
	Replays Replays
	Answer  func(ctx context.Context, request *Request, point []byte) (Recovered, error)
	Refuse  func(w http.ResponseWriter, r *http.Request, refusal error, point json.RawMessage)

	output reflect.Type
}

// Recovered is what a Recovery answers: the Body of its operation's output and the Status, which is 0 where
// the output states none.
type Recovered struct {
	Status int
	Body   any
}

// Replays says which repeats of a write that kept a point its Recovery answers, and what becomes of the
// first answer where the server still keeps it. A Recovery answers no repeat of a write that kept no point:
// such a repeat gets the kept answer as it was kept, and under ReplaysEach it is refused. Under ReplaysEach a
// binding can give AuthorizeStoredSuccess too: that judge then decides each such repeat. So a write that forgets
// its point is not logged there, and its repeat gets the first answer as the judge cuts it. WithholdsStoredSuccess
// stands beside a Recovery under ReplaysEach alone too, since the other two send a kept answer back without asking it.
type Replays int

const (
	// ReplaysLost is a repeat whose first answer was lost. A kept answer goes back as it was kept.
	ReplaysLost Replays = iota + 1
	// ReplaysEach is each repeat: the Recovery's answer takes the place of a kept one.
	ReplaysEach
	// ReplaysMerged is each repeat, and the server adds two things to the Recovery's answer, which is a JSON
	// object: each member of wirekit.ReplayKeptMembers that the kept answer has and the Recovery's lacks, and
	// the recipients of the comment or the message that the answer is.
	ReplaysMerged
)

// NotAsReplay is the error of a replay whose caller may not send the write at all, as the actor that it names
// for example. The server refuses with Err, as it refuses a first request of that caller, and does not mark the
// refusal as a replay.
type NotAsReplay struct{ Err error }

func (refusal NotAsReplay) Error() string { return refusal.Err.Error() }

func (refusal NotAsReplay) Unwrap() error { return refusal.Err }

// Recover is the Recovery of an operation that answers an O and whose write keeps a P. replay reads what the
// write made and answers it as the write did: the server sends the Body of the O at its Status, or at the
// status that the operation declares, and none of its headers. It does not make the write a second time, and
// may finish what the first request left undone. Its error refuses the repeat. Huma does not read the repeat:
// it is the request that the first one was, and request holds what the chain read of it.
//
// P is the type whose JSON the write kept as its point.
func Recover[P, O any](replay func(ctx context.Context, request *Request, point P) (*O, error), replays Replays) *Recovery {
	if replay == nil {
		return &Recovery{Replays: replays, output: reflect.TypeFor[O]()}
	}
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

func (recovery *Recovery) fits(binding Binding) error {
	answer, err := answerType(binding.output)
	switch {
	case err != nil:
		return err
	case recovery.Answer == nil:
		return errors.New("its Recovery has no replay")
	case recovery.Replays < ReplaysLost || recovery.Replays > ReplaysMerged:
		return fmt.Errorf("its Recovery says %d of the repeats that it answers, which is no Replays", recovery.Replays)
	case !binding.facts.takesKey():
		return errors.New("it has a Recovery, and it takes no Idempotency-Key")
	case binding.facts.Policy.Resumes && recovery.Replays != ReplaysEach:
		return errors.New("its policy Resumes beside a Recovery, and both stand together under ReplaysEach alone")
	case binding.hooks.AuthorizeStoredSuccess != nil && recovery.Replays != ReplaysEach:
		return errors.New("its binding gives a Recovery and AuthorizeStoredSuccess, and both stand together under ReplaysEach alone")
	case binding.hooks.WithholdsStoredSuccess != nil && recovery.Replays != ReplaysEach:
		return errors.New("its binding gives a Recovery and WithholdsStoredSuccess, and both stand together under ReplaysEach alone")
	case recovery.output != binding.output:
		return fmt.Errorf("its Recovery answers a %s, and the operation a %s", recovery.output, binding.output)
	case answer == nil:
		return fmt.Errorf("its Recovery answers the Body of a %s, which has no JSON there", binding.output)
	case recovery.Replays == ReplaysMerged && !writesObject(answer):
		return fmt.Errorf("its Recovery merges members into the Body of a %s, which is no JSON object", binding.output)
	}
	return nil
}

func writesObject(typ reflect.Type) bool {
	zero := reflect.Zero(typ)
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
		zero = reflect.New(typ)
	}
	if typ.Kind() != reflect.Struct {
		return typ.Kind() == reflect.Map || typ.Kind() == reflect.Interface
	}
	written, err := json.Marshal(zero.Interface())
	return err != nil || written[0] == '{'
}

func (facts OperationFacts) takesKey() bool {
	_, atV2 := facts.At(2)
	switch facts.Ref.Method {
	case http.MethodPost, http.MethodPatch:
		return !facts.Policy.NoRequestKey
	case http.MethodPut, http.MethodDelete:
		return !facts.Policy.NoRequestKey && atV2
	}
	return false
}
