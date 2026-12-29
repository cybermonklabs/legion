package delivery

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/metrics"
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
				if err := second.SetToken(ctx, pending.String()); err != nil {
					t.Fatalf("record the second hold's take-over start: %v", err)
				}

				late := first.SetToken(ctx, intakeHoldToken{subject: config.DeliverSubject}.String())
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

func TestTheHandlingOfAHolderThatLostItsFencedHoldWritesNothingOnceASuccessorBound(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `create table fenced_writes (holder text primary key)`); err != nil {
		t.Fatal(err)
	}
	config := deliveryConsumerConfig(tuningFor(t))
	WithFencedHold()(tuningFor(t))
	bind := func(who string) (*heldDurable, context.Context) {
		t.Helper()
		d := newHeldDurable(tuningFor(t), nil, deliveryTestLeases(t, pool), func(*intakeTuning) natsgo.ConsumerConfig { return config },
			intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})
		d.holdClock = fakeIntakeClock()
		if d.takeHold(ctx); !d.holds() {
			t.Fatalf("control: the %s did not take the durable's hold", who)
		}
		hold := d.hold
		t.Cleanup(func() { _ = hold.Release(context.Background()) })
		handling, abandon, err := d.handlingContext(ctx)
		if err != nil {
			t.Fatalf("the %s's bind: %v", who, err)
		}
		t.Cleanup(abandon)
		return &d, handling
	}
	former, formerHandling := bind("former holder")
	lapseHoldRow(t, pool, former.holder)
	_, successorHandling := bind("successor")

	if _, err := duty.ExecFenced(formerHandling, pool, `insert into fenced_writes (holder) values ('former')`); !errors.Is(err, duty.ErrFenced) {
		t.Fatalf("the former holder's handling wrote with %v, want %v", err, duty.ErrFenced)
	}
	if cause := context.Cause(formerHandling); !errors.Is(cause, duty.ErrFenced) {
		t.Errorf("the former holder's handling goes on after its refused write (cause %v), want it ended by %v", cause, duty.ErrFenced)
	}
	if _, err := duty.ExecFenced(successorHandling, pool, `insert into fenced_writes (holder) values ('successor')`); err != nil {
		t.Fatalf("the successor's handling: %v", err)
	}
	rows, err := pool.Query(ctx, `select holder from fenced_writes order by holder`)
	if err != nil {
		t.Fatal(err)
	}
	written, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || !slices.Equal(written, []string{"successor"}) {
		t.Fatalf("written by %q (%v), want the successor alone", written, err)
	}
}

// The floor-age gauge of a held durable counts the time its ack floor has stood while messages
// waited for their acknowledgement, from the first check that saw them wait. It reads 0 once the
// floor moves, while no message waits, at the first check that sees a message wait after none did,
// at the first check of a new subscription, after the process stops or loses its hold, and in a
// process that holds no subscription.
//
// Fails where a check of the durable sets no gauge, where a message's wait is counted from a check
// that saw no message wait, and where a stop or the loss of the hold leaves the last sample, as it
// does at e2d631e0.
func TestTheAckFloorAgeCountsTheTimeTheFloorStoodWithMessagesPending(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	WithMetrics(registry)(tuningFor(t))
	held := fakeIntakeClock()
	d := &heldDurable{name: "delivery-events-under-test", tuning: tuningFor(t), holdClock: held, subject: "_INBOX.first"}
	at := func(floor uint64, pending int) *natsgo.ConsumerInfo {
		return &natsgo.ConsumerInfo{AckFloor: natsgo.SequenceInfo{Stream: floor}, NumAckPending: pending}
	}
	for _, step := range []struct {
		what    string
		after   time.Duration
		subject string
		info    *natsgo.ConsumerInfo
		want    string
	}{
		{what: "the first check, with a message waiting", info: at(10, 1), want: "0"},
		{what: "a check 90 s on with the floor where it stood", after: 90 * time.Second, info: at(10, 1), want: "90"},
		{what: "a check after the floor moved", after: time.Minute, info: at(11, 1), want: "0"},
		{what: "a check with no message waiting", after: time.Minute, info: at(11, 0), want: "0"},
		{what: "the first check that sees messages wait after a check that saw none", after: time.Minute, info: at(11, 2), want: "0"},
		{what: "a check a minute after that with the floor where it stood", after: time.Minute, info: at(11, 2), want: "60"},
		{what: "the first check of a new subscription", after: time.Minute, subject: "_INBOX.second", info: at(11, 2), want: "0"},
		{what: "a check of the new subscription a minute on", after: time.Minute, info: at(11, 2), want: "60"},
	} {
		held.Advance(step.after)
		if step.subject != "" {
			d.subject = step.subject
		}
		d.observeAckFloor(step.info)
		if got := registryValue(registry, "dispatch_delivery_ack_floor_age_seconds", `name="delivery-events-under-test"`); got != step.want {
			t.Fatalf("after %s the floor age reads %q, want %s:\n%s", step.what, got, step.want, registry.Text("dispatch_delivery_ack_floor_age_seconds"))
		}
	}
	for _, ending := range []struct {
		what string
		end  func()
	}{
		{what: "a stop", end: func() { d.stop(t.Context()) }},
		{what: "the loss of the hold", end: d.letGoOfLostHold},
		{what: "a check with no subscription held", end: func() {
			d.subject = ""
			d.check(t.Context())
		}},
	} {
		d.subject = "_INBOX.before " + ending.what
		d.observeAckFloor(at(11, 2))
		held.Advance(time.Minute)
		d.observeAckFloor(at(11, 2))
		if got := registryValue(registry, "dispatch_delivery_ack_floor_age_seconds", `name="delivery-events-under-test"`); got != "60" {
			t.Fatalf("control: before %s, a minute after the first check of a subscription, the floor age reads %q, want 60", ending.what, got)
		}
		ending.end()
		if got := registryValue(registry, "dispatch_delivery_ack_floor_age_seconds", `name="delivery-events-under-test"`); got != "0" {
			t.Fatalf("after %s the floor age reads %q, want 0", ending.what, got)
		}
	}
}

// A check of a held durable that still delivers to the intake's subscription sets the durable's
// floor-age gauge from the consumer it reads.
//
// Fails where a check reads the durable and sets no gauge.
func TestACheckOfAHeldDurableSetsItsFloorAge(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	WithMetrics(registry)(tuningFor(t))
	client := intakeTestClient(t)
	config := deliveryConsumerConfig(tuningFor(t))
	if _, err := client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	d := newHeldDurable(tuningFor(t), client, nil, deliveryConsumerConfig, nil, nil)
	d.subject = config.DeliverSubject
	d.check(t.Context())
	if d.subject != config.DeliverSubject {
		t.Fatalf("control: the check let go of the subscription the durable delivers to: %q, want %q", d.subject, config.DeliverSubject)
	}
	if got := registryValue(registry, "dispatch_delivery_ack_floor_age_seconds", `name="`+config.Durable+`"`); got != "0" {
		t.Fatalf("after a check of a durable with no message waiting the floor age reads %q, want 0:\n%s", got, registry.Text("dispatch_delivery_ack_floor_age_seconds"))
	}
}
