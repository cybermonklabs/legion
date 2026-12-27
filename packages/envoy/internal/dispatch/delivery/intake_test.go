package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

var tunings = struct {
	sync.Mutex
	byTest map[string]*intakeTuning
}{byTest: map[string]*intakeTuning{}}

func tuningFor(t testing.TB) *intakeTuning {
	tunings.Lock()
	defer tunings.Unlock()
	name := t.Name()
	if tuning, ok := tunings.byTest[name]; ok {
		return tuning
	}
	tuning := newIntakeTuning()
	tuning.callWait.Store(math.MaxInt64)
	for ancestor := name; strings.Contains(ancestor, "/"); {
		ancestor = ancestor[:strings.LastIndex(ancestor, "/")]
		if parent, ok := tunings.byTest[ancestor]; ok {
			tuning = copyTuning(parent)
			break
		}
	}
	tunings.byTest[name] = tuning
	t.Cleanup(func() {
		tunings.Lock()
		defer tunings.Unlock()
		delete(tunings.byTest, name)
	})
	return tuning
}

func copyTuning(from *intakeTuning) *intakeTuning {
	to := &intakeTuning{
		messageTimeout:          from.messageTimeout,
		maxAckPending:           from.maxAckPending,
		ackLanding:              from.ackLanding,
		stopBudget:              from.stopBudget,
		takeDeadline:            from.takeDeadline,
		clock:                   from.clock,
		callClock:               from.callClock,
		headWriteMaxDeliveries:  from.headWriteMaxDeliveries,
		headWriteRedeliverAfter: from.headWriteRedeliverAfter,
		createDurable:           from.createDurable,
		fallbackRetry:           from.fallbackRetry,
		log:                     from.log,
	}
	to.callWait.Store(from.callWait.Load())
	to.drainWait.Store(from.drainWait.Load())
	to.stopArmed.Store(from.stopArmed.Load())
	to.beforeRelease.Store(from.beforeRelease.Load())
	to.attempted.Store(from.attempted.Load())
	to.retrying.Store(from.retrying.Load())
	to.checked.Store(from.checked.Load())
	to.awaitingSettings.Store(from.awaitingSettings.Load())
	to.settingsWaiting.Store(from.settingsWaiting.Load())
	return to
}

func deliveryTestPool(t *testing.T) (*store.Pool, context.Context) {
	t.Helper()
	return storetest.Open(t).Pool, t.Context()
}

const branchCommitsMigration = 20261107234701

func deliveryTestLeases(t *testing.T, pool *store.Pool) DurableLeases {
	t.Helper()
	return storetest.RawLeases(t, pool)
}

func deliveryTestIntakeLeases(t *testing.T, pool *store.Pool) IntakeLeases {
	t.Helper()
	callers, err := pool.Leases()
	if err != nil {
		t.Fatalf("open the leases pool: %v", err)
	}
	leases, err := ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatalf("reserve the intakes' callers of the lease pool: %v", err)
	}
	return leases
}

func oneConnectionPool(t *testing.T, pool *store.Pool) (*store.Pool, uint32) {
	t.Helper()
	one := storetest.SingleConnection(t, &store.Store{Pool: pool}).Pool
	var pid uint32
	if err := one.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend of the pool of one connection: %v", err)
	}
	return one, pid
}

func holdsTransactionID(t *testing.T, pool *store.Pool, pid uint32) bool {
	t.Helper()
	var holds bool
	if err := pool.QueryRow(t.Context(), `
		select exists (
			select 1 from pg_locks
			where pid = $1 and locktype = 'transactionid' and mode = 'ExclusiveLock' and granted
		)`, pid).Scan(&holds); err != nil {
		t.Fatalf("read whether backend %d holds a transaction id: %v", pid, err)
	}
	return holds
}

var seededProduction = Production{JobNames: []string{"widgets-release / widgets-release"}}

func seedDeliverySettings(t *testing.T, ctx context.Context, pool *store.Pool) DeliverySettings {
	t.Helper()
	settings, err := PutSettings(ctx, pool, DeliverySettings{
		DeployRepo:           "acme/widgets",
		DeployWorkflowPath:   ".github/workflows/deploy.yml",
		ProductionJobNames:   slices.Clone(seededProduction.JobNames),
		PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors:    []string{"octocat"},
		ExcludedRepos:        []string{"acme/playground"},
	}, model.Actor{Kind: "system", ID: "delivery-test"})
	if err != nil {
		t.Fatalf("seed delivery_settings: %v", err)
	}
	return settings
}

func TestDeliveryIntakeQueuesACheckCatchUpAfterStreamExpiryWithoutMergeWindow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	if before := newestCatchUpRequest(t, ctx, pool, settings.DeployRepo); before.found {
		t.Fatalf("the repository already holds a catch-up: %v", before)
	}
	in := Intake{pool: pool}
	in.recordMissedGap(3, 10, 14)
	request := testwait.Until(t, "the delivery intake's expiry to queue a PR-checks catch-up", func() (*DeliveryCheckCatchup, bool) {
		row, err := NewestCheckCatchup(ctx, pool, settings.DeployRepo)
		if err != nil {
			t.Fatal(err)
		}
		return row, row != nil
	})
	if request.ScopedTo(settings) == nil || request.RereadProved || request.EnumeratedAt != nil {
		t.Fatalf("expiry queued %+v, want an ordinary pending request under the current settings", request)
	}
}

