package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ciEventsIntake struct {
	pool      *store.Pool
	github    *ciEventsGitHub
	nats      *bus.Client
	waits     *clocktest.Fake
	reconcile *Reconcile
}

func newCIEventsIntake(t *testing.T, configured bool) *ciEventsIntake {
	t.Helper()
	return newCIEventsIntakeDelivering(t, configured, 1)
}

func newCIEventsIntakeDelivering(t *testing.T, configured bool, deliveries uint64, prepare ...func(*Intake)) *ciEventsIntake {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, ciResultsProject, "CI results", deliveryRepo)
	if configured {
		seedDeliverySettings(t, ctx, pool)
	}
	github := newCIEventsGitHub(t)
	github.addRun(ciResultsRunID, "completed", time.Now().Add(-time.Hour))
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	waits := fakeIntakeClock()
	tuning.clock = waits
	tuning.headWriteMaxDeliveries = deliveries
	tuning.headWriteRedeliverAfter = headWriteRedeliverAfterInTests
	in := newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), github.client, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	for _, step := range prepare {
		step(in)
	}
	startIntake(t, in)
	awaitBoundDurable(t, natsClient)
	return &ciEventsIntake{pool: pool, github: github, nats: natsClient, waits: waits, reconcile: NewReconcile(pool, github.client, events.NewBroker(), NewAttributor())}
}

func (rig *ciEventsIntake) publishUntilSettled(t *testing.T) {
	t.Helper()
	publishGitHubEnvelope(t, rig.nats, ciResultsSubject(contracts.CIResultsPath, "completed"),
		ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPath, "completed", "1"))
	last := streamLastSeq(t, rig.nats)
	testwait.Until(t, "the intake to acknowledge the envelope, through every delivery it hands the envelope back for, with the fake clock moved to each wait between page tries", func() (failureText, bool) {
		info, err := rig.nats.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err == nil && info.AckFloor.Stream >= last && info.NumAckPending == 0 {
			return func() string { return "" }, true
		}
		armed, _ := rig.waits.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			var next time.Time
			for _, at := range armed {
				if at.After(now) && at.Sub(now) <= 2*githubPageRetryWait && (next.IsZero() || at.Before(next)) {
					next = at
				}
			}
			return next, !next.IsZero()
		})
		return func() string {
			return fmt.Sprintf("intake has not acknowledged through stream sequence %d: %+v, %v; the fake clock holds %v armed", last, info, err, armed)
		}, false
	})
}

func (rig *ciEventsIntake) publish(t *testing.T) []time.Duration {
	t.Helper()
	publishGitHubEnvelope(t, rig.nats, ciResultsSubject(contracts.CIResultsPath, "completed"),
		ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPath, "completed", "1"))
	return acknowledgePastPageWaits(t, rig.nats, rig.waits)
}

func (rig *ciEventsIntake) owed(t *testing.T) (envelopes int, attempts int64) {
	t.Helper()
	if err := rig.pool.QueryRow(t.Context(), `
		select count(*), coalesce(max(attempts), 0) from delivery_owed_envelopes where kind = 'workflow' and action = 'completed'`).Scan(&envelopes, &attempts); err != nil {
		t.Fatalf("read the owed workflow envelopes: %v", err)
	}
	return envelopes, attempts
}

func (rig *ciEventsIntake) due(t *testing.T) {
	t.Helper()
	if _, err := rig.pool.Exec(t.Context(), `update delivery_owed_envelopes set next_attempt_at = now() where kind = 'workflow'`); err != nil {
		t.Fatalf("make the owed CI-results envelope due: %v", err)
	}
}

func (rig *ciEventsIntake) unread(t *testing.T, when string) {
	t.Helper()
	if stored, found := storedReadOf(t, rig.pool, deliveryRepo); found {
		t.Fatalf("%s the record of run %d's read = %+v, want none", when, ciResultsRunID, stored)
	}
}

func (rig *ciEventsIntake) recorded(t *testing.T, when string) {
	t.Helper()
	if stored, found := storedReadOf(t, rig.pool, deliveryRepo); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 2 {
		t.Fatalf("%s the record of run %d's read = %+v, %v; want recorded with 2 results", when, ciResultsRunID, stored, found)
	}
}

