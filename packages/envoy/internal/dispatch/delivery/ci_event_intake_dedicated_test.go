package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestDedicatedCIIntakeWaitsForProvisionedCopyConsumerWithoutBlockingRepairsOrReceipts(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	permissions := natsgrant.Dispatch("ci-intake")
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: permissions.Publish, Deny: permissions.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: permissions.Subscribe, Deny: permissions.SubscribeDeny},
	}})
	r := newCIRigOn(t, server.AdminURL, cievents.Default(), ciRigOptions{noDurable: true})
	makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
	makeDedicatedTestStream(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, cievidence.ReceiptsSubjects)

	ctx, cancel := context.WithCancel(t.Context())
	stop, err := StartDedicatedCIIntake(ctx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{server.URL()}, bus.WithName(name), bus.WithEnvironment(testnats.SeedOnly(seed)))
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
	await(bus.Stream, bus.DispatchCINotificationsDurable, bus.DispatchCINotificationsDurable, 0)
	// The repair durable must not consume a GitHub notification copy reference.
	r.standIn()
	outside := r.publish(ciEnvelope(contracts.GithubCheckRun, "outside-repair-lane", `{}`))
	repair := r.publish(ciEnvelope(contracts.GithubCIRepair, "repair-lane", `{}`))
	await(bus.Stream, bus.DispatchCINotificationsDurable, bus.DispatchCINotificationsDurable, repair)
	var outsideParked bool
	if err := r.pool.QueryRow(ctx, `select exists (select from ci_event_parked where stream_seq=$1 and subject=$2)`, int64(outside), ciCopySubject(contracts.GithubCheckRun)).Scan(&outsideParked); err != nil || outsideParked {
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
	if _, err := r.js.ConsumerInfo(cievidence.CopiesStream, bus.DispatchCIDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("an unprovisioned copy consumer changed: got %v, want consumer not found", err)
	}

	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, bus.DispatchCIDurable, cievidence.CopiesSubjects)
	copy := ciEnvelope(contracts.GithubCheckRun, "dedicated-copy", checkRunBodyAt(9123, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "success"))
	copy.Topic = contracts.GitHubCICopyReferenceStreamSubject(copy.Topic)
	await(cievidence.CopiesStream, bus.DispatchCIDurable, bus.DispatchCICopiesPosition, r.publish(copy))
	var recorded bool
	if err := r.pool.QueryRow(ctx, `select exists (select from ci_check_runs where check_run_id=9123 and delivery='dedicated-copy')`).Scan(&recorded); err != nil || !recorded {
		t.Fatalf("dedicated copy recorded=%t, err=%v, want true", recorded, err)
	}
}

