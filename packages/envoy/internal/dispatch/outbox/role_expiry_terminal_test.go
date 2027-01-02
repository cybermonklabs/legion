package outbox

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func owedExpiry(t *testing.T, database *store.Store, eventID int64, role string, attempt int, sequence uint64, next *time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, next_attempt_at)
		values ($1, $2, $3, $4, $5, now() - interval '2 hours', now() - interval '1 hour', now() + $6::interval)
	`, eventID, role, attempt, int64(sequence), fmt.Sprintf("dispatch-%d", eventID), next); err != nil {
		t.Fatalf("write an owed expiry of event %d: %v", eventID, err)
	}
}

func undeliveredCount(t *testing.T, database *store.Store, eventID int64) int {
	t.Helper()
	count := 0
	for _, comment := range undeliveredComments(t, database) {
		var named []int64
		if err := database.Pool.QueryRow(context.Background(), `
			select coalesce(array_agg(id), '{}') from events
			where strpos($1, '/' || (payload ->> 'id') || ' ') > 0
		`, comment.body).Scan(&named); err != nil {
			t.Fatalf("read which event the outbox's comment names: %v", err)
		}
		if len(named) != 1 {
			t.Fatalf("the outbox's comment names the events %v, want one:\n%s", named, comment.body)
		}
		if named[0] == eventID {
			count++
		}
	}
	return count
}

func TestCopiesThatAnOlderBuildLeftEndOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	const role = "expiry-left-copies"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	alice := model.Actor{Kind: "user", ID: "alice"}
	twice := rig.routedEvent(t, "T-1", role, alice)
	waits := rig.laterEvent(t, "T-1", alice)
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	owedExpiry(t, rig.database, twice.ID, role, 1, 999991, nil)
	owedExpiry(t, rig.database, twice.ID, role, 2, 999992, nil)
	owedExpiry(t, rig.database, waits.ID, role, 1, 999993, new(time.Hour))

	outbox.passKeptExpiries(ctx, unfenced{})
	outbox.passKeptExpiries(ctx, unfenced{})

	for _, event := range []model.Event{twice, waits} {
		if comments := undeliveredCount(t, rig.database, event.ID); comments != 1 {
			t.Errorf("event %d has %d undelivered comments, want one", event.ID, comments)
		}
		for _, row := range expiryRows(t, rig.database, event.ID, role) {
			if !row.settled || row.outcome == nil || *row.outcome != expiryUndelivered {
				t.Errorf("event %d's expiry of attempt %d is %+v, want it settled undelivered", event.ID, row.attempt, row)
			}
		}
	}
	for _, comment := range undeliveredRecords(t, rig.database, "T-1") {
		if !strings.Contains(comment.body, keptForItsHour) {
			t.Errorf("the comment does not say %q:\n%s", keptForItsHour, comment.body)
		}
	}
	if after := keptLane(t, rig.client, role); len(after) != len(lane) {
		t.Errorf("role %s's kept lane holds %d copies, want the scan's %d", role, len(after), len(lane))
	}
}

func TestATakeoversCopyUnderAMentionsKeyEndsInOneComment(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-mention-taken-over"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	taken := envelopeOf(t, newestCopyOf(t, rig, role, event.ID))

	const frame = 7
	const key = envoybustest.PublishDedupePrefix + "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4c:role:" + role + ":steer"
	taken.DedupeKey = envoybustest.TakenFrameDedupeKey(key, "dispatch", frame)
	identity := envoybustest.KeptCopyIdentity{Key: key, Role: role, Frame: frame}
	if err := rig.client.PublishStoredAs(ctx, envoybustest.KeptRoleSubject(role), taken, identity.LogicalID()); err != nil {
		t.Fatalf("store the takeover's copy: %v", err)
	}
	expireCopy(t, rig, outbox, unfenced{}, role, event.ID)

	if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 1 {
		t.Fatalf("T-1 holds the undelivered comments %+v after the takeover's copy ended, want one", comments)
	}
}

func TestAFullExpiryPassRunsAgainBeforeTheOutboxWaits(t *testing.T) {
	rig := newRoleRig(t)
	const role = "expiry-full-pass"
	written := routedEvents(t, rig.database, rig.broker, "T-1", role, model.Actor{Kind: "user", ID: "alice"}, batchSize+1)
	for index, event := range written {
		owedExpiry(t, rig.database, event.ID, role, 1, uint64(900_000+index), nil)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update event_delivery_state set published_at = now()`); err != nil {
		t.Fatalf("mark the events published: %v", err)
	}
	outbox := New(rig.deps())
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	hold, _ := outbox.tryHold(ctx)
	if hold == nil {
		t.Fatal("the outbox did not take the publisher hold")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	owed := make(chan int, 1)
	setBeforeServeWait(t, outbox, func() {
		var count int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from outbox_role_copy_expiries where settled_at is null`).Scan(&count); err != nil {
			t.Errorf("count the expiries still owed: %v", err)
		}
		select {
		case owed <- count:
		default:
		}
		stop()
	})

	outbox.serve(ctx, hold, nil)

	if left := <-owed; left != 0 {
		t.Fatalf("the outbox waited with %d of %d due expiries still owed, want a pass that filled its claim to run again at once", left, len(written))
	}
}
