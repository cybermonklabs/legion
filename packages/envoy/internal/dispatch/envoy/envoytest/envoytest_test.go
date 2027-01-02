package envoytest_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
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

func TestAMessageTheStreamHoldsAlreadyIsADuplicateAlsoForARole(t *testing.T) {
	t.Parallel()
	stand := envoytest.New(t, envoytest.Live("s1", "planner"))
	stand.AlreadyHolds("s1")
	for _, role := range []string{"", "reviewer"} {
		sent, err := stand.Direct().Send(t.Context(), envoy.SendInput{TargetSession: "s1", Role: role, Message: "hello", IdempotencyKey: "key for " + role})
		if err != nil || !sent.Duplicate {
			t.Errorf("a send for the role %q of a message that the stream holds = %+v, %v, want a duplicate", role, sent, err)
		}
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

type failures struct {
	testing.TB
	errors []string
}

func (f *failures) Errorf(format string, _ ...any) { f.errors = append(f.errors, format) }

func TestASessionRouteOfTheListenerFailsTheTest(t *testing.T) {
	t.Parallel()
	seen := &failures{TB: t}
	stand := envoytest.New(seen, envoytest.Live("s1", "planner"))
	stand.Hold("reviewer", "s1")
	client := envoy.New(stand.URL)
	if holder, err := client.Role(t.Context(), "reviewer"); err != nil || holder.SessionID != "s1" || len(seen.errors) != 0 {
		t.Fatalf("the holder of a role = %+v, %v, with failures %v", holder, err, seen.errors)
	}
	if _, err := client.Role(t.Context(), "nobody"); !errors.Is(err, envoy.ErrNoRoleHolder) {
		t.Fatalf("a role that nobody holds: %v, want ErrNoRoleHolder", err)
	}
	stand.Set(
		envoytest.Away("s2", "asleep", time.Now().Add(-10*time.Minute), "btw"),
		envoytest.Stopped("s3", "over", time.Now().Add(-time.Minute)),
	)
	stand.Hold("tester", "s2")
	stand.Hold("writer", "s3")
	if holder, err := client.Role(t.Context(), "tester"); err != nil || holder.SessionID != "s2" || holder.State != envoy.StateUnresponsive ||
		holder.Title != "asleep" || !slices.Equal(holder.Capabilities, []string{"btw"}) || len(seen.errors) != 0 {
		t.Fatalf("the holder that is away = %+v, %v, with failures %v, want it unresponsive", holder, err, seen.errors)
	}
	if _, err := client.Role(t.Context(), "writer"); !errors.Is(err, envoy.ErrNoRoleHolder) || !strings.Contains(err.Error(), "role writer holder s3 lapsed; claim retained") || len(seen.errors) != 0 {
		t.Fatalf("a role whose holder stopped: %v, with failures %v, want ErrNoRoleHolder in the listener's words", err, seen.errors)
	}
	if asked := stand.Asked(); !slices.Equal(asked, []string{"role reviewer", "role nobody", "role tester", "holder s2", "role writer"}) {
		t.Errorf("asked %v", asked)
	}
	if _, err := client.Session(t.Context(), "s2"); err == nil || len(seen.errors) != 1 || !strings.Contains(seen.errors[0], "a session route") {
		t.Errorf("a second read of the holder that is away: %v, with failures %v", err, seen.errors)
	}
	seen.errors = nil
	if _, err := client.Session(t.Context(), "s1"); err == nil || len(seen.errors) != 1 || !strings.Contains(seen.errors[0], "a session route") {
		t.Errorf("a read of a session at the listener: %v, with failures %v", err, seen.errors)
	}
	if answer, err := http.Get(stand.URL + "/v1/interests/?subject=x"); err != nil || len(seen.errors) != 2 {
		t.Errorf("a read of follows at the listener: %v, with failures %v", err, seen.errors)
	} else if err := answer.Body.Close(); err != nil {
		t.Errorf("close the answer: %v", err)
	}
}
