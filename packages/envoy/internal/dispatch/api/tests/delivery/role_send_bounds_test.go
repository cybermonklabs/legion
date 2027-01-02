//go:build testhooks

package delivery_test

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire"
)

func setNativeRoleIntentTime(t *testing.T, rig *roleSendRig, post listenerwire.DispatchPost) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update delivery_intents set created_at = claimed_at where post_id = $1
	`, post.ID); err != nil {
		t.Fatalf("give the role intent the creation time of the attempt it commits with: %v", err)
	}
}

func TestARoleSendThatNeverLeavesRestoresItsUntriedWindow(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, row := range []struct {
			name          string
			start, wait   time.Duration
			connectedOnly bool
			tried         bool
			pending       bool
			hours         int
		}{
			{"before its first-day limit", 23 * time.Hour, time.Minute, false, false, true, 0},
			{"the first try crosses its first day", 23 * time.Hour, 2 * time.Hour, false, false, true, 0},
			{"the first try crosses its third day", 71 * time.Hour, 2 * time.Hour, false, false, false, 72},
			{"only for a running session", 23 * time.Hour, 2 * time.Hour, true, false, false, 24},
			{"an earlier try for a running session", 23 * time.Hour, 2 * time.Hour, true, true, false, 24},
			{"an earlier try remains on record", 71 * time.Hour, 2 * time.Hour, false, true, false, 72},
		} {
			if row.connectedOnly && kind != listenerwire.DispatchPostMessage {
				continue
			}
			t.Run(kind+", "+row.name, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				if !row.tried {
					setNativeRoleIntentTime(t, rig, post)
				}
				if row.connectedOnly {
					if _, err := rig.database.Pool.Exec(t.Context(),
						`update comment_deliveries set connected_only = $2 where comment_id = $1`,
						post.ID, model.ConnectedOnlyColumn(true)); err != nil {
						t.Fatalf("make the message only for a running session: %v", err)
					}
				}
				if row.tried {
					if _, err := rig.database.Pool.Exec(t.Context(),
						`update delivery_intents set first_tried_at = created_at where post_id = $1`, post.ID); err != nil {
						t.Fatalf("record an earlier try: %v", err)
					}
				}
				intent := testserver.IntentOfPost(t, rig.database, post.ID)
				fake := clocktest.New(intent.CreatedAt.Add(row.start))
				(*api.ServerDepsForTest(rig.server)).Clock = fake
				hold := time.Now().Add(4 * time.Hour)
				var answered int
				wantLeft := time.Hour
				if row.tried && !row.connectedOnly {
					wantLeft -= model.RoleSendMargin
				}
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.NotSent})
				rig.sender.during = func(request rolesend.Request) {
					if request.Deadline == nil {
						t.Error("the post's send has no deadline")
					} else if left := time.Until(request.Deadline()); (left - wantLeft).Abs() > 10*time.Second {
						t.Errorf("the post's send has %s left, want %s on the database's clock", left, wantLeft)
					}
					fake.Advance(row.wait)
				}
				outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), intent, nil, model.Fence{
					Deadline: func() time.Time { return hold }, FenceHooks: model.FenceHooks{OnAnswered: func() { answered++ }},
				})
				if !outcome.Unsent && !errors.Is(err, model.ErrRelayUnsent) {
					t.Errorf("the relay answered %+v (%v), want it to say that it made no send", outcome, err)
				}
				stored := testserver.IntentOfPost(t, rig.database, post.ID)
				if row.tried {
					if stored.FirstTriedAt == nil || !stored.FirstTriedAt.Equal(*intent.FirstTriedAt) {
						t.Errorf("the unsent try left first try %v, want the earlier %v", stored.FirstTriedAt, intent.FirstTriedAt)
					}
				} else if stored.FirstTriedAt != nil {
					t.Errorf("the unsent post keeps the first try %v, want none", stored.FirstTriedAt)
				}
				if stored.AttemptCount != 0 || stored.NextAttemptAt != nil || answered != 0 {
					t.Errorf("the unsent post keeps %+v with %d answered tries, want no retry counted", stored, answered)
				}
				if !row.pending {
					want := "not sent: the relay could not send it within " + strconv.Itoa(row.hours) + " hours of its write"
					remembers := want
					if row.tried {
						want = "delivery may already have been delivered; the relay could not settle it within " + strconv.Itoa(row.hours) + " hours of its write"
						remembers = rolesend.UnconfirmedCause
						if !row.connectedOnly {
							want = "delivery may already have been delivered; the relay could not settle it within 72 hours of its first try"
						}
					}
					if err != nil || !outcome.Settled || stored.State != model.IntentFailed || core.DerefForTest(stored.LastError) != remembers {
						t.Fatalf("past its bound the relay answered %+v (%v), storing %+v, want it ended with %q", outcome, err, stored, remembers)
					}
					if attempt := attemptOfPost(t, rig.database, post, 1); attempt.failure != want {
						t.Errorf("the attempt's own line says %q, want %q", attempt.failure, want)
					}
					comments := apitest.UndeliveredComments(t, rig.database)
					if len(comments) != 1 || !strings.Contains(comments[0], "within "+strconv.Itoa(row.hours)+" hours") ||
						(!row.tried && !strings.Contains(comments[0], "It was never tried")) {
						t.Errorf("the post left the comments %q, want its %d-hour end with the right first-try account", comments, row.hours)
					}
					return
				}
				if row.wait < time.Hour {
					if !errors.Is(err, model.ErrFencePassed) || outcome != (model.IntentOutcome{}) {
						t.Errorf("before its send's bound the relay answered %+v (%v), want the hold's fence error", outcome, err)
					}
				} else if err != nil || !outcome.Retry || !outcome.SendWindowPassed || outcome.AwaitsRoleService || outcome.Error == "" || outcome.Settled {
					t.Errorf("after only the post's bound the relay answered %+v (%v), want this post alone to wait", outcome, err)
				}
				if stored.State != model.IntentPending || stored.LastError != nil {
					t.Fatalf("inside its restored window the post is %+v, want it pending with no error recorded", stored)
				}
				if attempt := attemptOfPost(t, rig.database, post, 1); attempt.state != model.DeliveryStatePending || attempt.session != "" {
					t.Errorf("the unsent attempt is %+v, want it pending with its resolution undone", attempt)
				}
				rig.sender.during = nil
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: roleHolder})
				if fake.Now().Before(intent.CreatedAt.Add(25 * time.Hour)) {
					fake.Set(intent.CreatedAt.Add(25 * time.Hour))
				}
				requireRelayed(t, rig.server, post.ID)
				if stored := testserver.IntentOfPost(t, rig.database, post.ID); stored.State != model.IntentSent || stored.FirstTriedAt == nil {
					t.Errorf("in day two the never-tried post is %+v, want its first send inside its 72-hour window", stored)
				}
				if requests := rig.sender.requests(); len(requests) != 1 {
					t.Errorf("in day two the role service took %d requests, want one", len(requests))
				}
			})
		}
	}
}

func TestARoleSendThatNeverLeavesClearsOnlyItsOwnFirstTry(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		old  bool
	}{
		{"an earlier try", true},
		{"another writer's timestamp", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleSendRig(t)
			post := rig.seed(t, listenerwire.DispatchPostComment)
			if row.old {
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Unavailable})
				outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), testserver.IntentOfPost(t, rig.database, post.ID), nil, model.Fence{})
				if err != nil || !outcome.Retry || outcome.Unsent {
					t.Fatalf("the earlier try answered %+v (%v), want a retry of a send that the role service may have taken", outcome, err)
				}
			}
			before := testserver.IntentOfPost(t, rig.database, post.ID)
			want := before.FirstTriedAt
			rig.sender.during = func(rolesend.Request) {
				if !row.old {
					if err := rig.database.Pool.QueryRow(t.Context(), `
						update delivery_intents set first_tried_at = first_tried_at + interval '1 second'
						where id = $1 returning first_tried_at
					`, before.ID).Scan(&want); err != nil {
						t.Fatalf("replace the first try with another writer's time: %v", err)
					}
				}
			}
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.NotSent})
			if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), before, nil, model.Fence{}); !errors.Is(err, model.ErrFencePassed) || !errors.Is(err, model.ErrRelayUnsent) {
				t.Fatalf("the unsent try answered %v, want the fence error and %v", err, model.ErrRelayUnsent)
			}
			if got := testserver.IntentOfPost(t, rig.database, post.ID).FirstTriedAt; got == nil || want == nil || !got.Equal(*want) {
				t.Errorf("the unsent try left the first try %v, want %v preserved", got, want)
			}
		})
	}
}

const (
	firstPublisher = "00000000-0000-0000-0000-000000000001"
	nextPublisher  = "00000000-0000-0000-0000-000000000002"
)

var errPublisherHoldTaken = errors.New("another process took the publisher hold")

func (rig *roleSendRig) givePublisherHold(t *testing.T, holder string) {
	t.Helper()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into duty_holds (name, holder, expires_at)
		values ('dispatch-outbox', $1, now() + interval '1 hour')
		on conflict (name) do update set holder = excluded.holder, expires_at = excluded.expires_at
	`, holder); err != nil {
		t.Fatalf("give the publisher hold to %s: %v", holder, err)
	}
}

