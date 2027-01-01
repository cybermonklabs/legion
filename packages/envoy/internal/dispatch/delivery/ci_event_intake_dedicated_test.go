package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestDedicatedCIIntakeWaitsForProvisionedCopyConsumerWithoutBlockingRepairsOrReceipts(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	permissions := natsgrant.Dispatch("ci-intake", natslayout.StoreAccountWords())
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: permissions.Publish, Deny: permissions.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: permissions.Subscribe, Deny: permissions.SubscribeDeny},
	}})
	r := newCIRigOn(t, server.AdminURL, cievents.Default(), ciRigOptions{noDurable: true})
	makeDedicatedTestStream(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, cievidence.ReceiptsSubjects)

	ctx, cancel := context.WithCancel(t.Context())
	stop, err := startDedicatedCIIntake(ctx, shortCIIntakeWaits, func(name string) (*envoybustest.Client, error) {
		return envoybustest.Connect([]string{server.URL()}, envoybustest.WithName(name), envoybustest.WithEnvironment(testnats.SeedOnly(seed)))
	}, r.pool, storetest.RawLeases(t, r.pool), r.metrics, CIWindow{})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); stop() })

	await := func(stream, durable, key string, seq uint64) {
		t.Helper()
		testwait.Until(t, "the checkpoint and acknowledgment for "+durable, func() (string, bool) {
			position, posErr := readCIPosition(ctx, r.pool, key, false)
			info, infoErr := r.js.ConsumerInfo(stream, durable)
			streamInfo, streamErr := r.js.StreamInfo(stream)
			return fmt.Sprintf("position=%+v (%v), consumer=%+v (%v), stream error=%v", position, posErr, info, infoErr, streamErr),
				posErr == nil && infoErr == nil && streamErr == nil &&
					position.epoch == streamInfo.Created.UnixMicro() && position.lastAppliedSeq == seq && info.AckFloor.Stream >= seq
		})
	}
	await(testnatsstream.NotificationsStream, cievidence.NotificationsDurable, cievidence.NotificationsDurable, 0)
	// The repair durable must not consume a GitHub notification copy reference.
	r.standIn()
	reference := ciEnvelope(contracts.GithubCheckRun, "outside-repair-lane", `{}`)
	reference.Topic = contracts.GithubCICopySubject("octo-org", "octo-repo", contracts.GithubCheckRun, "completed")
	outside := r.publish(reference)
	repair := r.publish(ciEnvelope(contracts.GithubCIRepair, "repair-lane", `{}`))
	await(testnatsstream.NotificationsStream, cievidence.NotificationsDurable, cievidence.NotificationsDurable, repair)
	var outsideParked bool
	if err := r.pool.QueryRow(ctx, `select exists (select from ci_event_parked where stream_seq=$1 and subject=$2)`, int64(outside), reference.Topic).Scan(&outsideParked); err != nil || outsideParked {
		t.Fatalf("notification copy parked=%t, err=%v, want false", outsideParked, err)
	}
	receipt := ciEnvelope(contracts.GitHubCIReceiptKind, "receipt-lane", `{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","kind":"check_run","object_id":3421,"raw_stream":"ENVOY_CI_COPIES","raw_epoch":123456,"raw_sequence":42}`)
	receipt.Source = "envoy"
	receipt.DedupeKey = contracts.GitHubCIReceiptDedupeKey(receipt.SourceEventID)
	receipt.Topic = cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.check_run.completed"
	r.publish(receipt)
	receipt.SourceEventID = "refused-receipt" // Wrong dedupe key, so it does not create a second debt.
	await(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, cievidence.ReceiptsDurable, r.publish(receipt))
	var debtCount int
	if err := r.pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where stream_epoch=123456 and raw_seq=42`).Scan(&debtCount); err != nil || debtCount != 1 {
		t.Fatalf("receipt debts for copy epoch 123456 sequence 42 = %d, err=%v, want 1", debtCount, err)
	}
	if _, err := r.js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("an unprovisioned copy consumer changed: got %v, want consumer not found", err)
	}

	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, envoybustest.DispatchCIDurable, cievidence.CopiesSubjects)
	copy := ciEnvelope(contracts.GithubCheckRun, "dedicated-copy", checkRunBodyAt(9123, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "success"))
	await(cievidence.CopiesStream, envoybustest.DispatchCIDurable, envoybustest.DispatchCICopiesPosition, r.publish(copy))
	var recorded bool
	if err := r.pool.QueryRow(ctx, `select exists (select from ci_check_runs where check_run_id=9123 and delivery='dedicated-copy')`).Scan(&recorded); err != nil || !recorded {
		t.Fatalf("dedicated copy recorded=%t, err=%v, want true", recorded, err)
	}
}

func TestDedicatedCopyBindDoesNotTakeOverLegacyIntakeState(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx := t.Context()
	epoch := r.epochOf(testnatsstream.NotificationsStream)
	if _, _, err := watchCIPosition(ctx, r.pool, envoybustest.DispatchCIDurable, func(context.Context, ciPosition) (ciStreamReading, error) {
		return ciStreamReading{epoch: epoch, consumerCreated: epoch, lastSeq: 35, delivered: 35}, nil
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	legacy, err := readCIPosition(ctx, r.pool, envoybustest.DispatchCIDurable, false)
	if err != nil || !legacy.stored || legacy.lastAppliedSeq != 35 {
		t.Fatalf("legacy control position=%+v, err=%v; want sequence 35", legacy, err)
	}
	head, issue := strings.Repeat("a2", 20), seedHeadIssue(t, ctx, r.pool, 42)
	at := time.Now()
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
		Repo: "octo-org/octo-repo", Number: 42, HeadSHA: head, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/octo-org/octo-repo/pull/42", EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatal(err)
	}
	client, err := envoybustest.Connect([]string{r.url}, envoybustest.WithName(ciIntakeConnectionName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	leases := storetest.RawLeases(t, r.pool)
	oldHold, err := duty.TryHold(ctx, leases, "delivery-intake-dispatch-ci", uuid.New(), duty.HoldOptions{
		TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin,
	})
	if err != nil || oldHold == nil {
		t.Fatalf("seed legacy intake hold: %v", err)
	}
	t.Cleanup(func() { _ = oldHold.Release(context.Background()) })
	lane := dedicatedCILanes[0]
	intake := newCILane(r.tuning, client, r.pool, leases, r.registry, lane.stream, lane.durable, lane.positionKey)
	intake.metrics = registerCIIntakeMetrics(r.metrics, intake.replayer.Attempts)
	hold := intake.tryBind(ctx)
	if hold == nil {
		t.Fatalf("could not bind the provisioned copy durable: %s", r.logs.String())
	}
	intake.openHeads.running.Wait()
	t.Cleanup(func() { intake.releaseNow(hold) })
	var legacyHold, copyHold bool
	if err := r.pool.QueryRow(ctx, `select
		exists (select from duty_holds where name='delivery-intake-dispatch-ci' and expires_at > now()),
		exists (select from duty_holds where name='delivery-intake-dispatch-ci-copies' and expires_at > now())`).Scan(&legacyHold, &copyHold); err != nil || !legacyHold || !copyHold {
		t.Fatalf("legacy hold=%t, dedicated copy hold=%t, err=%v; want both holds", legacyHold, copyHold, err)
	}
	unchanged, err := readCIPosition(ctx, r.pool, envoybustest.DispatchCIDurable, false)
	if err != nil || unchanged != legacy {
		t.Fatalf("legacy position changed from %+v to %+v, err=%v", legacy, unchanged, err)
	}
	copies, err := readCIPosition(ctx, r.pool, "dispatch-ci-copies", false)
	if err != nil || !copies.stored || copies.epoch == legacy.epoch || copies.lastAppliedSeq != 0 {
		t.Fatalf("copy position=%+v, err=%v; want its own epoch and no applied messages", copies, err)
	}
	var gaps, owed int
	if err := r.pool.QueryRow(ctx, `select (select count(*) from ci_event_gaps),
		(select count(*) from check_states_owed where issue_key=$1)`, issue).Scan(&gaps, &owed); err != nil || gaps != 0 || owed != 1 {
		t.Fatalf("dedicated first bind recorded %d gaps and %d owed marks, err=%v; want no gaps and one local settle", gaps, owed, err)
	}
}

func TestOnlyADedicatedIntakeRefusesAnAnswerThatNamesNoLeader(t *testing.T) {
	t.Parallel()
	subjects := map[string]string{cievidence.CopiesStream: cievidence.CopiesSubjects, cievidence.ReceiptsStream: cievidence.ReceiptsSubjects}
	for _, lane := range dedicatedCILanes {
		t.Run(lane.stream, func(t *testing.T) {
			t.Parallel()
			r := newCIRig(t, cievents.Default(), ciRigOptions{})
			ctx := t.Context()
			subject, dedicated := subjects[lane.stream]
			var want error
			if dedicated {
				want = bus.ErrNotFromLeader
			}
			if dedicated && lane.stream != ciRigStream {
				makeDedicatedTestStream(t, r.js, lane.stream, subject)
				makeDedicatedTestConsumer(t, r.js, lane.stream, lane.durable, subject)
			}
			var leaderless atomic.Bool
			url := testnats.ChangeAnswersOn(t, r.url, "$JS.API.STREAM.INFO."+lane.stream, func(_ []byte, answer map[string]any) error {
				if leaderless.Load() {
					answer["cluster"] = map[string]any{"name": "envoy-nats"}
					if dedicated {
						answer["created"] = time.Now().Add(-24 * time.Hour).Format(time.RFC3339Nano)
					}
				}
				return nil
			})
			client, err := envoybustest.Connect([]string{url}, envoybustest.WithName(ciIntakeConnectionName))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			intake := newCILane(r.tuning, client, r.pool, storetest.RawLeases(t, r.pool), r.registry, lane.stream, lane.durable, lane.positionKey)
			intake.metrics = registerCIIntakeMetrics(r.metrics, intake.replayer.Attempts)
			if err := errors.Join(intake.ensureCIDurable(ctx), intake.watch(ctx)); err != nil {
				t.Fatalf("control: the bind and the watch on the leader's answer: %v", err)
			}
			before, err := readCIPosition(ctx, r.pool, lane.positionKey, false)
			if err != nil || !before.stored {
				t.Fatalf("control: the stored position is %+v, %v", before, err)
			}
			leaderless.Store(true)
			for what, call := range map[string]func(context.Context) error{
				"watch": func(ctx context.Context) error { return intake.watch(ctx) }, "bind": intake.ensureCIDurable,
			} {
				if err := call(ctx); !errors.Is(err, want) {
					t.Errorf("the %s on an answer that names no leader = %v, want %v", what, err, want)
				}
			}
			leaderless.Store(false)
			if err := intake.watch(ctx); err != nil {
				t.Fatalf("the watch once the leader answers again: %v", err)
			}
			after, err := readCIPosition(ctx, r.pool, lane.positionKey, false)
			if gaps := r.gapRows(); err != nil || after.epoch != before.epoch || after.consumerCreated != before.consumerCreated || len(gaps) != 0 {
				t.Fatalf("the position went from %+v to %+v with the gaps %+v, %v; want the same stream and no gap", before, after, gaps, err)
			}
		})
	}
}

func TestAnUnchangedExpiredCopyPrefixDoesNotExtendTheGapTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true, firstSeq: 1, now: now}
	watch := func() {
		t.Helper()
		if _, _, err := watchCIPosition(ctx, pool, envoybustest.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, reading.now); err != nil {
			t.Fatal(err)
		}
	}
	watch()
	reading.firstSeq, reading.lastSeq = 3, 2
	gapEnd := now.Add(time.Minute)
	reading.now = gapEnd
	watch()
	reading.now = now.Add(2 * time.Minute)
	watch()
	var count int
	var last time.Time
	if err := pool.QueryRow(ctx, `select count(*), max(gap_to) from ci_event_gaps`).Scan(&count, &last); err != nil || count != 1 || !last.Equal(gapEnd) {
		t.Fatalf("gap count=%d, last=%v, err=%v; want one gap ending at %v", count, last, err, gapEnd)
	}
}

func TestAPrefixTheOperatorPurgedIsOneGapCountedOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// The operator's purge row, written before the intake reads the stream again; a zero
		// epoch writes none.
		purgeEpoch            int64
		purgeFirst, purgeLast int64
		// The durable is re-created before the second of the three readings, which records a
		// consumer_recreated row at sequence 11 that stays open while the prefix stands.
		recreate              bool
		wantRows, wantCounted int
	}{
		{name: "the purge covers the prefix", purgeEpoch: 101, purgeFirst: 11, purgeLast: 13, wantRows: 1, wantCounted: 1},
		{name: "the purge covers the prefix, and the durable is re-created", purgeEpoch: 101, purgeFirst: 11, purgeLast: 13,
			recreate: true, wantRows: 2, wantCounted: 2},
		{name: "no purge row", wantRows: 1, wantCounted: 1},
		{name: "the purge covers the prefix's start only", purgeEpoch: 101, purgeFirst: 11, purgeLast: 12, wantRows: 2, wantCounted: 2},
		{name: "the purge covers the prefix's end only", purgeEpoch: 101, purgeFirst: 12, purgeLast: 13, wantRows: 2, wantCounted: 2},
		{name: "the purge is of another epoch", purgeEpoch: 100, purgeFirst: 11, purgeLast: 13, wantRows: 2, wantCounted: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			now := time.Now().UTC().Truncate(time.Microsecond)
			reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true,
				firstSeq: 1, lastSeq: 10, ackFloor: 10, now: now}
			counted := 0
			watch := func() {
				t.Helper()
				_, fresh, err := watchCIPosition(ctx, pool, envoybustest.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
					return reading, nil
				}, reading.now)
				if err != nil {
					t.Fatal(err)
				}
				counted += len(fresh)
			}
			watch()
			purgeEnd := now.Add(time.Second)
			if c.purgeEpoch != 0 {
				if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge)
					values ($1, $2, $3, $4, $5, $5, true)`, c.purgeEpoch, c.purgeFirst, c.purgeLast, now, purgeEnd); err != nil {
					t.Fatal(err)
				}
			}
			reading.firstSeq, reading.lastSeq = 14, 13
			for i := range 3 {
				reading.now = now.Add(time.Duration(i+1) * time.Minute)
				if c.recreate && i == 1 {
					reading.consumerCreated = 202
				}
				watch()
			}
			var rows int
			if err := pool.QueryRow(ctx, `select count(*) from ci_event_gaps`).Scan(&rows); err != nil || rows != c.wantRows || counted != c.wantCounted {
				t.Fatalf("gap rows=%d, counted=%d, err=%v; want %d rows counted %d times over three readings of the prefix 11..13",
					rows, counted, err, c.wantRows, c.wantCounted)
			}
			if c.purgeEpoch != 0 {
				var first, last int64
				var gapTo time.Time
				var closed bool
				if err := pool.QueryRow(ctx, `select first_seq, last_seq, gap_to, closed_at is not null from ci_event_gaps where operator_purge`).
					Scan(&first, &last, &gapTo, &closed); err != nil || first != c.purgeFirst || last != c.purgeLast || !gapTo.Equal(purgeEnd) || !closed {
					t.Errorf("the purge row reads %d..%d to %v, closed %t, err=%v; want %d..%d to %v, closed, as the purge wrote it",
						first, last, gapTo, closed, err, c.purgeFirst, c.purgeLast, purgeEnd)
				}
			}
			if c.recreate {
				var last int64
				var gapTo time.Time
				if err := pool.QueryRow(ctx, `select last_seq, gap_to from ci_event_gaps where not operator_purge`).Scan(&last, &gapTo); err != nil ||
					last != 11 || !gapTo.Equal(now.Add(2*time.Minute)) {
					t.Errorf("the re-creation's row ends at sequence %d and time %v, err=%v; want 11 and %v, as the re-creation's check wrote it",
						last, gapTo, err, now.Add(2*time.Minute))
				}
			}
		})
	}
}

