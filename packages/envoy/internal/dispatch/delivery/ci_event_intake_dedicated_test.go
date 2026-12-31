package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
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
	requests := testnats.WatchJetStreamRequests(t, server.AdminURL)
	stop, err := StartDedicatedCIIntake(ctx, func(name string) (*envoybustest.Client, error) {
		return envoybustest.Connect([]string{server.URL()}, envoybustest.WithName(name), envoybustest.WithEnvironment(testnats.SeedOnly(seed)))
	}, r.pool, storetest.RawLeases(t, r.pool), r.metrics, CIWindow{})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); stop() })

	const next = "$JS.API.CONSUMER.MSG.NEXT."
	expiry := map[string]time.Duration{
		next + cievidence.ReceiptsStream + "." + cievidence.ReceiptsDurable:               time.Second,
		next + cievidence.CopiesStream + "." + envoybustest.DispatchCIDurable:             5 * time.Second,
		next + testnatsstream.NotificationsStream + "." + cievidence.NotificationsDurable: 5 * time.Second,
	}
	collectPulls := func() {
		for _, request := range requests() {
			want, watched := expiry[request.Subject]
			if !watched {
				continue
			}
			var pull struct {
				Expires time.Duration `json:"expires"`
			}
			if err := json.Unmarshal([]byte(request.Data), &pull); err != nil || pull.Expires != want {
				t.Errorf("pull %s expires after %s, want %s (decode error %v)", request.Subject, pull.Expires, want, err)
			}
			delete(expiry, request.Subject)
		}
	}

	await := func(stream, durable, key string, seq uint64) {
		t.Helper()
		testwait.Until(t, "the checkpoint and acknowledgment for "+durable, func() (string, bool) {
			collectPulls()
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

	testwait.Until(t, "broker observations of the three intake pulls", func() (string, bool) {
		collectPulls()
		return fmt.Sprintf("missing pulls: %v", expiry), len(expiry) == 0
	})
}

func TestAReceiptBatchRecordsCoverageWithoutExtraHubRequests(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name              string
		replacingConsumer bool
	}{
		{name: "stable consumer"},
		{name: "new consumer on the same stream", replacingConsumer: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			testReceiptBatchWireBudget(t, scenario.replacingConsumer)
		})
	}
}