func TestDedicatedCopyBindDoesNotTakeOverLegacyIntakeState(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx := t.Context()
	makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, bus.DispatchCIDurable, cievidence.CopiesSubjects)
	epoch := r.streamEpoch()
	if _, _, err := watchCIPosition(ctx, r.pool, bus.DispatchCIDurable, func(context.Context) (ciStreamReading, error) {
		return ciStreamReading{epoch: epoch, consumerCreated: epoch, lastSeq: 35, delivered: 35}, nil
	}, ciDeliveryFrontier{}, uuid.Nil, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	legacy, err := readCIPosition(ctx, r.pool, bus.DispatchCIDurable, false)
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
	client, err := bus.Connect([]string{r.url}, bus.WithName(ciIntakeConnectionName))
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
	intake.metrics = registerCIIntakeMetrics(r.metrics, intake.heldCount, intake.replayer.Attempts)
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
	unchanged, err := readCIPosition(ctx, r.pool, bus.DispatchCIDurable, false)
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

func TestAnUnchangedExpiredCopyPrefixDoesNotExtendTheGapTime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, proveLoss: true, filterCovers: true,
		quiet: true, firstSeq: 1, now: now}
	frontier := ciDeliveryFrontier{}
	watch := func() {
		t.Helper()
		finding, _, err := watchCIPosition(ctx, pool, bus.DispatchCICopiesPosition, func(context.Context) (ciStreamReading, error) {
			return reading, nil
		}, frontier, uuid.Nil, nil, reading.now)
		if err != nil {
			t.Fatal(err)
		}
		frontier = finding.frontier
	}
	watch()
	// One delivery anchors the lane, and the next proves that the durable passed copy 2.
	reading.lastSeq, reading.deliveries = 1, []ciDelivery{{seq: 1, consumerSeq: 1, published: now}}
	watch()
	gapEnd := now.Add(time.Minute)
	reading.now, reading.lastSeq = gapEnd, 3
	reading.deliveries = []ciDelivery{{seq: 3, consumerSeq: 2, published: gapEnd}}
	watch()
	reading.now, reading.deliveries = now.Add(2*time.Minute), nil
	watch()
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
		// consumer_recreated row at sequence 14: the first reading judged the copies through 13, the
		// prefix, so the replacement's first copy it cannot prove is the one after them.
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
			reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, proveLoss: true, filterCovers: true,
				quiet: true, firstSeq: 1, lastSeq: 10, ackFloor: 10, now: now}
			counted := 0
			frontier := ciDeliveryFrontier{}
			watch := func() {
				t.Helper()
				finding, fresh, err := watchCIPosition(ctx, pool, bus.DispatchCICopiesPosition, func(context.Context) (ciStreamReading, error) {
					return reading, nil
				}, frontier, uuid.Nil, nil, reading.now)
				if err != nil {
					t.Fatal(err)
				}
				frontier = finding.frontier
				counted += len(fresh)
			}
			watch()
			purgeEnd := now.Add(time.Second)
			if c.purgeEpoch != 0 {
				if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge, unmeasured)
					values ($1, $2, $3, $4, $5, $5, true, false)`, c.purgeEpoch, c.purgeFirst, c.purgeLast, now, purgeEnd); err != nil {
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
					last != 14 || !gapTo.Equal(now.Add(2*time.Minute)) {
					t.Errorf("the re-creation's row ends at sequence %d and time %v, err=%v; want 14 and %v, as the re-creation's check wrote it",
						last, gapTo, err, now.Add(2*time.Minute))
				}
			}
		})
	}
}

// TestTheGapRowsOfAStreamEpochAreDisjointAndCountEachCopyOnce drives the copy lane, which has
// fetched and delivered the copies through 10, through operator purges, quiet watches and
// deliveries. The rows of a stream epoch that name their copies are disjoint: each gap first takes
// away the copies a row of its epoch already names, and writes and counts only the pieces left, so
// the lane counts each copy a row names once, whoever wrote the row. A proof that overlaps a row the
// lane recorded unproved makes the part it holds that row's proof, and it marks an operator's row it
// holds whole. The loss ranges of the repair keep every range the lane observed, each with its own
// proof flag. The retained-copy control delivers the copy after a purge, which no row names and the
// lane does not count; each other case holds a lost copy outside the purge or the earlier row, which
// the lane must still record and count.
// Mutants: a gap that takes nothing away (two purges and a tail name 11..14 twice; fails); a proof
// that writes only what lies outside the rows and marks none (the tail 11..13 stays unproved; fails).
func TestTheGapRowsOfAStreamEpochAreDisjointAndCountEachCopyOnce(t *testing.T) {
	t.Parallel()
	// A step writes an operator's row first..last as ci-purge does (purge), or watches the stream:
	// quiet, with first as the stream's first sequence, or delivering the copy seq, with the next
	// consumer sequence or one past it (skip, an unattributable jump), under the stream's whole
	// subject space or a narrower filter (narrow).
	type step struct {
		purge, skip, narrow bool
		first, last, seq    uint64
	}
	purge := func(first, last uint64) step { return step{purge: true, first: first, last: last} }
	quiet := func(first uint64) step { return step{first: first} }
	deliver := func(seq uint64) step { return step{seq: seq} }
	jump := func(seq uint64) step { return step{seq: seq, skip: true} }
	narrow := func(seq uint64) step { return step{seq: seq, narrow: true} }
	for _, c := range []struct {
		name  string
		steps []step
		// wantRows is each row of the epoch, first..last, o for an operator's row and p for one
		// the durable proved; wantCounted the copies the lane counts, which the rows name;
		// wantLoss each loss range, p where the durable proved it.
		wantRows    string
		wantCounted uint64
		wantLoss    string
	}{
		{"two purges, then a quiet watch past both", []step{purge(11, 12), purge(13, 14), quiet(15)}, "11..12o 13..14o", 4, "11..14"},
		{"a purge, then a copy past it expires", []step{purge(11, 13), quiet(15)}, "11..13o 14..14", 4, "11..14"},
		{"a quiet watch to 13, then a proof of 11..14", []step{deliver(10), quiet(14), deliver(15)}, "11..13p 14..14p", 4, "11..13 11..14p"},
		{"a proof inside a tail recorded unproved", []step{deliver(10), quiet(15), deliver(13)}, "11..12p 13..14", 4, "11..12p 11..14"},
		{"control: a purge below a retained copy, then its delivery", []step{deliver(10), purge(11, 12), deliver(13)}, "11..12op", 2, "11..12p"},
		{"an unattributable jump over a purge and a lost copy past it", []step{deliver(10), purge(11, 12), jump(15)}, "11..12o 13..14", 4, "11..14"},
		{"a narrowed filter over a purge and a lost copy past it", []step{deliver(10), purge(11, 12), narrow(14)}, "11..12o 13..13", 3, "11..13"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			now := time.Now().UTC().Truncate(time.Microsecond)
			reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, proveLoss: true, filterCovers: true,
				quiet: true, firstSeq: 1, lastSeq: 10, ackFloor: 10, now: now}
			frontier := ciDeliveryFrontier{}
			var counted uint64
			watch := func() {
				t.Helper()
				finding, fresh, err := watchCIPosition(ctx, pool, bus.DispatchCICopiesPosition, func(context.Context) (ciStreamReading, error) {
					return reading, nil
				}, frontier, uuid.Nil, nil, reading.now)
				if err != nil {
					t.Fatal(err)
				}
				frontier = finding.frontier
				for _, gap := range fresh {
					counted += gap.count
				}
			}
			watch()
			consumerSeq := uint64(10)
			for i, s := range c.steps {
				reading.now = now.Add(time.Duration(i+1) * time.Minute)
				if s.purge {
					if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge, unmeasured)
						values (101, $1, $2, $3, $4, $4, true, false)`, int64(s.first), int64(s.last), now, reading.now); err != nil {
						t.Fatal(err)
					}
					continue
				}
				reading.quiet, reading.deliveries, reading.filterCovers = s.seq == 0, nil, !s.narrow
				if s.seq == 0 {
					reading.firstSeq, reading.lastSeq = s.first, s.first-1
				} else {
					consumerSeq++
					if s.skip {
						consumerSeq++
					}
					reading.lastSeq = max(reading.lastSeq, s.seq)
					reading.deliveries = []ciDelivery{{seq: s.seq, consumerSeq: consumerSeq, published: reading.now}}
				}
				watch()
			}
			var rows, loss string
			var overlaps int
			if err := pool.QueryRow(ctx, `select
				(select coalesce(string_agg(first_seq || '..' || last_seq || case when unmeasured then '?' else '' end
					|| case when operator_purge then 'o' else '' end || case when durable_proved then 'p' else '' end,
					' ' order by first_seq, last_seq), '') from ci_event_gaps where stream_epoch = 101),
				(select count(*) from ci_event_gaps a join ci_event_gaps b on a.id < b.id and a.stream_epoch = b.stream_epoch
					and a.first_seq <= b.last_seq and b.first_seq <= a.last_seq where not a.unmeasured and not b.unmeasured),
				(select coalesce(string_agg(first_seq || '..' || last_seq || case when durable_proved then 'p' else '' end,
					' ' order by first_seq, last_seq), '') from ci_loss_recovery where stream_epoch = 101)`).Scan(&rows, &overlaps, &loss); err != nil {
				t.Fatal(err)
			}
			if rows != c.wantRows || overlaps != 0 {
				t.Errorf("the gap rows are %q, %d pairs of them naming a copy twice; want %q, disjoint", rows, overlaps, c.wantRows)
			}
			if counted != c.wantCounted {
				t.Errorf("the lane counted %d copies, want %d, the copies the rows name, each once", counted, c.wantCounted)
			}
			if loss != c.wantLoss {
				t.Errorf("the loss ranges are %q, want %q: every range the lane observed, with the durable's proof where it gave one", loss, c.wantLoss)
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
		{bus.DispatchCICopiesPosition, 1},
		{cievidence.ReceiptsDurable, 0},
		{bus.DispatchCINotificationsDurable, 0},
	} {
		t.Run(lane.durable, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			for _, epoch := range []int64{101, 202} {
				_, _, err := watchCIPosition(ctx, pool, lane.durable, func(context.Context) (ciStreamReading, error) {
					return ciStreamReading{epoch: epoch, consumerCreated: epoch, metadataOnly: true, lastSeq: 10}, nil
				}, ciDeliveryFrontier{}, uuid.Nil, nil, time.Now())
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
