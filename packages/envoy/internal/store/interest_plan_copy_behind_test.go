package store

import (
	"errors"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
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
		name                     string
		topics                   []string
		written, removed, copied bool
		stored, kept             bool
	}{
		{name: "a copy that has not applied the row answers it absent", topics: []string{kept}, written: true, stored: true, kept: true},
		{name: "control: the row was removed", topics: []string{kept}, written: true, removed: true},
		{name: "control: no row was ever written"},
		{name: "its row holds only its own subjects", topics: bus.SessionOwnSubjects(sessionID), written: true, stored: true},
		{name: "a copy still holds only its own subjects after deletion", topics: bus.SessionOwnSubjects(sessionID), written: true, removed: true, copied: true, stored: true},
		{name: "its own subjects do not hide a retained topic", topics: slices.Concat(bus.SessionOwnSubjects(sessionID), []string{kept}), written: true, stored: true, kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			defer cleanup()
			r, bucket := coldRegistry(t, conn)
			var revision uint64
			if tc.written {
				revision = putInterest(t, bucket, Interest{SessionID: sessionID, MachineID: "m1", Topics: tc.topics}, r.now)
			}
			var older natsgo.KeyValueEntry
			if tc.copied {
				var err error
				older, err = bucket.Get(sessionID)
				if err != nil {
					t.Fatalf("read %s's row before deletion: %v", sessionID, err)
				}
			}
			if tc.removed {
				if err := bucket.Delete(sessionID); err != nil {
					t.Fatalf("remove %s's row: %v", sessionID, err)
				}
				revision++
			}
			r.watcher = kvwatch.New("interest registry", withTwin(interestCopyBehindKV{KeyValue: bucket, key: sessionID, older: older}, r.watcher.KV()), interestCache{r})
			read, err := r.watcher.KV().Get(sessionID)
			switch {
			case older == nil && !errors.Is(err, natsgo.ErrKeyNotFound),
				older != nil && (err != nil || read.Revision() != older.Revision()):
				t.Fatalf("a direct get of %s through the copy = %v (%v), want %v", sessionID, read, err, older)
			}
			if tc.copied {
				revision = older.Revision()
			}

			plan, err := r.PlanInterest(t.Context(), sessionID, []string{requested})
			if err != nil {
				t.Fatalf("plan %s's row: %v", sessionID, err)
			}
			if plan.Stored != tc.stored || plan.Revision != revision || slices.Contains(plan.Topics, kept) != tc.kept {
				t.Fatalf("the plan is %+v, want stored %t at revision %d, holding %s: %t", plan, tc.stored, revision, kept, tc.kept)
			}
		})
	}
}

func TestAPlanOnACopyFromBeforeTheSessionFollowedATopicStillFindsItsRow(t *testing.T) {
	t.Parallel()
	const sessionID, kept = "ses_plan_before_follow", "notifications.team.kept"
	conn, cleanup := connectNATS(t)
	defer cleanup()
	r, bucket := coldRegistry(t, conn)
	own := bus.SessionOwnSubjects(sessionID)[:1]
	putInterest(t, bucket, Interest{SessionID: sessionID, MachineID: "m1", Topics: own}, r.now)
	older, err := bucket.Get(sessionID)
	if err != nil {
		t.Fatalf("read the row before the follow: %v", err)
	}
	putInterest(t, bucket, Interest{SessionID: sessionID, MachineID: "m1", Topics: append([]string{kept}, own...)}, r.now)
	r.watcher = kvwatch.New("interest registry", withTwin(interestCopyBehindKV{KeyValue: bucket, key: sessionID, older: older}, r.watcher.KV()), interestCache{r})
	first, err := r.PlanInterest(t.Context(), sessionID, []string{kept})
	if err != nil {
		t.Fatalf("plan from the older copy: %v", err)
	}
	second, err := r.PlanInterestAfterConflict(t.Context(), sessionID, []string{kept})
	if err != nil {
		t.Fatalf("plan after the conflict: %v", err)
	}
	t.Logf("first plan: stored %t revision %d; plan after the conflict: stored %t revision %d", first.Stored, first.Revision, second.Stored, second.Revision)
	if !first.Stored {
		t.Fatalf("the first plan says that the session has no row, but the copy holds its row from before it followed %s", kept)
	}
	if !second.Stored || second.Revision <= first.Revision || !slices.Contains(second.Topics, kept) {
		t.Fatalf("the plan after the conflict is %+v, want the newer stored row holding %s", second, kept)
	}
}