func publisherFence(holder string) model.Fence {
	return model.Fence{Hold: func(ctx context.Context, tx pgx.Tx) error {
		var mine bool
		if err := tx.QueryRow(ctx, `
			select holder = $1::uuid and expires_at > now()
			from duty_holds where name = 'dispatch-outbox' for share
		`, holder).Scan(&mine); err != nil {
			return err
		}
		if !mine {
			return errPublisherHoldTaken
		}
		return nil
	}}
}

func TestANotSentRoleSendClearsItsFirstTryOnlyUnderItsPublisherHold(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, row := range []struct {
			name      string
			cancelled bool
			tried     bool
		}{
			{name: "another process takes the publisher hold"},
			{name: "the lane is cancelled while the publisher hold stands", cancelled: true},
			{name: "another process takes the publisher hold on a later try", tried: true},
			{name: "a later try's lane is cancelled while the publisher hold stands", cancelled: true, tried: true},
		} {
			t.Run(kind+", "+row.name, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				if row.tried {
					if _, err := rig.database.Pool.Exec(t.Context(),
						`update delivery_intents set first_tried_at = created_at, comment_relay_first_tried_at = created_at where post_id = $1`, post.ID); err != nil {
						t.Fatalf("record the earlier try: %v", err)
					}
				}
				rig.reads.set(holds(roleHolder, "steer"))
				rig.givePublisherHold(t, firstPublisher)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var firstTry *time.Time
				rig.sender.during = func(rolesend.Request) {
					firstTry = testserver.IntentOfPost(t, rig.database, post.ID).FirstTriedAt
					if firstTry == nil {
						t.Fatal("the send began without its first try on record")
					}
					if attempt := attemptOfPost(t, rig.database, post, 1); attempt.session != "" {
						t.Fatalf("the open send has attempt %+v, want it to name nobody", attempt)
					}
					if row.cancelled {
						cancel()
					} else {
						rig.givePublisherHold(t, nextPublisher)
					}
				}
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.NotSent})
				outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(ctx, testserver.IntentOfPost(t, rig.database, post.ID), nil, publisherFence(firstPublisher))
				// The end of a try asks for the hold only where it takes something back: a first try's time, or a cause
				// that the try took away. Every other end stops the lane.
				wantError := errPublisherHoldTaken
				if row.cancelled || row.tried {
					wantError = model.ErrFencePassed
				}
				if !errors.Is(err, wantError) || !errors.Is(err, model.ErrRelayUnsent) || outcome != (model.IntentOutcome{}) {
					t.Errorf("the unsent relay answered %+v (%v), want no outcome, %v and %v", outcome, err, wantError, model.ErrRelayUnsent)
				}
				stored := testserver.IntentOfPost(t, rig.database, post.ID)
				if row.cancelled {
					if row.tried {
						if stored.FirstTriedAt == nil || !stored.FirstTriedAt.Equal(*firstTry) {
							t.Errorf("the cancelled later try left first try %v, want %v kept", stored.FirstTriedAt, firstTry)
						}
					} else if stored.FirstTriedAt != nil {
						t.Errorf("the cancelled, unsent try keeps first try %v, want none", stored.FirstTriedAt)
					}
				} else {
					if stored.FirstTriedAt == nil || !stored.FirstTriedAt.Equal(*firstTry) {
						t.Errorf("the old holder left first try %v, want %v kept for the next holder", stored.FirstTriedAt, firstTry)
					}
				}
				if attempt := attemptOfPost(t, rig.database, post, 1); attempt != (recordedAttempt{state: model.DeliveryStatePending}) {
					t.Errorf("the unsent attempt is %+v, want it pending with no session", attempt)
				}
				if stored.State != model.IntentPending || stored.AttemptCount != 0 || stored.LastError != nil {
					t.Errorf("the unsent relay left %+v, want the post pending with no retry counted", stored)
				}
			})
		}
	}
}

