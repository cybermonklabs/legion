package atleader

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
)

func silent(ctx context.Context, _ *nats.Msg) (*nats.Msg, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func answers(text string) Request {
	return func(context.Context, *nats.Msg) (*nats.Msg, error) { return &nats.Msg{Data: []byte(text)}, nil }
}

func TestOnlyTheServersWordMakesARefusalAMissingRight(t *testing.T) {
	for name, row := range map[string]struct {
		of   Request
		want rolemove.WriteResult
	}{
		"a denied write": {func(context.Context, *nats.Msg) (*nats.Msg, error) {
			return nil, fmt.Errorf("a: %w", bus.ErrPublishDenied)
		}, rolemove.WriteResult{State: rolemove.WriteRefused, Failure: rolemove.FailureNoRight}},
		"a value that another one wrote":  {answers(`{"error":{"code":400,"err_code":10071,"description":"wrong last sequence: 7"}}`), rolemove.WriteResult{State: rolemove.WriteRefused}},
		"a message that is too large":     {func(context.Context, *nats.Msg) (*nats.Msg, error) { return nil, bus.ErrTooLarge }, rolemove.WriteResult{State: rolemove.WriteRefused}},
		"a write that nobody answers for": {func(context.Context, *nats.Msg) (*nats.Msg, error) { return nil, nats.ErrTimeout }, rolemove.WriteResult{}},
	} {
		got := row.of.Write(t.Context(), &nats.Msg{Subject: "a"})
		if got.State != row.want.State || got.Failure != row.want.Failure {
			t.Errorf("%s: %+v, want %+v", name, got, row.want)
		}
	}
}

// TestALeaderThatSaysNothingIsGivenUp has callers whose own time is far longer, as that of a mover is.
func TestALeaderThatSaysNothingIsGivenUp(t *testing.T) {
	question := func(from Stream, ctx context.Context) bool {
		_, err := from.Next(ctx, 1, ">")
		return err != nil
	}
	for name, row := range map[string]struct {
		of  Request
		end func(Stream, context.Context) bool
	}{
		"a message": {silent, question},
		"the count": {silent, func(from Stream, ctx context.Context) bool {
			_, err := from.Count(ctx, ">")
			return err != nil
		}},
		"a leader that refuses for now": {answers(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`), question},
		"a write": {silent, func(from Stream, ctx context.Context) bool {
			return from.Request.Write(ctx, &nats.Msg{Subject: "a"}).State == rolemove.WriteUnknown
		}},
		"a deletion": {silent, func(from Stream, ctx context.Context) bool {
			_, wrote := from.Purge(ctx, "a")
			return wrote.State == rolemove.WriteUnknown
		}},
		"what the leader has to show": {silent, func(_ Stream, ctx context.Context) bool {
			var patience Patience
			for patience.Pause(ctx) == nil {
			}
			return true
		}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
				defer cancel()
				began := time.Now()
				if !row.end(Stream{Request: row.of, Name: "S"}, ctx) {
					t.Error("it is not said to be without an answer")
				}
				if took := time.Since(began); took < 10*time.Second || took > 10*time.Second+10*time.Millisecond {
					t.Errorf("it took %s, want ten seconds", took)
				}
			})
		})
	}
}

// TestAWriteIsSentAgainWhileNobodyListens has a stream without a leader, as each is for a moment in an election.
func TestAWriteIsSentAgainWhileNobodyListens(t *testing.T) {
	for name, row := range map[string]struct {
		write  func(Stream, context.Context) rolemove.WriteResult
		stored string
	}{
		"a write": {func(to Stream, ctx context.Context) rolemove.WriteResult {
			return to.Request.Write(ctx, &nats.Msg{Subject: "a"})
		}, `{"seq":4}`},
		"a deletion": {func(to Stream, ctx context.Context) rolemove.WriteResult {
			_, wrote := to.Purge(ctx, "a")
			return wrote
		}, `{"success":true}`},
	} {
		for _, then := range []struct {
			name  string
			after time.Duration
			reply Request
			want  rolemove.WriteState
			took  time.Duration
		}{
			{"and then a leader", 3 * time.Second, answers(row.stored), rolemove.WriteDone, 3 * time.Second},
			{"and then a silent leader", 3 * time.Second, silent, rolemove.WriteUnknown, 10 * time.Second},
			{"to the end", time.Hour, nil, rolemove.WriteRefused, 9 * time.Second},
		} {
			t.Run(name+" "+then.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					began := time.Now()
					wrote := row.write(Stream{Name: "S", Request: func(ctx context.Context, message *nats.Msg) (*nats.Msg, error) {
						if time.Since(began) < then.after {
							return nil, nats.ErrNoResponders
						}
						return then.reply(ctx, message)
					}}, t.Context())
					if took := time.Since(began); wrote.State != then.want || took < then.took || took > then.took+10*time.Millisecond {
						t.Errorf("after %s the write is %+v, want the state %d after %s", took, wrote, then.want, then.took)
					}
				})
			})
		}
	}
}