func testReceiptBatchWireBudget(t *testing.T, replacingConsumer bool) {
	t.Helper()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	stream, durable := cievidence.ReceiptsStream, cievidence.ReceiptsDurable
	makeDedicatedTestStream(t, r.js, stream, cievidence.ReceiptsSubjects)
	makeDedicatedTestConsumer(t, r.js, stream, durable, cievidence.ReceiptsSubjects)
	take := testnats.WatchJetStreamRequests(t, r.url)
	ctx := testwait.Context(t)
	notification, err := r.pool.Dedicated(ctx, "receipt-coverage-test")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = notification.Close(ctx) }()
	if _, err := notification.Exec(ctx, "listen "+cievents.ReceiptCoverageChannel); err != nil {
		t.Fatal(err)
	}
	bound, fetch, finished, done := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer close(done)
	first := true
	watched := func() {
		if !first {
			return
		}
		first = false
		close(bound)
		select {
		case <-fetch:
		case <-done:
		}
	}
	var sawReply time.Time
	afterFetch := func(ctx context.Context, n int, err error) {
		if n > 0 && err == nil {
			if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&sawReply); err != nil {
				t.Error(err)
			}
			if replacingConsumer {
				if tag, err := r.pool.Exec(ctx, `update ci_event_positions set consumer_created = consumer_created - 1
					where durable = $1 and worker = 0`, durable); err != nil || tag.RowsAffected() != 1 {
					t.Errorf("leave the previously recorded consumer identity: %v, %v", tag, err)
				}
			}
		}
	}
	fetched := func(int) {
		if !sawReply.IsZero() {
			close(finished)
			<-done
		}
	}
	setWatched(t, r.tuning, &watched)
	setAfterFetch(t, r.tuning, &afterFetch)
	setFetched(t, r.tuning, &fetched)
	intake, _ := r.startLane(durable)
	testwait.Receive(t, "the initial position watch to finish", bound)
	infoSubject := "$JS.API.STREAM.INFO." + stream
	if !slices.ContainsFunc(take(), func(request testnats.JetStreamRequest) bool { return request.Subject == infoSubject }) {
		t.Fatalf("wire control missed the bind's %s request", infoSubject)
	}
	seq := r.publish(laneReceipt("receipt-wire-count", 5001, 1))
	var beforePull time.Time
	if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&beforePull); err != nil {
		t.Fatal(err)
	}
	close(fetch)
	testwait.Receive(t, "the receipt batch to finish before the next pull", finished)
	received, err := notification.WaitForNotification(ctx)
	if err != nil || received == nil || received.Channel != cievents.ReceiptCoverageChannel {
		t.Fatalf("committed receipt fetch notification: %v, %v", received, err)
	}
	wake := &cievents.ReceiptCoverageWake{}
	wake.Observe(received.Payload)
	noticeDeadline, cancelNotice := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancelNotice()
	fromNotice := cievents.WithReceiptReadStart(noticeDeadline, beforePull)
	if _, covered, err := cievents.NewServingReader(r.pool, wake).AtReceiptBoundary(fromNotice); covered == replacingConsumer || err != nil {
		t.Fatalf("receipt coverage after the fetch: replaced=%t, covered=%t, error=%v", replacingConsumer, covered, err)
	}
	if err := intake.nats.Connection().FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	requests := take()
	wantAPI := []string{
		"$JS.API.CONSUMER.MSG.NEXT." + stream + "." + durable,
		infoSubject, "$JS.API.CONSUMER.INFO." + stream + "." + durable, infoSubject,
	}
	var api []string
	var acks []testnats.JetStreamRequest
	for _, request := range requests {
		if strings.HasPrefix(request.Subject, "$JS.ACK.") {
			acks = append(acks, request)
		} else {
			api = append(api, request.Subject)
		}
	}
	if !slices.Equal(api, wantAPI) || len(acks) != 1 || acks[0].Reply != "" || acks[0].Data != "+ACK" {
		t.Fatalf("receipt batch requests: %+v, want %v and one unconfirmed +ACK as on main", requests, wantAPI)
	}
	t.Logf("receipt intake: hub=%d API=%d ACK=%d", len(requests), len(api), len(acks))
	var through uint64
	var coveredAt *time.Time
	if err := r.pool.QueryRow(ctx, `select covered_through_seq, covered_at from ci_event_positions
		where durable = $1 and worker = 0`, durable).Scan(&through, &coveredAt); err != nil {
		t.Fatal(err)
	}
	if replacingConsumer {
		if through != 0 || coveredAt != nil {
			t.Fatalf("the fetch that found a new consumer supplied coverage: sequence=%d, time=%v", through, coveredAt)
		}
	} else if through != seq || coveredAt == nil || coveredAt.Before(beforePull) || !coveredAt.Before(sawReply) {
		t.Fatalf("receipt coverage through %d at %v, want %d between fetch readiness %s and reply %s",
			through, coveredAt, seq, beforePull, sawReply)
	}
	after, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, covered, err := cievents.NewServingReader(r.pool, nil).AtReceiptBoundary(after); covered || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("read started after the only covered fetch: covered=%t, error=%v", covered, err)
	}
}