func TestOnlyTheCopyLaneRecordsCIGaps(t *testing.T) {
	t.Parallel()
	for _, lane := range []struct {
		durable string
		want    int
	}{
		{envoybustest.DispatchCICopiesPosition, 1},
		{cievidence.ReceiptsDurable, 0},
		{cievidence.NotificationsDurable, 0},
	} {
		t.Run(lane.durable, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			for _, epoch := range []int64{101, 202} {
				_, _, err := watchCIPosition(ctx, pool, lane.durable, func(context.Context, ciPosition) (ciStreamReading, error) {
					return ciStreamReading{epoch: epoch, consumerCreated: epoch, metadataOnly: true, lastSeq: 10}, nil
				}, time.Now())
				if err != nil {
					t.Fatal(err)
				}
			}
			var gaps int
			if err := pool.QueryRow(ctx, `select count(*) from ci_event_gaps`).Scan(&gaps); err != nil || gaps != lane.want {
				t.Fatalf("gap count=%d, err=%v, want %d", gaps, err, lane.want)
			}
			p, err := readCIPosition(ctx, pool, lane.durable, false)
			if err != nil || p.epoch != 202 || p.lastAppliedSeq != 0 {
				t.Fatalf("recreated position=%+v, err=%v; want epoch 202 and no applied messages", p, err)
			}
		})
	}
}