func TestARoleSendKeepsAnEarlierHoldDeadline(t *testing.T) {
	t.Parallel()
	rig := newRoleSendRig(t)
	post := rig.seed(t, listenerwire.DispatchPostComment)
	hold := time.Now().Add(time.Minute)
	rig.sender.during = func(request rolesend.Request) {
		if request.Deadline == nil || !request.Deadline().Equal(hold) {
			t.Error("the post's send did not keep the earlier hold deadline")
		}
	}
	rig.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: roleHolder})
	if outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), testserver.IntentOfPost(t, rig.database, post.ID), nil, model.Fence{
		Deadline: func() time.Time { return hold },
	}); err != nil || !outcome.Settled || outcome.Unsent {
		t.Errorf("the send answered %+v (%v), want it settled with its send counted", outcome, err)
	}
}

func TestALaterRoleTryWhoseProcessWindowPassedWaitsOnlyItsLane(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newRoleSendRig(t)
			post := rig.seed(t, kind)
			if _, err := rig.database.Pool.Exec(t.Context(),
				`update delivery_intents set first_tried_at = created_at where post_id = $1`, post.ID); err != nil {
				t.Fatalf("record the earlier try: %v", err)
			}
			before := testserver.IntentOfPost(t, rig.database, post.ID)
			(*api.ServerDepsForTest(rig.server)).Clock = clocktest.New(before.CreatedAt.Add(model.RoleMaxTryAge - time.Nanosecond))
			hold := time.Now().Add(time.Hour)
			rig.sender.during = func(request rolesend.Request) {
				if request.Deadline == nil || time.Now().Before(request.Deadline()) {
					t.Fatal("the later try's process send window has not passed")
				}
			}
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.NotSent})
			var answered int
			outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), before, nil, model.Fence{
				Deadline: func() time.Time { return hold }, FenceHooks: model.FenceHooks{OnAnswered: func() { answered++ }},
			})
			if err != nil || !outcome.Retry || !outcome.Unsent || !outcome.SendWindowPassed || outcome.AwaitsRoleService || outcome.Settled || outcome.Error == "" {
				t.Errorf("after the process window passed the relay answered %+v (%v), want only this lane to wait, with no send made", outcome, err)
			}
			stored := testserver.IntentOfPost(t, rig.database, post.ID)
			if stored.State != model.IntentPending || stored.AttemptCount != 0 || stored.LastError != nil ||
				stored.FirstTriedAt == nil || !stored.FirstTriedAt.Equal(*before.FirstTriedAt) || answered != 0 {
				t.Errorf("the unsent later try left %+v with %d answers, want its earlier try kept and no retry counted", stored, answered)
			}
		})
	}
}

