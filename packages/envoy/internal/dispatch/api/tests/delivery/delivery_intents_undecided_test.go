//go:build testhooks

package delivery_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestATryPausesThePostsBehindItOnlyWhereNoPostCanBeJudged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		missing   error
		undecided bool
	}{
		{"no post can be judged", envoybus.ErrAuthorizationAnswerMissing, false},
		{"this post alone cannot be judged", envoybus.ErrItemUndecided, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session = "s-undecided"
			listener := newReadAsBeforeListener(t, map[string]readAsBeforeSession{
				session: {title: "undecided", capabilities: []string{"steer"}},
			}, nil)
			rig := newIntentRig(t, "UND", listener, nil, testserver.TestServerOptions{})
			first := testserver.IntentsOf(t, rig.database, rig.DirectMessage(t, "The message that waits.", session, nil))[0]
			behind := testserver.IntentsOf(t, rig.database, rig.DirectMessage(t, "The message behind it.", session, nil))[0]

			missing := api.UnsentOutcomeForTest(fmt.Errorf("%w: %w", dispatchenvoy.ErrUnreachable, row.missing))
			later := first.CreatedAt.Add(30 * 24 * time.Hour)
			if !api.ServerIntentShouldRetryForTest(rig.served, first, first.CreatedAt, first.RetryDeadline(first.CreatedAt, later), missing, later) {
				t.Fatal("after 30 days without an answer the message is given up, want it tried again")
			}
			outcome, err := api.ServerRecordIntentRetryForTest(rig.served, store.OnRelayPool(t.Context()), first, missing, model.Fence{})
			if err != nil || outcome.Settled || !outcome.Retry || outcome.Undecided != row.undecided {
				t.Fatalf("the try is recorded as %+v, %v; want a retry with undecided %v", outcome, err, row.undecided)
			}
			for _, want := range []struct {
				name             string
				id               string
				waits, undecided bool
			}{
				{"the message that waits", first.ID, true, row.undecided},
				{"the message behind it", behind.ID, !row.undecided, false},
			} {
				var waits, undecided bool
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select unanswered_since is not null, coalesce(undecided, false) from delivery_intents where id = $1`, want.id,
				).Scan(&waits, &undecided); err != nil {
					t.Fatal(err)
				}
				if waits != want.waits || undecided != want.undecided {
					t.Errorf("%s: waits %v, undecided %v; want %v and %v", want.name, waits, undecided, want.waits, want.undecided)
				}
			}
		})
	}
}
