package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/commitfaulttest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// If this test fails because it is brittle, delete it.
func TestADurableLostOutsideATakeOverIsCreatedAgainAfterTheLastAckFloorRead(t *testing.T) {
	t.Parallel()
	loseDurableOutsideATakeOver(t, false)
}

func TestADurableLostOnceItsHandlingWasFencedIsCreatedAgainAfterTheLastAckFloorRead(t *testing.T) {
	t.Parallel()
	loseDurableOutsideATakeOver(t, true)
}

func loseDurableOutsideATakeOver(t *testing.T, fenced bool) {
	t.Helper()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 61)
	natsClient := intakeTestClient(t)
	leases := dayLongHoldRows{deliveryTestLeases(t, pool)}
	checks := make(chan struct{}, 1)
	checked := func() {
		select {
		case checks <- struct{}{}:
		default:
		}
	}
	tuningFor(t).checked.Store(&checked)
	holdClock := fakeIntakeClock()
	start := holdClock.Now()
	intake := newIntake(tuningFor(t), natsClient, pool, leases, newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.holdClock = holdClock
	startIntake(t, intake)
	bound := awaitPushBound(t, natsClient, "", "the intake never bound its durable")
	check := func(n int, what string) {
		t.Helper()
		holdClock.AwaitArmedAt(t, fmt.Sprintf("the intake's check %d of its durable", n), start.Add(time.Duration(n)*intakeHoldRenew))
		holdClock.Set(start.Add(time.Duration(n) * intakeHoldRenew))
		testwait.Receive(t, what, checks)
	}

	const firstBefore, secondBefore, firstAfter, secondAfter = 6101, 6102, 6103, 6104
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", firstBefore, openedForKey(firstBefore, key, "6101610161016101610161016101610161016101"))
	lastAcked := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", secondBefore, openedForKey(secondBefore, key, "6102610261026102610261026102610261026102"))
	awaitAcknowledged(t, natsClient)
	check(1, "the intake's check that reads the ack floor at the second pull request")

	taken, release := make(chan struct{}), make(chan struct{})
	ran := make(chan bool, 1)
	go func() {
		ran <- duty.Exclusive(ctx, nil, leases, consumerLease(consumernames.DispatchDeliveryDurable), time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	releaseLease := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseLease)
	testwait.Receive(t, fmt.Sprintf("the test to take the %s lease", consumerLease(consumernames.DispatchDeliveryDurable)), taken)

	if fenced {
		if _, err := duty.AdvanceGeneration(ctx, pool, intakeHoldName(consumernames.DispatchDeliveryDurable)); err != nil {
			t.Fatal(err)
		}
		intake.mu.Lock()
		handling := intake.delivering.handling
		intake.mu.Unlock()
		if _, err := duty.ExecFenced(handling, pool, `select 1`); !errors.Is(err, duty.ErrFenced) || !intake.fenced() {
			t.Fatalf("control: a write of the handling after its generation moved answered %v, want its refusal to end the handling", err)
		}
	}
	if err := natsClient.JS().DeleteConsumer(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err != nil {
		t.Fatalf("delete the delivery durable: %v", err)
	}
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", firstAfter, openedForKey(firstAfter, key, "6103610361036103610361036103610361036103"))
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", secondAfter, openedForKey(secondAfter, key, "6104610461046104610461046104610461046104"))

	lost := func() bool {
		for _, record := range logs() {
			if record["level"] == "ERROR" && record["msg"] == durableLost && record["name"] == consumernames.DispatchDeliveryDurable {
				return true
			}
		}
		return false
	}
	check(2, "the intake's check that finds its durable gone")
	if !lost() {
		t.Fatalf("the intake's check of its deleted durable did not say at ERROR that it was lost: %v", logs())
	}
	holdName := intakeHoldName(consumernames.DispatchDeliveryDurable)
	var token string
	waitFor(t, func() bool {
		read, _, err := duty.HoldToken(ctx, leases, holdName)
		token = read
		return err == nil && parseIntakeHoldToken(read).start == lastAcked+1
	}, func() string {
		return fmt.Sprintf("the hold's token after the loss is %q, want it to record the start %d, the sequence after the last ack floor the intake read", token, lastAcked+1)
	})

	releaseLease()
	if held := testwait.Receive(t, "the test's duty.Exclusive to return once the lease was released", ran); !held {
		t.Fatalf("the test never held the %s lease, so the durable could be created again before the publishes", consumerLease(consumernames.DispatchDeliveryDurable))
	}
	moveTicks(t, holdClock, durableBindInterval, func() bool {
		info, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.PushBound && info.Config.DeliverSubject != bound.Config.DeliverSubject
	}, func() string {
		return fmt.Sprintf("the intake never created its lost durable again; its hold clock stands %s past its start: %s",
			holdClock.Now().Sub(start), consumerState(natsClient))
	})
	created := awaitPushBound(t, natsClient, bound.Config.DeliverSubject, "the intake never created its lost durable again")
	for _, number := range []int{firstAfter, secondAfter} {
		waitFor(t, func() bool { return headRows(t, ctx, pool, number) == 1 }, func() string {
			return fmt.Sprintf("%s#%d, published after the durable was lost, has %d head rows after the durable was created again at %d, want 1\n%s",
				deliveryRepo, number, headRows(t, ctx, pool, number), created.Config.OptStartSeq, intakeStateReport(t, natsClient))
		})
	}
	if created.Config.OptStartSeq != lastAcked+1 {
		t.Fatalf("the lost durable was created again at %d, want %d, the sequence after the last ack floor the intake read", created.Config.OptStartSeq, lastAcked+1)
	}
}

func TestAStartWhoseRecordGotNoAnswerOutlivesALateDeleteOfTheDurable(t *testing.T) {
	t.Parallel()
	const (
		boundUnrecorded = "dispatch delivery: record the intake's deliver subject"
		startUnrecorded = "dispatch delivery: record the take-over's start before deleting NATS consumer"
	)
	for _, row := range []struct {
		name         string
		found, stops bool
		failed       string
	}{
		{name: "recorded for a durable it created, by an intake that stops", stops: true, failed: boundUnrecorded},
		{name: "recorded for a durable it created, by an intake that tries again", failed: boundUnrecorded},
		{name: "recorded for a durable it found, by an intake that stops", found: true, stops: true, failed: startUnrecorded},
		{name: "recorded for a durable it found, by an intake that tries again", found: true, failed: startUnrecorded},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := captureIntakeLogs(t)
			pool, ctx := deliveryTestPool(t)
			key := seedHeadIssue(t, ctx, pool, 63)
			natsClient := intakeTestClient(t)
			publish := func(number int) uint64 {
				t.Helper()
				return publishPullRequestEnvelope(t, natsClient, "acme", "widgets", number, openedForKey(number, key, fmt.Sprintf("%040d", number)))
			}
			const earlier, after, later = 6300, 6301, 6302
			want := publish(earlier) + 1
			if row.found {
				config := startingAt(deliveryConsumerConfig(tuningFor(t)), want)
				if _, err := natsClient.JS().AddConsumer(testnatsstream.NotificationsStream, &config); err != nil {
					t.Fatalf("create the durable the intake finds: %v", err)
				}
			}

			fault := commitfaulttest.New()
			var committed atomic.Bool
			fault.AfterCommit = func() { committed.Store(true) }
			faulty := storetest.Reopened(t, &store.Store{Pool: pool}, func(config *pgxpool.Config) {
				config.ConnConfig.DialFunc = fault.Wrap(config.ConnConfig.DialFunc)
			}).Pool
			intakeOn := func(leases DurableLeases, holdClock *clocktest.Fake) *Intake {
				intake := newIntake(tuningFor(t), natsClient, pool, dayLongHoldRows{leases}, newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
				intake.holdClock = holdClock
				return intake
			}
			holdClock := fakeIntakeClock()
			start := holdClock.Now()
			holder := intakeOn(deliveryTestLeases(t, faulty), holdClock)
			holder.bindEvery = takeOverFinishWithin + time.Second
			retrying := func(d *heldDurable, _ time.Duration) {
				if d == &holder.heldDurable {
					holdClock.Advance(takeOverFinishWithin)
				}
			}
			tuningFor(t).retrying.Store(&retrying)
			tried := firstTryEnded(holder)
			fault.Arm(commitfaulttest.LostAnswer, "update duty_holds set token = ")
			stop := runIntake(t, holder)
			testwait.Receive(t, "the intake's first try to end", tried)
			holdName := intakeHoldName(consumernames.DispatchDeliveryDurable)
			token, _, err := duty.HoldToken(ctx, pool, holdName)
			if err != nil || !committed.Load() || parseIntakeHoldToken(token).start != want {
				t.Fatalf("control: the hold's token is %q (%v), with the answer to its write lost after the commit = %t; want the start %d committed and its answer lost",
					token, err, committed.Load(), want)
			}
			if !slices.ContainsFunc(logs(), func(record map[string]any) bool {
				return record["level"] == "ERROR" && record["msg"] == row.failed && record["name"] == consumernames.DispatchDeliveryDurable
			}) {
				t.Fatalf("control: the intake did not say at ERROR %q, so the write whose answer was lost did not end its try: %v", row.failed, logs())
			}

			if row.stops {
				stop()
				token, left, err := duty.HoldToken(ctx, pool, holdName)
				if err != nil || left > 0 || parseIntakeHoldToken(token).start != want {
					t.Errorf("the stopped intake left token %q with %s on its hold (%v), want the start %d on a free hold", token, left, err, want)
				}
			}
			if err := natsClient.JS().DeleteConsumer(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err != nil {
				t.Fatalf("delete the delivery durable: %v", err)
			}
			publish(after)
			if row.stops {
				runIntake(t, intakeOn(deliveryTestLeases(t, pool), fakeIntakeClock()))
			} else {
				holdClock.Set(start.Add(holder.bindEvery))
			}
			created := awaitPushBound(t, natsClient, "", "no intake created the deleted durable again")
			publish(later)
			waitFor(t, func() bool { return headRows(t, ctx, pool, later) == 1 }, func() string {
				return fmt.Sprintf("%s#%d, published after the durable was created again, has no head row\n%s", deliveryRepo, later, intakeStateReport(t, natsClient))
			})
			awaitAcknowledged(t, natsClient)
			if got := headRows(t, ctx, pool, after); got != 1 {
				t.Errorf("%s#%d, published while no durable stood, has %d head rows once the intake caught up, want 1", deliveryRepo, after, got)
			}
			if created.Config.OptStartSeq != want {
				t.Errorf("the durable was created again at %d, want the recorded start %d", created.Config.OptStartSeq, want)
			}
		})
	}
}

func TestAFoundDurablesPriorFloorOwesACompleteReadBeforeItsTokenWrite(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		keep, fails bool
	}{
		{name: "recreated after an unsent token write", fails: true},
		{name: "kept after an unsent token write", keep: true, fails: true},
		{name: "recreated after a confirmed token write"},
		{name: "kept after a confirmed token write", keep: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := captureIntakeLogs(t)
			ackWaitPastTheRun(t)
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			pool, ctx := r.pool, t.Context()
			seedLinkIssues(t, ctx, pool, 1)
			observer := intakeTestClient(t)
			r.WithEventFeed(NewWindowEventFeed(observer))
			for range 9 {
				if _, err := observer.JS().Publish(envoybustest.DispatchTopicPrefix+"prior-floor", []byte(`{}`)); err != nil {
					t.Fatalf("publish before the intake's first start: %v", err)
				}
			}
			first := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), r.github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
			first.windowRepos, first.holdClock = []string{"acme/widgets"}, fakeIntakeClock()
			tried := firstTryEnded(first)
			stop := runIntake(t, first)
			testwait.Receive(t, "the first intake's take-over to finish", tried)
			before := awaitPushBound(t, observer, "", "the first intake never bound its durable")
			if before.Config.OptStartSeq != 10 {
				t.Fatalf("control: the first intake starts at %d, want 10", before.Config.OptStartSeq)
			}
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the quiet repository's cold start: %v", err)
			}
			lists := windowGitHubReadsOf(fake).lists
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the quiet repository's next repair: %v", err)
			}
			if got := windowGitHubReadsOf(fake).lists; lists == 0 || got != lists {
				t.Fatalf("control: the cold start read %d lists and the next repair read %d more, want a complete read and then none", lists, got-lists)
			}
			stop()
			holdName := intakeHoldName(consumernames.DispatchDeliveryDurable)
			token, left, err := duty.HoldToken(ctx, pool, holdName)
			if err != nil || left > 0 || parseIntakeHoldToken(token).start != 10 {
				t.Fatalf("control: the first intake left token %q with %s on its hold (%v), want saved start 10 on a free hold", token, left, err)
			}
			if position, gaps := windowPositionOf(t, ctx, pool, "acme/widgets"), windowGapsRecorded(t, ctx, pool); position != 0 || gaps != 0 {
				t.Fatalf("control: the quiet repository has position %d and %d gaps, want neither", position, gaps)
			}
			fake.mu.Lock()
			fake.pulls = append(fake.pulls, windowTestPull(8, "main"))
			fake.rest[8] = windowRESTPullAt(8, "LINK-1: the work", "main", "head-8")
			fake.mu.Unlock()

			var delivered *natsgo.Subscription
			if row.keep {
				delivered, err = observer.Connection().SubscribeSync(before.Config.DeliverSubject)
				if err != nil {
					t.Fatalf("subscribe the found durable's former subject: %v", err)
				}
			}
			lost := publishWindowBody(t, observer, "pr.8", "pull_request", windowPullRequestBody("opened", 8, "head-8", "2026-09-03T12:02:00Z", 1, 3, 0))
			if lost != 10 {
				t.Fatalf("control: #8's only event has sequence %d, want 10", lost)
			}
			if row.keep {
				for range 6 {
					publishPullRequestEnvelope(t, observer, "acme", "other", 1, map[string]string{"repo": "acme/other"})
				}
				for sequence := 10; sequence <= 16; sequence++ {
					msg, err := delivered.NextMsgWithContext(testwait.Context(t))
					if err != nil {
						t.Fatalf("receive the stand-in's delivery at %d: %v", sequence, err)
					}
					if sequence != 11 {
						if err := msg.AckSync(); err != nil {
							t.Fatalf("acknowledge the stand-in's delivery at %d: %v", sequence, err)
						}
					}
				}
				if err := delivered.Unsubscribe(); err != nil {
					t.Fatalf("unbind the stand-in: %v", err)
				}
				if err := observer.JS().PurgeStream(testnatsstream.NotificationsStream, &natsgo.StreamPurgeRequest{Sequence: 11}); err != nil {
					t.Fatalf("purge through #8's event: %v", err)
				}
			} else if err := observer.JS().PurgeStream(testnatsstream.NotificationsStream); err != nil {
				t.Fatalf("purge #8's event while the durable is unbound: %v", err)
			}
			var found *natsgo.ConsumerInfo
			waitFor(t, func() bool {
				found, err = observer.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
				return err == nil && !found.PushBound && found.AckFloor.Stream == 10 &&
					(row.keep && found.Delivered.Stream == 16 && found.NumAckPending == 1 ||
						!row.keep && found.Delivered.Stream == 10 && found.NumAckPending == 0)
			}, func() string {
				return "control: the found durable never reached the purged floor: " + consumerState(observer)
			})
			stream, err := observer.JS().StreamInfo(testnatsstream.NotificationsStream)
			if err != nil || stream.State.FirstSeq != 11 {
				t.Fatalf("control: the stream after the purge reads %+v (%v), want first sequence 11", stream, err)
			}

			fault := commitfaulttest.New()
			faulty := storetest.Reopened(t, &store.Store{Pool: pool}, fault.Configure).Pool
			holder := newIntake(tuningFor(t), intakeTestClient(t), pool, dayLongHoldRows{deliveryTestLeases(t, faulty)}, r.github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
			holder.windowRepos = []string{"acme/widgets"}
			holdClock := fakeIntakeClock()
			holder.holdClock = holdClock
			t.Cleanup(func() { holder.stop(context.Background()) })
			if holder.takeHold(ctx); !holder.holds() || holder.recorded.start != 10 {
				t.Fatalf("control: the next holder did not take saved start 10: %+v", holder.recorded)
			}
			if row.fails {
				retrying := func(d *heldDurable, _ time.Duration) {
					if d == &holder.heldDurable {
						holdClock.Advance(takeOverFinishWithin)
					}
				}
				tuningFor(t).retrying.Store(&retrying)
				fault.Arm(commitfaulttest.Unsent, "update duty_holds set token = ")
			}
			holder.takeOver(ctx)
			token, _, err = duty.HoldToken(ctx, pool, holdName)
			wantStored := uint64(11)
			if row.fails {
				wantStored = 10
				failed := "dispatch delivery: record the take-over's start before deleting NATS consumer"
				if row.keep {
					failed = "dispatch delivery: record the intake's deliver subject"
				}
				if !slices.ContainsFunc(logs(), func(record map[string]any) bool {
					return record["level"] == "ERROR" && record["msg"] == failed
				}) || holder.subject != "" {
					t.Fatalf("control: the unsent token write did not end the take-over: subject=%q logs=%v", holder.subject, logs())
				}
			} else if holder.subject == "" {
				t.Fatalf("the confirmed token write left the intake unbound: %v", logs())
			}
			if err != nil || parseIntakeHoldToken(token).start != wantStored || holder.recorded.start != 11 {
				t.Fatalf("control: the token write left database token %q (%v) and local start %d, want database start %d and attempted local start 11", token, err, holder.recorded.start, wantStored)
			}
			current, err := observer.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
			if err != nil || current.Created.Equal(found.Created) != (row.keep || row.fails) {
				t.Fatalf("control: the take-over left consumer %+v (%v), want kept=%t or an unchanged consumer after an unsent write", current, err, row.keep)
			}
			if gaps := windowGapsRecorded(t, ctx, pool); gaps == 0 {
				t.Error("the found durable's saved start 10 fell below first sequence 11, but its take-over recorded no gap before replacing that start")
			}
			if err := observer.JS().DeleteConsumer(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err != nil {
				t.Fatalf("delete the durable before the same holder tries again: %v", err)
			}
			if !row.fails {
				holder.check(ctx)
			}
			holder.takeOver(ctx)
			created := awaitPushBound(t, observer, "", "the same holder never created its deleted durable again")
			if created.Config.OptStartSeq != 11 {
				t.Fatalf("the retry starts at %d, want the attempted start 11", created.Config.OptStartSeq)
			}
			if row.keep {
				awaitAcknowledged(t, observer)
			}
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the repair after the found durable and #8's only event were lost: %v", err)
			}
			snapshot, err := windowAttributor().LoadWindowSnapshot(ctx, pool, "acme/widgets", windowSnapshotNow(t, ctx, pool))
			if err != nil {
				t.Fatalf("load the repaired merge window: %v", err)
			}
			if !slices.ContainsFunc(snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 8 }) {
				t.Errorf("the merge window lacks #8 after its only event was purged and the same holder retried: gaps=%d pulls=%+v", windowGapsRecorded(t, ctx, pool), snapshot.PullRequests)
			}
			if got := windowGitHubReadsOf(fake).lists; got <= lists {
				t.Errorf("the gap owed a complete GitHub read, but list reads stayed at %d", got)
			}
			holder.check(ctx)
			token, _, err = duty.HoldToken(ctx, pool, holdName)
			if err != nil || parseIntakeHoldToken(token).start < 11 {
				t.Fatalf("the confirmed floor did not reach the stream's first sequence: token=%q error=%v", token, err)
			}
			holder.StopDelivering(ctx)
			holder.subject = ""
			waitFor(t, func() bool {
				info, err := observer.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
				return err == nil && !info.PushBound
			}, func() string { return "the confirmed holder never unbound: " + consumerState(observer) })
			gaps := windowGapsRecorded(t, ctx, pool)
			holder.takeOver(ctx)
			if holder.subject == "" {
				t.Fatalf("the takeover after the confirmed floor bound nothing: %v", logs())
			}
			if got := windowGapsRecorded(t, ctx, pool); got != gaps {
				t.Errorf("the later takeover recorded %d new gaps after the confirmed floor reached first", got-gaps)
			}
		})
	}
}