func TestAReceiptCheckpointStopsBeforeAnUnacknowledgedReceipt(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	stream, durable := cievidence.ReceiptsStream, cievidence.ReceiptsDurable
	makeDedicatedTestStream(t, r.js, stream, cievidence.ReceiptsSubjects)
	makeDedicatedTestConsumer(t, r.js, stream, durable, cievidence.ReceiptsSubjects)

	earlier := r.publish(laneReceipt("held-receipt", 5101, 1))
	sub, err := r.js.PullSubscribe(cievidence.ReceiptsSubjects, "", natsgo.Bind(stream, durable))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	held, err := sub.Fetch(1, natsgo.Context(testwait.Context(t)))
	if err != nil || len(held) != 1 {
		t.Fatalf("hold the first receipt before Dispatch starts: %d messages, %v", len(held), err)
	}
	later := r.publish(laneReceipt("later-receipt", 5102, 2))
	batch := make(chan struct{}, 1)
	fetched := func(n int) {
		if n > 0 {
			select {
			case batch <- struct{}{}:
			default:
			}
		}
	}
	setFetched(t, r.tuning, &fetched)
	intake, _ := r.startLane(durable)
	testwait.Receive(t, "Dispatch to finish the nonempty receipt batch", batch)
	info := testwait.Until(t, "Dispatch to acknowledge the later receipt while the first remains pending", func() (*natsgo.ConsumerInfo, bool) {
		info, err := r.js.ConsumerInfo(stream, durable)
		return info, err == nil && info.Delivered.Stream == later && info.NumAckPending == 1
	})
	position, err := readCIPosition(t.Context(), r.pool, durable, false)
	if err != nil || !position.stored || position.lastAppliedSeq >= earlier || info.AckFloor.Stream >= earlier {
		t.Fatalf("with receipt %d held and %d acknowledged: checkpoint=%d, broker floor=%d, error=%v; want both below %d",
			earlier, later, position.lastAppliedSeq, info.AckFloor.Stream, err, earlier)
	}
	var completedFetch, coveredAt *time.Time
	if err := r.pool.QueryRow(t.Context(), `select last_receipt_fetch_at, covered_at from ci_event_positions
		where durable = $1 and worker = 0`, durable).Scan(&completedFetch, &coveredAt); err != nil {
		t.Fatal(err)
	}
	if completedFetch == nil || coveredAt != nil {
		t.Fatalf("later receipt finished while earlier receipt %d was held: completed=%v, covered=%v", earlier, completedFetch, coveredAt)
	}
	if err := held[0].Nak(); err != nil {
		t.Fatalf("hand the first receipt to Dispatch: %v", err)
	}
	r.awaitLane(intake, later, info.Created)
	testwait.Eventually(t, "a fresh fetch to record the whole committed prefix", func() bool {
		var through uint64
		err := r.pool.QueryRow(t.Context(), `select covered_through_seq from ci_event_positions
			where durable = $1 and worker = 0 and covered_at is not null`, durable).Scan(&through)
		return err == nil && through == later
	})
}

