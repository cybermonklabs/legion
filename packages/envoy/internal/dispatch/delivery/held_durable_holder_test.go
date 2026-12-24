package delivery

import (
	"context"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestATokenWriteOfAnEarlierHoldLeavesTheStartALaterHoldOfTheSameDurableRecorded(t *testing.T) {
	t.Parallel()
	for _, built := range []struct {
		name    string
		durable func(t *testing.T, leases DurableLeases, config natsgo.ConsumerConfig) *heldDurable
	}{
		{"an intake's durable", func(t *testing.T, leases DurableLeases, config natsgo.ConsumerConfig) *heldDurable {
			d := newHeldDurable(tuningFor(t), intakeTestClient(t), leases, func(*intakeTuning) natsgo.ConsumerConfig { return config },
				intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})
			return &d
		}},
		{"the Legion state intake's durable", func(t *testing.T, leases DurableLeases, config natsgo.ConsumerConfig) *heldDurable {
			held := NewHeldDurable(intakeTestClient(t), leases, func() natsgo.ConsumerConfig { return config },
				intakeKeyWithoutWindow, func(HeldMessage) {}, nil, nil)
			return &held.heldDurable
		}},
	} {
		for _, seeded := range []bool{false, true} {
			name := built.name + ", a start of the later hold's own"
			if seeded {
				name = built.name + ", the start the row recorded before, recorded again"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				config := deliveryConsumerConfig(tuningFor(t))
				d := built.durable(t, deliveryTestLeases(t, pool), config)
				d.holdClock = fakeIntakeClock()
				holdName := intakeHoldName(d.name)
				pending := intakeHoldToken{subject: config.DeliverSubject, start: 7}
				if seeded {
					if _, err := pool.Exec(ctx, `insert into duty_holds (name, holder, token, expires_at) values ($1, gen_random_uuid(), $2, now())`,
						holdName, pending.String()); err != nil {
						t.Fatalf("record a start in a lapsed row of another holder: %v", err)
					}
				}

				if d.takeHold(ctx); !d.holds() {
					t.Fatal("control: the durable's first take did not take its hold")
				}
				first := d.hold
				t.Cleanup(func() { _ = first.Release(context.Background()) })
				lapseHoldRow(t, pool, d.holder)
				d.hold, d.settled = nil, nil

				if d.takeHold(ctx); !d.holds() {
					t.Fatal("control: the durable's second take did not take the lapsed hold")
				}
				second := d.hold
				t.Cleanup(func() { _ = second.Release(context.Background()) })
				if err := second.SetToken(ctx, d.leases, pending.String(), testwait.PastTheRun); err != nil {
					t.Fatalf("record the second hold's take-over start: %v", err)
				}

				late := first.SetToken(ctx, d.leases, intakeHoldToken{subject: config.DeliverSubject}.String(), testwait.PastTheRun)
				token, _, err := duty.HoldToken(ctx, pool, holdName)
				if err != nil {
					t.Fatalf("read the hold's token: %v", err)
				}
				if got := parseIntakeHoldToken(token); got.start != pending.start {
					t.Fatalf("the first hold's late token write (error %v) left the token %q; want the second hold's %q, start %d",
						late, token, pending.String(), pending.start)
				}
				if !errors.Is(late, duty.ErrHoldLost) {
					t.Fatalf("the first hold's late token write answered %v, want duty.ErrHoldLost", late)
				}
			})
		}
	}
}
