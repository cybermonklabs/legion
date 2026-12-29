package store

import (
	"errors"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

func TestAPlanTakesARowAsMissingOnlyOnTheLeadersWord(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_plan_copy_behind"
		kept      = "notifications.team.kept"
		requested = "notifications.team.requested"
	)
	for _, tc := range []struct {
		name            string
		written, stored bool
	}{
		{"a copy that has not applied the row answers it absent", true, true},
		{"control: the row was removed", true, false},
		{"control: no row was ever written", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			defer cleanup()
			r, bucket := coldRegistry(t, conn)
			var revision uint64
			if tc.written {
				revision = putInterest(t, bucket, Interest{SessionID: sessionID, MachineID: "m1", Topics: []string{kept}}, r.now)
			}
			if tc.written && !tc.stored {
				if err := bucket.Delete(sessionID); err != nil {
					t.Fatalf("remove %s's row: %v", sessionID, err)
				}
				revision++
			}
			r.watcher = kvwatch.New("interest registry", withTwin(interestCopyBehindKV{KeyValue: bucket, key: sessionID}, r.watcher.KV()), interestCache{r})
			if _, err := r.watcher.KV().Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("a direct get of %s through the copy answers %v, want %v: the copy is not as the row needs it", sessionID, err, natsgo.ErrKeyNotFound)
			}

			plan, err := r.PlanInterest(t.Context(), sessionID, []string{requested})
			if err != nil {
				t.Fatalf("plan %s's row: %v", sessionID, err)
			}
			if plan.Stored != tc.stored || plan.Revision != revision || slices.Contains(plan.Topics, kept) != tc.stored {
				t.Fatalf("the plan is %+v, want stored %t at revision %d, holding %s: %t", plan, tc.stored, revision, kept, tc.stored)
			}
		})
	}
}
