package session

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAJudgedStopDeletesOnlyARevisionItsJudgeAdmits: StopWithinJudged deletes a revision its judge
// admits. It refuses a revision the judge does not admit, deleting nothing, also where the
// conditions would keep that revision for another reason. A revision written after the stop read
// an admitted one, which the beforeDelete's recheck finds, is read and judged again, and stays when
// the judge refuses it. Control for each refusal: the same stop under a judge that admits the
// revision gives StopWithin's answer, the conditions' keep or the delete.
func TestAJudgedStopDeletesOnlyARevisionItsJudgeAdmits(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	kv, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	register := func(t *testing.T, key, project string) {
		t.Helper()
		if err := r.Put(key, SessionEntry{MachineID: "edge-a", Projects: []string{project}}); err != nil {
			t.Fatalf("register %s for %s: %v", key, project, err)
		}
	}
	stored := func(t *testing.T, key string) []string {
		t.Helper()
		entry, found, err := r.StoredByWriter(testwait.Context(t), key)
		if err != nil {
			t.Fatalf("read %s at the leader: %v", key, err)
		}
		if !found {
			return nil
		}
		return entry.Projects
	}
	judges := func(admitsPrivate bool, judged *[][]string) func(SessionEntry) bool {
		return func(entry SessionEntry) bool {
			*judged = append(*judged, entry.Projects)
			return admitsPrivate || !slices.Contains(entry.Projects, "PRIV")
		}
	}
	// recheck is beforeDelete as the delete route's scope copy uses it (KnownSessions.
	// RecordStopScopeWithin): a stop whose read revision is no longer the newest moves on.
	recheck := func(write func()) func(ctx context.Context, stopping Stopping) error {
		calls := 0
		return func(ctx context.Context, stopping Stopping) error {
			calls++
			if calls == 1 && write != nil {
				write()
			}
			stands, err := stopping.Stands(ctx)
			switch {
			case err != nil:
				return err
			case !stands:
				return ErrStopRevisionMoved
			}
			return nil
		}
	}

	t.Run("an admitted revision", func(t *testing.T) {
		t.Parallel()
		const key = "ses_judged_public"
		register(t, key, "PUB")
		var judged [][]string
		outcome, err := r.StopWithinJudged(testwait.Context(t), key, DeleteConditions{}, judges(false, &judged), recheck(nil))
		if err != nil || outcome != EntryDeleted || stored(t, key) != nil {
			t.Fatalf("the judged stop of a public revision = %s, %v, leaving %v; want it deleted", outcome, err, stored(t, key))
		}
		if !slices.EqualFunc(judged, [][]string{{"PUB"}}, slices.Equal) {
			t.Errorf("the stop judged %v, want the one public revision", judged)
		}
	})

	t.Run("a refused revision the conditions would keep", func(t *testing.T) {
		t.Parallel()
		const key = "ses_judged_private_kept"
		register(t, key, "PRIV")
		keeps := DeleteConditions{NotRegisteredAfter: 1}
		var judged [][]string
		outcome, err := r.StopWithinJudged(testwait.Context(t), key, keeps, judges(false, &judged), recheck(nil))
		if !errors.Is(err, ErrStopNotAdmitted) || outcome != EntryUnanswered || !slices.Equal(stored(t, key), []string{"PRIV"}) {
			t.Fatalf("the judged stop of a refused revision = %s, %v, leaving %v; want ErrStopNotAdmitted and the revision kept", outcome, err, stored(t, key))
		}
		if outcome, err := r.StopWithinJudged(testwait.Context(t), key, keeps, judges(true, &judged), recheck(nil)); err != nil || outcome != EntryKeptForALaterRegistration {
			t.Fatalf("control: the same stop under a judge that admits it = %s, %v; want the conditions' answer, kept for a later registration", outcome, err)
		}
	})

	t.Run("a refused revision written after the read", func(t *testing.T) {
		t.Parallel()
		const key = "ses_judged_turned_private"
		for _, admitsPrivate := range []bool{false, true} {
			register(t, key, "PUB")
			var judged [][]string
			outcome, err := r.StopWithinJudged(testwait.Context(t), key, DeleteConditions{}, judges(admitsPrivate, &judged), recheck(func() {
				register(t, key, "PRIV")
			}))
			left := stored(t, key)
			if !slices.EqualFunc(judged, [][]string{{"PUB"}, {"PRIV"}}, slices.Equal) {
				t.Errorf("admitting PRIV %t, the stop judged %v; want the public revision, then the private one written after it", admitsPrivate, judged)
			}
			switch {
			case !admitsPrivate && (!errors.Is(err, ErrStopNotAdmitted) || !slices.Equal(left, []string{"PRIV"})):
				t.Fatalf("the judged stop of a revision turned private = %s, %v, leaving %v; want ErrStopNotAdmitted and the private revision kept", outcome, err, left)
			case admitsPrivate && (err != nil || outcome != EntryDeleted || left != nil):
				t.Fatalf("control: the same stop under a judge that admits it = %s, %v, leaving %v; want it deleted", outcome, err, left)
			}
		}
		if _, err := kv.Get(key); err == nil {
			t.Errorf("control: %s stands after the admitting stop", key)
		}
	})
}