func TestARoleTryThatWaitsPastItsWindowMakesNoSend(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, row := range []struct {
			name          string
			start, end    time.Duration
			connectedOnly bool
			hours         int
		}{
			{"the first day's end", 23 * time.Hour, 25 * time.Hour, false, 0},
			{"the third day's end", 71 * time.Hour, 73 * time.Hour, false, 72},
			{"only a running session", 23 * time.Hour, 25 * time.Hour, true, 24},
		} {
			if row.connectedOnly && kind != listenerwire.DispatchPostMessage {
				continue
			}
			t.Run(kind+", "+row.name, func(t *testing.T) {
				t.Parallel()
				stamp := storetest.NewStatementGate()
				rig := newRoleSendRig(t, func(input *testserver.TestServerOptions) { input.Tracer = stamp })
				post := rig.seed(t, kind)
				setNativeRoleIntentTime(t, rig, post)
				if row.connectedOnly {
					if _, err := rig.database.Pool.Exec(t.Context(),
						`update comment_deliveries set connected_only = $2 where comment_id = $1`,
						post.ID, model.ConnectedOnlyColumn(true)); err != nil {
						t.Fatalf("make the message only for a running session: %v", err)
					}
				}
				rig.reads.set(holds(roleHolder, "steer"))
				intent := testserver.IntentOfPost(t, rig.database, post.ID)
				fake := clocktest.New(intent.CreatedAt.Add(row.start))
				(*api.ServerDepsForTest(rig.server)).Clock = fake
				var stamped bool
				stamp.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) {
					stamped = true
					fake.Set(intent.CreatedAt.Add(row.end))
				})
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: roleHolder})
				var answered int
				outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), intent, nil, model.Fence{
					FenceHooks: model.FenceHooks{OnAnswered: func() { answered++ }},
				})
				if !stamped {
					t.Fatal("the relay did not reach the first-try write")
				}
				if requests := rig.sender.requests(); len(requests) != 0 {
					t.Errorf("the role service took %+v after the original send limit, want nothing", requests)
				}
				if !outcome.Unsent {
					t.Errorf("the relay answered %+v (%v), want it to say that it made no send", outcome, err)
				}
				stored := testserver.IntentOfPost(t, rig.database, post.ID)
				if stored.FirstTriedAt != nil || stored.AttemptCount != 0 || stored.NextAttemptAt != nil || answered != 0 {
					t.Errorf("the unsent post left %+v with %d answered tries, want no first try or retry counted", stored, answered)
				}
				if row.hours == 0 {
					if err != nil || !outcome.Retry || !outcome.SendWindowPassed || outcome.AwaitsRoleService || outcome.Settled || outcome.Error == "" ||
						stored.State != model.IntentPending || stored.LastError != nil {
						t.Errorf("the never-tried post answered %+v (%v), storing %+v, want its 72-hour window restored", outcome, err, stored)
					}
					if attempt := attemptOfPost(t, rig.database, post, 1); attempt != (recordedAttempt{state: model.DeliveryStatePending}) {
						t.Errorf("the unsent attempt is %+v, want its resolution undone", attempt)
					}
					if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 0 {
						t.Errorf("the never-tried post left %q, want no undelivered comment", comments)
					}
				} else {
					want := "not sent: the relay could not send it within " + strconv.Itoa(row.hours) + " hours of its write"
					if err != nil || !outcome.Settled || outcome.State != model.IntentFailed ||
						stored.State != model.IntentFailed || core.DerefForTest(stored.LastError) != want {
						t.Errorf("the unsent post answered %+v (%v), storing %+v, want it failed with %q", outcome, err, stored, want)
					}
					if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 1 || !strings.Contains(comments[0], "It was never tried") {
						t.Errorf("the unsent post left %q, want one account that it was never tried", comments)
					}
				}
			})
		}
	}
}

