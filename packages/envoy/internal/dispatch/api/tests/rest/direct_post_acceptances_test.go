//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	copiedTakenMessage   = "7a2c9e40-5d1b-4f63-8e75-1a2b3c4d5e01"
	copiedUntakenMessage = "7a2c9e40-5d1b-4f63-8e75-1a2b3c4d5e02"
)

func acceptanceSets(t *testing.T, database *store.Store) (held, accepted []string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select array_agg(comment_id::text order by comment_id::text) from comment_acceptances), '{}'),
		       coalesce((select array_agg(distinct comment_id::text order by comment_id::text)
		                 from comment_deliveries where accepted_at is not null), '{}')`).Scan(&held, &accepted); err != nil {
		t.Fatalf("read comment_acceptances and the comments with an accepted attempt: %v", err)
	}
	return held, accepted
}

// TestCommentAcceptancesHoldExactlyTheCommentsWithAnAcceptedAttempt: comment_acceptances holds a
// row for each comment that has an accepted attempt, and for no other: the direct posts S took
// through the take at each version, the message S took on the release before this one, whose
// accepted attempt the copy carried, and a message the release before stores and S takes there
// after release 1's migrations, whose accepted attempt the bridge carries. A post S has not taken,
// one whose take was refused, and messages nobody took hold none. Production change that fails it:
// a take, the copy of message_deliveries or the bridge of an attempt that writes an accepted attempt
// of a comment and no row of comment_acceptances, or one that writes a row for an attempt nobody
// accepted.
func TestCommentAcceptancesHoldExactlyTheCommentsWithAnAcceptedAttempt(t *testing.T) {
	t.Parallel()
	database := baseStoreThenReleaseOne(t, func(database *store.Store) {
		execAll(t, database, "write the base's direct messages to S, one of them taken",
			[]any{`insert into messages (id, author, body, target, created_at)
			       values ($1, '{"kind":"user","id":"alice"}', 'A message S took.', $2, now() - interval '3 minutes')`,
				copiedTakenMessage, "session:" + apitest.DirectSession},
			[]any{`insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, requested_by, accepted_at, accepted_as)
			       values ($1, 1, 'steer', $2, 'sent', 'envelope-taken', '{"kind":"user","id":"alice"}', now() - interval '2 minutes', 'user_turn')`,
				copiedTakenMessage, apitest.DirectSession},
			[]any{`insert into messages (id, author, body, target, created_at)
			       values ($1, '{"kind":"user","id":"alice"}', 'A message nobody took.', $2, now() - interval '3 minutes')`,
				copiedUntakenMessage, "session:" + apitest.DirectSession},
			[]any{`insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, requested_by)
			       values ($1, 1, 'steer', $2, 'sent', 'envelope-untaken', '{"kind":"user","id":"alice"}')`,
				copiedUntakenMessage, apitest.DirectSession},
		)
	})
	rig := testserver.NewDirectPostRigOn(t, testserver.TestServerOptions{Store: database})

	want := []string{copiedTakenMessage}
	for _, version := range []string{"v1", "v2"} {
		post := rig.Post(t, "v1", apitest.DirectSession, apitest.DirectText("A direct post S takes at "+version))
		if took := rig.Take(t, version, post, 1, apitest.DirectSession, nil); took.Code != http.StatusOK {
			t.Fatalf("S's take at %s: status=%d body=%s, want 200", version, took.Code, took.Body.String())
		}
		want = append(want, post)
	}
	rig.Post(t, "v1", apitest.DirectSession, apitest.DirectText("A direct post S has not taken"))
	refused := rig.Post(t, "v1", apitest.DirectSession, apitest.DirectText("A direct post T may not take"))
	if other := rig.Take(t, "v2", refused, 1, apitest.StrangerSession, nil); apitest.RefusalCode(other.Body.Bytes()) != "ACCEPT_FORBIDDEN" {
		t.Fatalf("T's take of S's post: status=%d body=%s, want 403 ACCEPT_FORBIDDEN", other.Code, other.Body.String())
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	mirrored := rig.CarriedMessage(t, alice, "session:"+apitest.DirectSession, apitest.DirectSession, "sent", apitest.DirectText("A message S takes on the release before"))
	apitest.SeedExec(t, rig.Database, "the base's take of its message", `
		update message_deliveries set accepted_at = now(), accepted_as = 'user_turn' where message_id = $1 and attempt = 1`, mirrored)
	want = append(want, mirrored)
	rig.CarriedMessage(t, alice, "session:"+apitest.DirectSession, apitest.DirectSession, "sent", apitest.DirectText("A message nobody takes on the release before"))

	slices.Sort(want)
	held, accepted := acceptanceSets(t, rig.Database)
	if !slices.Equal(held, want) {
		t.Errorf("comment_acceptances holds %v, want the comments S took %v", held, want)
	}
	if !slices.Equal(accepted, want) {
		t.Errorf("the comments with an accepted attempt are %v, want %v", accepted, want)
	}
}

// TestASecondTakeTheTakesCheckMissesMeetsTheAcceptancesKey: the database refuses a second take of
// a post that the take's own check lets through. S takes attempt 1; the attempt's acceptance is
// then cleared beneath the check, which reads the attempts, as a read that misses the first take
// would find them; alice's retry opens attempt 2, whose take passes every check and meets the key
// of comment_acceptances that the first take wrote. It is answered 409 ACCEPT_ALREADY_ACCEPTED,
// as the check answers a second take, at each version, and accepts no attempt and appends no
// comment.accepted. Production change that fails it: a take that writes no row of
// comment_acceptances, or one that answers the key's refusal with a server error.
func TestASecondTakeTheTakesCheckMissesMeetsTheAcceptancesKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			post := rig.Post(t, "v1", apitest.DirectSession, apitest.DirectText("A direct post S takes twice at "+version))
			if took := rig.Take(t, version, post, 1, apitest.DirectSession, nil); took.Code != http.StatusOK {
				t.Fatalf("S's first take: status=%d body=%s, want 200", took.Code, took.Body.String())
			}
			apitest.SeedExec(t, rig.Database, "hide the first take from the take's check", `
				update comment_deliveries set accepted_at = null, accepted_as = null where comment_id = $1`, post)
			attempt := rig.RequireRetried(t, "alice's retry", post, rig.Retry(t, post, "steer", "alice")).Attempt
			before := acceptedOf(t, rig.Database, post)
			second := rig.Take(t, version, post, attempt, apitest.DirectSession, nil)
			if second.Code != http.StatusConflict || apitest.RefusalCode(second.Body.Bytes()) != "ACCEPT_ALREADY_ACCEPTED" {
				t.Errorf("S's second take, of attempt %d: status=%d body=%s, want 409 ACCEPT_ALREADY_ACCEPTED", attempt, second.Code, second.Body.String())
			}
			if after := acceptedOf(t, rig.Database, post); after != before {
				t.Errorf("the refused take wrote: before %s, after %s", before, after)
			}
		})
	}
}
