package outbox

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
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

func TestAnEventWhoseKeepsAreAllRefusedEndsOnce(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-keeps-refused"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	alice := model.Actor{Kind: "user", ID: "alice"}
	both := rig.routedEvent(t, "T-1", role, alice)
	one := rig.laterEvent(t, "T-1", alice)
	holding(t, rig.deps()).scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's two", role, len(lane))
	}
	owedExpiry(t, rig.database, both.ID, role, 1, 999991, nil)
	owedExpiry(t, rig.database, both.ID, role, 2, 999992, nil)
	owedExpiry(t, rig.database, one.ID, role, 1, 999993, nil)
	owedExpiry(t, rig.database, one.ID, role, 2, lane[1].Sequence, new(time.Hour))

	refusing := failingKeeps{Client: rig.client, role: role, err: bus.ErrRefused}
	holding(t, rig.withIssueMessages(t, rig.publisherOn(refusing))).passKeptExpiries(ctx, unfenced{})

	if comments := undeliveredCount(t, rig.database, both.ID); comments != 1 {
		t.Fatalf("event %d, whose two owed keeps were both refused, has %d undelivered comments, want one", both.ID, comments)
	}
	for _, row := range expiryRows(t, rig.database, both.ID, role) {
		if !row.settled {
			t.Fatalf("event %d's expiry of attempt %d is still owed after the event ended undelivered: %+v", both.ID, row.attempt, row)
		}
	}
	if comments := undeliveredCount(t, rig.database, one.ID); comments != 0 {
		t.Fatalf("event %d, one of whose copies is still owed a keep, has %d undelivered comments, want none", one.ID, comments)
	}
	rows := expiryRows(t, rig.database, one.ID, role)
	if len(rows) != 2 || rows[0].outcome == nil || *rows[0].outcome != expiryCarried || rows[1].settled {
		t.Fatalf("event %d's expiries are %+v, want attempt 1 carried and attempt 2 still owed", one.ID, rows)
	}
	if after := keptLane(t, rig.client, role); len(after) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's two", role, len(after))
	}
}

type refusingCopies struct {
	*bus.Client
	key string
}

func (p refusingCopies) WindowUntil(deadline func() time.Time) bus.Sender {
	return refusingCopiesWindow{Sender: p.Client.WindowUntil(deadline), key: p.key}
}

type refusingCopiesWindow struct {
	bus.Sender
	key string
}

func (w refusingCopiesWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	if strings.Contains(item.DedupeKey, w.key) {
		return answered(bus.ErrRefused)
	}
	return w.Sender.PublishStoredAsync(subject, item, msgID)
}

func (w refusingCopiesWindow) Request(subject string, item contracts.Envelope, opts bus.RequestOptions) <-chan error {
	if strings.Contains(item.DedupeKey, w.key) {
		return answered(bus.ErrRefused)
	}
	return w.Sender.Request(subject, item, opts)
}

func TestARefusedCopyDoesNotEndAnEventItsSiblingDelivers(t *testing.T) {
	for _, held := range []bool{true, false} {
		t.Run(fmt.Sprintf("held %v", held), func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			role := fmt.Sprintf("expiry-sibling-%v", held)
			rig.silent(t, contracts.RoleTopicPrefix+role)
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			holding(t, rig.deps()).scan(ctx, unfenced{})
			lane := keptLane(t, rig.client, role)
			if len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
			}
			const holder = "ses_expiry_sibling_holder"
			recv := rig.receiver(t, holder)
			if held {
				rig.claim(t, role, holder, session.SessionEntry{SelfSubscribed: true})
			}
			const refusedKey = "agent.takeover.00112233445566778899aabbccddeeff"
			owedExpiry(t, rig.database, event.ID, role, 1, 999994, nil)
			owedExpiry(t, rig.database, event.ID, role, 2, lane[0].Sequence, nil)
			if _, err := rig.database.Pool.Exec(ctx, `
				update outbox_role_copy_expiries set dedupe_key = $3 where event_id = $1 and role = $2 and keep_attempt = 1
			`, event.ID, role, refusedKey); err != nil {
				t.Fatalf("give attempt 1's copy a key of its own: %v", err)
			}

			refusing := refusingCopies{Client: rig.client, key: refusedKey}
			holding(t, rig.withIssueMessages(t, rig.publisherOn(refusing))).passKeptExpiries(ctx, unfenced{})

			if comments := undeliveredCount(t, rig.database, event.ID); comments != 0 {
				t.Fatalf("event %d has %d undelivered comments though its sibling copy carried it on, want none", event.ID, comments)
			}
			rows := expiryRows(t, rig.database, event.ID, role)
			want := expiryKept
			if held {
				want = expiryForwarded
			}
			if len(rows) != 2 || rows[0].outcome == nil || *rows[0].outcome != expiryCarried || rows[1].outcome == nil || *rows[1].outcome != want {
				t.Fatalf("event %d's expiries are %+v, want attempt 1 carried and attempt 2 %s", event.ID, rows, want)
			}
			if held {
				if forward := handedNow(t, recv, "the sibling's forward"); forward.EventID != fmt.Sprintf("dispatch-%d", event.ID) {
					t.Fatalf("the holder took event %q, want dispatch-%d", forward.EventID, event.ID)
				}
			} else if after := keptLane(t, rig.client, role); len(after) != 2 {
				t.Fatalf("role %s's kept lane holds %d copies, want the sibling kept again", role, len(after))
			}
		})
	}
}