func TestADurableDeletedAfterItsHolderEndedIsCreatedAgainAtTheRecordedFloor(t *testing.T) {
	t.Parallel()
	durableDeletedAfterItsHolderEnded(t, false)
}

func TestAStreamInfoReadTrailingTheRecordedFloorReplaysFromTheFirstRetainedMessage(t *testing.T) {
	t.Parallel()
	durableDeletedAfterItsHolderEnded(t, true)
}

func durableDeletedAfterItsHolderEnded(t *testing.T, trailing bool) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 62)
	natsClient := intakeTestClient(t, envoybustest.WithStreamSubjectsRefresh(time.Hour))
	leases := dayLongHoldRows{deliveryTestLeases(t, pool)}
	run := func(holdClock *clocktest.Fake, client *envoybustest.Client) (stop func()) {
		intake := newIntake(tuningFor(t), client, pool, leases, newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
		intake.holdClock = holdClock
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); intake.Run(runCtx) }()
		stop = sync.OnceFunc(func() {
			cancel()
			testwait.Receive(t, "the intake's Run to return once its context ended", done)
		})
		t.Cleanup(stop)
		return stop
	}
	recorded := func(want uint64, when string) {
		t.Helper()
		var token string
		waitFor(t, func() bool {
			read, _, err := duty.HoldToken(ctx, leases, intakeHoldName(consumernames.DispatchDeliveryDurable))
			token = read
			return err == nil && parseIntakeHoldToken(read).start == want
		}, func() string {
			return fmt.Sprintf("the hold's token %s is %q, want it to record the start %d", when, token, want)
		})
	}

	const purged, skipped, before, after, later = 6199, 6200, 6201, 6202, 6203
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", purged, openedForKey(purged, key, "6199619961996199619961996199619961996199"))
	first := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", skipped, openedForKey(skipped, key, "6200620062006200620062006200620062006200"))
	if err := natsClient.JS().PurgeStream(testnatsstream.NotificationsStream, &natsgo.StreamPurgeRequest{Sequence: first}); err != nil {
		t.Fatalf("purge the stream's first message: %v", err)
	}
	stale, err := natsClient.JS().StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("read the stream before the first intake starts: %v", err)
	}
	if stale.State.FirstSeq != first || stale.State.LastSeq != first {
		t.Fatalf("control: the stream holds %d to %d, want only sequence %d", stale.State.FirstSeq, stale.State.LastSeq, first)
	}

	holdClock := fakeIntakeClock()
	start := holdClock.Now()
	stop := run(holdClock, natsClient)
	bound := awaitPushBound(t, natsClient, "", "the first intake never bound its durable")
	recorded(first+1, "once the durable is bound")
	acked := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", before, openedForKey(before, key, "6201620162016201620162016201620162016201"))
	awaitAcknowledged(t, natsClient)
	holdClock.AwaitArmedAt(t, "the intake's check of its durable", start.Add(intakeHoldRenew))
	holdClock.Set(start.Add(intakeHoldRenew))
	recorded(acked+1, "after a check of the durable")
	stop()
	token, left, err := duty.HoldToken(ctx, leases, intakeHoldName(consumernames.DispatchDeliveryDurable))
	if err != nil || left > 0 || parseIntakeHoldToken(token).start != acked+1 {
		t.Fatalf("the stopped intake left token %q with %v on its hold (%v), want start %d on a free hold", token, left, err, acked+1)
	}

	if err := natsClient.JS().DeleteConsumer(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err != nil {
		t.Fatalf("delete the delivery durable: %v", err)
	}
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", after, openedForKey(after, key, "6202620262026202620262026202620262026202"))
	wantStart, wantSkipped := acked+1, 0
	if trailing {
		if acked+1 <= stale.State.LastSeq+1 {
			t.Fatalf("control: recorded start %d is not beyond the trailing read's next sequence %d", acked+1, stale.State.LastSeq+1)
		}
		live, err := natsClient.JS().StreamInfo(testnatsstream.NotificationsStream)
		if err != nil || live.State.FirstSeq != first || live.State.LastSeq < acked+1 || !live.Created.Equal(stale.Created) {
			t.Fatalf("control: the current stream reads %+v (%v), want the same stream retaining %d through at least recorded start %d", live, err, first, acked+1)
		}
		replies := testnats.StartReplyHold(t, testnats.URL(t))
		client := reconnectTestClient(t, replies.URL(), envoybustest.WithStreamSubjectsRefresh(time.Hour))
		watcher := testnats.Connect(t, testnats.URL(t))
		defer watcher.Close()
		requests, err := watcher.SubscribeSync("$JS.API.STREAM.INFO." + testnatsstream.NotificationsStream)
		if err != nil {
			t.Fatalf("watch the take-over's stream info request: %v", err)
		}
		if err := watcher.FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush the stream info watcher: %v", err)
		}
		reads := streamStateReads(t, client.Connection())
		held := replies.Hold("$JS.API.STREAM.INFO." + testnatsstream.NotificationsStream)
		run(fakeIntakeClock(), client)
		testwait.Receive(t, "the take-over's current stream info reply to be withheld", held.Withheld())
		request, err := requests.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the take-over's stream info request: %v", err)
		}
		answer, err := json.Marshal(struct {
			*natsgo.StreamInfo
			Type string `json:"type"`
		}{stale, "io.nats.jetstream.api.v1.stream_info_response"})
		if err != nil {
			t.Fatalf("encode the trailing stream info reply: %v", err)
		}
		replies.Release()
		if err := request.Respond(answer); err != nil {
			t.Fatalf("answer the take-over with stream info trailing the recorded start: %v", err)
		}
		created := awaitPushBound(t, natsClient, bound.Config.DeliverSubject, "the second intake never created the durable again")
		if created.Config.OptStartSeq != first {
			t.Fatalf("the trailing stream info read created the durable at %d, want its first retained sequence %d, not its next sequence %d or the recorded start %d",
				created.Config.OptStartSeq, first, stale.State.LastSeq+1, acked+1)
		}
		if got := reads(); got != 1 {
			t.Fatalf("the take-over read stream info %d times, want one trailing read", got)
		}
		wantStart, wantSkipped = first, 1
	} else {
		run(fakeIntakeClock(), natsClient)
	}
	created := awaitPushBound(t, natsClient, bound.Config.DeliverSubject, "the second intake never created the durable again")
	if created.Config.OptStartSeq != wantStart {
		t.Fatalf("the durable was created again at %d, want %d", created.Config.OptStartSeq, wantStart)
	}
	recorded(wantStart, "once the replacement durable is bound")
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", later, openedForKey(later, key, "6203620362036203620362036203620362036203"))
	waitFor(t, func() bool { return headRows(t, ctx, pool, later) == 1 }, func() string {
		return fmt.Sprintf("%s#%d, published after the replacement bound, has no head row\n%s", deliveryRepo, later, intakeStateReport(t, natsClient))
	})
	waitFor(t, func() bool { return headRows(t, ctx, pool, after) == 1 }, func() string {
		return fmt.Sprintf("%s#%d, published while no durable stood, has no head row\n%s", deliveryRepo, after, intakeStateReport(t, natsClient))
	})
	awaitAcknowledged(t, natsClient)
	for _, row := range []struct {
		number, want int
	}{{purged, 0}, {skipped, wantSkipped}, {before, 1}, {after, 1}, {later, 1}} {
		if got := headRows(t, ctx, pool, row.number); got != row.want {
			t.Errorf("%s#%d has %d head rows after the replacement intake caught up, want %d", deliveryRepo, row.number, got, row.want)
		}
	}
	info, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	wantDeliveries := uint64(2 + 2*wantSkipped)
	if err != nil || info.Delivered.Consumer != wantDeliveries {
		t.Fatalf("the replacement durable reports %+v (%v), want %d deliveries", info, err, wantDeliveries)
	}
}

// streamStateReads counts the connection's STREAM.INFO requests. Its marker reaches the
// watcher after the requests sent on that connection.
func streamStateReads(t *testing.T, conn *natsgo.Conn) func() int {
	t.Helper()
	watcher := testnats.Connect(t, testnats.URL(t))
	reads, err := watcher.SubscribeSync("$JS.API.STREAM.INFO." + testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatalf("watch the reads of the stream's state: %v", err)
	}
	marker := natsgo.NewInbox()
	markers, err := watcher.SubscribeSync(marker)
	if err != nil {
		t.Fatalf("subscribe the count's marker: %v", err)
	}
	if err := watcher.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the watcher's subscriptions: %v", err)
	}
	return func() int {
		t.Helper()
		if err := conn.Publish(marker, nil); err != nil {
			t.Fatalf("send the count's marker on the take-over's connection: %v", err)
		}
		if _, err := markers.NextMsgWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("the count's marker at the watcher: %v", err)
		}
		counted, _, err := reads.Pending()
		if err != nil {
			t.Fatalf("count the reads of the stream's state: %v", err)
		}
		return counted
	}
}
