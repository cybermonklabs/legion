package outbox

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
)

type feedRowState struct {
	attempts  int
	parked    bool
	published bool
}

func readFeedRowState(t *testing.T, database *store.Store, id int64) feedRowState {
	t.Helper()
	var row feedRowState
	if err := database.Pool.QueryRow(context.Background(), `
		select attempt_count, coalesce(next_attempt_at = 'infinity'::timestamptz, false), published_at is not null
		from events where id = $1`, id).Scan(&row.attempts, &row.parked, &row.published); err != nil {
		t.Fatalf("read feed %d: %v", id, err)
	}
	return row
}

func parkingDeps(rig *roleRig) Deps {
	deps := rig.deps()
	deps.WatchControllerClaims = func(ctx context.Context, wake func(project string)) error {
		return roles.WatchControllerClaims(ctx, rig.client, wake)
	}
	return deps
}

func requireForwardsInOrder(t *testing.T, rig *roleRig, recv *receiver, what string, feeds ...model.Event) {
	t.Helper()
	forwards := recv.receivedNow(t, rig.client)
	if len(forwards) != len(feeds) {
		t.Fatalf("%s: the holder received %d forwards, want %d", what, len(forwards), len(feeds))
	}
	for i, item := range forwards {
		if item.SourceEventID != fmt.Sprint(feeds[i].ID) || item.Topic != feedTopic || item.KeptAt != nil {
			t.Errorf("%s: forward %d is of event %s on %s (kept %v), want feed %d on %s in the order of the writes",
				what, i, item.SourceEventID, item.Topic, item.KeptAt, feeds[i].ID, feedTopic)
		}
	}
}

// TestAFeedWhoseControllerRoleNobodyClaimedIsParkedUntilAClaimReleasesItInOrder: with no claim
// of TT's controller role, the outbox parks TT's feed with no attempt counted and no retry timed,
// and parks a later feed of TT behind it the same way. The outbox then arms no retry timer, and the
// oldest-unsent gauge counts neither feed. A claim's release sends both to the new holder in the
// order of the writes.
func TestAFeedWhoseControllerRoleNobodyClaimedIsParkedUntilAClaimReleasesItInOrder(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	outbox := holding(t, parkingDeps(rig))
	first := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	outbox.scan(t.Context(), unfenced{})
	later := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "bob"})
	outbox.scan(t.Context(), unfenced{})
	outbox.scan(t.Context(), unfenced{})
	for _, feed := range []model.Event{first, later} {
		if row := readFeedRowState(t, rig.database, feed.ID); row.attempts != 0 || !row.parked || row.published {
			t.Errorf("feed %d has %d attempts, parked %t, published %t, want it parked with no attempt", feed.ID, row.attempts, row.parked, row.published)
		}
	}
	if wait, timed := outbox.nextRetry(t.Context(), false); timed {
		t.Errorf("with only parked feeds unpublished the outbox times a retry in %s, want none", wait)
	}
	var oldest *time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), readOldestUnsentSQL).Scan(&oldest); err != nil {
		t.Fatalf("read the oldest unsent: %v", err)
	}
	if oldest != nil {
		t.Errorf("the oldest-unsent gauge counts a parked feed from %s, want it to read 0", oldest)
	}

	recv := rig.receiver(t, feedHolder)
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	if err := makeControllerFeedsDue(t.Context(), outbox.deps, []string{"TT"}); err != nil {
		t.Fatalf("release TT's parked feeds: %v", err)
	}
	outbox.scan(t.Context(), unfenced{})
	outbox.scan(t.Context(), unfenced{})
	requireForwardsInOrder(t, rig, recv, "after the claim's release", first, later)
}

// TestAFeedWhoseControllerRoleHolderIsGoneIsNotParked: a claim that names a session that is gone
// is no vacancy, since that session can come back without a new claim, so the feed backs off with
// its attempt counted and a timed retry, as it did before parking.
func TestAFeedWhoseControllerRoleHolderIsGoneIsNotParked(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	rig.claimRegisteredAt(t, feedRole, "ses_feed_controller_gone", roleresolution.GoneHorizon+time.Minute)
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, parkingDeps(rig))
	outbox.scan(t.Context(), unfenced{})
	if row := readFeedRowState(t, rig.database, event.ID); row.attempts != 1 || row.parked || row.published {
		t.Errorf("the gone holder's feed has %d attempts, parked %t, published %t, want one attempt and a timed retry", row.attempts, row.parked, row.published)
	}
	if _, timed := outbox.nextRetry(t.Context(), false); !timed {
		t.Error("the outbox times no retry of the gone holder's feed")
	}
}

