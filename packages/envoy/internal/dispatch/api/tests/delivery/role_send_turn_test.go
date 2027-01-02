//go:build testhooks

package delivery_test

import (
	"cmp"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

// stopDuringASend relays post at the role service, and stops Dispatch while the send is on its way.
func (rig *roleSendRig) stopDuringASend(t *testing.T, post listenerwire.DispatchPost) {
	t.Helper()
	running, stop := context.WithCancel(t.Context())
	defer stop()
	rig.sender.tell(rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored})
	rig.sender.during = func(rolesend.Request) { stop() }
	defer func() { rig.sender.during = nil }()
	intent := testserver.IntentOfPost(t, rig.database, post.ID)
	if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(running, intent, nil, model.Fence{}); err == nil {
		t.Fatal("the relay that stopped during its send recorded an answer, want none")
	}
	if sends := len(rig.sender.requests()); sends != 1 {
		t.Fatalf("the relay made %d sends before it stopped, want 1", sends)
	}
}

func TestTheSessionThatHasARolesPostMayReplyToIt(t *testing.T) {
	t.Parallel()
	const first, next = "s-role-holder", "s-role-next"
	lost := rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	for _, row := range []struct {
		name string
		// before is what happens up to the reply. It calls reply itself for one that comes during the send.
		before func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost, reply func()) (replied bool)
		// replier is the session that replies, first where it is empty.
		replier string
	}{
		{"while its send is on its way", func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost, reply func()) bool {
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: first})
			rig.sender.during = func(rolesend.Request) { reply() }
			requireRelayed(t, rig.server, post.ID)
			return true
		}, ""},
		{"after a lost answer, the role given to another session, while its send is on its way", func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost, reply func()) bool {
			rig.sender.tell(lost, rolesend.Answer{Outcome: rolesend.Delivered, Holder: next})
			requireRelayed(t, rig.server, post.ID)
			rig.reads.set(holds(next, "steer"))
			rig.sender.during = func(rolesend.Request) { reply() }
			requireRelayed(t, rig.server, post.ID)
			if intent := testserver.IntentOfPost(t, rig.database, post.ID); core.DerefForTest(intent.LastError) != rolesend.UnconfirmedCause {
				t.Errorf("the intent keeps %q, want %q: the first try may have reached %s", core.DerefForTest(intent.LastError), rolesend.UnconfirmedCause, first)
			}
			return true
		}, next},
		{"after a stop during its send", func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost, _ func()) bool {
			rig.stopDuringASend(t, post)
			return false
		}, ""},
		{"after a lost answer, the role given up and a try that took nothing", func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost, _ func()) bool {
			rig.sender.tell(lost, rolesend.Answer{Outcome: rolesend.Unavailable})
			requireRelayed(t, rig.server, post.ID)
			rig.reads.set(holds(next, "steer"))
			requireRelayed(t, rig.server, post.ID)
			if got, want := attemptOfPost(t, rig.database, post, 1), (recordedAttempt{state: "pending", session: first}); got != want {
				t.Fatalf("after a lost answer and one that took nothing the attempt is %+v, want %+v", got, want)
			}
			return false
		}, ""},
	} {
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(row.name+", "+kind, func(t *testing.T) {
				t.Parallel()
				rig := newSplitRoleSendRig(t)
				post := rig.seed(t, kind)
				rig.reads.set(holds(first, "steer"))
				replier := cmp.Or(row.replier, first)
				reply := func() {
					if answer := rig.answer(t, post, replier, "body"); answer.Code != http.StatusCreated {
						t.Errorf("the reply of the session that has the %s: status=%d body=%s, want 201", kind, answer.Code, answer.Body.String())
					}
				}
				if !row.before(t, rig, post, reply) {
					reply()
				}
				if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStateSent || got.session != replier {
					t.Errorf("after its reply the attempt is %+v, want it sent to %s", got, replier)
				}
				if got := receiptsOfPost(t, rig.database, post); !slices.Equal(got, []string{model.DeliveryStateSent + " to " + replier}) {
					t.Errorf("the reply leaves the receipts %q, want one that says it was sent to %s", got, replier)
				}
			})
		}
	}
}

func TestTheSessionThatMayHaveARolesDirectPostMayReplyToIt(t *testing.T) {
	t.Parallel()
	const first, next = "s-role-holder", "s-role-next"
	rig := newSplitRoleSendRig(t)
	post := rig.seed(t, listenerwire.DispatchPostMessage)
	rig.exec(t, `update comments set issue_key = null, direct_session_id = $2 where id = $1`, post.ID, first)
	rig.reads.set(holds(first, "steer"))
	rig.sender.tell(rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored})
	requireRelayed(t, rig.server, post.ID)
	if got, want := attemptOfPost(t, rig.database, post, 1), (recordedAttempt{state: "pending", session: first}); got != want {
		t.Fatalf("after a lost answer the attempt is %+v, want %+v", got, want)
	}
	rig.reads.set(holds(next, "steer"))
	if answer := rig.answer(t, post, first, "body"); answer.Code != http.StatusCreated {
		t.Fatalf("the reply of the session that may have the post: status=%d body=%s, want 201", answer.Code, answer.Body.String())
	}
	if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStateSent || got.session != first {
		t.Errorf("after its reply the attempt is %+v, want it sent to %s", got, first)
	}
}

