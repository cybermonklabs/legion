package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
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
	r.standIn()
	outside := r.publish(ciEnvelope(contracts.GithubCheckRun, "outside-repair-lane", `{}`))
	repair := r.publish(ciEnvelope(contracts.GithubCIRepair, "repair-lane", `{}`))
	await(testnatsstream.NotificationsStream, cievidence.NotificationsDurable, cievidence.NotificationsDurable, repair)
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
	if _, err := r.js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("an unprovisioned copy consumer changed: got %v, want consumer not found", err)
	}

	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, envoybustest.DispatchCIDurable, cievidence.CopiesSubjects)
	copy := ciEnvelope(contracts.GithubCheckRun, "dedicated-copy", checkRunBodyAt(9123, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "success"))
	copy.Topic = contracts.GitHubCICopyReferenceStreamSubject(copy.Topic)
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
	makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, envoybustest.DispatchCIDurable, cievidence.CopiesSubjects)
	epoch := r.streamEpoch()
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
			intake.metrics = registerCIIntakeMetrics(r.metrics, intake.heldCount, intake.replayer.Attempts)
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

func TestAPrefixThatCIPurgeRecordedWritesNoSecondGap(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true, firstSeq: 1, now: now}
	watch := func(at time.Time) []ciGap {
		t.Helper()
		reading.now = at
		_, counted, err := watchCIPosition(ctx, pool, envoybustest.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, at)
		if err != nil {
			t.Fatal(err)
		}
		return counted
	}
	rows := func() (int, time.Time) {
		t.Helper()
		var count int
		var last time.Time
		if err := pool.QueryRow(ctx, `select count(*), max(gap_to) from ci_event_gaps`).Scan(&count, &last); err != nil {
			t.Fatal(err)
		}
		return count, last
	}
	watch(now)
	purgedAt := now.Add(time.Minute)
	if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge)
		values (101, 1, 2, $1, $2, $2, true)`, now, purgedAt); err != nil {
		t.Fatal(err)
	}
	reading.firstSeq, reading.lastSeq = 3, 2
	if counted := watch(now.Add(2 * time.Minute)); len(counted) != 1 || counted[0].reason != ciGapRecordedOutside ||
		counted[0].firstSeq != 1 || counted[0].lastSeq != 2 {
		t.Fatalf("the watch after ci-purge counted %+v, want ci-purge's row 1..2 once", counted)
	}
	if counted := watch(now.Add(3 * time.Minute)); len(counted) != 0 {
		t.Fatalf("a later watch of the same prefix counted %+v, want nothing", counted)
	}
	if count, last := rows(); count != 1 || !last.Equal(purgedAt) {
		t.Fatalf("ci_event_gaps holds %d rows ending at %v, want ci-purge's row alone, ending at %v", count, last, purgedAt)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge)
		values (202, 1, 4, $1, $2, $2, true)`, now, purgedAt); err != nil {
		t.Fatal(err)
	}
	grownAt := now.Add(4 * time.Minute)
	reading.firstSeq, reading.lastSeq = 5, 4
	if counted := watch(grownAt); len(counted) != 1 || counted[0].reason != ciGapRetentionPrefix ||
		counted[0].firstSeq != 3 || counted[0].lastSeq != 4 {
		t.Fatalf("the watch of a prefix past ci-purge's row, which only another stream epoch's row also covers, counted %+v, want a new row 3..4 once", counted)
	}
	if count, last := rows(); count != 3 || !last.Equal(grownAt) {
		t.Fatalf("ci_event_gaps holds %d rows ending at %v, want ci-purge's row, the other epoch's and the grown prefix's, ending at %v", count, last, grownAt)
	}
}

