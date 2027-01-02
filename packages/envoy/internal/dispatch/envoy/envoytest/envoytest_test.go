package envoytest_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
)

func TestDirectTellsTheStateFromTheRecords(t *testing.T) {
	t.Parallel()
	now := time.Now()
	stand := envoytest.New(t,
		envoytest.Live("live", "at work", "btw"),
		envoytest.Away("away", "asleep", now.Add(-10*time.Minute)),
		envoytest.Away("ended", "long ago", now.Add(-48*time.Hour)),
		envoytest.Stopped("stopped", "over", now.Add(-time.Minute)),
		envoytest.Unregistered("unregistered", "no record", now.Add(-time.Minute)),
	)
	direct := stand.Direct()
	sessions, err := direct.Sessions(t.Context())
	if err != nil {
		t.Fatalf("list the sessions: %v", err)
	}
	states := map[string]string{}
	for _, session := range sessions {
		states[session.SessionID] = session.State
	}
	if len(states) != 3 || states["live"] != envoy.StateLive || states["away"] != envoy.StateUnresponsive || states["unregistered"] != envoy.StateUnresponsive {
		t.Errorf("the states of the list = %v", states)
	}
	if _, err := direct.Session(t.Context(), "stopped"); !errors.Is(err, envoy.ErrNotFound) {
		t.Errorf("the session that stopped: %v, want ErrNotFound", err)
	}
	if stopped, err := direct.SessionIncludingStopped(t.Context(), "stopped"); err != nil || stopped.State != envoy.StateStopped {
		t.Errorf("the session that stopped, asked with the stopped ones = %+v, %v", stopped, err)
	}
	if _, err := direct.Session(t.Context(), "nobody"); !errors.Is(err, envoy.ErrNotFound) {
		t.Errorf("a session that nobody knows: %v, want ErrNotFound", err)
	}
}

func TestARepeatOfASendIsADuplicate(t *testing.T) {
	t.Parallel()
	stand := envoytest.New(t, envoytest.Live("s1", "planner"))
	direct := stand.Direct()
	input := envoy.SendInput{TargetSession: "s1", Message: "first line\nsecond line", Payload: json.RawMessage(`{"the":"frame"}`), IdempotencyKey: "key-1"}
	for _, duplicate := range []bool{false, true} {
		sent, err := direct.Send(t.Context(), input)
		if err != nil || sent.Duplicate != duplicate || sent.Recipient != "s1" {
			t.Fatalf("send = %+v, %v, want duplicate %t", sent, err, duplicate)
		}
	}
	sends := stand.SendsTo("s1")
	if len(sends) != 2 || sends[0].Key != "key-1" || sends[0].Text != "first line" || sends[0].Payload != `{"the":"frame"}` || sends[0].Duplicate || !sends[1].Duplicate {
		t.Errorf("sends = %+v", sends)
	}
	if asked := stand.Asked(); !slices.Equal(asked, []string{"resolve s1", "resolve s1"}) {
		t.Errorf("asked %v", asked)
	}
}

func TestTheErrorOfAHookIsTheAnswer(t *testing.T) {
	t.Parallel()
	stand := envoytest.New(t, envoytest.Live("s1", "planner"))
	direct := stand.Direct()
	var answer error
	failAt := ""
	stand.Before(func(_ context.Context, call envoytest.Call) error {
		if call.Ask == failAt {
			return answer
		}
		return nil
	})
	for _, test := range []struct {
		at     string
		answer error
		want   error
	}{
		{envoytest.AskResolve, envoytest.Unavailable("the bus is away"), envoy.ErrUnreachable},
		{envoytest.AskResolve, envoytest.Unanswered("no answer came"), envoy.ErrReceiptTimeout},
		{envoytest.AskResolve, envoytest.NoSession("s1"), envoy.ErrNotFound},
		{envoytest.AskStore, envoytest.Unacknowledged(), envoy.ErrStoreUnconfirmed},
	} {
		failAt, answer = test.at, test.answer
		if _, err := direct.Send(t.Context(), envoy.SendInput{TargetSession: "s1", Message: "hello", IdempotencyKey: "key"}); !errors.Is(err, test.want) {
			t.Errorf("a send whose %s is answered %v: %v, want %v", test.at, test.answer, err, test.want)
		}
	}
	failAt, answer = envoytest.AskResolve, envoytest.Refused("the message breaks a rule")
	if _, err := direct.Send(t.Context(), envoy.SendInput{TargetSession: "s1", Message: "hello", IdempotencyKey: "key"}); err == nil || err.Error() != "the message breaks a rule" {
		t.Errorf("a refused send: %v", err)
	}
	if sends := stand.Sends(); len(sends) != 0 {
		t.Errorf("the stream holds %+v, and each send failed", sends)
	}
}

func TestTheHolderOfARoleIsReadAtTheRoleService(t *testing.T) {
	t.Parallel()
	stand := envoytest.New(t, envoytest.Live("s1", "planner"))
	stand.Hold("reviewer", "s1")
	direct := stand.Direct()
	if holder, err := direct.Role(t.Context(), "reviewer"); err != nil || holder.SessionID != "s1" || holder.State != envoy.StateLive {
		t.Errorf("the holder of a role = %+v, %v, want s1, live", holder, err)
	}
	if _, err := direct.Role(t.Context(), "nobody"); !errors.Is(err, envoy.ErrNoRoleHolder) {
		t.Errorf("a role that nobody holds: %v, want ErrNoRoleHolder", err)
	}
	if held, err := stand.Roles(nil).Holders(t.Context()); err != nil || !maps.Equal(held.Holders, map[string]string{"reviewer": "s1"}) {
		t.Errorf("the held roles = %+v, %v, want the reviewer's alone", held, err)
	}
	stand.Before(func(_ context.Context, call envoytest.Call) error {
		if call.Ask == envoytest.AskRole {
			return envoytest.Unavailable("no role service answers")
		}
		return nil
	})
	if _, err := direct.Role(t.Context(), "reviewer"); !errors.Is(err, envoy.ErrUnreachable) {
		t.Errorf("the holder while nobody answers: %v, want ErrUnreachable", err)
	}
}