func receiptsOfPost(t *testing.T, database *store.Store, post listenerwire.DispatchPost) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select coalesce(payload ->> 'state', '') || ' to ' || coalesce(payload ->> 'session_id', 'nobody') from events
		where type = 'comment.delivery' and payload ->> 'comment_id' = $1 order by id`, post.ID)
	if err != nil {
		t.Fatalf("read the receipts of %s %s: %v", post.Kind, post.ID, err)
	}
	receipts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the receipts of %s %s: %v", post.Kind, post.ID, err)
	}
	return receipts
}

// answer is session's reply to the first attempt of post, with field "body", or its report, with "error".
func (rig *roleSendRig) answer(t *testing.T, post listenerwire.DispatchPost, session, field string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.BearerRequest(t, rig.handler, http.MethodPost, "/api/v1/"+post.Kind+"s/"+post.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, field: "Done.",
	})
}

// An attempt that names a session takes its reply for good, so a call that finds the attempt ended already
// must leave no name on it.
func TestACallThatRecordsNothingNamesNobody(t *testing.T) {
	t.Parallel()
	const first, next = "s-role-holder", "s-role-next"
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, row := range []struct {
			name, field string
			ended       func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost)
		}{
			{"a report on an attempt that has failed", "error", func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost) {
				rig.exec(t, `update comment_deliveries set state = 'failed', error = 'it ran out of time' where comment_id = $1`, post.ID)
			}},
			{"a reply to an attempt that has one", "body", func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost) {
				rig.reads.set(holds(first, "steer"))
				if answer := rig.answer(t, post, first, "body"); answer.Code != http.StatusCreated {
					t.Fatalf("the first reply: status=%d body=%s, want 201", answer.Code, answer.Body.String())
				}
				rig.exec(t, `update comment_deliveries set session_id = null where comment_id = $1`, post.ID)
			}},
		} {
			t.Run(kind+", "+row.name, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				row.ended(t, rig, post)
				rig.reads.set(holds(next, "steer"))
				if answer := rig.answer(t, post, next, row.field); answer.Code != http.StatusOK {
					t.Fatalf("the call: status=%d body=%s, want 200 with what stands", answer.Code, answer.Body.String())
				}
				if got := attemptOfPost(t, rig.database, post, 1); got.session != "" {
					t.Errorf("after a call that recorded nothing the attempt is %+v, want it to name nobody", got)
				}
				rig.reads.set(holds(first, "steer"))
				if answer := rig.answer(t, post, next, "body"); answer.Code != http.StatusForbidden {
					t.Errorf("a reply once the role is given up: status=%d body=%s, want 403", answer.Code, answer.Body.String())
				}
			})
		}
	}
}

// Dispatch stops during a send, and then once more right before its next try.
func TestALostSendIsStillKnownAfterASecondStop(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			gate := storetest.NewStatementGate()
			rig := newRoleSendRig(t, func(input *testserver.TestServerOptions) { input.Tracer = gate })
			post := rig.seed(t, kind)
			rig.reads.set(readFails)
			rig.stopDuringASend(t, post)

			running, stop := context.WithCancel(t.Context())
			defer stop()
			gate.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) { stop() })
			if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(running, testserver.IntentOfPost(t, rig.database, post.ID), nil, model.Fence{}); err == nil {
				t.Fatal("the relay that stopped before its try answered, want its stop")
			}

			rig.exec(t, `update delivery_intents set created_at = created_at - interval '73 hours', first_tried_at = first_tried_at - interval '73 hours' where post_id = $1`, post.ID)
			rig.exec(t, `update comment_deliveries set created_at = created_at - interval '73 hours' where comment_id = $1`, post.ID)
			requireRelayed(t, rig.server, post.ID)
			comments := apitest.UndeliveredComments(t, rig.database)
			if len(comments) != 1 || !strings.Contains(comments[0], "Dispatch does not know whether the comment") || !strings.Contains(comments[0], rolesend.MayHaveArrivedAdvice) {
				t.Errorf("the undelivered comments are\n%q, want one that says that Dispatch does not know", comments)
			}
		})
	}
}

// A try keeps with the intent who held the role at its send, by the relay's own read. After a lost answer the session
// of that send may have the post, so later tries leave it, and a try that never left puts back what was there.
func TestATryKeepsWhoHeldTheRoleAtItsSend(t *testing.T) {
	t.Parallel()
	const other = "s-role-other"
	lost := rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	away, unsent := rolesend.Answer{Outcome: rolesend.Unavailable}, rolesend.Answer{Outcome: rolesend.NotSent}
	type try struct {
		read   holderRead
		answer rolesend.Answer
	}
	held := func(session string) *string { return &session }
	for _, row := range []struct {
		name  string
		tries []try
		want  *string
	}{
		{"a session holds the role", []try{{holds(roleHolder, "steer"), away}}, held(roleHolder)},
		{"the holder lacks the mode", []try{{holds(roleHolder, "aside"), away}}, held(roleHolder)},
		{"nobody holds the role", []try{{nobodyHolds, away}}, held("")},
		{"the holder cannot be read", []try{{readFails, away}}, nil},
		{"another session holds the role at the next try", []try{{holds(roleHolder, "steer"), away}, {holds(other, "steer"), away}}, held(other)},
		{"another session holds the role at the try after a lost answer", []try{{holds(roleHolder, "steer"), lost}, {holds(other, "steer"), away}}, held(roleHolder)},
		{"nobody held the role at the try whose answer was lost", []try{{nobodyHolds, lost}, {holds(other, "steer"), away}}, held("")},
		{"the holder could not be read at the try whose answer was lost", []try{{readFails, lost}, {holds(other, "steer"), away}}, nil},
		{"the first try never left", []try{{holds(roleHolder, "steer"), unsent}}, nil},
		{"the next try never left", []try{{holds(roleHolder, "steer"), away}, {holds(other, "steer"), unsent}}, held(roleHolder)},
	} {
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(row.name+", "+kind, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				for _, one := range row.tries {
					rig.reads.set(one.read)
					rig.sender.tell(one.answer)
					if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), testserver.IntentOfPost(t, rig.database, post.ID), nil, model.Fence{}); err != nil && one.answer != unsent {
						t.Fatalf("relay the %s: %v", kind, err)
					}
				}
				var got *string
				if err := rig.database.Pool.QueryRow(t.Context(), `select holder_at_send from delivery_intents where post_id = $1`, post.ID).Scan(&got); err != nil {
					t.Fatalf("read who held the role at the send: %v", err)
				}
				if (got == nil) != (row.want == nil) || core.DerefForTest(got) != core.DerefForTest(row.want) {
					t.Errorf("the intent says that %q held the role (known: %t), want %q (known: %t)", core.DerefForTest(got), got != nil, core.DerefForTest(row.want), row.want != nil)
				}
			})
		}
	}
}

// The epoch of the holder's claim goes with the holder: a session that gave the role up and took it again holds it
// under another one.
func TestATryKeepsUnderWhichClaimTheRoleWasHeldAtItsSend(t *testing.T) {
	t.Parallel()
	lost := rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	away, unsent := rolesend.Answer{Outcome: rolesend.Unavailable}, rolesend.Answer{Outcome: rolesend.NotSent}
	under := func(epoch uint64) holderRead { return holds(roleHolder, "steer").at(epoch) }
	type try struct {
		read   holderRead
		answer rolesend.Answer
	}
	for _, row := range []struct {
		name  string
		tries []try
		want  int64
	}{
		{"at the newest try", []try{{under(3), away}, {under(5), away}}, 5},
		{"at the try whose answer was lost", []try{{under(3), lost}, {under(5), away}}, 3},
		{"at the try before one that never left", []try{{under(3), away}, {under(5), unsent}}, 3},
		{"none, as the only try never left", []try{{under(3), unsent}}, 0},
		{"none, as nobody holds the role at the newest try", []try{{under(3), away}, {nobodyHolds, away}}, 0},
	} {
		for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
			t.Run(row.name+", "+kind, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				for _, one := range row.tries {
					rig.reads.set(one.read)
					rig.sender.tell(one.answer)
					if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), testserver.IntentOfPost(t, rig.database, post.ID), nil, model.Fence{}); err != nil && one.answer != unsent {
						t.Fatalf("relay the %s: %v", kind, err)
					}
				}
				var got int64
				if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(holder_epoch_at_send, 0) from delivery_intents where post_id = $1`, post.ID).Scan(&got); err != nil {
					t.Fatalf("read under which claim the role was held at the send: %v", err)
				}
				if got != row.want {
					t.Errorf("the intent names the epoch %d, want %d (0 for none)", got, row.want)
				}
			})
		}
	}
}