// TestACIResultsEnvelopeWhoseReadFailsIsOwedAndTheReplayRecordsItWithOneRead: a completed
// CI-results envelope reaches the intake, which may deliver it once, while GitHub answers each try
// of the read of its run 502. With delivery configured or not, the intake must retain the envelope in
// delivery_owed_envelopes, as it retains a deploy envelope it could not store, and record no read.
// Once GitHub answers, one delivery reconcile pass must record the run's results with one read of the
// run and end the debt, and the next pass must not read the run again.
func TestACIResultsEnvelopeWhoseReadFailsIsOwedAndTheReplayRecordsItWithOneRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		configured bool
	}{
		{name: "delivery configured", configured: true},
		{name: "delivery not configured"},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newCIEventsIntake(t, row.configured)
			read := runPath(ciResultsRunID)
			rig.github.answer(read, http.StatusBadGateway)
			if waited, want := rig.publish(t), []time.Duration{githubPageRetryWait, 2 * githubPageRetryWait}; !slices.Equal(waited, want) {
				t.Fatalf("the intake waited %v between its reads of run %d, want %v", waited, ciResultsRunID, want)
			}
			if asked := rig.github.count(read); asked != githubPageAttempts {
				t.Fatalf("the intake read run %d %d times, want %d", ciResultsRunID, asked, githubPageAttempts)
			}
			if owed, _ := rig.owed(t); owed != 1 {
				t.Fatalf("the intake retained %d CI-results envelopes in delivery_owed_envelopes after GitHub answered the read of the run 502, want 1", owed)
			}
			rig.unread(t, "after the failed read")

			rig.github.answer(read, 0)
			before := rig.github.count(read)
			rig.reconcile.runOnce(t.Context())
			rig.recorded(t, "after the replay")
			if replayed := rig.github.count(read) - before; replayed != 1 {
				t.Fatalf("the replay read run %d %d times, want once", ciResultsRunID, replayed)
			}
			if owed, _ := rig.owed(t); owed != 0 {
				t.Fatalf("after the replay recorded the run, %d CI-results envelopes are still owed, want none", owed)
			}
			rig.reconcile.runOnce(t.Context())
			if again := rig.github.count(read) - before; again != 1 {
				t.Fatalf("after the pass that recorded run %d, the next pass read it again: %d reads in the two passes, want 1", ciResultsRunID, again)
			}
		})
	}
}

// TestAPendingCIResultsReadIsOwedUntilTheRunCompletesAndA404RunIsNot: a completed CI-results
// envelope reaches the intake, which may deliver it once.
//
// Where GitHub names the run in progress, the read is pending: the intake must retain the envelope
// and record no read; a delivery reconcile pass while the run is still in progress must read it once,
// record nothing and keep it owed, counting the attempt; once the run completes, the next pass that
// finds the envelope due must record the run's results with one read and end the debt.
//
// Where GitHub answers the read of the run 404, the outcome is final: the intake must read it once
// and retain nothing.
func TestAPendingCIResultsReadIsOwedUntilTheRunCompletesAndA404RunIsNot(t *testing.T) {
	t.Parallel()
	t.Run("a pending read is owed until the run completes", func(t *testing.T) {
		rig := newCIEventsIntake(t, true)
		read := runPath(ciResultsRunID)
		rig.github.setStatus(ciResultsRunID, "in_progress")
		rig.publish(t)
		if owed, _ := rig.owed(t); owed != 1 {
			t.Fatalf("the intake retained %d CI-results envelopes in delivery_owed_envelopes after the read of the run was pending, want 1", owed)
		}
		rig.unread(t, "after the pending read")

		before := rig.github.count(read)
		rig.reconcile.runOnce(t.Context())
		if replayed := rig.github.count(read) - before; replayed != 1 {
			t.Fatalf("the replay while run %d is in progress read it %d times, want once", ciResultsRunID, replayed)
		}
		if owed, attempts := rig.owed(t); owed != 1 || attempts != 1 {
			t.Fatalf("after a replay found run %d still in progress, %d CI-results envelopes are owed after %d attempts, want 1 after 1", ciResultsRunID, owed, attempts)
		}
		rig.unread(t, "after the replay of the pending read")

		rig.github.setStatus(ciResultsRunID, "completed")
		rig.due(t)
		rig.reconcile.runOnce(t.Context())
		rig.recorded(t, "after the replay of the completed run")
		if replayed := rig.github.count(read) - before; replayed != 2 {
			t.Fatalf("the two replays read run %d %d times, want twice: once each", ciResultsRunID, replayed)
		}
		if owed, _ := rig.owed(t); owed != 0 {
			t.Fatalf("after the replay recorded the run, %d CI-results envelopes are still owed, want none", owed)
		}
	})
	t.Run("a run GitHub answers 404 is not owed", func(t *testing.T) {
		rig := newCIEventsIntake(t, true)
		read := runPath(ciResultsRunID)
		rig.github.answer(read, http.StatusNotFound)
		rig.publish(t)
		if asked := rig.github.count(read); asked != 1 {
			t.Fatalf("the intake read run %d %d times, want once", ciResultsRunID, asked)
		}
		if owed, _ := rig.owed(t); owed != 0 {
			t.Fatalf("the intake retained %d CI-results envelopes in delivery_owed_envelopes after GitHub answered the read of the run 404, want none", owed)
		}
		rig.unread(t, "after the 404")
	})
}