func makeDedicatedTestStream(t *testing.T, js natsgo.JetStreamContext, stream, subject string) {
	t.Helper()
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
}

func makeDedicatedTestConsumer(t *testing.T, js natsgo.JetStreamContext, stream, durable, filter string) {
	t.Helper()
	if _, err := js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: durable, FilterSubject: filter, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatal(err)
	}
}

// The CI copy lane's hosted CI coverage begins at the position its first watch stores, moves on
// with each applied batch, and begins again, at the new position, when the stream is created again.
// Another lane's position holds no coverage.
func TestTheCopyLanesCoverageBeginsAtItsFirstWatchAndAgainOnANewStream(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	long := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true, firstSeq: 1, lastSeq: 10, ackFloor: 10, now: now}
	watch := func(key string) {
		t.Helper()
		if _, _, err := watchCIPosition(ctx, pool, key, func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, reading.now); err != nil {
			t.Fatal(err)
		}
	}
	// coverage is the position's coverage start, whether it stores a coverage_commit_at, and whether
	// that is its last_commit_at (the coverage holds).
	coverage := func(key string) (since *time.Time, marked, held bool) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select coverage_since, coverage_commit_at is not null, coalesce(coverage_commit_at = last_commit_at, false)
			from ci_event_positions where durable = $1 and worker = 0`, key).Scan(&since, &marked, &held); err != nil {
			t.Fatal(err)
		}
		return since, marked, held
	}
	age := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `update ci_event_positions set coverage_since = $2 where durable = $1`,
			envoybustest.DispatchCICopiesPosition, long); err != nil {
			t.Fatal(err)
		}
	}
	watch(envoybustest.DispatchCICopiesPosition)
	watch(envoybustest.DispatchCIDurable)
	if since, _, held := coverage(envoybustest.DispatchCICopiesPosition); since == nil || !held {
		t.Fatalf("after the first watch the copy lane's coverage is since %v, held %v; want since now, held", since, held)
	}
	if since, marked, _ := coverage(envoybustest.DispatchCIDurable); since != nil || marked {
		t.Errorf("another lane's position has the coverage since %v (commit stored %v), want none", since, marked)
	}
	age()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := cievents.RecordApplied(ctx, tx, envoybustest.DispatchCICopiesPosition, 101, 12, now, nil, now); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	watch(envoybustest.DispatchCICopiesPosition)
	if since, _, held := coverage(envoybustest.DispatchCICopiesPosition); since == nil || !since.Equal(long) || !held {
		t.Fatalf("after a batch and a watch of the same stream the coverage is since %v, held %v; want since %s, held", since, held, long)
	}
	reading.epoch, reading.consumerCreated, reading.firstSeq, reading.lastSeq, reading.ackFloor = 102, 102, 1, 3, 3
	reading.now = now.Add(time.Minute)
	watch(envoybustest.DispatchCICopiesPosition)
	if since, _, held := coverage(envoybustest.DispatchCICopiesPosition); since == nil || !since.After(long) || !held {
		t.Fatalf("after the stream was created again the coverage is since %v, held %v; want since now, held", since, held)
	}
}