func TestTheIntentOfARolesPostRemembersALostAnswerHoweverItEnds(t *testing.T) {
	t.Parallel()
	const first, next = "s-role-holder", "s-role-next"
	lost := rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	type end struct {
		name  string
		kinds []string
		end   func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost)
		line  string
	}
	both := []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage}
	// keepsTheCause is what the intent says while a later try is on its way, which another copy of the
	// comment can read.
	keepsTheCause := func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost) {
		if intent := testserver.IntentOfPost(t, rig.database, post.ID); core.DerefForTest(intent.LastError) != rolesend.UnconfirmedCause {
			t.Errorf("during the next try the intent says %q, want %q", core.DerefForTest(intent.LastError), rolesend.UnconfirmedCause)
		}
	}
	answered := func(answer rolesend.Answer) func(*testing.T, *roleSendRig, listenerwire.DispatchPost) {
		return func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost) {
			rig.sender.tell(answer)
			if rig.sender.during == nil {
				rig.sender.during = func(rolesend.Request) { keepsTheCause(t, rig, post) }
			}
			requireRelayed(t, rig.server, post.ID)
		}
	}
	for _, row := range []end{
		{"another session gets it", both, answered(rolesend.Answer{Outcome: rolesend.Delivered, Holder: next}), ""},
		{"Envoy keeps it", both, answered(rolesend.Answer{Outcome: rolesend.Stored}), ""},
		{"a later attempt delivered it", both[:1], func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost) {
			rig.exec(t, `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
				select comment_id, target, 2, delivery, $2, 'sent' from comment_deliveries where comment_id = $1`, post.ID, next)
			rig.older = append(rig.older, post.ID)
			requireRelayed(t, rig.server, post.ID)
		}, "superseded"},
		{"another writer ended the attempt during the next try", both, func(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost) {
			rig.sender.during = func(rolesend.Request) {
				rig.exec(t, `update comment_deliveries set state = 'failed', error = 'replaced' where comment_id = $1`, post.ID)
			}
			answered(rolesend.Answer{Outcome: rolesend.Delivered, Holder: next})(t, rig, post)
		}, "replaced"},
	} {
		for _, kind := range row.kinds {
			t.Run(row.name+", "+kind, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				rig.reads.set(holds(first, "steer"))
				rig.sender.tell(lost)
				requireRelayed(t, rig.server, post.ID)
				row.end(t, rig, post)
				intent := testserver.IntentOfPost(t, rig.database, post.ID)
				if intent.State == model.IntentPending || core.DerefForTest(intent.LastError) != rolesend.UnconfirmedCause {
					t.Errorf("the intent ended %s with %q, want it ended with %q", intent.State, core.DerefForTest(intent.LastError), rolesend.UnconfirmedCause)
				}
				if got := attemptOfPost(t, rig.database, post, 1); !strings.Contains(got.failure, row.line) || (got.failure == "") != (row.line == "") {
					t.Errorf("the attempt's own line says %q, want %q in it", got.failure, row.line)
				}
			})
		}
	}
	for _, kind := range both {
		t.Run("the listener lost it, before the setting turned, "+kind, func(t *testing.T) {
			t.Parallel()
			rig := newRoleSendRig(t)
			post := rig.seed(t, kind)
			rig.reads.set(holds(first, "steer"))
			rig.exec(t, `update delivery_intents set first_tried_at = now(), last_error = $2 where post_id = $1`, post.ID, contracts.StoreUnconfirmedCause)
			answered(rolesend.Answer{Outcome: rolesend.Unavailable})(t, rig, post)
			if sends := len(rig.sender.requests()); sends != 1 {
				t.Errorf("the relay made %d sends, want 1", sends)
			}
			if intent := testserver.IntentOfPost(t, rig.database, post.ID); core.DerefForTest(intent.LastError) != contracts.StoreUnconfirmedCause {
				t.Errorf("after the try, which sent nothing, the intent says %q, want the listener's %q", core.DerefForTest(intent.LastError), contracts.StoreUnconfirmedCause)
			}
		})
		t.Run("its time runs out after a stop, "+kind, func(t *testing.T) {
			t.Parallel()
			rig := newRoleSendRig(t)
			post := rig.seed(t, kind)
			rig.reads.set(holds(first, "steer"))
			rig.stopDuringASend(t, post)
			rig.exec(t, `update delivery_intents set created_at = created_at - interval '73 hours', first_tried_at = first_tried_at - interval '73 hours' where post_id = $1`, post.ID)
			requireRelayed(t, rig.server, post.ID)
			intent := testserver.IntentOfPost(t, rig.database, post.ID)
			if intent.State != model.IntentFailed || core.DerefForTest(intent.LastError) != rolesend.UnconfirmedCause {
				t.Errorf("the intent ended %s with %q, want it failed with %q", intent.State, core.DerefForTest(intent.LastError), rolesend.UnconfirmedCause)
			}
			if got := attemptOfPost(t, rig.database, post, 1); !strings.Contains(got.failure, "could not settle it within") {
				t.Errorf("the attempt's own line says %q, want that its time ran out", got.failure)
			}
		})
	}
}