func TestARoleTryWhoseFirstTryChangedBeforeItsSendIsLeftAlone(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, row := range []struct {
			name            string
			tried, holdLost bool
		}{
			{name: "first try"},
			{name: "later try", tried: true},
			{name: "first try whose publisher hold is lost", holdLost: true},
			{name: "later try whose publisher hold is lost", tried: true, holdLost: true},
		} {
			t.Run(kind+", "+row.name, func(t *testing.T) {
				t.Parallel()
				stamp := storetest.NewStatementGate()
				rig := newRoleSendRig(t, func(input *testserver.TestServerOptions) { input.Tracer = stamp })
				post := rig.seed(t, kind)
				if row.tried {
					if _, err := rig.database.Pool.Exec(t.Context(),
						`update delivery_intents set first_tried_at = created_at where post_id = $1`, post.ID); err != nil {
						t.Fatalf("record the earlier try: %v", err)
					}
				}
				rig.reads.set(holds(roleHolder, "steer"))
				rig.givePublisherHold(t, firstPublisher)
				intent := testserver.IntentOfPost(t, rig.database, post.ID)
				var replaced bool
				var want time.Time
				var atWrite recordedAttempt
				stamp.Arm(stampsAFirstTry, func(context.Context, *pgx.Conn) {
					replaced = true
					atWrite = attemptOfPost(t, rig.database, post, 1)
					if err := rig.database.Pool.QueryRow(t.Context(), `
						update delivery_intents set first_tried_at = created_at + interval '1 second'
						where id = $1 returning first_tried_at
					`, intent.ID).Scan(&want); err != nil {
						t.Fatalf("replace the claimed first try: %v", err)
					}
					if row.holdLost {
						rig.givePublisherHold(t, nextPublisher)
					}
				})
				outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), intent, nil, publisherFence(firstPublisher))
				if !replaced {
					t.Fatal("the relay did not compare its claimed first try before sending")
				}
				wantOutcome, wantAttempt := model.IntentOutcome{Unsent: true}, recordedAttempt{state: model.DeliveryStatePending}
				if atWrite != wantAttempt {
					t.Errorf("at the first-try write the attempt is %+v, want %+v, which names nobody before the send", atWrite, wantAttempt)
				}
				if err != nil || outcome != wantOutcome {
					t.Errorf("the relay answered %+v (%v), want %+v", outcome, err, wantOutcome)
				}
				stored := testserver.IntentOfPost(t, rig.database, post.ID)
				if stored.FirstTriedAt == nil || !stored.FirstTriedAt.Equal(want) || stored.State != model.IntentPending ||
					stored.AttemptCount != 0 || stored.NextAttemptAt != nil || stored.LastError != nil {
					t.Errorf("the changed intent is %+v, want it pending with first try %v unchanged", stored, want)
				}
				if requests := rig.sender.requests(); len(requests) != 0 {
					t.Errorf("the role service took %+v, want nothing after the first try changed", requests)
				}
				if attempt := attemptOfPost(t, rig.database, post, 1); attempt != wantAttempt {
					t.Errorf("the unsent attempt is %+v, want %+v", attempt, wantAttempt)
				}
			})
		}
	}
}