// A lost prefix writes only what no row holds. An unmarked ci-purge row holds the part of it whose
// copies are gone: the watch marks that part as a purge, ends it at the watch's time, and splits off
// the rest of the row, still unmarked, with the row's times and its count. So the copies of a row
// count once however the row is split, and the loss moves the newest gap's end. Every purge row and
// each part of one keeps the row's gap_from, closed_at and detected_at, and the rest its gap_to too.
//
// Mutants: the watch splits no row (the 1..4 row stays unmarked and a 1..2 row is written; fails);
// the watch marks a row and leaves its end (the marked rows end at the purge; fails); the watch's
// split gives the rest the watch's time as its detected_at, closed_at or gap_from (fails).
func TestALaterLossWritesOnlyWhatNoMarkedPurgeHolds(t *testing.T) {
	t.Parallel()
	type span struct{ first, last int64 }
	type held struct {
		first, last  int64
		marked, ends bool
	}
	for _, row := range []struct {
		name   string
		purges []span
		reason any
		marked bool
		lost   int64
		want   []span
		after  []held
		counts int
	}{
		{"an unmarked row that no ci-purge wrote holds nothing", []span{{1, 2}}, nil, false, 2, []span{{1, 2}},
			[]held{{1, 2, false, false}}, 2},
		{"an unmarked ci-purge row whose copies are gone holds its range and is marked", []span{{1, 2}}, CIGapPurged, false, 2, nil,
			[]held{{1, 2, true, true}}, 1},
		{"an unmarked ci-purge row holds only its own range", []span{{1, 2}}, CIGapPurged, false, 4, []span{{3, 4}},
			[]held{{1, 2, true, true}}, 2},
		{"an unmarked ci-purge row that reaches past the loss holds the lost part and keeps the rest", []span{{1, 4}}, CIGapPurged, false, 2, nil,
			[]held{{1, 2, true, true}, {3, 4, false, false}}, 1},
		{"a marked purge holds its own range", []span{{1, 2}}, nil, true, 2, nil,
			[]held{{1, 2, true, false}}, 1},
		{"two adjacent marked purges hold their union", []span{{1, 2}, {3, 4}}, nil, true, 4, nil,
			[]held{{1, 2, true, false}, {3, 4, true, false}}, 2},
		{"a marked purge holds the start of a longer loss", []span{{1, 2}}, nil, true, 4, []span{{3, 4}},
			[]held{{1, 2, true, false}}, 2},
		{"a marked purge holds the middle of a longer loss", []span{{3, 4}}, nil, true, 6, []span{{1, 2}, {5, 6}},
			[]held{{3, 4, true, false}}, 3},
		{"marked purges around a hole leave the hole", []span{{1, 2}, {5, 6}}, nil, true, 6, []span{{3, 4}},
			[]held{{1, 2, true, false}, {5, 6, true, false}}, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			now := time.Now().UTC().Truncate(time.Microsecond)
			reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true, firstSeq: 1, now: now}
			watch := func(at time.Time) int {
				t.Helper()
				reading.now = at
				_, counted, err := watchCIPosition(ctx, pool, envoybustest.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
					return reading, nil
				}, at)
				if err != nil {
					t.Fatal(err)
				}
				return len(counted)
			}
			watch(now)
			purgedAt, detectedAt := now.Add(time.Minute), now.Add(90*time.Second)
			for _, purge := range row.purges {
				if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, detected_at, operator_purge, reason)
					values (101, $1, $2, $3, $4, $4, $5, $6, $7)`, purge.first, purge.last, now, purgedAt, detectedAt, row.marked, row.reason); err != nil {
					t.Fatal(err)
				}
			}
			counts := watch(now.Add(2 * time.Minute))
			lostAt := now.Add(time.Hour)
			reading.firstSeq, reading.lastSeq = uint64(row.lost)+1, uint64(row.lost)
			counts += watch(lostAt)
			if later := watch(lostAt.Add(time.Minute)); later != 0 {
				t.Errorf("a later watch of the same prefix counted %d rows, want none", later)
			}
			read, err := pool.Query(ctx, `select first_seq, last_seq, gap_from, gap_to, closed_at, detected_at, operator_purge,
				reason is not distinct from $1 from ci_event_gaps order by first_seq, id`, ciGapRetentionPrefix)
			if err != nil {
				t.Fatal(err)
			}
			defer read.Close()
			var got []span
			var after []held
			for read.Next() {
				var h held
				var from, to, detected time.Time
				var closed *time.Time
				var written bool
				if err := read.Scan(&h.first, &h.last, &from, &to, &closed, &detected, &h.marked, &written); err != nil {
					t.Fatal(err)
				}
				h.ends = to.Equal(lostAt)
				if !written && (!from.Equal(now) || closed == nil || !closed.Equal(purgedAt) || !detected.Equal(detectedAt)) {
					t.Errorf("the purge row %d..%d holds gap_from %v, closed_at %v, detected_at %v; want the row's %v, %v and %v",
						h.first, h.last, from, closed, detected, now, purgedAt, detectedAt)
				}
				switch {
				case written && !h.ends:
					t.Errorf("the written row %d..%d ends at %v, want the loss's watch at %v", h.first, h.last, to, lostAt)
				case written:
					got = append(got, span{h.first, h.last})
				case !h.ends && !to.Equal(purgedAt):
					t.Errorf("the purge row %d..%d ends at %v, want the purge at %v or the loss's watch at %v", h.first, h.last, to, purgedAt, lostAt)
					fallthrough
				default:
					after = append(after, h)
				}
			}
			if err := read.Err(); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("the loss of 1..%d beside the purges %v (reason %v, marked %t) wrote the rows %v, want %v", row.lost, row.purges, row.reason, row.marked, got, row.want)
			}
			if !slices.Equal(after, row.after) {
				t.Errorf("after the loss of 1..%d, the purge rows are %+v, want %+v (ends: the row ends at the loss's watch)", row.lost, after, row.after)
			}
			if counts != row.counts {
				t.Errorf("the watches after the purge rows counted %d rows, want %d", counts, row.counts)
			}
		})
	}
}

func TestAClosedMarkerRowHoldsNoLaterLossOfItsSequence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		reason string
		marks  []func(*ciStreamReading)
	}{
		{ciGapConsumerRecreated, []func(*ciStreamReading){
			func(r *ciStreamReading) { r.consumerCreated = 202 },
		}},
		{ciGapOldestUncommitted, []func(*ciStreamReading){
			func(r *ciStreamReading) { r.quiet, r.lastSeq, r.maxAge = false, 1, time.Hour },
			func(r *ciStreamReading) { r.quiet = true },
		}},
	} {
		t.Run(row.reason, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			now := time.Now().UTC().Truncate(time.Microsecond)
			reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true, firstSeq: 1, now: now}
			watch := func(at time.Time) []ciGap {
				t.Helper()
				reading.now = at
				_, counted, err := watchCIPosition(ctx, pool, envoybustest.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
					return reading, nil
				}, at)
				if err != nil {
					t.Fatal(err)
				}
				return counted
			}
			rows := func() (count, closed int, last time.Time) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select count(*), count(closed_at), max(gap_to) from ci_event_gaps`).Scan(&count, &closed, &last); err != nil {
					t.Fatal(err)
				}
				return count, closed, last
			}
			if counted := watch(now); len(counted) != 0 {
				t.Fatalf("the first bind counted %+v, want nothing", counted)
			}
			var marked []ciGap
			for i, mark := range row.marks {
				mark(&reading)
				marked = append(marked, watch(now.Add(2*time.Hour+time.Duration(i)*time.Minute))...)
			}
			if count, closed, _ := rows(); len(marked) != 1 || marked[0].reason != row.reason || marked[0].firstSeq != 1 || marked[0].lastSeq != 1 ||
				count != 1 || closed != 1 {
				t.Fatalf("the marks counted %+v and left %d rows, %d closed, want one %s marker row at sequence 1, closed", marked, count, closed, row.reason)
			}
			lostAt := now.Add(13 * time.Hour)
			reading.firstSeq, reading.lastSeq, reading.quiet = 2, 2, false
			if counted := watch(lostAt); len(counted) != 1 || counted[0].reason != ciGapRetentionPrefix ||
				counted[0].firstSeq != 1 || counted[0].lastSeq != 1 {
				t.Fatalf("the watch after sequence 1 alone left the stream unread counted %+v, want a retention_prefix row 1..1 once", counted)
			}
			if count, _, last := rows(); count != 2 || !last.Equal(lostAt) {
				t.Fatalf("ci_event_gaps holds %d rows ending at %v, want the closed marker row and a row ending at %v", count, last, lostAt)
			}
		})
	}
}

