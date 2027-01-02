//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/resttest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// row for each comment that has an accepted attempt, and for no other: the direct post S took
// through the take holds one, and a post S has not taken and one whose take was refused hold none.
// Production change that fails it: a take that writes an accepted attempt of a comment and no row of
// comment_acceptances, or one that writes a row for an attempt nobody accepted.
func TestCommentAcceptancesHoldExactlyTheCommentsWithAnAcceptedAttempt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)

	taken := rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post S takes"))
	if took := rig.Take(t, taken, 1, apitest.DirectSession, nil); took.Code != http.StatusOK {
		t.Fatalf("S's take: status=%d body=%s, want 200", took.Code, took.Body.String())
	}
	want := []string{taken}
	rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post S has not taken"))
	refused := rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post T may not take"))
	if other := rig.Take(t, refused, 1, apitest.StrangerSession, nil); apitest.RefusalCode(other.Body.Bytes()) != "ACCEPT_FORBIDDEN" {
		t.Fatalf("T's take of S's post: status=%d body=%s, want 403 ACCEPT_FORBIDDEN", other.Code, other.Body.String())
	}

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
// as the check answers a second take, and accepts no attempt and appends no comment.accepted.
// Production change that fails it: a take that writes no row of comment_acceptances, or one that
// answers the key's refusal with a server error.
func TestASecondTakeTheTakesCheckMissesMeetsTheAcceptancesKey(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDirectPostRig(t)
	post := rig.Post(t, apitest.DirectSession, apitest.DirectText("A direct post S takes twice"))
	if took := rig.Take(t, post, 1, apitest.DirectSession, nil); took.Code != http.StatusOK {
		t.Fatalf("S's first take: status=%d body=%s, want 200", took.Code, took.Body.String())
	}
	apitest.SeedExec(t, rig.Database, "hide the first take from the take's check", `
		update comment_deliveries set accepted_at = null, accepted_as = null where comment_id = $1`, post)
	attempt := rig.RequireRetried(t, "alice's retry", post, rig.Retry(t, post, "steer", "alice")).Attempt
	before := acceptedOf(t, rig.Database, post)
	second := rig.Take(t, post, attempt, apitest.DirectSession, nil)
	if second.Code != http.StatusConflict || apitest.RefusalCode(second.Body.Bytes()) != "ACCEPT_ALREADY_ACCEPTED" {
		t.Errorf("S's second take, of attempt %d: status=%d body=%s, want 409 ACCEPT_ALREADY_ACCEPTED", attempt, second.Code, second.Body.String())
	}
	if after := acceptedOf(t, rig.Database, post); after != before {
		t.Errorf("the refused take wrote: before %s, after %s", before, after)
	}
}