func TestAPostDeletedBeforeItsSendTurnIsNotSent(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			clockRead := storetest.NewStatementGate()
			rig := newRoleSendRig(t, func(input *testserver.TestServerOptions) { input.Tracer = clockRead })
			post := rig.seed(t, kind)
			rig.reads.set(holds(roleHolder, "steer"))
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: roleHolder})
			var deleted bool
			clockRead.Arm(readsTheSendClock, func(context.Context, *pgx.Conn) {
				deleted = true
				if response := apitest.DispatchRequest(t, rig.handler, http.MethodDelete, "/api/v1/"+kind+"s/"+post.ID, nil, "alice"); response.Code != http.StatusOK {
					t.Errorf("delete the %s before its send: status=%d body=%s", kind, response.Code, response.Body.String())
				}
			})
			outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), testserver.IntentOfPost(t, rig.database, post.ID), nil, model.Fence{})
			if !deleted {
				t.Fatal("the relay did not read the clock before its first-try write")
			}
			if err != nil || !outcome.Unsent {
				t.Errorf("the relay answered %+v (%v), want it to say that it made no send", outcome, err)
			}
			requireRelayed(t, rig.server, post.ID)
			if requests := rig.sender.requests(); len(requests) != 0 {
				t.Errorf("the role service took %+v, want nothing of a deleted %s", requests, kind)
			}
			if stored := testserver.IntentOfPost(t, rig.database, post.ID); stored.State == model.IntentPending || stored.FirstTriedAt != nil {
				t.Errorf("the deleted %s left the intent %+v, want it settled and never tried", kind, stored)
			}
			if got := attemptOfPost(t, rig.database, post, 1); got.state != model.DeliveryStateFailed || got.failure != contracts.DeletedPostDeliveryError {
				t.Errorf("the deleted %s left the attempt %+v, want it failed with %q", kind, got, contracts.DeletedPostDeliveryError)
			}
		})
	}
}

