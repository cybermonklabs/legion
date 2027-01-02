package outbox

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A deliberate intent to a session keeps a controller's wait only where its session held a controller
// role when the post was written (INFRA-9487 R2), or where nobody read the role claims for it: a failed
// read, or an intent that the release before this one wrote, which holds the column's default. The write
// records that once, so a role that moves later changes nothing. Every other session intent, and every
// routine one, ends on the limits of the release before this one. Both outbox paths read it alike, in SQL
// (model.IntentPastBoundSQL) and in the relay.
func TestASessionIntentKeepsAControllersWaitOnlyWhereItsSessionHeldTheRoleAtTheWrite(t *testing.T) {
	t.Parallel()
	const session, other, freshSession = "s-bound", "s-elsewhere", "s-bound-fresh"
	for _, path := range []string{"event batch", "intent pass"} {
		for _, row := range []struct {
			name             string
			holder           string
			readFails, moves bool
			olderBuild       bool
			routine, tried   bool
			committed        int
			wantBound        bool
			wantPastBound    bool
			wantState        string
			wantHours        int
		}{
			{name: "a controller session beyond the duplicate window stays pending", holder: session, tried: true, committed: 73,
				wantBound: true, wantPastBound: true, wantState: model.IntentPending},
			{name: "a controller session inside its window is sent", holder: session, tried: true, committed: 30,
				wantBound: true, wantState: model.IntentSent},
			{name: "a controller session whose role moved after the write stays pending", holder: session, moves: true, tried: true, committed: 73,
				wantBound: true, wantPastBound: true, wantState: model.IntentPending},
			{name: "an ordinary session ends on main's limits", holder: other, tried: true, committed: 30,
				wantPastBound: true, wantState: model.IntentFailed, wantHours: 24},
			{name: "a failed read binds the intent", readFails: true, tried: true, committed: 73,
				wantBound: true, wantPastBound: true, wantState: model.IntentPending},
			{name: "a system notice to a controller session is routine and ends on main's limits", holder: session, routine: true, committed: 25,
				wantBound: true, wantPastBound: true, wantState: model.IntentFailed, wantHours: 24},
			{name: "an intent that the release before wrote keeps the controller's wait", olderBuild: true, tried: true, committed: 73,
				wantBound: true, wantPastBound: true, wantState: model.IntentPending},
		} {
			t.Run(path+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				var held atomic.Pointer[map[string]struct{}]
				holders := map[string]struct{}{}
				if row.holder != "" {
					holders[row.holder] = struct{}{}
				}
				held.Store(&holders)
				read := func(context.Context) (map[string]struct{}, error) {
					if row.readFails {
						return nil, errors.New("the role claim bucket did not answer")
					}
					return *held.Load(), nil
				}
				listener := newStandInListener(t, map[string]string{session: answersStored, freshSession: answersStored}, nil)
				rig := newRelayRig(t, listener, func(input *api.DepsInput) { input.ControllerHolders = read })
				post := rig.mention(t, "The mention of a session.", nil, "session:"+session)
				freshPost := rig.mention(t, "The fresh mention.", nil, "session:"+freshSession)
				intent := requireCommittedIntents(t, rig.database, post, 1)[0]
				fresh := requireCommittedIntents(t, rig.database, freshPost, 1)[0]
				if want := row.wantBound && !row.olderBuild; intent.ControllerBound != want {
					t.Fatalf("the write recorded controller_bound %t, want %t", intent.ControllerBound, want)
				}
				if row.olderBuild {
					execOne(t, rig, "store the intent as the release before does, with the column's default", `
						update delivery_intents set controller_bound = default where id = $1
					`, intent.ID)
				}
				if row.moves {
					nobody := map[string]struct{}{}
					held.Store(&nobody)
				}
				if row.routine {
					execOne(t, rig, "record the system requester of a notice", `
						update comment_deliveries set requested_by = '{"kind":"system","id":"dispatch-task-workflow"}'
						where comment_id = $1 and attempt = 1
					`, post)
				}
				execOne(t, rig, "age the intent", `
					update delivery_intents
					set created_at = now() - make_interval(hours => $2),
					    first_tried_at = case when $3 then now() - make_interval(hours => $2) else null end
					where id = $1
				`, intent.ID, row.committed, row.tried)
				var pastBound bool
				if err := rig.database.Pool.QueryRow(t.Context(), `select `+model.IntentPastBoundSQL("d")+` from delivery_intents d where id = $1`, intent.ID).Scan(&pastBound); err != nil {
					t.Fatalf("read the intent's bound in SQL: %v", err)
				}
				if pastBound != row.wantPastBound {
					t.Fatalf("IntentPastBoundSQL reads %t, want %t", pastBound, row.wantPastBound)
				}
				if path == "intent pass" {
					for _, published := range []string{post, freshPost} {
						execOne(t, rig, "publish the post's event for the intent pass", `
							update event_delivery_state set published_at = now() where id = $1
						`, eventOfPost(t, rig.database, "comment.created", published))
					}
				}
				box := holding(t, rig.deps(t))
				if path == "event batch" {
					if end := box.scan(context.Background(), unfenced{}); end.failed || end.fenced || end.natsLost {
						t.Fatalf("the event scan ended %+v", end)
					}
				} else if _, failed, fenced, _ := box.relayDueIntents(context.Background(), unfenced{}, false); failed || fenced {
					t.Fatalf("the intent pass failed=%v fenced=%v", failed, fenced)
				}
				if sends := listener.sendsUnder(fresh.DedupeID); len(sends) != 1 || sends[0].answered != sendStored {
					t.Fatalf("the fresh control's sends = %v, want one stored send", sends)
				}
				got := intentByID(t, rig.database, intent.ID)
				if got.State != row.wantState || got.ControllerBound != row.wantBound {
					t.Fatalf("the intent = %+v, want state %s and controller_bound %t", got, row.wantState, row.wantBound)
				}
				sends := listener.sendsUnder(intent.DedupeID)
				switch row.wantState {
				case model.IntentSent:
					if len(sends) != 1 || sends[0].answered != sendStored {
						t.Fatalf("the intent's sends = %v, want one stored send", sends)
					}
				case model.IntentPending:
					if len(sends) != 0 || got.FirstTriedAt == nil || got.AttemptCount != 0 || got.LastError != nil {
						t.Fatalf("the intent = %+v with sends %v, want its stamp kept, no send and no failure", got, sends)
					}
				default:
					attempt := commentAttempt(t, rig.database, post, "session:"+session, 1)
					if len(sends) != 0 || got.LastError == nil || attempt.state != model.DeliveryStateFailed ||
						attempt.failure == nil || *attempt.failure != *got.LastError {
						t.Fatalf("the intent = %+v, attempt = %+v, sends %v; want both failed with one reason and no send", got, attempt, sends)
					}
					if hours, named := boundHours(*got.LastError); !named || hours != row.wantHours {
						t.Fatalf("the failure = %q, want it to name its bound, %d hours", *got.LastError, row.wantHours)
					}
				}
			})
		}
	}
}
