package outbox

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
)

type stoppingRoles struct {
	told *toldRoles
	stop context.CancelFunc
}

func (s *stoppingRoles) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	if s.stop != nil {
		s.stop()
	}
	return s.told.Send(ctx, request)
}

func newStoppingRig(t *testing.T) (*servedRig, *stoppingRoles) {
	t.Helper()
	sender := &stoppingRoles{}
	rig := newRigSending(t, func(rig *servedRig) rolesend.Sender {
		sender.told = rig.told
		return sender
	})
	return rig, sender
}

func TestAnEventRemembersThatATryMayHaveArrived(t *testing.T) {
	t.Parallel()
	stored := rolesend.Answer{Outcome: rolesend.Stored}
	unavailable := rolesend.Answer{Outcome: rolesend.Unavailable}
	maybeStored := rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	lost := []string{mayBeThere, "Envoy did not confirm whether a copy arrived", lookFirst}
	for _, row := range []struct {
		name     string
		first    rolesend.Answer
		stops    bool
		last     rolesend.Answer
		attempts int
		says     []string
	}{
		{"kept after a lost answer", maybeStored, false, stored, 1, lost},
		{"refused after a lost answer", maybeStored, false, rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"}, 1, lost},
		{"refused by its session after a lost answer", maybeStored, false, rolesend.Answer{Outcome: rolesend.EndedByEnvoy, Reason: "recipient_refused"}, 1, []string{notDelivered}},
		{"kept after a stop while it was on its way", maybeStored, true, stored, 1, lost},
		{"kept after a stop before it left", unavailable, true, stored, 0, []string{notDelivered, sendAgain}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, sender := newStoppingRig(t)
			event := rig.event(t)
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			rig.told.tell(row.first)
			if row.stops {
				sender.stop = stop
			}
			rig.outbox.scan(ctx, unfenced{})
			sender.stop = nil
			if attempts, _, _ := eventState(t, rig.database, event.ID); attempts != row.attempts || publishedAt(t, rig.database, event.ID) != nil {
				t.Errorf("after its first try the event counts %d failed tries, want %d, and still owed", attempts, row.attempts)
			}
			rig.told.tell(row.last)
			rig.pass(t)
			if row.last == stored {
				expireUpTo(t, rig.roleRig, rig.outbox, unfenced{}, rig.route, event.ID, maxRoleKeeps)
			}
			rig.requireEventTold(t, event, rig.now(), row.says...)
		})
	}

	for _, row := range []struct {
		name  string
		stops bool
		last  rolesend.Answer
	}{
		{"a lost answer of its second keep", false, stored},
		{"a stop while its second keep was on its way", true, stored},
		{"a lost answer of its second keep, then a refusal", false, rolesend.Answer{Outcome: rolesend.Refused, Reason: "key_taken"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, sender := newStoppingRig(t)
			event := rig.event(t)
			rig.told.tell(stored)
			rig.pass(t)
			expired := func(ctx context.Context) {
				expire(t, rig.client, rig.route, newestCopyOf(t, rig.roleRig, rig.route, event.ID))
				rig.outbox.passKeptExpiries(ctx, unfenced{})
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			rig.told.tell(maybeStored)
			if row.stops {
				sender.stop = stop
			}
			expired(ctx)
			sender.stop = nil
			rig.told.tell(row.last)
			rig.exec(t, `update outbox_role_copy_expiries set next_attempt_at = now() where settled_at is null`)
			rig.outbox.passKeptExpiries(t.Context(), unfenced{})
			if row.last == stored {
				for range maxRoleKeeps - 1 {
					expired(t.Context())
				}
			}
			rig.requireEventTold(t, event, rig.now(), lost...)
		})
	}

	t.Run("a stop at the dead-letter threshold is reported", func(t *testing.T) {
		t.Parallel()
		rig, sender := newStoppingRig(t)
		event := rig.event(t)
		rig.exec(t, `update event_delivery_state set attempt_count = $1 where id = $2`, retry.DeadLetterAttempts-1, event.ID)
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		rig.told.tell(maybeStored)
		sender.stop = stop
		rig.outbox.scan(ctx, unfenced{})
		if logged := rig.logs.String(); !strings.Contains(logged, "event reached dead-letter threshold") {
			t.Errorf("the outbox logged nothing of the threshold:\n%s", logged)
		}
	})
}