// A consumer re-creation after a purge writes an open marker row at the next sequence while that
// copy is still stored. If the copy then leaves the stream unread, its loss is new: the purge's row
// and the open marker together hold the whole lost prefix, but the marker only said the copy might
// be redelivered, so the watch counts the sequence once and moves the gap's end.
func TestAnOpenMarkerBesideAPurgeHoldsNoLaterLossOfItsSequence(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true, ackFloor: 10, firstSeq: 11, lastSeq: 15, now: now}
	watch := func(at time.Time) []ciGap {
		t.Helper()
		reading.now = at
		_, counted, err := watchCIPosition(ctx, pool, envoybustest.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, at)
		if err != nil {
			t.Fatal(err)
		}
		return counted
	}
	if counted := watch(now); len(counted) != 0 {
		t.Fatalf("the first bind counted %+v, want nothing", counted)
	}
	reading.quiet = false
	if err := recordCIFetch(ctx, pool, envoybustest.DispatchCICopiesPosition, 101, 13, now, now); err != nil {
		t.Fatal(err)
	}
	purgedAt := now.Add(time.Minute)
	if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, operator_purge)
		values (101, 11, 13, $1, $2, $2, true)`, now, purgedAt); err != nil {
		t.Fatal(err)
	}
	reading.firstSeq = 14
	if counted := watch(now.Add(2 * time.Minute)); len(counted) != 1 || counted[0].reason != ciGapRecordedOutside ||
		counted[0].firstSeq != 11 || counted[0].lastSeq != 13 {
		t.Fatalf("the watch after the purge of 11..13 counted %+v, want the purge's row once", counted)
	}
	reading.consumerCreated = 202
	if counted := watch(now.Add(3 * time.Minute)); len(counted) != 1 || counted[0].reason != ciGapConsumerRecreated ||
		counted[0].firstSeq != 14 || counted[0].lastSeq != 14 {
		t.Fatalf("the watch after dispatch-ci was re-created counted %+v, want a consumer_recreated marker at 14 once", counted)
	}
	lostAt := now.Add(time.Hour)
	reading.firstSeq = 15
	if counted := watch(lostAt); len(counted) != 1 || counted[0].reason != ciGapRetentionPrefix ||
		counted[0].firstSeq != 14 || counted[0].lastSeq != 14 {
		t.Fatalf("the watch after sequence 14 left the stream unread, with the purge's row 11..13 and the open marker at 14, counted %+v, want the loss of 14 once", counted)
	}
	var last time.Time
	if err := pool.QueryRow(ctx, `select max(gap_to) from ci_event_gaps`).Scan(&last); err != nil || !last.Equal(lostAt) {
		t.Fatalf("the newest gap ends at %v (err=%v), want the loss's watch at %v", last, err, lostAt)
	}
	if counted := watch(lostAt.Add(time.Minute)); len(counted) != 0 {
		t.Fatalf("a later watch of the same prefix counted %+v, want nothing", counted)
	}
}

func TestALostCopyCoveredByAnOpenMarkerOwesOnlyCIState(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := storeOpenHeadOf(t, ctx, pool, "octo-org/octo-repo", 465)
	now := time.Now().UTC().Truncate(time.Microsecond)
	reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true,
		ackFloor: 10, firstSeq: 11, lastSeq: 15, now: now}
	watch := func(at time.Time) []ciGap {
		t.Helper()
		reading.now = at
		_, counted, err := watchCIPosition(ctx, pool, envoybustest.DispatchCICopiesPosition,
			func(context.Context, ciPosition) (ciStreamReading, error) { return reading, nil }, at)
		if err != nil {
			t.Fatal(err)
		}
		return counted
	}
	marks := func(wantCIOnly bool) {
		t.Helper()
		var count int
		var allCIOnly bool
		if err := pool.QueryRow(ctx, `select count(*), coalesce(bool_and(ci_only), false)
			from check_states_owed where issue_key = $1`, issue).Scan(&count, &allCIOnly); err != nil {
			t.Fatal(err)
		}
		if count != 1 || allCIOnly != wantCIOnly {
			t.Fatalf("issue %s has %d marks with ci_only=%t, want one with ci_only=%t", issue, count, allCIOnly, wantCIOnly)
		}
	}
	if counted := watch(now); len(counted) != 0 {
		t.Fatalf("first bind counted %+v, want nothing", counted)
	}
	reading.quiet = false
	reading.consumerCreated = 202
	if counted := watch(now.Add(time.Minute)); len(counted) != 1 || counted[0].reason != ciGapConsumerRecreated ||
		counted[0].firstSeq != 11 || counted[0].lastSeq != 11 {
		t.Fatalf("consumer recreation counted %+v, want one open marker for sequence 11", counted)
	}
	marks(true)
	clearMarks(t, ctx, pool)
	reading.firstSeq = 12
	if counted := watch(now.Add(2 * time.Minute)); len(counted) != 1 || counted[0].reason != ciGapRetentionPrefix ||
		counted[0].firstSeq != 11 || counted[0].lastSeq != 11 {
		t.Fatalf("the confirmed loss counted %+v, want one retention-prefix loss for sequence 11", counted)
	}
	marks(true)
}

// A run of ci-purge whose purge failed leaves an unmarked row for copies that are still stored. If
// those copies later leave the stream unread, the loss is new: the watch marks the row and counts
// nothing more, but it moves the row's end to its own time and marks the open heads owed, so a
// status stored between the run and the loss reads as older than a gap of the lane. A later watch of
// the same prefix changes nothing.
//
// Mutants: the watch marks the row and leaves its end (the newest gap ends at the run, and the
// status reads as current; fails); the watch marks no open head owed when it only marks a row (the
// head is unmarked; fails).
func TestALossThatAFailedPurgeRowHoldsMovesTheGapEnd(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, statusContext = "octo-org/octo-repo", "ci/merge"
	sha := strings.Repeat("ef", 20)
	issue := seedHeadIssue(t, ctx, pool, 45)
	readAt := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: repo, Number: 45, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/octo-org/octo-repo/pull/45", EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store %s#45: %v", repo, err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true, ackFloor: 10, firstSeq: 11, lastSeq: 15, now: now}
	watch := func(at time.Time) []ciGap {
		t.Helper()
		reading.now = at
		_, counted, err := watchCIPosition(ctx, pool, envoybustest.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, at)
		if err != nil {
			t.Fatal(err)
		}
		return counted
	}
	state := func() (rows int, marked bool, last time.Time, owed int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select count(*), bool_and(operator_purge), max(gap_to),
			(select count(*) from check_states_owed where issue_key = $1) from ci_event_gaps`, issue).Scan(&rows, &marked, &last, &owed); err != nil {
			t.Fatal(err)
		}
		return rows, marked, last, owed
	}
	statusGap := func() bool {
		t.Helper()
		head, err := cievents.Read(ctx, pool, repo, sha)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(head.Missing, func(g cievents.Gap) bool {
			return g.Name == statusContext && g.Reason == cievents.GapStatusBeforeLaneGap
		})
	}
	if counted := watch(now); len(counted) != 0 {
		t.Fatalf("the first bind counted %+v, want nothing", counted)
	}
	reading.quiet = false
	ranAt := now.Add(time.Minute)
	if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, reason)
		values (101, 11, 13, $1, $2, $2, $3)`, now, ranAt, CIGapPurged); err != nil {
		t.Fatal(err)
	}
	if counted := watch(now.Add(2 * time.Minute)); len(counted) != 1 || counted[0].reason != ciGapRecordedOutside ||
		counted[0].firstSeq != 11 || counted[0].lastSeq != 13 {
		t.Fatalf("the watch after the run whose purge failed counted %+v, want the run's row 11..13 once", counted)
	}
	storedAt := ranAt.Add(30 * time.Second)
	if _, err := pool.Exec(ctx, `insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at,
			first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, $3, 1, 'success', $4, $4, $4, $4, 10, 101, 'status-before-the-loss')`, repo, sha, statusContext, storedAt); err != nil {
		t.Fatal(err)
	}
	if statusGap() {
		t.Fatalf("before the loss, the status stored at %v reads as older than a gap of the lane; want it current, since the newest gap ends at %v", storedAt, ranAt)
	}
	if _, err := pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatal(err)
	}
	lostAt := now.Add(time.Hour)
	reading.firstSeq = 14
	if counted := watch(lostAt); len(counted) != 0 {
		t.Fatalf("the loss of 11..13, which the run's row holds, counted %+v, want nothing more", counted)
	}
	if rows, marked, last, owed := state(); rows != 1 || !marked || !last.Equal(lostAt) || owed == 0 {
		t.Fatalf("after the loss of 11..13: %d rows, marked %t, the newest gap ends at %v, %s has %d owed marks; "+
			"want the run's row alone, marked, ending at the loss's watch at %v, and the open head owed", rows, marked, last, issue, owed, lostAt)
	}
	if !statusGap() {
		t.Fatalf("after the loss, the status stored at %v reads as current; want it older than the gap that ends at %v", storedAt, lostAt)
	}
	if _, err := pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatal(err)
	}
	if counted := watch(lostAt.Add(time.Minute)); len(counted) != 0 {
		t.Fatalf("a later watch of the same prefix counted %+v, want nothing", counted)
	}
	if rows, _, last, owed := state(); rows != 1 || !last.Equal(lostAt) || owed != 0 {
		t.Fatalf("after a later watch of the same prefix: %d rows, the newest gap ends at %v, %d owed marks; want no change", rows, last, owed)
	}
}

// A run of ci-purge whose purge failed leaves an unmarked row for copies that are still stored. A
// later run whose purge succeeds removes some of them, and its mark (MarkCIPurged) is where that
// loss becomes known: like the intake's watch that finds such copies gone
// (TestALossThatAFailedPurgeRowHoldsMovesTheGapEnd), it ends the part it marks at its own time and
// marks the open heads owed, so a status stored between the two runs reads as older than a gap of
// the lane. The intake's later read of the stream finds that loss held: it counts nothing more and
// changes nothing.
//
// Mutants: MarkCIPurged marks the part and leaves its end (the newest gap ends at the failed run,
// and the status reads as current; fails); MarkCIPurged marks no open head owed (fails).
func TestACIPurgeThatRemovesAFailedRunsCopiesMovesTheGapEnd(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const repo, statusContext = "octo-org/octo-repo", "ci/merge"
	sha := strings.Repeat("ab", 20)
	issue := seedHeadIssue(t, ctx, pool, 46)
	readAt := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: repo, Number: 46, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/octo-org/octo-repo/pull/46", EventAt: &readAt, CheckedAt: &readAt,
	}); err != nil {
		t.Fatalf("store %s#46: %v", repo, err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true, ackFloor: 10, firstSeq: 11, lastSeq: 15, now: now}
	watch := func(at time.Time) []ciGap {
		t.Helper()
		reading.now = at
		_, counted, err := watchCIPosition(ctx, pool, envoybustest.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, at)
		if err != nil {
			t.Fatal(err)
		}
		return counted
	}
	type part struct {
		first, last int64
		marked      bool
		to          time.Time
	}
	parts := func() []part {
		t.Helper()
		rows, err := pool.Query(ctx, `select first_seq, last_seq, operator_purge, gap_to from ci_event_gaps order by first_seq, id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []part
		for rows.Next() {
			var p part
			if err := rows.Scan(&p.first, &p.last, &p.marked, &p.to); err != nil {
				t.Fatal(err)
			}
			got = append(got, p)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return got
	}
	samePart := func(a, b part) bool {
		return a.first == b.first && a.last == b.last && a.marked == b.marked && a.to.Equal(b.to)
	}
	owedMarks := func() int {
		t.Helper()
		var owed int
		if err := pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		return owed
	}
	statusGap := func() bool {
		t.Helper()
		head, err := cievents.Read(ctx, pool, repo, sha)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(head.Missing, func(g cievents.Gap) bool {
			return g.Name == statusContext && g.Reason == cievents.GapStatusBeforeLaneGap
		})
	}
	if counted := watch(now); len(counted) != 0 {
		t.Fatalf("the first bind counted %+v, want nothing", counted)
	}
	reading.quiet = false
	ranAt := now.Add(time.Minute)
	if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, reason)
		values (101, 11, 14, $1, $2, $2, $3)`, now, ranAt, CIGapPurged); err != nil {
		t.Fatal(err)
	}
	counts := len(watch(now.Add(2 * time.Minute)))
	storedAt := ranAt.Add(30 * time.Second)
	if _, err := pool.Exec(ctx, `insert into ci_commit_statuses (repo, repository_id, head_sha, context, status_id, state, created_at,
			first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, $3, 1, 'success', $4, $4, $4, $4, 10, 101, 'status-between-the-runs')`, repo, sha, statusContext, storedAt); err != nil {
		t.Fatal(err)
	}
	if statusGap() {
		t.Fatalf("before the second run, the status stored at %v reads as older than a gap of the lane; want it current, since the newest gap ends at %v", storedAt, ranAt)
	}
	if _, err := pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatal(err)
	}
	purgedAt := now.Add(time.Hour)
	if err := MarkCIPurged(ctx, pool, 101, 13, purgedAt); err != nil {
		t.Fatalf("MarkCIPurged after a purge before 13: %v", err)
	}
	want := []part{{11, 12, true, purgedAt}, {13, 14, false, ranAt}}
	if got, owed := parts(), owedMarks(); !slices.EqualFunc(got, want, samePart) || owed == 0 {
		t.Fatalf("after a run of ci-purge --seq 13 marked the failed run's row, ci_event_gaps holds %+v and %s has %d owed marks; "+
			"want %+v, the removed part ending at the run's mark, and the open head owed", got, issue, owed, want)
	}
	if !statusGap() {
		t.Fatalf("after the run removed 11..12, the status stored at %v reads as current; want it older than the gap that ends at %v", storedAt, purgedAt)
	}
	if _, err := pool.Exec(ctx, `delete from check_states_owed`); err != nil {
		t.Fatal(err)
	}
	reading.firstSeq = 13
	counts += len(watch(purgedAt.Add(time.Minute)))
	if got, owed := parts(), owedMarks(); !slices.EqualFunc(got, want, samePart) || owed != 0 || counts != 1 {
		t.Fatalf("after the intake read the stream from 13, ci_event_gaps holds %+v, %s has %d owed marks, and the watches counted %d; "+
			"want no change (%+v, no mark) and the failed run's copies counted once", got, issue, owed, counts, want)
	}
}

// ci-purge and the intake can split one row at once: a run whose purge succeeded marks the part of
// an earlier run's row below its cutoff (MarkCIPurged) while the intake finds the same copies gone.
// Both take the lock of the gap rows (cievents.LockCIGapRows) before any gap row, and the split
// rechecks the mark on the row it updates, so one of them splits and the other finds the split done:
// one marked part, ending at the loss, one unmarked part with the row's times, and the row's copies
// counted once. The test holds the row against writes until both wait on a lock.
//
// Mutant: neither takes the lock and the split does not recheck the mark (both write the rest; fails).
func TestCIPurgeAndTheIntakeSplitOneRowOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true, ackFloor: 10, firstSeq: 11, lastSeq: 15, now: now}
	watch := func(at time.Time) ([]ciGap, error) {
		_, counted, err := watchCIPosition(ctx, pool, envoybustest.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
			return reading, nil
		}, at)
		return counted, err
	}
	if counted, err := watch(now); err != nil || len(counted) != 0 {
		t.Fatalf("the first bind counted %+v, err=%v; want nothing", counted, err)
	}
	var id int64
	if err := pool.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, detected_at, reason)
		values (101, 11, 14, $1, $2, $2, $3, $4) returning id`, now, now.Add(time.Minute), now.Add(90*time.Second), CIGapPurged).Scan(&id); err != nil {
		t.Fatal(err)
	}
	counts := 0
	counted, err := watch(now.Add(2 * time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	counts += len(counted)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `select 1 from ci_event_gaps where id = $1 for update`, id); err != nil {
		t.Fatal(err)
	}
	// The watch ends a part at the stream's time, so the two writers' times are equal and the marked
	// part ends at the same time whichever splits.
	reading.firstSeq, reading.now = 13, now.Add(3*time.Minute)
	purged := make(chan error, 1)
	go func() { purged <- MarkCIPurged(ctx, pool, 101, 13, now.Add(3*time.Minute)) }()
	type watched struct {
		counted []ciGap
		err     error
	}
	found := make(chan watched, 1)
	go func() {
		counted, err := watch(now.Add(3 * time.Minute))
		found <- watched{counted, err}
	}()
	testwait.Until(t, "MarkCIPurged and the watch to wait on locks", func() (string, bool) {
		var waiting int
		err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waiting)
		return fmt.Sprintf("sessions waiting on a lock: %d, err=%v", waiting, err), err == nil && waiting == 2
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-purged; err != nil {
		t.Fatalf("MarkCIPurged: %v", err)
	}
	w := <-found
	if w.err != nil {
		t.Fatalf("the watch: %v", w.err)
	}
	counts += len(w.counted)
	if counted, err = watch(now.Add(4 * time.Minute)); err != nil {
		t.Fatal(err)
	}
	counts += len(counted)
	type part struct {
		first, last      int64
		marked           bool
		from, to         time.Time
		closed, detected time.Time
	}
	rows, err := pool.Query(ctx, `select first_seq, last_seq, operator_purge, gap_from, gap_to, closed_at, detected_at
		from ci_event_gaps order by first_seq, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []part
	for rows.Next() {
		var p part
		if err := rows.Scan(&p.first, &p.last, &p.marked, &p.from, &p.to, &p.closed, &p.detected); err != nil {
			t.Fatal(err)
		}
		got = append(got, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	ranAt, detectedAt, lostAt := now.Add(time.Minute), now.Add(90*time.Second), now.Add(3*time.Minute)
	samePart := func(a, b part) bool {
		return a.first == b.first && a.last == b.last && a.marked == b.marked && a.from.Equal(b.from) && a.to.Equal(b.to) &&
			a.closed.Equal(b.closed) && a.detected.Equal(b.detected)
	}
	if want := []part{{11, 12, true, now, lostAt, ranAt, detectedAt}, {13, 14, false, now, ranAt, ranAt, detectedAt}}; !slices.EqualFunc(got, want, samePart) || counts != 1 {
		t.Fatalf("after MarkCIPurged at 13 and the watch of the loss of 11..12 at once, ci_event_gaps holds %+v and the watches counted %d; "+
			"want %+v, counted once", got, counts, want)
	}
}

// ci-purge's mark and the intake can each mark a different part of one row at once. Whichever
// splits the row first inserts the rest, and the other must read that rest: a wider mark after the
// intake's split marks the rest too, and an intake that finds more gone after a shorter mark's split
// marks the rest and writes no row of its own. Both take the lock of the gap rows first
// (cievents.LockCIGapRows), so the second reads the rows the first committed. The test holds the row
// against writes, starts the first writer, waits until it waits on a lock, then starts the second.
//
// Mutant: the intake's watch takes no lock of the gap rows (the second writer's update reads a
// snapshot without the rest: a wider mark leaves 13..14 unmarked, and the intake writes and counts
// a second row for 13..14; fails).
func TestCIPurgeAndTheIntakeMarkEveryPartOfOneRowAtOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		// markFirst starts MarkCIPurged before the intake's watch; cutoff is its cutoff, and
		// firstSeq the first sequence the watch reads.
		markFirst        bool
		cutoff, firstSeq uint64
	}{
		{name: "the intake splits, then a wider mark", cutoff: 15, firstSeq: 13},
		{name: "a shorter mark splits, then the intake finds more gone", markFirst: true, cutoff: 13, firstSeq: 15},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			now := time.Now().UTC().Truncate(time.Microsecond)
			reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true, ackFloor: 10, firstSeq: 11, lastSeq: 15, now: now}
			watch := func(at time.Time) ([]ciGap, error) {
				_, counted, err := watchCIPosition(ctx, pool, envoybustest.DispatchCICopiesPosition, func(context.Context, ciPosition) (ciStreamReading, error) {
					return reading, nil
				}, at)
				return counted, err
			}
			if counted, err := watch(now); err != nil || len(counted) != 0 {
				t.Fatalf("the first bind counted %+v, err=%v; want nothing", counted, err)
			}
			ranAt, detectedAt, lostAt := now.Add(time.Minute), now.Add(90*time.Second), now.Add(3*time.Minute)
			var id int64
			if err := pool.QueryRow(ctx, `insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at, detected_at, reason)
				values (101, 11, 14, $1, $2, $2, $3, $4) returning id`, now, ranAt, detectedAt, CIGapPurged).Scan(&id); err != nil {
				t.Fatal(err)
			}
			counted, err := watch(now.Add(2 * time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			counts := len(counted)
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(ctx, `select 1 from ci_event_gaps where id = $1 for update`, id); err != nil {
				t.Fatal(err)
			}
			waiters := func(n int) {
				t.Helper()
				testwait.Until(t, fmt.Sprintf("%d sessions to wait on a lock", n), func() (string, bool) {
					var waiting int
					err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`).Scan(&waiting)
					return fmt.Sprintf("sessions waiting on a lock: %d, err=%v", waiting, err), err == nil && waiting == n
				})
			}
			// The watch ends a part at the stream's time, the same time as the mark's.
			reading.firstSeq, reading.now = c.firstSeq, lostAt
			purged := make(chan error, 1)
			mark := func() { go func() { purged <- MarkCIPurged(ctx, pool, 101, c.cutoff, lostAt) }() }
			type watched struct {
				counted []ciGap
				err     error
			}
			found := make(chan watched, 1)
			intake := func() {
				go func() {
					counted, err := watch(lostAt)
					found <- watched{counted, err}
				}()
			}
			first, second := intake, mark
			if c.markFirst {
				first, second = mark, intake
			}
			first()
			waiters(1)
			second()
			waiters(2)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-purged; err != nil {
				t.Fatalf("MarkCIPurged: %v", err)
			}
			w := <-found
			if w.err != nil {
				t.Fatalf("the watch: %v", w.err)
			}
			counts += len(w.counted)
			if counted, err = watch(now.Add(4 * time.Minute)); err != nil {
				t.Fatal(err)
			}
			counts += len(counted)
			type part struct {
				first, last      int64
				marked           bool
				from, to         time.Time
				closed, detected time.Time
			}
			rows, err := pool.Query(ctx, `select first_seq, last_seq, operator_purge, gap_from, gap_to, closed_at, detected_at
				from ci_event_gaps order by first_seq, id`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var got []part
			for rows.Next() {
				var p part
				if err := rows.Scan(&p.first, &p.last, &p.marked, &p.from, &p.to, &p.closed, &p.detected); err != nil {
					t.Fatal(err)
				}
				got = append(got, p)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			samePart := func(a, b part) bool {
				return a.first == b.first && a.last == b.last && a.marked == b.marked && a.from.Equal(b.from) && a.to.Equal(b.to) &&
					a.closed.Equal(b.closed) && a.detected.Equal(b.detected)
			}
			want := []part{{11, 12, true, now, lostAt, ranAt, detectedAt}, {13, 14, true, now, lostAt, ranAt, detectedAt}}
			if !slices.EqualFunc(got, want, samePart) || counts != 1 {
				t.Fatalf("after MarkCIPurged below %d and the watch of the loss below %d at once, ci_event_gaps holds %+v and the watches counted %d; "+
					"want %+v, counted once", c.cutoff, c.firstSeq, got, counts, want)
			}
		})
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
