//go:build testhooks

package delivery_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

func requireNoVacancyMark(t *testing.T, what string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if strings.Contains(text, model.RoleVacancyRetryPrefix) {
			t.Errorf("%s reads %q, want no %q in it", what, text, model.RoleVacancyRetryPrefix)
		}
	}
}

func TestARefusalAfterALostAnswerToARoleThatWaitsSaysTheTryMayHaveArrived(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newRoleSendRig(t)
			post := testserver.SeedKeptAttempt(t, rig.server, rig.database, rig.issue, kind, "role:"+controllerRole).Post
			rig.reads.set(holds(roleHolder, "steer"))
			rig.sender.tell(rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored},
				rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"})
			relay := func() {
				t.Helper()
				intent := testserver.IntentOfPost(t, rig.database, post.ID)
				if _, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), intent, nil, model.Fence{}); err != nil {
					t.Fatalf("relay the %s: %v", kind, err)
				}
			}
			relay()
			rig.exec(t, `update delivery_intents set last_error = $2 || last_error where post_id = $1 and last_error = $3`,
				post.ID, model.RoleVacancyRetryPrefix, rolesend.UnconfirmedCause)
			marked := testserver.IntentOfPost(t, rig.database, post.ID)
			if last := core.DerefForTest(marked.LastError); marked.State != model.IntentPending || last != model.RoleVacancyRetryPrefix+unconfirmedSend {
				t.Fatalf("UNKNOWN: after the lost answer the intent is %s with %q, want it pending with %q after the mark", marked.State, last, unconfirmedSend)
			}
			relay()

			want := recordedAttempt{state: "failed", session: roleHolder, failure: unconfirmedSend}
			got := attemptOfPost(t, rig.database, post, 1)
			if got != want {
				t.Errorf("the attempt is\n%+v, want\n%+v", got, want)
			}
			intent := testserver.IntentOfPost(t, rig.database, post.ID)
			last := core.DerefForTest(intent.LastError)
			if intent.State == model.IntentPending || last != unconfirmedSend {
				t.Errorf("the intent is %s with %q, want it ended with %q", intent.State, last, unconfirmedSend)
			}
			comments := apitest.UndeliveredComments(t, rig.database)
			if len(comments) != 1 || !strings.Contains(comments[0], "Dispatch does not know whether the "+kind) ||
				!strings.Contains(comments[0], idIsTaken+", but an earlier try may have arrived. "+rolesend.MayHaveArrivedAdvice) {
				t.Errorf("the undelivered comments are\n%q, want one that says that the earlier try may have arrived", comments)
			}
			requireNoVacancyMark(t, "what the relay told of the "+kind, append(comments, got.failure, last)...)
		})
	}
}

func TestAKeptCopysEndAfterATryToARoleThatWaitsSaysTheTryMayHaveArrived(t *testing.T) {
	t.Parallel()
	minute := func(at *time.Time) string {
		if at == nil {
			return "no time"
		}
		return at.UTC().Format("2006-01-02 15:04 UTC")
	}
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newPostRig(t)
			post := rig.Seed(t, kind)
			rig.Exec(t, `
				update delivery_intents set attempt_count = 1, first_tried_at = now() - interval '1 hour', last_error = $2 where post_id = $1
			`, post.ID, model.RoleVacancyRetryPrefix+receiptTimeout)
			rig.during = func() { rig.endKept(t, post, false) }
			requireRelayed(t, rig.server, post.ID)

			intent := testserver.IntentOfPost(t, rig.database, post.ID)
			if intent.SettledAt == nil {
				t.Fatalf("the intent is %+v, want it ended", intent)
			}
			got := attemptOfPost(t, rig.database, post, 1)
			last := core.DerefForTest(intent.LastError)
			if got.state != model.DeliveryStateFailed || got.failure != receiptTimeout || last != receiptTimeout {
				t.Errorf("the attempt is %+v and the intent ends with %q, want both failed with %q", got, last, receiptTimeout)
			}
			want := rig.issue + ": " + strings.NewReplacer(
				"POST", "the "+kind+" dispatch://"+rig.issue+"/"+kind+"/"+post.ID, "ROLE", servedRole,
				"FIRST", minute(intent.FirstTriedAt), "STOPPED", minute(intent.SettledAt),
			).Replace("Dispatch does not know whether POST reached the role `ROLE`. It was first tried at FIRST, and Dispatch stopped at STOPPED: "+
				"no session took it in time (`expired`), but an earlier try may have arrived. ") + rolesend.MayHaveArrivedAdvice
			comments := apitest.UndeliveredComments(t, rig.database)
			if len(comments) != 1 || comments[0] != want {
				t.Errorf("the undelivered comments are\n%q, want one\n%q", comments, want)
			}
			requireNoVacancyMark(t, "what the relay told of the "+kind, append(comments, got.failure, last)...)
		})
	}
}

func TestAnUnreadableIntentOfARoleThatWaitsEndsWithItsCauseAlone(t *testing.T) {
	t.Parallel()
	rig := newRoleSendRig(t)
	post := testserver.SeedKeptAttempt(t, rig.server, rig.database, rig.issue, listenerwire.DispatchPostMessage, "role:"+controllerRole).Post
	rig.exec(t, `update delivery_intents set attempt_count = 1, first_tried_at = now(), last_error = $2 where post_id = $1`,
		post.ID, model.RoleVacancyRetryPrefix+receiptTimeout)
	rig.exec(t, `update message_deliveries set requested_by = '5' where message_id = $1`, post.ID)
	intent := testserver.IntentOfPost(t, rig.database, post.ID)
	intent.PastBound = true
	outcome, err := api.ServerBackgroundForTest(rig.server).RelayIntent(t.Context(), intent, nil, model.Fence{})
	if err != nil || !outcome.Settled || outcome.State != model.IntentFailed {
		t.Fatalf("the relay of the unreadable message answered %+v, %v; want it settled failed", outcome, err)
	}
	if sends := len(rig.sender.requests()); sends != 0 {
		t.Errorf("the relay made %d sends of the unreadable message, want none", sends)
	}
	got := attemptOfPost(t, rig.database, post, 1)
	if got.state != model.DeliveryStateFailed || !strings.HasPrefix(got.failure, receiptTimeout+"; ") ||
		!strings.Contains(got.failure, "cannot unmarshal number") {
		t.Errorf("the attempt is %+v, want it failed with %q and then the error that ended it", got, receiptTimeout)
	}
	ended := testserver.IntentOfPost(t, rig.database, post.ID)
	last := core.DerefForTest(ended.LastError)
	if last != receiptTimeout {
		t.Errorf("the intent ends with %q, want %q", last, receiptTimeout)
	}
	requireNoVacancyMark(t, "what the relay told of the unreadable message", got.failure, last)
}