func TestAFirstTryClearedSinceTheIntentWasLoadedRestoresItsWindow(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, pastBound := range []bool{false, true} {
			name := kind + ", loaded as due"
			if pastBound {
				name = kind + ", loaded as past its bound"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newRoleSendRig(t)
				post := rig.seed(t, kind)
				setNativeRoleIntentTime(t, rig, post)
				if _, err := rig.database.Pool.Exec(t.Context(),
					`update delivery_intents set first_tried_at = created_at where post_id = $1`, post.ID); err != nil {
					t.Fatalf("record the first try before loading the intent: %v", err)
				}
				loaded := testserver.IntentOfPost(t, rig.database, post.ID)
				loaded.PastBound = pastBound
				(*api.ServerDepsForTest(rig.server)).Clock = clocktest.New(loaded.CreatedAt.Add(25 * time.Hour))
				if _, err := rig.database.Pool.Exec(t.Context(),
					`update delivery_intents set first_tried_at = null where id = $1`, loaded.ID); err != nil {
					t.Fatalf("clear the unsent first try after the intent was loaded: %v", err)
				}
				rig.sender.tell(rolesend.Answer{Outcome: rolesend.Delivered, Holder: roleHolder})
				var answered int
				outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), loaded, nil, model.Fence{
					FenceHooks: model.FenceHooks{OnAnswered: func() { answered++ }},
				})
				stored := testserver.IntentOfPost(t, rig.database, post.ID)
				if pastBound {
					if err != nil || outcome != (model.IntentOutcome{Unsent: true}) {
						t.Errorf("the stale past-bound intent answered %+v (%v), want it left pending with no send made", outcome, err)
					}
					if stored.State != model.IntentPending || stored.FirstTriedAt != nil || stored.AttemptCount != 0 ||
						stored.NextAttemptAt != nil || stored.LastError != nil || stored.SettledAt != nil || answered != 0 {
						t.Errorf("the stale past-bound intent left %+v with %d answers, want no send or accounting change", stored, answered)
					}
					if requests := rig.sender.requests(); len(requests) != 0 {
						t.Errorf("the role service took %+v, want nothing for this stale past-bound selection", requests)
					}
					if attempt := attemptOfPost(t, rig.database, post, 1); attempt != (recordedAttempt{state: model.DeliveryStatePending}) {
						t.Errorf("the stale past-bound attempt is %+v, want it unchanged", attempt)
					}
				} else {
					if err != nil || !outcome.Settled || outcome.Unsent || stored.State != model.IntentSent || stored.FirstTriedAt == nil || answered != 1 {
						t.Errorf("the due intent answered %+v (%v), storing %+v with %d answers, want its first send in day two", outcome, err, stored, answered)
					}
					if requests := rig.sender.requests(); len(requests) != 1 {
						t.Errorf("the role service took %+v, want the due post's first send", requests)
					}
				}
				if comments := apitest.UndeliveredComments(t, rig.database); len(comments) != 0 {
					t.Errorf("the post left the undelivered comments %q, want none inside its restored window", comments)
				}
			})
		}
	}
}
