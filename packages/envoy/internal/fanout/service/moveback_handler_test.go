package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// scriptedRetire is a service.MoveOps whose Retire answers each call from its script in turn, and
// records the session of each call.
type scriptedRetire struct {
	answers []retireAnswer
	calls   []string
}

type retireAnswer struct {
	done bool
	err  error
}

func (s *scriptedRetire) Retire(_ context.Context, sid string) (bool, error) {
	s.calls = append(s.calls, sid)
	a := s.answers[0]
	s.answers = s.answers[1:]
	return a.done, a.err
}

// The move back's handler answers not_done for every outcome of the retire step but done, a step
// whose forward met no responder and one that failed among them, and done only where the step
// reports done; a request that does not decode as retire, an unknown op among them, is answered
// with an error and retires nothing.
func TestTheMoveBackHandlerAnswersNotDoneUntilRetireIsDone(t *testing.T) {
	t.Parallel()
	const sid = "ses_moveback_handler"
	req, err := native.EncodeMoveBackRequest(native.MoveBackRequest{Session: sid, RunID: "run-1"})
	if err != nil {
		t.Fatalf("encode retire: %v", err)
	}
	ops := &scriptedRetire{answers: []retireAnswer{
		{done: false}, {err: nats.ErrNoResponders}, {err: errors.New("the retire step failed")}, {done: true, err: errors.New("an error beside done")}, {done: true},
	}}
	for i, want := range []string{
		native.MoveBackRetireNotDone, native.MoveBackRetireNotDone, native.MoveBackRetireNotDone, native.MoveBackRetireNotDone, native.MoveBackRetireDone,
	} {
		raw, err := service.MoveBackHandler(context.Background(), req, ops)
		if err != nil {
			t.Fatalf("call %d: the handler answered %v", i, err)
		}
		reply, err := native.DecodeMoveBackReply(raw)
		if err != nil || reply.Retire != want || reply.Error != "" {
			t.Errorf("call %d: the handler's reply %q decodes as %+v, %v, want retire %s", i, raw, reply, err, want)
		}
	}
	for i, got := range ops.calls {
		if got != sid {
			t.Errorf("retire call %d named %q, want %s", i, got, sid)
		}
	}

	for _, bad := range []string{`{"op":"suspend","sid":"ses_moveback_handler","run_id":"run-1"}`, `{"op":"retire","sid":"ses_moveback_handler"}`, `not json`} {
		calls := len(ops.calls)
		raw, err := service.MoveBackHandler(context.Background(), []byte(bad), ops)
		if err != nil {
			t.Fatalf("the handler answered %q with %v", bad, err)
		}
		reply, err := native.DecodeMoveBackReply(raw)
		if err != nil || reply.Error == "" || reply.Retire != "" {
			t.Errorf("the handler's reply %q to %q decodes as %+v, %v, want an error", raw, bad, reply, err)
		}
		if len(ops.calls) != calls {
			t.Errorf("the handler retired %v for %q, want nothing", ops.calls[calls:], bad)
		}
	}
}
