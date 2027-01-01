//go:build testhooks

package delivery_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAClockThatFailsAfterTheFirstTryWriteUndoesTheTry(t *testing.T) {
	t.Parallel()
	lostHold := errors.New("another process took the publisher hold")
	for _, route := range []string{"role sender", "listener"} {
		for _, kind := range []string{model.IntentPostComment, model.IntentPostMessage} {
			for _, row := range []struct {
				name            string
				tried, holdLost bool
			}{
				{name: "a first try"},
				{name: "a later try", tried: true},
				{name: "a first try whose hold is lost", holdLost: true},
			} {
				t.Run(route+", "+kind+", "+row.name, func(t *testing.T) {
					t.Parallel()
					gate := storetest.NewStatementGate()
					var database *store.Store
					var served *api.ServerForTest
					var post string
					var sends func() int
					if route == "role sender" {
						rig := newRoleSendRig(t, func(input *testserver.TestServerOptions) { input.Tracer = gate })
						database, served, post = rig.database, rig.server, rig.seed(t, kind).ID
						rig.reads.set(holds(roleHolder, "steer"))
						rig.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: roleHolder})
						sends = func() int { return len(rig.sender.requests()) }
					} else {
						listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
							"s-takes": {title: "takes", capabilities: []string{"steer"}},
						}, nil)
						queued := conversations.NewAgentPublishRecorder()
						options := testserver.TestServerOptions{Tracer: gate}
						options.AgentPublisher = queued
						rig := newIntentRig(t, "CLK", listener, nil, options)
						database, served = rig.database, rig.served
						if kind == model.IntentPostComment {
							post, _ = rig.Mention(t, t.Name(), "session:s-takes")
						} else {
							post = rig.issueMessage(t, t.Name(), "session:s-takes")
						}
						sends = func() int { return len(rig.listened.sendsOf(t.Name())) + len(queued.Published()) }
					}
					if row.tried {
						if _, err := database.Pool.Exec(t.Context(),
							`update delivery_intents set first_tried_at = created_at where post_id = $1`, post); err != nil {
							t.Fatalf("record the earlier try: %v", err)
						}
					}
					intent := testserver.IntentOfPost(t, database, post)
					wire := listenerwire.DispatchPost{Kind: kind, ID: post}
					before := attemptOfPost(t, database, wire, 1)
					var lost atomic.Bool
					var closed bool
					var atWrite recordedAttempt
					gate.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) {
						atWrite = attemptOfPost(t, database, wire, 1)
						gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == "select now()" }, func(ctx context.Context, conn *pgx.Conn) {
							closed = true
							lost.Store(row.holdLost)
							_ = conn.Close(ctx)
						})
					})
					hold := time.Now().Add(time.Hour)
					var answered int
					outcome, err := api.ServerBackgroundForTest(served).RelayIntent(t.Context(), intent, nil, model.Fence{
						Deadline: func() time.Time { return hold },
						Hold: func(context.Context, pgx.Tx) error {
							if lost.Load() {
								return lostHold
							}
							return nil
						},
						FenceHooks: model.FenceHooks{OnAnswered: func() { answered++ }},
					})
					t.Logf("the relay answered %+v, %v", outcome, err)
					if !closed {
						t.Fatal("the relay read no clock after its first-try write")
					}
					if route == "role sender" && atWrite.session != "" {
						t.Fatalf("at the first-try write the attempt is %+v, want it to name nobody", atWrite)
					}
					if err == nil || outcome != (model.IntentOutcome{}) || errors.Is(err, model.ErrFencePassed) || errors.Is(err, lostHold) != row.holdLost {
						t.Errorf("the relay answered %+v, %v; want the clock's own error, with the lost hold's only where it was lost", outcome, err)
					}
					if made := sends(); made != 0 || answered != 0 {
						t.Errorf("the relay made %d sends with %d answers, want none", made, answered)
					}
					stored := testserver.IntentOfPost(t, database, post)
					if stored.State != model.IntentPending || stored.AttemptCount != 0 || stored.LastError != nil || stored.NextAttemptAt != nil {
						t.Errorf("the intent is %+v, want it pending with no retry counted", stored)
					}
					after := attemptOfPost(t, database, wire, 1)
					switch {
					case row.holdLost:
						if stored.FirstTriedAt == nil || after != atWrite {
							t.Errorf("the process that lost its hold left first try %v and attempt %+v, want both as written: %+v", stored.FirstTriedAt, after, atWrite)
						}
					case row.tried:
						if stored.FirstTriedAt == nil || !stored.FirstTriedAt.Equal(*intent.FirstTriedAt) || after != before {
							t.Errorf("the later try left first try %v and attempt %+v, want %v and %+v", stored.FirstTriedAt, after, intent.FirstTriedAt, before)
						}
					default:
						if stored.FirstTriedAt != nil || after != before {
							t.Errorf("the first try left first try %v and attempt %+v, want none and %+v", stored.FirstTriedAt, after, before)
						}
					}
				})
			}
		}
	}
}