// TestAPublisherWithNoClaimWatchRetriesAFeedWhoseRoleNobodyClaimed: a publisher with no claim
// watch has nothing that releases a parked feed, so a feed whose controller role nobody claimed
// backs off with its attempt counted and a timed retry, as it did before parking.
func TestAPublisherWithNoClaimWatchRetriesAFeedWhoseRoleNobodyClaimed(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	deps := rig.deps()
	deps.WatchControllerClaims = nil
	outbox := holding(t, deps)
	outbox.scan(t.Context(), unfenced{})
	if row := readFeedRowState(t, rig.database, event.ID); row.attempts != 1 || row.parked || row.published {
		t.Errorf("with no claim watch the feed of an unclaimed role has %d attempts, parked %t, published %t, want one attempt and a timed retry",
			row.attempts, row.parked, row.published)
	}
	if _, timed := outbox.nextRetry(t.Context(), false); !timed {
		t.Error("with no claim watch the outbox times no retry of the feed of an unclaimed role")
	}
}

// TestTheOldestUnsentGaugeSkipsAParkedFeedAndCountsAHeldRolesFeed: beside an older parked feed of
// TT, a feed of HELD backed off for its holder's answer stays owed, so the gauge reads the held
// feed's age, and the outbox times a retry for it.
func TestTheOldestUnsentGaugeSkipsAParkedFeedAndCountsAHeldRolesFeed(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('HELD', 'Held', 'alice')`); err != nil {
		t.Fatalf("create project HELD: %v", err)
	}
	parked := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	waiting := appendEvent(t, rig.database, rig.broker, model.Event{
		ProjectKey: new("HELD"), Project: "HELD", Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		Payload: model.ControllerFeedEventPayload{Project: "HELD", Text: "Created HELD-1: Held issue"},
	})
	var held time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `
		with parked as (
			update events set next_attempt_at = 'infinity', created_at = now() - interval '2 hours' where id = $1
		)
		update events set attempt_count = 3, next_attempt_at = now() + interval '1 minute', created_at = now() - interval '1 hour'
		where id = $2
		returning created_at`, parked.ID, waiting.ID).Scan(&held); err != nil {
		t.Fatalf("park TT's feed and back HELD's off for its holder: %v", err)
	}
	var oldest *time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), readOldestUnsentSQL).Scan(&oldest); err != nil {
		t.Fatalf("read the oldest unsent: %v", err)
	}
	if oldest == nil || !oldest.Equal(held) {
		t.Errorf("the oldest-unsent gauge reads from %v, want the held role's feed from %s", oldest, held)
	}
	outbox := holding(t, parkingDeps(rig))
	if wait, timed := outbox.nextRetry(t.Context(), false); !timed || wait <= 0 || wait > time.Minute {
		t.Errorf("the outbox times a retry in %s (%t), want one within the held feed's minute", wait, timed)
	}
}

// TestAPublisherStartedWhileTheRoleIsClaimedReleasesTheParkedFeeds: TT's feeds were parked under
// one publisher; a session claims TT's controller role while no publisher runs. The next
// publisher's claim watch replays the claim it finds, and its release sends the feeds in order.
func TestAPublisherStartedWhileTheRoleIsClaimedReleasesTheParkedFeeds(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	first := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
	later := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "bob"})
	before := holding(t, parkingDeps(rig))
	before.scan(t.Context(), unfenced{})

	recv := rig.receiver(t, feedHolder)
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	after := holding(t, parkingDeps(rig))
	wakes, stop := after.startControllerWakes(t.Context())
	defer stop()
	testwait.Receive(t, "the new publisher's watch to replay TT's claim", wakes.ready)
	if err := makeControllerFeedsDue(t.Context(), after.deps, wakes.take()); err != nil {
		t.Fatalf("release the parked feeds of the claims the watch replayed: %v", err)
	}
	after.scan(t.Context(), unfenced{})
	after.scan(t.Context(), unfenced{})
	requireForwardsInOrder(t, rig, recv, "after the new publisher's release", first, later)
}