const (
	deliveryProject = "DLVY"
	deliveryRepo    = "acme/widgets"
)

const (
	headIssueBand        = 0
	attributionIssueBand = 1000
	deployedIssueBand    = 2000
)

func seedProjectRepository(t *testing.T, ctx context.Context, pool *store.Pool, key, name, repo string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, default_repo) values ($1, $2, 'alice', $3)
		on conflict (key) do update set default_repo = excluded.default_repo
	`, key, name, repo); err != nil {
		t.Fatalf("seed the project with its default repository: %v", err)
	}
}

func seedDeliveryProject(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	seedProjectRepository(t, ctx, pool, deliveryProject, "Delivery", deliveryRepo)
}

func publishPullRequestEnvelope(t *testing.T, natsClient *bus.Client, owner, repo string, number int, fields map[string]string) uint64 {
	t.Helper()
	payload, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode payload: %v", err)
	}
	id := testID(t)
	envelope := contracts.Envelope{
		EventID:       fmt.Sprintf("test-%s-%s-%d-%s", owner, repo, number, id),
		Source:        "github",
		SourceEventID: id,
		Topic:         contracts.GithubResourceSubject(owner, repo, "pr", fmt.Sprintf("%d", number)),
		Payload:       string(payload),
		TraceID:       "test-trace",
		IssuedAt:      time.Now().UnixMilli(),
	}
	stored, err := natsClient.PublishAckWithin(testwait.Context(t), envelope)
	if err != nil {
		t.Fatalf("publish envelope: %v", err)
	}
	return stored.Sequence
}

func publishGitHubEnvelope(t *testing.T, natsClient *bus.Client, topic, payload string) {
	t.Helper()
	id := testID(t)
	if err := natsClient.Publish(contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, Topic: topic, Payload: payload,
		TraceID: "test-trace", IssuedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("publish %s: %v", topic, err)
	}
}

var testSerials atomic.Uint64

func testID(t testing.TB) string {
	return fmt.Sprintf("%s-%d", t.Name(), testSerials.Add(1))
}

func awaitAcknowledged(t *testing.T, natsClient *bus.Client) {
	t.Helper()
	last := streamLastSeq(t, natsClient)
	var (
		info *natsgo.ConsumerInfo
		err  error
	)
	waitFor(t, func() bool {
		info, err = natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.AckFloor.Stream >= last && info.NumAckPending == 0
	}, func() string {
		return fmt.Sprintf("intake has not acknowledged through stream sequence %d: %+v, %v", last, info, err)
	})
}

func streamLastSeq(t *testing.T, client *bus.Client) uint64 {
	t.Helper()
	stream, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return stream.State.LastSeq
}

func captureIntakeLogs(t *testing.T) func() []map[string]any {
	t.Helper()
	var buffer lockedBuffer
	tuningFor(t).log = slog.New(slog.NewJSONHandler(&buffer, nil))
	return func() []map[string]any { return loggedRecords(&buffer) }
}

func captureTestLogs(t *testing.T) (logs func() []map[string]any, logger *slog.Logger) {
	t.Helper()
	logs = captureIntakeLogs(t)
	return logs, tuningFor(t).log
}

func loggedRecords(buffer *lockedBuffer) []map[string]any {
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buffer.String()), "\n") {
		var record map[string]any
		if line != "" && json.Unmarshal([]byte(line), &record) == nil {
			records = append(records, record)
		}
	}
	return records
}

type lockedBuffer = logtest.Buffer

func pathBaseForTest(workflowPath string) string {
	if i := strings.LastIndex(workflowPath, "/"); i >= 0 {
		return workflowPath[i+1:]
	}
	return workflowPath
}

func capHeadWriteDeliveriesAt(t *testing.T, deliveries uint64) {
	t.Helper()
	tuningFor(t).headWriteMaxDeliveries = deliveries
}

const headWriteRedeliverAfterInTests = time.Millisecond

func redeliverHeadWritesSoon(t *testing.T) {
	t.Helper()
	tuningFor(t).headWriteRedeliverAfter = headWriteRedeliverAfterInTests
}

const messageTimeoutPastTheRun = 6 * time.Hour

func ackWaitPastTheRun(t *testing.T) {
	t.Helper()
	tuningFor(t).messageTimeout = messageTimeoutPastTheRun
}

func loadedSettingsCache(t *testing.T, ctx context.Context, pool *store.Pool) *SettingsCache {
	t.Helper()
	settings := newSettingsCache(pool, nil, tuningFor(t))
	if !settings.reload(ctx) {
		t.Fatal("read delivery_settings into the cache")
	}
	return settings
}

func publishWorkflowEnvelope(t *testing.T, natsClient *bus.Client, owner, repo, workflowPath string, runID int64) bool {
	t.Helper()
	payload, err := json.Marshal(map[string]string{
		"kind": "workflow", "action": "in_progress", "repo": owner + "/" + repo,
		"path": workflowPath, "run_id": strconv.FormatInt(runID, 10),
	})
	if err != nil {
		t.Fatalf("encode workflow payload: %v", err)
	}
	deliveryID := fmt.Sprintf("%s-%d", t.Name(), runID)
	envelope := contracts.Envelope{
		EventID:       deliveryID,
		Source:        "github",
		SourceEventID: deliveryID,
		DedupeKey:     "github." + deliveryID,
		Topic:         contracts.GithubWorkflowSubject(owner, repo, pathBaseForTest(workflowPath), "in_progress"),
		Payload:       string(payload),
		TraceID:       deliveryID,
		IssuedAt:      time.Now().UnixMilli(),
	}
	if !contracts.DedupeKeyNamesTheUpstreamEvent(envelope) {
		t.Fatalf("the test envelope's dedupe key does not name its event, so it is not published the way production publishes")
	}
	duplicate, err := natsClient.PublishReportingDuplicate(envelope)
	if err != nil {
		t.Fatalf("publish workflow envelope: %v", err)
	}
	return duplicate
}

func startIntake(t *testing.T, intake *Intake) {
	t.Helper()
	runCtx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.Run(runCtx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the intake's Run to return once its context ended", done)
	})
}

func fakeIntakeClock() *clocktest.Fake {
	return clocktest.New(time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC))
}

func stopDeliveringJoined(t testing.TB, ctx context.Context, intake *Intake) {
	t.Helper()
	testwait.Returns(t, "the intake's stop to return once its handlers have", func() { intake.StopDelivering(ctx) })
}

var intakeStreamFixtures sync.Map

func intakeTestClient(t *testing.T, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	url := testnats.URL(t)
	fixture, _ := intakeStreamFixtures.LoadOrStore(t, new(sync.Once))
	fixture.(*sync.Once).Do(func() {
		t.Cleanup(func() { intakeStreamFixtures.Delete(t) })
		bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	})
	return reconnectTestClient(t, url, options...)
}

func awaitBoundDurable(t *testing.T, natsClient *bus.Client) {
	t.Helper()
	var state string
	waitFor(t, func() bool {
		info, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			state = err.Error()
			return false
		}
		state = fmt.Sprintf("push_bound=%t max_ack_pending=%d", info.PushBound, info.Config.MaxAckPending)
		return info.PushBound && info.Config.MaxAckPending == tuningFor(t).maxAckPending
	}, func() string {
		return fmt.Sprintf("intake never bound its durable with max_ack_pending=%d: %s", tuningFor(t).maxAckPending, state)
	})
}

func awaitRuns(t *testing.T, ctx context.Context, pool *store.Pool, natsClient *bus.Client, want int) {
	t.Helper()
	stored := 0
	waitFor(t, func() bool {
		stored = countRuns(t, ctx, pool)
		return stored >= want
	}, func() string {
		return fmt.Sprintf("delivery_runs rows = %d, want %d\n%s", stored, want, intakeStateReport(t, natsClient))
	})
}

func waitFor(t *testing.T, done func() bool, failure func() string) {
	t.Helper()
	testwait.Until(t, "the condition whose failure the last reading names", func() (failureText, bool) {
		return failure, done()
	})
}

type failureText func() string

func (f failureText) String() string { return f() }

func intakeStateReport(t *testing.T, natsClient *bus.Client) string {
	t.Helper()
	report := ""
	if stream, err := natsClient.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: ">"}); err != nil {
		report += fmt.Sprintf("stream: %v\n", err)
	} else {
		report += fmt.Sprintf("stream: %d messages, by subject %v\n", stream.State.Msgs, stream.State.Subjects)
	}
	if info, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable); err != nil {
		report += fmt.Sprintf("consumer: %v", err)
	} else {
		report += fmt.Sprintf("consumer: delivered=%d ack_floor=%d ack_pending=%d pending=%d redelivered=%d filter_subjects=%q",
			info.Delivered.Consumer, info.AckFloor.Consumer, info.NumAckPending, info.NumPending, info.NumRedelivered, info.Config.FilterSubjects)
	}
	report += "\n" + singleFilterProbe(t, natsClient)
	return report
}

func singleFilterProbe(t *testing.T, natsClient *bus.Client) string {
	t.Helper()
	subject := contracts.GithubWorkflowSubject("acme", "widgets", "deploy.yml", "in_progress")
	probe, err := natsClient.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		FilterSubject: subject,
		AckPolicy:     natsgo.AckExplicitPolicy,
	})
	if err != nil {
		return fmt.Sprintf("single-filter probe on %q: %v", subject, err)
	}
	defer deleteProbeConsumer(t, natsClient, probe.Name)
	return fmt.Sprintf("single-filter probe on %q: pending=%d", subject, probe.NumPending)
}

func deleteProbeConsumer(t *testing.T, natsClient *bus.Client, name string) {
	t.Helper()
	if err := natsClient.JS().DeleteConsumer(bus.Stream, name); err != nil {
		t.Logf("delete probe consumer %s: %v", name, err)
	}
}
