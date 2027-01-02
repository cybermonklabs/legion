//go:build testhooks

package routing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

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
