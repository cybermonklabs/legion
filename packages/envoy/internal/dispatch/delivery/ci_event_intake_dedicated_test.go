package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/publishertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestDedicatedCIIntakeWaitsForProvisionedCopyConsumerWithoutBlockingRepairsOrReceipts(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	permissions := natsgrant.Dispatch("ci-intake")
	const prefix = "_INBOX_envoy.dispatch.ci-intake"
	permissions.Subscribe = append(slices.DeleteFunc(permissions.Subscribe, func(subject string) bool { return subject == "_INBOX.>" }), prefix+".>")
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: permissions.Publish, Deny: permissions.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: permissions.Subscribe, Deny: permissions.SubscribeDeny},
	}})
	r := newCIRigOn(t, server.AdminURL, cievents.Default(), ciRigOptions{noDurable: true})
	makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
	makeDedicatedTestStream(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, cievidence.ReceiptsSubjects)

	ctx, cancel := context.WithCancel(t.Context())
	stop, err := StartDedicatedCIIntake(ctx, func(name string) (*envoybus.Publisher, error) {
		return publishertest.Dial([]string{server.URL()}, publishertest.WithName(name), publishertest.WithEnvironment(testnats.SeedOnly(seed)), publishertest.WithInboxPrefix(prefix))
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
	await(envoybus.Stream, envoybus.DispatchCINotificationsDurable, envoybus.DispatchCINotificationsDurable, 0)
	r.standIn()
	outside := r.publish(ciEnvelope(contracts.GithubCheckRun, "outside-repair-lane", `{}`))
	repair := r.publish(ciEnvelope(contracts.GithubCIRepair, "repair-lane", `{}`))
	await(envoybus.Stream, envoybus.DispatchCINotificationsDurable, envoybus.DispatchCINotificationsDurable, repair)
	var outsideParked bool
	if err := r.pool.QueryRow(ctx, `select exists (select from ci_event_parked where stream_seq=$1 and subject=$2)`, int64(outside), ciCopySubject(contracts.GithubCheckRun)).Scan(&outsideParked); err != nil || outsideParked {
		t.Fatalf("notification copy parked=%t, err=%v, want false", outsideParked, err)
	}
	receipt := ciEnvelope(contracts.GitHubCIReceiptKind, "receipt-lane", `{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","kind":"check_run","object_id":3421,"raw_stream":"ENVOY_CI_COPIES","raw_epoch":123456,"raw_sequence":42}`)
	receipt.Source = "envoy"
	receipt.DedupeKey = contracts.GitHubCIReceiptDedupeKey(receipt.SourceEventID)
	receipt.Topic = cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.check_run.completed"
	r.publish(receipt)
	receipt.SourceEventID = "refused-receipt"
	await(cievidence.ReceiptsStream, cievidence.ReceiptsDurable, cievidence.ReceiptsDurable, r.publish(receipt))
	var debtCount int
	if err := r.pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where stream_epoch=123456 and raw_seq=42`).Scan(&debtCount); err != nil || debtCount != 1 {
		t.Fatalf("receipt debts for copy epoch 123456 sequence 42 = %d, err=%v, want 1", debtCount, err)
	}
	if _, err := r.js.ConsumerInfo(cievidence.CopiesStream, envoybus.DispatchCIDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("an unprovisioned copy consumer changed: got %v, want consumer not found", err)
	}

	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, envoybus.DispatchCIDurable, cievidence.CopiesSubjects)
	copy := ciEnvelope(contracts.GithubCheckRun, "dedicated-copy", checkRunBodyAt(9123, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "success"))
	copy.Topic = contracts.GitHubCICopyReferenceStreamSubject(copy.Topic)
	await(cievidence.CopiesStream, envoybus.DispatchCIDurable, envoybus.DispatchCICopiesPosition, r.publish(copy))
	var recorded bool
	if err := r.pool.QueryRow(ctx, `select exists (select from ci_check_runs where check_run_id=9123 and delivery='dedicated-copy')`).Scan(&recorded); err != nil || !recorded {
		t.Fatalf("dedicated copy recorded=%t, err=%v, want true", recorded, err)
	}
	control, err := publishertest.Dial([]string{server.URL()}, publishertest.WithName(t.Name()+"/control"), publishertest.WithEnvironment(testnats.SeedOnly(seed)), publishertest.WithConnectInBackground())
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	refused, stopRequest := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stopRequest()
	if _, err := control.CIStreamInfo(refused, cievidence.CopiesStream); err == nil {
		t.Fatal("the same CI connection without its prefix received a reply")
	}
}

func TestDedicatedCopyBindDoesNotTakeOverLegacyIntakeState(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{})
	ctx := t.Context()
	makeDedicatedTestStream(t, r.js, cievidence.CopiesStream, cievidence.CopiesSubjects)
	makeDedicatedTestConsumer(t, r.js, cievidence.CopiesStream, envoybus.DispatchCIDurable, cievidence.CopiesSubjects)
	epoch := r.streamEpoch()
	if _, _, err := watchCIPosition(ctx, r.pool, envoybus.DispatchCIDurable, func(context.Context) (ciStreamReading, error) {
		return ciStreamReading{epoch: epoch, consumerCreated: epoch, lastSeq: 35, delivered: 35}, nil
	}, time.Now()); err != nil {
		t.Fatal(err)
	}
	legacy, err := readCIPosition(ctx, r.pool, envoybus.DispatchCIDurable, false)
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
	client, err := publishertest.Dial([]string{r.url}, publishertest.WithName(ciIntakeConnectionName))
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
	t.Cleanup(func() { intake.releaseNow(hold) })
	var legacyHold, copyHold bool
	if err := r.pool.QueryRow(ctx, `select
		exists (select from duty_holds where name='delivery-intake-dispatch-ci' and expires_at > now()),
		exists (select from duty_holds where name='delivery-intake-dispatch-ci-copies' and expires_at > now())`).Scan(&legacyHold, &copyHold); err != nil || !legacyHold || !copyHold {
		t.Fatalf("legacy hold=%t, dedicated copy hold=%t, err=%v; want both holds", legacyHold, copyHold, err)
	}
	unchanged, err := readCIPosition(ctx, r.pool, envoybus.DispatchCIDurable, false)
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
	reading := ciStreamReading{epoch: 101, consumerCreated: 101, metadataOnly: true, quiet: true, firstSeq: 1, now: now}
	watch := func() {
		t.Helper()
		if _, _, err := watchCIPosition(ctx, pool, envoybus.DispatchCICopiesPosition, func(context.Context) (ciStreamReading, error) {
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

func TestOnlyTheCopyLaneRecordsCIGaps(t *testing.T) {
	t.Parallel()
	for _, lane := range []struct {
		durable string
		want    int
	}{
		{envoybus.DispatchCICopiesPosition, 1},
		{cievidence.ReceiptsDurable, 0},
		{envoybus.DispatchCINotificationsDurable, 0},
	} {
		t.Run(lane.durable, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			for _, epoch := range []int64{101, 202} {
				_, _, err := watchCIPosition(ctx, pool, lane.durable, func(context.Context) (ciStreamReading, error) {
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