// TestAFailedCIResultsReadIsOwedAtOnceAndAPendingReadIsHandedBack: a completed CI-results envelope
// reaches the intake, which may deliver an envelope it hands back as often as production allows
// (headWriteMaxDeliveries).
//
// Where GitHub answers each try of the read of the run 502, the read failed: the intake must owe
// the envelope on its first delivery, as it owes a read GitHub refused, and hand it back for no
// further delivery, so GitHub sees the 3 page tries of that one delivery and no more: 3 reads of
// the run in all, and 3 CI-results requests. Each delivery handed back would start the read again
// with 3 tries, about 30 x 3 requests a run in a GitHub outage.
//
// Where GitHub names the run in progress, the read is pending, and the run may complete within the
// hand-backs: the intake keeps handing it back, reading the run once a delivery, until the
// deliveries are spent, and then owes it. This row is the count's control: it shows the count sees
// the reads of a delivery after the first.
func TestAFailedCIResultsReadIsOwedAtOnceAndAPendingReadIsHandedBack(t *testing.T) {
	t.Parallel()
	t.Run("a read GitHub answers 502 is owed on its first delivery", func(t *testing.T) {
		t.Parallel()
		rig := newCIEventsIntakeDelivering(t, true, headWriteMaxDeliveries)
		read := runPath(ciResultsRunID)
		rig.github.answer(read, http.StatusBadGateway)
		rig.publishUntilSettled(t)
		if asked := rig.github.count(read); asked != 3 {
			t.Errorf("the intake read run %d %d times before it settled the envelope, want 3: the 3 page tries of its first delivery, the envelope owed then rather than handed back", ciResultsRunID, asked)
		}
		if asked := rig.github.ciResultsRequests(0); len(asked) != 3 {
			t.Errorf("the intake asked GitHub for CI results %d times (%v), want 3", len(asked), asked)
		}
		if owed, _ := rig.owed(t); owed != 1 {
			t.Errorf("the intake retained %d CI-results envelopes in delivery_owed_envelopes after the failed read, want 1", owed)
		}
		rig.unread(t, "after the failed read")
	})
	t.Run("control: a pending read is handed back", func(t *testing.T) {
		t.Parallel()
		rig := newCIEventsIntakeDelivering(t, true, headWriteMaxDeliveries)
		read := runPath(ciResultsRunID)
		rig.github.setStatus(ciResultsRunID, "in_progress")
		rig.publishUntilSettled(t)
		if asked := rig.github.count(read); asked < 2 {
			t.Errorf("the intake read run %d, in progress, %d times before it settled the envelope, want a read for each delivery it handed the envelope back for: the count cannot see a hand-back", ciResultsRunID, asked)
		}
		if owed, _ := rig.owed(t); owed != 1 {
			t.Errorf("the intake retained %d CI-results envelopes in delivery_owed_envelopes once its deliveries of a pending read were spent, want 1", owed)
		}
		rig.unread(t, "after the pending reads")
	})
}