func TestAFailedReceiptCommitDoesNotAdvanceCoverage(t *testing.T) {
	t.Parallel()
	r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
	stream, durable := cievidence.ReceiptsStream, cievidence.ReceiptsDurable
	makeDedicatedTestStream(t, r.js, stream, cievidence.ReceiptsSubjects)
	makeDedicatedTestConsumer(t, r.js, stream, durable, cievidence.ReceiptsSubjects)
	seq := r.publish(laneReceipt("receipt-commit-fails", 5201, 1))
	finished, resume := make(chan struct{}), make(chan struct{})
	unpause := sync.OnceFunc(func() { close(resume) })
	defer unpause()
	fail := func() error { return errors.New("the injected receipt commit failure") }
	fetched := func(n int) {
		if n != 0 {
			close(finished)
			<-resume
		}
	}
	setBeforeCommit(t, r.tuning, &fail)
	setFetched(t, r.tuning, &fetched)
	r.startLane(durable)
	testwait.Receive(t, "record the failed receipt fetch outcome", finished)
	var fetch, covered *time.Time
	var through, debts uint64
	if err := r.pool.QueryRow(t.Context(), `select last_receipt_fetch_at, covered_at, covered_through_seq,
		(select count(*) from ci_receipt_debts where stream_epoch = 123456 and raw_seq = 1)
		from ci_event_positions where durable = $1 and worker = 0`, durable).Scan(&fetch, &covered, &through, &debts); err != nil {
		t.Fatal(err)
	}
	if fetch == nil || covered != nil || through != 0 || debts != 0 {
		t.Errorf("after receipt %d rolled back: fetch=%v, covered=%v, through=%d, debts=%d", seq, fetch, covered, through, debts)
	}
	setBeforeCommit(t, r.tuning, nil)
	setFetched(t, r.tuning, nil)
	unpause()
	testwait.Eventually(t, "the successful retry to record receipt coverage", func() bool {
		err := r.pool.QueryRow(t.Context(), `select covered_through_seq from ci_event_positions
			where durable = $1 and worker = 0`, durable).Scan(&through)
		return err == nil && through == seq
	})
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
			watch := func(ctx context.Context) error {
				_, err := intake.watch(ctx)
				return err
			}
			if err := errors.Join(intake.ensureCIDurable(ctx), watch(ctx)); err != nil {
				t.Fatalf("control: the bind and the watch on the leader's answer: %v", err)
			}
			before, err := readCIPosition(ctx, r.pool, lane.positionKey, false)
			if err != nil || !before.stored {
				t.Fatalf("control: the stored position is %+v, %v", before, err)
			}
			leaderless.Store(true)
			for what, call := range map[string]func(context.Context) error{
				"watch": watch, "bind": intake.ensureCIDurable,
			} {
				if err := call(ctx); !errors.Is(err, want) {
					t.Errorf("the %s on an answer that names no leader = %v, want %v", what, err, want)
				}
			}
			leaderless.Store(false)
			if err := watch(ctx); err != nil {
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

func TestAReplacementReceiptConsumerStartsAtItsOwnAcknowledgmentFloor(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	watch := func(created int64, floor uint64) ciPosition {
		t.Helper()
		_, _, err := watchCIPosition(ctx, pool, cievidence.ReceiptsDurable, func(context.Context, ciPosition) (ciStreamReading, error) {
			return ciStreamReading{
				epoch: 101, consumerCreated: created, firstSeq: 1, lastSeq: 10, ackFloor: floor, metadataOnly: true,
			}, nil
		}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		p, err := readCIPosition(ctx, pool, cievidence.ReceiptsDurable, false)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := watch(201, 10); !p.stored || p.consumerCreated != 201 || p.lastAppliedSeq != 10 {
		t.Fatalf("first consumer's position = %+v, want creation 201 and floor 10", p)
	}
	if p := watch(202, 2); !p.stored || p.epoch != 101 || p.consumerCreated != 202 || p.lastAppliedSeq != 2 || p.fetchedSeq != 2 {
		t.Fatalf("replacement consumer's position = %+v, want epoch 101, creation 202, and floor 2", p)
	}
}

func TestReceiptCoverageRejectsConsumersThatCanSkipReceipts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		ack        natsgo.AckPolicy
		deliver    natsgo.DeliverPolicy
		maxDeliver int
	}{
		{name: "implicit acknowledgments", ack: natsgo.AckNonePolicy, deliver: natsgo.DeliverAllPolicy, maxDeliver: -1},
		{name: "skip retained receipts", ack: natsgo.AckExplicitPolicy, deliver: natsgo.DeliverNewPolicy, maxDeliver: -1},
		{name: "finite delivery attempts", ack: natsgo.AckExplicitPolicy, deliver: natsgo.DeliverAllPolicy, maxDeliver: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newCIRig(t, cievents.Default(), ciRigOptions{noDurable: true})
			stream, durable := cievidence.ReceiptsStream, cievidence.ReceiptsDurable
			makeDedicatedTestStream(t, r.js, stream, cievidence.ReceiptsSubjects)
			var earlier uint64
			if tc.deliver == natsgo.DeliverNewPolicy || tc.maxDeliver > 0 {
				earlier = r.publish(laneReceipt("unapplied-receipt", 6101, 1))
			}
			info, err := r.js.AddConsumer(stream, &natsgo.ConsumerConfig{
				Durable: durable, FilterSubject: cievidence.ReceiptsSubjects, AckPolicy: tc.ack,
				DeliverPolicy: tc.deliver, MaxDeliver: tc.maxDeliver,
				AckWait: time.Second,
			})
			if err != nil {
				t.Fatal(err)
			}
			initialFloor := uint64(0)
			if tc.deliver == natsgo.DeliverNewPolicy {
				initialFloor = earlier
			}
			if info.AckFloor.Stream != initialFloor {
				t.Fatalf("initial acknowledgment floor is %d, want %d from the delivery policy", info.AckFloor.Stream, initialFloor)
			}
			client := r.connectIntake()
			t.Cleanup(client.Close)
			ctx := testwait.Context(t)
			if tc.maxDeliver > 0 {
				sub, err := r.js.PullSubscribe(cievidence.ReceiptsSubjects, "", natsgo.Bind(stream, durable))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = sub.Unsubscribe() })
				msgs, err := sub.Fetch(1, natsgo.Context(ctx))
				if err != nil || len(msgs) != 1 {
					t.Fatalf("fetch the receipt without acknowledging it: %d messages, %v", len(msgs), err)
				}
				expired := testwait.Until(t, "JetStream to exhaust delivery attempts without an acknowledgment", func() (*natsgo.ConsumerInfo, bool) {
					got, err := r.js.ConsumerInfo(stream, durable)
					return got, err == nil && got.Delivered.Stream == earlier && got.NumAckPending == 0
				})
				later := r.publish(laneReceipt("later-receipt", 6102, 2))
				msgs, err = sub.Fetch(1, natsgo.Context(ctx))
				if err != nil || len(msgs) != 1 {
					t.Fatalf("fetch the later receipt: %d messages, %v", len(msgs), err)
				}
				metadata, err := msgs[0].Metadata()
				if err != nil || metadata.Sequence.Stream != later {
					t.Fatalf("expected receipt %d after exhausting receipt %d: metadata=%+v, error=%v", later, earlier, metadata, err)
				}
				if err := msgs[0].AckSync(natsgo.Context(ctx)); err != nil {
					t.Fatalf("acknowledge only the later receipt: %v", err)
				}
				info = testwait.Until(t, "the acknowledgment floor to reach the later receipt", func() (*natsgo.ConsumerInfo, bool) {
					got, err := r.js.ConsumerInfo(stream, durable)
					return got, err == nil && got.AckFloor.Stream == later
				})
				t.Logf("after receipt %d ran out of delivery attempts, acknowledging only receipt %d moved the floor from %d to %d",
					earlier, later, expired.AckFloor.Stream, info.AckFloor.Stream)
			}
			if earlier != 0 {
				if _, err := r.js.GetMsg(stream, earlier); err != nil {
					t.Fatalf("the unacknowledged receipt %d must still be stored: %v", earlier, err)
				}
				var debts int
				if err := r.pool.QueryRow(ctx, `select count(*) from ci_receipt_debts`).Scan(&debts); err != nil || debts != 0 {
					t.Fatalf("the receipt fixture applied unexpected receipts: debts=%d, error=%v", debts, err)
				}
				t.Logf("receipt %d is still in JetStream, with no debt in PostgreSQL and acknowledgment floor %d (initial floor %d)", earlier, info.AckFloor.Stream, initialFloor)
			}
			lane := newCILane(r.tuning, client, r.pool, storetest.RawLeases(t, r.pool), r.registry, stream, durable, durable)
			if err := lane.ensureCIDurable(ctx); err == nil {
				t.Error("receipt intake accepted a durable that can skip receipts")
			}
			if _, _, err := lane.readDedicatedCIStream(ctx, nil); err == nil {
				t.Error("the receipt watch accepted a durable that can skip receipts")
			}
			streamInfo, err := r.js.StreamInfo(stream)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(ctx, `insert into ci_event_positions
				(durable, worker, stream_epoch, consumer_created, last_applied_seq, last_applied_published_at, last_commit_at)
				values ($1, 0, $2, $3, $4, now(), now())`, durable, streamInfo.Created.UnixMicro(), info.Created.UnixMicro(), int64(info.AckFloor.Stream)); err != nil {
				t.Fatal(err)
			}
			reader := cievents.NewServingReader(r.pool, nil)
			if _, covered, err := reader.AtReceiptBoundary(ctx); err != nil || covered {
				t.Errorf("receipt coverage = %t, error = %v, want incomplete coverage", covered, err)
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
